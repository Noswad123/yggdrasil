package worktreeui

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"

	"yggdrasil/internal/worktree"
)

type RecoveryChoice string

const (
	Observe         RecoveryChoice = "observe"
	RetryAttachment RecoveryChoice = "retry_attachment"
)

// RecoveryDraft is bound to its own source, not the inventory browser's source.
// Manual inspection is read-only evidence, never authority to apply a repair.
type RecoveryDraft struct {
	SourceDir   string
	OperationID string
	Choice      RecoveryChoice
}

type RecoveryBaseline struct {
	SourceDir      string
	OperationID    string
	FromInspection bool
	Response       worktree.Response
}

// StageOutcome accounts for an admitted request even without a receipt or a
// correlated native response. Err is a preparation/transport/correlation error,
// not a phase.
// Native phases remain exclusively in Response and are never merged with parent.
type StageOutcome struct {
	SourceDir   string
	OperationID string
	AttemptID   string
	Action      string
	Response    worktree.Response
	Err         string
}

var recoveryUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func recoveryPreview(k EffectKind) bool {
	return k == PreviewAttachmentRetry || k == PreviewObserveReconcile
}

func recoveryAction(action string) bool {
	return action == "operation.retry" || action == "operation.reconcile"
}

// Whitelist the original typed choices at both preview validation and apply
// preparation. Generic retry/reconcile support would expose forbidden host scope.
func allowedRecovery(req worktree.Request) bool {
	if !recoveryUUID.MatchString(req.OperationID) || !recoveryUUID.MatchString(req.AttemptID) || req.OperationID == req.AttemptID {
		return false
	}
	switch req.Action {
	case "operation.retry":
		var p worktree.RetryParams
		return json.Unmarshal(req.Params, &p) == nil && p == (worktree.RetryParams{Stage: "attachment"})
	case "operation.reconcile":
		var p worktree.ReconcileParams
		return json.Unmarshal(req.Params, &p) == nil && p == (worktree.ReconcileParams{Mode: "observe"})
	}
	return false
}

func (m *Model) clearRecoveryEvidence() {
	// Only these observations belong to the editable draft. Admitted outcomes
	// retain their own identities even after the user chooses another parent.
	m.RecoveryBaseline, m.Inspection = nil, nil
	m.InspectionOperationID, m.InspectionSourceDir = "", ""
}

func (m Model) resultOperation() (source, operationID string) {
	if m.LatestMutation != nil {
		return m.LatestMutation.SourceDir, m.LatestMutation.OperationID
	}
	if m.ResultIsRecovery && m.LastStage != nil {
		return m.LastStage.SourceDir, m.LastStage.OperationID
	}
	if m.Operation != nil && m.Operation.OperationID != nil {
		return m.OperationSourceDir, *m.Operation.OperationID
	}
	return "", ""
}

func (m *Model) enterRecovery() {
	draft := RecoveryDraft{SourceDir: m.SourceDir, Choice: Observe}
	if m.Screen == Result {
		if source, id := m.resultOperation(); id != "" {
			draft.SourceDir, draft.OperationID = source, id
		}
	}
	if draft.SourceDir != m.Recovery.SourceDir || draft.OperationID != m.Recovery.OperationID || m.RecoveryBaseline != nil && (m.RecoveryBaseline.SourceDir != draft.SourceDir || m.RecoveryBaseline.OperationID != draft.OperationID) {
		m.clearRecoveryEvidence()
	}
	m.invalidate()
	m.Recovery = draft
	if m.RecoveryBaseline == nil && draft.OperationID != "" && m.Operation != nil && m.Operation.OperationID != nil && draft.OperationID == *m.Operation.OperationID && draft.SourceDir == m.OperationSourceDir {
		m.RecoveryBaseline = &RecoveryBaseline{SourceDir: draft.SourceDir, OperationID: draft.OperationID, Response: clone(*m.Operation)}
	}
	m.Screen, m.Focus = RecoveryForm, 0
}

func validatedRecoveryPreview(m Model, pending Effect, c Completion, plan worktree.Plan, req worktree.Request) error {
	conflict := errors.New("recovery plan does not match the bound source, parent, attempt or choices")
	if m.Screen != RecoveryForm || c.Effect.RequestID == "" || c.Response.RequestID != c.Effect.RequestID || c.Response.Contract != worktree.Contract || c.Response.Version != worktree.Version {
		return conflict
	}
	if !allowedRecovery(req) || pending.SourceDir != m.Recovery.SourceDir || req.SourceDir != m.Recovery.SourceDir || pending.OperationID != m.Recovery.OperationID || req.OperationID != pending.OperationID || c.Effect.OperationID != req.OperationID || c.Effect.AttemptID != req.AttemptID || pending.AttemptID != "" && pending.AttemptID != req.AttemptID || c.Response.AttemptID == nil || *c.Response.AttemptID != req.AttemptID || c.Response.OperationID == nil || *c.Response.OperationID != req.OperationID || plan.RepoID == "" || plan.InventoryRevision == "" {
		return conflict
	}
	switch pending.Kind {
	case PreviewAttachmentRetry:
		var p worktree.RetryParams
		if m.Recovery.Choice != RetryAttachment || req.Action != "operation.retry" || json.Unmarshal(req.Params, &p) != nil || !reflect.DeepEqual(p, pending.Retry) || c.Effect.Retry != pending.Retry || plan.Path == "" {
			return conflict
		}
	case PreviewObserveReconcile:
		var p worktree.ReconcileParams
		if m.Recovery.Choice != Observe || req.Action != "operation.reconcile" || json.Unmarshal(req.Params, &p) != nil || !reflect.DeepEqual(p, pending.Reconcile) || c.Effect.Reconcile != pending.Reconcile {
			return conflict
		}
	default:
		return conflict
	}
	return nil
}

// Admission, not the current browser/draft, determines outcome attribution. This
// check precedes stale-view guards, but never admits a duplicate/unrelated apply.
func admittedApply(pending *Effect, c Completion) bool {
	if pending == nil || pending.Kind != ApplyPlan || pending.Plan == nil || !reflect.DeepEqual(*pending, c.Effect) {
		return false
	}
	if recoveryAction(pending.Plan.Action) {
		// Pending came from the validated frozen review. Do not re-admit the
		// plan here: even preparation failures must retire and account for the
		// exact owned call. Full plan equality above includes saved attempt data.
		return pending.Plan.OperationID == pending.OperationID && pending.Plan.SourceDir == pending.SourceDir && pending.AttemptID != "" && pending.AttemptID != pending.OperationID
	}
	return pending.Plan.Action == "create" || pending.Plan.Action == "remove"
}
