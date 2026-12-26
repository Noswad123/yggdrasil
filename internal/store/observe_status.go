package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// StatusObservation is root/link metadata, not content verification or consent.
// Files is populated only for an observed, stable configured store.
type StatusObservation struct {
	State string
	Files []FileStatus
}

// ObserveStatus never initializes, locks, repairs, or runs Git in the private
// repository. Only bounded configuration/HEAD and source marker metadata is read.
func ObserveStatus(ctx context.Context, source, dataRoot string) (StatusObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	g := guardBudget{ctx: ctx}
	m, err := g.manager(source, dataRoot)
	if err != nil {
		return StatusObservation{}, attachmentError(err)
	}
	first, seal, err := g.observeStatus(m)
	if err != nil {
		return StatusObservation{}, attachmentError(err)
	}
	last, check, err := g.observeStatus(m)
	if err != nil {
		return StatusObservation{}, attachmentError(err)
	}
	if seal != check || !reflect.DeepEqual(first, last) {
		return StatusObservation{}, ErrAttachmentConsentChanged
	}
	return last, nil
}

func (g *guardBudget) observeStatus(m *Manager) (StatusObservation, string, error) {
	return g.observeStatusUsing(m, g.statusOwnership)
}

// Ownership acquisition is a per-observation dependency, not a global hook.
func (g *guardBudget) observeStatusUsing(m *Manager, readOwnership func(*Manager) ([]string, error)) (StatusObservation, string, error) {
	var out StatusObservation
	var parts []string
	fail := func(err error) (StatusObservation, string, error) { return StatusObservation{}, "", err }
	fence, err := g.statusMetadataFence(m)
	if err != nil {
		return fail(err)
	}
	source, err := g.sourceIdentity(m)
	if err != nil {
		return fail(err)
	}
	if source != m.guardSourceIdentity {
		return fail(ErrAttachmentConsentChanged)
	}
	parts = append(parts, source)
	common, err := g.identity(m.common, false)
	if err != nil {
		return fail(err)
	}
	parts = append(parts, common)
	if err := g.checkPath(m.root, true, false); err != nil {
		return fail(err)
	}
	// Bind even absent tails to the existing physical ancestor chain.
	for p := m.root; ; p = filepath.Dir(p) {
		st, err := g.lstat(p)
		if os.IsNotExist(err) {
			parts = append(parts, p, "absent")
		} else if err != nil {
			return fail(err)
		} else {
			if !st.IsDir() {
				return fail(ErrAttachmentBlocked)
			}
			id, err := guardIdentity(st)
			if err != nil {
				return fail(err)
			}
			parts = append(parts, p, id)
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	if _, err := g.lstat(m.root); os.IsNotExist(err) {
		out.State = "unconfigured"
		return out, guardDigest(parts...), nil
	} else if err != nil {
		return fail(err)
	}
	// No markers(): managed attachment hooks forbid mutation consent, not reads.
	if _, err := g.lstat(filepath.Join(m.root, "lock")); err == nil {
		return fail(ErrAttachmentBusy)
	} else if !os.IsNotExist(err) {
		return fail(err)
	}
	for _, p := range []string{m.root, m.private(), filepath.Join(m.private(), "files"), filepath.Join(m.private(), ".git"), filepath.Join(m.private(), ".git", "objects"), filepath.Join(m.private(), ".git", "refs")} {
		id, err := g.identity(p, true)
		if err != nil {
			return fail(err)
		}
		if p == filepath.Join(m.private(), ".git") && distinctAttachmentRepositories(common, id) != nil {
			return fail(ErrAttachmentBlocked)
		}
		parts = append(parts, p, id)
	}
	for _, name := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates"} {
		p := filepath.Join(m.private(), ".git", filepath.FromSlash(name))
		if err := g.checkPath(p, true, false); err != nil {
			return fail(err)
		}
		if _, err := g.lstat(p); !os.IsNotExist(err) {
			return fail(ErrAttachmentBlocked)
		}
	}
	head, headID, err := g.read(filepath.Join(m.private(), ".git", "HEAD"), 1024, true)
	if err != nil {
		return fail(err)
	}
	line := strings.TrimSuffix(string(head), "\n")
	if strings.HasPrefix(line, "ref: ") {
		ref := strings.TrimPrefix(line, "ref: ")
		if !strings.HasPrefix(ref, "refs/") || validPath(ref) != nil || strings.ContainsAny(ref, " \t\r\n") {
			return fail(ErrAttachmentBlocked)
		}
	} else if !attachmentOID(line) {
		return fail(ErrAttachmentBlocked)
	}
	b, id, err := g.read(filepath.Join(m.root, "config.json"), guardConfigBytes, true)
	if err != nil {
		return fail(err)
	}
	parts = append(parts, headID, string(head), id, string(b))
	c, err := g.decodeScope(m, b, false)
	if err != nil {
		return fail(err)
	}
	out.State = "observed"
	out.Files = make([]FileStatus, 0, len(c.Paths))
	// Acquire each index/HEAD inventory once, not once per mapping. Identical
	// names across indices and trees need only one physical alias comparison.
	var ownership []string
	if len(c.Paths) != 0 {
		ownership, err = readOwnership(m)
		if err != nil {
			return fail(err)
		}
	}
	for i, p := range c.Paths {
		for _, q := range c.Paths[:i] {
			for _, base := range []string{m.worktree, filepath.Join(m.private(), "files")} {
				related, err := m.relatedPaths(base, p, q)
				if err != nil {
					return fail(err)
				}
				if related {
					return fail(ErrAttachmentBlocked)
				}
			}
		}
		if err := m.nestedBoundary(p); err != nil {
			return fail(err)
		}
		tracked := false
		for _, q := range ownership {
			related, err := m.relatedPaths(m.worktree, p, q)
			if err != nil {
				return fail(err)
			}
			if related {
				tracked = true
				break
			}
		}
		central := m.central(p)
		if err := g.checkPath(central, true, false); err != nil {
			return fail(err)
		}
		st, err := g.lstat(central)
		state := "linked"
		if os.IsNotExist(err) {
			state = "store-missing"
		} else if err != nil {
			return fail(err)
		} else {
			if c.kind(p) == "directory" && !st.IsDir() || c.kind(p) == "file" && !st.Mode().IsRegular() {
				return fail(ErrAttachmentBlocked)
			}
			id, err := guardIdentity(st)
			if err != nil {
				return fail(err)
			}
			parts = append(parts, id, st.Mode().String(), strconv.FormatInt(st.Size(), 10), st.ModTime().String())
		}
		path := m.source(p)
		if err := g.checkPath(path, true, true); err != nil {
			return fail(err)
		}
		st, err = g.lstat(path)
		if os.IsNotExist(err) {
			if state != "store-missing" {
				state = "missing"
			}
			parts = append(parts, "missing")
		} else if err != nil {
			return fail(err)
		} else {
			id, err := guardIdentity(st)
			if err != nil {
				return fail(err)
			}
			parts = append(parts, id, st.Mode().String(), strconv.FormatInt(st.Size(), 10), st.ModTime().String())
			linked := false
			if st.Mode()&os.ModeSymlink != 0 {
				if err := g.spend(1); err != nil {
					return fail(err)
				}
				target, err := os.Readlink(path)
				if err != nil {
					return fail(err)
				}
				if len(target) > guardPathBytes {
					return fail(ErrAttachmentLimit)
				}
				parts = append(parts, target)
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(path), target)
				}
				target, err = g.canonical(target)
				if err != nil {
					return fail(err)
				}
				parts = append(parts, target)
				linked = target == central
			}
			if state != "store-missing" && !linked {
				state = "conflict"
			}
		}
		if tracked {
			state = "tracked"
		}
		out.Files = append(out.Files, FileStatus{Path: p, State: state})
	}
	// A writer appearing at the end invalidates all collected mapping metadata.
	if _, err := g.lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
		if err == nil {
			return fail(ErrAttachmentBusy)
		}
		return fail(err)
	}
	finalFence, err := g.statusMetadataFence(m)
	if err != nil {
		return fail(err)
	}
	if fence != finalFence {
		return fail(ErrAttachmentConsentChanged)
	}
	return out, guardDigest(parts...), nil
}

// statusOwnership is a bounded union, rebuilt for each observation so changes
// in either independent index/HEAD remain observable. Only source repositories
// are queried. The unborn-HEAD diagnosis mirrors Manager.tracked.
func (g *guardBudget) statusOwnership(m *Manager) ([]string, error) {
	admins := []string{m.common}
	if m.guardAdmin != m.common {
		admins = append(admins, m.guardAdmin)
	}
	seen := map[string]bool{}
	var names []string
	for _, admin := range admins {
		probe := func(args ...string) ([]byte, error) {
			return m.sourceGit(append([]string{"--git-dir=" + admin}, args...)...)
		}
		for _, args := range [][]string{
			{"ls-files", "--full-name", "--cached", "-z"},
			{"ls-tree", "--full-tree", "-r", "--name-only", "-z", "HEAD"},
		} {
			b, err := probe(args...)
			if err != nil {
				if args[0] == "ls-tree" {
					if _, e := probe("rev-parse", "--verify", "HEAD"); e != nil {
						ref, refErr := probe("symbolic-ref", "-q", "HEAD")
						if refErr == nil {
							_, refErr = probe("show-ref", "--verify", "--quiet", strings.TrimSuffix(string(ref), "\n"))
							var exit *exec.ExitError
							if errors.As(refErr, &exit) && exit.ExitCode() == 1 {
								continue
							}
						}
					}
				}
				return nil, err
			}
			for len(b) > 0 {
				if err := g.spend(1); err != nil {
					return nil, err
				}
				name, rest, terminated := bytes.Cut(b, []byte{0})
				if !terminated {
					return nil, ErrAttachmentBlocked
				}
				b = rest
				if len(name) > guardPathBytes {
					return nil, ErrAttachmentLimit
				}
				q := string(name)
				if q != "" && !seen[q] {
					seen[q] = true
					names = append(names, q)
				}
			}
		}
	}
	return names, nil
}

// statusMetadataFence surrounds mapping probes. It intentionally excludes
// directory mtimes (unrelated private descendants are not verification inputs),
// but binds all structural identities and the only metadata bodies we consume.
func (g *guardBudget) statusMetadataFence(m *Manager) (string, error) {
	source, err := g.sourceIdentity(m)
	if err != nil {
		return "", err
	}
	if err := g.checkPath(m.root, true, false); err != nil {
		return "", err
	}
	if _, err := g.lstat(filepath.Join(m.root, "lock")); err == nil {
		return "", ErrAttachmentBusy
	} else if !os.IsNotExist(err) {
		return "", err
	}
	parts := []string{source}
	paths := []string{m.common, m.root, m.private(), filepath.Join(m.private(), "files"), filepath.Join(m.private(), ".git"), filepath.Join(m.private(), ".git", "objects"), filepath.Join(m.private(), ".git", "refs")}
	for p := m.dataRoot; ; p = filepath.Dir(p) {
		paths = append(paths, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	for _, p := range paths {
		if err := g.checkPath(p, true, false); err != nil {
			return "", err
		}
		st, err := g.lstat(p)
		if os.IsNotExist(err) {
			parts = append(parts, p, "absent")
			continue
		}
		if err != nil {
			return "", err
		}
		if !st.IsDir() {
			return "", ErrAttachmentBlocked
		}
		id, err := guardIdentity(st)
		if err != nil {
			return "", err
		}
		parts = append(parts, p, id, st.Mode().String())
	}
	if _, err := g.lstat(m.root); os.IsNotExist(err) {
		return guardDigest(parts...), nil
	} else if err != nil {
		return "", err
	}
	for _, p := range []string{filepath.Join(m.root, "config.json"), filepath.Join(m.private(), ".git", "HEAD")} {
		max := guardConfigBytes
		if filepath.Base(p) == "HEAD" {
			max = 1024
		}
		b, id, err := g.read(p, max, true)
		if err != nil {
			return "", err
		}
		parts = append(parts, id, string(b))
	}
	return guardDigest(parts...), nil
}
