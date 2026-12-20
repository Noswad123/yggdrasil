package worktree

import (
	"encoding/json"
	"math"
)

const maxHostRecoveryBytes = 2047

// Historical reconciliation proofs remain readable; no new proof is published.
type hostRecoveryReview struct {
	Version               int    `json:"version"`
	NamespaceID           string `json:"namespace_id"`
	RepoID                string `json:"repo_id"`
	OperationID           string `json:"operation_id"`
	AttemptID             string `json:"attempt_id"`
	ExpectedRevision      uint64 `json:"expected_revision"`
	OriginalIntentDigest  string `json:"original_intent_digest"`
	ReceiptIdentityDigest string `json:"receipt_identity_digest"`
	ReceiptDigest         string `json:"receipt_digest"`
	ScopeDigest           string `json:"scope_digest"`
	SourceDigest          string `json:"source_digest"`
}

type hostRecoveryRecord struct {
	Review          hostRecoveryReview `json:"review"`
	IntentDigest    string             `json:"intent_digest"`
	AppliedRevision uint64             `json:"applied_revision"`
	PublishingEpoch string             `json:"publishing_epoch"`
	State           string             `json:"state"`
	ReplyDigest     string             `json:"reply_digest"`
}

func hostRecoveryIntent(review hostRecoveryReview) (string, error) {
	if review.Version != 1 || !uuidPattern.MatchString(review.NamespaceID) || !uuidPattern.MatchString(review.OperationID) || !uuidPattern.MatchString(review.AttemptID) || review.AttemptID == review.OperationID || review.ExpectedRevision == 0 || review.ExpectedRevision == math.MaxUint64 {
		return "", ErrOperationConflict
	}
	for _, hash := range []string{review.RepoID, review.OriginalIntentDigest, review.ReceiptIdentityDigest, review.ReceiptDigest, review.ScopeDigest, review.SourceDigest} {
		if !reconciliationHash(hash) {
			return "", ErrOperationConflict
		}
	}
	data, err := marshalState(review)
	if err != nil {
		return "", err
	}
	return digest("host-recovery.v1", string(data)), nil
}

func validateHostRecoveryEncoding(data []byte) error {
	var proof hostRecoveryRecord
	var fields map[string]json.RawMessage
	if strictJSON(data, &proof) != nil || json.Unmarshal(data, &fields) != nil || len(fields) != 6 {
		return ErrStateBlocked
	}
	for _, name := range []string{"review", "intent_digest", "applied_revision", "publishing_epoch", "state", "reply_digest"} {
		if fields[name] == nil || string(fields[name]) == "null" {
			return ErrStateBlocked
		}
	}
	var review map[string]json.RawMessage
	if json.Unmarshal(fields["review"], &review) != nil || len(review) != 11 {
		return ErrStateBlocked
	}
	for _, name := range []string{"version", "namespace_id", "repo_id", "operation_id", "attempt_id", "expected_revision", "original_intent_digest", "receipt_identity_digest", "receipt_digest", "scope_digest", "source_digest"} {
		if review[name] == nil || string(review[name]) == "null" {
			return ErrStateBlocked
		}
	}
	return nil
}

func validateHostRecoveryRecord(r Receipt, proof hostRecoveryRecord) error {
	hash, err := hostRecoveryIntent(proof.Review)
	if err != nil || hash != proof.IntentDigest || proof.Review.NamespaceID != r.NamespaceID || proof.Review.RepoID != r.RepoID || proof.Review.OperationID != r.OperationID || proof.Review.OriginalIntentDigest != r.IntentDigest || proof.AppliedRevision != proof.Review.ExpectedRevision+1 || proof.AppliedRevision != r.Revision || proof.PublishingEpoch != r.OwnerEpoch || !uuidPattern.MatchString(proof.PublishingEpoch) || r.HostedOpen == nil || r.HostedOpen.Result == nil {
		return ErrStateBlocked
	}
	switch proof.State {
	case "fresh", "absent", "unavailable", "stale", "unknown":
	default:
		return ErrStateBlocked
	}
	if proof.State != "fresh" && r.HostedOpen.Result.Outcome != "unknown" {
		return ErrStateBlocked
	}
	reply, err := marshalState(r.HostedOpen.Result)
	if err != nil || proof.ReplyDigest != digest("host-recovery-reply", string(reply)) {
		return ErrStateBlocked
	}
	data, err := marshalState(proof)
	if err != nil || len(data)+len(`,"reconciliation":`) > maxHostRecoveryBytes {
		return ErrStateBlocked
	}
	return nil
}

func hostedLifecycleGrowthBound(base Receipt, before []byte) bool {
	base.Revision = math.MaxUint64
	base.Status, base.PendingPhase = "uncertain", "presentation"
	base.WorkerEpoch = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	base.ErrorCode = "host_publication_unconfirmed"
	base.Phases.Presentation.State = "unknown"
	after, err := marshalState(base)
	return err == nil && len(after)-len(before)+64+maxHostResultBytes+maxHostRecoveryBytes <= receiptRecoveryHeadroom
}
