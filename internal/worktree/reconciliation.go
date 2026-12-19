package worktree

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"time"
)

// One latest observation occupies the parent's existing recovery reservation,
// never an append-only attempt log or independently admitted effect record.
const maxReconciliationBytes = 4 << 10

type reconciliationObservation struct {
	Registry        string `json:"registry"`
	Target          string `json:"target"`
	InventoryDigest string `json:"inventory_digest"`
	HookFence       string `json:"hook_fence"`
}

type reconciliationReview struct {
	Version               int                       `json:"version"`
	NamespaceID           string                    `json:"namespace_id"`
	RepoID                string                    `json:"repo_id"`
	OperationID           string                    `json:"operation_id"`
	AttemptID             string                    `json:"attempt_id"`
	OriginalIntentDigest  string                    `json:"original_intent_digest"`
	ExpectedRevision      uint64                    `json:"expected_revision"`
	ReceiptIdentityDigest string                    `json:"receipt_identity_digest"`
	ReceiptDigest         string                    `json:"receipt_digest"`
	ScopeDigest           string                    `json:"scope_digest"`
	Observation           reconciliationObservation `json:"observation"`
}

type reconciliationPreview struct {
	Review       reconciliationReview `json:"review"`
	IntentDigest string               `json:"intent_digest"`
}

type reconciliationRecord struct {
	Review          reconciliationReview `json:"review"`
	IntentDigest    string               `json:"intent_digest"`
	AppliedRevision uint64               `json:"applied_revision"`
	PublishingEpoch string               `json:"publishing_epoch"`
}

// Evidence is the stored reconciliation result, not a historical full Receipt
// reconstructed from today's surrounding phases or an execution permission.
type reconciliationResult struct {
	Evidence   reconciliationRecord
	Historical bool
}

type reconciliationObserver func(context.Context, Repository, reconciliationScope) (reconciliationObservation, error)

func reconciliationHash(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validReconciliationObservation(o reconciliationObservation) bool {
	if !reconciliationHash(o.InventoryDigest) || (o.HookFence != "absent" && o.HookFence != "present") {
		return false
	}
	switch o.Registry {
	case "absent", "unregistered", "recorded", "retired":
	default:
		return false
	}
	switch o.Target {
	case "not_registered", "unavailable", "unproven", "matching", "changed", "replacement":
	default:
		return false
	}
	if (o.Target == "matching" || o.Target == "changed" || o.Target == "replacement") && o.Registry != "recorded" && o.Registry != "retired" {
		return false
	}
	if o.Target == "unproven" && (o.Registry == "recorded" || o.Registry == "retired") {
		return false
	}
	return true
}

func reconciliationIntent(review reconciliationReview) (string, error) {
	if review.Version != 1 || !uuidPattern.MatchString(review.NamespaceID) || !reconciliationHash(review.RepoID) || !uuidPattern.MatchString(review.OperationID) || !uuidPattern.MatchString(review.AttemptID) || review.AttemptID == review.OperationID || review.ExpectedRevision == 0 || review.ExpectedRevision == math.MaxUint64 || !reconciliationHash(review.OriginalIntentDigest) || !reconciliationHash(review.ReceiptIdentityDigest) || !reconciliationHash(review.ReceiptDigest) || !reconciliationHash(review.ScopeDigest) || !validReconciliationObservation(review.Observation) {
		return "", ErrOperationConflict
	}
	data, err := marshalState(review)
	if err != nil || len(data) > maxReconciliationBytes {
		return "", ErrOperationConflict
	}
	return digest("ygg.worktree.reconcile.observe.v1", string(data)), nil
}

func validateReconciliation(record Receipt) error {
	r := record.LatestReconciliation
	if r == nil {
		return nil
	}
	hash, err := reconciliationIntent(r.Review)
	if err != nil || hash != r.IntentDigest || r.Review.NamespaceID != record.NamespaceID || r.Review.RepoID != record.RepoID || r.Review.OperationID != record.OperationID || r.Review.OriginalIntentDigest != record.IntentDigest || record.Intent.Action != "create" || r.AppliedRevision != r.Review.ExpectedRevision+1 || r.AppliedRevision > record.Revision || !uuidPattern.MatchString(r.PublishingEpoch) {
		return ErrStateBlocked
	}
	data, err := marshalState(r)
	if err != nil || len(data)+len(`,"latest_reconciliation":`) > maxReconciliationBytes {
		return ErrStateBlocked
	}
	return nil
}

// Check the immutable admission shape, not recovery bytes already reserved in
// its slot. Subsequent bounded lifecycle growth has the other 4 KiB of the
// existing 8 KiB reserve; the final encoded receipt still must fit 64 KiB.
func receiptAdmissionFits(r Receipt) bool {
	r = withoutCreateRecoveryGrowth(r)
	r.Revision, r.Status, r.WorkerEpoch, r.PendingPhase = 1, "prepared", "", ""
	r.Phases = emptyPhases()
	r.CheckoutID, r.CheckoutRef, r.ErrorCode = "", "", ""
	r.AttachmentEffects, r.LatestReconciliation = nil, nil
	r.PreparedAbandonment = nil
	if r.HostedOpen != nil {
		copy := *r.HostedOpen
		copy.Result = nil
		copy.Reconciliation = nil
		r.HostedOpen = &copy
	}
	data, err := marshalState(r)
	return err == nil && len(data)+1 <= MaxReceiptBytes-receiptRecoveryHeadroom && receiptLifecycleGrowthBound(r)
}

func (l *Ledger) applyReconciliation(ctx context.Context, reviewed reconciliationPreview) (reconciliationResult, error) {
	return l.applyReconciliationObserved(ctx, reviewed, observeReconciliation)
}

// This method requires an already-held healthy owner. It does not acquire or
// break locks, initialize state, resume work or mint an execution ticket.
func (l *Ledger) applyReconciliationObserved(ctx context.Context, reviewed reconciliationPreview, observe reconciliationObserver) (reconciliationResult, error) {
	var result reconciliationResult
	if l == nil || l.owner == nil || observe == nil {
		return result, ErrStateBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hash, err := reconciliationIntent(reviewed.Review)
	if err != nil || hash != reviewed.IntentDigest {
		return result, ErrOperationConflict
	}
	err = l.owner.withOwner(func() error {
		r, file, err := l.load(reviewed.Review.OperationID)
		if err != nil {
			return err
		}
		if r.Intent.Action != "create" || r.NamespaceID != reviewed.Review.NamespaceID || r.RepoID != reviewed.Review.RepoID || r.IntentDigest != reviewed.Review.OriginalIntentDigest {
			return ErrOperationConflict
		}
		if latest := r.LatestReconciliation; latest != nil && latest.Review.AttemptID == reviewed.Review.AttemptID {
			if latest.IntentDigest != hash {
				return ErrOperationConflict
			}
			// Historical replay skips freshness and admission, not safe decoding
			// of current control schemas. Never turn unsupported metadata into a
			// healthy scope merely because this one receipt still decodes.
			if _, _, _, _, err := readRegistryScope(l.owner.ns); err != nil {
				return err
			}
			if _, err := readPrivateFile(filepath.Join(l.owner.repo.CommonDir, managedHookLockName), 64); err != nil && err != ErrOperationNotFound {
				return err
			}
			result = reconciliationResult{Evidence: *latest, Historical: true}
			return nil // Before current Git, roots/defaults and admission capacity.
		}
		if r.Revision != reviewed.Review.ExpectedRevision || r.Revision == math.MaxUint64 {
			return ErrStaleReceipt
		}
		if !l.matchesExecutionRoots(r.Intent) {
			return ErrOperationConflict
		}
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		scope, err := readReconciliationScope(l.owner.ns, l.owner.repo, r.OperationID)
		if err != nil {
			return err
		}
		if !sameStateFile(file, scope.file) || !reconciliationReviewMatches(reviewed.Review, scope) {
			return ErrStaleReceipt
		}
		observation, err := observe(ctx, l.owner.repo, scope)
		if err != nil {
			return err
		}
		current, err := readReconciliationScope(l.owner.ns, l.owner.repo, r.OperationID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || l.owner.validate() != nil {
			return ErrStateBlocked
		}
		if !sameStateFile(file, current.file) || current.digest != scope.digest || !reconciliationReviewMatches(reviewed.Review, current) || observation != reviewed.Review.Observation {
			return ErrStaleReceipt
		}
		evidence := reconciliationRecord{Review: reviewed.Review, IntentDigest: hash, AppliedRevision: r.Revision + 1, PublishingEpoch: l.owner.epoch}
		r.Revision++
		r.OwnerEpoch = l.owner.epoch
		r.LatestReconciliation = &evidence
		if err := l.save(r, &file); err != nil {
			return err
		}
		result.Evidence = evidence
		return nil
	})
	if err != nil {
		return reconciliationResult{}, err
	}
	return result, nil
}

func reconciliationReviewMatches(review reconciliationReview, s reconciliationScope) bool {
	return review.ExpectedRevision == s.record.Revision && review.ReceiptIdentityDigest == digest("reconcile-receipt", s.file.Identity) && review.ReceiptDigest == digest(string(s.file.Data)) && review.ScopeDigest == s.digest
}

// Assert encoded growth using the permitted mutable envelope, with maximal
// HTML-escaped token bytes. This conservative bound is also regression-tested.
func receiptLifecycleGrowthBound(r Receipt) bool {
	if !createRecoveryGrowthBound(r) {
		return false
	}
	base := withoutCreateRecoveryGrowth(r)
	base.Revision, base.Status, base.WorkerEpoch, base.PendingPhase = 1, "prepared", "", ""
	base.Phases = emptyPhases()
	base.CheckoutID, base.CheckoutRef, base.ErrorCode = "", "", ""
	base.AttachmentEffects, base.LatestReconciliation = nil, nil
	base.PreparedAbandonment = nil
	if base.HostedOpen != nil {
		copy := *base.HostedOpen
		copy.Result = nil
		copy.Reconciliation = nil
		base.HostedOpen = &copy
	}
	before, err := marshalState(base)
	if err != nil {
		return false
	}
	if r.Intent.Action == hostedOpenAction {
		return hostedLifecycleGrowthBound(base, before)
	}
	base.Revision, base.Status, base.PendingPhase = math.MaxUint64, "uncertain", "attachment"
	base.WorkerEpoch = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	base.CheckoutID, base.CheckoutRef, base.ErrorCode = base.WorkerEpoch, strings.Repeat("&", 256), strings.Repeat("&", 128)
	base.Phases.Git.State, base.Phases.Attachment.State = "succeeded", "already_attached"
	base.AttachmentEffects = &AttachmentEffects{Changed: true, LinksCreated: 128, ReleaseHealthy: false}
	after, err := marshalState(base)
	// Fixed state/boolean combinations can differ slightly from this deliberately
	// oversized envelope. Reserve another 64 bytes rather than depend on one
	// semantically realizable combination being the exact maximum.
	// Abandonment is mutually exclusive with worker/effect growth. Its entire
	// proof field plus the fixed terminal envelope must fit the same allowance.
	return err == nil && len(after)-len(before)+64 <= receiptRecoveryHeadroom-maxReconciliationBytes && maxPreparedAbandonmentBytes+512 <= receiptRecoveryHeadroom-maxReconciliationBytes
}
