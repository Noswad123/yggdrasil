package collect

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/worktree"
)

type applyJournal interface {
	Record(ApplyEvent) error
	Finish(ApplyResult) error
	Close() error
}

// There is intentionally no public backend, qualification flag or receipt-based
// qualification. Only package fixtures call applyWithDeps directly.
type applyDeps struct {
	review  applyReviewDeps
	acquire func(context.Context, worktree.Engine, string, bool) (*worktree.Owner, error)
	journal func(context.Context, ApplyInputs, ApplyPlan) (applyJournal, error)
	mutate  func(context.Context, ApplyPlan, *RecoveryInspection, func(ApplyEvent) error) (applyFSResult, error)
}

func defaultApplyDeps() applyDeps {
	return applyDeps{defaultApplyReviewDeps(), worktree.AcquireOwner, newApplyJournal, applyFSMutate}
}

func cloneApplyPlan(p ApplyPlan) ApplyPlan {
	b, _ := json.Marshal(p)
	var copy ApplyPlan
	_ = json.Unmarshal(b, &copy)
	return copy
}

func applyAdmission(ctx context.Context, in ApplyInputs, p ApplyPlan, a ApplyApproval) error {
	if ctx == nil {
		return ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateApplyInputs(in); err != nil {
		return err
	}
	if err := ValidateApplyPlan(p); err != nil {
		return err
	}
	if !a.Confirmed || !a.AcknowledgedLocalReady || !a.AcknowledgedRecovery || !a.Quiescent || a.PlanDigest == "" {
		return ErrApplyApproval
	}
	if a.PlanDigest != p.Digest {
		return ErrStale
	}
	profileDigest, _ := in.Profile.Digest()
	policyDigest, _ := in.Policy.Digest(in.Profile)
	if p.OperationID != in.OperationID || p.CaptureID != in.CaptureID || p.ProfileDigest != profileDigest || p.PolicyDigest != policyDigest || p.LocalReadyDigest != collectDigest(in.LocalReady) || p.CollectResultDigest != collectDigest(in.CollectResult) || p.Receipt != *in.CollectResult.Recovery || p.Recovery.Path != in.CollectResult.Recovery.Directory || p.Checkout.Path != in.LocalReady.WorktreePath || p.JournalDirectory != filepath.Join(in.Profile.OperationRoot, "apply-"+in.OperationID) {
		return ErrStale
	}
	return nil
}

func refusedApply(in ApplyInputs) ApplyResult {
	r := ApplyResult{Contract: ApplyResultContract, Version: 1, Disposition: "refused", Source: "not_attempted", Paths: []ApplyPathResult{}, Directories: []ApplyPathResult{}}
	if collectUUID.MatchString(in.OperationID) {
		r.OperationID = in.OperationID
	}
	if collectUUID.MatchString(in.CaptureID) {
		r.CaptureID = in.CaptureID
	}
	return r
}

// Apply remains unconditionally qualification-blocked after pure admission.
// In particular it performs no source reads, owner acquisition or journal I/O.
func Apply(ctx context.Context, in ApplyInputs, plan ApplyPlan, approval ApplyApproval) (ApplyResult, error) {
	r := refusedApply(in)
	if err := applyAdmission(ctx, in, plan, approval); err != nil {
		return r, err
	}
	r.Disposition = "qualification_blocked"
	r.Recovery = plan.Receipt
	for _, s := range plan.Steps {
		r.Paths = append(r.Paths, ApplyPathResult{Path: s.Path, Action: s.Action, State: "not_attempted"})
	}
	for _, d := range plan.Directories {
		r.Directories = append(r.Directories, ApplyPathResult{Path: d, Action: "mkdir", State: "not_attempted"})
	}
	return r, ErrApplyQualification
}

// applyWithDeps exercises the full engine in private fixtures. This code-only
// entry point does not establish native qualification for production Apply.
func applyWithDeps(ctx context.Context, in ApplyInputs, plan ApplyPlan, approval ApplyApproval, deps applyDeps) (result ApplyResult, err error) {
	result = refusedApply(in)
	if err = applyAdmission(ctx, in, plan, approval); err != nil {
		return
	}
	if deps.acquire == nil || deps.journal == nil || deps.mutate == nil || deps.review.open == nil {
		return result, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	in = cloneApplyInputs(in)
	// Own the validated plan's slices/pointers before any fixture dependency.
	plan = cloneApplyPlan(plan)
	result.Recovery = plan.Receipt
	for _, s := range plan.Steps {
		result.Paths = append(result.Paths, ApplyPathResult{Path: s.Path, Action: s.Action, State: "not_attempted"})
	}
	for _, d := range plan.Directories {
		result.Directories = append(result.Directories, ApplyPathResult{Path: d, Action: "mkdir", State: "not_attempted"})
	}
	if e := applyJournalAbsent(ctx, in, plan); e != nil {
		if errors.Is(e, ErrApplyExisting) {
			result.Disposition = "existing_apply"
			result.JournalDirectory = plan.JournalDirectory
		}
		return result, e
	}
	fresh, e := reviewApply(ctx, in, true, true, true, deps.review)
	if e != nil {
		return result, e
	}
	if !reflect.DeepEqual(fresh, plan) {
		return result, ErrStale
	}
	owner, e := deps.acquire(ctx, worktree.Engine{StateRoot: in.Profile.LifecycleStateRoot, DataRoot: in.Profile.LifecycleDataRoot}, plan.Checkout.Path, false)
	if e != nil {
		if owner != nil {
			e = errors.Join(e, owner.Close())
		}
		return result, e
	}
	if owner == nil {
		return result, ErrLocalReview
	}
	var recovery *RecoveryInspection
	var journal applyJournal
	effects := false
	// Close failures after effects invalidate the overall acknowledgment, without
	// erasing completed per-path outcomes or retrying any publication.
	defer func() {
		var ce error
		if recovery != nil {
			ce = errors.Join(ce, recovery.Close())
		}
		ce = errors.Join(ce, owner.Close())
		if journal != nil {
			ce = errors.Join(ce, journal.Close())
		}
		if ce != nil {
			err = errors.Join(err, ce)
			if effects || result.Source == "applied" {
				result.Source = "unknown"
				result.Disposition = "unknown"
				err = errors.Join(err, ErrApplyUnknown)
			}
		}
	}()
	guard := func() error { return applyOwnedGuard(ctx, in, plan, owner, deps.review.collect) }
	if e = guard(); e != nil {
		return result, e
	}
	// Do not use ObserveRegistry while holding its owner lock. Recovery reopening
	// is metadata-only with respect to lifecycle ownership.
	recovery, e = deps.review.open(ctx, in, true, true)
	if e != nil {
		return result, e
	}
	if recovery == nil {
		return result, ErrRecovery
	}
	if recovery.Ref() != plan.Recovery || recovery.Receipt() != plan.Receipt || recovery.Checkout() != plan.Checkout {
		return result, ErrStale
	}
	if e = recovery.Verify(ctx); e != nil {
		return result, e
	}
	b, d, e := deps.review.preflight(ctx, plan.Source, plan.Steps)
	if e != nil {
		return result, e
	}
	if !reflect.DeepEqual(b, plan.Bindings) || !reflect.DeepEqual(d, plan.Directories) {
		return result, ErrConflict
	}
	if e = applyPlanStages(ctx, plan); e != nil {
		return result, e
	}
	if e = guard(); e != nil {
		return result, e
	}
	journal, e = deps.journal(ctx, in, plan)
	// A failed exclusive acquisition may have retained a fence. Report its path
	// even when no journal handle could be returned.
	result.JournalDirectory = plan.JournalDirectory
	if e != nil {
		if errors.Is(e, ErrApplyExisting) {
			result.Disposition = "existing_apply"
		}
		return result, e
	}
	if journal == nil {
		return result, ErrApplyJournal
	}
	if e = guard(); e == nil {
		e = recovery.Verify(ctx)
	}
	if e != nil {
		err = e
		err = errors.Join(err, journal.Finish(result))
		return
	}
	fs, e := deps.mutate(ctx, plan, recovery, func(event ApplyEvent) error {
		if err := guard(); err != nil {
			return err
		}
		return journal.Record(event)
	})
	effects = fs.Effects
	result.Paths, result.Directories = fs.Paths, fs.Directories
	err = e
	if err == nil {
		err = guard()
	}
	if err == nil {
		err = recovery.Verify(ctx)
	}
	if err == nil {
		result.Disposition = "applied"
		result.Source = "applied"
	} else if effects {
		result.Disposition = "unknown"
		result.Source = "unknown"
		err = errors.Join(err, ErrApplyUnknown)
	}
	if e = journal.Finish(result); e != nil {
		err = errors.Join(err, ErrApplyJournal, e)
		if effects {
			result.Disposition = "unknown"
			result.Source = "unknown"
			err = errors.Join(err, ErrApplyUnknown)
		} else {
			result.Disposition = "refused"
			result.Source = "not_attempted"
		}
	}
	return
}

func applyOwnedGuard(ctx context.Context, in ApplyInputs, plan ApplyPlan, owner *worktree.Owner, deps collectDeps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if owner.Namespace().ID != plan.Checkout.NamespaceID || owner.Repository().ID != plan.Checkout.RepoID {
		return ErrLocalReview
	}
	registry, e := worktree.NewRegistry(owner).Snapshot()
	if e != nil {
		return ErrLocalReview
	}
	owned := deps
	owned.registry = func(context.Context, worktree.Engine, string) (worktree.RegistryState, error) { return registry, nil }
	if err := checkoutMatches(ctx, Inputs{Profile: in.Profile, OperationID: in.OperationID}, plan.Checkout, owned); err != nil {
		return err
	}
	root, e := capture.InspectRoot(plan.Source.Path)
	if e != nil || root != plan.Source {
		return ErrStale
	}
	return collectPhysicalRoots(append(collectRoots(in.Profile), in.RecoveryRoot))
}
