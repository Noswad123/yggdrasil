package worktree

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	"yggdrasil/internal/store"
)

// PrivateInitializeSummary reviews a repository-wide empty private store, not
// an import or an attachment to only the selected checkout. Parents are the
// absolute, ordered missing DataRoot ancestors disclosed by the store.
type PrivateInitializeSummary struct {
	Selection     DetailsSelection
	DataRoot      string
	StoreRoot     string
	CommonDir     string
	Parents       []string
	InitLifecycle bool
	StateRoot     string
}

type PrivateInitializeEffects struct{ Parents, Staging, Publication, Durability string }

type PrivateInitializeResult struct {
	Selection           DetailsSelection
	DataRoot            string
	StoreRoot           string
	Disposition         string
	MetadataInitialized bool
	MetadataUnconfirmed bool
	InitializeAttempted bool
	InitializeOutcome   string
	Effects             PrivateInitializeEffects
	ParentsCreated      int
	StoreReleaseHealthy bool
	CleanupHealthy      bool
	ReleaseHealthy      bool
	ErrorCode           string
}

// A plan owns review evidence, never a live session or context. Copies share
// consumption, and no authority is serialized into lifecycle/store history.
type PrivateInitializePlan struct {
	roots     Engine
	summary   PrivateInitializeSummary
	raw       Snapshot
	ancestors map[string]string
	evidence  checkoutAttachEvidence
	store     *store.ReviewedInitializePlan
	used      *atomic.Bool
}

func (p *PrivateInitializePlan) Summary() PrivateInitializeSummary {
	if p == nil {
		return PrivateInitializeSummary{}
	}
	s := p.summary
	s.Selection = copyAttachSelection(s.Selection)
	s.Parents = append([]string(nil), s.Parents...)
	return s
}

// PreparePrivateStoreInitialize is read-only with respect to repository, store,
// and lifecycle state. It grants no startup/implicit initialization authority.
func (e Engine) PreparePrivateStoreInitialize(ctx context.Context, selection DetailsSelection) (*PrivateInitializePlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for _, path := range []string{selection.SourceDir, selection.CommonDir, selection.Path} {
		if !validPathInput(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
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
	sp, err := store.PrepareReviewedInitialize(ctx, selection.SourceDir, e.DataRoot)
	if err != nil {
		return nil, attachmentStateError(err)
	}
	s := sp.Summary()
	if s.DataRoot != e.DataRoot || s.CommonDir != raw.Repository.CommonDir || s.StoreRoot != filepath.Join(e.DataRoot, raw.Repository.ID) {
		return nil, ErrStateBlocked
	}
	p := &PrivateInitializePlan{roots: e, raw: raw, ancestors: ancestors, evidence: v, store: sp, used: new(atomic.Bool),
		summary: PrivateInitializeSummary{Selection: copyAttachSelection(selection), DataRoot: s.DataRoot, StoreRoot: s.StoreRoot,
			CommonDir: s.CommonDir, Parents: append([]string(nil), s.Parents...), InitLifecycle: v.ns.ID == "", StateRoot: e.StateRoot}}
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

// Original absence and the complete ancestor map are pre-initialization fences
// only. Post-effect checks must permit the store's reviewed parent publication.
func (p *PrivateInitializePlan) validate(ctx context.Context, hookOwned bool) error {
	if ctx.Err() != nil || validateAncestors(p.ancestors) != nil {
		return ErrPlanChanged
	}
	if p.summary.InitLifecycle {
		for _, parent := range p.summary.Parents {
			rel, err := filepath.Rel(parent, p.roots.StateRoot)
			if err != nil || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				// Lifecycle MkdirAll would create a parent whose original
				// absence the store must still validate. Refuse before either
				// initialization, rather than adopt that changed evidence.
				return ErrStateBlocked
			}
		}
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
	if err := store.ValidateReviewedInitialize(ctx, p.store); err != nil {
		return attachmentStateError(err)
	}
	return nil
}

func privateInitializeNoEffects() PrivateInitializeEffects {
	return PrivateInitializeEffects{"not_attempted", "not_attempted", "not_attempted", "not_attempted"}
}

func (e PrivateInitializeEffects) unconfirmed() bool {
	for _, phase := range []string{e.Parents, e.Staging, e.Durability} {
		if phase != "not_attempted" && phase != "confirmed" {
			return true
		}
	}
	return e.Publication != "not_attempted" && e.Publication != "not_published" && e.Publication != "confirmed"
}

func (r PrivateInitializeResult) disposition(unsafeScope, storeFailed bool) string {
	if unsafeScope || r.MetadataUnconfirmed || !r.ReleaseHealthy || !r.StoreReleaseHealthy || !r.CleanupHealthy || r.Effects.unconfirmed() || r.InitializeOutcome == "unknown" || r.ParentsCreated < 0 || r.ParentsCreated > 0 && r.Effects.Parents != "confirmed" {
		return "unknown"
	}
	if r.Effects.Publication == "confirmed" && r.Effects.Durability != "confirmed" {
		return "unknown"
	}
	if storeFailed || !r.InitializeAttempted || r.InitializeOutcome != "succeeded" {
		if r.MetadataInitialized || r.ParentsCreated > 0 || r.Effects.Publication == "confirmed" || r.InitializeOutcome == "partial" {
			return "partial"
		}
		return "refused"
	}
	if r.Effects.Publication != "confirmed" || r.Effects.Durability != "confirmed" {
		return "unknown"
	}
	return "succeeded"
}

// ApplyPrivateStoreInitialize has one total deadline, including qualification,
// owner/hook coordination and synchronous store work. It never rolls back state.
func (e Engine) ApplyPrivateStoreInitialize(ctx context.Context, p *PrivateInitializePlan) (PrivateInitializeResult, error) {
	return e.applyPrivateStoreInitialize(ctx, p, privateInitializeHooks{})
}

type privateInitializeHooks struct {
	owner                                            secureIOHooks
	beforeInitialize, afterInitialize, beforeRelease func()
}

func (e Engine) applyPrivateStoreInitialize(ctx context.Context, p *PrivateInitializePlan, hooks privateInitializeHooks) (PrivateInitializeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	r := PrivateInitializeResult{Disposition: "refused", InitializeOutcome: "not_attempted", Effects: privateInitializeNoEffects(), StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true}
	fail := func(err error) (PrivateInitializeResult, error) {
		r.ErrorCode = "private_initialize_blocked"
		return r, err
	}
	if p != nil && p.used != nil {
		r.Selection, r.DataRoot, r.StoreRoot = copyAttachSelection(p.summary.Selection), p.summary.DataRoot, p.summary.StoreRoot
	}
	e, err := e.normalizedRoots()
	if err != nil || p == nil || e.StateRoot != p.roots.StateRoot || e.DataRoot != p.roots.DataRoot || p.used == nil || !p.used.CompareAndSwap(false, true) {
		return fail(ErrStateBlocked)
	}
	if err := p.validate(ctx, false); err != nil {
		return fail(err)
	}
	if _, err := ObserveNamespace(ctx, e, r.Selection.SourceDir); err != nil && err != ErrNamespaceAbsent {
		return fail(err)
	}
	var fence *gitHookFence
	preflightRefused, hookAcquisitionUnconfirmed, initializationAdmitted := false, false, false
	o, err := acquireOwnerGuarded(ctx, e, r.Selection.SourceDir, p.summary.InitLifecycle, hooks.owner, func(_ Engine, _ Snapshot, _ Namespace) error {
		if err := p.validate(ctx, false); err != nil {
			preflightRefused = true
			return err
		}
		hookAcquisitionUnconfirmed = true
		var err error
		fence, err = acquireGitHookFence(p.raw.Repository)
		if err != nil {
			return err
		}
		hookAcquisitionUnconfirmed = false
		if err := p.validate(ctx, true); err != nil {
			preflightRefused = true
			return err
		}
		initializationAdmitted = true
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
			r.MetadataUnconfirmed = p.summary.InitLifecycle && initializationAdmitted
		}
		return fail(ErrStateBlocked)
	}
	r.MetadataInitialized = p.summary.InitLifecycle
	v, scopeErr := checkoutAttachRead(ctx, e, o.repo)
	if scopeErr == nil && p.summary.InitLifecycle {
		if v.ns != o.ns || v.registry.Identity != "" || v.recordCount != 0 || v.stamp == "" || !reflect.DeepEqual(v.seed, p.evidence.seed) || v.uiPreferences.Identity != "" {
			scopeErr = ErrStateBlocked
		}
	} else if scopeErr == nil && !reflect.DeepEqual(v, p.evidence) {
		scopeErr = ErrPlanChanged
	}
	var initializeErr error
	if scopeErr == nil {
		scopeErr = o.withOwner(func() error {
			check := func() error {
				if ctx.Err() != nil || fence == nil || fence.Check() != nil || validateAncestors(p.ancestors) != nil {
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
			if hooks.beforeInitialize != nil {
				hooks.beforeInitialize()
			}
			if err := check(); err != nil {
				return err
			}
			if err := store.ValidateReviewedInitialize(ctx, p.store); err != nil {
				initializeErr = attachmentStateError(err)
				return nil
			}
			if ctx.Err() != nil {
				return ErrStateBlocked
			}
			r.InitializeAttempted = true
			result, err := store.ApplyReviewedInitialize(ctx, p.store)
			initializeErr = err
			r.InitializeOutcome = result.Outcome
			r.Effects = PrivateInitializeEffects{result.Effects.Parents, result.Effects.Staging, result.Effects.Publication, result.Effects.Durability}
			r.ParentsCreated = result.ParentsCreated
			r.StoreReleaseHealthy, r.CleanupHealthy = result.ReleaseHealthy, result.CleanupHealthy
			if hooks.afterInitialize != nil {
				hooks.afterInitialize()
			}
			// Store validates its new parents/root. Check only original existing
			// ancestor identities and unchanged lifecycle/Git/selection evidence.
			return check()
		})
	}
	if hooks.beforeRelease != nil {
		hooks.beforeRelease()
	}
	hookErr, ownerErr := fence.Close(), o.Close()
	r.ReleaseHealthy = hookErr == nil && ownerErr == nil
	r.Disposition = r.disposition(scopeErr != nil || ctx.Err() != nil, initializeErr != nil)
	if r.Disposition != "succeeded" {
		return fail(ErrStateBlocked)
	}
	return r, nil
}
