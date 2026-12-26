package worktree

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
)

// removalEvidence is immutable admission evidence, not permission to remove a
// checkout or to resume a worker from historical metadata.
type removalEvidence struct {
	Version              int    `json:"version"`
	RegistryID           string `json:"registry_id"`
	CheckoutID           string `json:"checkout_id"`
	CreationOperationID  string `json:"creation_operation_id"`
	CreationIntentDigest string `json:"creation_intent_digest"`
	CreationPlanDigest   string `json:"creation_plan_digest"`
	ParentRevision       uint64 `json:"parent_revision"`
	ParentIdentityDigest string `json:"parent_identity_digest"`
	ParentReceiptDigest  string `json:"parent_receipt_digest"`
	ReviewScopeDigest    string `json:"review_scope_digest"`
	TargetRootIdentity   string `json:"target_root_identity"`
	ProtectionDigest     string `json:"protection_digest"`
	HostDigest           string `json:"host_digest"`
	LossDigest           string `json:"loss_digest"`
	Dirty                bool   `json:"dirty"`
	LossEntries          int    `json:"loss_entries"`
	SettledCreateDigest  string `json:"settled_create_digest,omitempty"`
}

func removalEvidenceFromReview(review protectedRemovalReview) (removalEvidence, error) {
	e := removalEvidence{Version: 1, RegistryID: review.RegistryID, CheckoutID: review.CheckoutID,
		CreationOperationID: review.CreationOperationID, CreationIntentDigest: review.CreationIntentDigest,
		CreationPlanDigest: review.CreationPlanDigest, ParentRevision: review.ParentRevision,
		ParentIdentityDigest: review.ParentIdentityDigest, ParentReceiptDigest: review.ParentReceiptDigest,
		ReviewScopeDigest: review.ScopeDigest, TargetRootIdentity: review.TargetRootIdentity,
		ProtectionDigest: review.ProtectionDigest, HostDigest: review.HostDigest,
		LossDigest: review.Loss.Digest, Dirty: review.Loss.Dirty, LossEntries: review.Loss.Entries, SettledCreateDigest: review.SettledCreateDigest}
	if err := validateRemovalBinding(review.Intent, review.Plan, e); err != nil {
		return removalEvidence{}, err
	}
	return e, nil
}

// Shape checks are pure. Runtime, hook, private-store and physical target
// observations belong to the review/executor, never to historical decoding.
func validateRemovalBinding(intent OriginalIntent, plan Plan, e removalEvidence) error {
	if e.Version != 1 || !uuidPattern.MatchString(e.RegistryID) || !uuidPattern.MatchString(e.CheckoutID) || !uuidPattern.MatchString(e.CreationOperationID) || e.ParentRevision == 0 || e.ParentRevision == math.MaxUint64 || !validToken(e.TargetRootIdentity, 256) || e.LossEntries < 0 || e.LossEntries > 4096 || e.Dirty != (e.LossEntries > 0) {
		return ErrOperationConflict
	}
	for _, hash := range []string{e.CreationIntentDigest, e.CreationPlanDigest, e.ParentIdentityDigest, e.ParentReceiptDigest, e.ReviewScopeDigest, e.ProtectionDigest, e.HostDigest, e.LossDigest} {
		if !reconciliationHash(hash) {
			return ErrOperationConflict
		}
	}
	canonical, hash, err := canonicalIntent(intent)
	if err != nil || intent.Action != "remove" || plan.Action != "remove" || plan.Version != Version || !uuidPattern.MatchString(plan.OperationID) || plan.OperationID == e.CreationOperationID || !reconciliationHash(plan.RepoID) || !reconciliationHash(plan.InventoryRevision) || plan.OriginalIntentDigest != hash || intent.SourceDir != plan.SourceDir {
		return ErrOperationConflict
	}
	for _, p := range []string{canonical.SourceDir, canonical.DataRoot, canonical.StateRoot, plan.Path} {
		if !validPathInput(p) || filepath.Clean(p) != p {
			return ErrOperationConflict
		}
	}
	mode := "operator_quiescent"
	if e.SettledCreateDigest != "" {
		if !reconciliationHash(e.SettledCreateDigest) {
			return ErrOperationConflict
		}
		mode = "recover_leftover"
	}
	if overlapsPath(plan.Path, plan.SourceDir) || overlapsPath(plan.Path, intent.DataRoot) || overlapsPath(plan.Path, intent.StateRoot) || !validToken(plan.CheckoutRef, 256) || plan.BranchMode != "" || plan.Branch != "" && (!branchSyntax(plan.Branch) || len(plan.Branch) > MaxPathBytes) || !validOID(plan.BaseCommit) || plan.ParentPath != filepath.Dir(plan.Path) || !validToken(plan.ParentIdentity, 256) || plan.Mode != mode || plan.QuiescenceAck == nil || !plan.QuiescenceAck.Confirmed || plan.QuiescenceAck.CheckoutRef != plan.CheckoutRef || e.Dirty && !plan.Force {
		return ErrOperationConflict
	}
	var params RemoveParams
	if strictJSON(canonical.Params, &params) != nil || params.CheckoutRef != plan.CheckoutRef || params.CheckoutID != "" && params.CheckoutID != e.CheckoutID || params.Path != "" && (!validPathInput(params.Path) || filepath.Clean(params.Path) != plan.Path) || params.Force != plan.Force || params.Mode != plan.Mode || params.QuiescenceAck == nil || !params.QuiescenceAck.Confirmed || params.QuiescenceAck.CheckoutRef != plan.CheckoutRef {
		return ErrOperationConflict
	}
	if mode == "recover_leftover" && params.OriginOperationID != e.CreationOperationID || mode == "operator_quiescent" && params.OriginOperationID != "" {
		return ErrOperationConflict
	}
	computed, err := planDigest(plan)
	if err != nil || computed != plan.Digest {
		return ErrOperationConflict
	}
	return nil
}

// Called after strict receipt decoding; presence is separate from zero-value
// validation because false and zero are meaningful loss observations.
func validateRemovalEncoding(data []byte) error {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return ErrStateBlocked
	}
	raw, ok := envelope["removal"]
	if !ok {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 16 && len(fields) != 17 {
		return ErrStateBlocked
	}
	if v, ok := fields["settled_create_digest"]; ok {
		var hash string
		if json.Unmarshal(v, &hash) != nil || !reconciliationHash(hash) {
			return ErrStateBlocked
		}
	} else if len(fields) != 16 {
		return ErrStateBlocked
	}
	for _, name := range []string{"version", "registry_id", "checkout_id", "creation_operation_id", "creation_intent_digest", "creation_plan_digest", "parent_revision", "parent_identity_digest", "parent_receipt_digest", "review_scope_digest", "target_root_identity", "protection_digest", "host_digest", "loss_digest", "dirty", "loss_entries"} {
		if value, ok := fields[name]; !ok || string(value) == "null" {
			return ErrStateBlocked
		}
	}
	return nil
}

func validRemovalCode(code string) bool {
	switch code {
	case "removal_not_started", "removal_cleanup_unconfirmed", "removal_command_failed", "removal_observation_unconfirmed", "removal_private_survival_unconfirmed", "removal_retirement_unconfirmed":
		return true
	}
	return false
}

func validateRemovalReceipt(r Receipt) error {
	if r.HostedOpen != nil {
		return ErrStateBlocked
	}
	if r.PreparedAbandonment != nil {
		base, err := preparedAbandonmentBase(r)
		if err != nil {
			return err
		}
		return validateRemovalReceipt(base)
	}
	if r.Removal == nil || r.Intent.Action != "remove" || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.AttachmentConsent == nil || r.ManagedHookDigest != "" || r.LatestReconciliation != nil || r.AttachmentEffects != nil || r.Phases.Attachment.State != "not_attempted" || r.Phases.Setup.State != "not_requested" || r.Phases.Presentation.State != "not_attempted" || validateRemovalBinding(r.Intent, r.Plan, *r.Removal) != nil {
		return ErrStateBlocked
	}
	switch r.Status {
	case "prepared":
		if r.Phases.Git.State != "not_attempted" || r.PendingPhase != "" || r.WorkerEpoch != "" || r.ErrorCode != "" {
			return ErrStateBlocked
		}
	case "applying", "uncertain":
		if r.Phases.Git.State != "unknown" || r.PendingPhase != "git" || !uuidPattern.MatchString(r.WorkerEpoch) || r.Status == "applying" && r.ErrorCode != "" || r.ErrorCode != "" && !validRemovalCode(r.ErrorCode) {
			return ErrStateBlocked
		}
	case "complete":
		if r.PendingPhase != "" || !uuidPattern.MatchString(r.WorkerEpoch) {
			return ErrStateBlocked
		}
		switch r.Phases.Git.State {
		case "succeeded":
			if r.ErrorCode != "" {
				return ErrStateBlocked
			}
		case "failed":
			// Only a proven pre-command refusal is a known no-effect failure.
			if r.ErrorCode != "removal_not_started" {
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

func removalParentMatches(r, parent Receipt) bool {
	e := r.Removal
	if e != nil && e.SettledCreateDigest != "" {
		return leftoverParentMatches(r, parent)
	}
	return e != nil && removalParentEligible(parent) && e.CreationOperationID == parent.OperationID && e.CreationIntentDigest == parent.IntentDigest && e.CreationPlanDigest == parent.Plan.Digest && e.ParentRevision <= parent.Revision && e.RegistryID == parent.RegistryID && e.CheckoutID == parent.CheckoutID && r.Plan.Path == parent.Plan.Path && r.Plan.CheckoutRef == parent.CheckoutRef && r.AttachmentConsent != nil && parent.AttachmentConsent != nil && *r.AttachmentConsent == *parent.AttachmentConsent && r.Intent.DataRoot == parent.Intent.DataRoot && r.Intent.StateRoot == parent.Intent.StateRoot
}

func removalEntryMatches(r, parent Receipt, reg RegistryState, entry CheckoutRegistration) bool {
	e := r.Removal
	ref := parent.CheckoutRef
	if e != nil && e.SettledCreateDigest != "" && parent.SettledCreate != nil {
		ref = parent.SettledCreate.CheckoutRef
	}
	return e != nil && reg.ID == e.RegistryID && entry.ID == e.CheckoutID && entry.OperationID == e.CreationOperationID && entry.Path == r.Plan.Path && entry.CheckoutRef == r.Plan.CheckoutRef && entry.Path == parent.Plan.Path && entry.CheckoutRef == ref && entry.Head == parent.Plan.BaseCommit && entry.Branch == parent.Plan.Branch
}

func validateRemovalRelations(reg RegistryState, records []Receipt) error {
	return validateRemovalRelationsContext(context.Background(), reg, records)
}

func validateRemovalRelationsContext(ctx context.Context, reg RegistryState, records []Receipt) error {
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
		if r.Removal == nil {
			continue
		}
		parent, ok := parents[r.Removal.CreationOperationID]
		if !ok || validateRemovalReceipt(r) != nil || !removalParentMatches(r, parent) {
			return ErrStateBlocked
		}
		entry, ok := entries[r.Removal.CheckoutID]
		if !ok && r.Removal.SettledCreateDigest != "" && r.Phases.Git.State != "succeeded" {
			continue
		}
		if !ok || !removalEntryMatches(r, parent, reg, entry) || r.Phases.Git.State == "succeeded" && !entry.Retired {
			return ErrStateBlocked
		}
	}
	return validateLeftoverRecoveryRelationsContext(ctx, reg, records)
}

// The caller holds owner.mu throughout admission, publication and execution.
func (l *Ledger) prepareRemovalLocked(review protectedRemovalReview, parent Receipt, authority ...removalHostChecker) (Receipt, StateFile, error) {
	if l == nil || l.owner == nil {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	evidence, err := removalEvidenceFromReview(review)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	canonical, hash, err := canonicalIntent(review.Intent)
	ns := l.owner.ns
	if err != nil || review.Plan.RepoID != ns.RepoID || review.Plan.SourceDir != l.owner.repo.SourceDir || !l.matchesExecutionRoots(canonical) || filepath.Join(canonical.StateRoot, ns.RepoID) != ns.Root || parent.OperationID != evidence.CreationOperationID {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	scope, err := readRemovalScope(l.owner, evidence.CreationOperationID, review.Plan.OperationID)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if scope.attempt != nil {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	if scope.fullDigest != evidence.ReviewScopeDigest || !reflect.DeepEqual(scope.parent, parent) || parent.Revision != evidence.ParentRevision || digest("removal-parent", scope.parentFile.Identity) != evidence.ParentIdentityDigest || digest(string(scope.parentFile.Data)) != evidence.ParentReceiptDigest {
		return Receipt{}, StateFile{}, ErrStaleReceipt
	}
	if (!removalParentEligible(parent) && !(evidence.SettledCreateDigest != "" && leftoverOriginEligible(parent))) || scope.entry.Retired {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	var host removalHostChecker
	if len(authority) == 1 {
		host = authority[0]
	}
	if !removalAuthorityCovers(scope.records, evidence.CheckoutID, review.Plan.CheckoutRef, host) {
		return Receipt{}, StateFile{}, ErrOperationBusy
	}
	consent := *parent.AttachmentConsent
	r := Receipt{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID, OperationID: review.Plan.OperationID, Intent: canonical, IntentDigest: hash, Plan: review.Plan, Revision: 1, Status: "prepared", OwnerEpoch: l.owner.epoch, Phases: emptyPhases(), AttachmentConsent: &consent, Removal: &evidence}
	reg, err := decodeRegistry(ns, scope.registryFile)
	if err != nil || !removalParentMatches(r, parent) || !(evidence.SettledCreateDigest != "" && scope.entry.ID == "") && !removalEntryMatches(r, parent, reg, scope.entry) {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	for _, other := range scope.records {
		if evidence.SettledCreateDigest != "" && other.OperationID == parent.OperationID && leftoverParentMatches(r, other) {
			continue
		}
		if other.OperationID == r.OperationID {
			return Receipt{}, StateFile{}, ErrOperationConflict
		}
		if !leftoverRecovered(other) && (other.PendingPhase == "git" || other.Status != "complete" && (overlapsPath(r.Plan.Path, other.Plan.Path) || r.Plan.Branch != "" && r.Plan.Branch == other.Plan.Branch)) {
			return Receipt{}, StateFile{}, ErrOperationBusy
		}
	}
	if err := l.capacity(scope.records); err != nil {
		return Receipt{}, StateFile{}, err
	}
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

func (l *Ledger) beginRemovalLocked(prepared Receipt, file StateFile) (WorkerTicket, Receipt, StateFile, error) {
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
	if validateRemovalReceipt(r) != nil || !l.matchesExecutionRoots(r.Intent) {
		return WorkerTicket{}, Receipt{}, StateFile{}, ErrOperationConflict
	}
	if err := l.removalParentWitnessLocked(r); err != nil {
		return WorkerTicket{}, Receipt{}, StateFile{}, err
	}
	r.Phases.Git.State, r.Status, r.PendingPhase = "unknown", "applying", "git"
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
	ticket := WorkerTicket{NamespaceID: r.NamespaceID, OperationID: r.OperationID, OriginEpoch: r.WorkerEpoch, Revision: r.Revision, Phase: "git", ReceiptIdentity: published.Identity, ReceiptDigest: digest(string(published.Data))}
	return ticket, r, published, nil
}

// Both finalization and retirement consume the exact pending typed worker.
func (l *Ledger) pendingRemovalLocked(ticket WorkerTicket, pendingFile StateFile) (Receipt, StateFile, error) {
	if l == nil || l.owner == nil {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	r, file, err := l.load(ticket.OperationID)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if !sameStateFile(file, pendingFile) || ticket.ReceiptIdentity != file.Identity || ticket.ReceiptDigest != digest(string(file.Data)) || ticket.Phase != "git" || r.NamespaceID != ticket.NamespaceID || r.WorkerEpoch != ticket.OriginEpoch || r.Revision != ticket.Revision || r.Revision == math.MaxUint64 || r.Status != "applying" || r.PendingPhase != "git" {
		return Receipt{}, StateFile{}, ErrStaleReceipt
	}
	if validateRemovalReceipt(r) != nil || !l.matchesExecutionRoots(r.Intent) {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	if err := l.removalParentWitnessLocked(r); err != nil {
		return Receipt{}, StateFile{}, err
	}
	return r, file, nil
}

func (l *Ledger) finishRemovalLocked(ticket WorkerTicket, pendingFile StateFile, outcome, code string) (Receipt, error) {
	r, file, err := l.pendingRemovalLocked(ticket, pendingFile)
	if err != nil {
		return Receipt{}, err
	}
	if outcome != "succeeded" && outcome != "failed" && outcome != "unknown" || outcome == "failed" && code != "removal_not_started" || outcome == "succeeded" && code != "" || outcome == "unknown" && code != "" && !validRemovalCode(code) {
		return Receipt{}, ErrOperationConflict
	}
	reg, _, records, _, err := readRegistryScope(l.owner.ns)
	if err != nil {
		return Receipt{}, err
	}
	if err := validateRemovalRelations(reg, records); err != nil {
		return Receipt{}, err
	}
	if outcome == "failed" {
		// A no-start ACK cannot erase a fence after deletion or retirement.
		// Historical failed receipts may later reference retired entries; this
		// is a fresh transition check, not a permanent decoding requirement.
		if l.owner.removalPermit != nil || validateAncestors(l.owner.ancestors) != nil {
			return Receipt{}, ErrStateBlocked
		}
		identity, err := PathIdentity(r.Plan.Path)
		if err != nil || identity != r.Removal.TargetRootIdentity {
			return Receipt{}, ErrOperationConflict
		}
		found := false
		for _, entry := range reg.Entries {
			if reg.ID == r.Removal.RegistryID && entry.ID == r.Removal.CheckoutID && entry.OperationID == r.Removal.CreationOperationID && entry.Path == r.Plan.Path && entry.CheckoutRef == r.Plan.CheckoutRef && !entry.Retired {
				found = true
			}
		}
		if !found && r.Removal.SettledCreateDigest == "" {
			return Receipt{}, ErrOperationConflict
		}
	}
	if outcome == "succeeded" {
		found := false
		for _, entry := range reg.Entries {
			if entry.ID == r.Removal.CheckoutID && entry.OperationID == r.Removal.CreationOperationID && entry.Path == r.Plan.Path && entry.CheckoutRef == r.Plan.CheckoutRef && entry.Retired && reg.ID == r.Removal.RegistryID {
				found = true
			}
		}
		if !found {
			return Receipt{}, ErrOperationConflict
		}
	}
	r.Phases.Git.State, r.ErrorCode = outcome, code
	r.Revision++
	r.OwnerEpoch = l.owner.epoch
	if outcome == "unknown" {
		r.Status = "uncertain"
	} else {
		r.Status, r.PendingPhase = "complete", ""
	}
	if validateRemovalReceipt(r) != nil {
		return Receipt{}, ErrOperationConflict
	}
	if err := l.save(r, &file); err != nil {
		return Receipt{}, err
	}
	return r, nil
}

// The executor must first prove owned Git completion, root/admin-registration
// absence and Owner.commitAbsence. This helper only publishes the tombstone;
// Lstat is an additional fail-closed guard, not a replacement for those proofs.
func (l *Ledger) retireRemovalRegistryLocked(ticket WorkerTicket, pendingFile StateFile, expectedRegistryFile StateFile) (RegistryState, StateFile, error) {
	r, _, err := l.pendingRemovalLocked(ticket, pendingFile)
	if err != nil {
		return RegistryState{}, StateFile{}, err
	}
	reg, file, records, _, err := readRegistryScope(l.owner.ns)
	if err != nil {
		return RegistryState{}, StateFile{}, err
	}
	if !sameStateFile(file, expectedRegistryFile) {
		return RegistryState{}, StateFile{}, ErrStaleReceipt
	}
	if err := validateRemovalRelations(reg, records); err != nil {
		return RegistryState{}, StateFile{}, err
	}
	if reg.Revision == math.MaxUint64 {
		return RegistryState{}, StateFile{}, ErrCapacityExceeded
	}
	if r.Removal.SettledCreateDigest != "" {
		return l.retireLeftoverRegistryLocked(r, reg, file, records)
	}
	index := -1
	for i, entry := range reg.Entries {
		if entry.ID == r.Removal.CheckoutID && entry.OperationID == r.Removal.CreationOperationID && entry.Path == r.Plan.Path && entry.CheckoutRef == r.Plan.CheckoutRef && reg.ID == r.Removal.RegistryID {
			if entry.Retired {
				return RegistryState{}, StateFile{}, ErrOperationConflict
			}
			index = i
		} else if !entry.Retired && (overlapsPath(entry.Path, r.Plan.Path) || entry.CheckoutRef == r.Plan.CheckoutRef) {
			return RegistryState{}, StateFile{}, ErrOperationConflict
		}
	}
	if index < 0 {
		return RegistryState{}, StateFile{}, ErrOperationConflict
	}
	if _, err := os.Lstat(r.Plan.Path); !os.IsNotExist(err) {
		return RegistryState{}, StateFile{}, ErrStateBlocked
	}
	reg.Entries[index].Retired = true
	reg.Revision++
	if err := NewRegistry(l.owner).save(reg, &file); err != nil {
		return RegistryState{}, StateFile{}, err
	}
	published := l.owner.lastPublication
	current, err := readNamespaceRegistry(l.owner.ns)
	if err != nil || !sameStateFile(current, published) {
		l.owner.poisoned = true
		return RegistryState{}, StateFile{}, ErrStateBlocked
	}
	return reg, published, nil
}

// Fresh transitions bind the reviewed physical parent. Historical relation
// checks deliberately allow later parent revisions and never probe the target.
func (l *Ledger) removalParentWitnessLocked(r Receipt) error {
	if l == nil || l.owner == nil || r.Removal == nil {
		return ErrOperationConflict
	}
	e := r.Removal
	parent, file, err := l.load(e.CreationOperationID)
	if err != nil {
		return err
	}
	if parent.Revision != e.ParentRevision || digest("removal-parent", file.Identity) != e.ParentIdentityDigest || digest(string(file.Data)) != e.ParentReceiptDigest {
		return ErrStaleReceipt
	}
	if !removalParentMatches(r, parent) {
		return ErrOperationConflict
	}
	return nil
}
