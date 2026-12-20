package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"path/filepath"

	"yggdrasil/internal/store"
)

// Receipt is historical operation evidence, not runtime permission or an
// independently provable claim that an earlier filesystem sync succeeded.
type Receipt struct {
	Version              int                           `json:"version"`
	NamespaceID          string                        `json:"namespace_id"`
	RepoID               string                        `json:"repo_id"`
	OperationID          string                        `json:"operation_id"`
	Intent               OriginalIntent                `json:"intent"`
	IntentDigest         string                        `json:"intent_digest"`
	Plan                 Plan                          `json:"plan"`
	Revision             uint64                        `json:"revision"`
	Status               string                        `json:"status"`
	OwnerEpoch           string                        `json:"owner_epoch"`
	WorkerEpoch          string                        `json:"worker_epoch,omitempty"`
	PendingPhase         string                        `json:"pending_phase,omitempty"`
	Phases               Phases                        `json:"phases"`
	RegistryID           string                        `json:"registry_id,omitempty"`
	ProposedCheckoutID   string                        `json:"proposed_checkout_id,omitempty"`
	CheckoutID           string                        `json:"checkout_id,omitempty"`
	CheckoutRef          string                        `json:"checkout_ref,omitempty"`
	ErrorCode            string                        `json:"error_code,omitempty"`
	AttachmentConsent    *store.AttachmentConsent      `json:"attachment_consent,omitempty"`
	AttachmentEffects    *AttachmentEffects            `json:"attachment_effects,omitempty"`
	ManagedHookDigest    string                        `json:"managed_hook_digest,omitempty"`
	LatestReconciliation *reconciliationRecord         `json:"latest_reconciliation,omitempty"`
	Removal              *removalEvidence              `json:"removal,omitempty"`
	PreparedAbandonment  *preparedAbandonmentProof     `json:"prepared_abandonment,omitempty"`
	HostedOpen           *hostedOpenEvidence           `json:"hosted_open_evidence,omitempty"`
	ExistingRegistration *existingRegistrationEvidence `json:"existing_registration,omitempty"`
	SettledCreate        *settledCreateEvidence        `json:"settled_create,omitempty"`
	LeftoverRecovery     *leftoverRecoveryProof        `json:"leftover_recovery,omitempty"`
}

// WorkerTicket fences one recorded phase. A current lock owner may publish the
// unchanged original worker's result, never refresh its ticket to start an effect.
type WorkerTicket struct {
	NamespaceID     string
	OperationID     string
	OriginEpoch     string
	Revision        uint64
	Phase           string
	ReceiptIdentity string
	ReceiptDigest   string
}

type Preparation struct {
	Receipt    Receipt
	Historical bool
}

type ledgerLimits struct {
	records, active         int
	totalBytes, activeBytes int64
}

type Ledger struct {
	owner  *Owner
	limits ledgerLimits
}

// The whole 64 KiB slot is reserved, including bounded finalization/recovery
// growth. New effects cannot consume this headroom and strand their own result.
const receiptRecoveryHeadroom = 8 << 10

func NewLedger(owner *Owner) *Ledger {
	return &Ledger{owner: owner, limits: ledgerLimits{MaxReceiptRecords, MaxActiveRecords, MaxLifecycleMetadata, MaxActiveMetadata}}
}

func emptyPhases() Phases {
	return Phases{Phase{"not_attempted"}, Phase{"not_attempted"}, Phase{"not_requested"}, Phase{"not_attempted"}}
}

func phaseSlot(phases *Phases, name string) *Phase {
	switch name {
	case "git":
		return &phases.Git
	case "attachment":
		return &phases.Attachment
	}
	return nil
}

func validateReceipt(ns Namespace, record Receipt, id string) error {
	if validateSettledCreateEvidence(record) != nil || validateLeftoverRecoveryProof(record) != nil {
		return ErrStateBlocked
	}
	if record.Version != 1 || record.Plan.Version != Version || record.NamespaceID != ns.ID || record.RepoID != ns.RepoID || record.OperationID != id || !uuidPattern.MatchString(id) || record.Revision == 0 || !uuidPattern.MatchString(record.OwnerEpoch) {
		return ErrStateBlocked
	}
	canonical, intentHash, err := canonicalIntent(record.Intent)
	if err != nil || intentHash != record.IntentDigest || record.Plan.OriginalIntentDigest != intentHash || filepath.Join(canonical.StateRoot, ns.RepoID) != ns.Root {
		return ErrStateBlocked
	}
	hash, err := planDigest(record.Plan)
	if err != nil || hash != record.Plan.Digest || record.Plan.OperationID != id || record.Plan.RepoID != ns.RepoID || record.Plan.Action != record.Intent.Action || !validPathInput(record.Plan.Path) {
		return ErrStateBlocked
	}
	if record.HostedOpen != nil && record.Intent.Action != hostedOpenAction {
		return ErrStateBlocked
	}
	if record.ExistingRegistration != nil && record.Intent.Action != registerExistingAction {
		return ErrStateBlocked
	}
	if record.Phases.Setup.State != "not_requested" || record.Intent.Action != hostedOpenAction && record.Phases.Presentation.State != "not_attempted" {
		return ErrStateBlocked
	}
	if (record.RegistryID != "" || record.ProposedCheckoutID != "") && (!uuidPattern.MatchString(record.RegistryID) || !uuidPattern.MatchString(record.ProposedCheckoutID)) {
		return ErrStateBlocked
	}
	if record.CheckoutID != "" && (record.CheckoutID != record.ProposedCheckoutID || !uuidPattern.MatchString(record.RegistryID) || !validToken(record.CheckoutRef, 256)) {
		return ErrStateBlocked
	}
	if record.CheckoutRef != "" && record.CheckoutID == "" {
		return ErrStateBlocked
	}
	if record.ErrorCode != "" && !validToken(record.ErrorCode, 128) {
		return ErrStateBlocked
	}
	if record.ManagedHookDigest != "" && (len(record.ManagedHookDigest) != 64 || !validToken(record.ManagedHookDigest, 64)) {
		return ErrStateBlocked
	}
	if record.AttachmentConsent != nil && store.ValidateConsentScope(*record.AttachmentConsent, ns.CommonDir, record.Intent.DataRoot, ns.CommonIdentity) != nil {
		return ErrStateBlocked
	}
	if effects := record.AttachmentEffects; effects != nil {
		if effects.LinksCreated < 0 || effects.LinksCreated > 128 || !effects.Changed && effects.LinksCreated != 0 || record.Phases.Attachment.State == "not_attempted" || (record.Phases.Attachment.State == "succeeded" || record.Phases.Attachment.State == "already_attached") && !effects.ReleaseHealthy {
			return ErrStateBlocked
		}
	}
	for _, name := range []string{"git", "attachment"} {
		state := phaseSlot(&record.Phases, name).State
		if state != "not_attempted" && state != "succeeded" && state != "failed" && state != "unknown" && !(name == "attachment" && (state == "unconfigured" || state == "already_attached")) {
			return ErrStateBlocked
		}
	}
	if record.Intent.Action == registerExistingAction {
		if record.ExistingRegistration == nil || store.ValidateUnconfiguredObservation(record.ExistingRegistration.Unconfigured, ns.CommonDir, record.Intent.DataRoot, ns.CommonIdentity) != nil {
			return ErrStateBlocked
		}
		return validateExistingRegistrationReceipt(record)
	}
	if record.PreparedAbandonment != nil {
		base, err := preparedAbandonmentBase(record)
		if err != nil {
			return err
		}
		// Revalidate the prepared shape without discarding typed bindings or
		// later observation history. No phase result or worker is fabricated.
		return validateReceipt(ns, base, id)
	}
	if record.Intent.Action == hostedOpenAction {
		return validateHostedOpenReceipt(record)
	}
	if record.Intent.Action == attachmentRetryAction {
		if record.Removal != nil {
			return ErrStateBlocked
		}
		return validateAttachmentRetryReceipt(record)
	}
	if record.Removal != nil {
		return validateRemovalReceipt(record)
	}
	if record.Intent.Action == "remove" && record.Phases.Attachment.State != "not_attempted" {
		return ErrStateBlocked
	}
	if record.Phases.Attachment.State != "not_attempted" && record.Phases.Git.State != "succeeded" {
		return ErrStateBlocked
	}
	switch record.Status {
	case "prepared":
		if record.PendingPhase != "" || record.Phases.Attachment.State != "not_attempted" || (record.Phases.Git.State != "not_attempted" && !(record.Intent.Action == "create" && record.Phases.Git.State == "succeeded")) {
			return ErrStateBlocked
		}
	case "applying", "uncertain":
		phase := phaseSlot(&record.Phases, record.PendingPhase)
		if phase == nil || phase.State != "unknown" || !uuidPattern.MatchString(record.WorkerEpoch) {
			return ErrStateBlocked
		}
	case "complete":
		if record.PendingPhase != "" || record.Phases.Git.State == "not_attempted" || record.Phases.Git.State == "unknown" || record.Phases.Attachment.State == "unknown" {
			return ErrStateBlocked
		}
		if record.Intent.Action == "create" && record.Phases.Git.State == "succeeded" && record.Phases.Attachment.State == "not_attempted" {
			return ErrStateBlocked
		}
	default:
		return ErrStateBlocked
	}
	if record.WorkerEpoch != "" && !uuidPattern.MatchString(record.WorkerEpoch) {
		return ErrStateBlocked
	}
	if record.Phases.Git.State != "not_attempted" && !uuidPattern.MatchString(record.WorkerEpoch) {
		return ErrStateBlocked
	}
	return validateReconciliation(record)
}

func decodeReceipt(ns Namespace, id string, file StateFile) (Receipt, error) {
	var record Receipt
	if len(file.Data) > MaxReceiptBytes || strictJSON(file.Data, &record) != nil || validateReceipt(ns, record, id) != nil || validateRemovalEncoding(file.Data) != nil || validatePreparedAbandonmentEncoding(file.Data) != nil || validateHostedOpenEncoding(file.Data) != nil || validateCreateRecoveryEncoding(file.Data) != nil || validateExistingRegistrationEncoding(file.Data) != nil {
		return Receipt{}, ErrStateBlocked
	}
	if record.AttachmentEffects != nil {
		// Omitted false/zero fields must never become positive no-effect proof
		// for retry admission. Existing writers always encode all three fields.
		var raw struct {
			Effects map[string]json.RawMessage `json:"attachment_effects"`
		}
		if json.Unmarshal(file.Data, &raw) != nil || len(raw.Effects) != 3 || raw.Effects["changed"] == nil || raw.Effects["links_created"] == nil || raw.Effects["release_healthy"] == nil {
			return Receipt{}, ErrStateBlocked
		}
	}
	return record, nil
}

func (l *Ledger) load(id string) (Receipt, StateFile, error) {
	file, err := l.owner.readReceiptFile(id)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	record, err := decodeReceipt(l.owner.Namespace(), id, file)
	return record, file, err
}

func (l *Ledger) save(record Receipt, expected *StateFile) error {
	if validateReceipt(l.owner.Namespace(), record, record.OperationID) != nil {
		return ErrStateBlocked
	}
	b, err := marshalState(record)
	if err != nil || len(b)+1 > MaxReceiptBytes {
		return ErrCapacityExceeded
	}
	b = append(b, '\n')
	publication, err := l.owner.writeReceiptFile(record.OperationID, b, expected)
	if err != nil {
		return err
	}
	if publication != PublishedSynced {
		return ErrStateBlocked
	}
	return nil
}

func (l *Ledger) all() ([]Receipt, error) {
	// Cross-kind evidence is one collection. Capacity/conflict admission must
	// not ignore malformed retry-parent or registry relationships.
	_, _, records, _, err := readRegistryScope(l.owner.ns)
	return records, err
}

func (l *Ledger) capacity(records []Receipt) error {
	if l.limits.records < 1 || l.limits.records > MaxReceiptRecords || l.limits.active < 1 || l.limits.active > MaxActiveRecords || l.limits.totalBytes < 1 || l.limits.totalBytes > MaxLifecycleMetadata || l.limits.activeBytes < 1 || l.limits.activeBytes > MaxActiveMetadata {
		return ErrStateBlocked
	}
	active := 0
	for _, r := range records {
		if r.Status != "complete" && !leftoverRecovered(r) {
			active++
		}
	}
	// Reserve full encoded result/reconciliation slots before any worker ticket.
	// Preferences reserve their fixed maximum even before the file exists.
	// Filesystem blocks/ENOSPC are not guaranteed by this logical accounting.
	overhead := int64(len(l.owner.manifest.Data) + len(l.owner.pin.Data) + len(l.owner.lock.Data) + MaxRegistryBytes + maxPlacementPreferencesBytes + MaxUIPreferencesBytes)
	if len(records)+1 > l.limits.records || active+1 > l.limits.active || int64(len(records)+1)*MaxReceiptBytes+overhead > l.limits.totalBytes || int64(active+1)*MaxReceiptBytes > l.limits.activeBytes {
		return ErrCapacityExceeded
	}
	return nil
}

func (l *Ledger) matchesExecutionRoots(intent OriginalIntent) bool {
	return intent.DataRoot == l.owner.roots.DataRoot && intent.StateRoot == l.owner.roots.StateRoot
}

// Prepare writes intent only. Historical replay cannot mint a worker ticket;
// BeginPhase separately requires an exact revision and a still-unstarted phase.
func (l *Ledger) Prepare(intent OriginalIntent, plan Plan) (Preparation, error) {
	return l.prepare(intent, plan, "", "", nil, "")
}

// PrepareCreate persists the immutable proposed checkout UUID/registry association
// before any Git effect. Reservations survive an interrupted registry publication.
func (l *Ledger) PrepareCreate(intent OriginalIntent, plan Plan, registryID, checkoutID string) (Preparation, error) {
	if intent.Action != "create" || !uuidPattern.MatchString(registryID) || !uuidPattern.MatchString(checkoutID) {
		return Preparation{}, ErrOperationConflict
	}
	return l.prepare(intent, plan, registryID, checkoutID, nil, "")
}

func (l *Ledger) prepareCreateWithAttachment(intent OriginalIntent, plan Plan, registryID, checkoutID string, consent store.AttachmentConsent) (Preparation, error) {
	if intent.Action != "create" || !uuidPattern.MatchString(registryID) || !uuidPattern.MatchString(checkoutID) {
		return Preparation{}, ErrOperationConflict
	}
	return l.prepare(intent, plan, registryID, checkoutID, &consent, "")
}

func (l *Ledger) prepareCreateWithBridge(intent OriginalIntent, plan Plan, registryID, checkoutID string, consent store.AttachmentConsent, bindingDigest string) (Preparation, error) {
	if intent.Action != "create" || !uuidPattern.MatchString(registryID) || !uuidPattern.MatchString(checkoutID) {
		return Preparation{}, ErrOperationConflict
	}
	return l.prepare(intent, plan, registryID, checkoutID, &consent, bindingDigest)
}

func (l *Ledger) prepare(intent OriginalIntent, plan Plan, registryID, checkoutID string, consent *store.AttachmentConsent, managedDigest string) (Preparation, error) {
	var result Preparation
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	err := l.owner.withOwner(func() error {
		canonical, intentHash, err := canonicalIntent(intent)
		if err != nil {
			return err
		}
		if canonical.Action == attachmentRetryAction || canonical.Action == hostedOpenAction || canonical.Action == registerExistingAction {
			return ErrOperationConflict // Only typed retry admission may retain it.
		}
		ns := l.owner.Namespace()
		if !uuidPattern.MatchString(plan.OperationID) || plan.RepoID != ns.RepoID || filepath.Join(canonical.StateRoot, ns.RepoID) != ns.Root {
			return ErrOperationConflict
		}
		existing, _, err := l.load(plan.OperationID)
		if err == nil {
			if existing.IntentDigest != intentHash {
				return ErrOperationConflict
			}
			result = Preparation{Receipt: existing, Historical: true}
			return nil
		}
		if err != ErrOperationNotFound {
			return err
		}
		if !l.matchesExecutionRoots(canonical) {
			return ErrOperationConflict
		}
		if plan.Action != canonical.Action || plan.OriginalIntentDigest != intentHash || plan.SourceDir != l.owner.Repository().SourceDir || !validPathInput(plan.Path) {
			return ErrOperationConflict
		}
		computed, err := planDigest(plan)
		if err != nil || computed != plan.Digest {
			return ErrOperationConflict
		}
		records, err := l.all()
		if err != nil {
			return err
		}
		if err = l.capacity(records); err != nil {
			return err
		}
		for _, other := range records {
			if checkoutID != "" && other.ProposedCheckoutID == checkoutID {
				return ErrOperationConflict
			}
			if !leftoverRecovered(other) && other.Status != "complete" && (overlapsPath(plan.Path, other.Plan.Path) || (plan.Branch != "" && plan.Branch == other.Plan.Branch)) {
				return ErrOperationBusy
			}
		}
		record := Receipt{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID, OperationID: plan.OperationID, Intent: canonical,
			IntentDigest: intentHash, Plan: plan, Revision: 1, Status: "prepared", OwnerEpoch: l.owner.Epoch(), Phases: emptyPhases()}
		record.RegistryID = registryID
		record.ProposedCheckoutID = checkoutID
		record.ManagedHookDigest = managedDigest
		if consent != nil {
			copy := *consent
			record.AttachmentConsent = &copy
		}
		if !receiptAdmissionFits(record) {
			return ErrCapacityExceeded
		}
		if err := l.save(record, nil); err != nil {
			return err
		}
		result.Receipt = record
		return nil
	})
	if err != nil {
		return Preparation{}, err
	}
	return result, nil
}

func (l *Ledger) BeginPhase(id string, revision uint64, phase string) (WorkerTicket, Receipt, error) {
	return l.beginPhaseObserved(id, revision, phase, nil)
}

func (l *Ledger) beginPhaseObserved(id string, revision uint64, phase string, expected *StateFile) (WorkerTicket, Receipt, error) {
	var ticket WorkerTicket
	var result Receipt
	if l == nil || l.owner == nil {
		return ticket, result, ErrStateBlocked
	}
	err := l.owner.withOwner(func() error {
		record, file, err := l.load(id)
		if err != nil {
			return err
		}
		if record.Intent.Action == attachmentRetryAction || record.Intent.Action == hostedOpenAction || record.Intent.Action == registerExistingAction || record.Removal != nil {
			return ErrOperationConflict
		}
		if expected != nil && !sameStateFile(file, *expected) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		if !l.matchesExecutionRoots(record.Intent) {
			return ErrOperationConflict
		}
		if record.Revision != revision || record.Revision == math.MaxUint64 || record.Status != "prepared" || record.PendingPhase != "" {
			return ErrStaleReceipt
		}
		if !receiptAdmissionFits(record) {
			return ErrCapacityExceeded
		}
		slot := phaseSlot(&record.Phases, phase)
		if slot == nil || slot.State != "not_attempted" || (phase == "attachment" && (record.Intent.Action != "create" || record.Phases.Git.State != "succeeded")) {
			return ErrOperationConflict
		}
		{
			records, err := l.all()
			if err != nil {
				return err
			}
			for _, other := range records {
				if other.OperationID != id && other.PendingPhase == "git" && !leftoverRecovered(other) {
					return ErrOperationBusy
				}
			}
		}
		slot.State = "unknown"
		record.PendingPhase = phase
		record.Status = "applying"
		record.Revision++
		record.OwnerEpoch = l.owner.Epoch()
		record.WorkerEpoch = l.owner.Epoch()
		if err := l.save(record, &file); err != nil {
			return err
		}
		published := l.owner.lastPublication
		current, err := l.owner.readReceiptFile(id)
		if err != nil || !sameStateFile(current, published) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		ticket = WorkerTicket{NamespaceID: record.NamespaceID, OperationID: id, OriginEpoch: record.WorkerEpoch, Revision: record.Revision, Phase: phase,
			ReceiptIdentity: published.Identity, ReceiptDigest: digest(string(published.Data))}
		result = record
		return nil
	})
	if err != nil {
		return WorkerTicket{}, Receipt{}, err
	}
	return ticket, result, nil
}

func (l *Ledger) FinishPhase(ticket WorkerTicket, outcome string) (Receipt, error) {
	return l.finishPhase(ticket, outcome, nil, "")
}

func (l *Ledger) finishCreatedCheckout(ticket WorkerTicket, entry CheckoutRegistration, code string) (Receipt, error) {
	if ticket.Phase != "git" || (code != "" && code != "git_command_failed_after_registration") {
		return Receipt{}, ErrOperationConflict
	}
	outcome := "succeeded"
	if code != "" {
		outcome = "unknown"
	}
	return l.finishPhase(ticket, outcome, &entry, code)
}

func (l *Ledger) finishPhase(ticket WorkerTicket, outcome string, entry *CheckoutRegistration, code string) (Receipt, error) {
	return l.finishPhaseDetails(ticket, outcome, entry, code, nil)
}

func (l *Ledger) finishAttachment(ticket WorkerTicket, outcome string, effects AttachmentEffects, code string) (Receipt, error) {
	if ticket.Phase != "attachment" {
		return Receipt{}, ErrOperationConflict
	}
	return l.finishPhaseDetails(ticket, outcome, nil, code, &effects)
}

func (l *Ledger) finishPhaseDetails(ticket WorkerTicket, outcome string, entry *CheckoutRegistration, code string, effects *AttachmentEffects) (Receipt, error) {
	var result Receipt
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	err := l.owner.withOwner(func() error {
		record, file, err := l.load(ticket.OperationID)
		if err != nil {
			return err
		}
		if record.Intent.Action == attachmentRetryAction || record.Intent.Action == hostedOpenAction || record.Intent.Action == registerExistingAction || record.Removal != nil {
			return ErrOperationConflict
		}
		if !l.matchesExecutionRoots(record.Intent) {
			return ErrOperationConflict
		}
		if ticket.ReceiptIdentity != file.Identity || ticket.ReceiptDigest != digest(string(file.Data)) {
			return ErrStaleReceipt
		}
		if record.NamespaceID != ticket.NamespaceID || record.WorkerEpoch != ticket.OriginEpoch || record.Revision != ticket.Revision || record.Revision == math.MaxUint64 || record.PendingPhase != ticket.Phase || record.Status != "applying" {
			return ErrStaleReceipt
		}
		if outcome != "succeeded" && outcome != "failed" && outcome != "unknown" && !(ticket.Phase == "attachment" && outcome == "already_attached" && effects != nil && !effects.Changed && effects.ReleaseHealthy) {
			return ErrOperationConflict
		}
		if entry != nil {
			registry, _, _, _, err := readRegistryScope(l.owner.ns)
			if err != nil {
				return err
			}
			found := false
			for _, candidate := range registry.Entries {
				if candidate == *entry && !candidate.Retired {
					found = true
				}
			}
			if !found || record.RegistryID != registry.ID || record.ProposedCheckoutID != entry.ID || entry.OperationID != record.OperationID || entry.Path != record.Plan.Path || entry.Branch != record.Plan.Branch || entry.Head != record.Plan.BaseCommit {
				return ErrOperationConflict
			}
			record.CheckoutID = entry.ID
			record.CheckoutRef = entry.CheckoutRef
			record.ErrorCode = code
		}
		record.ErrorCode = code
		if effects != nil {
			copy := *effects
			record.AttachmentEffects = &copy
		}
		slot := phaseSlot(&record.Phases, ticket.Phase)
		if slot == nil {
			return ErrOperationConflict
		}
		slot.State = outcome
		record.Revision++
		record.OwnerEpoch = l.owner.Epoch()
		if outcome == "unknown" {
			record.Status = "uncertain"
		} else {
			record.PendingPhase = ""
			record.Status = "complete"
			if ticket.Phase == "git" && outcome == "succeeded" && record.Intent.Action == "create" {
				record.Status = "prepared"
			}
		}
		if err := l.save(record, &file); err != nil {
			return err
		}
		result = record
		return nil
	})
	if err != nil {
		return Receipt{}, err
	}
	return result, nil
}

// RecordAttachmentObservation records a proven no-new-effect attachment result.
// It cannot retry failed/unknown work or execute an attachment itself.
func (l *Ledger) RecordAttachmentObservation(id string, revision uint64, state string) (Receipt, error) {
	return l.recordAttachmentObservation(id, revision, state, "")
}

func (l *Ledger) recordAttachmentBlocked(id string, revision uint64) (Receipt, error) {
	return l.recordAttachmentObservation(id, revision, "failed", "attachment_consent_changed")
}

func validAttachmentCode(code string) bool {
	switch code {
	case "attachment_consent_changed", "attachment_target_changed", "attachment_limit", "attachment_busy", "attachment_interrupted", "attachment_blocked":
		return true
	}
	return false
}

func (l *Ledger) recordAttachmentRejected(id string, revision uint64, code string) (Receipt, error) {
	if !validAttachmentCode(code) {
		return Receipt{}, ErrOperationConflict
	}
	return l.recordAttachmentObservation(id, revision, "failed", code)
}

func (l *Ledger) recordAttachmentObservation(id string, revision uint64, state, code string) (Receipt, error) {
	var result Receipt
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	err := l.owner.withOwner(func() error {
		r, file, err := l.load(id)
		if err != nil {
			return err
		}
		if !l.matchesExecutionRoots(r.Intent) {
			return ErrOperationConflict
		}
		if r.Revision != revision || revision == math.MaxUint64 || r.Status != "prepared" || r.PendingPhase != "" {
			return ErrStaleReceipt
		}
		if r.Intent.Action != "create" || r.Phases.Git.State != "succeeded" || r.Phases.Attachment.State != "not_attempted" || (state != "unconfigured" && state != "already_attached" && !(state == "failed" && validAttachmentCode(code))) {
			return ErrOperationConflict
		}
		r.Phases.Attachment.State = state
		r.ErrorCode = code
		r.Status = "complete"
		r.Revision++
		r.OwnerEpoch = l.owner.Epoch()
		if err := l.save(r, &file); err != nil {
			return err
		}
		result = r
		return nil
	})
	if err != nil {
		return Receipt{}, err
	}
	return result, nil
}

// InspectOperation observes one immutable receipt version. It is not an atomic
// inventory snapshot, evidence of a live worker, or a durability certification.
func InspectOperation(ctx context.Context, e Engine, source, id string) (Receipt, error) {
	if !uuidPattern.MatchString(id) {
		return Receipt{}, ErrOperationConflict
	}
	for attempt := 0; attempt < 3; attempt++ {
		ns, err := ObserveNamespace(ctx, e, source)
		if err == ErrNamespaceAbsent {
			return Receipt{}, ErrOperationNotFound
		}
		if err != nil {
			return Receipt{}, err
		}
		first, firstErr := readNamespaceReceipt(ns, id)
		again, err := ObserveNamespace(ctx, e, source)
		if err != nil || again != ns {
			if err == ErrOperationBusy {
				return Receipt{}, err
			}
			return Receipt{}, ErrStateBlocked
		}
		second, secondErr := readNamespaceReceipt(ns, id)
		final, err := ObserveNamespace(ctx, e, source)
		if err != nil || final != ns {
			if err == ErrOperationBusy {
				return Receipt{}, err
			}
			return Receipt{}, ErrStateBlocked
		}
		if firstErr == ErrOperationNotFound && secondErr == ErrOperationNotFound {
			return Receipt{}, ErrOperationNotFound
		}
		if firstErr != nil || secondErr != nil {
			return Receipt{}, ErrStateBlocked
		}
		if first.Identity != second.Identity || !bytes.Equal(first.Data, second.Data) {
			continue
		}
		return decodeReceipt(ns, id, second)
	}
	return Receipt{}, ErrOperationBusy
}
