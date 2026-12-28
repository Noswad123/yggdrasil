package worktree

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"yggdrasil/internal/store"
)

type CheckoutTrackSummary struct {
	Selection       DetailsSelection
	Path            string
	SizeBytes       int64
	BackupRef       string
	CentralParents  []string
	ExcludeChanged  bool
	ExcludeScope    string
	ExcludeParent   bool
	PriorCheckpoint string
	InitLifecycle   bool
	StateRoot       string
}

type CheckoutTrackEffects struct {
	Staging, Central, Objects, Checkpoint, Exclude, Backup, SourceMoved, SourceLink, Config string
}

type CheckoutTrackResult struct {
	Selection           DetailsSelection
	Path                string
	Disposition         string
	MetadataInitialized bool
	MetadataUnconfirmed bool
	ImportAttempted     bool
	ImportOutcome       string
	Effects             CheckoutTrackEffects
	OldCheckpoint       string
	NewCheckpoint       string
	BytesAcquired       int64
	BackupRef           string
	StoreReleaseHealthy bool
	CleanupHealthy      bool
	ReleaseHealthy      bool
	ErrorCode           string
}

// Review authority is process-local. Copies share consumption, never a session,
// context, source body, durable operation, or permission to initialize the store.
type CheckoutTrackPlan struct {
	roots     Engine
	summary   CheckoutTrackSummary
	raw       Snapshot
	ancestors map[string]string
	evidence  checkoutAttachEvidence
	store     *store.ReviewedTrackPlan
	used      *atomic.Bool
}

func (p *CheckoutTrackPlan) Summary() CheckoutTrackSummary {
	if p == nil {
		return CheckoutTrackSummary{}
	}
	s := p.summary
	s.Selection = copyAttachSelection(s.Selection)
	s.CentralParents = append([]string(nil), s.CentralParents...)
	return s
}

func checkoutTrackLiteral(path string) bool {
	if path == "" || len(path) > MaxPathBytes || !utf8.ValidString(path) || strings.ContainsRune(path, 0) || filepath.IsAbs(path) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (e Engine) PrepareCheckoutTrack(ctx context.Context, selection DetailsSelection, path string) (*CheckoutTrackPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if !checkoutTrackLiteral(path) {
		return nil, ErrStateBlocked
	}
	for _, root := range []string{selection.SourceDir, selection.CommonDir, selection.Path} {
		if !validPathInput(root) || !filepath.IsAbs(root) || filepath.Clean(root) != root {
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
	sp, err := store.PrepareReviewedTrack(ctx, selection.Path, e.DataRoot, path)
	if err != nil {
		return nil, attachmentStateError(err)
	}
	s := sp.Summary()
	if s.Path != path {
		return nil, ErrStateBlocked
	}
	p := &CheckoutTrackPlan{roots: e, raw: raw, ancestors: ancestors, evidence: v, store: sp, used: new(atomic.Bool),
		summary: CheckoutTrackSummary{Selection: copyAttachSelection(selection), Path: path, SizeBytes: s.SizeBytes, BackupRef: s.BackupRef,
			CentralParents: append([]string(nil), s.CentralParents...), ExcludeChanged: s.ExcludeChanged, ExcludeScope: s.ExcludeScope,
			ExcludeParent: s.ExcludeParent, PriorCheckpoint: s.PriorCheckpoint, InitLifecycle: v.ns.ID == "", StateRoot: e.StateRoot}}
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

// Only pre-effect validation consults the original private-store plan. Successful
// import deliberately changes its config, history, source leaf and exclude.
func (p *CheckoutTrackPlan) validate(ctx context.Context, hookOwned bool) error {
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
	if err := store.ValidateReviewedTrack(ctx, p.store); err != nil {
		return attachmentStateError(err)
	}
	return nil
}

func checkoutTrackNoEffects() CheckoutTrackEffects {
	return CheckoutTrackEffects{"not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted"}
}

func checkoutTrackEffects(e store.TrackEffects) CheckoutTrackEffects {
	return CheckoutTrackEffects{e.Staging, e.Central, e.Objects, e.Checkpoint, e.Exclude, e.Backup, e.SourceMoved, e.SourceLink, e.Config}
}

func (e CheckoutTrackEffects) unconfirmed() bool {
	for _, phase := range []string{e.Staging, e.Central, e.Objects, e.Checkpoint, e.Exclude, e.Backup, e.SourceMoved, e.SourceLink, e.Config} {
		if phase != "not_attempted" && phase != "confirmed" {
			return true
		}
	}
	return false
}

func (e CheckoutTrackEffects) persistent() bool {
	// Isolated staging is removed by healthy cleanup; published objects and all
	// other confirmed store phases are persistent, even without a source link.
	for _, phase := range []string{e.Central, e.Objects, e.Checkpoint, e.Exclude, e.Backup, e.SourceMoved, e.SourceLink, e.Config} {
		if phase == "confirmed" {
			return true
		}
	}
	return false
}

func (e Engine) ApplyCheckoutTrack(ctx context.Context, p *CheckoutTrackPlan) (CheckoutTrackResult, error) {
	return e.applyCheckoutTrack(ctx, p, checkoutTrackHooks{})
}

// Private per-call fault seams never become review or transport authority.
type checkoutTrackHooks struct {
	owner                                    secureIOHooks
	beforeImport, afterImport, beforeRelease func()
}

func (e Engine) applyCheckoutTrack(ctx context.Context, p *CheckoutTrackPlan, hooks checkoutTrackHooks) (CheckoutTrackResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	r := CheckoutTrackResult{Disposition: "refused", ImportOutcome: "not_attempted", Effects: checkoutTrackNoEffects(), StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true}
	fail := func(err error) (CheckoutTrackResult, error) { r.ErrorCode = "checkout_track_blocked"; return r, err }
	if p != nil && p.used != nil {
		r.Selection, r.Path, r.OldCheckpoint, r.BackupRef = copyAttachSelection(p.summary.Selection), p.summary.Path, p.summary.PriorCheckpoint, p.summary.BackupRef
	}
	e, err := e.normalizedRoots()
	if err != nil || p == nil || e.StateRoot != p.roots.StateRoot || e.DataRoot != p.roots.DataRoot || p.used == nil {
		return fail(ErrStateBlocked)
	}
	if !p.used.CompareAndSwap(false, true) {
		return fail(ErrStateBlocked)
	}
	if err := p.validate(ctx, false); err != nil {
		return fail(err)
	}
	if _, err := ObserveNamespace(ctx, e, r.Selection.SourceDir); err != nil && err != ErrNamespaceAbsent {
		return fail(err)
	}
	var fence *gitHookFence
	preflightRefused, hookAcquisitionUnconfirmed := false, false
	initializationAdmitted := false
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
			// The guarded owner cannot initialize before this callback admits it.
			// A failed lock/fence release alone is not partial namespace creation.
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
	var importErr error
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
			if hooks.beforeImport != nil {
				hooks.beforeImport()
			}
			if err := check(); err != nil {
				return err
			}
			if err := store.ValidateReviewedTrack(ctx, p.store); err != nil {
				importErr = attachmentStateError(err)
				return nil
			}
			if ctx.Err() != nil {
				return ErrStateBlocked
			}
			r.ImportAttempted = true
			result, err := store.ApplyReviewedTrack(ctx, p.store)
			importErr = err
			r.ImportOutcome, r.Effects = result.Outcome, checkoutTrackEffects(result.Effects)
			r.NewCheckpoint, r.BytesAcquired = result.NewCheckpoint, result.BytesAcquired
			r.StoreReleaseHealthy, r.CleanupHealthy = result.ReleaseHealthy, result.CleanupHealthy
			if hooks.afterImport != nil {
				hooks.afterImport()
			}
			// Do not revalidate private config or the original source-file witness:
			// both are expected effects, independently fenced by the store.
			return check()
		})
	}
	if hooks.beforeRelease != nil {
		hooks.beforeRelease()
	}
	hookErr, ownerErr := fence.Close(), o.Close()
	r.ReleaseHealthy = hookErr == nil && ownerErr == nil
	if scopeErr != nil || ctx.Err() != nil || !r.ReleaseHealthy || !r.StoreReleaseHealthy || !r.CleanupHealthy || r.Effects.unconfirmed() || r.ImportOutcome == "unknown" {
		r.Disposition = "unknown"
		return fail(ErrStateBlocked)
	}
	if importErr != nil || !r.ImportAttempted || r.ImportOutcome != "succeeded" {
		if r.MetadataInitialized || r.Effects.persistent() || r.ImportOutcome == "partial" {
			r.Disposition = "partial"
		}
		return fail(ErrStateBlocked)
	}
	r.Disposition = "succeeded"
	return r, nil
}
