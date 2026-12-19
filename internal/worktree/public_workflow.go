package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"runtime"
	"sort"
	"time"
	"unicode/utf8"
)

// Exactly one review variant is permitted. Nested storage plans never contain
// public evidence: their original digest and storage schema remain unchanged.
type publicPlanEvidence struct {
	Version        int                         `json:"version"`
	AttemptID      string                      `json:"attempt_id,omitempty"`
	InternalDigest string                      `json:"internal_digest,omitempty"`
	Create         *CreateParams               `json:"create,omitempty"`
	Remove         *protectedRemovalReview     `json:"remove,omitempty"`
	Open           *OpenParams                 `json:"open,omitempty"`
	Retry          *RetryParams                `json:"retry,omitempty"`
	Reconcile      *ReconcileParams            `json:"reconcile,omitempty"`
	Attachment     *attachmentRetryReview      `json:"attachment,omitempty"`
	Hosted         *hostedOpenReview           `json:"hosted,omitempty"`
	Observation    *reconciliationPreview      `json:"observation,omitempty"`
	HostRecovery   *hostRecoveryReview         `json:"host_recovery,omitempty"`
	Registration   *existingRegistrationReview `json:"registration,omitempty"`
}

// Re-encoding requires every non-optional field at every typed level, including
// false booleans and zero counts. strictJSON additionally rejects aliases,
// duplicates, nulls, unknown fields, excessive nesting and malformed strings.
func completePublicJSON(data []byte, out any) error {
	if err := strictJSON(data, out); err != nil {
		return err
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return err
	}
	var original, canonical any
	if json.Unmarshal(data, &original) != nil || json.Unmarshal(encoded, &canonical) != nil || !reflect.DeepEqual(original, canonical) {
		return ErrOperationConflict
	}
	return nil
}

func decodePublicEvidence(plan Plan) (publicPlanEvidence, error) {
	var v publicPlanEvidence
	if len(plan.Evidence) == 0 || len(plan.Evidence) > MaxRequestBytes || completePublicJSON(plan.Evidence, &v) != nil || v.Version != Version {
		return v, ErrOperationConflict
	}
	want := publicPlanEvidence{Version: Version}
	var internal *Plan
	var intent *OriginalIntent
	switch plan.Action {
	case "create":
		if v.Create == nil || v.Create.Presentation != nil && !validCreatePresentationChoices(v.Create.Presentation) || !reconciliationHash(v.InternalDigest) {
			return v, ErrOperationConflict
		}
		want.Create, want.InternalDigest = v.Create, v.InternalDigest
	case "remove":
		if v.Remove == nil {
			return v, ErrOperationConflict
		}
		want.Remove, internal = v.Remove, &v.Remove.Plan
		intent = &v.Remove.Intent
	case "open":
		if v.Open == nil || v.Open.Presentation == nil || (v.Hosted == nil) == (v.Registration == nil) {
			return v, ErrOperationConflict
		}
		want.Open = v.Open
		if v.Registration != nil {
			want.Registration, internal, intent = v.Registration, &v.Registration.Plan, &v.Registration.Intent
			p, err := decodeExistingRegistrationParams(*intent)
			if err != nil || !reflect.DeepEqual(p.OriginalOpen, *v.Open) {
				return v, ErrOperationConflict
			}
		} else {
			want.Hosted, internal, intent = v.Hosted, &v.Hosted.Plan, &v.Hosted.Intent
		}
	case "operation.retry":
		if v.Retry == nil || !uuidPattern.MatchString(v.AttemptID) || v.AttemptID == plan.OperationID {
			return v, ErrOperationConflict
		}
		want.Retry, want.AttemptID = v.Retry, v.AttemptID
		switch v.Retry.Stage {
		case "attachment":
			if v.Attachment == nil {
				return v, ErrOperationConflict
			}
			want.Attachment, internal = v.Attachment, &v.Attachment.Plan
			intent = &v.Attachment.Intent
		case "host":
			if v.Hosted == nil {
				return v, ErrOperationConflict
			}
			want.Hosted, internal = v.Hosted, &v.Hosted.Plan
			intent = &v.Hosted.Intent
		default:
			return v, ErrOperationConflict
		}
	case "operation.reconcile":
		if v.Reconcile == nil || !uuidPattern.MatchString(v.AttemptID) || v.AttemptID == plan.OperationID {
			return v, ErrOperationConflict
		}
		want.Reconcile, want.AttemptID = v.Reconcile, v.AttemptID
		switch v.Reconcile.Mode {
		case "observe":
			if v.Observation == nil {
				return v, ErrOperationConflict
			}
			want.Observation = v.Observation
			if hash, err := reconciliationIntent(v.Observation.Review); err != nil || hash != v.Observation.IntentDigest {
				return v, ErrOperationConflict
			}
		case "host":
			if v.HostRecovery == nil {
				return v, ErrOperationConflict
			}
			want.HostRecovery = v.HostRecovery
			if _, err := hostRecoveryIntent(*v.HostRecovery); err != nil {
				return v, ErrOperationConflict
			}
		default:
			return v, ErrOperationConflict
		}
	default:
		return v, ErrOperationConflict
	}
	if !reflect.DeepEqual(want, v) || internal != nil && (len(internal.Evidence) != 0 || internal.Version != Version) {
		return v, ErrOperationConflict
	}
	if internal != nil {
		hash, err := planDigest(*internal)
		if err != nil || hash != internal.Digest {
			return v, ErrPlanChanged
		}
		if intent == nil {
			return v, ErrOperationConflict
		}
		_, intentHash, err := canonicalIntent(*intent)
		if err != nil || intentHash != internal.OriginalIntentDigest {
			return v, ErrOperationConflict
		}
	}
	return v, nil
}

// DecodeSavedPlan accepts exactly a saved preview response or its complete plan.
// Reading a user-selected file does not authorize any filesystem mutation.
func DecodeSavedPlan(reader io.Reader) (Plan, error) {
	data, err := io.ReadAll(io.LimitReader(reader, MaxRequestBytes+1))
	if err != nil || len(data) > MaxRequestBytes {
		return Plan{}, errors.New("saved plan exceeds read budget")
	}
	var fields map[string]json.RawMessage
	// Response's three nullable correlation slots predate saved-plan input.
	// Remove only those top-level nulls, preserving strict validation everywhere
	// else and rejecting duplicate keys before constructing the closed object.
	data, err = savedPlanObject(data)
	if err != nil || strictJSON(data, &fields) != nil {
		return Plan{}, ErrOperationConflict
	}
	var plan Plan
	if fields["contract"] != nil {
		var response Response
		if strictJSON(data, &response) != nil || response.Contract != Contract || response.Version != Version || !validToken(response.RequestID, 128) || response.Disposition != "preview" || response.Error != nil || response.Plan == nil || response.OperationID == nil || *response.OperationID != response.Plan.OperationID || response.OwnerEpoch != nil {
			return plan, ErrOperationConflict
		}
		plan = *response.Plan
		if completePublicJSON(fields["plan"], &plan) != nil {
			return Plan{}, ErrOperationConflict
		}
	} else if completePublicJSON(data, &plan) != nil {
		return plan, ErrOperationConflict
	}
	hash, err := planDigest(plan)
	if err != nil || hash != plan.Digest || plan.Version != Version {
		return Plan{}, ErrPlanChanged
	}
	if _, err := decodePublicEvidence(plan); err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func savedPlanObject(data []byte) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, ErrOperationConflict
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, ErrOperationConflict
	}
	fields := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return nil, ErrOperationConflict
		}
		seen[key] = true
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil {
			return nil, ErrOperationConflict
		}
		fields[key] = raw
	}
	if _, err := decoder.Token(); err != nil {
		return nil, ErrOperationConflict
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrOperationConflict
	}
	if fields["contract"] != nil {
		for _, key := range []string{"operation_id", "attempt_id", "owner_epoch"} {
			if bytes.Equal(bytes.TrimSpace(fields[key]), []byte("null")) {
				delete(fields, key)
			}
		}
	}
	return json.Marshal(fields)
}

// SavedPlanRequest retains original choices (including omitted defaults), never
// reconstructing user intent from the resolved branch, path or current HEAD.
func SavedPlanRequest(plan Plan, operationID, requestID string) (Request, error) {
	v, err := decodePublicEvidence(plan)
	if err != nil || !uuidPattern.MatchString(operationID) || operationID != plan.OperationID {
		return Request{}, ErrOperationConflict
	}
	var params any
	switch plan.Action {
	case "create":
		params = v.Create
	case "remove":
		var p RemoveParams
		if strictJSON(v.Remove.Intent.Params, &p) != nil {
			return Request{}, ErrOperationConflict
		}
		params = p
	case "open":
		params = v.Open
	case "operation.retry":
		params = v.Retry
	case "operation.reconcile":
		params = v.Reconcile
	}
	data, err := json.Marshal(params)
	if err != nil {
		return Request{}, err
	}
	return Request{Version: Version, RequestID: requestID, Action: plan.Action, SourceDir: plan.SourceDir, Params: data,
		OperationID: operationID, AttemptID: v.AttemptID, Apply: true, Plan: &plan,
		Expected: &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}}, nil
}

func (e Engine) publicHostCapabilities(ctx context.Context, c *Capabilities) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	profiles, err := e.hosts.capabilities(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range profiles {
		for _, platform := range p.Platforms {
			if platform == runtime.GOOS && !seen[p.Destination.AdapterID] {
				seen[p.Destination.AdapterID] = true
				c.PresentationAdapters = append(c.PresentationAdapters, p.Destination.AdapterID)
			}
		}
	}
	if len(c.PresentationAdapters) != 0 {
		c.PreviewActions = append(c.PreviewActions, "open")
		c.ApplyActions = append(c.ApplyActions, "open")
	}
	sort.Strings(c.PresentationAdapters)
	return nil
}

func publicPlanReply(req Request, plan Plan, v publicPlanEvidence) Response {
	v.Version = Version
	data, err := json.Marshal(v)
	if err != nil {
		return createStateError(req, ErrOperationConflict)
	}
	plan.Action, plan.OperationID, plan.Evidence = req.Action, req.OperationID, data
	plan.Digest, err = planDigest(plan)
	if err != nil {
		return createStateError(req, err)
	}
	// Every emitted preview must fit when returned as one apply request.
	request, err := SavedPlanRequest(plan, req.OperationID, req.RequestID)
	encoded, encodeErr := json.Marshal(request)
	if err != nil || encodeErr != nil || len(encoded) > MaxRequestBytes {
		return createStateError(req, ErrCapacityExceeded)
	}
	r := success(req)
	r.Disposition, r.Plan = "preview", &plan
	id := req.OperationID
	r.OperationID = &id
	if req.AttemptID != "" {
		attempt := req.AttemptID
		r.AttemptID = &attempt
	}
	r.Phases = &Phases{Phase{"not_attempted"}, Phase{"not_attempted"}, Phase{"not_requested"}, Phase{"not_attempted"}}
	encoded, err = json.Marshal(r)
	if err != nil || len(encoded)+1 > MaxRequestBytes {
		return createStateError(req, ErrCapacityExceeded)
	}
	return r
}

func validatePublicPlan(req Request) (publicPlanEvidence, error) {
	var zero publicPlanEvidence
	if req.Plan == nil || req.Expected == nil {
		return zero, ErrPlanChanged
	}
	p := *req.Plan
	hash, err := planDigest(p)
	if err != nil || hash != p.Digest || p.Version != Version || p.Action != req.Action || p.OperationID != req.OperationID || p.SourceDir != req.SourceDir || req.Expected.RepoID != p.RepoID || req.Expected.InventoryRevision != p.InventoryRevision || req.Expected.PlanDigest != p.Digest {
		return zero, ErrPlanChanged
	}
	v, err := decodePublicEvidence(p)
	if err != nil || v.AttemptID != req.AttemptID {
		return zero, ErrOperationConflict
	}
	saved, err := SavedPlanRequest(p, req.OperationID, req.RequestID)
	if err != nil {
		return zero, err
	}
	var a, b any
	if json.Unmarshal(req.Params, &a) != nil || json.Unmarshal(saved.Params, &b) != nil || !reflect.DeepEqual(a, b) {
		return zero, ErrOperationConflict
	}
	return v, nil
}

func (e Engine) publicWorkflow(ctx context.Context, req Request) Response {
	if req.Apply {
		// One caller budget includes original-key lookup, Git, attachment and any
		// initial presentation. Nested coordinators may shorten, never renew it.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
	}
	if !validPathInput(req.SourceDir) || !uuidPattern.MatchString(req.OperationID) {
		return failure(req, "invalid_request", "Reviewed actions require an absolute source and stable operation UUID")
	}
	isAttempt := req.Action == "operation.retry" || req.Action == "operation.reconcile"
	if isAttempt && (!uuidPattern.MatchString(req.AttemptID) || req.AttemptID == req.OperationID) || !isAttempt && req.AttemptID != "" {
		return failure(req, "invalid_request", "Retry/reconcile require a distinct canonical attempt UUID")
	}
	if !req.Apply && (req.Plan != nil || req.Expected != nil) {
		return failure(req, "invalid_request", "Preview accepts no apply guards")
	}
	var err error
	e, err = e.normalizedRoots()
	if err != nil {
		return createStateError(req, err)
	}
	// A known combined create is evidence even through preview. Compare original
	// choices before capability calls, defaults, or new plan admission.
	if req.Action == "create" {
		var p CreateParams
		if strictJSON(req.Params, &p) != nil {
			return failure(req, "invalid_request", "Invalid create choices")
		}
		_, hash, intentErr := e.originalIntent(req, p)
		if intentErr != nil {
			return createStateError(req, intentErr)
		}
		if req.Apply || p.Presentation != nil {
			if record, lookupErr := InspectOperation(ctx, e, req.SourceDir, req.OperationID); lookupErr == nil {
				if record.IntentDigest != hash {
					return createStateError(req, ErrOperationConflict)
				}
				if p.Presentation != nil {
					return e.combinedCreateReply(ctx, req, record, true, "")
				}
				return createReceiptReply(req, record, true, "")
			} else if lookupErr != ErrOperationNotFound {
				return createStateError(req, lookupErr)
			}
		}
	}
	if req.Apply {
		if req.Action == "operation.retry" || req.Action == "open" || req.Action == "operation.reconcile" {
			if response, found, lookupErr := e.publicHistoricalStage(ctx, req); found || lookupErr != nil {
				if lookupErr != nil {
					return createStateError(req, lookupErr)
				}
				return response
			}
		}
		// Original removal intent, not fresh defaults or supplied guard bytes,
		// determines historical identity. Replays never resume stages.
		if req.Action == "remove" {
			var p RemoveParams
			if strictJSON(req.Params, &p) != nil {
				return failure(req, "invalid_request", "Invalid removal choices")
			}
			_, hash, intentErr := e.originalIntent(req, p)
			if intentErr != nil {
				return createStateError(req, intentErr)
			}
			if record, lookupErr := InspectOperation(ctx, e, req.SourceDir, req.OperationID); lookupErr == nil {
				if record.IntentDigest != hash || record.Removal == nil {
					return createStateError(req, ErrOperationConflict)
				}
				r := publicReceiptReply(req, &record, true, nil)
				if record.Removal.SettledCreateDigest != "" {
					origin, originErr := e.historicalRecoveryOrigin(ctx, req.SourceDir, record)
					if originErr != nil {
						return publicReceiptReply(req, &record, true, originErr)
					}
					r.RecoveryOriginReceipt = &origin
				}
				return r
			} else if lookupErr != ErrOperationNotFound {
				return createStateError(req, lookupErr)
			}
			// An absent child must not turn a broken retained recovery join into
			// fresh admission. Refuse corrupt evidence before writing even the
			// temporary coordination lock. This is not current-target authority.
			ns, nsErr := ObserveNamespace(ctx, e, req.SourceDir)
			if nsErr != nil && nsErr != ErrNamespaceAbsent {
				return createStateError(req, nsErr)
			}
			if nsErr == nil {
				if _, _, _, _, joinErr := readRegistryScope(ns); joinErr != nil {
					return createStateError(req, joinErr)
				}
			}
		}
		v, err := validatePublicPlan(req)
		if err != nil {
			return createStateError(req, err)
		}
		return e.applyPublicWorkflow(ctx, req, v)
	}
	if req.Action == "open" {
		if response, found, lookupErr := e.publicHistoricalStage(ctx, req); found || lookupErr != nil {
			if lookupErr != nil {
				return createStateError(req, lookupErr)
			}
			return response
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	source, err := Discover(ctx, req.SourceDir)
	if err != nil {
		return createStateError(req, err)
	}
	if source.Repository.SourceDir != req.SourceDir {
		return failure(req, "invalid_request", "Reviewed previews require the canonical checkout root as source_dir")
	}
	v := publicPlanEvidence{AttemptID: req.AttemptID}
	var plan Plan
	switch req.Action {
	case "create":
		var p CreateParams
		if strictJSON(req.Params, &p) != nil {
			return failure(req, "invalid_request", "Invalid create choices")
		}
		if p.Presentation != nil && (e.hosts == nil || len(e.hosts.entries) == 0) {
			return failure(req, "action_unavailable", "No presentation adapters are configured")
		}
		if err := e.preflightCreatePresentation(ctx, p.Presentation); err != nil {
			return createStateError(req, err)
		}
		snapshot, err := e.registryView(ctx, source)
		if err != nil {
			return createStateError(req, err)
		}
		r := e.createPreview(ctx, req, snapshot, p)
		if r.Error != nil || r.Plan == nil {
			return r
		}
		plan, v.Create, v.InternalDigest = *r.Plan, &p, r.Plan.Digest
	case "remove":
		var p RemoveParams
		if strictJSON(req.Params, &p) != nil {
			return failure(req, "invalid_request", "Invalid removal choices")
		}
		review, reviewErr := e.reviewRemoval(ctx, req.SourceDir, req.OperationID, p, e.hosts)
		if reviewErr != nil {
			return createStateError(req, reviewErr)
		}
		plan, v.Remove = review.Plan, &review
	case "open":
		var p OpenParams
		if strictJSON(req.Params, &p) != nil || p.Presentation == nil {
			return failure(req, "invalid_request", "Hosted open requires explicit presentation choices")
		}
		if e.hosts == nil || len(e.hosts.entries) == 0 {
			return failure(req, "action_unavailable", "No presentation adapters are configured")
		}
		s, err := e.registryView(ctx, source)
		if err != nil {
			return createStateError(req, err)
		}
		checkout, code := selectCheckout(s, p.CheckoutID, p.Path, p.Branch)
		if code != "" {
			return createStateError(req, ErrOperationConflict)
		}
		if checkout.CheckoutID == nil {
			if !validCreatePresentationChoices(p.Presentation) {
				return createStateError(req, ErrOperationConflict)
			}
			if err := e.preflightCreatePresentation(ctx, p.Presentation); err != nil {
				return createStateError(req, err)
			}
			review, err := e.reviewExistingRegistration(ctx, req, p)
			if err != nil {
				return registrationStateError(req, err)
			}
			plan, v.Open, v.Registration = review.Plan, &p, &review
			break
		}
		if p.Path != "" && p.Path != checkout.Path {
			return failure(req, "invalid_request", "Hosted open requires a canonical checkout path")
		}
		presentation := p.Presentation
		destination := hostDestination{presentation.AdapterID, presentation.EndpointID, presentation.HostInstance}
		if presentation.Mode != "create" && presentation.Mode != "reuse" || presentation.Mode == "create" && presentation.ReuseSourceOperationID != "" || presentation.Mode == "reuse" && !uuidPattern.MatchString(presentation.ReuseSourceOperationID) || presentation.ReadyRetryOperationID != "" && !uuidPattern.MatchString(presentation.ReadyRetryOperationID) {
			return failure(req, "invalid_request", "Invalid explicit presentation mode or lineage")
		}
		review, reviewErr := e.reviewHostedSelectionWithPublic(ctx, req.SourceDir, req.OperationID, *checkout.CheckoutID, destination, e.hosts, hostedOpenSelection{Mode: presentation.Mode, SourceHostedOperationID: presentation.ReuseSourceOperationID, ReadyRetryOperationID: presentation.ReadyRetryOperationID}, &publicHostedIntent{Action: req.Action, Params: p})
		if reviewErr != nil {
			return createStateError(req, reviewErr)
		}
		plan, v.Open, v.Hosted = review.Plan, &p, &review
	case "operation.retry":
		var p RetryParams
		if strictJSON(req.Params, &p) != nil {
			return failure(req, "invalid_request", "Invalid retry params")
		}
		v.Retry = &p
		switch p.Stage {
		case "attachment":
			review, reviewErr := e.previewAttachmentRetry(ctx, req.SourceDir, req.OperationID, req.AttemptID)
			if reviewErr != nil {
				return createStateError(req, reviewErr)
			}
			plan, v.Attachment = review.Plan, &review
		case "host":
			review, reviewErr := e.reviewPublicHostRetry(ctx, req)
			if reviewErr != nil {
				if e.hosts == nil || len(e.hosts.entries) == 0 {
					return failure(req, "action_unavailable", "No presentation adapters are configured")
				}
				return createStateError(req, reviewErr)
			}
			plan, v.Hosted = review.Plan, &review
		default:
			return failure(req, "action_unavailable", "Only attachment and host retry stages are supported")
		}
	case "operation.reconcile":
		var p ReconcileParams
		if strictJSON(req.Params, &p) != nil {
			return failure(req, "invalid_request", "Invalid reconciliation params")
		}
		v.Reconcile = &p
		switch p.Mode {
		case "observe":
			review, reviewErr := e.previewPublicReconciliation(ctx, req)
			if reviewErr != nil {
				return createStateError(req, reviewErr)
			}
			v.Observation = &review
			plan = Plan{Version: Version, RepoID: review.Review.RepoID, SourceDir: req.SourceDir, OriginalIntentDigest: review.Review.OriginalIntentDigest, InventoryRevision: review.Review.Observation.InventoryDigest, Warnings: []string{"Observation records evidence only; it never resumes Git or attachment"}}
		case "host":
			if e.hosts == nil || len(e.hosts.entries) == 0 {
				return failure(req, "action_unavailable", "No presentation adapters are configured")
			}
			targetID, _, targetErr := e.publicHostTarget(ctx, req)
			if targetErr != nil || targetID == "" {
				if targetErr == nil {
					targetErr = ErrOperationConflict
				}
				return createStateError(req, targetErr)
			}
			review, reviewErr := e.reviewHostedRecovery(ctx, req.SourceDir, targetID, req.AttemptID)
			if reviewErr != nil {
				return createStateError(req, reviewErr)
			}
			v.HostRecovery = &review
			plan = Plan{Version: Version, RepoID: review.RepoID, SourceDir: req.SourceDir, OriginalIntentDigest: review.OriginalIntentDigest, InventoryRevision: review.ScopeDigest, Warnings: []string{"Host reconciliation inspects only; it never presents"}}
		default:
			return failure(req, "action_unavailable", "Only observe and host reconciliation modes are supported")
		}
	}
	return publicPlanReply(req, plan, v)
}

// This is intentionally a read-only scope path, not a synthetic Owner. The
// reconciliation digest is the same full scope fence used by retry admission.
func (e Engine) previewAttachmentRetry(ctx context.Context, source, parentID, attemptID string) (attachmentRetryReview, error) {
	var zero attachmentRetryReview
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return zero, err
	}
	raw, err := Discover(ctx, source)
	if err != nil || raw.Repository.ID != ns.RepoID || raw.Repository.CommonDir != ns.CommonDir {
		return zero, ErrStateBlocked
	}
	scope, err := readReconciliationScope(ns, raw.Repository, parentID)
	if err != nil {
		return zero, err
	}
	registry, _, records, _, err := readRegistryScope(ns)
	if err != nil {
		return zero, err
	}
	for _, record := range records {
		if record.OperationID == attemptID {
			p, err := decodeAttachmentRetryParams(record.Intent)
			if err != nil || p.ParentOperationID != parentID || record.Intent.DataRoot != e.DataRoot || record.Intent.StateRoot != e.StateRoot {
				return zero, ErrOperationConflict
			}
			return attachmentRetryReview{Intent: record.Intent, Plan: record.Plan}, nil
		}
	}
	parent := scope.record
	if !attachmentRetryParentEligible(parent) || parent.Intent.DataRoot != e.DataRoot || parent.Intent.StateRoot != e.StateRoot {
		return zero, ErrOperationConflict
	}
	if err := attachmentRetryHistory(records, parentID); err != nil {
		return zero, err
	}
	if err := checkGitHookAvailability(raw.Repository); err != nil {
		return zero, err
	}
	found := false
	for _, entry := range registry.Entries {
		if entry.ID == parent.CheckoutID && entry.OperationID == parentID {
			if err := qualifyRetryTarget(ctx, raw.Repository, entry); err != nil {
				return zero, err
			}
			found = true
		}
	}
	if !found {
		return zero, ErrOperationConflict
	}
	current, err := readReconciliationScope(ns, raw.Repository, parentID)
	final, finalErr := ObserveNamespace(ctx, e, source)
	if err != nil || finalErr != nil || final != ns || current.digest != scope.digest || !sameStateFile(current.file, scope.file) || ctx.Err() != nil {
		return zero, ErrStaleReceipt
	}
	return newAttachmentRetryReview(parent, scope.file, scope.digest, attemptID)
}

func publicReceiptReply(req Request, record *Receipt, historical bool, err error) Response {
	if record == nil {
		return createStateError(req, err)
	}
	r := success(req)
	r.Receipt, r.Historical, r.Phases = record, historical, &record.Phases
	id, epoch := req.OperationID, record.OwnerEpoch
	r.OperationID, r.OwnerEpoch = &id, &epoch
	if req.AttemptID != "" {
		attempt := req.AttemptID
		r.AttemptID = &attempt
	}
	if err != nil || record.Status == "applying" || record.Status == "uncertain" {
		r.Disposition = "unknown"
		r.Error = &Error{"outcome_unknown", "Last durable evidence retained; no automatic resume or cleanup"}
	} else if record.Status != "complete" || record.ErrorCode != "" || record.Phases.Attachment.State == "failed" || record.Phases.Presentation.State == "failed" || record.Phases.Git.State == "failed" {
		r.Disposition = "partial"
		code := record.ErrorCode
		if code == "" {
			code = "operation_incomplete"
		}
		r.Error = &Error{code, "Recorded stage is incomplete; explicit reviewed recovery is required"}
	}
	return r
}

func (e Engine) applyPublicWorkflow(ctx context.Context, req Request, v publicPlanEvidence) (reply Response) {
	switch req.Action {
	case "create":
		plan := *req.Plan
		plan.Evidence = nil
		var err error
		plan.Digest, err = planDigest(plan)
		if err != nil || plan.Digest != v.InternalDigest {
			return createStateError(req, ErrPlanChanged)
		}
		req.Plan = &plan
		req.Expected = &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}
		// createReviewed has returned, including all owner/store cleanup defers.
		return e.continueCreatePresentation(ctx, req, e.createReviewed(ctx, req))
	case "remove":
		if err := publicInternalPlanMatches(req, v.Remove.Plan); err != nil {
			return createStateError(req, err)
		}
		intent, hash, err := canonicalIntent(v.Remove.Intent)
		var params RemoveParams
		paramsErr := strictJSON(v.Remove.Intent.Params, &params)
		_, wantHash, wantErr := e.originalIntent(req, params)
		if err != nil || paramsErr != nil || wantErr != nil || hash != wantHash || intent.SourceDir != req.SourceDir || intent.DataRoot != e.DataRoot || intent.StateRoot != e.StateRoot {
			return createStateError(req, ErrOperationConflict)
		}
		result, err := e.applyRemoval(ctx, *v.Remove, e.hosts)
		r := publicReceiptReply(req, result.Receipt, result.Historical, err)
		r.RecoveryOriginReceipt = result.OriginReceipt
		return r
	case "open":
		if v.Registration != nil {
			if publicInternalPlanMatches(req, v.Registration.Plan) != nil || !e.publicIntentRoots(req, v.Registration.Intent) {
				return createStateError(req, ErrOperationConflict)
			}
			result, err := e.applyExistingRegistration(ctx, *v.Registration)
			if result.Receipt == nil {
				return registrationStateError(req, err)
			}
			if err == nil && !result.Historical && existingRegistrationReady(*result.Receipt) {
				return e.continueRegistrationPresentation(ctx, req, *result.Receipt)
			}
			return e.registrationOpenReply(ctx, req, *result.Receipt, result.Historical, err)
		}
		if e.hosts == nil || len(e.hosts.entries) == 0 {
			return failure(req, "action_unavailable", "No presentation adapters are configured")
		}
		if err := publicInternalPlanMatches(req, v.Hosted.Plan); err != nil || !publicHostedChoicesMatch(*v.Open, *v.Hosted) || !e.publicIntentRoots(req, v.Hosted.Intent) {
			return createStateError(req, ErrOperationConflict)
		}
		result, err := e.applyHostedOpen(ctx, *v.Hosted, e.hosts)
		return publicReceiptReply(req, result.Receipt, result.Historical, err)
	case "operation.retry":
		if v.Retry.Stage == "host" {
			if e.hosts == nil || len(e.hosts.entries) == 0 {
				return failure(req, "action_unavailable", "No presentation adapters are configured")
			}
			p, err := decodeHostedOpenParams(v.Hosted.Intent)
			if err != nil || !publicCreateHostRetryMatches(p, req) || v.Hosted.Plan.OperationID != req.AttemptID || publicInternalPlanMatches(req, v.Hosted.Plan) != nil || !e.publicIntentRoots(req, v.Hosted.Intent) {
				return createStateError(req, ErrOperationConflict)
			}
			result, err := e.applyHostedOpen(ctx, *v.Hosted, e.hosts)
			return e.publicHostStageReply(ctx, req, result.Receipt, result.Historical, err)
		}
		p, err := decodeAttachmentRetryParams(v.Attachment.Intent)
		if err != nil || p.ParentOperationID != req.OperationID || v.Attachment.Plan.OperationID != req.AttemptID || publicInternalPlanMatches(req, v.Attachment.Plan) != nil || !e.publicIntentRoots(req, v.Attachment.Intent) {
			return createStateError(req, ErrOperationConflict)
		}
	case "operation.reconcile":
		if v.Reconcile.Mode == "host" {
			if e.hosts == nil || len(e.hosts.entries) == 0 {
				return failure(req, "action_unavailable", "No presentation adapters are configured")
			}
			review := *v.HostRecovery
			targetID, _, targetErr := e.publicHostTarget(ctx, req)
			if targetErr != nil || review.OperationID != targetID || review.AttemptID != req.AttemptID || review.RepoID != req.Plan.RepoID || review.ScopeDigest != req.Plan.InventoryRevision || review.OriginalIntentDigest != req.Plan.OriginalIntentDigest {
				return createStateError(req, ErrOperationConflict)
			}
			result, err := e.applyHostedRecovery(ctx, req.SourceDir, review, e.hosts)
			return e.publicHostStageReply(ctx, req, result.Receipt, result.Historical, err)
		}
		review := v.Observation.Review
		if review.OperationID != req.OperationID || review.AttemptID != req.AttemptID || review.RepoID != req.Plan.RepoID || review.Observation.InventoryDigest != req.Plan.InventoryRevision || review.OriginalIntentDigest != req.Plan.OriginalIntentDigest {
			return createStateError(req, ErrOperationConflict)
		}
	}
	owner, err := AcquireOwner(ctx, e, req.SourceDir, false)
	if err != nil {
		return createStateError(req, err)
	}
	defer func() {
		if owner.Close() != nil {
			if reply.Receipt != nil {
				reply.Disposition = "unknown"
				reply.Error = &Error{"state_blocked", "Ownership release is unconfirmed; last durable evidence retained"}
			} else {
				reply = createStateError(req, ErrStateBlocked)
			}
		}
	}()
	ledger := NewLedger(owner)
	if req.Action == "operation.retry" {
		result, err := ledger.applyAttachmentRetry(ctx, *v.Attachment)
		return publicReceiptReply(req, result.Receipt, result.Historical, err)
	}
	var lastConfirmed Receipt
	err = owner.withOwner(func() error {
		var loadErr error
		lastConfirmed, _, loadErr = ledger.load(req.OperationID)
		return loadErr
	})
	if err != nil {
		return createStateError(req, err)
	}
	result, err := ledger.applyReconciliation(ctx, *v.Observation)
	if err != nil {
		return publicReceiptReply(req, &lastConfirmed, false, err)
	}
	var record Receipt
	err = owner.withOwner(func() error {
		var loadErr error
		record, _, loadErr = ledger.load(req.OperationID)
		return loadErr
	})
	if err != nil {
		return publicReceiptReply(req, &lastConfirmed, result.Historical, err)
	}
	reply = publicReceiptReply(req, &record, result.Historical, nil)
	// Recording an observation succeeds without rewriting an unknown Git phase.
	reply.Disposition, reply.Error = "succeeded", nil
	return reply
}

func publicInternalPlanMatches(req Request, internal Plan) error {
	operationID := req.OperationID
	if req.Action == "operation.retry" {
		operationID = req.AttemptID
	}
	if internal.OperationID != operationID {
		return ErrOperationConflict
	}
	public := *req.Plan
	public.Evidence = nil
	public.Action, public.OperationID, public.Digest = internal.Action, internal.OperationID, internal.Digest
	if !reflect.DeepEqual(public, internal) {
		return ErrPlanChanged
	}
	return nil
}

func (e Engine) publicIntentRoots(req Request, intent OriginalIntent) bool {
	return intent.SourceDir == req.SourceDir && intent.DataRoot == e.DataRoot && intent.StateRoot == e.StateRoot
}

func (e Engine) publicHistoricalStage(ctx context.Context, req Request) (Response, bool, error) {
	id := req.OperationID
	if req.Action == "operation.retry" {
		id = req.AttemptID
	}
	if req.Action == "operation.reconcile" {
		var p ReconcileParams
		if strictJSON(req.Params, &p) != nil {
			return Response{}, false, ErrOperationConflict
		}
		if p.Mode == "host" {
			target, _, err := e.publicHostTarget(ctx, req)
			if err != nil {
				return Response{}, false, err
			}
			if target == "" {
				return Response{}, false, nil
			}
			id = target
		}
	}
	record, err := InspectOperation(ctx, e, req.SourceDir, id)
	if err == ErrOperationNotFound {
		return Response{}, false, nil
	}
	if err != nil {
		return Response{}, false, err
	}
	if !e.publicIntentRoots(req, record.Intent) {
		return Response{}, false, ErrOperationConflict
	}
	switch req.Action {
	case "open":
		var p OpenParams
		if record.Intent.Action == registerExistingAction {
			original, decodeErr := decodeExistingRegistrationParams(record.Intent)
			if strictJSON(req.Params, &p) != nil || decodeErr != nil || !reflect.DeepEqual(p, original.OriginalOpen) {
				return Response{}, false, ErrOperationConflict
			}
			return e.registrationOpenReply(ctx, req, record, true, nil), true, nil
		}
		if strictJSON(req.Params, &p) != nil || !publicHostedChoicesMatch(p, hostedOpenReview{Intent: record.Intent, Plan: record.Plan}) {
			return Response{}, false, ErrOperationConflict
		}
	case "operation.retry":
		var p RetryParams
		if strictJSON(req.Params, &p) != nil {
			return Response{}, false, ErrOperationConflict
		}
		switch p.Stage {
		case "attachment":
			internal, err := decodeAttachmentRetryParams(record.Intent)
			if err != nil || internal.ParentOperationID != req.OperationID {
				return Response{}, false, ErrOperationConflict
			}
		case "host":
			internal, err := decodeHostedOpenParams(record.Intent)
			if err != nil || !publicCreateHostRetryMatches(internal, req) {
				return Response{}, false, ErrOperationConflict
			}
		default:
			return Response{}, false, ErrOperationConflict
		}
	case "operation.reconcile":
		var p ReconcileParams
		if strictJSON(req.Params, &p) != nil {
			return Response{}, false, ErrOperationConflict
		}
		if p.Mode == "observe" {
			if record.LatestReconciliation == nil || record.LatestReconciliation.Review.AttemptID != req.AttemptID {
				return Response{}, false, nil
			}
			v, err := validatePublicPlan(req)
			if err != nil || v.Observation == nil || v.Observation.IntentDigest != record.LatestReconciliation.IntentDigest || !reflect.DeepEqual(v.Observation.Review, record.LatestReconciliation.Review) {
				return Response{}, false, ErrOperationConflict
			}
			r := publicReceiptReply(req, &record, true, nil)
			r.Disposition, r.Error = "succeeded", nil
			return r, true, nil
		}
		if p.Mode != "host" || record.HostedOpen == nil || record.HostedOpen.Reconciliation == nil || record.HostedOpen.Reconciliation.Review.AttemptID != req.AttemptID {
			return Response{}, false, nil
		}
		v, err := validatePublicPlan(req)
		if err != nil || v.HostRecovery == nil || !reflect.DeepEqual(*v.HostRecovery, record.HostedOpen.Reconciliation.Review) {
			return Response{}, false, ErrOperationConflict
		}
	}
	return e.publicHostStageReply(ctx, req, &record, true, nil), true, nil
}

func (e Engine) previewPublicReconciliation(ctx context.Context, req Request) (reconciliationPreview, error) {
	record, err := InspectOperation(ctx, e, req.SourceDir, req.OperationID)
	if err != nil {
		return reconciliationPreview{}, err
	}
	if !e.publicIntentRoots(req, record.Intent) {
		return reconciliationPreview{}, ErrOperationConflict
	}
	if latest := record.LatestReconciliation; latest != nil && latest.Review.AttemptID == req.AttemptID {
		return reconciliationPreview{Review: latest.Review, IntentDigest: latest.IntentDigest}, nil
	}
	return previewReconciliation(ctx, e, req.SourceDir, req.OperationID, req.AttemptID)
}
