package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"yggdrasil/internal/store"
	"yggdrasil/internal/worktree"
)

// In-process CLI tests execute the same private self-executable anchor path as
// the real CLI. The Go test entry point does not call main(), so dispatch the
// fixed helper invocation here before the testing flag parser runs.
func init() {
	if handled, code := worktree.RunProcessAnchor(os.Args[1:]); handled {
		os.Exit(code)
	}
}

func lifecycleCall(t *testing.T, want int, input string, args ...string) worktree.Response {
	t.Helper()
	var out, stderr bytes.Buffer
	if code := runWithInput(args, strings.NewReader(input), &out, &stderr); code != want {
		t.Fatalf("exit %d want %d: %s %s", code, want, &out, &stderr)
	}
	var r worktree.Response
	d := json.NewDecoder(&out)
	if err := d.Decode(&r); err != nil {
		t.Fatalf("invalid result: %v: %s", err, &out)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatal("multiple/non-JSON responses", err)
	}
	return r
}

func TestLifecycleHostFlagsAreRetiredWithoutEffects(t *testing.T) {
	base, repo, data := cliFixture(t)
	state := filepath.Join(base, "lifecycle-state")
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree"}
	for _, action := range []string{"open", "create"} {
		t.Run(action, func(t *testing.T) {
			target := repo
			if action == "create" {
				target = filepath.Join(base, "never-created")
			}
			for _, hostFlags := range [][]string{
				{"--host", "kitsune"},
				{"--host-endpoint", "endpoint"},
				{"--host-instance", "incarnation"},
				{"--presentation-mode", "create"},
				{"--reuse-source-operation-id", "12345678-1234-4234-8234-123456789abc"},
				{"--ready-retry-operation-id", "12345678-1234-4234-8234-123456789abc"},
			} {
				args := append(append([]string{}, prefix...), action, "--path", target, "--json")
				args = append(args, hostFlags...)
				var out, stderr bytes.Buffer
				if code := runWithInput(args, strings.NewReader(""), &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "flag provided but not defined") {
					t.Fatal("retired host flag was accepted", hostFlags, code, &out, &stderr)
				}
			}
		})
	}
	for _, path := range []string{data, state, filepath.Join(base, "never-created")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("retired host flag wrote state", path, err)
		}
	}
}

func TestLifecycleHostStagesCannotAdmitNewWork(t *testing.T) {
	base, repo, data := cliFixture(t)
	state := filepath.Join(base, "lifecycle-state")
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree", "operation"}
	for _, args := range [][]string{
		{"retry", "12345678-1234-4234-8234-123456789abc", "--stage", "host"},
		{"reconcile", "12345678-1234-4234-8234-123456789abc", "--mode", "host"},
	} {
		command := append(append([]string{}, prefix...), args...)
		command = append(command, "--attempt-id", "89898989-8989-4989-8989-898989898989", "--json")
		r := lifecycleCall(t, 1, "", command...)
		if r.Error == nil || r.Error.Code != "action_unavailable" || r.Receipt != nil || r.Plan != nil {
			t.Fatal("new retired host stage was admitted", r.Error)
		}
	}
	for _, path := range []string{data, state, filepath.Join(repo, ".git", "yggdrasil-worktree.lock"), filepath.Join(repo, ".git", "yggdrasil-worktree-owner.v1.json")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("retired host stage wrote state", path, err)
		}
	}
}

func TestLifecycleLeftoverRecoveryRequiresExplicitModeAndOrigin(t *testing.T) {
	base, repo, data := cliFixture(t)
	state := filepath.Join(base, "lifecycle-state")
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree", "remove", "--json"}
	for _, flags := range [][]string{
		{"--mode", "recover_leftover"},
		{"--origin-operation-id", "12345678-1234-4234-8234-123456789abc"},
		{"--mode", "automatic_cleanup"},
	} {
		args := append(append([]string{}, prefix...), flags...)
		r := lifecycleCall(t, 2, "", args...)
		if r.Error == nil || r.Error.Code != "invalid_request" {
			t.Fatal("ambiguous cleanup mode accepted", r.Error)
		}
	}
	args := append(append([]string{}, prefix...), "--mode", "recover_leftover", "--origin-operation-id", "12345678-1234-4234-8234-123456789abc", "--path", repo, "--checkout-ref", strings.Repeat("a", 64), "--quiescent")
	r := lifecycleCall(t, 1, "", args...)
	if r.Error == nil || r.Error.Code != "state_blocked" || r.Receipt != nil {
		t.Fatal("CLI invented recovery evidence", r.Error)
	}
	for _, path := range []string{state, data, filepath.Join(repo, ".git", "yggdrasil-worktree.lock")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("unproven cleanup wrote state", path, err)
		}
	}
}

func TestLifecycleCheckpointCLI(t *testing.T) {
	base, repo, data := cliFixture(t)
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(base, "data"))
	state := filepath.Join(base, "lifecycle")
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree"}
	call := func(want int, args ...string) worktree.Response {
		t.Helper()
		return lifecycleCall(t, want, "", append(append([]string{}, prefix...), args...)...)
	}
	c := lifecycleCall(t, 0, "", "capabilities", "--json")
	if c.Capabilities == nil || len(c.Capabilities.ApplyActions) != 4 || c.Capabilities.Checkpoint != "reviewed_public_workflow" {
		t.Fatal("CLI overstates capability")
	}
	l := call(0, "list", "--json")
	if l.Page == nil || len(l.Page.Items) != 1 || l.Page.Items[0].Path != repo || l.Page.Items[0].CheckoutID != nil {
		t.Fatal("invalid inventory")
	}
	o := call(0, "open", "--path", repo, "--json")
	if o.Checkout == nil || o.Checkout.Path != repo {
		t.Fatal("open did not return exact checkout")
	}
	const id = "12345678-1234-4234-8234-123456789abc"
	p := call(0, "create", "--operation-id", id, "--path", filepath.Join(base, "planned", "checkout"), "--json")
	if p.Plan == nil || p.Disposition != "preview" || p.Plan.BaseCommit == "" || p.Plan.ParentIdentity == "" {
		t.Fatal("invalid create preview")
	}
	a := call(2, "create", "--apply", "--path", filepath.Join(base, "uncreated"), "--json")
	if a.Error == nil || a.Error.Code != "invalid_request" {
		t.Fatal("mutation did not fail closed")
	}
	for _, path := range []string{data, state, filepath.Join(base, "planned"), filepath.Join(base, "uncreated"), filepath.Join(repo, ".git", "yggdrasil-worktree.lock")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("checkpoint created %s", path)
		}
	}
	if out := testGit(t, repo, "branch", "--format=%(refname:short)"); out != "main" {
		t.Fatal("preview created a branch", out)
	}
	if out := invoke(t, 0, append(append([]string{}, prefix...), "open", "--path", repo)...); out != repo+"\n" {
		t.Fatal("standalone open did not print directory", out)
	}
}

func TestLifecycleAPIDispatchAndStrictRefusal(t *testing.T) {
	base, repo, data := cliFixture(t)
	state := filepath.Join(base, "state")
	args := []string{"--data-root", data, "--state-root", state, "worktree", "api"}
	raw, _ := json.Marshal(map[string]any{"version": 1, "request_id": "request", "action": "list", "source_dir": repo, "params": map[string]any{}})
	r := lifecycleCall(t, 0, string(raw), args...)
	if r.RequestID != "request" || r.Page == nil {
		t.Fatal("API did not route request")
	}
	for _, invalid := range []string{
		`{"version":1,"version":1,"request_id":"r","action":"capabilities","params":{}}`,
		`{"version":1,"request_id":"r","action":"capabilities","params":{"unknown":true}}`,
		`{"version":1,"request_id":"r","action":"capabilities","params":null}`,
		string(raw) + `{}`, strings.Repeat(" ", worktree.MaxRequestBytes+1),
	} {
		r := lifecycleCall(t, 2, invalid, args...)
		if r.Error == nil || r.Error.Code != "invalid_request" {
			t.Fatal("invalid API accepted")
		}
	}
	r = lifecycleCall(t, 1, `{"version":2,"request_id":"future","action":"capabilities","params":{}}`, args...)
	if r.Error == nil || r.Error.Code != "unsupported_version" || r.RequestID != "future" {
		t.Fatal("future version not refused coherently")
	}
	if _, err := os.Lstat(state); !os.IsNotExist(err) {
		t.Fatal("API created state")
	}
}

func TestLifecycleCheckpointHelpAndUnsupportedActions(t *testing.T) {
	for _, args := range [][]string{{"worktree"}, {"worktree", "--help"}, {"worktree", "create", "--help"}} {
		if out := invoke(t, 0, args...); !strings.Contains(out, "save a preview") {
			t.Fatal("missing saved-plan guidance")
		}
	}
	r := lifecycleCall(t, 1, "", "worktree", "operation")
	if r.Error == nil || r.Error.Code != "action_unavailable" {
		t.Fatal("unsupported action claimed available")
	}
	invoke(t, 2, "worktree", "create", "--unknown")
}

func TestLifecycleCLIRejectsLossyUTF8BeforeJSON(t *testing.T) {
	base, repo, data := cliFixture(t)
	literal := filepath.Join(base, "feature�")
	testGit(t, repo, "worktree", "add", "-b", "unicode", literal)
	badPath := filepath.Join(base, "feature\xff")
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", filepath.Join(base, "state"), "worktree"}
	for _, args := range [][]string{
		{"open", "--path", badPath, "--json"},
		{"create", "--path", filepath.Join(base, "new\xff"), "--json"},
		{"create", "--branch", "feature\xff", "--json"},
	} {
		r := lifecycleCall(t, 2, "", append(append([]string{}, prefix...), args...)...)
		if r.Error == nil || r.Error.Code != "invalid_request" || r.Checkout != nil || r.Plan != nil {
			t.Fatal("lossy CLI argument was used as another identity")
		}
	}
}

func TestLifecycleReceiptInspectionIsHistoricalAndReadOnly(t *testing.T) {
	base, repo, data := cliFixture(t)
	var err error
	repo, err = worktree.CanonicalPath(repo)
	if err != nil {
		t.Fatal(err)
	}
	data, err = worktree.CanonicalPath(data)
	if err != nil {
		t.Fatal(err)
	}
	state, err := worktree.CanonicalPath(filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	e := worktree.Engine{DataRoot: data, StateRoot: state}
	const id = "12345678-1234-4234-8234-123456789abc"
	args := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree", "operation", "inspect", id, "--json"}
	r := lifecycleCall(t, 1, "", args...)
	if r.Error == nil || r.Error.Code != "operation_not_found" {
		t.Fatal("absence was not distinguished")
	}
	params, _ := json.Marshal(worktree.CreateParams{BranchMode: "new", Path: filepath.Join(base, "uncreated")})
	req := worktree.Request{Version: 1, RequestID: "fixture", Action: "create", SourceDir: repo, Params: params, OperationID: id}
	preview := e.Handle(context.Background(), req)
	if preview.Plan == nil || preview.Error != nil {
		t.Fatal("no fixture plan", preview.Error)
	}
	o, err := worktree.AcquireOwner(context.Background(), e, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	prepared, err := worktree.NewLedger(o).Prepare(worktree.OriginalIntent{Action: "create", SourceDir: repo, Params: params, DataRoot: data, StateRoot: state}, *preview.Plan)
	if err != nil {
		t.Fatal(err)
	}
	r = lifecycleCall(t, 1, "", args...)
	if r.Error == nil || r.Error.Code != "operation_busy" {
		t.Fatal("live writer was not busy")
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, prepared.Receipt.RepoID, "operations", id+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, inspectArgs := range [][]string{args, {"-C", repo, "--data-root", data, "--state-root", state, "worktree", "operation", "inspect", "--json", id}} {
		r = lifecycleCall(t, 0, "", inspectArgs...)
		if !r.Historical || r.Receipt == nil || r.Receipt.OperationID != id || r.Receipt.Status != "prepared" || r.OperationID != nil || r.OwnerEpoch != nil {
			t.Fatal("inspection fabricated live operation success/ownership")
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("inspection changed receipt")
	}
	if _, err := os.Lstat(filepath.Join(repo, ".git", "yggdrasil-worktree.lock")); !os.IsNotExist(err) {
		t.Fatal("inspect created a writer lock")
	}
	if _, err := os.Lstat(filepath.Join(base, "uncreated")); !os.IsNotExist(err) {
		t.Fatal("metadata fixture invoked Git effects")
	}
	r = lifecycleCall(t, 2, `{"version":1,"request_id":"bad","action":"operation.inspect","source_dir":`+strconv.Quote(repo)+`,"params":{"operation_id":"`+id+`","unknown":true}}`, "--data-root", data, "--state-root", state, "worktree", "api")
	if r.Error == nil || r.Error.Code != "invalid_request" {
		t.Fatal("inspection params were not closed")
	}
}

func TestLifecycleCLIRegistryUUIDIsPhysicallyQualified(t *testing.T) {
	base, repo, data := cliFixture(t)
	repo, _ = worktree.CanonicalPath(repo)
	data, _ = worktree.CanonicalPath(data)
	state, _ := worktree.CanonicalPath(filepath.Join(base, "state"))
	e := worktree.Engine{DataRoot: data, StateRoot: state}
	const id = "12345678-1234-4234-8234-123456789abc"
	const proposed = "33333333-3333-4333-8333-333333333333"
	path := filepath.Join(base, "registered")
	params, _ := json.Marshal(worktree.CreateParams{BranchMode: "new", Branch: "registered", Path: path})
	req := worktree.Request{Version: 1, RequestID: "fixture", Action: "create", SourceDir: repo, Params: params, OperationID: id}
	p := e.Handle(context.Background(), req)
	if p.Plan == nil {
		t.Fatal("no reviewed fixture plan", p.Error)
	}
	o, err := worktree.AcquireOwner(context.Background(), e, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	registry := worktree.NewRegistry(o)
	rstate, err := registry.Ensure()
	if err != nil {
		t.Fatal(err)
	}
	l := worktree.NewLedger(o)
	prepared, err := l.PrepareCreate(worktree.OriginalIntent{Action: "create", SourceDir: repo, Params: params, DataRoot: data, StateRoot: state}, *p.Plan, rstate.ID, proposed)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.BeginPhase(id, prepared.Receipt.Revision, "git"); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "worktree", "add", "-b", "registered", path, p.Plan.BaseCommit)
	s, err := worktree.Discover(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	var observed worktree.Checkout
	for _, c := range s.Checkouts {
		if c.Path == path {
			observed = c
		}
	}
	if _, err := registry.RegisterCreated(context.Background(), proposed, id, observed); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree", "open", "--checkout-id", proposed, "--json"}
	r := lifecycleCall(t, 0, "", args...)
	if r.Checkout == nil || r.Checkout.Path != path || r.Checkout.CheckoutID == nil || *r.Checkout.CheckoutID != proposed || r.Checkout.Host != "unknown" {
		t.Fatal("UUID did not qualify current checkout")
	}
	marker, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(base, "old-incarnation")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".git"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	r = lifecycleCall(t, 1, "", args...)
	if r.Error == nil || r.Checkout != nil {
		t.Fatal("stale UUID adopted a replacement directory")
	}
}

func TestLifecycleSavedPlanCLIAndOneJSONApply(t *testing.T) {
	base, repo, data := cliFixture(t)
	state := filepath.Join(base, "lifecycle-state")
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree"}
	call := func(want int, input string, args ...string) worktree.Response {
		t.Helper()
		return lifecycleCall(t, want, input, append(append([]string{}, prefix...), args...)...)
	}
	const id = "12345678-1234-4234-8234-123456789abc"
	const removeID = "78787878-7878-4787-8787-787878787878"
	target := filepath.Join(base, "target with spaces")
	hooks := filepath.Join(base, "hooks")
	marker := filepath.Join(base, "hook-count")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nprintf 'once\\n' >> '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nprintf hook-stdout\nprintf hook-stderr >&2\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "config", "core.hooksPath", hooks)
	preview := call(0, "", "create", "--operation-id", id, "--path", target, "--json")
	if preview.Plan == nil || preview.Disposition != "preview" {
		t.Fatal("no complete CLI preview", preview.Error)
	}
	for _, path := range []string{target, data, state, marker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("preview wrote metadata, private storage or Git effects", path, err)
		}
	}
	saved, _ := json.MarshalIndent(preview, "", "  ")
	planFile := filepath.Join(base, "saved preview.json")
	if err := os.WriteFile(planFile, saved, 0600); err != nil {
		t.Fatal(err)
	}
	created := call(0, "", "create", "--plan-file", planFile, "--operation-id", id, "--apply", "--json")
	if created.Receipt == nil || created.Phases.Git.State != "succeeded" || created.Phases.Attachment.State != "unconfigured" {
		t.Fatalf("standalone saved plan did not apply: %+v", created)
	}
	testGit(t, repo, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance HEAD")
	request, err := worktree.SavedPlanRequest(*preview.Plan, id, "one-json-replay")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(request)
	replay := call(0, string(raw), "api")
	count, err := os.ReadFile(marker)
	if err != nil || string(count) != "once\n" || !replay.Historical || replay.RequestID != request.RequestID || replay.Receipt.OperationID != id {
		t.Fatal("JSON replay repeated Git or lost correlation", replay.Error, err)
	}
	opened := call(0, "", "open", "--path", target, "--json")
	remove := call(0, "", "remove", "--path", target, "--checkout-ref", opened.Checkout.CheckoutRef, "--quiescent", "--operation-id", removeID, "--json")
	savedRemove, _ := json.Marshal(remove)
	removed := call(0, string(savedRemove), "remove", "--plan-file", "-", "--operation-id", removeID, "--apply", "--json")
	if removed.Receipt == nil || removed.Receipt.OperationID != removeID || removed.Phases.Git.State != "succeeded" {
		t.Fatal("stdin complete removal plan did not apply", removed.Error)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("removed target survived", err)
	}
	if testGit(t, repo, "rev-parse", "refs/heads/"+created.Receipt.Plan.Branch) != created.Receipt.Plan.BaseCommit {
		t.Fatal("removal changed the retained branch")
	}
	for _, args := range [][]string{
		{"create", "--plan-file", planFile, "--apply", "--json"},
		{"create", "--plan-file", planFile, "--operation-id", removeID, "--apply", "--json"},
		{"create", "--plan-file", planFile, "--operation-id", id, "--branch", "different", "--apply", "--json"},
	} {
		refused := call(2, "", args...)
		if refused.Error == nil || refused.Error.Code != "invalid_request" {
			t.Fatal("invalid saved plan CLI combination accepted")
		}
	}
}

func TestLifecyclePublicAttachmentRetryCLI(t *testing.T) {
	base, repo, data := cliFixture(t)
	state := filepath.Join(base, "lifecycle-state")
	manager, err := store.New(repo, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Init(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".env.public"), []byte("OWNED_PUBLIC_FIXTURE"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := manager.Track(".env.public"); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "checkout")
	conflict := filepath.Join(target, ".env.public")
	hooks := filepath.Join(base, "hooks")
	marker := filepath.Join(base, "hook-count")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	body := "#!/bin/sh\nprintf 'once\\n' >> " + quote(marker) + "\nprintf owned-conflict > " + quote(conflict) + "\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "config", "core.hooksPath", hooks)
	const id = "12345678-1234-4234-8234-123456789abc"
	const attempt = "89898989-8989-4989-8989-898989898989"
	prefix := []string{"-C", repo, "--data-root", data, "--state-root", state, "worktree"}
	call := func(want int, input string, args ...string) worktree.Response {
		t.Helper()
		return lifecycleCall(t, want, input, append(append([]string{}, prefix...), args...)...)
	}
	preview := call(0, "", "create", "--operation-id", id, "--path", target, "--json")
	saved, _ := json.Marshal(preview)
	created := call(1, string(saved), "create", "--plan-file", "-", "--operation-id", id, "--apply", "--json")
	if created.Receipt == nil || created.Phases.Git.State != "succeeded" || created.Phases.Attachment.State != "failed" {
		t.Fatal("fixture did not produce an attachment-only failure", created.Error)
	}
	original, _ := json.Marshal(created.Receipt)
	conflictData, err := os.ReadFile(conflict)
	if err != nil || string(conflictData) != "owned-conflict" {
		t.Fatal("refusing to remove an unowned conflict", err)
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	retryPreview := call(0, "", "operation", "retry", id, "--stage", "attachment", "--attempt-id", attempt, "--json")
	if _, err := os.Lstat(filepath.Join(repo, ".git", "yggdrasil-worktree.lock")); !os.IsNotExist(err) {
		t.Fatal("retry preview acquired ownership", err)
	}
	review, _ := json.Marshal(retryPreview)
	result := call(0, string(review), "operation", "retry", id, "--attempt-id", attempt, "--plan-file", "-", "--apply", "--json")
	if result.Receipt == nil || result.Receipt.OperationID != attempt || result.OperationID == nil || *result.OperationID != id || result.AttemptID == nil || *result.AttemptID != attempt || result.Phases.Git.State != "not_attempted" || result.Phases.Attachment.State != "succeeded" {
		t.Fatalf("CLI did not execute attachment-only retry: %+v", result)
	}
	again := call(0, string(review), "operation", "retry", id, "--attempt-id", attempt, "--plan-file", "-", "--apply", "--json")
	count, err := os.ReadFile(marker)
	if err != nil || string(count) != "once\n" || !again.Historical {
		t.Fatal("retry repeated Git or was not historical", err)
	}
	inspected := call(0, "", "operation", "inspect", id, "--json")
	after, _ := json.Marshal(inspected.Receipt)
	if !bytes.Equal(original, after) {
		t.Fatal("retry rewrote the original creation receipt")
	}
	for _, path := range []string{filepath.Join(repo, ".env.public"), filepath.Join(target, ".env.public")} {
		if link, err := os.Readlink(path); err != nil || link == "" {
			t.Fatal("retry did not preserve source and attach target", err)
		}
		contents, err := os.ReadFile(path)
		if err != nil || string(contents) != "OWNED_PUBLIC_FIXTURE" {
			t.Fatal("retry damaged private fixture", err)
		}
	}
}
