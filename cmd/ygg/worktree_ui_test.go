package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
	"yggdrasil/internal/worktreeui"
)

func TestWorktreeUIHelpAndNoninteractiveRefusal(t *testing.T) {
	base := t.TempDir()
	source, state, data := filepath.Join(base, "no-repository"), filepath.Join(base, "state"), filepath.Join(base, "data")
	for _, tc := range []struct {
		args []string
		code int
		text string
	}{
		{[]string{"worktree", "ui", "--help"}, 0, "j/k"},
		{[]string{"worktree", "ui"}, 1, "requires interactive"},
		{[]string{"worktree", "ui", "--json"}, 2, "not defined"},
		{[]string{"worktree", "ui", "unexpected"}, 2, "no positional"},
	} {
		var out, stderr bytes.Buffer
		args := append([]string{"-C", source, "--data-root", data, "--state-root", state}, tc.args...)
		code := runWithInput(args, strings.NewReader(""), &out, &stderr)
		if code != tc.code || !strings.Contains(out.String()+stderr.String(), tc.text) {
			t.Fatalf("%v: exit %d, stdout=%q stderr=%q", tc.args, code, &out, &stderr)
		}
	}
	for _, path := range []string{source, state, data} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("UI help/refusal performed discovery or initialized state", path, err)
		}
	}
}

func TestWorktreeUIUsesTypedEngineAndPrintsRetainedResult(t *testing.T) {
	base := t.TempDir()
	source, state, data := filepath.Join(base, "source"), filepath.Join(base, "state"), filepath.Join(base, "data")
	original := "/owned/source\x1b[31m\u202e"
	id := "12345678-1234-4234-8234-123456789abc"
	response := worktree.Response{Contract: worktree.Contract, Version: worktree.Version, OperationID: &id, Disposition: "unknown", Phases: &worktree.Phases{
		Git: worktree.Phase{State: "unknown"}, Attachment: worktree.Phase{State: "not_attempted"}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"},
	}}
	for _, runErr := range []error{nil, context.Canceled, errors.New("terminal unavailable")} {
		var out, stderr bytes.Buffer
		called := 0
		services := uiServices{
			terminal: func(io.Reader, io.Writer) bool { return true },
			driver:   func() (worktreeui.Driver, error) { return nil, nil },
			run: func(_ context.Context, _ worktreeui.Driver, backend worktreeui.Backend, options worktreeui.Options) (worktreeui.ExitSummary, error) {
				called++
				engine, ok := backend.(worktree.Engine)
				if !ok || engine.DataRoot != data || engine.StateRoot != state || options.SourceDir != source {
					t.Fatal("UI forked lifecycle roots or failed to resolve the source", options)
				}
				return worktreeui.ExitSummary{SourceDir: original, Operation: &response}, runErr
			},
		}
		code := runWorktreeUIWith(nil, source, data, state, strings.NewReader(""), &out, &stderr, services)
		want := 1
		if errors.Is(runErr, context.Canceled) {
			want = 130
		}
		if called != 1 || code != want || !strings.Contains(out.String(), id) || !strings.Contains(out.String(), "Closing is not rollback") || strings.ContainsAny(out.String(), "\x1b\u202e") {
			t.Fatalf("result/cancellation lost after terminal teardown: exit=%d stdout=%q stderr=%q", code, &out, &stderr)
		}
	}
}

func TestWorktreeUIRefusesBeforeCreatingTerminal(t *testing.T) {
	services := uiServices{
		terminal: func(io.Reader, io.Writer) bool { return false },
		driver: func() (worktreeui.Driver, error) {
			t.Fatal("noninteractive call created terminal")
			return nil, nil
		},
	}
	var out, stderr bytes.Buffer
	if code := runWorktreeUIWith(nil, t.TempDir(), "/fixture/private", "/fixture/state", strings.NewReader(""), &out, &stderr, services); code != 1 {
		t.Fatal("redirected UI accepted", code)
	}
}

func TestWorktreeUIExitKeepsParentAndRecoveryAttemptSeparate(t *testing.T) {
	parent, attempt := "12345678-1234-4234-8234-123456789abc", "89898989-8989-4989-8989-898989898989"
	for _, tc := range []struct {
		name, action, disposition, prepareErr string
		runErr                                error
		want                                  int
	}{
		{name: "observation", action: "operation.reconcile", disposition: "succeeded", want: 0},
		{name: "retry partial", action: "operation.retry", disposition: "partial", want: 1},
		{name: "preparation failure", action: "operation.retry", prepareErr: "owned request error\x1b", want: 1},
		{name: "interrupted", action: "operation.retry", disposition: "unknown", runErr: context.Canceled, want: 130},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			original := worktree.Response{OperationID: &parent, Disposition: "unknown", Phases: &worktree.Phases{Git: worktree.Phase{State: "unknown"}}}
			stage := worktreeui.StageOutcome{
				SourceDir: "/original/source\u202e", OperationID: parent, AttemptID: attempt, Action: tc.action, Err: tc.prepareErr,
				Response: worktree.Response{OperationID: &parent, AttemptID: &attempt, Disposition: tc.disposition, Receipt: &worktree.Receipt{OperationID: attempt}, Phases: &worktree.Phases{Git: worktree.Phase{State: "unknown"}}},
			}
			services := uiServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				driver:   func() (worktreeui.Driver, error) { return nil, nil },
				run: func(context.Context, worktreeui.Driver, worktreeui.Backend, worktreeui.Options) (worktreeui.ExitSummary, error) {
					return worktreeui.ExitSummary{
						SourceDir: "/original/source", Operation: &original,
						RecoveryBaseline: &worktreeui.RecoveryBaseline{SourceDir: "/original/source", OperationID: parent, FromInspection: true, Response: original},
						LastStage:        &stage,
					}, tc.runErr
				},
			}
			code := runWorktreeUIWith(nil, "/different/browser", "/fixture/private", "/fixture/state", strings.NewReader(""), &out, &stderr, services)
			if code != tc.want || !strings.Contains(out.String(), "Inspected recovery parent") || !strings.Contains(out.String(), "Recovery attempt") || !strings.Contains(out.String(), parent) || !strings.Contains(out.String(), attempt) || strings.Contains(out.String(), "/different/browser") || strings.ContainsAny(out.String(), "\x1b\u202e") {
				t.Fatalf("lost recovery attribution: code=%d out=%q err=%q", code, &out, &stderr)
			}
			if tc.action == "operation.reconcile" && !strings.Contains(out.String(), "Execution outcomes were not resolved or resumed") {
				t.Fatal("observation success claimed execution recovery", &out)
			}
			if original.Disposition != "unknown" || original.Phases.Git.State != "unknown" {
				t.Fatal("printing recovery rewrote original evidence")
			}
		})
	}
}

func TestWorktreeUIExitUsesLatestMutationNotOlderRecoverySuccess(t *testing.T) {
	oldID, latestID := "12345678-1234-4234-8234-123456789abc", "78787878-7878-4787-8787-787878787878"
	for _, prepError := range []bool{false, true} {
		var out, stderr bytes.Buffer
		latest := &worktreeui.StageOutcome{SourceDir: "/latest-source", OperationID: latestID, Action: "create", Response: worktree.Response{OperationID: &latestID, Disposition: "unknown"}}
		if prepError {
			latest.Response = worktree.Response{}
			latest.Err = "owned preparation failure"
		}
		services := uiServices{
			terminal: func(io.Reader, io.Writer) bool { return true },
			driver:   func() (worktreeui.Driver, error) { return nil, nil },
			run: func(context.Context, worktreeui.Driver, worktreeui.Backend, worktreeui.Options) (worktreeui.ExitSummary, error) {
				return worktreeui.ExitSummary{
					SourceDir: "/old-source", Operation: &worktree.Response{OperationID: &oldID, Disposition: "succeeded"},
					LastStage:      &worktreeui.StageOutcome{SourceDir: "/old-source", OperationID: oldID, AttemptID: "89898989-8989-4989-8989-898989898989", Action: "operation.retry", Response: worktree.Response{Disposition: "succeeded"}},
					LatestMutation: latest,
				}, nil
			},
		}
		if code := runWorktreeUIWith(nil, "/browser", "/private", "/state", strings.NewReader(""), &out, &stderr, services); code != 1 || !strings.Contains(out.String(), latestID) || !strings.Contains(out.String(), "/latest-source") {
			t.Fatal("older stage success masked latest failure", code, &out, &stderr)
		}
	}
}

func TestWorktreeUIInspectionSummaryDoesNotHideUnknownExecution(t *testing.T) {
	var out bytes.Buffer
	printUIRecoveryResponse(&out, worktree.Response{
		Disposition: "succeeded", Historical: true,
		Receipt: &worktree.Receipt{OperationID: "12345678-1234-4234-8234-123456789abc", Status: "uncertain", PendingPhase: "git", Phases: worktree.Phases{Git: worktree.Phase{State: "unknown"}}},
	})
	for _, want := range []string{`Disposition: "succeeded"`, `Receipt status: "uncertain"`, `pending phase: "git"`, `Git="unknown"`} {
		if !strings.Contains(out.String(), want) {
			t.Fatal("inspection success hid unknown execution evidence", want, &out)
		}
	}
}

func TestWorktreeUIPreferencesOutcomeAndLatestWriteStatus(t *testing.T) {
	id := "12345678-1234-4234-8234-123456789abc"
	for _, tc := range []struct {
		name        string
		publication worktree.Publication
		prefsErr    error
		latestPrefs bool
		native      string
		want        int
	}{
		{"saved after unknown native", worktree.PublishedSynced, nil, true, "unknown", 0},
		{"uncertain after successful native", worktree.PublishedUnconfirmed, errors.New("owned sync failure\x1b"), true, "succeeded", 1},
		{"not published", worktree.NotPublished, errors.New("stale original"), true, "succeeded", 1},
		{"close error after sync", worktree.PublishedSynced, errors.New("release unconfirmed"), true, "succeeded", 1},
		{"new native failure after save", worktree.PublishedSynced, nil, false, "unknown", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			services := uiServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				driver:   func() (worktreeui.Driver, error) { return nil, nil },
				run: func(context.Context, worktreeui.Driver, worktreeui.Backend, worktreeui.Options) (worktreeui.ExitSummary, error) {
					return worktreeui.ExitSummary{
						LatestMutation:       &worktreeui.StageOutcome{SourceDir: "/native", OperationID: id, Action: "create", Response: worktree.Response{OperationID: &id, Disposition: tc.native}},
						LatestWasPreferences: tc.latestPrefs,
						PreferenceOutcome: &worktreeui.PreferencesOutcome{
							SourceDir: "/settings\u202e", DocumentKind: worktreeui.PlacementPreferences, Err: tc.prefsErr,
							Result: worktree.PreferencesSaveResult{Publication: tc.publication, NamespaceInitialized: true},
						},
					}, nil
				},
			}
			code := runWorktreeUIWith(nil, "/browser", "/private", "/state", strings.NewReader(""), &out, &stderr, services)
			if code != tc.want || !strings.Contains(out.String(), "Preferences document:") || !strings.Contains(out.String(), "Namespace metadata initialized: true") || strings.ContainsAny(out.String(), "\x1b\u202e") {
				t.Fatal("preferences certainty/latest-write status lost", code, &out, &stderr)
			}
		})
	}
}
