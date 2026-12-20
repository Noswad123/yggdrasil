package worktreeui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"yggdrasil/internal/worktree"
)

// PrepareEffect allocates identities and marshals closed typed params outside Update.
// Apply always delegates to SavedPlanRequest, including its original intent evidence.
// Create/remove allocate absent parent IDs; recovery retains the original parent
// and allocates a fresh attempt for each preview. Preview callers must propagate
// Request.OperationID, AttemptID and (for recovery) RequestID to Completion.Effect;
// the owned worker does this before publishing the response.
func PrepareEffect(e Effect) (worktree.Request, error) {
	if preferencesEffect(e.Kind) {
		return worktree.Request{}, errors.New("preferences use the optional Go service, not lifecycle requests")
	}
	id, err := worktree.NewOperationID()
	if err != nil {
		return worktree.Request{}, err
	}
	if e.Kind == ApplyPlan {
		if e.Plan == nil || (e.Plan.Action != "create" && e.Plan.Action != "remove" && !recoveryAction(e.Plan.Action)) {
			return worktree.Request{}, errors.New("no supported frozen plan")
		}
		data, err := json.Marshal(e.Plan)
		if err != nil {
			return worktree.Request{}, err
		}
		plan, err := worktree.DecodeSavedPlan(bytes.NewReader(data))
		if err != nil {
			return worktree.Request{}, err
		}
		r, err := worktree.SavedPlanRequest(plan, plan.OperationID, id)
		if err == nil && recoveryAction(plan.Action) && (!allowedRecovery(r) || r.SourceDir != e.SourceDir || r.OperationID != e.OperationID || r.AttemptID != e.AttemptID) {
			return worktree.Request{}, errors.New("unsupported or unbound recovery plan")
		}
		return r, err
	}
	r := worktree.Request{Version: worktree.Version, RequestID: id, SourceDir: e.SourceDir}
	var params any
	switch e.Kind {
	case LoadCapabilities:
		r.Action = "capabilities"
		params = struct{}{}
	case LoadPage:
		r.Action = "list"
		params = worktree.ListParams{Limit: e.Limit, Cursor: e.Cursor}
	case ReadOpen:
		r.Action = "open"
		params = e.Open
	case ReadInspect:
		r.Action = "operation.inspect"
		params = worktree.InspectParams{OperationID: e.OperationID}
	case PreviewCreate:
		r.Action = "create"
		params = e.Create
	case PreviewRemove:
		r.Action = "remove"
		params = e.Remove
	case PreviewAttachmentRetry:
		r.Action = "operation.retry"
		params = e.Retry
	case PreviewObserveReconcile:
		r.Action = "operation.reconcile"
		params = e.Reconcile
	default:
		return worktree.Request{}, errors.New("unsupported UI effect")
	}
	if e.Kind == PreviewCreate || e.Kind == PreviewRemove {
		r.OperationID = e.OperationID
		if r.OperationID == "" {
			r.OperationID, err = worktree.NewOperationID()
			if err != nil {
				return worktree.Request{}, err
			}
		}
	}
	if recoveryPreview(e.Kind) {
		r.OperationID = e.OperationID
		// A new preview is a new attempt. Apply and exact replay use the saved
		// evidence instead and never come through this allocation path.
		for r.AttemptID == "" || r.AttemptID == r.OperationID {
			r.AttemptID, err = worktree.NewOperationID()
			if err != nil {
				return worktree.Request{}, err
			}
		}
	}
	r.Params, err = json.Marshal(params)
	if err == nil && recoveryPreview(e.Kind) && !allowedRecovery(r) {
		return worktree.Request{}, errors.New("unsupported recovery choices or parent identity")
	}
	return r, err
}

func boundedResponseJSON(r worktree.Response) string {
	b, err := json.Marshal(r)
	if err != nil || len(b) > worktree.MaxResponseBytes {
		return ""
	}
	return string(b)
}

func validateRecoveryApplyResponse(req worktree.Request, r worktree.Response) error {
	conflict := errors.New("recovery Apply response correlation failed; native response retained; admitted outcome is unconfirmed")
	if r.Contract != worktree.Contract || r.Version != worktree.Version || r.RequestID != req.RequestID || r.OperationID != nil && *r.OperationID != req.OperationID || r.AttemptID != nil && *r.AttemptID != req.AttemptID {
		return conflict
	}
	switch r.Disposition {
	case "succeeded", "partial", "unknown":
		if r.OperationID == nil || r.AttemptID == nil {
			return conflict
		}
	case "refused":
		// Pre-admission refusals may omit identities, but cannot contradict them.
	default:
		return conflict
	}
	if r.Receipt != nil {
		id := req.OperationID
		if req.Action == "operation.retry" {
			id = req.AttemptID
		}
		if r.Receipt.OperationID != id {
			return conflict
		}
	}
	return nil
}

// worker has one job slot and one result slot. The controller admits only while idle.
// Publication precedes Wake, including when a driver already has a full input queue.
func worker(ctx context.Context, backend Backend, driver Driver, jobs <-chan Effect, results chan<- Completion, done chan<- struct{}) {
	defer close(done)
	for e := range jobs {
		if preferencesEffect(e.Kind) {
			results <- executePreferences(ctx, backend, e)
			driver.Wake()
			continue
		}
		r, err := PrepareEffect(e)
		if err == nil && (e.Kind == PreviewCreate || e.Kind == PreviewRemove || recoveryPreview(e.Kind)) {
			e.OperationID = r.OperationID
			e.AttemptID = r.AttemptID
			if recoveryPreview(e.Kind) {
				e.RequestID = r.RequestID
			}
		}
		c := Completion{Effect: e, Err: err}
		if err == nil {
			c.Response = backend.Handle(ctx, r)
			if r.Apply && recoveryAction(r.Action) {
				c.Err = validateRecoveryApplyResponse(r, c.Response)
			}
		}
		results <- c
		driver.Wake()
	}
}
