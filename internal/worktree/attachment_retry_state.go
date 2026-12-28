package worktree

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
)

const attachmentRetryAction = "attachment_retry"

type attachmentRetryParams struct {
	Version                int    `json:"version"`
	Stage                  string `json:"stage"`
	ParentOperationID      string `json:"parent_operation_id"`
	ParentIntentDigest     string `json:"parent_intent_digest"`
	ParentPlanDigest       string `json:"parent_plan_digest"`
	ExpectedParentRevision uint64 `json:"expected_parent_revision"`
	ParentIdentityDigest   string `json:"parent_identity_digest"`
	ParentReceiptDigest    string `json:"parent_receipt_digest"`
	ReviewScopeDigest      string `json:"review_scope_digest"`
	RegistryID             string `json:"registry_id"`
	CheckoutID             string `json:"checkout_id"`
	CheckoutRef            string `json:"checkout_ref"`
	ConsentDigest          string `json:"consent_digest"`
}

type attachmentRetryReview struct {
	Intent OriginalIntent
	Plan   Plan
}

// This decoder must not call canonicalIntent: canonicalization uses it too.
func decodeAttachmentRetryParams(intent OriginalIntent) (attachmentRetryParams, error) {
	var p attachmentRetryParams
	var fields map[string]json.RawMessage
	if intent.Action != attachmentRetryAction || !validPathInput(intent.SourceDir) || !validPathInput(intent.DataRoot) || !validPathInput(intent.StateRoot) || len(intent.Params) == 0 || len(intent.Params) > MaxRequestBytes || strictJSON(intent.Params, &p) != nil || json.Unmarshal(intent.Params, &fields) != nil || len(fields) != 13 {
		return p, ErrOperationConflict
	}
	for _, name := range []string{"version", "stage", "parent_operation_id", "parent_intent_digest", "parent_plan_digest", "expected_parent_revision", "parent_identity_digest", "parent_receipt_digest", "review_scope_digest", "registry_id", "checkout_id", "checkout_ref", "consent_digest"} {
		if _, ok := fields[name]; !ok {
			return p, ErrOperationConflict
		}
	}
	if p.Version != 1 || p.Stage != "attachment" || !uuidPattern.MatchString(p.ParentOperationID) || !uuidPattern.MatchString(p.RegistryID) || !uuidPattern.MatchString(p.CheckoutID) || !validToken(p.CheckoutRef, 256) || p.ExpectedParentRevision == 0 || p.ExpectedParentRevision == math.MaxUint64 {
		return p, ErrOperationConflict
	}
	for _, hash := range []string{p.ParentIntentDigest, p.ParentPlanDigest, p.ParentIdentityDigest, p.ParentReceiptDigest, p.ReviewScopeDigest, p.ConsentDigest} {
		if !reconciliationHash(hash) {
			return p, ErrOperationConflict
		}
	}
	return p, nil
}

func newAttachmentRetryReview(parent Receipt, parentFile StateFile, scopeDigest, attemptID string) (attachmentRetryReview, error) {
	var result attachmentRetryReview
	if !attachmentRetryParentEligible(parent) || !uuidPattern.MatchString(attemptID) || attemptID == parent.OperationID || !reconciliationHash(scopeDigest) || parent.Revision == 0 || parent.Revision == math.MaxUint64 || parentFile.Identity == "" || len(parentFile.Data) == 0 || len(parentFile.Data) > MaxReceiptBytes {
		return result, ErrOperationConflict
	}
	var decoded Receipt
	if strictJSON(parentFile.Data, &decoded) != nil || !reflect.DeepEqual(decoded, parent) {
		return result, ErrStaleReceipt
	}
	plan := parent.Plan
	parentHash, err := planDigest(plan)
	if err != nil || parentHash != plan.Digest || plan.Action != "create" || plan.OperationID != parent.OperationID || plan.OriginalIntentDigest != parent.IntentDigest || plan.CheckoutRef != "" || plan.Mode != "" || plan.Force || plan.QuiescenceAck != nil || !reconciliationHash(parent.IntentDigest) {
		return result, ErrOperationConflict
	}
	consent, err := marshalState(parent.AttachmentConsent)
	if err != nil {
		return result, err
	}
	p := attachmentRetryParams{Version: 1, Stage: "attachment", ParentOperationID: parent.OperationID,
		ParentIntentDigest: parent.IntentDigest, ParentPlanDigest: plan.Digest, ExpectedParentRevision: parent.Revision,
		ParentIdentityDigest: digest("attachment-retry-parent", parentFile.Identity), ParentReceiptDigest: digest(string(parentFile.Data)),
		ReviewScopeDigest: scopeDigest, RegistryID: parent.RegistryID, CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, ConsentDigest: digest(string(consent))}
	params, err := marshalState(p)
	if err != nil {
		return result, err
	}
	intent := OriginalIntent{Action: attachmentRetryAction, SourceDir: parent.Intent.SourceDir, DataRoot: parent.Intent.DataRoot, StateRoot: parent.Intent.StateRoot, Params: params}
	if _, err := decodeAttachmentRetryParams(intent); err != nil {
		return result, err
	}
	intent, hash, err := canonicalIntent(intent)
	if err != nil {
		return result, err
	}
	plan.Action, plan.OperationID, plan.OriginalIntentDigest = attachmentRetryAction, attemptID, hash
	plan.Digest, err = planDigest(plan)
	if err != nil {
		return result, err
	}
	return attachmentRetryReview{Intent: intent, Plan: plan}, nil
}

func validateAttachmentRetryReceipt(r Receipt) error {
	if r.HostedOpen != nil {
		return ErrStateBlocked
	}
	if r.PreparedAbandonment != nil {
		base, err := preparedAbandonmentBase(r)
		if err != nil {
			return err
		}
		return validateAttachmentRetryReceipt(base)
	}
	p, err := decodeAttachmentRetryParams(r.Intent)
	if err != nil || p.ParentOperationID == r.OperationID || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.ManagedHookDigest != "" || r.LatestReconciliation != nil || r.Plan.CheckoutRef != "" || r.Plan.Mode != "" || r.Plan.Force || r.Plan.QuiescenceAck != nil || r.AttachmentConsent == nil || !r.AttachmentConsent.Initialized || r.Phases.Git.State != "not_attempted" || r.Phases.Setup.State != "not_requested" || r.Phases.Presentation.State != "not_attempted" {
		return ErrStateBlocked
	}
	consent, err := marshalState(r.AttachmentConsent)
	if err != nil || digest(string(consent)) != p.ConsentDigest {
		return ErrStateBlocked
	}
	e := r.AttachmentEffects
	if e != nil && (e.LinksCreated < 0 || e.LinksCreated > 128 || !e.Changed && e.LinksCreated != 0) {
		return ErrStateBlocked
	}
	if r.Status == "prepared" {
		if r.Phases.Attachment.State != "not_attempted" || r.PendingPhase != "" || r.WorkerEpoch != "" || e != nil || r.ErrorCode != "" {
			return ErrStateBlocked
		}
		return nil
	}
	if !uuidPattern.MatchString(r.WorkerEpoch) {
		return ErrStateBlocked
	}
	switch r.Status {
	case "applying", "uncertain":
		if r.Phases.Attachment.State != "unknown" || r.PendingPhase != "attachment" || r.Status == "applying" && (e != nil || r.ErrorCode != "") || r.ErrorCode != "" && !validAttachmentCode(r.ErrorCode) {
			return ErrStateBlocked
		}
	case "complete":
		if r.PendingPhase != "" || e == nil || !e.ReleaseHealthy {
			return ErrStateBlocked
		}
		switch r.Phases.Attachment.State {
		case "succeeded":
			if r.ErrorCode != "" {
				return ErrStateBlocked
			}
		case "already_attached":
			if r.ErrorCode != "" || e.Changed || e.LinksCreated != 0 {
				return ErrStateBlocked
			}
		case "failed":
			if e.Changed || e.LinksCreated != 0 || !validAttachmentCode(r.ErrorCode) {
				return ErrStateBlocked
			}
		default:
			return ErrStateBlocked
		}
	default:
		return ErrStateBlocked
	}
	return nil
}

func attachmentRetryParentEligible(parent Receipt) bool {
	e := parent.AttachmentEffects
	return parent.Intent.Action == "create" && parent.Status == "complete" && parent.PendingPhase == "" && parent.Phases.Git.State == "succeeded" && parent.Phases.Attachment.State == "failed" && e != nil && !e.Changed && e.LinksCreated == 0 && e.ReleaseHealthy && validAttachmentCode(parent.ErrorCode) && parent.AttachmentConsent != nil && parent.AttachmentConsent.Initialized && uuidPattern.MatchString(parent.RegistryID) && uuidPattern.MatchString(parent.CheckoutID) && validToken(parent.CheckoutRef, 256) && parent.ManagedHookDigest == ""
}

func validateAttachmentRetryRelations(reg RegistryState, records []Receipt) error {
	return validateAttachmentRetryRelationsContext(context.Background(), reg, records)
}

func validateAttachmentRetryRelationsContext(ctx context.Context, reg RegistryState, records []Receipt) error {
	parents := make(map[string]Receipt, len(records))
	entries := make(map[string]CheckoutRegistration, len(reg.Entries))
	for _, r := range records {
		parents[r.OperationID] = r
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	for _, entry := range reg.Entries {
		entries[entry.ID] = entry
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	for _, r := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.Intent.Action != attachmentRetryAction {
			continue
		}
		p, err := decodeAttachmentRetryParams(r.Intent)
		if err != nil || p.ParentOperationID == r.OperationID {
			return ErrStateBlocked
		}
		parent, ok := parents[p.ParentOperationID]
		if !ok || !attachmentRetryParentEligible(parent) || p.ParentIntentDigest != parent.IntentDigest || p.ParentPlanDigest != parent.Plan.Digest || p.ExpectedParentRevision > parent.Revision || p.RegistryID != parent.RegistryID || p.RegistryID != reg.ID || p.CheckoutID != parent.CheckoutID || p.CheckoutRef != parent.CheckoutRef || r.AttachmentConsent == nil || *r.AttachmentConsent != *parent.AttachmentConsent || r.Intent.SourceDir != parent.Intent.SourceDir || r.Intent.DataRoot != parent.Intent.DataRoot || r.Intent.StateRoot != parent.Intent.StateRoot {
			return ErrStateBlocked
		}
		consent, err := marshalState(parent.AttachmentConsent)
		if err != nil || digest(string(consent)) != p.ConsentDigest {
			return ErrStateBlocked
		}
		plan := r.Plan
		plan.Action, plan.OperationID, plan.OriginalIntentDigest, plan.Digest = "create", parent.OperationID, parent.IntentDigest, parent.Plan.Digest
		if !reflect.DeepEqual(plan, parent.Plan) || plan.CheckoutRef != "" || plan.Mode != "" || plan.Force || plan.QuiescenceAck != nil {
			return ErrStateBlocked
		}
		entry, ok := entries[parent.CheckoutID]
		if !ok || entry.OperationID != parent.OperationID || entry.Path != parent.Plan.Path || entry.CheckoutRef != parent.CheckoutRef || entry.Head != parent.Plan.BaseCommit || entry.Branch != parent.Plan.Branch {
			return ErrStateBlocked
		}
	}
	return nil
}

// All retained attempts matter; UUID ordering is not stage ordering.
func attachmentRetryHistory(records []Receipt, parentID string) error {
	busy := false
	for _, r := range records {
		if r.Intent.Action != attachmentRetryAction {
			continue
		}
		p, err := decodeAttachmentRetryParams(r.Intent)
		if err != nil {
			return ErrStateBlocked
		}
		if p.ParentOperationID != parentID {
			continue
		}
		if r.PreparedAbandonment != nil {
			if validateAttachmentRetryReceipt(r) != nil || !preparedAbandoned(r) {
				return ErrStateBlocked
			}
			continue // A valid terminal proof admits no effect and resolves no worker.
		}
		if r.Phases.Attachment.State == "succeeded" || r.Phases.Attachment.State == "already_attached" {
			return ErrOperationConflict
		}
		e := r.AttachmentEffects
		if r.Status != "complete" || r.PendingPhase != "" || r.Phases.Attachment.State != "failed" || e == nil || e.Changed || e.LinksCreated != 0 || !e.ReleaseHealthy || !validAttachmentCode(r.ErrorCode) {
			busy = true
		}
	}
	if busy {
		return ErrOperationBusy
	}
	return nil
}

// The caller holds owner.mu throughout preflight, publication and execution.
func (l *Ledger) prepareAttachmentRetryLocked(review attachmentRetryReview, parent Receipt) (Receipt, StateFile, error) {
	if l == nil || l.owner == nil {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	canonical, hash, err := canonicalIntent(review.Intent)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	p, err := decodeAttachmentRetryParams(canonical)
	ns := l.owner.ns
	if err != nil || !uuidPattern.MatchString(review.Plan.OperationID) || review.Plan.OperationID == p.ParentOperationID || p.ParentOperationID != parent.OperationID || review.Plan.Action != attachmentRetryAction || review.Plan.OriginalIntentDigest != hash || review.Plan.RepoID != ns.RepoID || review.Plan.SourceDir != l.owner.repo.SourceDir || !validPathInput(review.Plan.Path) || !l.matchesExecutionRoots(canonical) || filepath.Join(canonical.StateRoot, ns.RepoID) != ns.Root {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	planHash, err := planDigest(review.Plan)
	if err != nil || planHash != review.Plan.Digest {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	scope, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, review.Plan.OperationID)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if scope.attempt != nil {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	if scope.fullDigest != p.ReviewScopeDigest {
		return Receipt{}, StateFile{}, ErrStaleReceipt
	}
	if scope.entry.Retired || !attachmentRetryParentEligible(scope.parent) {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	if err := attachmentRetryHistory(scope.records, p.ParentOperationID); err != nil {
		return Receipt{}, StateFile{}, err
	}
	current, parentFile, err := l.load(parent.OperationID)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if !reflect.DeepEqual(current, parent) {
		return Receipt{}, StateFile{}, ErrStaleReceipt
	}
	expected, err := newAttachmentRetryReview(parent, parentFile, p.ReviewScopeDigest, review.Plan.OperationID)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if !reflect.DeepEqual(expected, attachmentRetryReview{Intent: canonical, Plan: review.Plan}) {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	records, err := l.all()
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if err := l.capacity(records); err != nil {
		return Receipt{}, StateFile{}, err
	}
	for _, other := range records {
		if other.OperationID == review.Plan.OperationID {
			return Receipt{}, StateFile{}, ErrOperationConflict
		}
		if !leftoverRecovered(other) && (other.PendingPhase == "git" || other.Status != "complete" && (overlapsPath(review.Plan.Path, other.Plan.Path) || review.Plan.Branch != "" && review.Plan.Branch == other.Plan.Branch)) {
			return Receipt{}, StateFile{}, ErrOperationBusy
		}
	}
	consent := *parent.AttachmentConsent
	r := Receipt{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID, OperationID: review.Plan.OperationID, Intent: canonical, IntentDigest: hash, Plan: review.Plan, Revision: 1, Status: "prepared", OwnerEpoch: l.owner.epoch, Phases: emptyPhases(), AttachmentConsent: &consent}
	if !receiptAdmissionFits(r) {
		return Receipt{}, StateFile{}, ErrCapacityExceeded
	}
	if err := l.save(r, nil); err != nil {
		return Receipt{}, StateFile{}, err
	}
	published := l.owner.lastPublication
	file, err := l.owner.readReceiptFile(r.OperationID)
	if err != nil || !sameStateFile(file, published) {
		l.owner.poisoned = true
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	return r, published, nil
}

func (l *Ledger) beginAttachmentRetryLocked(prepared Receipt, file StateFile) (WorkerTicket, Receipt, StateFile, error) {
	if l == nil || l.owner == nil {
		return WorkerTicket{}, Receipt{}, StateFile{}, ErrStateBlocked
	}
	r, current, err := l.load(prepared.OperationID)
	if err != nil {
		return WorkerTicket{}, Receipt{}, StateFile{}, err
	}
	if !sameStateFile(current, file) || !reflect.DeepEqual(r, prepared) || r.Revision == math.MaxUint64 || r.Status != "prepared" {
		return WorkerTicket{}, Receipt{}, StateFile{}, ErrStaleReceipt
	}
	if validateAttachmentRetryReceipt(r) != nil || !l.matchesExecutionRoots(r.Intent) {
		return WorkerTicket{}, Receipt{}, StateFile{}, ErrOperationConflict
	}
	if err := l.attachmentRetryParentWitnessLocked(r); err != nil {
		return WorkerTicket{}, Receipt{}, StateFile{}, err
	}
	r.Phases.Attachment.State, r.Status, r.PendingPhase = "unknown", "applying", "attachment"
	r.Revision++
	r.OwnerEpoch, r.WorkerEpoch = l.owner.epoch, l.owner.epoch
	if err := l.save(r, &file); err != nil {
		return WorkerTicket{}, Receipt{}, StateFile{}, err
	}
	published := l.owner.lastPublication
	current, err = l.owner.readReceiptFile(r.OperationID)
	if err != nil || !sameStateFile(current, published) {
		l.owner.poisoned = true
		return WorkerTicket{}, Receipt{}, StateFile{}, ErrStateBlocked
	}
	ticket := WorkerTicket{NamespaceID: r.NamespaceID, OperationID: r.OperationID, OriginEpoch: r.WorkerEpoch, Revision: r.Revision, Phase: "attachment", ReceiptIdentity: published.Identity, ReceiptDigest: digest(string(published.Data))}
	return ticket, r, published, nil
}

func (l *Ledger) finishAttachmentRetryLocked(ticket WorkerTicket, pendingFile StateFile, outcome string, effects AttachmentEffects, code string) (Receipt, error) {
	if l == nil || l.owner == nil {
		return Receipt{}, ErrStateBlocked
	}
	r, file, err := l.load(ticket.OperationID)
	if err != nil {
		return Receipt{}, err
	}
	if !sameStateFile(file, pendingFile) || ticket.ReceiptIdentity != file.Identity || ticket.ReceiptDigest != digest(string(file.Data)) || ticket.Phase != "attachment" || r.NamespaceID != ticket.NamespaceID || r.WorkerEpoch != ticket.OriginEpoch || r.Revision != ticket.Revision || r.Revision == math.MaxUint64 || r.Status != "applying" || r.PendingPhase != "attachment" {
		return Receipt{}, ErrStaleReceipt
	}
	if validateAttachmentRetryReceipt(r) != nil || !l.matchesExecutionRoots(r.Intent) || outcome != "succeeded" && outcome != "already_attached" && outcome != "failed" && outcome != "unknown" {
		return Receipt{}, ErrOperationConflict
	}
	if err := l.attachmentRetryParentWitnessLocked(r); err != nil {
		return Receipt{}, err
	}
	r.Phases.Attachment.State, r.AttachmentEffects, r.ErrorCode = outcome, &effects, code
	r.Revision++
	r.OwnerEpoch = l.owner.epoch
	if outcome == "unknown" {
		r.Status = "uncertain"
	} else {
		r.Status, r.PendingPhase = "complete", ""
	}
	// Unsafe failures are rejected, never mislabeled as known no-effect results.
	if validateAttachmentRetryReceipt(r) != nil {
		return Receipt{}, ErrOperationConflict
	}
	if err := l.save(r, &file); err != nil {
		return Receipt{}, err
	}
	return r, nil
}

// Fresh transitions require the original reviewed parent instance. This must
// not be used for historical decoding: later reconciliation remains valid
// history, but cannot silently refresh a prepared/pending worker's authority.
func (l *Ledger) attachmentRetryParentWitnessLocked(r Receipt) error {
	p, err := decodeAttachmentRetryParams(r.Intent)
	if err != nil {
		return err
	}
	parent, file, err := l.load(p.ParentOperationID)
	if err != nil {
		return err
	}
	if parent.Revision != p.ExpectedParentRevision || digest("attachment-retry-parent", file.Identity) != p.ParentIdentityDigest || digest(string(file.Data)) != p.ParentReceiptDigest {
		return ErrStaleReceipt
	}
	if !attachmentRetryParentEligible(parent) {
		return ErrOperationConflict
	}
	return nil
}
