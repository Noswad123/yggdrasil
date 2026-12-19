package worktree

import (
	"context"
	"reflect"
	"time"

	"yggdrasil/internal/store"
)

// Capture and managed-hook authorization are deliberately absent. A retry uses
// the original recorded consent, never a freshly captured replacement approval.
type attachmentRetrySession interface {
	Validate(string, string, store.AttachmentConsent) error
	Attach(string, string, store.AttachmentConsent) (store.AttachmentResult, error)
	Close()
}

type attachmentRetryHooks struct {
	newSession    func(context.Context) attachmentRetrySession
	afterPrepared func()
	beforeAttach  func()
	afterAttach   func()
}

type attachmentRetryResult struct {
	// The last confirmed durable receipt. On an ACK failure this is pending,
	// not an invented final result. ObservedEffects is independent evidence.
	Receipt         *Receipt
	Historical      bool
	ObservedEffects *AttachmentEffects
}

func qualifyRetryTarget(ctx context.Context, repo Repository, entry CheckoutRegistration) error {
	if entry.Retired {
		return ErrPlanChanged
	}
	s, err := Discover(ctx, repo.SourceDir)
	if err != nil || ctx.Err() != nil || s.Repository != repo {
		return ErrStateBlocked
	}
	for _, c := range s.Checkouts {
		if c.Path == entry.Path && c.CheckoutRef == entry.CheckoutRef && c.Branch == entry.Branch && c.Head == entry.Head && c.Available && !c.Main && !c.Bare && !c.Prunable && !c.Locked {
			return nil
		}
	}
	return ErrPlanChanged
}

// Internal held-owner review. No attempt, registry entry or replacement consent
// is allocated. The public preview/operation.retry interface remains unavailable.
func (l *Ledger) reviewAttachmentRetry(ctx context.Context, parentID, attemptID string) (attachmentRetryReview, error) {
	var result attachmentRetryReview
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := l.owner.withOwner(func() error {
		s, err := readAttachmentRetryScope(l.owner, parentID, attemptID)
		if err != nil {
			return err
		}
		if s.attempt != nil {
			p, err := decodeAttachmentRetryParams(s.attempt.Intent)
			if err != nil || p.ParentOperationID != parentID {
				return ErrOperationConflict
			}
			result = attachmentRetryReview{Intent: s.attempt.Intent, Plan: s.attempt.Plan}
			return nil // Retained review is historical, not resume authority.
		}
		if !attachmentRetryParentEligible(s.parent) || !l.matchesExecutionRoots(s.parent.Intent) {
			return ErrOperationConflict
		}
		if err := attachmentRetryHistory(s.records, parentID); err != nil {
			return err
		}
		if err := checkGitHookAvailability(l.owner.repo); err != nil {
			return err
		}
		if err := qualifyRetryTarget(ctx, l.owner.repo, s.entry); err != nil {
			return err
		}
		current, err := readAttachmentRetryScope(l.owner, parentID, attemptID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || current.fullDigest != s.fullDigest {
			return ErrStaleReceipt
		}
		result, err = newAttachmentRetryReview(s.parent, s.parentFile, s.fullDigest, attemptID)
		return err
	})
	if err != nil {
		return attachmentRetryReview{}, err
	}
	return result, nil
}

func (l *Ledger) applyAttachmentRetry(ctx context.Context, review attachmentRetryReview) (attachmentRetryResult, error) {
	return l.applyAttachmentRetryWithHooks(ctx, review, attachmentRetryHooks{})
}

// One owner-mutex interval covers pending fencing, synchronous attachment and
// result CAS. Parent reconciliation cannot slip between the post-effect check
// and ACK. Short store leases never call back into lifecycle ownership.
func (l *Ledger) applyAttachmentRetryWithHooks(ctx context.Context, review attachmentRetryReview, hooks attachmentRetryHooks) (attachmentRetryResult, error) {
	var result attachmentRetryResult
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	canonical, hash, err := canonicalIntent(review.Intent)
	if err != nil {
		return result, err
	}
	review.Intent = canonical
	p, err := decodeAttachmentRetryParams(canonical)
	planHash, planErr := planDigest(review.Plan)
	if err != nil || planErr != nil || planHash != review.Plan.Digest || review.Plan.Action != attachmentRetryAction || review.Plan.OriginalIntentDigest != hash || !uuidPattern.MatchString(review.Plan.OperationID) || review.Plan.OperationID == p.ParentOperationID {
		return result, ErrOperationConflict
	}
	err = l.owner.withOwner(func() error {
		s, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, review.Plan.OperationID)
		if err != nil {
			return err
		}
		if s.attempt != nil {
			if s.attempt.Intent.Action != attachmentRetryAction || s.attempt.IntentDigest != hash || !reflect.DeepEqual(s.attempt.Plan, review.Plan) {
				return ErrOperationConflict
			}
			copy := *s.attempt
			result.Receipt, result.Historical = &copy, true
			return nil // All retained attempts replay, even after a later success.
		}
		if !attachmentRetryParentEligible(s.parent) || !l.matchesExecutionRoots(s.parent.Intent) {
			return ErrOperationConflict
		}
		if s.parent.Revision != p.ExpectedParentRevision || digest("attachment-retry-parent", s.parentFile.Identity) != p.ParentIdentityDigest || digest(string(s.parentFile.Data)) != p.ParentReceiptDigest || s.fullDigest != p.ReviewScopeDigest {
			return ErrStaleReceipt
		}
		expected, err := newAttachmentRetryReview(s.parent, s.parentFile, s.fullDigest, review.Plan.OperationID)
		if err != nil || !reflect.DeepEqual(expected, review) {
			return ErrOperationConflict
		}
		if err := attachmentRetryHistory(s.records, s.parent.OperationID); err != nil {
			return err
		}
		if err := l.capacity(s.records); err != nil {
			return err
		}
		for _, other := range s.records {
			if !leftoverRecovered(other) && (other.PendingPhase == "git" || other.Status != "complete" && (overlapsPath(review.Plan.Path, other.Plan.Path) || review.Plan.Branch != "" && review.Plan.Branch == other.Plan.Branch)) {
				return ErrOperationBusy
			}
		}
		if err := checkGitHookAvailability(l.owner.repo); err != nil {
			return err
		}
		if err := qualifyRetryTarget(ctx, l.owner.repo, s.entry); err != nil {
			return err
		}
		factory := hooks.newSession
		if factory == nil {
			factory = func(ctx context.Context) attachmentRetrySession { return store.NewAttachmentSession(ctx) }
		}
		session := factory(ctx)
		if session == nil {
			return ErrAttachmentUnavailable
		}
		defer session.Close()
		consent := *s.parent.AttachmentConsent
		if err := session.Validate(s.entry.Path, s.parent.Intent.DataRoot, consent); err != nil {
			return attachmentStateError(err)
		}
		before, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, review.Plan.OperationID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || before.fullDigest != s.fullDigest {
			return ErrStaleReceipt
		}
		prepared, preparedFile, err := l.prepareAttachmentRetryLocked(review, s.parent)
		if err != nil {
			return err
		}
		result.Receipt = &prepared
		if hooks.afterPrepared != nil {
			hooks.afterPrepared()
		}
		preparedScope, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, prepared.OperationID)
		if err != nil || preparedScope.externalDigest != s.externalDigest || !sameStateFile(preparedScope.attemptFile, preparedFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		if ctx.Err() != nil {
			return ErrStateBlocked // Prepared is retained; replay never resumes it.
		}
		ticket, pending, pendingFile, err := l.beginAttachmentRetryLocked(prepared, preparedFile)
		if err != nil {
			return err
		}
		result.Receipt = &pending
		pendingScope, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, pending.OperationID)
		if err != nil || pendingScope.externalDigest != s.externalDigest || !sameStateFile(pendingScope.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		if hooks.beforeAttach != nil {
			hooks.beforeAttach()
		}
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		if err := qualifyRetryTarget(ctx, l.owner.repo, s.entry); err != nil {
			return err
		}
		if err := session.Validate(s.entry.Path, s.parent.Intent.DataRoot, consent); err != nil {
			return attachmentStateError(err)
		}
		current, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, pending.OperationID)
		if err != nil || current.fullDigest != pendingScope.fullDigest || !sameStateFile(current.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		observed, attachErr := session.Attach(s.entry.Path, s.parent.Intent.DataRoot, consent)
		effects := AttachmentEffects{Changed: observed.Changed, LinksCreated: observed.LinksCreated, ReleaseHealthy: observed.ReleaseHealthy}
		result.ObservedEffects = &effects
		if hooks.afterAttach != nil {
			hooks.afterAttach()
		}
		current, err = readAttachmentRetryScope(l.owner, p.ParentOperationID, pending.OperationID)
		if err != nil || current.fullDigest != pendingScope.fullDigest || !sameStateFile(current.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked // Retain observations without a fabricated ACK.
		}
		outcome, code := attachmentRetryOutcome(observed, attachErr)
		final, err := l.finishAttachmentRetryLocked(ticket, pendingFile, outcome, effects, code)
		if err != nil {
			return err
		}
		result.Receipt = &final
		return nil
	})
	return result, err
}

func attachmentRetryOutcome(r store.AttachmentResult, err error) (string, string) {
	if r.Outcome == "unknown" || !r.ReleaseHealthy || err != nil && r.Changed {
		return "unknown", attachmentCode(err)
	}
	if err != nil {
		return "failed", attachmentCode(err)
	}
	if r.Outcome == "succeeded" || r.Outcome == "already_attached" {
		return r.Outcome, ""
	}
	return "unknown", "attachment_blocked"
}
