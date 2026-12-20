package worktree

import (
	"encoding/json"
	"path/filepath"

	"yggdrasil/internal/store"
)

const registerExistingAction = "register_existing"

type existingRegistrationParams struct {
	Version            int        `json:"version"`
	OriginalOpen       OpenParams `json:"original_open"`
	ProposedCheckoutID string     `json:"proposed_checkout_id"`
}

type existingRegistrationEvidence struct {
	Version       int                           `json:"version"`
	RootIdentity  string                        `json:"root_identity"`
	AdminIdentity string                        `json:"admin_identity"`
	AdminRole     string                        `json:"admin_role"`
	Main          bool                          `json:"main"`
	Detached      bool                          `json:"detached"`
	Unconfigured  store.UnconfiguredObservation `json:"unconfigured"`
}

type existingRegistrationReview struct {
	Intent      OriginalIntent               `json:"intent"`
	Plan        Plan                         `json:"plan"`
	Evidence    existingRegistrationEvidence `json:"evidence"`
	NamespaceID string                       `json:"namespace_id"`
	ScopeDigest string                       `json:"scope_digest"`
}

func decodeExistingRegistrationParams(intent OriginalIntent) (existingRegistrationParams, error) {
	var p existingRegistrationParams
	if intent.Action != registerExistingAction || completePublicJSON(intent.Params, &p) != nil || p.Version != 1 || !uuidPattern.MatchString(p.ProposedCheckoutID) || p.OriginalOpen.CheckoutID != "" || (p.OriginalOpen.Path == "") == (p.OriginalOpen.Branch == "") || !validCreatePresentationChoices(p.OriginalOpen.Presentation) {
		return p, ErrOperationConflict
	}
	return p, nil
}

func validateExistingRegistrationReceipt(r Receipt) error {
	p, err := decodeExistingRegistrationParams(r.Intent)
	e := r.ExistingRegistration
	if err != nil || e == nil || e.Version != 1 || !validToken(e.RootIdentity, 256) || !validToken(e.AdminIdentity, 256) || (e.AdminRole != "main" && e.AdminRole != "linked") || e.Main != (e.AdminRole == "main") || r.Phases != emptyPhases() || r.PendingPhase != "" || r.WorkerEpoch != "" || r.ErrorCode != "" || r.AttachmentConsent != nil || r.AttachmentEffects != nil || r.ManagedHookDigest != "" || r.HostedOpen != nil || r.Removal != nil || r.PreparedAbandonment != nil || r.LatestReconciliation != nil || r.SettledCreate != nil || r.LeftoverRecovery != nil || !uuidPattern.MatchString(r.RegistryID) || r.ProposedCheckoutID != p.ProposedCheckoutID {
		return ErrStateBlocked
	}
	plan := r.Plan
	if plan.SourceDir != r.Intent.SourceDir || filepath.Clean(plan.Path) != plan.Path || !reconciliationHash(plan.InventoryRevision) || !reconciliationHash(plan.CheckoutRef) || !validOID(plan.BaseCommit) || plan.Branch != "" && !branchSyntax(plan.Branch) || e.Detached != (plan.Branch == "") || plan.BranchMode != "" || plan.Mode != "" || plan.Force || plan.QuiescenceAck != nil || len(plan.Evidence) != 0 || plan.ParentPath != filepath.Dir(plan.Path) || !validToken(plan.ParentIdentity, 256) || p.OriginalOpen.Path != "" && p.OriginalOpen.Path != plan.Path || p.OriginalOpen.Branch != "" && p.OriginalOpen.Branch != plan.Branch {
		return ErrStateBlocked
	}
	if e.Unconfigured.Version != 1 || !reconciliationHash(e.Unconfigured.ScopeDigest) || !reconciliationHash(e.Unconfigured.AncestorDigest) || !validToken(e.Unconfigured.CommonIdentity, 256) {
		return ErrStateBlocked
	}
	switch r.Status {
	case "prepared":
		if r.CheckoutID != "" || r.CheckoutRef != "" {
			return ErrStateBlocked
		}
	case "complete":
		if r.CheckoutID != p.ProposedCheckoutID || r.CheckoutRef != plan.CheckoutRef {
			return ErrStateBlocked
		}
	default:
		return ErrStateBlocked
	}
	return nil
}

func validateExistingRegistrationEncoding(data []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return ErrStateBlocked
	}
	if raw, ok := fields["existing_registration"]; ok {
		var e existingRegistrationEvidence
		if completePublicJSON(raw, &e) != nil {
			return ErrStateBlocked
		}
	}
	return nil
}

func registrationEntryMatches(r Receipt, entry CheckoutRegistration) bool {
	return validateExistingRegistrationReceipt(r) == nil && entry.OriginKind == registerExistingAction && entry.OperationID == "" && entry.RegistrationOperationID == r.OperationID && entry.ID == r.ProposedCheckoutID && entry.CheckoutRef == r.Plan.CheckoutRef && entry.Path == r.Plan.Path && entry.Branch == r.Plan.Branch && entry.Head == r.Plan.BaseCommit
}

func existingRegistrationReady(r Receipt) bool {
	return r.Intent.Action == registerExistingAction && r.Status == "complete" && validateExistingRegistrationReceipt(r) == nil
}
