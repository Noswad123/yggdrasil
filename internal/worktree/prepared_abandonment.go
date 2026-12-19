package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"time"
)

// The bound includes the field name and separator in the enclosing receipt.
const maxPreparedAbandonmentBytes = 1536
const preparedAbandonmentCode = "operation_abandoned_before_effect"

type preparedAbandonmentReview struct {
	Version               int    `json:"version"`
	Mode                  string `json:"mode"`
	Reason                string `json:"reason"`
	Kind                  string `json:"kind"`
	NamespaceID           string `json:"namespace_id"`
	RepoID                string `json:"repo_id"`
	OperationID           string `json:"operation_id"`
	OriginalIntentDigest  string `json:"original_intent_digest"`
	AttemptID             string `json:"attempt_id"`
	ExpectedRevision      uint64 `json:"expected_revision"`
	ReceiptIdentityDigest string `json:"receipt_identity_digest"`
	ReceiptDigest         string `json:"receipt_digest"`
	ScopeDigest           string `json:"scope_digest"`
}

type preparedAbandonmentPreview struct {
	Review       preparedAbandonmentReview
	IntentDigest string
}

type preparedAbandonmentProof struct {
	Review          preparedAbandonmentReview `json:"review"`
	IntentDigest    string                    `json:"intent_digest"`
	AppliedRevision uint64                    `json:"applied_revision"`
	PublishingEpoch string                    `json:"publishing_epoch"`
}

type preparedAbandonmentResult struct {
	Evidence   preparedAbandonmentProof
	Historical bool
}

func preparedAbandonmentIntent(review preparedAbandonmentReview) (string, error) {
	if review.Version != 1 || review.Mode != "abandon_unstarted" || review.Reason != "operator_request" ||
		(review.Kind != "create" && review.Kind != attachmentRetryAction && review.Kind != "remove") ||
		!uuidPattern.MatchString(review.NamespaceID) || !reconciliationHash(review.RepoID) ||
		!uuidPattern.MatchString(review.OperationID) || !uuidPattern.MatchString(review.AttemptID) ||
		review.AttemptID == review.OperationID || review.ExpectedRevision == 0 || review.ExpectedRevision == math.MaxUint64 ||
		!reconciliationHash(review.OriginalIntentDigest) || !reconciliationHash(review.ReceiptIdentityDigest) ||
		!reconciliationHash(review.ReceiptDigest) || !reconciliationHash(review.ScopeDigest) {
		return "", ErrOperationConflict
	}
	data, err := marshalState(review)
	if err != nil {
		return "", ErrOperationConflict
	}
	return digest("ygg.worktree.abandon-unstarted.v1", string(data)), nil
}

// This predicate proves only the unstarted envelope. Ordinary receipt validators
// still own kind-specific immutable bindings and cross-record relationships.
func preparedUnstarted(r Receipt) bool {
	if r.PreparedAbandonment != nil || r.Status != "prepared" || r.Phases != emptyPhases() ||
		r.WorkerEpoch != "" || r.PendingPhase != "" || r.ErrorCode != "" || r.AttachmentEffects != nil ||
		r.CheckoutID != "" || r.CheckoutRef != "" {
		return false
	}
	switch r.Intent.Action {
	case "create", attachmentRetryAction:
		return r.Removal == nil
	case "remove":
		return r.Removal != nil
	}
	return false
}

// Return the original unstarted envelope without rewinding later observation
// revisions, owner epochs, reconciliation evidence or immutable kind bindings.
// Callers delegate kind validation on this base, not through a recursive common
// validator that could accidentally bypass the abandonment checks.
func preparedAbandonmentBase(r Receipt) (Receipt, error) {
	p := r.PreparedAbandonment
	if p == nil {
		return Receipt{}, ErrStateBlocked
	}
	hash, err := preparedAbandonmentIntent(p.Review)
	if err != nil || hash != p.IntentDigest || p.Review.Kind != r.Intent.Action ||
		p.Review.NamespaceID != r.NamespaceID || p.Review.RepoID != r.RepoID ||
		p.Review.OperationID != r.OperationID || p.Review.OriginalIntentDigest != r.IntentDigest ||
		p.AppliedRevision != p.Review.ExpectedRevision+1 || p.AppliedRevision > r.Revision ||
		!uuidPattern.MatchString(p.PublishingEpoch) {
		return Receipt{}, ErrStateBlocked
	}
	data, err := marshalState(p)
	if err != nil || len(data)+len(`,"prepared_abandonment":`) > maxPreparedAbandonmentBytes ||
		r.Status != "complete" || r.ErrorCode != preparedAbandonmentCode {
		return Receipt{}, ErrStateBlocked
	}
	base := r
	base.PreparedAbandonment, base.Status, base.ErrorCode = nil, "prepared", ""
	if !preparedUnstarted(base) || base.HostedOpen != nil || base.Version != 1 || base.Plan.Version != Version ||
		!uuidPattern.MatchString(base.OwnerEpoch) {
		return Receipt{}, ErrStateBlocked
	}
	_, intentHash, err := canonicalIntent(base.Intent)
	if err != nil || intentHash != base.IntentDigest || base.Plan.OriginalIntentDigest != intentHash {
		return Receipt{}, ErrStateBlocked
	}
	planHash, err := planDigest(base.Plan)
	if err != nil || planHash != base.Plan.Digest || base.Plan.OperationID != base.OperationID ||
		base.Plan.RepoID != base.RepoID || base.Plan.Action != base.Intent.Action || !validPathInput(base.Plan.Path) ||
		validateReconciliation(base) != nil {
		return Receipt{}, ErrStateBlocked
	}
	return base, nil
}

// Precondition: the current coherent typed record has passed normal receipt and
// relation validation. A pointer alone must never release a reservation.
func preparedAbandoned(r Receipt) bool {
	_, err := preparedAbandonmentBase(r)
	return err == nil
}

// Main strict decoding owns duplicate/case/unknown-key rejection. Presence is
// checked separately so omitted or null fields cannot become positive proof.
func validatePreparedAbandonmentEncoding(data []byte) error {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return ErrStateBlocked
	}
	raw, present := envelope["prepared_abandonment"]
	if !present {
		return nil
	}
	var proof map[string]json.RawMessage
	if json.Unmarshal(raw, &proof) != nil || len(proof) != 4 {
		return ErrStateBlocked
	}
	for _, key := range []string{"review", "intent_digest", "applied_revision", "publishing_epoch"} {
		if len(proof[key]) == 0 || bytes.Equal(bytes.TrimSpace(proof[key]), []byte("null")) {
			return ErrStateBlocked
		}
	}
	var review map[string]json.RawMessage
	if json.Unmarshal(proof["review"], &review) != nil || len(review) != 13 {
		return ErrStateBlocked
	}
	for _, key := range []string{"version", "mode", "reason", "kind", "namespace_id", "repo_id", "operation_id", "original_intent_digest", "attempt_id", "expected_revision", "receipt_identity_digest", "receipt_digest", "scope_digest"} {
		if len(review[key]) == 0 || bytes.Equal(bytes.TrimSpace(review[key]), []byte("null")) {
			return ErrStateBlocked
		}
	}
	return nil
}

// Review and apply require an already-held healthy owner; neither acquires
// ownership nor observes Git, store configuration, runtime hosts or targets.
func (l *Ledger) reviewPreparedAbandonment(ctx context.Context, id, attemptID string) (preparedAbandonmentPreview, error) {
	var result preparedAbandonmentPreview
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	if !uuidPattern.MatchString(id) || !uuidPattern.MatchString(attemptID) || id == attemptID {
		return result, ErrOperationConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := l.owner.withOwner(func() error {
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		scope, err := readPreparedAbandonmentScope(l.owner, id)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		r := scope.record
		if p := r.PreparedAbandonment; p != nil {
			if !preparedAbandoned(r) || p.Review.AttemptID != attemptID {
				return ErrOperationConflict
			}
			result = preparedAbandonmentPreview{Review: p.Review, IntentDigest: p.IntentDigest}
			return nil
		}
		if !preparedUnstarted(r) {
			return ErrOperationConflict
		}
		review := preparedAbandonmentReview{Version: 1, Mode: "abandon_unstarted", Reason: "operator_request",
			Kind: r.Intent.Action, NamespaceID: r.NamespaceID, RepoID: r.RepoID, OperationID: id,
			OriginalIntentDigest: r.IntentDigest, AttemptID: attemptID, ExpectedRevision: r.Revision,
			ReceiptIdentityDigest: digest("prepared-abandonment-receipt", scope.file.Identity),
			ReceiptDigest:         digest(string(scope.file.Data)), ScopeDigest: scope.digest}
		hash, err := preparedAbandonmentIntent(review)
		if err != nil {
			return err
		}
		result = preparedAbandonmentPreview{Review: review, IntentDigest: hash}
		return nil
	})
	if err != nil {
		return preparedAbandonmentPreview{}, err
	}
	return result, nil
}

func (l *Ledger) applyPreparedAbandonment(ctx context.Context, preview preparedAbandonmentPreview) (preparedAbandonmentResult, error) {
	var result preparedAbandonmentResult
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	review := preview.Review
	hash, err := preparedAbandonmentIntent(review)
	if err != nil || hash != preview.IntentDigest {
		return result, ErrOperationConflict
	}
	err = l.owner.withOwner(func() error {
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		scope, err := readPreparedAbandonmentScope(l.owner, review.OperationID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		r, file := scope.record, scope.file
		if r.NamespaceID != review.NamespaceID || r.RepoID != review.RepoID || r.OperationID != review.OperationID ||
			r.Intent.Action != review.Kind || r.IntentDigest != review.OriginalIntentDigest {
			return ErrOperationConflict
		}
		if p := r.PreparedAbandonment; p != nil {
			if !preparedAbandoned(r) || p.Review.AttemptID != review.AttemptID || p.IntentDigest != hash {
				return ErrOperationConflict
			}
			result = preparedAbandonmentResult{Evidence: *p, Historical: true}
			return nil
		}
		if r.Revision != review.ExpectedRevision ||
			review.ReceiptIdentityDigest != digest("prepared-abandonment-receipt", file.Identity) ||
			review.ReceiptDigest != digest(string(file.Data)) || review.ScopeDigest != scope.digest {
			return ErrStaleReceipt
		}
		if !l.matchesExecutionRoots(r.Intent) || !preparedUnstarted(r) {
			return ErrOperationConflict
		}
		if ctx.Err() != nil {
			return ErrStateBlocked
		}
		current, err := readPreparedAbandonmentScope(l.owner, r.OperationID)
		if err != nil {
			return err
		}
		if ctx.Err() != nil || l.owner.validate() != nil {
			return ErrStateBlocked
		}
		if current.digest != scope.digest || !sameStateFile(file, current.file) {
			return ErrStaleReceipt
		}
		proof := preparedAbandonmentProof{Review: review, IntentDigest: hash, AppliedRevision: r.Revision + 1, PublishingEpoch: l.owner.epoch}
		r.Status, r.ErrorCode = "complete", preparedAbandonmentCode
		r.Revision++
		r.OwnerEpoch, r.PreparedAbandonment = l.owner.epoch, &proof
		if err := l.save(r, &file); err != nil {
			return err
		}
		result.Evidence = proof
		return nil
	})
	if err != nil {
		return preparedAbandonmentResult{}, err
	}
	return result, nil
}
