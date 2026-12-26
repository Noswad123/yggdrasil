package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"syscall"
	"time"
)

// Fault seams belong to one attempt, never a package-global callback or plan.
// Events are parent, stage, stagefile, publish, sync, verify, release, cleanup.
type reviewedInitializeFaults struct {
	before, after func(event, path string) error
	rename        func(string, string) error
	sync          func(*os.File) error
	write         func(*os.File, []byte) (int, error)
	// Tests may exhaust (never reset or extend) the one execution meter at
	// the successful-rename boundary, before ownership bookkeeping.
	afterRename func(*guardBudget)
}

type reviewedInitializeOwned struct {
	rel  string
	node reviewedAttachNode
}

type reviewedInitializeExecution struct {
	g         *guardBudget
	e         *reviewedInitializeEvidence
	f         reviewedInitializeFaults
	nodes     map[string]reviewedAttachNode
	owned     []reviewedInitializeOwned
	stage     string
	lockToken string
	published bool
	r         ReviewedInitializeResult
}

// ApplyReviewedInitialize consumes explicit review authority once. The Engine
// owns the common-owner/installer fence outside this call; store never calls
// back into that coordinator or runs source Git while holding the staged lock.
func ApplyReviewedInitialize(ctx context.Context, p *ReviewedInitializePlan) (ReviewedInitializeResult, error) {
	return applyReviewedInitialize(ctx, p, reviewedInitializeFaults{})
}

func applyReviewedInitialize(ctx context.Context, p *ReviewedInitializePlan, f reviewedInitializeFaults) (result ReviewedInitializeResult, err error) {
	r := ReviewedInitializeResult{Outcome: "failed", Effects: ReviewedInitializeEffects{"not_attempted", "not_attempted", "not_attempted", "not_attempted"}, ReleaseHealthy: true, CleanupHealthy: true}
	if p == nil || p.owner != p || p.e == nil {
		return r, ErrAttachmentBlocked
	}
	p.mu.Lock()
	if p.owner != p || p.consumed || p.e == nil {
		p.mu.Unlock()
		return r, ErrAttachmentBlocked
	}
	p.consumed = true
	e := p.e
	p.mu.Unlock()
	// Consume BEFORE allocating the fresh monotonic apply meter and deadline.
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	x := &reviewedInitializeExecution{g: &guardBudget{ctx: ctx, nodeLimit: reviewedAttachApplyNodes}, e: e, f: f, r: r, nodes: make(map[string]reviewedAttachNode)}
	for path, node := range e.nodes {
		x.nodes[path] = node
	}
	if x.f.rename == nil {
		// The existing narrow platform helper is NOREPLACE on Linux and EXCL
		// on Darwin; unsupported platforms fail closed. No rename fallback.
		x.f.rename = reviewedTrackRenameOriginal
	}
	if x.f.sync == nil {
		x.f.sync = (*os.File).Sync
	}
	if x.f.write == nil {
		x.f.write = (*os.File).Write
	}
	defer func() {
		// Fixed-size identity-owned cleanup ignores an exhausted/canceled work
		// budget. A published store is NEVER a rollback/cleanup target.
		if x.stage != "" {
			if releaseErr := x.release(); releaseErr != nil {
				x.r.ReleaseHealthy = false
				err = errors.Join(err, releaseErr)
			}
			if !x.published {
				if cleanupErr := x.cleanup(); cleanupErr != nil {
					x.r.CleanupHealthy = false
					err = errors.Join(err, cleanupErr)
				}
			}
		}
		switch {
		case !x.r.ReleaseHealthy || !x.r.CleanupHealthy || x.r.Effects.Parents == "unconfirmed" || x.r.Effects.Publication == "unconfirmed" || x.published && x.r.Effects.Durability != "confirmed":
			x.r.Outcome = "unknown"
		case err == nil && x.published:
			x.r.Outcome = "succeeded"
		case x.published || x.r.ParentsCreated > 0:
			x.r.Outcome = "partial"
		default:
			x.r.Outcome = "failed"
		}
		result, err = x.r, attachmentError(err)
	}()
	// All bounded source Git probes occur before the owned private lease.
	fresh, err := captureReviewedInitialize(x.g, e.source, e.dataRoot)
	if err != nil {
		return x.r, err
	}
	if !reflect.DeepEqual(fresh, e) {
		return x.r, ErrAttachmentConsentChanged
	}
	if err = x.parents(); err != nil {
		return x.r, err
	}
	if err = x.staging(); err != nil {
		return x.r, err
	}
	if err = x.call(true, "publish", e.summary.StoreRoot); err != nil {
		return x.r, err
	}
	if err = e.check(x.g, x.nodes, true); err != nil {
		return x.r, err
	}
	if err = x.verify(); err != nil {
		return x.r, err
	}
	x.r.Effects.Publication = "unconfirmed"
	err = x.f.rename(x.stage, e.summary.StoreRoot)
	if err != nil {
		if errors.Is(err, syscall.EEXIST) || errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EINVAL) || errors.Is(err, ErrAttachmentBlocked) {
			x.r.Effects.Publication = "not_published"
		}
		return x.r, err
	}
	// Successful rename makes the final path a release CANDIDATE immediately:
	// cancellation/exhaustion must not lose the owned lock or authorize tree
	// cleanup. Retain the original staged identity in owned[0]; release still
	// checks that identity and the token before touching the candidate lock.
	x.published, x.stage = true, e.summary.StoreRoot
	x.r.Effects.Durability = "unconfirmed"
	if x.f.afterRename != nil {
		x.f.afterRename(x.g)
	}
	// Ownership bookkeeping is a fixed one-node check, not verification and
	// not a new/reset execution budget. Later verification/durability remain
	// subject to the original canceled or exhausted meter.
	if err = x.stageOwned(); err != nil {
		return x.r, err
	}
	x.r.Effects.Publication = "confirmed"
	if err = x.call(false, "publish", x.stage); err != nil {
		return x.r, err
	}
	if err = e.check(x.g, x.nodes, false); err != nil {
		return x.r, err
	}
	if err = x.call(true, "verify", x.stage); err != nil {
		return x.r, err
	}
	if err = x.verify(); err != nil {
		return x.r, err
	}
	if err = x.call(false, "verify", x.stage); err != nil {
		return x.r, err
	}
	if err = x.syncDir(e.summary.DataRoot); err != nil {
		return x.r, err
	}
	if err = x.g.spend(0); err != nil {
		return x.r, err
	}
	x.r.Effects.Durability = "confirmed"
	return x.r, nil
}

func (x *reviewedInitializeExecution) call(before bool, event, path string) error {
	fn := x.f.after
	if before {
		fn = x.f.before
	}
	if fn != nil {
		if err := fn(event, path); err != nil {
			return err
		}
	}
	if event == "cleanup" || event == "release" {
		return nil
	}
	return x.g.spend(1)
}

func (x *reviewedInitializeExecution) syncDir(path string) error {
	if err := x.call(true, "sync", path); err != nil {
		return err
	}
	if err := x.e.check(x.g, x.nodes, !x.published); err != nil {
		return err
	}
	if x.stage != "" {
		if err := x.ownedFence(); err != nil {
			return err
		}
	}
	f, err := guardOpen(path)
	if err != nil {
		return err
	}
	err = x.f.sync(f)
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return x.call(false, "sync", path)
}

func (x *reviewedInitializeExecution) parents() error {
	x.r.Effects.Parents = "confirmed" // also correct when no parents are needed
	for _, path := range x.e.summary.Parents {
		if err := x.call(true, "parent", path); err != nil {
			return err
		}
		if err := x.e.check(x.g, x.nodes, true); err != nil {
			return err
		}
		if err := os.Mkdir(path, 0700); err != nil {
			return err // in particular, EEXIST is NOT adoption consent
		}
		x.r.ParentsCreated++
		n, err := reviewedNode(x.g, path)
		if err != nil || !n.mode.IsDir() || n.mode.Perm() != 0700 {
			x.r.Effects.Parents = "unconfirmed"
			return ErrAttachmentConsentChanged
		}
		x.nodes[path] = n // only our single successful mkdir, before callbacks
		if err = x.call(false, "parent", path); err != nil {
			x.r.Effects.Parents = "unconfirmed"
			return err
		}
		if err = x.e.check(x.g, x.nodes, true); err != nil {
			x.r.Effects.Parents = "unconfirmed"
			return err
		}
		if err = x.syncDir(path); err != nil {
			x.r.Effects.Parents = "unconfirmed"
			return err
		}
		if err = x.syncDir(filepath.Dir(path)); err != nil {
			x.r.Effects.Parents = "unconfirmed"
			return err
		}
	}
	return nil
}

func (x *reviewedInitializeExecution) record(rel string) error {
	n, err := reviewedNode(x.g, filepath.Join(x.stage, rel))
	if err != nil || n.identity == "" {
		return ErrAttachmentConsentChanged
	}
	x.owned = append(x.owned, reviewedInitializeOwned{rel, n})
	return nil
}

func (x *reviewedInitializeExecution) staging() error {
	if err := x.call(true, "stage", x.e.summary.DataRoot); err != nil {
		return err
	}
	if err := x.e.check(x.g, x.nodes, true); err != nil {
		return err
	}
	x.r.Effects.Staging = "unconfirmed"
	stage, err := os.MkdirTemp(x.e.summary.DataRoot, ".ygg-initialize-")
	if err != nil {
		return err
	}
	x.stage = stage
	if err = x.record(""); err != nil {
		return err
	}
	var token [32]byte
	if _, err = rand.Read(token[:]); err != nil {
		return err
	}
	x.lockToken = hex.EncodeToString(token[:]) + "\n"
	if err = x.file("lock", x.lockToken); err != nil {
		return err
	}
	if err = x.call(false, "stage", x.stage); err != nil {
		return err
	}
	for _, rel := range reviewedInitializeDirs()[1:] {
		if err = x.g.spend(1); err != nil {
			return err
		}
		if err = x.ownedFence(); err != nil {
			return err
		}
		if err = os.Mkdir(filepath.Join(x.stage, rel), 0700); err != nil {
			return err
		}
		if err = x.record(rel); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(x.e.files))
	for rel := range x.e.files {
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		if err = x.file(rel, x.e.files[rel]); err != nil {
			return err
		}
	}
	if err = x.verify(); err != nil {
		return err
	}
	dirs := reviewedInitializeDirs()
	for i := len(dirs) - 1; i >= 0; i-- {
		if err = x.syncDir(filepath.Join(x.stage, dirs[i])); err != nil {
			return err
		}
	}
	x.r.Effects.Staging = "confirmed"
	return nil
}

func (x *reviewedInitializeExecution) file(rel, body string) error {
	path := filepath.Join(x.stage, rel)
	if err := x.call(true, "stagefile", path); err != nil {
		return err
	}
	if err := x.ownedFence(); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	// Capture from the exclusive handle even if writing or syncing fails.
	st, err := f.Stat()
	if err == nil {
		var id string
		id, err = guardIdentity(st)
		if err == nil {
			x.owned = append(x.owned, reviewedInitializeOwned{rel, reviewedAttachNode{identity: id, mode: st.Mode()}})
		}
	}
	if err == nil {
		var n int
		n, err = x.f.write(f, []byte(body))
		if err == nil && n != len(body) {
			err = io.ErrShortWrite
		}
	}
	if err == nil {
		err = x.call(true, "sync", path)
	}
	if err == nil {
		err = x.f.sync(f)
	}
	if err == nil {
		err = x.call(false, "sync", path)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return x.call(false, "stagefile", path)
}

// Fixed recorded identities include every stage ancestor; never follow a
// replaced stage or parent when verifying, releasing, or cleaning scratch.
func (x *reviewedInitializeExecution) ownedFence() error {
	if err := x.e.check(x.g, x.nodes, !x.published); err != nil {
		return err
	}
	for _, own := range x.owned {
		got, err := reviewedNode(x.g, filepath.Join(x.stage, own.rel))
		if err != nil || got != own.node {
			return ErrAttachmentConsentChanged
		}
	}
	return nil
}

func (x *reviewedInitializeExecution) verify() error {
	if err := x.ownedFence(); err != nil {
		return err
	}
	if len(x.owned) != len(reviewedInitializeDirs())+len(x.e.files)+1 {
		return ErrAttachmentConsentChanged
	}
	for _, own := range x.owned {
		path := filepath.Join(x.stage, own.rel)
		st, err := x.g.lstat(path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if own.node.mode.IsDir() {
			mode = 0700
		}
		if err = guardOwned(st, mode, !own.node.mode.IsDir()); err != nil {
			return err
		}
		if own.node.mode.IsDir() {
			entries, err := x.g.entries(path)
			if err != nil {
				return err
			}
			count := 0
			for _, child := range x.owned {
				if child.rel != "" && filepath.Dir(child.rel) == filepath.Clean(own.rel) {
					count++
				}
			}
			if len(entries) != count {
				return ErrAttachmentConsentChanged
			}
		} else {
			want := x.e.files[own.rel]
			if own.rel == "lock" {
				want = x.lockToken
			}
			b, id, err := x.g.read(path, len(want)+1, true)
			if err != nil || id != own.node.identity || string(b) != want {
				return ErrAttachmentConsentChanged
			}
		}
	}
	return nil
}

// Cleanup has a separate fixed bound (14 owned nodes), not a reset work meter.
// This fence uses no preview context, subprocess, recursive traversal or body.
func (x *reviewedInitializeExecution) cleanupFence() error {
	for path, want := range x.nodes {
		st, err := os.Lstat(path)
		if want.identity == "" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		id, err := guardIdentity(st)
		if err != nil || id != want.identity || st.Mode() != want.mode {
			return ErrAttachmentConsentChanged
		}
	}
	return x.stageOwned()
}

// stageOwned is also used immediately after successful publication, when the
// work context/meter may already be exhausted. It never reads a tree or body.
func (x *reviewedInitializeExecution) stageOwned() error {
	if len(x.owned) == 0 || x.stage == "" {
		return ErrAttachmentConsentChanged
	}
	st, err := os.Lstat(x.stage)
	if err != nil {
		return err
	}
	id, err := guardIdentity(st)
	if err != nil || id != x.owned[0].node.identity || st.Mode() != x.owned[0].node.mode {
		return ErrAttachmentConsentChanged
	}
	return nil
}

func (x *reviewedInitializeExecution) release() error {
	var lock *reviewedInitializeOwned
	for i := range x.owned {
		if x.owned[i].rel == "lock" {
			lock = &x.owned[i]
		}
	}
	if lock == nil {
		return nil // exclusive lock creation was never successful
	}
	path := filepath.Join(x.stage, "lock")
	if err := x.call(true, "release", path); err != nil {
		return err
	}
	if err := x.cleanupFence(); err != nil {
		return err
	}
	// All intermediate lock ancestors are covered by the fixed root fence.
	f, err := guardOpen(path)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err == nil {
		id, e := guardIdentity(st)
		if e != nil || id != lock.node.identity || st.Mode() != lock.node.mode {
			err = ErrAttachmentConsentChanged
		}
		if err == nil {
			err = guardOwned(st, 0600, true)
		}
	}
	if err == nil {
		b, e := io.ReadAll(io.LimitReader(f, int64(len(x.lockToken)+1)))
		if e != nil || string(b) != x.lockToken {
			err = ErrAttachmentConsentChanged
		}
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	// Recheck the pathname as well as the opened handle before unlinking. A
	// replaced lock is not ours even if the old handle still has our token.
	if err = x.cleanupFence(); err != nil {
		return err
	}
	st, err = os.Lstat(path)
	if err != nil {
		return err
	}
	id, err := guardIdentity(st)
	if err != nil || id != lock.node.identity || st.Mode() != lock.node.mode {
		return ErrAttachmentConsentChanged
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	if err = x.call(false, "release", path); err != nil {
		return err
	}
	// Removing the temporary lock must itself become durable, even when the
	// caller canceled after publication. This finite sync ignores its context.
	f, err = guardOpen(x.stage)
	if err != nil {
		return err
	}
	err = x.f.sync(f)
	return errors.Join(err, f.Close())
}

func (x *reviewedInitializeExecution) cleanup() error {
	if err := x.call(true, "cleanup", x.stage); err != nil {
		return err
	}
	if err := x.cleanupFence(); err != nil {
		return err
	}
	// Reverse creation order, checking each identity and its owned ancestors.
	// Remove, never RemoveAll: unexpected foreign children remain untouched.
	for i := len(x.owned) - 1; i >= 0; i-- {
		own := x.owned[i]
		if own.rel == "lock" {
			// Release may have failed; do not erase an unverified/foreign lock.
			if _, err := os.Lstat(filepath.Join(x.stage, "lock")); os.IsNotExist(err) {
				continue
			}
			return ErrAttachmentConsentChanged
		}
		for _, parent := range x.owned[:i+1] {
			if !parent.node.mode.IsDir() {
				continue
			}
			st, err := os.Lstat(filepath.Join(x.stage, parent.rel))
			if err != nil {
				return err
			}
			id, err := guardIdentity(st)
			if err != nil || id != parent.node.identity || st.Mode() != parent.node.mode {
				return ErrAttachmentConsentChanged
			}
		}
		path := filepath.Join(x.stage, own.rel)
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		id, err := guardIdentity(st)
		if err != nil || id != own.node.identity || st.Mode() != own.node.mode {
			return ErrAttachmentConsentChanged
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	return x.call(false, "cleanup", x.stage)
}
