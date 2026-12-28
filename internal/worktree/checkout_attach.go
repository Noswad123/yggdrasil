package worktree

import (
	"context"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"time"

	"yggdrasil/internal/store"
)

type CheckoutAttachPath struct{ Path, Kind, State string }
type CheckoutAttachSummary struct {
	Selection      DetailsSelection
	Paths          []CheckoutAttachPath
	Parents        []string
	ExcludeChanged bool
	ExcludeScope   string
	ExcludeParent  bool
	InitLifecycle  bool
	StateRoot      string
}
type CheckoutAttachResult struct {
	Selection           DetailsSelection
	Disposition         string
	MetadataInitialized bool
	MetadataUnconfirmed bool
	AttachmentAttempted bool
	AttachmentOutcome   string
	Attachment          AttachmentEffects
	ReleaseHealthy      bool
	ErrorCode           string
}

// Plans are process-local, one-shot review authority, not durable operations.
type CheckoutAttachPlan struct {
	roots     Engine
	summary   CheckoutAttachSummary
	raw       Snapshot
	ancestors map[string]string
	evidence  checkoutAttachEvidence
	store     *store.ReviewedAttachPlan
	used      *atomic.Bool
}
type checkoutAttachEvidence struct {
	ns                            Namespace
	manifest, pin, registry, seed StateFile
	uiPreferences                 StateFile
	stamp                         string
	registryState                 RegistryState
	recordCount                   int
}

func copyAttachSelection(s DetailsSelection) DetailsSelection {
	if s.CheckoutID != nil {
		id := *s.CheckoutID
		s.CheckoutID = &id
	}
	return s
}
func (p *CheckoutAttachPlan) Summary() CheckoutAttachSummary {
	if p == nil {
		return CheckoutAttachSummary{}
	}
	s := p.summary
	s.Selection = copyAttachSelection(s.Selection)
	s.Paths = append([]CheckoutAttachPath(nil), s.Paths...)
	s.Parents = append([]string(nil), s.Parents...)
	return s
}

// This reader does not acquire ownership and is also safe under the common lock.
func checkoutAttachRead(ctx context.Context, e Engine, repo Repository) (checkoutAttachEvidence, error) {
	var v checkoutAttachEvidence
	ns, m, pin, err := loadNamespace(e, repo)
	if err == ErrNamespaceAbsent {
		v.registryState = emptyRegistryView(repo.ID)
		seed, err := readPrivateFile(filepath.Join(e.StateRoot, repo.ID, "preferences.json"), maxPlacementPreferencesBytes)
		if err != nil && err != ErrOperationNotFound {
			return v, ErrStateBlocked
		}
		v.seed = seed
		return v, nil
	}
	if err != nil {
		return v, ErrStateBlocked
	}
	for _, leaf := range []struct {
		name  string
		limit int64
		file  *StateFile
	}{
		{"preferences.json", maxPlacementPreferencesBytes, &v.seed},
		{"ui-preferences.json", MaxUIPreferencesBytes, &v.uiPreferences},
	} {
		file, err := readPrivateFile(filepath.Join(ns.Root, leaf.name), leaf.limit)
		if err != nil && err != ErrOperationNotFound {
			return v, ErrStateBlocked
		}
		*leaf.file = file
	}
	reg, file, records, stamp, err := readRegistryScopeContext(ctx, ns)
	if err != nil {
		return v, ErrStateBlocked
	}
	for _, r := range records {
		if r.Intent.StateRoot != e.StateRoot || r.Intent.DataRoot != e.DataRoot || r.Status != "complete" || r.PendingPhase != "" {
			return v, ErrStateBlocked
		}
	}
	v.ns, v.manifest, v.pin, v.registry, v.stamp, v.registryState = ns, m, pin, file, stamp, reg
	v.recordCount = len(records)
	return v, nil
}

func checkoutAttachSelected(raw Snapshot, evidence checkoutAttachEvidence, s DetailsSelection) error {
	if raw.Repository.SourceDir != s.SourceDir || raw.Repository.CommonDir != s.CommonDir || raw.Repository.ID != s.RepositoryID {
		return ErrPlanChanged
	}
	view := projectRegistry(raw, evidence.registryState)
	source, target := false, false
	for _, c := range view.Checkouts {
		available := c.Available && !c.Bare && !c.Prunable && c.CheckoutRef != ""
		if c.Path == s.SourceDir && c.CheckoutRef == s.SourceReference && available {
			source = true
		}
		if c.Path == s.Path && c.CheckoutRef == s.CheckoutRef && available {
			target = s.CheckoutID == nil || c.CheckoutID != nil && *c.CheckoutID == *s.CheckoutID
		}
	}
	if !source || !target {
		return ErrPlanChanged
	}
	return nil
}

func (e Engine) PrepareCheckoutAttach(ctx context.Context, selection DetailsSelection) (*CheckoutAttachPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for _, p := range []string{selection.SourceDir, selection.CommonDir, selection.Path} {
		if !validPathInput(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, ErrStateBlocked
		}
	}
	if selection.RepositoryID == "" || selection.SourceReference == "" {
		return nil, ErrStateBlocked
	}
	e, raw, ancestors, err := ownerScope(ctx, e, selection.SourceDir)
	if err != nil {
		return nil, ErrStateBlocked
	}
	if _, err := ObserveNamespace(ctx, e, selection.SourceDir); err != nil && err != ErrNamespaceAbsent {
		return nil, err
	}
	v, err := checkoutAttachRead(ctx, e, raw.Repository)
	if err != nil {
		return nil, err
	}
	if err := checkoutAttachSelected(raw, v, selection); err != nil {
		return nil, err
	}
	if err := checkGitHookAvailability(raw.Repository); err != nil {
		return nil, err
	}
	sp, err := store.PrepareReviewedAttach(ctx, selection.Path, e.DataRoot)
	if err != nil {
		return nil, attachmentStateError(err)
	}
	s := sp.Summary()
	p := &CheckoutAttachPlan{roots: e, raw: raw, ancestors: ancestors, evidence: v, store: sp, used: new(atomic.Bool),
		summary: CheckoutAttachSummary{Selection: copyAttachSelection(selection), Parents: append([]string(nil), s.Parents...), ExcludeChanged: s.ExcludeChanged, ExcludeScope: s.ExcludeScope, ExcludeParent: s.ExcludeParent, InitLifecycle: v.ns.ID == "", StateRoot: e.StateRoot}}
	for _, path := range s.Paths {
		p.summary.Paths = append(p.summary.Paths, CheckoutAttachPath{path.Path, path.Kind, path.State})
	}
	if err := p.validate(ctx, false); err != nil {
		return nil, err
	}
	final, err := ObserveNamespace(ctx, e, selection.SourceDir)
	if v.ns.ID == "" {
		if err != ErrNamespaceAbsent {
			return nil, ErrPlanChanged
		}
	} else if err != nil || final != v.ns {
		return nil, ErrPlanChanged
	}
	return p, nil
}

func (p *CheckoutAttachPlan) validate(ctx context.Context, hookOwned bool) error {
	if ctx.Err() != nil || validateAncestors(p.ancestors) != nil {
		return ErrPlanChanged
	}
	_, raw, ancestors, err := ownerScope(ctx, p.roots, p.summary.Selection.SourceDir)
	if err != nil || !reflect.DeepEqual(ancestors, p.ancestors) || raw.Repository != p.raw.Repository || raw.Revision != p.raw.Revision {
		return ErrPlanChanged
	}
	v, err := checkoutAttachRead(ctx, p.roots, raw.Repository)
	if err != nil || !reflect.DeepEqual(v, p.evidence) {
		return ErrPlanChanged
	}
	if err := checkoutAttachSelected(raw, v, p.summary.Selection); err != nil {
		return err
	}
	if !hookOwned {
		if err := checkGitHookAvailability(raw.Repository); err != nil {
			return err
		}
	}
	if err := store.ValidateReviewedAttach(ctx, p.store); err != nil {
		return attachmentStateError(err)
	}
	return nil
}

func (e Engine) ApplyCheckoutAttach(ctx context.Context, p *CheckoutAttachPlan) (CheckoutAttachResult, error) {
	return e.applyCheckoutAttach(ctx, p, checkoutAttachHooks{})
}

// Fault seams are private, per call, and never retained in review authority.
type checkoutAttachHooks struct {
	owner                                            secureIOHooks
	beforeAttachment, afterAttachment, beforeRelease func()
}

func (e Engine) applyCheckoutAttach(ctx context.Context, p *CheckoutAttachPlan, hooks checkoutAttachHooks) (CheckoutAttachResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	r := CheckoutAttachResult{Disposition: "refused", AttachmentOutcome: "not_attempted", ReleaseHealthy: true}
	fail := func(err error) (CheckoutAttachResult, error) { r.ErrorCode = "checkout_attach_blocked"; return r, err }
	e, err := e.normalizedRoots()
	if err != nil || p == nil || e.StateRoot != p.roots.StateRoot || e.DataRoot != p.roots.DataRoot || p.used == nil || !p.used.CompareAndSwap(false, true) {
		return fail(ErrStateBlocked)
	}
	r.Selection = copyAttachSelection(p.summary.Selection)
	if err := p.validate(ctx, false); err != nil {
		return fail(err)
	}
	if _, err := ObserveNamespace(ctx, e, r.Selection.SourceDir); err != nil && err != ErrNamespaceAbsent {
		return fail(err)
	}
	var fence *gitHookFence
	preflightRefused := false
	hookAcquisitionUnconfirmed := false
	o, err := acquireOwnerGuarded(ctx, e, r.Selection.SourceDir, p.summary.InitLifecycle, hooks.owner, func(_ Engine, _ Snapshot, _ Namespace) error {
		if err := p.validate(ctx, false); err != nil {
			preflightRefused = true
			return err
		}
		var err error
		hookAcquisitionUnconfirmed = true
		fence, err = acquireGitHookFence(p.raw.Repository)
		if err != nil {
			return err
		}
		hookAcquisitionUnconfirmed = false
		if err := p.validate(ctx, true); err != nil {
			preflightRefused = true
			return err
		}
		return nil
	})
	if err != nil {
		healthy := true
		if fence != nil {
			healthy = fence.Close() == nil
		}
		lock, lockErr := observedLock(p.raw.Repository.CommonDir)
		r.ReleaseHealthy = healthy && !hookAcquisitionUnconfirmed && lockErr == nil && lock.Identity == ""
		if !r.ReleaseHealthy || !preflightRefused && fence != nil {
			r.Disposition = "unknown"
			r.MetadataUnconfirmed = p.summary.InitLifecycle
		}
		return fail(ErrStateBlocked)
	}
	r.MetadataInitialized = p.summary.InitLifecycle
	// Initialization is the sole authorized evidence change. Capture its exact
	// private evidence before entering the synchronous store interval.
	v, scopeErr := checkoutAttachRead(ctx, e, o.repo)
	if scopeErr == nil && p.summary.InitLifecycle {
		if v.registry.Identity != "" || v.recordCount != 0 || v.stamp == "" || !reflect.DeepEqual(v.seed, p.evidence.seed) || v.uiPreferences.Identity != "" {
			scopeErr = ErrStateBlocked
		}
	} else if scopeErr == nil && !reflect.DeepEqual(v, p.evidence) {
		scopeErr = ErrPlanChanged
	}
	var result store.AttachmentResult
	var attachErr error
	if scopeErr == nil {
		scopeErr = o.withOwner(func() error {
			check := func() error {
				if fence == nil || fence.Check() != nil || validateAncestors(p.ancestors) != nil {
					return ErrStateBlocked
				}
				_, raw, _, err := ownerScope(ctx, e, r.Selection.SourceDir)
				if err != nil || raw.Repository != p.raw.Repository || raw.Revision != p.raw.Revision {
					return ErrPlanChanged
				}
				fresh, err := checkoutAttachRead(ctx, e, o.repo)
				if err != nil || !reflect.DeepEqual(fresh, v) {
					return ErrPlanChanged
				}
				return checkoutAttachSelected(raw, fresh, r.Selection)
			}
			if err := check(); err != nil {
				return err
			}
			if hooks.beforeAttachment != nil {
				hooks.beforeAttachment()
			}
			if err := store.ValidateReviewedAttach(ctx, p.store); err != nil {
				attachErr = err
				return nil
			}
			if ctx.Err() != nil {
				attachErr = ctx.Err()
				return nil
			}
			r.AttachmentAttempted = true
			result, attachErr = store.ApplyReviewedAttach(ctx, p.store)
			if hooks.afterAttachment != nil {
				hooks.afterAttachment()
			}
			return check()
		})
	}
	r.Attachment = AttachmentEffects{Changed: result.Changed, LinksCreated: result.LinksCreated, ReleaseHealthy: result.ReleaseHealthy}
	if r.AttachmentAttempted {
		r.AttachmentOutcome = result.Outcome
	}
	if hooks.beforeRelease != nil {
		hooks.beforeRelease()
	}
	hookErr := fence.Close()
	ownerErr := o.Close()
	r.ReleaseHealthy = hookErr == nil && ownerErr == nil
	if scopeErr != nil && !r.AttachmentAttempted && r.ReleaseHealthy {
		// A healthy owner close confirms initialization; no store effect was
		// entered. Do not turn known coordination metadata into "no changes".
		if r.MetadataInitialized {
			r.Disposition = "partial"
		}
		return fail(ErrStateBlocked)
	}
	if scopeErr != nil || !r.ReleaseHealthy || r.AttachmentAttempted && (!result.ReleaseHealthy || result.Outcome == "unknown" || result.Outcome == "partial" || attachErr != nil && (result.Changed || result.LinksCreated != 0)) {
		r.Disposition = "unknown"
		return fail(ErrStateBlocked)
	}
	if attachErr != nil || !r.AttachmentAttempted || result.Outcome != "succeeded" && result.Outcome != "already_attached" {
		if r.MetadataInitialized || result.Changed {
			r.Disposition = "partial"
		}
		return fail(ErrAttachmentUnavailable)
	}
	r.Disposition = "succeeded"
	return r, nil
}
