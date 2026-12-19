package worktree

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"time"
)

const maxHostRecoveryBytes = 2047

// Only the latest proof is retained. The reply lives in Result, not a second
// unbounded log or an association collection.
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

type hostRecoveryScope struct {
	target hostedOpenTarget
	record Receipt
	file   StateFile
}

func readHostRecoveryScope(ns Namespace, repo Repository, operationID string) (hostRecoveryScope, error) {
	var zero hostRecoveryScope
	file, err := readNamespaceReceipt(ns, operationID)
	if err != nil {
		return zero, err
	}
	r, err := decodeReceipt(ns, operationID, file)
	if err != nil || r.Intent.Action != hostedOpenAction {
		return zero, ErrStateBlocked
	}
	p, err := decodeHostedOpenParams(r.Intent)
	if err != nil {
		return zero, err
	}
	target, err := readHostedOpenTarget(ns, repo, p.ParentOperationID)
	if err != nil {
		return zero, err
	}
	found := false
	for _, record := range target.records {
		if reflect.DeepEqual(record, r) {
			found = true
		}
	}
	again, err := readNamespaceReceipt(ns, operationID)
	if !found || err != nil || !sameStateFile(file, again) {
		return zero, ErrStaleReceipt
	}
	return hostRecoveryScope{target, r, file}, nil
}

func hostRecoveryMatches(review hostRecoveryReview, scope hostRecoveryScope) bool {
	return review.NamespaceID == scope.record.NamespaceID && review.RepoID == scope.record.RepoID && review.OperationID == scope.record.OperationID && review.OriginalIntentDigest == scope.record.IntentDigest && review.ExpectedRevision == scope.record.Revision && review.ReceiptIdentityDigest == digest("host-recovery-receipt", scope.file.Identity) && review.ReceiptDigest == digest(string(scope.file.Data)) && review.ScopeDigest == scope.target.recordScopeDigest
}

func qualifyHostRecoveryTarget(ctx context.Context, repo Repository, scope hostRecoveryScope) error {
	if scope.target.entry.Retired {
		return ErrPlanChanged
	}
	fresh, err := Discover(ctx, repo.SourceDir)
	if err != nil || fresh.Repository != repo || ctx.Err() != nil {
		return ErrStateBlocked
	}
	// Registration's branch/HEAD are historical creation facts. Like the
	// original hosted ACK, recovery qualifies the current checkout incarnation,
	// not whether its branch has remained unchanged since creation.
	for _, c := range fresh.Checkouts {
		if c.Path != scope.record.Plan.Path || c.CheckoutRef != scope.target.entry.CheckoutRef || !c.Available || c.Main && scope.target.entry.OriginKind != registerExistingAction || c.Bare || c.Prunable {
			continue
		}
		root, err := PathIdentity(c.Path)
		if err == nil && digest("hosted-open-root", root) == scope.record.HostedOpen.RootIdentityDigest {
			return nil
		}
	}
	return ErrPlanChanged
}

// Read-only review allocates no receipt, reservation or worker.
func (e Engine) reviewHostedRecovery(ctx context.Context, source, operationID, attemptID string) (hostRecoveryReview, error) {
	if !uuidPattern.MatchString(operationID) || !uuidPattern.MatchString(attemptID) || operationID == attemptID {
		return hostRecoveryReview{}, ErrOperationConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	e, err := e.normalizedRoots()
	if err != nil {
		return hostRecoveryReview{}, err
	}
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return hostRecoveryReview{}, err
	}
	snapshot, err := Discover(ctx, source)
	if err != nil {
		return hostRecoveryReview{}, err
	}
	scope, err := readHostRecoveryScope(ns, snapshot.Repository, operationID)
	if err != nil {
		return hostRecoveryReview{}, err
	}
	if latest := scope.record.HostedOpen.Reconciliation; latest != nil && latest.Review.AttemptID == attemptID {
		if latest.Review.SourceDigest != digest("host-recovery-source", snapshot.Repository.SourceDir) {
			return hostRecoveryReview{}, ErrOperationConflict
		}
		return latest.Review, nil
	}
	if scope.record.PendingPhase != "presentation" || scope.record.Status != "applying" && scope.record.Status != "uncertain" {
		return hostRecoveryReview{}, ErrOperationConflict
	}
	review := hostRecoveryReview{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID, OperationID: operationID, AttemptID: attemptID, ExpectedRevision: scope.record.Revision, OriginalIntentDigest: scope.record.IntentDigest, ReceiptIdentityDigest: digest("host-recovery-receipt", scope.file.Identity), ReceiptDigest: digest(string(scope.file.Data)), ScopeDigest: scope.target.recordScopeDigest, SourceDigest: digest("host-recovery-source", snapshot.Repository.SourceDir)}
	_, err = hostRecoveryIntent(review)
	return review, err
}

// This coordinator owns both leases. InspectPresentation runs synchronously
// outside all leases, with the ORIGINAL call. No Present or worker is created.
func (e Engine) applyHostedRecovery(ctx context.Context, source string, review hostRecoveryReview, catalog *hostCatalog) (result hostedOpenResult, resultErr error) {
	return e.applyHostedRecoveryWithHooks(ctx, source, review, catalog, hostedOpenHooks{})
}

func (e Engine) applyHostedRecoveryWithHooks(ctx context.Context, source string, review hostRecoveryReview, catalog *hostCatalog, hooks hostedOpenHooks) (result hostedOpenResult, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hash, err := hostRecoveryIntent(review)
	if err != nil {
		return result, err
	}
	e, err = e.normalizedRoots()
	if err != nil {
		return result, err
	}
	var owner *Owner
	release := func() error {
		if owner == nil {
			return nil
		}
		err := owner.Close()
		owner = nil
		return err
	}
	defer func() {
		if release() != nil {
			resultErr = ErrStateBlocked
		}
	}()
	owner, err = AcquireOwner(ctx, e, source, false)
	if err != nil {
		return result, err
	}
	var scope hostRecoveryScope
	var adapter hostAdapter
	var call hostCall
	err = owner.withOwner(func() error {
		var err error
		if review.SourceDigest != digest("host-recovery-source", owner.repo.SourceDir) {
			return ErrOperationConflict
		}
		scope, err = readHostRecoveryScope(owner.ns, owner.repo, review.OperationID)
		if err != nil {
			return err
		}
		r := scope.record
		if r.NamespaceID != review.NamespaceID || r.RepoID != review.RepoID || r.IntentDigest != review.OriginalIntentDigest || !NewLedger(owner).matchesExecutionRoots(r.Intent) {
			return ErrOperationConflict
		}
		if latest := r.HostedOpen.Reconciliation; latest != nil && latest.Review.AttemptID == review.AttemptID {
			if latest.IntentDigest != hash {
				return ErrOperationConflict
			}
			result.Receipt, result.Historical = &r, true
			return nil
		}
		if !hostRecoveryMatches(review, scope) || r.Revision == math.MaxUint64 {
			return ErrStaleReceipt
		}
		if r.PendingPhase != "presentation" || r.Status != "applying" && r.Status != "uncertain" {
			return ErrOperationConflict
		}
		if err := qualifyHostRecoveryTarget(ctx, owner.repo, scope); err != nil {
			return err
		}
		call, err = hostedOpenCall(r)
		if err != nil {
			return err
		}
		adapter, err = catalog.resolve(call.Destination)
		result.Receipt = &r
		return err
	})
	if err != nil {
		return result, err
	}
	if release() != nil {
		return result, ErrStateBlocked
	}
	if result.Historical {
		return result, nil
	}
	if ctx.Err() != nil {
		return result, ErrStateBlocked
	}
	obs, callErr := adapter.InspectPresentation(ctx, hostPresentationRequest{Call: call})
	r := scope.record
	p, _ := decodeHostedOpenParams(r.Intent)
	if callErr != nil || ctx.Err() != nil || validateHostPresentationObservation(obs, call, r.HostedOpen.Profile.References) != nil || obs.Reply != nil && validateHostedReply(*obs.Reply, call, r.HostedOpen.Profile.References, p) != nil {
		obs = hostPresentationObservation{Version: 1, Call: call, State: "unknown"}
	}
	reply := hostPresentationReply{Version: 1, Call: call, Outcome: "unknown", Effect: "unknown"}
	if obs.State == "fresh" {
		reply = *obs.Reply
	}
	data, err := marshalState(reply)
	var frozen hostPresentationReply
	if err != nil || strictJSON(data, &frozen) != nil {
		return result, ErrStateBlocked
	}
	reply = frozen
	result.ObservedHost = &reply
	if ctx.Err() != nil {
		return result, ErrStateBlocked
	}
	owner, err = AcquireOwner(ctx, e, source, false)
	if err != nil {
		return result, err
	}
	if hooks.beforeACK != nil {
		hooks.beforeACK(owner)
	}
	err = owner.withOwner(func() error {
		current, err := readHostRecoveryScope(owner.ns, owner.repo, review.OperationID)
		if err != nil {
			return err
		}
		if owner.ns != scope.target.ns || !sameStateFile(owner.manifest, scope.target.manifest) || !sameStateFile(owner.pin, scope.target.pin) || !sameStateFile(current.file, scope.file) || !hostRecoveryMatches(review, current) {
			return ErrStaleReceipt
		}
		if err := qualifyHostRecoveryTarget(ctx, owner.repo, current); err != nil {
			return err
		}
		// Inspection is not publication authority until these physical/control
		// checks and the final save CAS have succeeded.
		ns, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(owner.ns.Root)}, owner.repo)
		if err != nil || ns != scope.target.ns || !sameStateFile(manifest, scope.target.manifest) || !sameStateFile(pin, scope.target.pin) {
			return ErrStaleReceipt
		}
		evidence := *r.HostedOpen
		evidence.Result = &reply
		r.HostedOpen = &evidence
		r.Revision++
		r.OwnerEpoch = owner.epoch
		r.Phases.Presentation.State = reply.Outcome
		r.ErrorCode = ""
		if reply.Outcome == "unknown" {
			r.Status, r.PendingPhase, r.ErrorCode = "uncertain", "presentation", "host_unknown"
		} else {
			r.Status, r.PendingPhase = "complete", ""
			if reply.Outcome == "failed" {
				r.ErrorCode = "host_failed"
			}
		}
		evidence.Reconciliation = &hostRecoveryRecord{Review: review, IntentDigest: hash, AppliedRevision: r.Revision, PublishingEpoch: owner.epoch, State: obs.State, ReplyDigest: digest("host-recovery-reply", string(data))}
		if validateHostedOpenReceipt(r) != nil {
			return ErrStateBlocked
		}
		if err := NewLedger(owner).save(r, &scope.file); err != nil {
			return err
		}
		result.Receipt = &r
		return nil
	})
	if err != nil {
		return result, err
	}
	if release() != nil {
		return result, ErrStateBlocked
	}
	return result, nil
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
