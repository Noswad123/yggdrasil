package worktreeui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

// The shared viewport collector trims row padding, including spaces at wraps.
func recoveryContainsText(body, want string) bool {
	compact := strings.NewReplacer(" ", "", "\n", "")
	return strings.Contains(compact.Replace(body), compact.Replace(want))
}

func TestRecoveryHeaderAndResponsiveControls(t *testing.T) {
	for _, size := range [][2]int{{24, 8}, {40, 12}, {80, 24}, {120, 30}} {
		m := NewModel(Options{SourceDir: "/browser"})
		for i, c := range m.Controls() {
			if c.Action == Recovery {
				m.Focus = i
			}
		}
		f := Render(m, size[0], size[1], 0)
		if !strings.Contains(strings.Split(frameText(f), "\n")[0], "[Recovery]") {
			t.Fatal("focused recovery header is not visible", size)
		}
		m = recoveryModel()
		for _, choice := range []RecoveryChoice{Observe, RetryAttachment} {
			m.Recovery.Choice = choice
			before := clone(m)
			seen := map[Control]bool{}
			f = Render(m, size[0], size[1], 0)
			for scroll := 0; scroll <= f.MaxScroll; scroll++ {
				for _, hit := range Render(m, size[0], size[1], scroll).hits {
					if hit.x < 0 || hit.x+hit.width > size[0] || hit.y < 3 || hit.y >= size[1]-2 {
						t.Fatal("clipped recovery hit", size, hit)
					}
					seen[Control{Action: hit.input.Action, Field: hit.input.Field}] = true
				}
			}
			for _, c := range m.Controls() {
				if !seen[c] {
					t.Fatal("recovery control unavailable", size, choice, c)
				}
			}
			body := allFrameBody(m, size[0], size[1])
			for _, want := range []string{"Source: /original", "Original ID:", "[Inspect]", "[Preview]", "native preview may refuse"} {
				if !recoveryContainsText(body, want) {
					t.Fatal("recovery form missing text", size, want, body)
				}
			}
			if strings.Contains(frameText(f)+body, "/browser") || !reflect.DeepEqual(before, m) {
				t.Fatal("recovery rendered browser source or mutated model")
			}
			for _, state := range []string{"busy", "closing", "tiny"} {
				n := clone(m)
				w := size[0]
				if state == "busy" {
					n.Busy = true
				}
				if state == "closing" {
					n.Closing = true
				}
				if state == "tiny" {
					w = 23
				}
				if len(Render(n, w, size[1], 0).hits) != 0 {
					t.Fatal("unavailable recovery has mouse effects", state)
				}
			}
		}
	}
}

func TestRecoveryReviewClassifiesObserveWithoutInventingTarget(t *testing.T) {
	m := recoveryModel()
	m.Screen = Review
	m.Frozen = &FrozenReview{ReturnScreen: RecoveryForm, Plan: worktree.Plan{
		Action: "operation.reconcile", SourceDir: "/original", OperationID: recoveryParent,
		Warnings: []string{"native unknown Git warning", "native host metadata unknown"},
	}}
	for _, size := range [][2]int{{24, 8}, {80, 24}, {120, 30}} {
		body := allFrameBody(m, size[0], size[1])
		for _, want := range []string{"OBSERVE / operation.reconcile", "Original operation ID: " + recoveryParent, "Fresh attempt ID:", "Unknown stays unknown", "native unknown Git warning", "native host metadata unknown"} {
			if !recoveryContainsText(body, want) {
				t.Fatal("review missing", want, body)
			}
		}
		for _, forbidden := range []string{"CREATE /", "Resolved target:", "Path:", "host adapter pending", "/browser"} {
			if recoveryContainsText(body, forbidden) {
				t.Fatal("invented review claim", forbidden)
			}
		}
	}
	m.Frozen.Plan.Action, m.Frozen.Plan.Path = "operation.retry", "/native-target"
	body := allFrameBody(m, 120, 30)
	for _, want := range []string{"ATTACHMENT RETRY / operation.retry", "Resolved target: /native-target", "Does not rerun Git/hooks/create/delete.", "Native preview/apply may refuse"} {
		if !recoveryContainsText(body, want) {
			t.Fatal("retry review missing", want)
		}
	}
}

func TestRecoveryResultKeepsIndependentEvidenceAndUnknownGit(t *testing.T) {
	m := recoveryModel()
	m.Screen, m.ResultIsRecovery = Result, true
	m.Operation.Phases.Git.State = "unknown"
	m.Operation.Historical = true
	m.RecoveryBaseline = &RecoveryBaseline{SourceDir: "/manual", OperationID: recoveryParent, FromInspection: true,
		Response: worktree.Response{RequestID: "manual-read", Receipt: &worktree.Receipt{OperationID: recoveryParent, Intent: worktree.OriginalIntent{Params: json.RawMessage(`{}`)}, Status: "partial"}}}
	m.LastStage = &StageOutcome{SourceDir: "/attempt-source", OperationID: recoveryParent, AttemptID: recoveryOther, Action: "operation.reconcile",
		Response: worktree.Response{RequestID: "stage-response", OperationID: ptrID(recoveryParent), AttemptID: ptrID(recoveryOther), Disposition: "succeeded",
			Receipt: &worktree.Receipt{OperationID: recoveryOther, Intent: worktree.OriginalIntent{Params: json.RawMessage(`{}`)}, Status: "succeeded", Phases: worktree.Phases{Git: worktree.Phase{State: "unknown"}}}}}
	m.LastResponse = &m.LastStage.Response
	m.InspectionOperationID, m.InspectionSourceDir = recoveryOther, "/inspection-source"
	m.Inspection = &worktree.Response{RequestID: "latest-read", Historical: true, Error: &worktree.Error{Code: "inspection_refused", Message: "native refusal"}, Receipt: &worktree.Receipt{OperationID: recoveryOther, Intent: worktree.OriginalIntent{Params: json.RawMessage(`{}`)}}}
	before := clone(m)
	if !reflect.DeepEqual(before, m) {
		t.Fatal("result fixture changes during snapshot before rendering")
	}
	for _, size := range [][2]int{{24, 8}, {80, 24}, {120, 30}} {
		body := allFrameBody(m, size[0], size[1])
		for _, want := range []string{"ORIGINAL CREATE/REMOVE OUTCOME", "Source: /original", "RECOVERY BASELINE", "Manual read / inspection", "Baseline source: /manual", "LAST RECOVERY ATTEMPT", "Attempt source: /attempt-source", "Original operation ID: " + recoveryParent, "Attempt ID: " + recoveryOther, "Receipt own ID: " + recoveryOther, "Inspection requested ID: " + recoveryOther, "Inspection source: /inspection-source", "inspection_refused", "HISTORICAL", "git: unknown", "Observation recorded. Execution outcomes were not resolved or resumed."} {
			if !recoveryContainsText(body, want) {
				t.Fatal("result missing", size, want, body)
			}
		}
		if recoveryContainsText(body, "Latest response:") || strings.Contains(frameText(Render(m, size[0], size[1], 0))+body, "/browser") || strings.Contains(strings.ToLower(body), "recovered") {
			t.Fatal("result duplicated or merged evidence", body)
		}
	}
	if !reflect.DeepEqual(before, m) {
		t.Fatal("result render mutated evidence")
	}
	m.ShowDetails = true
	body := allFrameBody(m, 120, 30)
	for _, r := range []*worktree.Response{m.Operation, &m.RecoveryBaseline.Response, &m.LastStage.Response, m.Inspection} {
		if !recoveryContainsText(body, safeJSON(r)) {
			t.Fatal("full evidence lost", r.RequestID)
		}
	}
	m.ShowDetails = false
	m.LastStage.Action = "operation.retry"
	if !strings.Contains(allFrameBody(m, 120, 30), "Attachment attempt succeeded. Original parent receipt remains unchanged.") {
		t.Fatal("retry success wording")
	}
	m.LastStage.Err = "owned transport error"
	m.LastStage.Response = worktree.Response{Disposition: "partial", Error: &worktree.Error{Code: "attachment_blocked", Message: "native error"}}
	body = allFrameBody(m, 120, 30)
	if !strings.Contains(body, "Preparation/transport error: owned transport error") || !strings.Contains(body, "attachment_blocked") || strings.Contains(body, "Attachment attempt succeeded.") {
		t.Fatal("error invented success or phase", body)
	}
}

func ptrID(id string) *string { return &id }

func TestRecoverySummaryDoesNotCollapseAttemptsOrReceipts(t *testing.T) {
	a := worktree.Response{RequestID: "same", AttemptID: ptrID(recoveryParent), Receipt: &worktree.Receipt{OperationID: recoveryParent, Intent: worktree.OriginalIntent{Params: json.RawMessage(`{}`)}}, Repository: &worktree.Repository{GitDir: "/native-git"}}
	b := clone(a)
	if !sameResponseSummary(&a, &b) {
		t.Fatal("identical detached response duplicated")
	}
	b.AttemptID = ptrID(recoveryOther)
	if sameResponseSummary(&a, &b) {
		t.Fatal("distinct attempts collapsed")
	}
	b = clone(a)
	b.Receipt.OperationID = recoveryOther
	if sameResponseSummary(&a, &b) {
		t.Fatal("distinct receipts collapsed")
	}
	b = clone(a)
	b.RecoveryOriginReceipt = &worktree.Receipt{OperationID: recoveryOther, Intent: worktree.OriginalIntent{Params: json.RawMessage(`{}`)}}
	if sameResponseSummary(&a, &b) {
		t.Fatal("origin receipt ignored")
	}
	b = clone(a)
	b.Repository.GitDir = "/different-native-git"
	if sameResponseSummary(&a, &b) {
		t.Fatal("non-wire GitDir ignored")
	}
}

func TestRecoveryResultShowsLatestMutationWithoutNativeResponse(t *testing.T) {
	for _, action := range []string{"create", "remove"} {
		m := recoveryModel()
		m.Screen = Result
		m.LastStage = &StageOutcome{SourceDir: "/older-recovery", OperationID: recoveryParent, AttemptID: recoveryOther, Action: "operation.retry", Response: worktree.Response{Disposition: "succeeded"}}
		m.LatestMutation = &StageOutcome{SourceDir: "/new-mutation", OperationID: recoveryOther, Action: action, Err: "saved request preparation failed"}
		before := clone(m)
		for _, size := range [][2]int{{24, 8}, {80, 24}, {120, 30}} {
			body := allFrameBody(m, size[0], size[1])
			for _, want := range []string{"LATEST ADMITTED MUTATION", "Mutation source: /new-mutation", "Operation ID: " + recoveryOther, "Action: " + action, "Preparation/transport error: saved request preparation failed", "Native response: unavailable", "Source: /original", "Attempt source: /older-recovery"} {
				if !recoveryContainsText(body, want) {
					t.Fatal("latest mutation lost independent preparation failure", size, want, body)
				}
			}
			latestSection := strings.Split(body, "ORIGINAL")[0]
			if strings.Contains(latestSection, "[git:") || strings.Contains(latestSection, "Mutation response:") || strings.Contains(body, "/browser") {
				t.Fatal("latest mutation borrowed source or invented native phases/response", body)
			}
		}
		if !reflect.DeepEqual(before, m) {
			t.Fatal("latest mutation render mutated retained outcomes")
		}
		m.ShowDetails = true
		if !recoveryContainsText(allFrameBody(m, 120, 30), safeJSON(m.LatestMutation)) {
			t.Fatal("latest mutation complete retained outcome missing")
		}
		m.ShowDetails = false
		m.LatestMutation.Response = worktree.Response{Disposition: "unknown", Phases: &worktree.Phases{Git: worktree.Phase{State: "unknown"}}, Error: &worktree.Error{Code: "outcome_unknown", Message: "native transport outcome"}}
		m.LastResponse = &m.LatestMutation.Response
		body := allFrameBody(m, 120, 30)
		for _, want := range []string{"Mutation response: unknown", "git: unknown", "outcome_unknown", "Preparation/transport error: saved request preparation failed"} {
			if !recoveryContainsText(body, want) {
				t.Fatal("latest mutation lost independent native response or error", want)
			}
		}
		if strings.Contains(body, "Latest response:") {
			t.Fatal("latest mutation response summary duplicated")
		}
	}
}

func TestRecoveryResultLatestMutationDeduplicationUsesAttributionAndError(t *testing.T) {
	m := recoveryModel()
	m.Screen = Result
	m.LatestMutation = &StageOutcome{SourceDir: m.OperationSourceDir, OperationID: recoveryParent, Action: "create", Response: clone(*m.Operation)}
	if strings.Contains(allFrameBody(m, 120, 30), "LATEST ADMITTED MUTATION") {
		t.Fatal("original outcome duplicated as latest mutation")
	}
	for _, edit := range []func(*StageOutcome){
		func(s *StageOutcome) { s.SourceDir = "/independent-source" },
		func(s *StageOutcome) { s.OperationID = recoveryOther },
		func(s *StageOutcome) { s.AttemptID = recoveryOther },
		func(s *StageOutcome) { s.Err = "independent transport error" },
	} {
		n := clone(m)
		edit(n.LatestMutation)
		if !strings.Contains(allFrameBody(n, 120, 30), "LATEST ADMITTED MUTATION") {
			t.Fatal("independent latest mutation collapsed into original")
		}
	}
	m.LastStage = &StageOutcome{SourceDir: "/stage", OperationID: recoveryParent, AttemptID: recoveryOther, Action: "operation.retry", Response: worktree.Response{Disposition: "unknown"}, Err: "retained error"}
	latest := clone(*m.LastStage)
	m.LatestMutation = &latest
	if strings.Contains(allFrameBody(m, 120, 30), "LATEST ADMITTED MUTATION") {
		t.Fatal("stage outcome duplicated as latest mutation")
	}
	for _, edit := range []func(*StageOutcome){
		func(s *StageOutcome) { s.SourceDir = "/independent-source" },
		func(s *StageOutcome) { s.OperationID = recoveryOther },
		func(s *StageOutcome) { s.AttemptID = recoveryParent },
		func(s *StageOutcome) { s.Action = "operation.reconcile" },
		func(s *StageOutcome) { s.Err = "different transport error" },
	} {
		n := clone(m)
		edit(n.LatestMutation)
		if !strings.Contains(allFrameBody(n, 120, 30), "LATEST ADMITTED MUTATION") {
			t.Fatal("independent latest mutation collapsed into stage")
		}
	}
}
