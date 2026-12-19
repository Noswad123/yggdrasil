package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"runtime"
	"time"
)

// The create receipt remains Git/attachment evidence. This immutable marker
// connects a separately admitted presentation (and its retries) to that intent.
type createPresentationOrigin struct {
	Version              int    `json:"version"`
	CreateOperationID    string `json:"create_operation_id"`
	StageOperationID     string `json:"stage_operation_id"`
	AdmissionOperationID string `json:"admission_operation_id"`
}

func createPresentationID(parent string) string {
	b := sha256.Sum256([]byte("ygg.worktree.create.presentation.v1\x00" + parent))
	b[6], b[8] = b[6]&0x0f|0x80, b[8]&0x3f|0x80
	s := hex.EncodeToString(b[:16])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func validCreatePresentationOrigin(o createPresentationOrigin) bool {
	return o.Version == 1 && uuidPattern.MatchString(o.CreateOperationID) && uuidPattern.MatchString(o.AdmissionOperationID) && o.AdmissionOperationID != o.CreateOperationID && o.StageOperationID == createPresentationID(o.CreateOperationID)
}

func combinedCreate(r Receipt) bool {
	var p CreateParams
	return r.Intent.Action == "create" && strictJSON(r.Intent.Params, &p) == nil && p.Presentation != nil
}

// Capability preflight runs before Git, outside owner/store leases. Checkout
// binding qualification requires the actual created identity and happens later.
func (e Engine) preflightCreatePresentation(ctx context.Context, p *PresentationParams) error {
	if p == nil {
		return nil
	}
	if !validCreatePresentationChoices(p) {
		return ErrOperationConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := hostDestination{p.AdapterID, p.EndpointID, p.HostInstance}
	a, err := e.hosts.resolve(d)
	if err != nil {
		return err
	}
	c, err := a.Capabilities(ctx, d)
	if err != nil || ctx.Err() != nil || validateHostCapabilities(c, d) != nil || !hostModeSupported(c, "create") {
		return ErrStateBlocked
	}
	for _, platform := range c.Platforms {
		if platform == runtime.GOOS {
			return nil
		}
	}
	return ErrStateBlocked
}

func validCreatePresentationChoices(p *PresentationParams) bool {
	return p != nil && p.Mode == "create" && p.ReuseSourceOperationID == "" && p.ReadyRetryOperationID == "" && validHostDestination(hostDestination{p.AdapterID, p.EndpointID, p.HostInstance})
}

func qualifyCreatePresentationOrigin(id string, p hostedOpenParams, parent Receipt, records []Receipt) error {
	stageID := createPresentationID(parent.OperationID)
	if p.CreateOrigin == nil {
		if combinedCreate(parent) && (id == stageID || p.Public == nil && p.RetryOfOperationID == "") {
			return ErrOperationConflict
		}
		return nil
	}
	o := *p.CreateOrigin
	var choices CreateParams
	if !validCreatePresentationOrigin(o) || o.CreateOperationID != parent.OperationID || parent.ErrorCode != "" || !combinedCreate(parent) || strictJSON(parent.Intent.Params, &choices) != nil || !validCreatePresentationChoices(choices.Presentation) || p.Public != nil || p.Mode != "create" || p.ReadyRetryOperationID != "" || p.Destination != (hostDestination{choices.Presentation.AdapterID, choices.Presentation.EndpointID, choices.Presentation.HostInstance}) {
		return ErrOperationConflict
	}
	if p.RetryOfOperationID == "" && id != o.AdmissionOperationID || p.RetryOfOperationID != "" && id == o.AdmissionOperationID {
		return ErrOperationConflict
	}
	for _, r := range records {
		if r.OperationID == stageID && o.AdmissionOperationID != stageID {
			return ErrOperationConflict // Never-admitted recovery needs positive ledger absence.
		}
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		rp, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			return err
		}
		if rp.CreateOrigin != nil && rp.CreateOrigin.CreateOperationID == parent.OperationID && *rp.CreateOrigin != o {
			return ErrOperationConflict
		}
	}
	return nil
}

func validateCreatePresentationRelations(records []Receipt) error {
	byID := make(map[string]Receipt, len(records))
	successors := make(map[string]string)
	for _, r := range records {
		byID[r.OperationID] = r
	}
	for _, r := range records {
		if combinedCreate(r) {
			if child, ok := byID[createPresentationID(r.OperationID)]; ok {
				p, err := decodeHostedOpenParams(child.Intent)
				if err != nil || p.CreateOrigin == nil || p.CreateOrigin.CreateOperationID != r.OperationID {
					return ErrStateBlocked
				}
			}
		}
		if r.Intent.Action != hostedOpenAction {
			continue
		}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil || qualifyCreatePresentationOrigin(r.OperationID, p, byID[p.ParentOperationID], records) != nil {
			return ErrStateBlocked
		}
		if p.CreateOrigin != nil && r.Intent.SourceDir != byID[p.ParentOperationID].Intent.SourceDir {
			return ErrStateBlocked
		}
		if p.CreateOrigin != nil && p.RetryOfOperationID != "" {
			if _, exists := successors[p.RetryOfOperationID]; exists {
				return ErrStateBlocked
			}
			successors[p.RetryOfOperationID] = r.OperationID
			previous, ok := byID[p.RetryOfOperationID]
			pp, err := decodeHostedOpenParams(previous.Intent)
			if !ok || err != nil || pp.CreateOrigin == nil || *pp.CreateOrigin != *p.CreateOrigin {
				return ErrStateBlocked
			}
		}
	}
	return nil
}

type createPresentationSelection struct {
	StageID           string
	RecoveryAttemptID string
}

// Double-capture the complete bounded scope: absence of a child must be coherent
// with the parent, not inferred from two independently successful ID lookups.
func (e Engine) readCreatePresentation(ctx context.Context, source, id string, selections ...createPresentationSelection) (Receipt, *Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if len(selections) > 1 {
		return Receipt{}, nil, ErrOperationConflict
	}
	var selection createPresentationSelection
	if len(selections) == 1 {
		selection = selections[0]
	}
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return Receipt{}, nil, err
	}
	raw, err := Discover(ctx, source)
	if err != nil {
		return Receipt{}, nil, err
	}
	first, err := readReconciliationScope(ns, raw.Repository, id)
	if err != nil {
		return Receipt{}, nil, err
	}
	_, _, records, _, err := readRegistryScope(ns)
	if err != nil {
		return Receipt{}, nil, err
	}
	last, err := readReconciliationScope(ns, raw.Repository, id)
	final, nsErr := ObserveNamespace(ctx, e, source)
	if err != nil || nsErr != nil || final != ns || first.digest != last.digest || !sameStateFile(first.file, last.file) || !reflect.DeepEqual(first.record, last.record) || ctx.Err() != nil {
		return Receipt{}, nil, ErrOperationBusy
	}
	parent := last.record
	if !combinedCreate(parent) || parent.Intent.SourceDir != source || raw.Repository.SourceDir != source || parent.Intent.DataRoot != e.DataRoot || parent.Intent.StateRoot != e.StateRoot {
		return Receipt{}, nil, ErrOperationConflict
	}
	var child *Receipt
	var retained *Receipt
	params := make(map[string]hostedOpenParams)
	successors := make(map[string]bool)
	for _, r := range records {
		if r.Intent.Action == hostedOpenAction {
			p, err := decodeHostedOpenParams(r.Intent)
			if err != nil {
				return Receipt{}, nil, err
			}
			params[r.OperationID] = p
			successors[p.RetryOfOperationID] = true
		}
	}
	for i := range records {
		r := records[i]
		p, ok := params[r.OperationID]
		if !ok {
			continue
		}
		if p.CreateOrigin == nil || p.CreateOrigin.CreateOperationID != id {
			continue
		}
		if selection.RecoveryAttemptID != "" && r.HostedOpen.Reconciliation != nil && r.HostedOpen.Reconciliation.Review.AttemptID == selection.RecoveryAttemptID {
			if retained != nil {
				return Receipt{}, nil, ErrOperationConflict
			}
			retained = &r
		}
		// A single linear retry chain has exactly one leaf. Refuse forks rather
		// than choose a UUID or newest-looking receipt as presentation authority.
		selected := !successors[r.OperationID]
		if selection.StageID != "" {
			selected = r.OperationID == selection.StageID
		}
		if selected {
			if child != nil {
				return Receipt{}, nil, ErrStateBlocked
			}
			child = &r
		}
	}
	if retained != nil {
		return parent, retained, nil
	}
	return parent, child, nil
}

func (e Engine) combinedCreateReply(ctx context.Context, req Request, expected Receipt, historical bool, code string) Response {
	parent, child, err := e.readCreatePresentation(ctx, req.SourceDir, expected.OperationID)
	if err != nil || parent.IntentDigest != expected.IntentDigest {
		r := createReceiptReply(req, expected, historical, "state_blocked")
		r.Disposition = "unknown"
		return r
	}
	r := createReceiptReply(req, parent, historical, code)
	phases := parent.Phases
	r.Phases = &phases
	r.PresentationReceipt = child
	if child == nil {
		phases.Presentation.State = "not_attempted"
		if r.Disposition == "succeeded" {
			r.Disposition = "partial"
			if r.Error == nil {
				r.Error = &Error{"presentation_not_attempted", "Git/attachment evidence retained; presentation requires explicit reviewed retry"}
			}
		}
	} else {
		phases.Presentation = child.Phases.Presentation
		stage := publicReceiptReply(req, child, historical, nil)
		if stage.Disposition != "succeeded" {
			r.Disposition, r.Error = stage.Disposition, stage.Error
		}
	}
	return r
}

func (e Engine) continueCreatePresentation(ctx context.Context, req Request, reply Response) Response {
	if reply.Receipt == nil || !combinedCreate(*reply.Receipt) {
		return reply
	}
	parent := *reply.Receipt
	if !reply.Historical && reply.Disposition == "succeeded" && reply.Error == nil && parent.ErrorCode == "" && hostedOpenParentReady(parent) {
		var p CreateParams
		if strictJSON(parent.Intent.Params, &p) != nil {
			return e.combinedCreateReply(ctx, req, parent, false, "state_blocked")
		}
		id := createPresentationID(parent.OperationID)
		o := &createPresentationOrigin{1, parent.OperationID, id, id}
		d := hostDestination{p.Presentation.AdapterID, p.Presentation.EndpointID, p.Presentation.HostInstance}
		review, err := e.reviewHostedSelection(ctx, req.SourceDir, id, parent.CheckoutID, d, e.hosts, hostedOpenSelection{Mode: "create", CreateOrigin: o})
		if err == nil {
			_, err = e.applyHostedOpen(ctx, review, e.hosts)
		}
		if err != nil {
			// Git already happened. Capacity or qualification failure here is
			// partial/unknown, never a refusal or a fabricated failed child.
			code := createStateError(req, err).Error.Code
			r := e.combinedCreateReply(ctx, req, parent, false, code)
			if r.PresentationReceipt != nil {
				r.Disposition = "unknown"
			}
			return r
		}
	}
	result := e.combinedCreateReply(ctx, req, parent, reply.Historical, "")
	if reply.Disposition == "unknown" {
		result.Disposition, result.Error = reply.Disposition, reply.Error
	}
	result.Checkout = reply.Checkout
	return result
}

func (e Engine) publicHostTarget(ctx context.Context, req Request) (string, *Receipt, error) {
	r, err := InspectOperation(ctx, e, req.SourceDir, req.OperationID)
	if err == nil && r.Intent.Action == registerExistingAction {
		selection := createPresentationSelection{}
		if req.Action == "operation.reconcile" {
			selection.RecoveryAttemptID = req.AttemptID
		}
		parent, child, err := e.readRegistrationPresentation(ctx, req.SourceDir, req.OperationID, selection)
		if err != nil {
			return "", nil, err
		}
		if child == nil {
			return "", &parent, nil
		}
		return child.OperationID, &parent, nil
	}
	if err != nil || !combinedCreate(r) {
		return req.OperationID, nil, err
	}
	var selection createPresentationSelection
	if req.Action == "operation.reconcile" {
		selection.RecoveryAttemptID = req.AttemptID
	}
	parent, child, err := e.readCreatePresentation(ctx, req.SourceDir, req.OperationID, selection)
	if err != nil {
		return "", nil, err
	}
	if child == nil {
		return "", &parent, nil
	}
	return child.OperationID, &parent, nil
}

func (e Engine) reviewPublicHostRetry(ctx context.Context, req Request) (hostedOpenReview, error) {
	// A retained attempt is selected before today's leaf, readiness or adapter.
	// A completed retry must not become a new retry of itself on preview replay.
	retained, lookupErr := InspectOperation(ctx, e, req.SourceDir, req.AttemptID)
	if lookupErr == nil {
		p, err := decodeHostedOpenParams(retained.Intent)
		if err != nil || !publicCreateHostRetryMatches(p, req) || !e.publicIntentRoots(req, retained.Intent) || retained.HostedOpen == nil {
			return hostedOpenReview{}, ErrOperationConflict
		}
		if p.RegistrationOrigin != "" {
			_, observed, err := e.readRegistrationPresentation(ctx, req.SourceDir, req.OperationID, createPresentationSelection{StageID: req.AttemptID})
			if err != nil || observed == nil || observed.IntentDigest != retained.IntentDigest {
				return hostedOpenReview{}, ErrOperationConflict
			}
			return hostedOpenReview{Intent: observed.Intent, Plan: observed.Plan, Evidence: *observed.HostedOpen}, nil
		}
		if p.CreateOrigin == nil {
			return e.reviewHostedRetry(ctx, req.SourceDir, req.AttemptID, req.OperationID, e.hosts)
		}
		_, observed, err := e.readCreatePresentation(ctx, req.SourceDir, req.OperationID, createPresentationSelection{StageID: req.AttemptID})
		if err != nil {
			return hostedOpenReview{}, err
		}
		if observed == nil || observed.IntentDigest != retained.IntentDigest {
			return hostedOpenReview{}, ErrOperationConflict
		}
		retained = *observed
		return hostedOpenReview{Intent: retained.Intent, Plan: retained.Plan, Evidence: *retained.HostedOpen}, nil
	}
	if lookupErr != ErrOperationNotFound {
		return hostedOpenReview{}, lookupErr
	}
	id, parent, err := e.publicHostTarget(ctx, req)
	if err != nil {
		return hostedOpenReview{}, err
	}
	if id != "" {
		return e.reviewHostedRetry(ctx, req.SourceDir, req.AttemptID, id, e.hosts)
	}
	if parent == nil || !hostedOpenParentReady(*parent) || parent.ErrorCode != "" || req.AttemptID == createPresentationID(parent.OperationID) {
		return hostedOpenReview{}, ErrOperationConflict
	}
	var p CreateParams
	if strictJSON(parent.Intent.Params, &p) != nil || !validCreatePresentationChoices(p.Presentation) {
		return hostedOpenReview{}, ErrOperationConflict
	}
	o := &createPresentationOrigin{1, parent.OperationID, createPresentationID(parent.OperationID), req.AttemptID}
	d := hostDestination{p.Presentation.AdapterID, p.Presentation.EndpointID, p.Presentation.HostInstance}
	return e.reviewHostedSelection(ctx, req.SourceDir, req.AttemptID, parent.CheckoutID, d, e.hosts, hostedOpenSelection{Mode: "create", CreateOrigin: o})
}

func publicCreateHostRetryMatches(p hostedOpenParams, req Request) bool {
	return p.RegistrationOrigin == req.OperationID && p.RetryOfOperationID != "" || p.RetryOfOperationID == req.OperationID && p.CreateOrigin == nil || p.CreateOrigin != nil && p.CreateOrigin.CreateOperationID == req.OperationID && (p.RetryOfOperationID != "" || p.CreateOrigin.AdmissionOperationID == req.AttemptID && p.CreateOrigin.AdmissionOperationID != p.CreateOrigin.StageOperationID)
}

func (e Engine) publicHostStageReply(ctx context.Context, req Request, record *Receipt, historical bool, err error) Response {
	if record != nil && record.Intent.Action == hostedOpenAction {
		p, decodeErr := decodeHostedOpenParams(record.Intent)
		if decodeErr == nil && p.RegistrationOrigin == req.OperationID {
			parent, observed, readErr := e.readRegistrationPresentation(ctx, req.SourceDir, req.OperationID, createPresentationSelection{StageID: record.OperationID})
			if readErr != nil || observed == nil || observed.IntentDigest != record.IntentDigest {
				r := publicReceiptReply(req, record, historical, ErrStateBlocked)
				r.Receipt, r.Phases, r.PresentationReceipt = nil, nil, record
				return r
			}
			return registrationComposedReply(req, parent, observed, historical, err)
		}
		if decodeErr == nil && p.CreateOrigin != nil && p.CreateOrigin.CreateOperationID == req.OperationID {
			parent, observed, readErr := e.readCreatePresentation(ctx, req.SourceDir, req.OperationID, createPresentationSelection{StageID: record.OperationID})
			if readErr != nil || observed == nil || observed.IntentDigest != record.IntentDigest {
				if readErr == nil {
					readErr = ErrStateBlocked
				}
				r := publicReceiptReply(req, record, historical, readErr)
				// Preserve only the confirmed stage when the combined scope cannot
				// be observed; never substitute a child for its create receipt.
				r.Receipt, r.Phases, r.PresentationReceipt = nil, nil, record
				return r
			}
			record = observed
			r := createReceiptReply(req, parent, historical, "")
			phases := parent.Phases
			phases.Presentation = record.Phases.Presentation
			r.Phases, r.PresentationReceipt = &phases, record
			stage := publicReceiptReply(req, record, historical, err)
			r.AttemptID = stage.AttemptID
			if stage.Disposition != "succeeded" {
				r.Disposition, r.Error = stage.Disposition, stage.Error
			}
			return r
		}
	}
	return publicReceiptReply(req, record, historical, err)
}
