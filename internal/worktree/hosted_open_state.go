package worktree

import (
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
)

const hostedOpenAction = "hosted_open"

type hostedOpenParams struct {
	Version                 int                       `json:"version"`
	ParentOperationID       string                    `json:"parent_operation_id"`
	ParentIntentDigest      string                    `json:"parent_intent_digest"`
	ParentPlanDigest        string                    `json:"parent_plan_digest"`
	ConsentDigest           string                    `json:"consent_digest"`
	RegistryID              string                    `json:"registry_id"`
	CheckoutID              string                    `json:"checkout_id"`
	CheckoutRef             string                    `json:"checkout_ref"`
	Destination             hostDestination           `json:"destination"`
	Mode                    string                    `json:"mode"`
	SourceHostedOperationID string                    `json:"source_hosted_operation_id,omitempty"`
	ExpectedBinding         *hostBinding              `json:"expected_binding,omitempty"`
	RetryOfOperationID      string                    `json:"retry_of_operation_id,omitempty"`
	RetryOfDigest           string                    `json:"retry_of_digest,omitempty"`
	ReadyRetryOperationID   string                    `json:"ready_retry_operation_id,omitempty"`
	ReadyRetryDigest        string                    `json:"ready_retry_digest,omitempty"`
	Public                  *publicHostedIntent       `json:"public,omitempty"`
	CreateOrigin            *createPresentationOrigin `json:"create_origin,omitempty"`
	ParentKind              string                    `json:"parent_kind,omitempty"`
	RegistrationOrigin      string                    `json:"registration_origin,omitempty"`
}

type hostedOpenEvidence struct {
	Version                  int                    `json:"version"`
	ParentRevision           uint64                 `json:"parent_revision"`
	ParentIdentityDigest     string                 `json:"parent_identity_digest"`
	ParentReceiptDigest      string                 `json:"parent_receipt_digest"`
	ParentContinuityDigest   string                 `json:"parent_continuity_digest"`
	ReviewScopeDigest        string                 `json:"review_scope_digest"`
	RootIdentityDigest       string                 `json:"root_identity_digest"`
	Profile                  hostCapabilities       `json:"profile"`
	TopologyRevision         string                 `json:"topology_revision"`
	BindingObservationDigest string                 `json:"binding_observation_digest"`
	Result                   *hostPresentationReply `json:"result,omitempty"`
	Reconciliation           *hostRecoveryRecord    `json:"reconciliation,omitempty"`
}

type hostedOpenReview struct {
	Intent   OriginalIntent
	Plan     Plan
	Evidence hostedOpenEvidence
}

// A ticket is a live physical publication guard, not persisted worker authority.
type hostedOpenTicket struct {
	Worker      WorkerTicket
	PendingFile StateFile
	Namespace   Namespace
	Manifest    StateFile
	Pin         StateFile
	Entry       CheckoutRegistration
}

// Keep this pure: canonicalIntent dispatches to this decoder.
func decodeHostedOpenParams(intent OriginalIntent) (hostedOpenParams, error) {
	var p hostedOpenParams
	var fields map[string]json.RawMessage
	required := []string{"version", "parent_operation_id", "parent_intent_digest", "parent_plan_digest", "consent_digest", "registry_id", "checkout_id", "checkout_ref", "destination", "mode"}
	if intent.Action != hostedOpenAction || len(intent.Params) == 0 || len(intent.Params) > MaxRequestBytes || strictJSON(intent.Params, &p) != nil || json.Unmarshal(intent.Params, &fields) != nil {
		return p, ErrOperationConflict
	}
	n := len(required)
	for _, name := range []string{"source_hosted_operation_id", "expected_binding", "retry_of_operation_id", "retry_of_digest", "ready_retry_operation_id", "ready_retry_digest", "public", "create_origin", "parent_kind", "registration_origin"} {
		if raw, ok := fields[name]; ok {
			if string(raw) == "null" || string(raw) == `""` {
				return p, ErrOperationConflict
			}
			n++
		}
	}
	if len(fields) != n {
		return p, ErrOperationConflict
	}
	if p.Public != nil && (completePublicJSON(fields["public"], &publicHostedIntent{}) != nil || p.Public.Action != "open" || p.Public.Params.Presentation == nil || p.RetryOfOperationID != "") {
		return p, ErrOperationConflict
	}
	if p.CreateOrigin != nil && (completePublicJSON(fields["create_origin"], &createPresentationOrigin{}) != nil || !validCreatePresentationOrigin(*p.CreateOrigin) || p.CreateOrigin.CreateOperationID != p.ParentOperationID || p.Public != nil || p.Mode != "create" || p.ReadyRetryOperationID != "") {
		return p, ErrOperationConflict
	}
	if p.ParentKind != "" && (p.ParentKind != registerExistingAction || p.ReadyRetryOperationID != "" || p.CreateOrigin != nil) {
		return p, ErrOperationConflict
	}
	if p.RegistrationOrigin != "" && (p.ParentKind != registerExistingAction || p.RegistrationOrigin != p.ParentOperationID || p.Public != nil) {
		return p, ErrOperationConflict
	}
	for _, name := range required {
		if fields[name] == nil {
			return p, ErrOperationConflict
		}
	}
	for _, path := range []string{intent.SourceDir, intent.DataRoot, intent.StateRoot} {
		if !validPathInput(path) || filepath.Clean(path) != path {
			return p, ErrOperationConflict
		}
	}
	if p.Version != 1 || p.Mode != "create" && p.Mode != "reuse" || !uuidPattern.MatchString(p.ParentOperationID) || !uuidPattern.MatchString(p.RegistryID) || !uuidPattern.MatchString(p.CheckoutID) || !validHostDestination(p.Destination) {
		return p, ErrOperationConflict
	}
	if p.Mode == "reuse" {
		if !uuidPattern.MatchString(p.SourceHostedOperationID) || p.ExpectedBinding == nil || p.ExpectedBinding.Destination != p.Destination || !hostToken(p.ExpectedBinding.AssociationRevision, 128) {
			return p, ErrOperationConflict
		}
	} else if p.SourceHostedOperationID != "" || p.ExpectedBinding != nil {
		return p, ErrOperationConflict
	}
	if p.RetryOfOperationID != "" {
		if !uuidPattern.MatchString(p.RetryOfOperationID) || !reconciliationHash(p.RetryOfDigest) {
			return p, ErrOperationConflict
		}
	} else if p.RetryOfDigest != "" {
		return p, ErrOperationConflict
	}
	if p.ReadyRetryOperationID != "" {
		if !uuidPattern.MatchString(p.ReadyRetryOperationID) || !reconciliationHash(p.ReadyRetryDigest) {
			return p, ErrOperationConflict
		}
	} else if p.ReadyRetryDigest != "" {
		return p, ErrOperationConflict
	}
	for _, hash := range []string{p.ParentIntentDigest, p.ParentPlanDigest, p.ConsentDigest, p.CheckoutRef} {
		if !reconciliationHash(hash) {
			return p, ErrOperationConflict
		}
	}
	return p, nil
}

func hostedOpenCall(r Receipt) (hostCall, error) {
	p, err := decodeHostedOpenParams(r.Intent)
	if err != nil || r.HostedOpen == nil || p.ParentOperationID == r.OperationID {
		return hostCall{}, ErrStateBlocked
	}
	call := hostCall{Version: 1, NamespaceID: r.NamespaceID, RepoID: r.RepoID, OperationID: r.OperationID, CheckoutID: p.CheckoutID, CheckoutRef: p.CheckoutRef, Destination: p.Destination, IntentDigest: r.IntentDigest, RootIdentityDigest: r.HostedOpen.RootIdentityDigest}
	if err := validateHostCall(call); err != nil {
		return hostCall{}, err
	}
	return call, nil
}

func hostedOpenParentReady(parent Receipt) bool {
	if parent.Intent.Action != "create" || parent.Status != "complete" || parent.PendingPhase != "" || parent.PreparedAbandonment != nil || parent.Phases.Git.State != "succeeded" || parent.AttachmentConsent == nil || !uuidPattern.MatchString(parent.RegistryID) || !uuidPattern.MatchString(parent.CheckoutID) || !reconciliationHash(parent.CheckoutRef) {
		return false
	}
	switch parent.Phases.Attachment.State {
	case "unconfigured":
		return !parent.AttachmentConsent.Initialized && parent.AttachmentEffects == nil
	case "succeeded", "already_attached":
		e := parent.AttachmentEffects
		return parent.AttachmentConsent.Initialized && e != nil && e.ReleaseHealthy && e.LinksCreated >= 0 && e.LinksCreated <= 128 && (e.Changed || e.LinksCreated == 0) && (parent.Phases.Attachment.State != "already_attached" || !e.Changed && e.LinksCreated == 0)
	}
	return false
}

// Presence checks supplement strict typed decoding: false is evidence too.
func validateHostedOpenEncoding(data []byte) error {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return ErrStateBlocked
	}
	raw, ok := envelope["hosted_open_evidence"]
	if !ok {
		return nil
	}
	var evidence hostedOpenEvidence
	if strictJSON(raw, &evidence) != nil {
		return ErrStateBlocked
	}
	fields := func(raw json.RawMessage, required []string, optional string) (map[string]json.RawMessage, error) {
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil || values == nil {
			return nil, ErrStateBlocked
		}
		n := len(required)
		if optional != "" && values[optional] != nil {
			n++
		}
		if len(values) != n {
			return nil, ErrStateBlocked
		}
		for _, name := range required {
			if values[name] == nil || string(values[name]) == "null" {
				return nil, ErrStateBlocked
			}
		}
		return values, nil
	}
	// Validate the separately bounded optional recovery slot without weakening
	// presence checks for immutable evidence or the original reply.
	var outer map[string]json.RawMessage
	if json.Unmarshal(raw, &outer) != nil {
		return ErrStateBlocked
	}
	if recovery, ok := outer["reconciliation"]; ok {
		if validateHostRecoveryEncoding(recovery) != nil {
			return ErrStateBlocked
		}
		delete(outer, "reconciliation")
		var err error
		raw, err = json.Marshal(outer)
		if err != nil {
			return ErrStateBlocked
		}
	}
	e, err := fields(raw, []string{"version", "parent_revision", "parent_identity_digest", "parent_receipt_digest", "parent_continuity_digest", "review_scope_digest", "root_identity_digest", "profile", "topology_revision", "binding_observation_digest"}, "result")
	if err != nil {
		return err
	}
	profile, err := fields(e["profile"], []string{"version", "destination", "platforms", "modes", "references"}, "")
	if err != nil {
		return err
	}
	if _, err := fields(profile["references"], []string{"workspace", "tab", "pane", "terminal", "runtime_generation"}, ""); err != nil {
		return err
	}
	if result, ok := e["result"]; ok {
		if _, err := fields(result, []string{"version", "call", "outcome", "settled", "effect"}, "binding"); err != nil {
			return err
		}
	}
	return nil
}

func validHostedCode(code string) bool {
	switch code {
	case "host_failed", "host_unknown", "host_call_failed", "host_call_canceled", "host_reply_invalid", "target_changed", "host_publication_unconfirmed":
		return true
	}
	return false
}

func validateHostedOpenReceipt(r Receipt) error {
	p, err := decodeHostedOpenParams(r.Intent)
	if err != nil || p.ParentOperationID == r.OperationID || r.HostedOpen == nil || r.Removal != nil || r.PreparedAbandonment != nil || r.LatestReconciliation != nil || r.AttachmentEffects != nil || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.ManagedHookDigest != "" || (r.AttachmentConsent == nil) != (p.ParentKind == registerExistingAction) || r.Phases.Git.State != "not_attempted" || r.Phases.Attachment.State != "not_attempted" || r.Phases.Setup.State != "not_requested" {
		return ErrStateBlocked
	}
	consent, err := marshalState(r.AttachmentConsent)
	if err != nil || digest(string(consent)) != p.ConsentDigest {
		return ErrStateBlocked
	}
	plan := r.Plan
	hash, err := planDigest(plan)
	if err != nil || hash != plan.Digest || plan.Version != Version || plan.Action != hostedOpenAction || plan.OperationID != r.OperationID || !uuidPattern.MatchString(plan.OperationID) || plan.OriginalIntentDigest != r.IntentDigest || plan.RepoID != r.RepoID || !reconciliationHash(plan.RepoID) || !reconciliationHash(plan.InventoryRevision) || plan.SourceDir != r.Intent.SourceDir || !validPathInput(plan.Path) || filepath.Clean(plan.Path) != plan.Path || plan.CheckoutRef != p.CheckoutRef || plan.BranchMode != "" || plan.Force || plan.Mode != "" || plan.QuiescenceAck != nil || plan.ParentPath != filepath.Dir(plan.Path) || !validToken(plan.ParentIdentity, 256) || !validOID(plan.BaseCommit) || plan.Branch != "" && (!branchSyntax(plan.Branch) || len(plan.Branch) > MaxPathBytes) {
		return ErrStateBlocked
	}
	if p.Public != nil && !publicHostedResolvedChoicesMatch(p.Public.Params, p, plan) {
		return ErrStateBlocked
	}
	e := r.HostedOpen
	if e.Version != 1 || e.ParentRevision == 0 || validateHostCapabilities(e.Profile, p.Destination) != nil || !hostModeSupported(e.Profile, p.Mode) || !hostToken(e.TopologyRevision, 128) || p.ExpectedBinding != nil && validateHostBinding(*p.ExpectedBinding, p.Destination, e.Profile.References) != nil {
		return ErrStateBlocked
	}
	for _, hash := range []string{e.ParentIdentityDigest, e.ParentReceiptDigest, e.ParentContinuityDigest, e.ReviewScopeDigest, e.RootIdentityDigest, e.BindingObservationDigest} {
		if !reconciliationHash(hash) {
			return ErrStateBlocked
		}
	}
	call, err := hostedOpenCall(r)
	if err != nil || !hostPresentationResultFits(call, e.Profile.References) {
		return ErrStateBlocked
	}
	if e.Result != nil && validateHostedReply(*e.Result, call, e.Profile.References, p) != nil {
		return ErrStateBlocked
	}
	if e.Reconciliation != nil && validateHostRecoveryRecord(r, *e.Reconciliation) != nil {
		return ErrStateBlocked
	}
	if r.Status == "prepared" {
		if r.Phases.Presentation.State != "not_attempted" || r.PendingPhase != "" || r.WorkerEpoch != "" || r.ErrorCode != "" || e.Result != nil {
			return ErrStateBlocked
		}
		return nil
	}
	if !uuidPattern.MatchString(r.WorkerEpoch) {
		return ErrStateBlocked
	}
	switch r.Status {
	case "applying":
		if r.Phases.Presentation.State != "unknown" || r.PendingPhase != "presentation" || r.ErrorCode != "" || e.Result != nil {
			return ErrStateBlocked
		}
	case "uncertain":
		if r.Phases.Presentation.State != "unknown" || r.PendingPhase != "presentation" || r.ErrorCode != "" && !validHostedCode(r.ErrorCode) || e.Result != nil && e.Result.Outcome != "unknown" {
			return ErrStateBlocked
		}
	case "complete":
		if r.PendingPhase != "" || e.Result == nil || r.Phases.Presentation.State != e.Result.Outcome {
			return ErrStateBlocked
		}
		switch e.Result.Outcome {
		case "succeeded":
			if r.ErrorCode != "" {
				return ErrStateBlocked
			}
		case "failed":
			if r.ErrorCode != "host_failed" {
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

func validateHostedOpenRelations(reg RegistryState, records []Receipt) error {
	if err := validateCreatePresentationRelations(records); err != nil {
		return err
	}
	if err := validateHostedAncestry(records); err != nil {
		return err
	}
	parents := make(map[string]Receipt, len(records))
	entries := make(map[string]CheckoutRegistration, len(reg.Entries))
	for _, r := range records {
		parents[r.OperationID] = r
	}
	for _, entry := range reg.Entries {
		entries[entry.ID] = entry
	}
	for _, r := range records {
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil || validateHostedOpenReceipt(r) != nil {
			return ErrStateBlocked
		}
		parent, ok := parents[p.ParentOperationID]
		continuity, continuityErr := hostedParentContinuity(parent)
		if !ok || continuityErr != nil || continuity != r.HostedOpen.ParentContinuityDigest || !hostedParentReadyWithRetry(parent, p, records) || p.ParentIntentDigest != parent.IntentDigest || p.ParentPlanDigest != parent.Plan.Digest || r.HostedOpen.ParentRevision > parent.Revision || p.RegistryID != reg.ID || p.RegistryID != parent.RegistryID || p.CheckoutID != parent.CheckoutID || p.CheckoutRef != parent.CheckoutRef || !reflect.DeepEqual(r.AttachmentConsent, parent.AttachmentConsent) || r.Intent.DataRoot != parent.Intent.DataRoot || r.Intent.StateRoot != parent.Intent.StateRoot {
			return ErrStateBlocked
		}
		if validateHostedLineage(r, p, parents) != nil {
			return ErrStateBlocked
		}
		if qualifyRegistrationPresentation(r.OperationID, p, parent, records) != nil {
			return ErrStateBlocked
		}
		entry, ok := entries[p.CheckoutID]
		if !ok || checkoutOriginOperationID(entry) != parent.OperationID || entry.Path != parent.Plan.Path || entry.Path != r.Plan.Path || entry.CheckoutRef != p.CheckoutRef || entry.Branch != parent.Plan.Branch || entry.Head != parent.Plan.BaseCommit {
			return ErrStateBlocked
		}
	}
	return nil
}

// Only the observation envelope may advance during IPC. Phase/effect/origin
// facts are frozen even if a schema-valid rewrite would still look "ready".
func hostedParentContinuity(parent Receipt) (string, error) {
	parent.Revision, parent.OwnerEpoch, parent.LatestReconciliation = 0, "", nil
	data, err := marshalState(parent)
	if err != nil {
		return "", err
	}
	return digest("hosted-open-parent-continuity.v1", string(data)), nil
}

func hostedOpenHistory(records []Receipt, checkoutID string, dest hostDestination) error {
	return hostedOpenHistoryMode(records, checkoutID, dest, "create", nil)
}

func hostedOpenHistoryMode(records []Receipt, checkoutID string, dest hostDestination, mode string, expected *hostBinding) error {
	conflict := false
	for _, r := range records {
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return ErrStateBlocked
		}
		if p.CheckoutID != checkoutID {
			continue
		}
		if r.Status != "complete" || r.PendingPhase != "" || r.HostedOpen == nil || r.HostedOpen.Result == nil || validateHostedOpenReceipt(r) != nil {
			return ErrOperationBusy
		}
		if r.HostedOpen.Result.Outcome == "succeeded" && p.Destination.AdapterID == dest.AdapterID && p.Destination.EndpointID == dest.EndpointID {
			if mode != "reuse" || expected == nil || r.HostedOpen.Result.Binding == nil || *r.HostedOpen.Result.Binding != *expected {
				conflict = true
			}
		}
	}
	if conflict {
		return ErrOperationConflict
	}
	return nil
}

func hostedOpenRemovalBlocked(records []Receipt, checkoutID string) bool {
	for _, r := range records {
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return true
		}
		if p.CheckoutID == checkoutID && (validateHostedOpenReceipt(r) != nil || r.Status != "complete" || r.PendingPhase != "" || r.HostedOpen.Result == nil || r.HostedOpen.Result.Outcome != "failed") {
			return true
		}
	}
	return false
}

// owner.mu is held by the caller; no host or private-store calls belong here.
func (l *Ledger) prepareHostedOpenLocked(review hostedOpenReview, parent Receipt) (Receipt, StateFile, error) {
	if l == nil || l.owner == nil {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	canonical, hash, err := canonicalIntent(review.Intent)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	p, err := decodeHostedOpenParams(canonical)
	ns := l.owner.ns
	if err != nil || !uuidPattern.MatchString(review.Plan.OperationID) || review.Plan.OperationID == p.ParentOperationID || p.ParentOperationID != parent.OperationID || review.Plan.RepoID != ns.RepoID || review.Plan.SourceDir != l.owner.repo.SourceDir || review.Plan.OriginalIntentDigest != hash || !l.matchesExecutionRoots(canonical) || filepath.Join(canonical.StateRoot, ns.RepoID) != ns.Root || review.Evidence.Result != nil {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	scope, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, review.Plan.OperationID)
	if err != nil {
		return Receipt{}, StateFile{}, err
	}
	if scope.attempt != nil {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	e := review.Evidence
	if scope.fullDigest != e.ReviewScopeDigest || !reflect.DeepEqual(scope.parent, parent) || parent.Revision != e.ParentRevision || digest("hosted-open-parent", scope.parentFile.Identity) != e.ParentIdentityDigest || digest(string(scope.parentFile.Data)) != e.ParentReceiptDigest {
		return Receipt{}, StateFile{}, ErrStaleReceipt
	}
	if scope.entry.Retired || !hostedParentReadyWithRetry(parent, p, scope.records) {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	if err := hostedOpenHistoryMode(scope.records, p.CheckoutID, p.Destination, p.Mode, p.ExpectedBinding); err != nil {
		return Receipt{}, StateFile{}, err
	}
	var consent = parent.AttachmentConsent
	if consent != nil {
		copy := *consent
		consent = &copy
	}
	e.Profile.Platforms = append([]string(nil), e.Profile.Platforms...)
	e.Profile.Modes = append([]string(nil), e.Profile.Modes...)
	r := Receipt{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID, OperationID: review.Plan.OperationID, Intent: canonical, IntentDigest: hash, Plan: review.Plan, Revision: 1, Status: "prepared", OwnerEpoch: l.owner.epoch, Phases: emptyPhases(), AttachmentConsent: consent, HostedOpen: &e}
	reg, err := decodeRegistry(ns, scope.registryFile)
	if err != nil || validateHostedOpenRelations(reg, append(append([]Receipt(nil), scope.records...), r)) != nil {
		return Receipt{}, StateFile{}, ErrOperationConflict
	}
	for _, other := range scope.records {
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

func (l *Ledger) beginHostedOpenLocked(prepared Receipt, file StateFile) (hostedOpenTicket, Receipt, error) {
	if l == nil || l.owner == nil {
		return hostedOpenTicket{}, Receipt{}, ErrStateBlocked
	}
	r, current, err := l.load(prepared.OperationID)
	if err != nil {
		return hostedOpenTicket{}, Receipt{}, err
	}
	if !sameStateFile(current, file) || !reflect.DeepEqual(r, prepared) || r.Revision == math.MaxUint64 || r.Status != "prepared" {
		return hostedOpenTicket{}, Receipt{}, ErrStaleReceipt
	}
	if validateHostedOpenReceipt(r) != nil || !l.matchesExecutionRoots(r.Intent) {
		return hostedOpenTicket{}, Receipt{}, ErrOperationConflict
	}
	p, _ := decodeHostedOpenParams(r.Intent)
	scope, err := readAttachmentRetryScope(l.owner, p.ParentOperationID, r.OperationID)
	if err != nil {
		return hostedOpenTicket{}, Receipt{}, err
	}
	e := r.HostedOpen
	if scope.attempt == nil || !sameStateFile(scope.attemptFile, file) || scope.parent.Revision != e.ParentRevision || digest("hosted-open-parent", scope.parentFile.Identity) != e.ParentIdentityDigest || digest(string(scope.parentFile.Data)) != e.ParentReceiptDigest {
		return hostedOpenTicket{}, Receipt{}, ErrStaleReceipt
	}
	if scope.entry.Retired || !hostedParentReadyWithRetry(scope.parent, p, scope.records) {
		return hostedOpenTicket{}, Receipt{}, ErrOperationConflict
	}
	reg, err := decodeRegistry(l.owner.ns, scope.registryFile)
	if err != nil || validateHostedOpenRelations(reg, scope.records) != nil {
		return hostedOpenTicket{}, Receipt{}, ErrStateBlocked
	}
	others := make([]Receipt, 0, len(scope.records))
	for _, other := range scope.records {
		if other.OperationID == r.OperationID {
			continue
		}
		if !leftoverRecovered(other) && (other.PendingPhase == "git" || other.Status != "complete" && (overlapsPath(r.Plan.Path, other.Plan.Path) || r.Plan.Branch != "" && r.Plan.Branch == other.Plan.Branch)) {
			return hostedOpenTicket{}, Receipt{}, ErrOperationBusy
		}
		others = append(others, other)
	}
	if err := hostedOpenHistoryMode(others, p.CheckoutID, p.Destination, p.Mode, p.ExpectedBinding); err != nil {
		return hostedOpenTicket{}, Receipt{}, err
	}
	r.Phases.Presentation.State, r.Status, r.PendingPhase = "unknown", "applying", "presentation"
	r.Revision++
	r.OwnerEpoch, r.WorkerEpoch = l.owner.epoch, l.owner.epoch
	if err := l.save(r, &file); err != nil {
		return hostedOpenTicket{}, Receipt{}, err
	}
	published := l.owner.lastPublication
	current, err = l.owner.readReceiptFile(r.OperationID)
	if err != nil || !sameStateFile(current, published) {
		l.owner.poisoned = true
		return hostedOpenTicket{}, Receipt{}, ErrStateBlocked
	}
	worker := WorkerTicket{NamespaceID: r.NamespaceID, OperationID: r.OperationID, OriginEpoch: r.WorkerEpoch, Revision: r.Revision, Phase: "presentation", ReceiptIdentity: published.Identity, ReceiptDigest: digest(string(published.Data))}
	return hostedOpenTicket{Worker: worker, PendingFile: published, Namespace: l.owner.ns, Manifest: l.owner.manifest, Pin: l.owner.pin, Entry: scope.entry}, r, nil
}

// The caller qualifies the physical target outside this metadata-only ACK.
// Later parent observations and unrelated registry progress are not new effects.
func (l *Ledger) finishHostedOpenLocked(ticket hostedOpenTicket, reply hostPresentationReply, code string) (Receipt, error) {
	if l == nil || l.owner == nil {
		return Receipt{}, ErrStateBlocked
	}
	o := l.owner
	if o.ns != ticket.Namespace || !sameStateFile(o.manifest, ticket.Manifest) || !sameStateFile(o.pin, ticket.Pin) {
		return Receipt{}, ErrStaleReceipt
	}
	ns, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(o.ns.Root)}, o.repo)
	if err != nil {
		return Receipt{}, err
	}
	if ns != ticket.Namespace || !sameStateFile(manifest, ticket.Manifest) || !sameStateFile(pin, ticket.Pin) {
		return Receipt{}, ErrStaleReceipt
	}
	r, file, err := l.load(ticket.Worker.OperationID)
	if err != nil {
		return Receipt{}, err
	}
	w := ticket.Worker
	if !sameStateFile(file, ticket.PendingFile) || w.ReceiptIdentity != file.Identity || w.ReceiptDigest != digest(string(file.Data)) || w.Phase != "presentation" || r.NamespaceID != w.NamespaceID || r.WorkerEpoch != w.OriginEpoch || r.Revision != w.Revision || r.Revision == math.MaxUint64 || r.Status != "applying" || r.PendingPhase != "presentation" {
		return Receipt{}, ErrStaleReceipt
	}
	if validateHostedOpenReceipt(r) != nil || !l.matchesExecutionRoots(r.Intent) {
		return Receipt{}, ErrOperationConflict
	}
	reg, _, records, _, err := readRegistryScope(o.ns)
	if err != nil {
		return Receipt{}, err
	}
	if validateHostedOpenRelations(reg, records) != nil {
		return Receipt{}, ErrStateBlocked
	}
	found := false
	for _, entry := range reg.Entries {
		if entry == ticket.Entry && !entry.Retired {
			found = true
		}
	}
	p, _ := decodeHostedOpenParams(r.Intent)
	if !found || ticket.Entry.ID != p.CheckoutID || checkoutOriginOperationID(ticket.Entry) != p.ParentOperationID || ticket.Entry.Path != r.Plan.Path || ticket.Entry.CheckoutRef != p.CheckoutRef || reg.ID != p.RegistryID {
		return Receipt{}, ErrOperationConflict
	}
	call, err := hostedOpenCall(r)
	if err != nil || validateHostedReply(reply, call, r.HostedOpen.Profile.References, p) != nil {
		return Receipt{}, ErrOperationConflict
	}
	e := *r.HostedOpen
	if reply.Binding != nil {
		binding := *reply.Binding
		reply.Binding = &binding
	}
	e.Result = &reply
	r.HostedOpen = &e
	r.Phases.Presentation.State, r.ErrorCode = reply.Outcome, code
	r.Revision++
	r.OwnerEpoch = o.epoch
	if reply.Outcome == "unknown" {
		r.Status = "uncertain"
	} else {
		r.Status, r.PendingPhase = "complete", ""
	}
	if validateHostedOpenReceipt(r) != nil {
		return Receipt{}, ErrOperationConflict
	}
	if err := l.save(r, &file); err != nil {
		return Receipt{}, err
	}
	return r, nil
}
