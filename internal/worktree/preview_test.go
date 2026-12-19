package worktree

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func checkpointFixture(t *testing.T) (string, Engine, string) {
	t.Helper()
	root := fixtureRepository(t)
	storage, err := CanonicalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root, Engine{DataRoot: filepath.Join(storage, "data"), StateRoot: filepath.Join(storage, "state")}, storage
}

func checkpointRequest(t *testing.T, root, action string, params any) Request {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	r := Request{Version: Version, RequestID: "checkpoint-" + action, Action: action, SourceDir: root, Params: b}
	if action == "create" || action == "remove" {
		r.OperationID = checkpointOperationID
	}
	return r
}

func checkpointError(t *testing.T, r Response, code string) {
	t.Helper()
	if r.Disposition != "refused" || r.Error == nil || r.Error.Code != code || r.Plan != nil {
		t.Fatalf("want refusal %s, got %+v", code, r)
	}
}

func checkpointPlan(t *testing.T, r Response) Plan {
	t.Helper()
	if r.Disposition != "preview" || r.Error != nil || r.Plan == nil || r.Plan.Digest == "" || r.OperationID == nil || *r.OperationID != checkpointOperationID || r.AttemptID != nil || r.OwnerEpoch != nil {
		t.Fatalf("invalid preview response: %+v", r)
	}
	if r.Phases == nil || r.Phases.Git.State != "not_attempted" || r.Phases.Attachment.State != "not_attempted" || r.Phases.Setup.State != "not_requested" || r.Phases.Presentation.State != "not_attempted" {
		t.Fatal("preview claimed execution")
	}
	return *r.Plan
}

func checkpointUnchanged(t *testing.T, root string, before map[string]string) {
	t.Helper()
	if !reflect.DeepEqual(before, fixtureFiles(t, root)) {
		t.Fatal("read/preview changed fixture files, index, locks, or storage")
	}
}

func checkpointOpen(t *testing.T, e Engine, root, path string) Checkout {
	t.Helper()
	r := e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", OpenParams{Path: path}))
	if r.Error != nil || r.Checkout == nil || r.Disposition != "succeeded" {
		t.Fatalf("open failed: %+v", r)
	}
	return *r.Checkout
}

func TestCheckpointCapabilitiesAndUnsupportedVersion(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	before := fixtureFiles(t, storage)
	req := checkpointRequest(t, root, "capabilities", struct{}{})
	r := e.Handle(fixtureContext(t), req)
	if r.Error != nil || r.Capabilities == nil || r.Disposition != "succeeded" {
		t.Fatalf("capabilities failed: %+v", r)
	}
	c := r.Capabilities
	if !reflect.DeepEqual(c.Actions, []string{"capabilities", "list", "open", "create", "remove", "operation.inspect", "operation.retry", "operation.reconcile"}) || !reflect.DeepEqual(c.PreviewActions, []string{"create", "remove", "operation.retry", "operation.reconcile"}) || !reflect.DeepEqual(c.ApplyActions, c.PreviewActions) || c.PresentationAdapters == nil || len(c.PresentationAdapters) != 0 || c.Checkpoint != "reviewed_public_workflow" {
		t.Fatalf("capabilities overstate checkpoint: %+v", c)
	}
	if c.Limits["request_bytes"] != MaxRequestBytes || c.Limits["response_bytes"] != MaxResponseBytes || c.Limits["page_size"] != MaxPageSize {
		t.Fatal("advertised bounds differ from contract")
	}
	if r.OperationID != nil || r.AttemptID != nil || r.OwnerEpoch != nil {
		t.Fatal("pure read acquired lifecycle identity")
	}
	checkpointUnchanged(t, storage, before)
	req.Version = 2
	checkpointError(t, e.Handle(fixtureContext(t), req), "unsupported_version")
}

func TestCheckpointClosedActionParams(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	for _, tc := range []struct{ action, raw string }{
		{"capabilities", `{"unknown":true}`}, {"list", `{"unknown":true}`},
		{"list", `{"LIMIT":1}`}, {"list", `{"limit":1,"LIMIT":2}`},
		{"remove", `{"quiescence_ack":{"checkout_ref":"x","CONFIRMED":true}}`},
		{"open", `{"unknown":true}`}, {"create", `{"branch_mode":"new","unknown":true}`},
		{"remove", `{"unknown":true}`}, {"list", `{"limit":"1"}`},
		{"open", `{"path":12}`}, {"create", `{"branch_mode":true}`},
		{"remove", `{"force":"true"}`},
		{"remove", `{"quiescence_ack":{"checkout_ref":"x","confirmed":true,"unknown":true}}`},
	} {
		t.Run(tc.action+tc.raw, func(t *testing.T) {
			req := checkpointRequest(t, root, tc.action, struct{}{})
			req.Params = json.RawMessage(tc.raw)
			checkpointError(t, e.Handle(fixtureContext(t), req), "invalid_request")
		})
	}
}

func TestCheckpointShrinkingInventoryInvalidatesCursor(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	linked := filepath.Join(storage, "linked")
	fixtureGit(t, root, "worktree", "add", "-b", "linked", linked)
	r := e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{Limit: 1}))
	if r.Page == nil || r.Page.NextCursor == "" {
		t.Fatal("missing continuation")
	}
	fixtureGit(t, root, "worktree", "remove", linked)
	checkpointError(t, e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{Limit: 1, Cursor: r.Page.NextCursor})), "stale_revision")
}

func TestCheckpointRejectsOccupiedAndConflictingBranchNamespace(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	fixtureGit(t, root, "branch", "topic/child")
	fixtureGit(t, root, "branch", "parent")
	for _, p := range []CreateParams{
		{BranchMode: "existing", Branch: "main"},
		{BranchMode: "new", Branch: "topic"},
		{BranchMode: "new", Branch: "parent/child"},
	} {
		checkpointError(t, e.Handle(fixtureContext(t), checkpointRequest(t, root, "create", p)), "branch_conflict")
	}
}

func TestCheckpointListOpenReadOnlyAndStaleCursor(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	linked := filepath.Join(storage, "linked")
	fixtureGit(t, root, "worktree", "add", "-b", "linked", linked)
	// An actual index and dirty content catch accidental status/index refreshes.
	if err := os.WriteFile(filepath.Join(root, "tracked"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", "tracked")
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	req := checkpointRequest(t, root, "list", ListParams{Limit: 1})
	r := e.Handle(fixtureContext(t), req)
	if r.Error != nil || r.Page == nil || len(r.Page.Items) != 1 || r.Page.Total != 2 || r.Page.NextCursor == "" || r.Page.Revision == "" {
		t.Fatalf("invalid first page: %+v", r)
	}
	if r.OperationID != nil || r.AttemptID != nil || r.OwnerEpoch != nil {
		t.Fatal("list allocated lifecycle identity")
	}
	first := *r.Page
	req.Params, _ = json.Marshal(ListParams{Limit: 1, Cursor: first.NextCursor})
	r = e.Handle(fixtureContext(t), req)
	if r.Error != nil || r.Page == nil || len(r.Page.Items) != 1 || r.Page.Items[0].Path == first.Items[0].Path || r.Page.NextCursor != "" || r.Page.Revision != first.Revision {
		t.Fatalf("invalid continuation: %+v", r)
	}
	for _, selector := range []OpenParams{{Path: linked}, {Branch: "linked"}} {
		r = e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", selector))
		if r.Error != nil || r.Checkout == nil || r.Checkout.Path != linked || r.Checkout.CheckoutID != nil || r.Checkout.Attachment != "unknown" || r.Checkout.Host != "unknown" || r.OperationID != nil || r.AttemptID != nil || r.OwnerEpoch != nil {
			t.Fatalf("open overstated identity/attachment knowledge: %+v", r)
		}
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	fixtureGit(t, root, "worktree", "add", "-b", "another", filepath.Join(storage, "another"))
	checkpointError(t, e.Handle(fixtureContext(t), req), "stale_revision")
}

func TestCheckpointSelectorsAndCursors(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	for _, tc := range []struct {
		params OpenParams
		code   string
	}{
		{OpenParams{}, "invalid_request"}, {OpenParams{Path: root, Branch: "main"}, "invalid_request"},
		{OpenParams{CheckoutID: checkpointOperationID}, "identity_mismatch"},
		{OpenParams{Path: "relative"}, "invalid_request"}, {OpenParams{Branch: "missing"}, "identity_mismatch"},
	} {
		checkpointError(t, e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", tc.params)), tc.code)
	}
	for _, params := range []ListParams{{Limit: -1}, {Limit: MaxPageSize + 1}, {Cursor: "!"}, {Cursor: strings.Repeat("a", 513)}, {Cursor: base64.RawURLEncoding.EncodeToString([]byte(`{"version":1,"revision":"x","offset":0,"unknown":true}`))}} {
		checkpointError(t, e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", params)), "invalid_request")
	}
}

func TestCheckpointReadActionsRejectLifecycleFields(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, action := range []string{"capabilities", "list", "open"} {
		for _, field := range []string{"operation_id", "plan", "expected"} {
			t.Run(action+"/"+field, func(t *testing.T) {
				req := checkpointRequest(t, root, action, struct{}{})
				switch field {
				case "operation_id":
					req.OperationID = checkpointOperationID
				case "plan":
					req.Plan = &Plan{}
				case "expected":
					req.Expected = &Expected{}
				}
				checkpointError(t, e.Handle(fixtureContext(t), req), "invalid_request")
			})
		}
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestCheckpointGeneratedPlanDeterministicButProspective(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	params := CreateParams{BranchMode: "new", WorktreeRoot: filepath.Join(storage, "planned", "parents")}
	req := checkpointRequest(t, root, "create", params)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	a := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	b := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	if !reflect.DeepEqual(a, b) || a.Branch != "worktree/"+strings.ReplaceAll(checkpointOperationID, "-", "") || a.ParentPath != storage || a.ParentIdentity == "" || a.BaseCommit == "" || a.OriginalIntentDigest == "" {
		t.Fatal("generated preview is not deterministic or lacks reviewed observations")
	}
	wantPath := filepath.Join(params.WorktreeRoot, filepath.Base(root), "worktree-"+strings.ReplaceAll(checkpointOperationID, "-", ""))
	if a.Path != wantPath {
		t.Fatalf("generated path = %q, want %q", a.Path, wantPath)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance")
	c := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	if c.Branch != a.Branch || c.Path != a.Path || c.OriginalIntentDigest != a.OriginalIntentDigest || c.BaseCommit == a.BaseCommit || c.Digest == a.Digest || c.InventoryRevision == a.InventoryRevision {
		t.Fatal("same operation was replayed as a receipt instead of observing new HEAD")
	}
}

func TestCheckpointExplicitBranchBaseAndPathChoices(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	fixtureGit(t, root, "branch", "available")
	base := fixtureGit(t, root, "rev-parse", "HEAD")
	occupied := filepath.Join(storage, "occupied")
	if err := os.Mkdir(occupied, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		params CreateParams
		code   string
	}{
		{"new explicit", CreateParams{BranchMode: "new", Branch: "feature/explicit", Base: base, Path: filepath.Join(storage, "new")}, ""},
		{"existing", CreateParams{BranchMode: "existing", Branch: "available", Path: filepath.Join(storage, "existing")}, ""},
		{"new collision", CreateParams{BranchMode: "new", Branch: "available"}, "branch_conflict"},
		{"existing missing", CreateParams{BranchMode: "existing", Branch: "missing"}, "branch_conflict"},
		{"existing needs branch", CreateParams{BranchMode: "existing"}, "invalid_request"},
		{"existing forbids base", CreateParams{BranchMode: "existing", Branch: "available", Base: "HEAD"}, "invalid_request"},
		{"invalid mode", CreateParams{BranchMode: "guess"}, "invalid_request"},
		{"invalid branch", CreateParams{BranchMode: "new", Branch: "bad..branch"}, "invalid_request"},
		{"invalid base", CreateParams{BranchMode: "new", Base: "missing-base"}, "invalid_request"},
		{"option base", CreateParams{BranchMode: "new", Base: "--help"}, "invalid_request"},
		{"occupied", CreateParams{BranchMode: "new", Path: occupied}, "path_conflict"},
		{"checkout overlap", CreateParams{BranchMode: "new", Path: filepath.Join(root, "child")}, "path_conflict"},
		{"data overlap", CreateParams{BranchMode: "new", Path: filepath.Join(e.DataRoot, "child")}, "path_conflict"},
		{"state overlap", CreateParams{BranchMode: "new", Path: filepath.Join(e.StateRoot, "child")}, "path_conflict"},
		{"git overlap", CreateParams{BranchMode: "new", Path: filepath.Join(root, ".git", "child")}, "path_conflict"},
		{"contradictory paths", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "new"), WorktreeRoot: storage}, "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			r := e.Handle(fixtureContext(t), checkpointRequest(t, root, "create", tc.params))
			if tc.code != "" {
				checkpointError(t, r, tc.code)
			} else {
				p := checkpointPlan(t, r)
				if p.Branch != tc.params.Branch || p.BaseCommit != base || p.Path != tc.params.Path {
					t.Fatal("explicit branch/base/path was not retained")
				}
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestCheckpointPhysicalReplacementChangesReviewedIdentity(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	parent := filepath.Join(storage, "parent")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(parent, "target")})
	a := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	if err := os.Rename(parent, parent+"-retained"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	b := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	if a.ParentIdentity == b.ParentIdentity || a.Digest == b.Digest || a.Path != b.Path {
		t.Fatal("physical parent replacement did not invalidate reviewed plan")
	}
	linked := filepath.Join(storage, "linked")
	fixtureGit(t, root, "worktree", "add", "-b", "linked", linked)
	old := checkpointOpen(t, e, root, linked)
	if err := os.Rename(linked, linked+"-retained"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(linked, 0700); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(linked+"-retained", ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	current := checkpointOpen(t, e, root, linked)
	if old.CheckoutRef == current.CheckoutRef {
		t.Fatal("same path after dev/inode replacement retained checkout reference")
	}
	params := RemoveParams{Path: linked, CheckoutRef: old.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: old.CheckoutRef, Confirmed: true}}
	// Characterize the pure internal preview, not public protected removal.
	snapshot, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	checkpointError(t, e.removePreview(checkpointRequest(t, root, "remove", params), snapshot, params), "identity_mismatch")
}

func TestInternalRemovePreviewRequiresExactReferenceAndAcknowledgement(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	linked := filepath.Join(storage, "linked")
	fixtureGit(t, root, "worktree", "add", "-b", "linked", linked)
	c := checkpointOpen(t, e, root, linked)
	valid := RemoveParams{Path: linked, CheckoutRef: c.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: c.CheckoutRef, Confirmed: true}}
	// This legacy pure helper does not perform public protected-removal review.
	preview := func(p RemoveParams) Response {
		t.Helper()
		snapshot, err := Discover(fixtureContext(t), root)
		if err != nil {
			t.Fatal(err)
		}
		return e.removePreview(checkpointRequest(t, root, "remove", p), snapshot, p)
	}
	for _, tc := range []struct{ name, code string }{
		{"missing ref", "identity_mismatch"}, {"wrong ref", "identity_mismatch"},
		{"missing ack", "runtime_authority_required"}, {"wrong ack", "runtime_authority_required"},
		{"unconfirmed", "runtime_authority_required"}, {"wrong mode", "runtime_authority_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := valid
			ack := *valid.QuiescenceAck
			p.QuiescenceAck = &ack
			switch tc.name {
			case "missing ref":
				p.CheckoutRef = ""
			case "wrong ref":
				p.CheckoutRef = "stale"
			case "missing ack":
				p.QuiescenceAck = nil
			case "wrong ack":
				ack.CheckoutRef = "stale"
			case "unconfirmed":
				ack.Confirmed = false
			case "wrong mode":
				p.Mode = "automatic"
			}
			checkpointError(t, preview(p), tc.code)
		})
	}
	if err := os.WriteFile(filepath.Join(linked, "private-dirty"), []byte("private-payload"), 0600); err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	p := checkpointPlan(t, preview(valid))
	warnings := strings.Join(p.Warnings, " ")
	if !strings.Contains(warnings, "not implemented or verified") || !strings.Contains(warnings, "does not prove process exclusion") || p.CheckoutRef != c.CheckoutRef {
		t.Fatal("remove preview claims dirty/private/runtime safety or loses exact target")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	main := checkpointOpen(t, e, root, root)
	mainParams := RemoveParams{Path: root, CheckoutRef: main.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: main.CheckoutRef, Confirmed: true}, Force: true}
	checkpointError(t, preview(mainParams), "identity_mismatch")
	fixtureGit(t, root, "worktree", "lock", linked)
	locked := checkpointOpen(t, e, root, linked)
	valid.CheckoutRef, valid.QuiescenceAck.CheckoutRef, valid.Force = locked.CheckoutRef, locked.CheckoutRef, true
	checkpointError(t, preview(valid), "identity_mismatch")
}

func TestPublicIncompleteApplyRefusedWithoutEffects(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	marker := filepath.Join(storage, "hook-executed")
	hooks := filepath.Join(storage, "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"post-checkout", "reference-transaction", "post-index-change"} {
		if err := os.WriteFile(filepath.Join(hooks, hook), []byte("#!/bin/sh\nprintf executed > '"+marker+"'\nprintf private-hook-payload >&2\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fixtureGit(t, root, "config", "core.hooksPath", hooks)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, action := range []string{"capabilities", "list", "open", "create", "remove"} {
		t.Run(action, func(t *testing.T) {
			req := checkpointRequest(t, root, action, struct{}{})
			req.Apply = true
			code := "plan_changed"
			if action == "capabilities" || action == "list" || action == "open" {
				code = "invalid_request"
			}
			checkpointError(t, e.Handle(fixtureContext(t), req), code)
		})
	}
	// A complete saved plan still requires exactly matching expected guards.
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")})
	p := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	req.Apply, req.Plan, req.Expected = true, &p, &Expected{RepoID: p.RepoID, InventoryRevision: p.InventoryRevision, PlanDigest: p.Digest}
	req.Expected.PlanDigest = strings.Repeat("0", 64)
	checkpointError(t, e.Handle(fixtureContext(t), req), "plan_changed")
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestCheckpointExistingLifecycleStateBlocksWithoutReplacement(t *testing.T) {
	for _, kind := range []string{"state", "pin", "lock"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			s, err := Discover(fixtureContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(e.StateRoot, s.Repository.ID)
			if kind == "pin" {
				path = filepath.Join(s.Repository.CommonDir, "yggdrasil-worktree-owner.v1.json")
			}
			if kind == "lock" {
				path = filepath.Join(s.Repository.CommonDir, "yggdrasil-worktree.lock")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("private-existing-state-do-not-parse"), 0600); err != nil {
				t.Fatal(err)
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			for _, action := range []string{"list", "open", "create", "remove"} {
				var params any = struct{}{}
				if action == "remove" {
					// Valid acknowledgement reaches namespace safety checks first.
					ref := s.Checkouts[0].CheckoutRef
					params = RemoveParams{Path: root, CheckoutRef: ref, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: ref, Confirmed: true}}
				}
				r := e.Handle(fixtureContext(t), checkpointRequest(t, root, action, params))
				checkpointError(t, r, "state_blocked")
				if strings.Contains(r.Error.Message, "private-existing") {
					t.Fatal("existing state payload leaked")
				}
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestCheckpointErrorsDoNotExposePrivateProbePayload(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	secret := "private-hook-or-probe-payload"
	for _, req := range []Request{
		checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Base: secret, Path: filepath.Join(storage, "target")}),
		checkpointRequest(t, filepath.Join(storage, secret), "list", ListParams{}),
	} {
		r := e.Handle(fixtureContext(t), req)
		if r.Error == nil {
			t.Fatal("unsafe probe unexpectedly succeeded")
		}
		var wire bytes.Buffer
		if err := EncodeResponse(&wire, r); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(wire.String(), secret) {
			t.Fatal("raw private probe payload leaked into response")
		}
	}
}
