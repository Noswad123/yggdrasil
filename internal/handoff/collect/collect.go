package collect

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/worktree"
)

type Result struct {
	Contract      string           `json:"contract"`
	Version       int              `json:"version"`
	Disposition   string           `json:"disposition"`
	OperationID   string           `json:"operation_id"`
	CaptureID     string           `json:"capture_id"`
	SourceApplied bool             `json:"source_applied"`
	Recovery      *RecoveryReceipt `json:"recovery"`
	Review        *Report          `json:"review"`
}

// These seams are private and per-call, solely for fixtures. Public recovery has
// no platform override, caller-supplied reader, observer or storage qualifier.
type collectDeps struct {
	openReady    func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error)
	retain       func(context.Context, string, RecoverySpec, io.ReadCloser) (RecoveryReceipt, error)
	checkStorage func(context.Context, string) (storageproof.Info, error)
	free         func(string) (uint64, error)
	openStream   func(StreamRef) (io.ReadCloser, error)
	discover     func(context.Context, string) (worktree.Snapshot, error)
	registry     func(context.Context, worktree.Engine, string) (worktree.RegistryState, error)
	inspectRoot  func(string) (capture.RootRef, error)
	observe      func(context.Context, capture.Selection, capture.Approval) ([]handoff.Observation, error)
}

func defaultCollectDeps() collectDeps {
	return collectDeps{openReady: start.OpenLocalReady, retain: Retain, checkStorage: storageproof.Check, free: storageproof.FreeBytes, openStream: openCollectStream, discover: worktree.Discover, registry: worktree.ObserveRegistry, inspectRoot: capture.InspectRoot, observe: capture.ObserveAffected}
}

func collectConfirmed(ctx context.Context, in Inputs, confirm string, ack, quiescent bool) (IntentPreview, error) {
	if ctx == nil {
		return IntentPreview{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return IntentPreview{}, err
	}
	p, err := Preview(in)
	if err != nil {
		return IntentPreview{}, err
	}
	if !ack || !quiescent || confirm == "" {
		return IntentPreview{}, ErrApproval
	}
	if confirm != p.Digest {
		return IntentPreview{}, ErrStale
	}
	return p, nil
}

func Recover(ctx context.Context, in Inputs, confirmPreview string, acknowledge, quiescent bool) (Result, error) {
	if _, err := collectConfirmed(ctx, in, confirmPreview, acknowledge, quiescent); err != nil {
		return refusedCollect(in), err
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return refusedCollect(in), ErrUnsupported
	}
	return recoverCollect(ctx, in, confirmPreview, acknowledge, quiescent, defaultCollectDeps())
}

func refusedCollect(in Inputs) Result {
	// Do not echo unvalidated caller strings into a bounded public failure result.
	r := Result{Contract: "ygg.handoff.collect-result.v1", Version: 1, Disposition: "refused"}
	if collectUUID.MatchString(in.OperationID) {
		r.OperationID = in.OperationID
	}
	if collectUUID.MatchString(in.Collection.CaptureID) {
		r.CaptureID = in.Collection.CaptureID
	}
	return r
}

func recoverCollect(ctx context.Context, in Inputs, confirm string, ack, quiescent bool, d collectDeps) (Result, error) {
	r := refusedCollect(in)
	p, err := collectConfirmed(ctx, in, confirm, ack, quiescent)
	if err != nil {
		return r, err
	}
	roots := append(collectRoots(in.Profile), in.RecoveryRoot)
	if err := collectPhysicalRoots(roots); err != nil {
		return r, err
	}
	// Snapshot bounded, validated mutable slices before any dependency is called.
	in.Profile.Policy.Paths = append([]string{}, in.Profile.Policy.Paths...)
	in.Profile.Policy.Excluded = append([]string{}, in.Profile.Policy.Excluded...)
	in.Policy.Paths = append([]string{}, in.Policy.Paths...)
	in.Policy.Excluded = append([]string{}, in.Policy.Excluded...)
	in.Collection.Files = append([]handoff.File{}, in.Collection.Files...)
	in.Collection.Changes = append([]handoff.Change{}, in.Collection.Changes...)
	receipt := *in.LocalReady.PayloadReceipt
	in.LocalReady.PayloadReceipt = &receipt
	if d.openReady == nil || d.retain == nil || d.checkStorage == nil || d.free == nil || d.openStream == nil {
		return r, ErrRequest
	}
	ready, err := d.openReady(ctx, in.Profile, in.OperationID, in.LocalReady, true)
	if err != nil {
		if ready != nil && ready.Retained != nil {
			_ = ready.Retained.Close()
		}
		return r, errors.Join(ErrLocalReady, safeError(err))
	}
	if ready == nil || ready.Retained == nil {
		return r, ErrLocalReady
	}
	base := ready.Retained.Manifest()
	proof := ready.Checkout
	a := handoff.Approval{Approved: true, Digest: p.PolicyDigest, Paths: in.Policy.Paths}
	validation := in.Collection.ValidateAgainst(base, a)
	if base.OperationID != in.OperationID || base.WorkspaceID != ready.Expected.WorkspaceID || base.Incarnation != ready.Expected.Incarnation || ready.Expected.OperationID != in.OperationID || base.PolicyDigest != ready.Expected.PolicyDigest || proof.Path != in.LocalReady.WorktreePath {
		validation = errors.Join(validation, ErrStale)
	}
	// No blob reads. Consume the baseline handle BEFORE storage, stream open, or
	// new recovery effects, including on validation refusal.
	closeErr := ready.Retained.Close()
	if validation != nil {
		return r, errors.Join(ErrPolicy, safeError(validation))
	}
	if closeErr != nil {
		return r, ErrLocalReady
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if err := collectPhysicalRoots(roots); err != nil {
		return r, err
	}
	if err := privateCollectRoot(in.RecoveryRoot); err != nil {
		return r, err
	}
	rootBefore, err := os.Lstat(in.RecoveryRoot)
	if err != nil {
		return r, ErrStorage
	}
	info, err := d.checkStorage(ctx, in.RecoveryRoot)
	if err != nil || (info.Filesystem != "apfs" && info.Filesystem != "hfs") || !filepath.IsAbs(info.Mount) || len(info.PhysicalDisks) == 0 || len(info.PhysicalDisks) > storageproof.MaxStores {
		return r, ErrStorage
	}
	free, err := d.free(in.RecoveryRoot)
	// Sampled headroom, not a reservation or atomic capacity claim.
	if err != nil || free < 2<<30 {
		return r, ErrStorage
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if !sameCollectRoot(in.RecoveryRoot, rootBefore) {
		return r, ErrStorage
	}
	if err := collectPhysicalRoots(roots); err != nil {
		return r, err
	}
	stream, err := d.openStream(in.Stream)
	if err != nil {
		if stream != nil {
			_ = stream.Close()
		}
		return r, errors.Join(ErrFile, safeError(err))
	}
	if stream == nil {
		return r, ErrFile
	}
	if err := ctx.Err(); err != nil {
		_ = stream.Close()
		return r, err
	}
	if !sameCollectRoot(in.RecoveryRoot, rootBefore) {
		_ = stream.Close()
		return r, ErrStorage
	}
	if err := collectPhysicalRoots(roots); err != nil {
		_ = stream.Close()
		return r, err
	}
	rr, err := d.retain(ctx, in.RecoveryRoot, RecoverySpec{Baseline: base, Collection: in.Collection, Approval: a}, stream)
	// Retain owns stream on every path. Never retry close, replay or delete.
	if rr.Contract != "" {
		r.Recovery = &rr
	}
	if err != nil {
		if rr.Disposition == "partial" || rr.Disposition == "publication_unknown" {
			r.Disposition = rr.Disposition
		}
		return r, errors.Join(ErrRecovery, safeError(err))
	}
	if !matchingRecovery(rr, p, in, base) {
		r.Disposition = "publication_unknown"
		return r, ErrRecoveryPublication
	}
	return finishCollect(ctx, r, in, base, proof, p.PolicyDigest, d)
}

func finishCollect(ctx context.Context, r Result, in Inputs, base handoff.Export, proof start.CheckoutProof, policyDigest string, d collectDeps) (Result, error) {
	a := handoff.Approval{Approved: true, Digest: policyDigest, Paths: in.Policy.Paths}
	r.Disposition = "recovery_verified_local_unknown"
	observations, reason, err := observeCollect(ctx, in, proof, policyDigest, d)
	if err != nil {
		observations = make([]handoff.Observation, len(in.Collection.Changes))
		for i, c := range in.Collection.Changes {
			observations[i] = handoff.Observation{Path: c.Path, State: handoff.Unknown}
		}
	}
	report, reviewErr := buildCollectReport(base, in.Collection, a, observations, reason)
	if report != nil {
		r.Review = report
	}
	if err != nil {
		return r, errors.Join(ErrLocalReview, ErrUnknown, safeError(reviewErr))
	}
	if reviewErr != nil {
		if errors.Is(reviewErr, ErrConflict) {
			r.Disposition = "recovery_verified_conflicts"
			return r, ErrConflict
		}
		return r, errors.Join(ErrLocalReview, ErrUnknown, safeError(reviewErr))
	}
	r.Disposition = "recovery_verified_review_clean"
	return r, nil
}

func matchingRecovery(r RecoveryReceipt, p IntentPreview, in Inputs, base handoff.Export) bool {
	m, err := ReturnExport(RecoverySpec{Baseline: base, Collection: in.Collection, Approval: handoff.Approval{Approved: true, Digest: p.PolicyDigest, Paths: in.Policy.Paths}})
	if err != nil {
		return false
	}
	md, _ := m.Digest()
	return r.Contract == "ygg.handoff.recovery.v1" && r.Disposition == "verified" && r.OperationID == in.OperationID && r.WorkspaceID == base.WorkspaceID && r.Incarnation == base.Incarnation && r.CaptureID == in.Collection.CaptureID && r.Directory == p.RecoveryDirectory && r.BaselineDigest == in.Collection.BaselineDigest && r.CollectionDigest == p.CollectionDigest && r.PolicyDigest == p.PolicyDigest && r.ManifestDigest == md && r.Files == p.Files && r.Bytes == p.Bytes
}

func privateCollectRoot(root string) error {
	physical, err := filepath.EvalSymlinks(root)
	if err != nil || physical != root {
		return ErrStorage
	}
	s, err := os.Lstat(root)
	if err != nil || !s.IsDir() || s.Mode().Perm() != 0700 || s.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return ErrStorage
	}
	t, ok := s.Sys().(*syscall.Stat_t)
	if !ok || t.Uid != uint32(os.Geteuid()) {
		return ErrStorage
	}
	return nil
}

func sameCollectRoot(root string, before os.FileInfo) bool {
	if privateCollectRoot(root) != nil {
		return false
	}
	after, err := os.Lstat(root)
	return err == nil && os.SameFile(before, after) && before.Mode() == after.Mode()
}

func checkoutMatches(ctx context.Context, in Inputs, p start.CheckoutProof, d collectDeps) error {
	if d.discover == nil || d.registry == nil || !collectUUID.MatchString(p.CheckoutID) || p.RepoID == "" || p.NamespaceID == "" || p.CheckoutRef == "" || p.Branch == "" || p.BaseCommit == "" {
		return ErrLocalReview
	}
	s, err := d.discover(ctx, p.Path)
	if err != nil || ctx.Err() != nil || s.Repository.ID != p.RepoID {
		return ErrLocalReview
	}
	registry, err := d.registry(ctx, worktree.Engine{StateRoot: in.Profile.LifecycleStateRoot, DataRoot: in.Profile.LifecycleDataRoot}, p.Path)
	if err != nil || ctx.Err() != nil || registry.RepoID != p.RepoID || registry.NamespaceID != p.NamespaceID {
		return ErrLocalReview
	}
	registered := false
	for _, entry := range registry.Entries {
		if entry.ID == p.CheckoutID {
			if entry.Retired || entry.OperationID != in.OperationID || entry.RegistrationOperationID != "" || entry.OriginKind != "" || entry.Path != p.Path || entry.CheckoutRef != p.CheckoutRef || entry.Branch != p.Branch || entry.Head != p.BaseCommit {
				return ErrLocalReview
			}
			registered = true
		}
	}
	if !registered {
		return ErrLocalReview
	}
	found := false
	for _, c := range s.Checkouts {
		if c.Path == p.Path {
			if found || !c.Available || c.Main || c.Bare || c.Detached || c.Prunable || c.CheckoutRef != p.CheckoutRef || c.Branch != p.Branch || c.Head != p.BaseCommit || (c.CheckoutID != nil && *c.CheckoutID != p.CheckoutID) {
				return ErrLocalReview
			}
			found = true
		}
	}
	if !found {
		return ErrLocalReview
	}
	return nil
}

func observeCollect(ctx context.Context, in Inputs, p start.CheckoutProof, digest string, d collectDeps) ([]handoff.Observation, string, error) {
	if ctx.Err() != nil || checkoutMatches(ctx, in, p, d) != nil {
		return nil, "checkout_changed", ErrLocalReview
	}
	if d.inspectRoot == nil || d.observe == nil {
		return nil, "local_unavailable", ErrLocalReview
	}
	root, err := d.inspectRoot(p.Path)
	if err != nil || root.Path != p.Path {
		return nil, "local_unavailable", ErrLocalReview
	}
	paths := make([]string, len(in.Collection.Changes))
	for i, c := range in.Collection.Changes {
		paths[i] = c.Path
	}
	selected := capture.Selection{Root: root, Paths: paths, Excluded: in.Policy.Excluded}
	a := capture.Approval{Approved: true, Root: root, PolicyDigest: digest, Paths: paths, Excluded: in.Policy.Excluded}
	// The capture selection contract is nonempty. A no-change collection still
	// requires both full lineage fences, but has no leaf observations to acquire.
	observations := []handoff.Observation{}
	if len(paths) > 0 {
		observations, err = d.observe(ctx, selected, a)
	}
	if err != nil {
		return nil, "local_unavailable", ErrLocalReview
	}
	if checkoutMatches(ctx, in, p, d) != nil {
		return nil, "checkout_changed", ErrLocalReview
	}
	final, err := d.inspectRoot(p.Path)
	if err != nil || final != root || ctx.Err() != nil {
		return nil, "checkout_changed", ErrLocalReview
	}
	return observations, "", nil
}
