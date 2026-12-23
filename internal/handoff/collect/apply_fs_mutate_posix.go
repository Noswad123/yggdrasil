//go:build linux || darwin

package collect

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"reflect"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

type applyFSRecovery interface {
	CopyFile(context.Context, handoff.File, io.Writer) error
	Verify(context.Context) error
	Ref() RecoveryRef
	Manifest() handoff.Export
}

type applyFSWriter struct {
	s    *applyFS
	f    *os.File
	left int64
}

func (w *applyFSWriter) Write(p []byte) (int, error) {
	if err := w.s.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > w.left {
		return 0, ErrBounds
	}
	n, err := w.s.ops.write(w.f, p)
	if n < 0 || n > len(p) {
		return 0, ErrFile
	}
	w.left -= int64(n)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func applyFSMutate(ctx context.Context, plan ApplyPlan, recovery *RecoveryInspection, record func(ApplyEvent) error) (applyFSResult, error) {
	if len(plan.Steps) > handoff.MaxFiles || len(plan.Directories) > handoff.MaxFiles {
		return applyFSResult{}, ErrBounds
	}
	if recovery == nil {
		return applyFSInitial(plan), ErrRecovery
	}
	return applyFSMutateIO(ctx, plan, recovery, record, applyFSDefaultIO())
}

func applyFSInitial(plan ApplyPlan) applyFSResult {
	r := applyFSResult{Paths: make([]ApplyPathResult, len(plan.Steps)), Directories: make([]ApplyPathResult, len(plan.Directories))}
	for i, step := range plan.Steps {
		r.Paths[i] = ApplyPathResult{Path: step.Path, Action: step.Action, State: "not_attempted"}
	}
	for i, p := range plan.Directories {
		r.Directories[i] = ApplyPathResult{Path: p, Action: "mkdir", State: "not_attempted"}
	}
	return r
}

func (s *applyFS) beforeBinding(step ApplyStep, chain []applyFSDir, st recoveryState) error {
	ids := make([]string, len(chain))
	for i, d := range chain {
		ids[i] = applyFSHash(applyFSStable(d.state))
	}
	b := ApplyBinding{Path: step.Path, State: handoff.Present, Permissions: st.mode & 07777, Group: st.gid,
		Identity: applyFSHash(struct {
			State recoveryState
			Chain []string
			Hash  string
		}{st, ids, step.Before.SHA256})}
	if s.bindings[handoff.Present+":"+step.Path] != b {
		return ErrConflict
	}
	return nil
}

// This is a sampled cooperative-writer engine, not whole-tree atomicity or
// rename CAS. Nothing here calls Git, reads an index, discovers readiness, locks
// the source, or establishes native qualification for the public Apply API.
func applyFSMutateIO(ctx context.Context, plan ApplyPlan, recovery applyFSRecovery, record func(ApplyEvent) error, ops applyFSIO) (result applyFSResult, err error) {
	// Bound caller-controlled allocations even on refusal.
	if len(plan.Steps) > handoff.MaxFiles || len(plan.Directories) > handoff.MaxFiles {
		return applyFSResult{}, ErrBounds
	}
	result = applyFSInitial(plan)
	if err = applyFSShape(plan.Steps); err != nil {
		return
	}
	if record == nil || recovery == nil || ctx == nil || ops.sync == nil || ops.close == nil || ops.read == nil || ops.write == nil || ops.link == nil || ops.rename == nil || ops.unlink == nil {
		return result, ErrRequest
	}
	s := newApplyFS(ctx, ops)
	var current *ApplyPathResult
	journalFailed := false
	emit := func(kind string, p *ApplyPathResult) error {
		state := p.State
		if kind == "intent" {
			state = "intent"
		}
		if err := record(ApplyEvent{Kind: kind, Path: p.Path, Action: p.Action, State: state, Stage: p.Stage}); err != nil {
			journalFailed = true
			if p.State != "not_attempted" {
				p.State = "unknown"
			}
			return errors.Join(ErrApplyJournal, err)
		}
		return nil
	}
	defer func() {
		closeErr := s.closeAll()
		err = errors.Join(err, closeErr)
		if closeErr != nil && result.Effects && current != nil {
			current.State = "unknown"
		}
		if err != nil && result.Effects {
			err = errors.Join(ErrApplyUnknown, err)
			// Previously applied paths remain applied even if a later path fails.
			if current != nil && current.State != "applied" && current.State != "not_attempted" {
				current.State = "unknown"
				if !journalFailed {
					err = errors.Join(err, emit("unknown", current))
				}
			}
		}
	}()
	if recovery.Ref() != plan.Recovery || plan.Recovery.Path == "" || plan.Recovery.Identity == "" {
		return result, ErrRecovery
	}
	returned := recovery.Manifest().Files
	if err = handoff.ValidateInventory(returned); err != nil {
		return
	}
	members := make(map[string]handoff.File, len(returned))
	for _, f := range returned {
		members[f.Path] = f
	}
	for _, step := range plan.Steps {
		if step.After != nil {
			if member, ok := members[step.Path]; !ok || member != *step.After {
				return result, ErrRecovery
			}
		}
	}
	if err = recovery.Verify(ctx); err != nil {
		return
	}
	if err = s.open(plan.Source); err != nil {
		return
	}
	bindings, dirs, e := s.collect(plan.Steps)
	if e != nil {
		return result, e
	}
	if !reflect.DeepEqual(bindings, plan.Bindings) || !reflect.DeepEqual(dirs, plan.Directories) {
		return result, ErrConflict
	}
	for _, b := range bindings {
		s.bindings[b.State+":"+b.Path] = b
	}
	if err = s.stages(plan); err != nil {
		return
	}
	// Reconstruct the whole list again after the final name/metadata probes. A
	// single conflict anywhere refuses every callback and every source effect.
	again, nextDirs, e := s.collect(plan.Steps)
	if e != nil || !reflect.DeepEqual(bindings, again) || !reflect.DeepEqual(dirs, nextDirs) {
		return result, errors.Join(ErrConflict, e)
	}
	if err = recovery.Verify(ctx); err != nil {
		return
	}
	if err = s.checkpoint("preflight-complete", ""); err != nil {
		return
	}
	// A fixture checkpoint may change source state; never grant it a bypass of
	// global preflight or stage absence checks.
	again, nextDirs, e = s.collect(plan.Steps)
	if e != nil || !reflect.DeepEqual(bindings, again) || !reflect.DeepEqual(dirs, nextDirs) {
		return result, errors.Join(ErrConflict, e)
	}
	if err = s.stages(plan); err != nil {
		return
	}
	for i, p := range dirs {
		current = &result.Directories[i]
		err = func() (err error) {
			chain, missing, err := s.parents(p, false)
			defer func() { err = errors.Join(err, s.closeChain(chain)) }()
			if err != nil || len(missing) != 0 {
				return errors.Join(ErrConflict, err)
			}
			parent, name := s.parent(chain), path.Base(p)
			if err := s.absent(parent, name, chain); err != nil {
				return err
			}
			if err := emit("intent", current); err != nil {
				return err
			}
			if err := s.checkpoint("before-mkdir", p); err != nil {
				return err
			}
			if err := s.absent(parent, name, chain); err != nil {
				return err
			}
			if err := s.check(chain); err != nil {
				return err
			}
			current.State, result.Effects = "unknown", true
			// EEXIST is refusal, never adoption of someone else's directory.
			if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil {
				return err
			}
			d, err := s.openDir(parent, name, p, false)
			if err != nil {
				return err
			}
			s.created[p] = d.state
			if d.state.mode != unix.S_IFDIR|0700 {
				return ErrApplyMetadata
			}
			if err := s.ops.sync(d.f); err != nil {
				return err
			}
			if err := s.ops.sync(parent); err != nil {
				return err
			}
			if err := s.check(append(chain, d)); err != nil {
				return err
			}
			if err := s.close(d.f); err != nil {
				return err
			}
			if err := s.closeChain(chain); err != nil {
				return err
			}
			current.State = "applied"
			return emit("applied", current)
		}()
		if err != nil {
			return
		}
	}
	for i, step := range plan.Steps {
		current = &result.Paths[i]
		err = func() (err error) {
			chain, missing, err := s.parents(step.Path, false)
			defer func() { err = errors.Join(err, s.closeChain(chain)) }()
			if err != nil || len(missing) != 0 {
				return errors.Join(ErrConflict, err)
			}
			parent, name := s.parent(chain), path.Base(step.Path)
			var targetState recoveryState
			checkTarget := func() error {
				if step.Before == nil {
					return s.absent(parent, name, chain)
				}
				st, err := s.leaf(parent, name, chain, *step.Before)
				if err != nil {
					return err
				}
				targetState = st
				return s.beforeBinding(step, chain, st)
			}
			if err := checkTarget(); err != nil {
				return err
			}
			if step.After != nil {
				current.Stage = applyFSStage(plan, i)
			}
			if err := emit("intent", current); err != nil {
				return err
			}
			if err := s.checkpoint("before-stage", step.Path); err != nil {
				return err
			}
			if err := checkTarget(); err != nil {
				return err
			}
			if step.After == nil {
				if err := s.checkpoint("before-delete", step.Path); err != nil {
					return err
				}
				if err := checkTarget(); err != nil {
					return err
				}
				if err := s.check(chain); err != nil {
					return err
				}
				named, err := recoveryNamed(parent, name)
				if err != nil || named != targetState {
					return errors.Join(ErrConflict, err)
				}
				current.State, result.Effects = "unknown", true
				if err := s.ops.unlink(int(parent.Fd()), name, 0); err != nil {
					return err
				}
			} else {
				stage := path.Base(current.Stage)
				if err := s.absent(parent, stage, chain); err != nil {
					return err
				}
				if err := s.check(chain); err != nil {
					return err
				}
				current.State, result.Effects = "unknown", true
				fd, err := unix.Openat(int(parent.Fd()), stage, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
				if err != nil {
					return err
				}
				f := s.own(fd, "apply-stage-write")
				st, err := recoveryStat(f)
				named, ne := recoveryNamed(parent, stage)
				if err != nil || ne != nil || st != named || st.dev != s.dev || !applyFSRegular(st) || st.mode != unix.S_IFREG|0600 || st.size != 0 {
					return errors.Join(ErrApplyMetadata, err, ne)
				}
				if err := applyFSMetadata(f, st, false); err != nil {
					return err
				}
				mode := uint32(0600)
				gid := st.gid
				if step.Before != nil {
					old := s.bindings[handoff.Present+":"+step.Path]
					gid = old.Group
					if old.Permissions == 0644 || old.Permissions == 0755 {
						mode = 0644
					}
				}
				if step.After.Mode == handoff.Executable {
					if mode == 0644 {
						mode = 0755
					} else {
						mode = 0700
					}
				}
				// Preserve the old reader group before publication, never chown the
				// operator's existing leaf. Preflight already proved group ability.
				if st.gid != gid {
					if err := unix.Fchown(fd, -1, int(gid)); err != nil {
						return errors.Join(ErrApplyMetadata, err)
					}
				}
				if err := s.check(chain); err != nil {
					return err
				}
				w := &applyFSWriter{s: s, f: f, left: step.After.Size}
				if err := recovery.CopyFile(ctx, *step.After, w); err != nil {
					return err
				}
				if w.left != 0 {
					return ErrFile
				}
				if err := s.check(chain); err != nil {
					return err
				}
				if err := unix.Fchmod(fd, mode); err != nil {
					return err
				}
				if err := s.ops.sync(f); err != nil {
					return err
				}
				st, err = recoveryStat(f)
				if err != nil || st.mode != unix.S_IFREG|mode || st.gid != gid {
					return errors.Join(ErrApplyMetadata, err)
				}
				if err := s.close(f); err != nil {
					return err
				}
				if err := s.checkpoint("stage-closed", step.Path); err != nil {
					return err
				}
				verified, err := s.leaf(parent, stage, chain, *step.After)
				if err != nil || verified != st {
					return errors.Join(ErrConflict, err)
				}
				current.State = "staged"
				if err := emit("staged", current); err != nil {
					return err
				}
				if err := s.checkpoint("before-publish", step.Path); err != nil {
					return err
				}
				verified, err = s.leaf(parent, stage, chain, *step.After)
				if err != nil || verified != st {
					return errors.Join(ErrConflict, err)
				}
				// Re-hash the old leaf after staging, then check held/root/parent
				// authority again at the syscall boundary. This is not rename CAS.
				if err := checkTarget(); err != nil {
					return err
				}
				if err := s.check(chain); err != nil {
					return err
				}
				named, err = recoveryNamed(parent, stage)
				if err != nil || named != st {
					return errors.Join(ErrConflict, err)
				}
				if step.Before != nil {
					old, e := recoveryNamed(parent, name)
					if e != nil || old != targetState {
						return errors.Join(ErrConflict, e)
					}
				}
				current.State = "unknown"
				if step.Before == nil {
					if err := s.ops.link(int(parent.Fd()), stage, int(parent.Fd()), name, 0); err != nil {
						return err
					}
				} else {
					if err := s.ops.rename(int(parent.Fd()), stage, int(parent.Fd()), name); err != nil {
						return err
					}
				}
				current.State = "published"
				if err := emit("published", current); err != nil {
					return err
				}
				if step.Before == nil {
					if err := s.check(chain); err != nil {
						return err
					}
					// Link changed nlink/ctime. Guard both aliases before the normal
					// success-path unlink. Never remove evidence on a failure path.
					a, ae := recoveryNamed(parent, stage)
					b, be := recoveryNamed(parent, name)
					if ae != nil || be != nil || a != b || a.ino != st.ino || a.dev != st.dev || a.links != 2 || a.size != st.size || a.mode != st.mode || a.uid != st.uid || a.gid != st.gid || a.mtime != st.mtime {
						return errors.Join(ErrConflict, ae, be)
					}
					if err := s.ops.unlink(int(parent.Fd()), stage, 0); err != nil {
						return err
					}
				}
				final, err := s.leaf(parent, name, chain, *step.After)
				if err != nil || final.ino != st.ino || final.dev != st.dev || final.mode != st.mode || final.gid != gid {
					return errors.Join(ErrConflict, err)
				}
			}
			if step.After == nil {
				current.State = "published"
				if err := emit("published", current); err != nil {
					return err
				}
				if err := s.absent(parent, name, chain); err != nil {
					return err
				}
			}
			if err := s.ops.sync(parent); err != nil {
				return err
			}
			if err := s.check(chain); err != nil {
				return err
			}
			if err := s.closeChain(chain); err != nil {
				return err
			}
			current.State = "applied"
			return emit("applied", current)
		}()
		if err != nil {
			return
		}
	}
	err = s.check(nil)
	if err != nil && result.Effects && current != nil {
		current.State = "unknown"
	}
	return
}
