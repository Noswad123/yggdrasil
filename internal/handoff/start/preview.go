package start

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/worktree"
)

var operationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Preview is the production Mac producer boundary. Linux development tests use
// the unexported planner only with positively owned synthetic repositories.
// It never calls lifecycle apply, source capture, SSH, payload or store writers.
func Preview(ctx context.Context, p Profile, args Args) (PreviewPlan, error) {
	if err := validateInputs(ctx, p, args); err != nil {
		return PreviewPlan{}, err
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return PreviewPlan{}, ErrUnsupported
	}
	return preview(ctx, p, args)
}

func validateInputs(ctx context.Context, p Profile, args Args) error {
	if ctx == nil {
		return ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if !operationID.MatchString(args.OperationID) {
		return ErrRequest
	}
	for _, text := range []string{args.Branch, args.Base} {
		if text == "" || len(text) > worktree.MaxPathBytes || !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) }) {
			return ErrRequest
		}
	}
	return nil
}

func preview(ctx context.Context, p Profile, args Args) (PreviewPlan, error) {
	return previewWithCheckpoint(ctx, p, args, nil)
}

// Private deterministic drift seam, never supplied by a profile or public caller.
func previewWithCheckpoint(ctx context.Context, p Profile, args Args, checkpoint func()) (PreviewPlan, error) {
	return previewVersioned(ctx, p, args, PreviewVersionV2, checkpoint)
}

// Historical v1 reviews retain their original encoding and effects. Only fresh
// v2 previews may authorize operation-root preparation.
func refreshPreview(ctx context.Context, p Profile, plan PreviewPlan) (PreviewPlan, error) {
	return previewVersioned(ctx, p, Args{OperationID: plan.OperationID, Branch: plan.Worktree.Branch, Base: plan.Source.BaseCommit}, plan.Version, nil)
}

func previewVersioned(ctx context.Context, p Profile, args Args, version int, checkpoint func()) (PreviewPlan, error) {
	if err := validateInputs(ctx, p, args); err != nil {
		return PreviewPlan{}, err
	}
	if version != Version && version != PreviewVersionV2 {
		return PreviewPlan{}, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Own slices before calling native components; input stability during this
	// copy remains a normal caller requirement, not a concurrent mutation lock.
	owned, err := json.Marshal(p)
	if err != nil {
		return PreviewPlan{}, ErrProfile
	}
	p, err = DecodeProfile(owned)
	if err != nil {
		return PreviewPlan{}, err
	}
	profileDigest, _ := p.Digest()
	policyDigest, _ := p.PolicyDigest()
	for _, root := range []string{p.SourceDir, p.WorktreeParent, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot} {
		physical, err := worktree.CanonicalPath(root)
		if err != nil || physical != root {
			return PreviewPlan{}, ErrSource
		}
	}
	initial, err := worktree.Discover(ctx, p.SourceDir)
	if err != nil {
		return PreviewPlan{}, ErrSource
	}
	source, err := selectedCheckout(initial, p.SourceDir)
	if err != nil {
		return PreviewPlan{}, err
	}
	if initial.Repository.SourceDir != p.SourceDir {
		return PreviewPlan{}, ErrSource
	}
	target := filepath.Join(p.WorktreeParent, "handoff-"+args.OperationID)
	for _, root := range []string{p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot} {
		if profileOverlap(root, initial.Repository.CommonDir) || profileOverlap(root, initial.Repository.GitDir) || profileOverlap(root, target) {
			return PreviewPlan{}, ErrProfile
		}
	}
	if profileOverlap(target, p.SourceDir) || profileOverlap(target, initial.Repository.CommonDir) || profileOverlap(target, initial.Repository.GitDir) {
		return PreviewPlan{}, ErrProfile
	}
	if err := cleanSource(ctx, initial.Repository); err != nil {
		return PreviewPlan{}, err
	}
	head, err := worktree.ResolveBase(ctx, initial.Repository, "HEAD")
	if err != nil {
		return PreviewPlan{}, ErrSource
	}
	base, err := worktree.ResolveBase(ctx, initial.Repository, args.Base)
	if err != nil {
		return PreviewPlan{}, ErrSource
	}
	// Local creation checks out the entire base, not just the exported files.
	if err := checkoutProcessing(ctx, initial.Repository, base); err != nil {
		return PreviewPlan{}, err
	}
	files, treeDigest, err := committedSelection(ctx, initial.Repository, base, p.Policy.Paths)
	if err != nil {
		return PreviewPlan{}, err
	}
	params, _ := json.Marshal(worktree.CreateParams{BranchMode: "new", Branch: args.Branch, Base: base, Path: target})
	request := worktree.Request{Version: worktree.Version, RequestID: "handoff-preview-" + args.OperationID,
		Action: "create", SourceDir: p.SourceDir, OperationID: args.OperationID, Params: params}
	response := (worktree.Engine{StateRoot: p.LifecycleStateRoot, DataRoot: p.LifecycleDataRoot}).Handle(ctx, request)
	if response.Error != nil || response.Historical || response.Disposition != "preview" || response.Plan == nil || response.Receipt != nil || response.PresentationReceipt != nil {
		return PreviewPlan{}, ErrLifecycle
	}
	lifecycle := *response.Plan
	if lifecycle.Action != "create" || lifecycle.OperationID != args.OperationID || lifecycle.SourceDir != p.SourceDir || lifecycle.RepoID != initial.Repository.ID || lifecycle.BaseCommit != base || lifecycle.Branch != args.Branch || lifecycle.BranchMode != "new" || lifecycle.Path != target || lifecycle.Digest == "" || len(lifecycle.Evidence) == 0 {
		return PreviewPlan{}, ErrLifecycle
	}
	var rootEffect *RootCreationEffect
	if version == PreviewVersionV2 {
		rootEffect, err = observeOperationRoot(ctx, p, initial.Repository)
		if err != nil {
			return PreviewPlan{}, err
		}
	}
	if checkpoint != nil {
		checkpoint()
	}
	// Refresh source observations after lifecycle's independent registry/plan
	// observation. A preview is still only a sample, not a reservation or snapshot.
	fresh, err := worktree.Discover(ctx, p.SourceDir)
	if err != nil {
		return PreviewPlan{}, ErrStale
	}
	current, err := selectedCheckout(fresh, p.SourceDir)
	if err != nil {
		return PreviewPlan{}, ErrStale
	}
	if fresh.Repository != initial.Repository || fresh.Revision != initial.Revision || current.CheckoutRef != source.CheckoutRef {
		return PreviewPlan{}, ErrStale
	}
	if err := cleanSource(ctx, fresh.Repository); err != nil {
		return PreviewPlan{}, err
	}
	currentHead, err := worktree.ResolveBase(ctx, fresh.Repository, "HEAD")
	if err != nil || currentHead != head {
		return PreviewPlan{}, ErrStale
	}
	currentBase, err := worktree.ResolveBase(ctx, fresh.Repository, args.Base)
	if err != nil || currentBase != base {
		return PreviewPlan{}, ErrStale
	}
	if err := checkoutProcessing(ctx, fresh.Repository, base); err != nil {
		return PreviewPlan{}, err
	}
	_, currentTree, err := committedSelection(ctx, fresh.Repository, base, p.Policy.Paths)
	if err != nil || currentTree != treeDigest {
		return PreviewPlan{}, ErrStale
	}
	if version == PreviewVersionV2 {
		held, err := holdOperationRoot(ctx, p, fresh.Repository, rootEffect)
		if err != nil {
			return PreviewPlan{}, err
		}
		if err := held.Close(); err != nil {
			return PreviewPlan{}, err
		}
	}
	result := PreviewPlan{Contract: PreviewContract, Version: Version, Disposition: "preview_only", OperationID: args.OperationID,
		ProfileID: p.ID, ProfileRevision: p.Revision, ProfileDigest: profileDigest, PolicyDigest: policyDigest,
		Source:        SourceProof{RepoID: initial.Repository.ID, SourceDir: p.SourceDir, CheckoutRef: source.CheckoutRef, InventoryRevision: initial.Revision, Head: head, BaseCommit: base, TreeDigest: treeDigest},
		OperationRoot: p.OperationRoot, Remote: p.Remote, Worktree: lifecycle, Files: files,
		Warnings: []string{"This preview performs no effects. Local execution requires separate current-plan confirmation; SSH is unavailable.",
			"Profile/policy hashes and plan IDs are intent, not current source approval or a reservation.",
			"Git committed metadata is not captured checkout bytes; filters/platform behavior require later actual-byte verification.",
			"Lifecycle preview can read operational registry/receipt/preferences metadata; repository-local Git config is not a sandbox.",
			"Future Git creation may run configured hooks/filters and private attachment is a separate consent stage."}}
	if version == PreviewVersionV2 {
		result.Contract, result.Version, result.RootCreation = PreviewContractV2, PreviewVersionV2, rootEffect
		result.Warnings = append(result.Warnings, "Confirmed local execution also creates exactly the missing private operation-storage directories listed in root_creation_effect; preview and readiness create nothing.")
	}
	// Freeze all nested slices/raw evidence returned by the lifecycle adapter.
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > MaxPreviewBytes {
		return PreviewPlan{}, ErrBounds
	}
	if json.Unmarshal(encoded, &result) != nil {
		return PreviewPlan{}, ErrLifecycle
	}
	sum := sha256.Sum256(encoded)
	result.Digest = hex.EncodeToString(sum[:])
	encoded, err = json.Marshal(result)
	if err != nil || len(encoded) > MaxPreviewBytes {
		return PreviewPlan{}, ErrBounds
	}
	return result, nil
}

func selectedCheckout(snapshot worktree.Snapshot, path string) (worktree.Checkout, error) {
	var found *worktree.Checkout
	for i := range snapshot.Checkouts {
		entry := &snapshot.Checkouts[i]
		if entry.Path == path {
			if found != nil || !entry.Available || entry.Bare || entry.Prunable || entry.CheckoutRef == "" {
				return worktree.Checkout{}, ErrSource
			}
			found = entry
		}
	}
	if found == nil {
		return worktree.Checkout{}, ErrSource
	}
	return *found, nil
}
