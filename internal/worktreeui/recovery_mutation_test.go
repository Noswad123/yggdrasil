package worktreeui

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"yggdrasil/internal/worktree"
)

// Synthetic already-admitted state exercises completion accounting, not preview
// authority. Native complete saved-plan admission is covered by recovery fixtures.
func admitMutationForTest(m Model, action, source, parent, attempt string) (Model, Effect) {
	p := worktree.Plan{Version: worktree.Version, Action: action, SourceDir: source, OperationID: parent, Path: "/target"}
	e := Effect{Kind: ApplyPlan, SourceDir: source, Plan: &p}
	if recoveryAction(action) {
		e.OperationID, e.AttemptID = parent, attempt
	}
	m, effects := m.start(e)
	return m, effects[0]
}

func TestLatestMutationReplacesRecoveryStatusForAllCreateRemoveOutcomes(t *testing.T) {
	for _, action := range []string{"create", "remove"} {
		for _, outcome := range []string{"unknown", "preparation_error", "cancelled_transport"} {
			for _, exit := range []InputKind{Close, Interrupt} {
				t.Run(action+"/"+outcome+"/"+string(exit), func(t *testing.T) {
					m := NewModel(Options{SourceDir: "/recovery-source"})
					m, recovery := admitMutationForTest(m, "operation.retry", "/recovery-source", recoveryParent, recoveryOther)
					m, _ = Complete(m, Completion{Effect: recovery, Response: worktree.Response{Disposition: "succeeded"}})
					retained := clone(*m.LastStage)
					original := worktree.Response{Disposition: "succeeded"}
					m.Operation, m.OperationSourceDir = &original, "/older-create-source"
					m, apply := admitMutationForTest(m, action, "/new-source", recoveryOther, "")
					if apply.OperationID != "" {
						t.Fatal("fixture must exercise create/remove's plan-only operation ID")
					}
					c := Completion{Effect: apply, Response: worktree.Response{Disposition: "unknown", Error: &worktree.Error{Code: "outcome_unknown"}, Repository: &worktree.Repository{GitDir: "/native-new"}}}
					switch outcome {
					case "preparation_error":
						c.Err, c.Response = errors.New("saved request preparation failed"), worktree.Response{}
					case "cancelled_transport":
						c.Err = context.Canceled
					}
					expectedResponse := clone(c.Response)
					unrelated := c
					unrelated.Effect.CallID++
					before := clone(m)
					n, _ := Complete(m, unrelated)
					if !reflect.DeepEqual(n, before) {
						t.Fatal("unmatched completion replaced latest mutation or consumed admission")
					}
					m, _ = Update(m, Input{Kind: exit})
					// Outcome accounting must precede both browser and draft guards.
					m.SourceDir, m.SourceGeneration, m.FormRevision = "/stale-browser", m.SourceGeneration+1, m.FormRevision+1
					m, _ = Complete(m, c)
					latest := m.LatestMutation
					if m.Busy || latest == nil || latest.Action != action || latest.SourceDir != "/new-source" || latest.OperationID != recoveryOther || latest.AttemptID != "" || !reflect.DeepEqual(latest.Response, expectedResponse) || !reflect.DeepEqual(*m.LastStage, retained) {
						t.Fatal("new non-recovery outcome fell back to older recovery success or lost admitted identity")
					}
					if c.Err != nil && (latest.Err != c.Err.Error() || !reflect.DeepEqual(*m.Operation, original)) {
						t.Fatal("preparation/transport error lost or overwrote separately retained create response")
					}
					if c.Err == nil && (latest.Err != "" || m.Operation.Disposition != "unknown") {
						t.Fatal("native non-recovery outcome lost")
					}
					before = clone(m)
					c.Response.Disposition = "succeeded"
					n, _ = Complete(m, c)
					if !reflect.DeepEqual(n, before) {
						t.Fatal("duplicate completion replaced latest status")
					}
					n = clone(m)
					if expectedResponse.Repository != nil && n.LatestMutation.Response.Repository.GitDir != "/native-new" {
						t.Fatal("model clone lost latest native GitDir")
					}
					summary := clone(ExitSummary{LatestMutation: m.LatestMutation, LastStage: m.LastStage})
					if expectedResponse.Repository != nil && summary.LatestMutation.Response.Repository.GitDir != "/native-new" {
						t.Fatal("summary clone lost latest native GitDir")
					}
				})
			}
		}
	}
}

func TestRecoveryAdmittedUnknownSurvivesDraftSourceAndInspectionChanges(t *testing.T) {
	m := NewModel(Options{SourceDir: "/original"})
	m.Recovery = RecoveryDraft{SourceDir: "/original", OperationID: recoveryParent, Choice: Observe}
	m, apply := admitMutationForTest(m, "operation.reconcile", "/original", recoveryParent, recoveryOther)
	m, _ = Complete(m, Completion{Effect: apply, Err: context.Canceled, Response: worktree.Response{Disposition: "unknown", Error: &worktree.Error{Code: "outcome_unknown"}}})
	retained := clone(*m.LastStage)
	m, _ = click(m, Recovery)
	m = focus(m, OperationIDField)
	m, _ = Update(m, Input{Kind: ClearField})
	m, _ = Update(m, Input{Kind: Paste, Text: recoveryOther})
	if m.RecoveryBaseline != nil || m.Inspection != nil || m.Recovery.OperationID == m.LastStage.OperationID || !reflect.DeepEqual(*m.LastStage, retained) {
		t.Fatal("new draft erased or inherited old admitted recovery")
	}
	m, effects := click(m, Inspect)
	m, _ = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Receipt: &worktree.Receipt{OperationID: recoveryOther}}})
	if m.RecoveryBaseline == nil || m.RecoveryBaseline.OperationID != recoveryOther || !reflect.DeepEqual(*m.LatestMutation, retained) || !reflect.DeepEqual(*m.LastStage, retained) {
		t.Fatal("new-parent inspection rewrote retained mutation identity/status")
	}
	m, _ = click(m, Back)
	m.SourceInput = "/new-source"
	m, effects = click(m, UseSource)
	m, _ = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Error: &worktree.Error{Code: "inventory_unavailable"}}})
	m, _ = click(m, Recovery)
	if m.Recovery.SourceDir != "/new-source" || m.Recovery.OperationID != "" || m.RecoveryBaseline != nil || m.Inspection != nil {
		t.Fatal("new source paired with prior parent's draft-bound evidence")
	}
	m, _ = Update(m, Input{Kind: Close})
	if !m.Closing || m.Operation != nil || !reflect.DeepEqual(*m.LastStage, retained) || !reflect.DeepEqual(*m.LatestMutation, retained) {
		t.Fatal("manual recovery unknown/error disappeared before quit")
	}
}

func TestResultActionsPreferLatestAdmittedIdentity(t *testing.T) {
	for _, action := range []string{"create", "remove", "operation.reconcile"} {
		for _, outcome := range []string{"unknown", "preparation_error"} {
			for _, cached := range []bool{false, true} {
				t.Run(action+"/"+outcome+"/cached="+map[bool]string{false: "no", true: "yes"}[cached], func(t *testing.T) {
					m := recoveryModel()
					m.Operation.Disposition = "succeeded"
					m.Operation.Phases.Attachment.State = "succeeded"
					m.RecoveryBaseline.Response = clone(*m.Operation)
					m.LastStage = &StageOutcome{SourceDir: "/original", OperationID: recoveryParent, AttemptID: recoveryOther, Response: worktree.Response{Disposition: "succeeded"}}
					m.Inspection, m.InspectionOperationID, m.InspectionSourceDir = m.Operation, recoveryParent, "/original"
					m, apply := admitMutationForTest(m, action, "/latest-source", recoveryOther, "33333333-3333-4333-8333-333333333333")
					c := Completion{Effect: apply, Response: worktree.Response{Disposition: "unknown", OperationID: &apply.Plan.OperationID}}
					if outcome == "preparation_error" {
						c.Err, c.Response = errors.New("preparation failed before backend admission"), worktree.Response{}
					}
					m, _ = Complete(m, c)
					if !cached {
						m.Operation = nil
					}
					// Browser/source and old view flags are not mutation attribution.
					m.SourceDir, m.ResultIsRecovery = "/browser", true
					before := clone(m)
					n, effects := click(m, Inspect)
					if len(effects) != 1 || effects[0].Kind != ReadInspect || effects[0].SourceDir != "/latest-source" || effects[0].OperationID != recoveryOther {
						t.Fatal("Result Inspect targeted an older cached operation/stage")
					}
					n, follow := Complete(n, Completion{Effect: effects[0], Response: worktree.Response{Disposition: "refused", Error: &worktree.Error{Code: "operation_not_found"}}})
					if len(follow) != 0 || n.InspectionOperationID != recoveryOther || n.InspectionSourceDir != "/latest-source" || !reflect.DeepEqual(n.LatestMutation, before.LatestMutation) || !reflect.DeepEqual(n.Operation, before.Operation) || !reflect.DeepEqual(n.LastStage, before.LastStage) {
						t.Fatal("absent latest-operation inspection changed retained mutation evidence")
					}
					n, effects = click(m, Recovery)
					if len(effects) != 0 || n.Screen != RecoveryForm || n.Recovery.SourceDir != "/latest-source" || n.Recovery.OperationID != recoveryOther || n.Inspection != nil || !reflect.DeepEqual(n.LastStage, before.LastStage) || !reflect.DeepEqual(n.LatestMutation, before.LatestMutation) {
						t.Fatal("Result Recovery targeted an older cached operation/stage")
					}
					if n.RecoveryBaseline != nil && (n.RecoveryBaseline.SourceDir != "/latest-source" || n.RecoveryBaseline.OperationID != recoveryOther) {
						t.Fatal("new recovery draft paired with older baseline")
					}
					if outcome == "preparation_error" && n.RecoveryBaseline != nil {
						t.Fatal("preparation failure inherited older operation baseline")
					}
				})
			}
		}
	}
}
