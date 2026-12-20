//go:build linux || darwin

package worktreeui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

func TestRecoveryControllerJoinsAndReturnsAttributedParentAttempt(t *testing.T) {
	for _, mode := range []string{"close", "interrupt", "draw_failure", "poll_failure"} {
		t.Run(mode, func(t *testing.T) {
			fixtureCtx, fixtureCancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer fixtureCancel()
			fixture, engine, target, marker := recoveryUnknownGit(t, fixtureCtx)
			head := fixtureGit(t, fixture.SourceDir, "rev-parse", "HEAD")
			d := newFakeDriver()
			ctx, cancel := context.WithCancel(context.Background())
			release := make(chan struct{})
			unblock := cleanupController(t, d, cancel, release)
			type admission struct {
				ctx context.Context
				req worktree.Request
			}
			entered := make(chan admission, 1)
			backend := backendFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
				if req.Apply {
					entered <- admission{ctx, req}
					<-release
					// Cooperative cancellation cannot erase admitted durable evidence.
					return engine.Handle(context.WithoutCancel(ctx), req)
				}
				return engine.Handle(ctx, req)
			})
			failure := errors.New("owned recovery terminal failure")
			exitObserved := make(chan struct{}, 1)
			stage := 0
			var baseline *RecoveryBaseline
			d.draw = func(m Model) error {
				if m.Closing {
					select {
					case exitObserved <- struct{}{}:
					default:
					}
					return nil
				}
				if stage == 3 && m.Busy && m.Pending != nil && m.Pending.Kind == ApplyPlan {
					stage++
					switch mode {
					case "close":
						d.inputs <- Input{Kind: Close}
					case "interrupt":
						d.inputs <- Input{Kind: Interrupt}
					case "draw_failure":
						exitObserved <- struct{}{}
						return failure
					case "poll_failure":
						d.pollError, d.pollFailed = failure, exitObserved
					}
				}
				if m.Busy {
					return nil
				}
				switch stage {
				case 0:
					if m.Capabilities == nil {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Recovery}
					d.inputs <- Input{Kind: ClickField, Field: OperationIDField}
					d.inputs <- Input{Kind: Paste, Text: recoveryParent}
					d.inputs <- Input{Kind: ClickAction, Action: Inspect}
					stage++
				case 1:
					if m.RecoveryBaseline == nil {
						return nil
					}
					b := clone(*m.RecoveryBaseline)
					baseline = &b
					d.inputs <- Input{Kind: ClickAction, Action: Preview}
					stage++
				case 2:
					if m.Screen != Review {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Apply}
					stage++
				}
				return nil
			}
			type result struct {
				summary ExitSummary
				err     error
			}
			done := make(chan result, 1)
			go func() {
				summary, err := Run(ctx, d, backend, Options{SourceDir: fixture.SourceDir})
				done <- result{summary, err}
			}()
			admitted := waitTest(t, entered)
			waitTest(t, exitObserved)
			if mode == "interrupt" && !errors.Is(admitted.ctx.Err(), context.Canceled) {
				t.Fatal("interrupt failed to signal admitted work")
			}
			if mode != "interrupt" && admitted.ctx.Err() != nil {
				t.Fatal("close/terminal failure cancelled admitted work")
			}
			select {
			case <-d.finalized:
				t.Fatal("Fini preceded recovery worker join")
			default:
			}
			select {
			case <-done:
				t.Fatal("controller returned before recovery joined")
			default:
			}
			unblock()
			out := waitTest(t, done)
			waitTest(t, d.finalized)
			if mode == "close" && out.err != nil || mode == "interrupt" && !errors.Is(out.err, context.Canceled) || (mode == "draw_failure" || mode == "poll_failure") && !errors.Is(out.err, failure) {
				t.Fatal("exit error lost", out.err)
			}
			s := out.summary.LastStage
			if baseline == nil || !reflect.DeepEqual(out.summary.RecoveryBaseline, baseline) {
				t.Fatalf("inspection baseline changed across joined observation: got=%+v want=%+v", out.summary.RecoveryBaseline, baseline)
			}
			if out.summary.Operation != nil || s == nil || s.SourceDir != admitted.req.SourceDir || s.OperationID != admitted.req.OperationID || s.AttemptID != admitted.req.AttemptID || s.Action != "operation.reconcile" || s.Err != "" || s.Response.Disposition != "succeeded" || s.Response.Error != nil || s.Response.OperationID == nil || *s.Response.OperationID != admitted.req.OperationID || s.Response.AttemptID == nil || *s.Response.AttemptID != admitted.req.AttemptID || s.Response.Receipt == nil || s.Response.Receipt.OperationID != admitted.req.OperationID || s.Response.Receipt.PendingPhase != "git" || s.Response.Receipt.Phases.Git.State != "unknown" || s.Response.Receipt.Status != baseline.Response.Receipt.Status || !reflect.DeepEqual(s.Response.Receipt.Phases, baseline.Response.Receipt.Phases) {
				t.Fatalf("joined recovery evidence lost or misattributed: %+v", out.summary)
			}
			if !reflect.DeepEqual(out.summary.LatestMutation, s) {
				t.Fatal("joined latest mutation status lost on close/interrupt/terminal failure")
			}
			for _, path := range []string{target, marker} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("joined observation ran Git/hook", path, err)
				}
			}
			if fixtureGit(t, fixture.SourceDir, "rev-parse", "HEAD") != head {
				t.Fatal("joined observation changed Git")
			}
			d.mu.Lock()
			late := d.lateWake
			d.mu.Unlock()
			if late {
				t.Fatal("worker woke finalized terminal")
			}
		})
	}
}

func TestControllerResultActionsTargetNewUnknownMutationNotOlderRecovery(t *testing.T) {
	base, sourceA, engine := ownedFixture(t)
	sourceB := filepath.Join(base, "other-source")
	if err := os.Mkdir(sourceB, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, sourceB, "init", "-b", "main")
	fixtureGit(t, sourceB, "config", "core.hooksPath", os.DevNull)
	fixtureGit(t, sourceB, "config", "core.fsmonitor", "false")
	fixtureGit(t, sourceB, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "owned result attribution fixture")
	d := newFakeDriver()
	ctx, cancel := context.WithCancel(context.Background())
	cleanupController(t, d, cancel, make(chan struct{}))
	var inspected worktree.Request
	applyCallsB := 0
	backend := backendFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		if req.Apply && req.Action == "create" && req.SourceDir == sourceB {
			applyCallsB++
			id := req.OperationID
			// A lost/unknown outcome need not have a receipt to inspect. The UI
			// must read this exact identity, not fall back to an older success.
			return worktree.Response{Contract: worktree.Contract, Version: worktree.Version, RequestID: req.RequestID, OperationID: &id, Disposition: "unknown", Error: &worktree.Error{Code: "outcome_unknown"}}
		}
		if req.Action == "operation.inspect" && req.SourceDir == sourceB {
			inspected = req
		}
		return engine.Handle(ctx, req)
	})
	stage := 0
	var originalID string
	var priorStage, latest *StageOutcome
	d.draw = func(m Model) error {
		if m.Busy || m.Closing {
			return nil
		}
		switch stage {
		case 0:
			if m.Capabilities == nil {
				return nil
			}
			d.inputs <- Input{Kind: ClickAction, Action: Create}
			d.inputs <- Input{Kind: ClickField, Field: PathField}
			d.inputs <- Input{Kind: Paste, Text: filepath.Join(base, "created-A")}
			d.inputs <- Input{Kind: ClickAction, Action: Preview}
			stage++
		case 1, 3, 6:
			if m.Screen != Review {
				return nil
			}
			d.inputs <- Input{Kind: ClickAction, Action: Apply}
			stage++
		case 2:
			if m.Operation == nil || m.Operation.OperationID == nil {
				return nil
			}
			originalID = *m.Operation.OperationID
			d.inputs <- Input{Kind: ClickAction, Action: Recovery}
			d.inputs <- Input{Kind: ClickAction, Action: Preview}
			stage++
		case 4:
			if m.LastStage == nil {
				return nil
			}
			s := clone(*m.LastStage)
			priorStage = &s
			d.inputs <- Input{Kind: ClickAction, Action: Back}
			d.inputs <- Input{Kind: ClickField, Field: SourceField}
			d.inputs <- Input{Kind: ClearField}
			d.inputs <- Input{Kind: Paste, Text: sourceB}
			d.inputs <- Input{Kind: ClickAction, Action: UseSource}
			stage++
		case 5:
			if m.Screen != Inventory || m.SourceDir != sourceB {
				return nil
			}
			d.inputs <- Input{Kind: ClickAction, Action: Create}
			d.inputs <- Input{Kind: ClickField, Field: PathField}
			d.inputs <- Input{Kind: Paste, Text: filepath.Join(base, "created-B")}
			d.inputs <- Input{Kind: ClickAction, Action: Preview}
			stage++
		case 7:
			if m.Screen != Result || m.LatestMutation == nil {
				return nil
			}
			s := clone(*m.LatestMutation)
			latest = &s
			d.inputs <- Input{Kind: ClickAction, Action: Inspect}
			stage++
		case 8:
			if m.Inspection == nil {
				return nil
			}
			if m.InspectionOperationID != latest.OperationID || m.InspectionSourceDir != sourceB || m.Inspection.Error == nil || m.Inspection.Error.Code != "operation_not_found" {
				t.Error("Result inspection did not read the absent latest operation")
			}
			d.inputs <- Input{Kind: ClickAction, Action: Recovery}
			stage++
		case 9:
			if m.Screen != RecoveryForm {
				return nil
			}
			if m.Recovery.OperationID != latest.OperationID || m.Recovery.SourceDir != sourceB || !reflect.DeepEqual(m.LastStage, priorStage) || !reflect.DeepEqual(m.LatestMutation, latest) || m.RecoveryBaseline != nil && (m.RecoveryBaseline.OperationID != latest.OperationID || m.RecoveryBaseline.SourceDir != sourceB) {
				t.Error("Result recovery inherited older operation/stage/source")
			}
			d.inputs <- Input{Kind: Close}
			stage++
		}
		return nil
	}
	type result struct {
		summary ExitSummary
		err     error
	}
	done := make(chan result, 1)
	go func() {
		summary, err := Run(ctx, d, backend, Options{SourceDir: sourceA})
		done <- result{summary, err}
	}()
	out := waitTest(t, done)
	waitTest(t, d.finalized)
	var params worktree.InspectParams
	if err := json.Unmarshal(inspected.Params, &params); err != nil {
		t.Fatal("latest inspection was not requested", err)
	}
	if out.err != nil || stage != 10 || applyCallsB != 1 || latest == nil || priorStage == nil || originalID == "" || priorStage.OperationID != originalID || priorStage.Response.Disposition != "succeeded" || latest.OperationID == originalID || latest.SourceDir != sourceB || latest.Action != "create" || latest.Response.Disposition != "unknown" || inspected.SourceDir != sourceB || params.OperationID != latest.OperationID || !reflect.DeepEqual(out.summary.LatestMutation, latest) || !reflect.DeepEqual(out.summary.LastStage, priorStage) {
		t.Fatalf("latest Result attribution or separately retained recovery was lost: %+v %v", out.summary, out.err)
	}
}

func TestRecoveryControllerDraftAndSourceEditsPreserveAdmittedSummary(t *testing.T) {
	for _, exit := range []InputKind{Close, Interrupt} {
		t.Run(string(exit), func(t *testing.T) {
			fixtureCtx, fixtureCancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer fixtureCancel()
			fixture, engine, _, _ := recoveryUnknownGit(t, fixtureCtx)
			d := newFakeDriver()
			ctx, cancel := context.WithCancel(context.Background())
			cleanupController(t, d, cancel, make(chan struct{}))
			stage := 0
			var retained *StageOutcome
			var baseline *RecoveryBaseline
			replacement := fixture.SourceDir + "-missing"
			d.draw = func(m Model) error {
				if m.Busy || m.Closing {
					return nil
				}
				switch stage {
				case 0:
					if m.Capabilities == nil {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Recovery}
					d.inputs <- Input{Kind: ClickField, Field: OperationIDField}
					d.inputs <- Input{Kind: Paste, Text: recoveryParent}
					d.inputs <- Input{Kind: ClickAction, Action: Inspect}
					stage++
				case 1:
					if m.RecoveryBaseline == nil {
						return nil
					}
					b := clone(*m.RecoveryBaseline)
					baseline = &b
					d.inputs <- Input{Kind: ClickAction, Action: Preview}
					stage++
				case 2:
					if m.Screen != Review {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Apply}
					stage++
				case 3:
					if m.LastStage == nil {
						return nil
					}
					if !reflect.DeepEqual(m.RecoveryBaseline, baseline) {
						t.Error("successful observation changed original inspection baseline")
					}
					s := clone(*m.LastStage)
					retained = &s
					d.inputs <- Input{Kind: ClickAction, Action: Recovery}
					d.inputs <- Input{Kind: ClickField, Field: OperationIDField}
					d.inputs <- Input{Kind: ClearField}
					d.inputs <- Input{Kind: Paste, Text: recoveryOther}
					stage++
				case 4:
					if m.Recovery.OperationID != recoveryOther {
						return nil
					}
					if m.RecoveryBaseline != nil || m.Inspection != nil {
						t.Error("edited parent kept unrelated baseline/inspection")
					}
					d.inputs <- Input{Kind: ClickAction, Action: Back}
					d.inputs <- Input{Kind: ClickField, Field: SourceField}
					d.inputs <- Input{Kind: ClearField}
					d.inputs <- Input{Kind: Paste, Text: replacement}
					d.inputs <- Input{Kind: ClickAction, Action: UseSource}
					stage++
				case 5:
					if m.SourceDir != replacement {
						return nil
					}
					d.inputs <- Input{Kind: exit}
					stage++
				}
				return nil
			}
			type result struct {
				summary ExitSummary
				err     error
			}
			done := make(chan result, 1)
			go func() {
				summary, err := Run(ctx, d, engine, Options{SourceDir: fixture.SourceDir})
				done <- result{summary, err}
			}()
			out := waitTest(t, done)
			waitTest(t, d.finalized)
			if exit == Close && out.err != nil || exit == Interrupt && !errors.Is(out.err, context.Canceled) {
				t.Fatal("unexpected exit error", out.err)
			}
			if stage != 6 || baseline == nil || retained == nil || retained.Err != "" || retained.Response.Disposition != "succeeded" || retained.Response.Error != nil || retained.Response.OperationID == nil || *retained.Response.OperationID != retained.OperationID || retained.Response.AttemptID == nil || *retained.Response.AttemptID != retained.AttemptID || retained.Response.Receipt == nil || retained.Response.Receipt.OperationID != retained.OperationID || retained.Response.Receipt.PendingPhase != "git" || retained.Response.Receipt.Phases.Git.State != "unknown" || retained.Response.Receipt.Status != baseline.Response.Receipt.Status || !reflect.DeepEqual(retained.Response.Receipt.Phases, baseline.Response.Receipt.Phases) || retained.OperationID != recoveryParent || retained.SourceDir != fixture.SourceDir || retained.AttemptID == "" || retained.AttemptID == retained.OperationID || out.summary.Operation != nil || out.summary.RecoveryBaseline != nil || out.summary.SourceDir != replacement || !reflect.DeepEqual(out.summary.LastStage, retained) || !reflect.DeepEqual(out.summary.LatestMutation, retained) {
				t.Fatalf("manual recovery outcome disappeared or was relabeled after edit/source/quit: %+v", out.summary)
			}
		})
	}
}
