package worktree

import (
	"context"
	"time"
)

type hostedOpenSelection struct {
	Mode                    string
	SourceHostedOperationID string
	RetryOfOperationID      string
	ReadyRetryOperationID   string
	CreateOrigin            *createPresentationOrigin
	Public                  *publicHostedIntent
	RegistrationOrigin      string
}

func hostedSelectionFromParams(p hostedOpenParams) hostedOpenSelection {
	return hostedOpenSelection{Mode: p.Mode, SourceHostedOperationID: p.SourceHostedOperationID, RetryOfOperationID: p.RetryOfOperationID, ReadyRetryOperationID: p.ReadyRetryOperationID, CreateOrigin: p.CreateOrigin, Public: p.Public, RegistrationOrigin: p.RegistrationOrigin}
}

func hostModeSupported(profile hostCapabilities, mode string) bool {
	for _, supported := range profile.Modes {
		if supported == mode {
			return true
		}
	}
	return false
}

func hostedSettledFailure(r Receipt) bool {
	return validateHostedOpenReceipt(r) == nil && r.Status == "complete" && r.PendingPhase == "" && r.HostedOpen.Result != nil && r.HostedOpen.Result.Outcome == "failed" && r.HostedOpen.Result.Settled && r.HostedOpen.Result.Effect == "none" && r.HostedOpen.Result.Binding == nil
}

// Readiness from a retry never edits the create's failed attachment facts. Every
// retained attachment attempt must be known safe, not merely the selected one.
func hostedParentReadyWithRetry(parent Receipt, p hostedOpenParams, records []Receipt) bool {
	if p.ParentKind == registerExistingAction {
		return p.ReadyRetryOperationID == "" && p.CreateOrigin == nil && existingRegistrationReady(parent)
	}
	if parent.Intent.Action != "create" {
		return false
	}
	if p.ReadyRetryOperationID == "" {
		return hostedOpenParentReady(parent)
	}
	if !attachmentRetryParentEligible(parent) {
		return false
	}
	found := false
	for _, r := range records {
		if r.Intent.Action != attachmentRetryAction {
			continue
		}
		rp, err := decodeAttachmentRetryParams(r.Intent)
		if err != nil {
			return false
		}
		if rp.ParentOperationID != parent.OperationID {
			continue
		}
		if r.PreparedAbandonment != nil {
			if validateAttachmentRetryReceipt(r) != nil || !preparedAbandoned(r) {
				return false
			}
			continue // Proven unstarted history cannot supply successful readiness.
		}
		if validateAttachmentRetryReceipt(r) != nil || r.Status != "complete" || r.PendingPhase != "" || r.AttachmentEffects == nil || !r.AttachmentEffects.ReleaseHealthy {
			return false
		}
		if r.Phases.Attachment.State == "failed" && (r.AttachmentEffects.Changed || r.AttachmentEffects.LinksCreated != 0) {
			return false
		}
		if r.OperationID == p.ReadyRetryOperationID {
			hash, err := hostedParentContinuity(r)
			if err != nil || hash != p.ReadyRetryDigest || r.Phases.Attachment.State != "succeeded" && r.Phases.Attachment.State != "already_attached" || rp.CheckoutID != p.CheckoutID || rp.CheckoutRef != p.CheckoutRef || r.AttachmentConsent == nil || *r.AttachmentConsent != *parent.AttachmentConsent {
				return false
			}
			found = true
		}
	}
	return found
}

func qualifyHostedSelection(p *hostedOpenParams, records []Receipt) error {
	byID := make(map[string]Receipt, len(records))
	for _, r := range records {
		byID[r.OperationID] = r
	}
	if p.ReadyRetryOperationID != "" {
		r, ok := byID[p.ReadyRetryOperationID]
		if !ok || r.Intent.Action != attachmentRetryAction {
			return ErrOperationConflict
		}
		var err error
		p.ReadyRetryDigest, err = hostedParentContinuity(r)
		if err != nil {
			return err
		}
	}
	if p.Mode == "reuse" {
		r, ok := byID[p.SourceHostedOperationID]
		if !ok || validateHostedOpenReceipt(r) != nil || r.Status != "complete" || r.HostedOpen.Result == nil || r.HostedOpen.Result.Outcome != "succeeded" || r.HostedOpen.Result.Binding == nil {
			return ErrOperationConflict
		}
		sp, err := decodeHostedOpenParams(r.Intent)
		if err != nil || sp.CheckoutID != p.CheckoutID || sp.CheckoutRef != p.CheckoutRef || sp.Destination != p.Destination || sp.ParentOperationID != p.ParentOperationID {
			return ErrOperationConflict
		}
		binding := *r.HostedOpen.Result.Binding
		p.ExpectedBinding = &binding
		if p.ReadyRetryOperationID == "" && sp.ReadyRetryOperationID != "" {
			p.ReadyRetryOperationID, p.ReadyRetryDigest = sp.ReadyRetryOperationID, sp.ReadyRetryDigest
		}
	}
	if p.Mode != "create" && p.Mode != "reuse" {
		return ErrOperationConflict
	}
	if p.RetryOfOperationID != "" {
		r, ok := byID[p.RetryOfOperationID]
		if !ok || !hostedSettledFailure(r) {
			return ErrOperationConflict
		}
		rp, err := decodeHostedOpenParams(r.Intent)
		if err != nil || !sameHostedTarget(*p, rp) {
			return ErrOperationConflict
		}
		p.RetryOfDigest, err = hostedParentContinuity(r)
		if err != nil {
			return err
		}
	}
	return nil
}

func sameHostedTarget(a, b hostedOpenParams) bool {
	if a.CreateOrigin != nil || b.CreateOrigin != nil {
		if a.CreateOrigin == nil || b.CreateOrigin == nil || *a.CreateOrigin != *b.CreateOrigin {
			return false
		}
	}
	return a.RegistrationOrigin == b.RegistrationOrigin && a.ParentKind == b.ParentKind && a.ParentOperationID == b.ParentOperationID && a.ParentIntentDigest == b.ParentIntentDigest && a.ParentPlanDigest == b.ParentPlanDigest && a.RegistryID == b.RegistryID && a.CheckoutID == b.CheckoutID && a.CheckoutRef == b.CheckoutRef && a.Destination == b.Destination && a.Mode == b.Mode && a.SourceHostedOperationID == b.SourceHostedOperationID && a.ReadyRetryOperationID == b.ReadyRetryOperationID && a.ReadyRetryDigest == b.ReadyRetryDigest && (a.ExpectedBinding == nil && b.ExpectedBinding == nil || a.ExpectedBinding != nil && b.ExpectedBinding != nil && *a.ExpectedBinding == *b.ExpectedBinding)
}

func validateHostedLineage(r Receipt, p hostedOpenParams, records map[string]Receipt) error {
	if p.SourceHostedOperationID == r.OperationID || p.RetryOfOperationID == r.OperationID || p.ReadyRetryOperationID == r.OperationID {
		return ErrStateBlocked
	}
	if p.Mode == "reuse" {
		source, ok := records[p.SourceHostedOperationID]
		if !ok || source.HostedOpen == nil || source.Status != "complete" || source.HostedOpen.Result == nil || source.HostedOpen.Result.Outcome != "succeeded" || source.HostedOpen.Result.Binding == nil || p.ExpectedBinding == nil || *source.HostedOpen.Result.Binding != *p.ExpectedBinding || source.HostedOpen.Profile.References != r.HostedOpen.Profile.References {
			return ErrStateBlocked
		}
		sp, err := decodeHostedOpenParams(source.Intent)
		if err != nil || sp.CheckoutID != p.CheckoutID || sp.CheckoutRef != p.CheckoutRef || sp.Destination != p.Destination || sp.ParentOperationID != p.ParentOperationID || source.Intent.SourceDir != r.Intent.SourceDir || source.Intent.DataRoot != r.Intent.DataRoot || source.Intent.StateRoot != r.Intent.StateRoot {
			return ErrStateBlocked
		}
	}
	if p.RetryOfOperationID != "" {
		failed, ok := records[p.RetryOfOperationID]
		if !ok || !hostedSettledFailure(failed) {
			return ErrStateBlocked
		}
		fp, err := decodeHostedOpenParams(failed.Intent)
		if err != nil || !sameHostedTarget(p, fp) || p.ConsentDigest != fp.ConsentDigest || failed.Intent.SourceDir != r.Intent.SourceDir || failed.Intent.DataRoot != r.Intent.DataRoot || failed.Intent.StateRoot != r.Intent.StateRoot {
			return ErrStateBlocked
		}
		continuity, err := hostedParentContinuity(failed)
		if err != nil || continuity != p.RetryOfDigest {
			return ErrStateBlocked
		}
	}
	return nil
}

// The attempt is a new retained hosted operation. No worker is minted for the
// failed record, and replay precedes fresh capabilities/defaults/capacity.
func (e Engine) reviewHostedRetry(ctx context.Context, source, attemptID, failedHostedOpID string, catalog *hostCatalog) (hostedOpenReview, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !uuidPattern.MatchString(attemptID) || !uuidPattern.MatchString(failedHostedOpID) || attemptID == failedHostedOpID {
		return hostedOpenReview{}, ErrOperationConflict
	}
	failed, err := InspectOperation(ctx, e, source, failedHostedOpID)
	if err != nil {
		return hostedOpenReview{}, err
	}
	if !hostedSettledFailure(failed) {
		return hostedOpenReview{}, ErrOperationConflict
	}
	p, err := decodeHostedOpenParams(failed.Intent)
	if err != nil {
		return hostedOpenReview{}, err
	}
	retained, err := InspectOperation(ctx, e, source, attemptID)
	if err == nil {
		rp, decodeErr := decodeHostedOpenParams(retained.Intent)
		if decodeErr != nil || rp.RetryOfOperationID != failedHostedOpID || !sameHostedTarget(rp, p) {
			return hostedOpenReview{}, ErrOperationConflict
		}
		return hostedOpenReview{Intent: retained.Intent, Plan: retained.Plan, Evidence: *retained.HostedOpen}, nil
	}
	if err != ErrOperationNotFound {
		return hostedOpenReview{}, err
	}
	selection := hostedSelectionFromParams(p)
	selection.Public = nil
	selection.RetryOfOperationID = failedHostedOpID
	return e.reviewHostedSelection(ctx, source, attemptID, p.CheckoutID, p.Destination, catalog, selection)
}

// Decode each bounded intent once. Combined source/retry ancestry is acyclic;
// old receipts cannot mutually manufacture provenance, even across link kinds.
func validateHostedAncestry(records []Receipt) error {
	params := make(map[string]hostedOpenParams)
	for _, r := range records {
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return ErrStateBlocked
		}
		params[r.OperationID] = p
	}
	state := make(map[string]uint8, len(params))
	var visit func(string) bool
	visit = func(id string) bool {
		if state[id] == 1 {
			return false
		}
		if state[id] == 2 {
			return true
		}
		p, ok := params[id]
		if !ok {
			return false
		}
		state[id] = 1
		for _, ancestor := range []string{p.SourceHostedOperationID, p.RetryOfOperationID} {
			if ancestor != "" && !visit(ancestor) {
				return false
			}
		}
		state[id] = 2
		return true
	}
	for id := range params {
		if !visit(id) {
			return ErrStateBlocked
		}
	}
	return nil
}

type hostRetainedBinding struct {
	Call    hostCall
	Binding hostBinding
	Profile hostReferenceProfile
}

// Every unresolved call blocks removal. Identical retained reuse successes are
// one binding, but conflicting association/topology histories are not guessed.
func retainedHostBindings(records []Receipt, checkoutID, checkoutRef string) ([]hostRetainedBinding, error) {
	if !uuidPattern.MatchString(checkoutID) || !reconciliationHash(checkoutRef) {
		return nil, ErrStateBlocked
	}
	if err := validateHostedAncestry(records); err != nil {
		return nil, err
	}
	byID := make(map[string]Receipt, len(records))
	for _, r := range records {
		if _, exists := byID[r.OperationID]; exists {
			return nil, ErrStateBlocked
		}
		byID[r.OperationID] = r
	}
	result := make([]hostRetainedBinding, 0)
	for _, r := range records {
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return nil, ErrStateBlocked
		}
		if p.CheckoutID != checkoutID {
			continue
		}
		if p.CheckoutRef != checkoutRef || validateHostedOpenReceipt(r) != nil || validateHostedLineage(r, p, byID) != nil {
			return nil, ErrStateBlocked
		}
		if r.Status != "complete" || r.PendingPhase != "" || r.HostedOpen.Result == nil {
			return nil, ErrOperationBusy
		}
		if hostedSettledFailure(r) {
			continue
		}
		if r.HostedOpen.Result.Outcome != "succeeded" || r.HostedOpen.Result.Binding == nil {
			return nil, ErrOperationBusy
		}
		// Reuse retains the create's authority, not whichever UUID sorts first.
		origin, originParams := r, p
		for originParams.Mode == "reuse" {
			source, ok := byID[originParams.SourceHostedOperationID]
			if !ok || validateHostedOpenReceipt(source) != nil || source.Status != "complete" || source.HostedOpen.Result == nil || source.HostedOpen.Result.Outcome != "succeeded" || source.HostedOpen.Result.Binding == nil || *source.HostedOpen.Result.Binding != *r.HostedOpen.Result.Binding || source.NamespaceID != r.NamespaceID || source.RepoID != r.RepoID || source.HostedOpen.RootIdentityDigest != r.HostedOpen.RootIdentityDigest || source.HostedOpen.Profile.References != r.HostedOpen.Profile.References {
				return nil, ErrStateBlocked
			}
			sourceParams, err := decodeHostedOpenParams(source.Intent)
			if err != nil || validateHostedLineage(source, sourceParams, byID) != nil {
				return nil, ErrStateBlocked
			}
			origin, originParams = source, sourceParams
		}
		call, err := hostedOpenCall(origin)
		if err != nil {
			return nil, err
		}
		binding := *r.HostedOpen.Result.Binding
		duplicate := false
		for _, previous := range result {
			if previous.Call.Destination.AdapterID != call.Destination.AdapterID || previous.Call.Destination.EndpointID != call.Destination.EndpointID {
				continue
			}
			if previous.Call != call || previous.Binding != binding || previous.Profile != r.HostedOpen.Profile.References {
				return nil, ErrStateBlocked
			}
			duplicate = true
		}
		if !duplicate {
			result = append(result, hostRetainedBinding{call, binding, r.HostedOpen.Profile.References})
		}
	}
	return result, nil
}
