package worktreeui

import (
	"reflect"
	"testing"

	"yggdrasil/internal/worktree"
)

const recoveryParent = "11111111-1111-4111-8111-111111111111"
const recoveryOther = "22222222-2222-4222-8222-222222222222"

func recoveryModel() Model {
	m := NewModel(Options{SourceDir: "/browser"})
	m.Screen = Result
	id := recoveryParent
	m.Operation = &worktree.Response{OperationID: &id, Disposition: "partial", Phases: &worktree.Phases{Git: worktree.Phase{State: "succeeded"}, Attachment: worktree.Phase{State: "failed"}}}
	m.OperationSourceDir = "/original"
	m, _ = click(m, Recovery)
	return m
}

func TestRecoveryEntryIsReadFreeAndSourceBound(t *testing.T) {
	m := NewModel(Options{SourceDir: "/committed"})
	m.SourceInput = "/uncommitted"
	m, effects := click(m, Recovery)
	if len(effects) != 0 || m.Screen != RecoveryForm || m.Recovery != (RecoveryDraft{SourceDir: "/committed", Choice: Observe}) {
		t.Fatal("inventory recovery did discovery or inherited uncommitted text")
	}
	m = recoveryModel()
	if m.SourceDir != "/browser" || m.Recovery.SourceDir != "/original" || m.Recovery.OperationID != recoveryParent || m.RecoveryBaseline == nil || m.RecoveryBaseline.FromInspection {
		t.Fatal("result recovery lost original source/parent")
	}
	want := []Control{{Action: Back}, {Field: OperationIDField}, {Action: Inspect}, {Action: ToggleRecoveryChoice}, {Action: Preview}}
	if !reflect.DeepEqual(m.Controls(), want) {
		t.Fatal("recovery focus contract changed")
	}
	for _, input := range []Input{{Kind: KeyEnter}, {Kind: EnterInsert}} {
		n, effects := Update(m, input)
		if len(effects) != 0 || n.InputMode != InsertMode || n.GetFocus().Field != OperationIDField {
			t.Fatal("edit key did not focus operation field")
		}
	}
}

func TestRecoveryEditingClearsOnlyRelatedEvidenceAndReview(t *testing.T) {
	for _, change := range []string{"id", "choice", "source"} {
		t.Run(change, func(t *testing.T) {
			m := recoveryModel()
			original := clone(*m.Operation)
			m.LastStage = &StageOutcome{SourceDir: "/original", OperationID: recoveryParent, AttemptID: recoveryOther}
			retained := clone(*m.LastStage)
			m.Frozen = &FrozenReview{ReturnScreen: RecoveryForm}
			m.Screen = Review
			m, _ = click(m, Back)
			if m.Screen != RecoveryForm || m.Frozen != nil {
				t.Fatal("Back inferred return from create/remove target")
			}
			m.Frozen = &FrozenReview{ReturnScreen: RecoveryForm}
			rev := m.FormRevision
			var effects []Effect
			switch change {
			case "id":
				m = focus(m, OperationIDField)
				m, effects = Update(m, Input{Kind: ClearField})
			case "choice":
				m, effects = click(m, ToggleRecoveryChoice)
			case "source":
				m, _ = click(m, Back)
				m.SourceInput = "/new-source"
				m, effects = click(m, UseSource)
			}
			if m.Frozen != nil || m.FormRevision <= rev || !reflect.DeepEqual(*m.Operation, original) {
				t.Fatal("edit retained review or changed original phases")
			}
			if change != "source" && len(effects) != 0 {
				t.Fatal("form edit started work")
			}
			if !reflect.DeepEqual(m.LastStage, &retained) {
				t.Fatal("draft edit discarded or retargeted independently attributed admitted outcome")
			}
			if change != "choice" && (m.RecoveryBaseline != nil || m.Inspection != nil || m.InspectionOperationID != "" || m.InspectionSourceDir != "") {
				t.Fatal("new draft identity paired with old baseline/inspection")
			}
		})
	}
}

func TestRecoveryBusyClosingPasteEnterAndPreparationWhitelist(t *testing.T) {
	m := recoveryModel()
	for i := range m.Controls() {
		m.Focus = i
		n, effects := Update(m, Input{Kind: KeyEnter})
		if len(effects) != 0 || n.Busy {
			t.Fatal("Enter activated recovery work")
		}
	}
	m.Focus = 4
	m, effects := Update(m, Input{Kind: Paste, Text: "pIy "})
	if len(effects) != 0 || m.Busy {
		t.Fatal("paste activated recovery work")
	}
	for _, closing := range []bool{false, true} {
		n := clone(m)
		n.Closing, n.Busy = closing, !closing
		for _, action := range []Action{Recovery, Inspect, Preview, Apply, ToggleRecoveryChoice} {
			out, effects := click(n, action)
			if len(effects) != 0 || !reflect.DeepEqual(n, out) {
				t.Fatal("busy/closing admitted editing/work")
			}
		}
	}
	for _, kind := range []EffectKind{PreviewAttachmentRetry, PreviewObserveReconcile} {
		e := Effect{Kind: kind, SourceDir: "/source", OperationID: recoveryParent, Retry: worktree.RetryParams{Stage: "attachment"}, Reconcile: worktree.ReconcileParams{Mode: "observe"}}
		a, err := PrepareEffect(e)
		if err != nil {
			t.Fatal(err)
		}
		b, err := PrepareEffect(e)
		if err != nil || a.OperationID != recoveryParent || a.AttemptID == b.AttemptID || a.AttemptID == recoveryParent || !allowedRecovery(a) {
			t.Fatal("preview reused attempt or changed parent", err)
		}
		e.Retry.Stage, e.Reconcile.Mode = "host", "host"
		if _, err := PrepareEffect(e); err == nil {
			t.Fatal("host scope admitted")
		}
	}
}

func TestRecoveryManualInspectionBindsReceiptAndNeverPromotesToAuthority(t *testing.T) {
	m := recoveryModel()
	before := clone(*m.Operation)
	m, effects := click(m, Inspect)
	wrong := worktree.Response{Receipt: &worktree.Receipt{OperationID: recoveryOther}}
	n, _ := Complete(m, Completion{Effect: effects[0], Response: wrong})
	if n.Inspection != nil || n.RecoveryBaseline.FromInspection || !reflect.DeepEqual(*n.Operation, before) {
		t.Fatal("mismatched inspection corrupted baseline")
	}
	// Read responses need not carry a top-level operation ID.
	read := worktree.Response{Historical: true, Receipt: &worktree.Receipt{OperationID: recoveryParent}, Repository: &worktree.Repository{GitDir: "/non-wire"}}
	n, _ = Complete(m, Completion{Effect: effects[0], Response: read})
	if n.InspectionOperationID != recoveryParent || n.InspectionSourceDir != "/original" || n.RecoveryBaseline == nil || !n.RecoveryBaseline.FromInspection || n.RecoveryBaseline.Response.Repository.GitDir != "/non-wire" || n.Frozen != nil || !reflect.DeepEqual(*n.Operation, before) {
		t.Fatal("read attribution lost or inspection promoted authority")
	}
	n = clone(n)
	if n.RecoveryBaseline.Response.Repository.GitDir != "/non-wire" {
		t.Fatal("baseline clone lost native GitDir")
	}
	partial := clone(read)
	partial.Disposition = "partial"
	partial.Error = &worktree.Error{Code: "operation_incomplete", Message: "read evidence only"}
	n, _ = Complete(m, Completion{Effect: effects[0], Response: partial})
	if n.RecoveryBaseline == nil || !n.RecoveryBaseline.FromInspection || n.RecoveryBaseline.Response.Error == nil || n.Frozen != nil {
		t.Fatal("partial manual read evidence discarded or promoted to authority")
	}
	n, effects = click(n, Apply)
	if len(effects) != 0 {
		t.Fatal("inspection authorized apply")
	}
	// A recovery Result keeps its requested original parent, never an attempt
	// receipt ID or the unrelated browser/last-create source. Reentry also must
	// not replace a labeled read baseline with older cached apply evidence.
	n.Screen, n.ResultIsRecovery = Result, true
	n.LastStage = &StageOutcome{SourceDir: "/original", OperationID: recoveryParent, AttemptID: recoveryOther, Response: worktree.Response{Receipt: &worktree.Receipt{OperationID: recoveryOther}}}
	n, effects = click(n, Recovery)
	if len(effects) != 0 || n.Recovery.OperationID != recoveryParent || n.Recovery.SourceDir != "/original" || !n.RecoveryBaseline.FromInspection {
		t.Fatal("reentry lost manual baseline or used attempt identity")
	}
}
