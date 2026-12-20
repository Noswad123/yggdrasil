//go:build linux || darwin

package worktreeui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/store"
	"yggdrasil/internal/worktree"
)

// Recovery fixtures deliberately expect native partial/refused responses. Keep
// executeEffects strict for the existing successful create/remove fixtures.
func recoveryCompletion(t *testing.T, ctx context.Context, backend Backend, e Effect, disposition, code string) (Completion, worktree.Request) {
	t.Helper()
	req, err := PrepareEffect(e)
	if err != nil {
		t.Fatal(err)
	}
	if recoveryPreview(e.Kind) {
		e.OperationID, e.AttemptID, e.RequestID = req.OperationID, req.AttemptID, req.RequestID
	} else if e.Kind == PreviewCreate || e.Kind == PreviewRemove {
		e.OperationID = req.OperationID
	}
	r := backend.Handle(ctx, req)
	if r.Disposition != disposition || code == "" && r.Error != nil || code != "" && (r.Error == nil || r.Error.Code != code) {
		t.Fatalf("unexpected native %s outcome: %+v", e.Kind, r)
	}
	return Completion{Effect: e, Response: r}, req
}

func recoveryStep(t *testing.T, ctx context.Context, backend Backend, m Model, effects []Effect, disposition, code string) (Model, Completion, worktree.Request) {
	t.Helper()
	if len(effects) != 1 {
		t.Fatal("expected exactly one recovery fixture call")
	}
	c, req := recoveryCompletion(t, ctx, backend, effects[0], disposition, code)
	n, follow := Complete(m, c)
	if len(follow) != 0 {
		t.Fatal("recovery chained an automatic call")
	}
	return n, c, req
}

func recoveryRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func recoveryWrite(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func recoveryQuote(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'" }

func recoveryHook(t *testing.T, base, repo, body string) {
	t.Helper()
	hooks := filepath.Join(base, "owned-hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	recoveryWrite(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\nset -eu\n"+body+"\n", 0700)
	fixtureGit(t, repo, "config", "core.hooksPath", hooks)
}

func recoveryFailedAttachment(t *testing.T, ctx context.Context) (Model, worktree.Engine, string, string, string) {
	t.Helper()
	base, repo, engine := ownedFixture(t)
	mgr, err := store.New(repo, engine.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Init(); err != nil {
		t.Fatal(err)
	}
	recoveryWrite(t, filepath.Join(repo, ".env.recovery"), "OWNED_RECOVERY_FIXTURE", 0600)
	if err := mgr.Track(".env.recovery"); err != nil {
		t.Fatal(err)
	}
	target, marker := filepath.Join(base, "checkout"), filepath.Join(base, "hook-count")
	conflict := filepath.Join(target, ".env.recovery")
	recoveryHook(t, base, repo, "printf 'once\\n' >> "+recoveryQuote(marker)+"\nprintf owned-conflict > "+recoveryQuote(conflict))
	m, _ := click(NewModel(Options{SourceDir: repo}), Create)
	m = focus(m, PathField)
	m, _ = Update(m, Input{Kind: Paste, Text: target})
	m, effects := click(m, Preview)
	m, _, _ = recoveryStep(t, ctx, engine, m, effects, "preview", "")
	if m.Frozen == nil {
		t.Fatal("create fixture did not freeze", m.Message)
	}
	m, effects = click(m, Apply)
	m, _, _ = recoveryStep(t, ctx, engine, m, effects, "partial", "attachment_blocked")
	if m.Operation == nil || m.Operation.Receipt == nil || m.Operation.Phases.Git.State != "succeeded" || m.Operation.Phases.Attachment.State != "failed" {
		t.Fatal("fixture did not create clean failed attachment")
	}
	if m.LatestMutation == nil || m.LatestMutation.Action != "create" || m.LatestMutation.SourceDir != repo || m.LatestMutation.OperationID != *m.Operation.OperationID || m.LatestMutation.AttemptID != "" || !reflect.DeepEqual(m.LatestMutation.Response, *m.Operation) {
		t.Fatal("native create latest status did not recover plan identity from plan-only admission")
	}
	if string(recoveryRead(t, conflict)) != "owned-conflict" {
		t.Fatal("refusing to remove unowned conflict")
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	ns, err := worktree.ObserveNamespace(ctx, engine, repo)
	if err != nil {
		t.Fatal(err)
	}
	return m, engine, marker, filepath.Join(ns.Root, "operations", *m.Operation.OperationID+".json"), target
}

func TestRecoveryRealAttachmentSavedReplayKeepsOriginalReceiptAndPhases(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, engine, marker, parentPath, target := recoveryFailedAttachment(t, ctx)
	original, parentBytes := clone(*m.Operation), recoveryRead(t, parentPath)
	m, effects := click(m, Recovery)
	if len(effects) != 0 {
		t.Fatal("entry made a call")
	}
	m, _ = click(m, ToggleRecoveryChoice)
	m, effects = click(m, Preview)
	m, preview, _ := recoveryStep(t, ctx, engine, m, effects, "preview", "")
	if m.Frozen == nil || m.Frozen.ReturnScreen != RecoveryForm {
		t.Fatal("attachment retry did not freeze", m.Message)
	}
	data, err := json.Marshal(m.Frozen.Plan)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := worktree.DecodeSavedPlan(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	m, effects = click(m, Apply)
	admitted := clone(m)
	apply, err := PrepareEffect(effects[0])
	if err != nil {
		t.Fatal(err)
	}
	want, err := worktree.SavedPlanRequest(plan, plan.OperationID, apply.RequestID)
	if err != nil || !reflect.DeepEqual(apply, want) || apply.AttemptID != preview.Effect.AttemptID || apply.OperationID != *original.OperationID {
		t.Fatal("apply changed saved parent, attempt, full plan or guards", err)
	}
	m, completed, _ := recoveryStep(t, ctx, engine, m, effects, "succeeded", "")
	stage := m.LastStage
	if !reflect.DeepEqual(m.LatestMutation, stage) {
		t.Fatal("native recovery did not replace latest mutation status")
	}
	if stage == nil || stage.AttemptID != apply.AttemptID || stage.OperationID != apply.OperationID || stage.Response.Receipt == nil || stage.Response.Receipt.OperationID != apply.AttemptID || stage.Response.Phases.Git.State != "not_attempted" || stage.Response.Phases.Attachment.State != "succeeded" || !m.ResultIsRecovery {
		t.Fatal("native stage outcome or identity lost")
	}
	if !reflect.DeepEqual(*m.Operation, original) || !reflect.DeepEqual(m.RecoveryBaseline.Response, original) {
		t.Fatal("attempt phases merged into original cached parent")
	}
	if _, err := os.Readlink(filepath.Join(target, ".env.recovery")); err != nil {
		t.Fatal("retry did not attach", err)
	}
	replay := engine.Handle(ctx, apply)
	if !replay.Historical || replay.Error != nil || !reflect.DeepEqual(replay.Receipt, stage.Response.Receipt) {
		t.Fatal("exact saved attempt did not replay", replay.Error)
	}
	if string(recoveryRead(t, marker)) != "once\n" || !bytes.Equal(parentBytes, recoveryRead(t, parentPath)) {
		t.Fatal("retry/replay repeated Git hook or rewrote parent receipt")
	}
	for _, edit := range []func(*Effect){
		func(e *Effect) { e.CallID++ },
		func(e *Effect) { e.OperationID = recoveryOther },
		func(e *Effect) { e.AttemptID = recoveryOther },
		func(e *Effect) { e.SourceDir += "/other" },
		func(e *Effect) { e.Plan.Path += "/other" },
	} {
		c := clone(completed)
		edit(&c.Effect)
		n, _ := Complete(admitted, c)
		if !reflect.DeepEqual(n, admitted) {
			t.Fatal("same-kind unrelated completion consumed pending apply or evidence")
		}
		if c.Effect.CallID == admitted.Pending.CallID {
			if _, err := PrepareEffect(c.Effect); err == nil {
				t.Fatal("apply preparation accepted unbound identity/source or damaged plan")
			}
		}
	}
	// Duplicates, unrelated identities, and same-call altered plans never replace
	// either the retained parent or the last admitted stage.
	before := clone(m)
	for _, edit := range []func(*Completion){func(*Completion) {}, func(c *Completion) { c.Effect.CallID++ }, func(c *Completion) { c.Effect.AttemptID = recoveryOther }} {
		c := clone(completed)
		edit(&c)
		c.Response.Disposition = "unrelated"
		n, _ := Complete(m, c)
		if !reflect.DeepEqual(n, before) {
			t.Fatal("unmatched completion overwrote retained outcome")
		}
	}
}

// Construct a real durable before-Start crash cut through exported ledger APIs.
// The native storage plan is recovered from the public create evidence's
// internal digest; no raw receipt is written or production fault API introduced.
func recoveryUnknownGit(t *testing.T, ctx context.Context) (Model, worktree.Engine, string, string) {
	t.Helper()
	base, repo, engine := ownedFixture(t)
	target, marker := filepath.Join(base, "never-started"), filepath.Join(base, "hook-count")
	recoveryHook(t, base, repo, "printf 'unexpected\\n' >> "+recoveryQuote(marker))
	e := Effect{Kind: PreviewCreate, SourceDir: repo, OperationID: recoveryParent, Create: worktree.CreateParams{BranchMode: "new", Path: target}}
	c, req := recoveryCompletion(t, ctx, engine, e, "preview", "")
	plan := clone(*c.Response.Plan)
	var evidence struct {
		InternalDigest string `json:"internal_digest"`
	}
	if err := json.Unmarshal(plan.Evidence, &evidence); err != nil || evidence.InternalDigest == "" {
		t.Fatal("missing native create digest", err)
	}
	plan.Evidence, plan.Digest = nil, evidence.InternalDigest
	intent := worktree.OriginalIntent{Action: "create", SourceDir: repo, Params: req.Params, DataRoot: engine.DataRoot, StateRoot: engine.StateRoot}
	owner, err := worktree.AcquireOwner(ctx, engine, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	ledger := worktree.NewLedger(owner)
	prepared, err := ledger.Prepare(intent, plan)
	if err != nil {
		t.Fatal("prepare valid durable fixture", err)
	}
	_, pending, err := ledger.BeginPhase(plan.OperationID, prepared.Receipt.Revision, "git")
	if err != nil || pending.PendingPhase != "git" || pending.Phases.Git.State != "unknown" {
		t.Fatal("durable pending fixture", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	m, _ := click(NewModel(Options{SourceDir: repo}), Recovery)
	m = focus(m, OperationIDField)
	m, _ = Update(m, Input{Kind: Paste, Text: plan.OperationID})
	m, effects := click(m, Inspect)
	m, _, _ = recoveryStep(t, ctx, engine, m, effects, "succeeded", "")
	if m.Operation != nil || m.RecoveryBaseline == nil || !m.RecoveryBaseline.FromInspection || m.RecoveryBaseline.Response.Receipt == nil || m.RecoveryBaseline.Response.Receipt.PendingPhase != "git" || m.RecoveryBaseline.Response.Receipt.Phases.Git.State != "unknown" || m.RecoveryBaseline.Response.Receipt.Status != "applying" {
		t.Fatal("manual restart inspection promoted or lost pending baseline")
	}
	return m, engine, target, marker
}

func TestRecoveryRealObserveUnknownGitIsMetadataOnlyAndEmptyPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, engine, target, marker := recoveryUnknownGit(t, ctx)
	baseline := clone(*m.RecoveryBaseline)
	head := fixtureGit(t, m.SourceDir, "rev-parse", "HEAD")
	m, effects := click(m, Preview)
	m, c, _ := recoveryStep(t, ctx, engine, m, effects, "preview", "")
	if m.Frozen == nil || m.Frozen.Plan.Path != "" {
		t.Fatal("native observe empty path rejected", m.Message)
	}
	applyState := clone(m)
	m, effects = click(m, Apply)
	m, _, req := recoveryStep(t, ctx, engine, m, effects, "succeeded", "")
	if req.AttemptID != c.Effect.AttemptID || req.OperationID != baseline.OperationID || m.Operation != nil || m.LastStage == nil || m.LastStage.Action != "operation.reconcile" || m.LastStage.SourceDir != req.SourceDir || m.LastStage.OperationID != req.OperationID || m.LastStage.AttemptID != req.AttemptID || m.LastStage.Err != "" || !reflect.DeepEqual(*m.RecoveryBaseline, baseline) {
		t.Fatal("observation lost identity/baseline or promoted original operation")
	}
	observed := m.LastStage.Response
	if observed.Error != nil || observed.OperationID == nil || *observed.OperationID != req.OperationID || observed.AttemptID == nil || *observed.AttemptID != req.AttemptID || observed.Receipt == nil || observed.Receipt.OperationID != req.OperationID || observed.Receipt.PendingPhase != "git" || observed.Receipt.Status != baseline.Response.Receipt.Status || !reflect.DeepEqual(observed.Receipt.Phases, baseline.Response.Receipt.Phases) || observed.Receipt.Phases.Git.State != "unknown" || observed.Receipt.LatestReconciliation == nil {
		t.Fatal("successful observation acknowledgment changed unresolved parent Git evidence")
	}
	read := engine.Handle(ctx, worktree.Request{Version: worktree.Version, RequestID: "read-after", Action: "operation.inspect", SourceDir: m.Recovery.SourceDir, Params: mustRecoveryJSON(t, worktree.InspectParams{OperationID: recoveryParent})})
	if read.Error != nil || read.Receipt == nil || read.Receipt.PendingPhase != "git" || read.Receipt.Status != baseline.Response.Receipt.Status || !reflect.DeepEqual(read.Receipt.Phases, baseline.Response.Receipt.Phases) || read.Receipt.Phases.Git.State != "unknown" || read.Receipt.LatestReconciliation == nil {
		t.Fatal("observation resumed or resolved unknown Git", read.Error)
	}
	replay := engine.Handle(ctx, req)
	if replay.Disposition != "succeeded" || replay.Error != nil || !replay.Historical || replay.OperationID == nil || *replay.OperationID != req.OperationID || replay.AttemptID == nil || *replay.AttemptID != req.AttemptID || !reflect.DeepEqual(replay.Receipt, observed.Receipt) {
		t.Fatal("observation exact replay changed acknowledgment, identity or unresolved receipt", replay.Error)
	}
	for _, path := range []string{target, marker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("observation ran Git/hook", path, err)
		}
	}
	if fixtureGit(t, m.SourceDir, "rev-parse", "HEAD") != head {
		t.Fatal("observation changed Git")
	}
	retainedStage := clone(*m.LastStage)
	m, _ = click(m, Recovery)
	m, _ = click(m, ToggleRecoveryChoice)
	m, effects = click(m, Preview)
	m, _, _ = recoveryStep(t, ctx, engine, m, effects, "refused", "operation_conflict")
	if m.Frozen != nil || m.LastResponse == nil || m.LastResponse.Error == nil || !reflect.DeepEqual(*m.LastStage, retainedStage) || !reflect.DeepEqual(*m.RecoveryBaseline, baseline) {
		t.Fatal("refused retry authorized repair or overwrote admitted observation/baseline")
	}
	// Explicit completion doubles cover errors, partial/unknown outcomes and
	// replay without receipts, independently of successful native observation.
	for _, mode := range []string{"error", "partial", "unknown", "replay"} {
		n, effects := click(clone(applyState), Apply)
		n.Closing = true
		n.SourceGeneration++
		r := worktree.Response{Disposition: mode, Historical: mode == "replay", Repository: &worktree.Repository{GitDir: "/native"}}
		completion := Completion{Effect: effects[0], Response: r}
		if mode == "error" {
			completion.Err = errors.New("native transport interrupted")
		}
		n, _ = Complete(n, completion)
		if n.Busy || n.LastStage == nil || n.LastStage.Response.Disposition != mode || n.LastStage.SourceDir != req.SourceDir || n.LastStage.OperationID != req.OperationID || n.LastStage.AttemptID != req.AttemptID || n.LastStage.Response.Repository.GitDir != "/native" || !reflect.DeepEqual(*n.RecoveryBaseline, baseline) {
			t.Fatal("admitted outcome lost on close/stale/error", mode)
		}
		if mode == "error" && n.LastStage.Err == "" {
			t.Fatal("preparation/transport error not retained")
		}
		if clone(n).LastStage.Response.Repository.GitDir != "/native" {
			t.Fatal("stage clone lost GitDir")
		}
	}
}

func mustRecoveryJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertStaleRecoveryPreview(t *testing.T, m Model, c Completion) {
	t.Helper()
	before := clone(m)
	n, effects := Complete(m, c)
	if !reflect.DeepEqual(m, before) || len(effects) != 0 || n.Busy || n.Pending != nil || n.Frozen != nil || n.Screen == Review || n.Message == "" {
		t.Fatal("stale recovery preview mutated its input, retained admission or authorized review")
	}
	if !reflect.DeepEqual(n.LastResponse, before.LastResponse) || !reflect.DeepEqual(n.LastStage, before.LastStage) || !reflect.DeepEqual(n.LatestMutation, before.LatestMutation) || !reflect.DeepEqual(n.RecoveryBaseline, before.RecoveryBaseline) {
		t.Fatal("stale recovery preview replaced previously accepted response or mutation evidence")
	}
	n, effects = click(n, Apply)
	if len(effects) != 0 || n.Busy {
		t.Fatal("stale recovery preview authorized Apply")
	}
}

func TestRecoveryNativePreviewBindingsRejectValidUnrelatedPlans(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	base, engine, _, _, _ := recoveryFailedAttachment(t, ctx)
	base, _ = click(base, Recovery)
	for _, choice := range []RecoveryChoice{Observe, RetryAttachment} {
		for _, test := range []struct {
			name   string
			edit   func(*Model, *Completion)
			accept bool
			stale  bool
		}{
			{name: "matching", accept: true},
			{name: "separately_bound_browser_source", edit: func(m *Model, _ *Completion) { m.SourceDir = "/other-browser" }, accept: true},
			{name: "source", edit: func(m *Model, _ *Completion) { m.Recovery.SourceDir += "/other" }},
			{name: "parent", edit: func(m *Model, _ *Completion) { m.Recovery.OperationID = recoveryOther }},
			{name: "choice", edit: func(m *Model, _ *Completion) {
				if m.Recovery.Choice == Observe {
					m.Recovery.Choice = RetryAttachment
				} else {
					m.Recovery.Choice = Observe
				}
			}},
			{name: "pending_parent", edit: func(m *Model, _ *Completion) { m.Pending.OperationID = recoveryOther }},
			{name: "pending_attempt", edit: func(m *Model, _ *Completion) { m.Pending.AttemptID = recoveryOther }},
			{name: "response_parent", edit: func(_ *Model, c *Completion) { id := recoveryOther; c.Response.OperationID = &id }},
			{name: "response_attempt", edit: func(_ *Model, c *Completion) { id := recoveryOther; c.Response.AttemptID = &id }},
			{name: "response_request", edit: func(_ *Model, c *Completion) { c.Response.RequestID = "unrelated" }},
			{name: "response_version", edit: func(_ *Model, c *Completion) { c.Response.Version++ }},
			{name: "damaged_plan", edit: func(_ *Model, c *Completion) { c.Response.Plan.Digest = "damaged" }},
			{name: "wrong_form", edit: func(m *Model, _ *Completion) { m.Screen = CreateForm }},
			{name: "revision", edit: func(m *Model, _ *Completion) { m.FormRevision++ }, stale: true},
			{name: "generation", edit: func(m *Model, _ *Completion) { m.SourceGeneration++ }, stale: true},
			{name: "host_scope", edit: func(m *Model, _ *Completion) { m.Pending.Retry.Stage = "host"; m.Pending.Reconcile.Mode = "host" }},
		} {
			t.Run(string(choice)+"/"+test.name, func(t *testing.T) {
				m := clone(base)
				m.Recovery.Choice = choice
				m, effects := click(m, Preview)
				c, _ := recoveryCompletion(t, ctx, engine, effects[0], "preview", "")
				if test.edit != nil {
					test.edit(&m, &c)
				}
				if test.stale {
					assertStaleRecoveryPreview(t, m, c)
				} else {
					assertPreviewBinding(t, m, c, test.accept)
				}
			})
		}
	}
	// A fully valid native plan for the other recovery action is not authority
	// for this preview, even with the same parent/source/call correlation.
	for _, choice := range []RecoveryChoice{Observe, RetryAttachment} {
		m := clone(base)
		m.Recovery.Choice = choice
		m, effects := click(m, Preview)
		e := effects[0]
		if choice == Observe {
			e.Kind, e.Retry = PreviewAttachmentRetry, worktree.RetryParams{Stage: "attachment"}
		} else {
			e.Kind, e.Reconcile = PreviewObserveReconcile, worktree.ReconcileParams{Mode: "observe"}
		}
		c, _ := recoveryCompletion(t, ctx, engine, e, "preview", "")
		c.Effect.Kind = effects[0].Kind
		assertPreviewBinding(t, m, c, false)
	}
}
