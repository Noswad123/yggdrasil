package worktree

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestARC47IntentCanonicalPreviewAndAdmissionHash(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	e, err := e.normalizedRoots()
	if err != nil {
		t.Fatal(err)
	}
	params := CreateParams{BranchMode: "new"}
	req := checkpointRequest(t, root, "create", params)
	original, hash, err := e.originalIntent(req, params)
	if err != nil {
		t.Fatal(err)
	}
	plan := checkpointPlan(t, e.Handle(fixtureContext(t), req))
	if hash != plan.OriginalIntentDigest {
		t.Fatal("preview and original intent use different hashes")
	}
	req.RequestID, req.Apply = "different-correlation", true
	req.OperationID = "22222222-2222-4222-8222-222222222222"
	req.Plan, req.Expected = &plan, &Expected{PlanDigest: "ignored-guard"}
	changed, changedHash, err := e.originalIntent(req, params)
	if err != nil || hash != changedHash || !reflect.DeepEqual(original, changed) {
		t.Fatalf("execution/correlation envelope entered original intent: %v", err)
	}
	var retained CreateParams
	if err := strictJSON(original.Params, &retained); err != nil || retained != params {
		t.Fatal("unspecified branch, base, or path was resolved into original intent")
	}
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance intent fixture")
	again, afterHEAD, err := e.originalIntent(req, params)
	if err != nil || afterHEAD != hash || !reflect.DeepEqual(original, again) {
		t.Fatalf("original intent depends on HEAD: %v", err)
	}
	// Empty closed params are accepted by both action schemas, isolating action
	// identity from differences in their parameter fields.
	create := original
	create.Params = json.RawMessage(`{}`)
	canonicalCreate, createHash, err := canonicalIntent(create)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := marshalState(canonicalCreate)
	if err != nil || createHash != digest(string(encoded)) {
		t.Fatal("canonical hash does not cover the complete original including action")
	}
	remove := create
	remove.Action = "remove"
	_, removeHash, err := canonicalIntent(remove)
	if err != nil || createHash == removeHash {
		t.Fatalf("action omitted from canonical identity: %v", err)
	}
}

func TestARC47IntentClosedParamsAndLosslessUTF8(t *testing.T) {
	base := OriginalIntent{Action: "create", SourceDir: filepath.Join(t.TempDir(), "source"), DataRoot: filepath.Join(t.TempDir(), "data"), StateRoot: filepath.Join(t.TempDir(), "state"), Params: json.RawMessage(`{"branch_mode":"new"}`)}
	_, hash, err := canonicalIntent(base)
	if err != nil {
		t.Fatal(err)
	}
	reordered := base
	reordered.Params = json.RawMessage(`{ "branch":"", "branch_mode" : "new", "base":"" }`)
	if _, got, err := canonicalIntent(reordered); err != nil || got != hash {
		t.Fatalf("equivalent typed params differ: %v", err)
	}
	for _, raw := range []string{
		`{"branch_mode":"new","branch_mode":"existing"}`,
		`{"branch_mode":"new","unknown":true}`,
		`{"BRANCH_MODE":"new"}`,
		`{"branch_mode":"new","branch":"\ud800"}`,
		`{"branch_mode":"new","branch":"` + string([]byte{0xff}) + `"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			bad := base
			bad.Params = json.RawMessage(raw)
			if _, got, err := canonicalIntent(bad); err == nil || got != "" {
				t.Fatal("invalid params received a canonical hash")
			}
		})
	}
	bad := base
	bad.SourceDir += string([]byte{0xff})
	if _, hash, err := canonicalIntent(bad); err == nil || hash != "" {
		t.Fatal("invalid source UTF-8 was lossily encoded")
	}
	params := CreateParams{BranchMode: "new", Branch: string([]byte{0xff})}
	if b, err := marshalState(params); err == nil || b != nil {
		t.Fatal("typed invalid UTF-8 was lossily marshaled")
	}
	unicodeIntent := base
	unicodeIntent.Params = json.RawMessage(`{"branch_mode":"new","branch":"\u00e9"}`)
	canonical, first, err := canonicalIntent(unicodeIntent)
	if err != nil {
		t.Fatal(err)
	}
	var decoded CreateParams
	if err := strictJSON(canonical.Params, &decoded); err != nil || decoded.Branch != "\u00e9" {
		t.Fatal("valid Unicode was not retained")
	}
	unicodeIntent.Params = json.RawMessage("{\"branch_mode\":\"new\",\"branch\":\"\u00e9\"}")
	if _, second, err := canonicalIntent(unicodeIntent); err != nil || first != second {
		t.Fatal("equivalent Unicode encodings changed identity")
	}
}

func TestARC47PlanDigestClearsOnlyOwnDigest(t *testing.T) {
	plan := Plan{Version: Version, Action: "create", OperationID: checkpointOperationID, OriginalIntentDigest: "original", RepoID: "repo", SourceDir: "/source", InventoryRevision: "inventory", Path: "/target", BranchMode: "new", Branch: "branch", BaseCommit: "commit", CheckoutRef: "checkout", ParentPath: "/parent", ParentIdentity: "identity", Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: "checkout", Confirmed: true}, Warnings: []string{"warning"}, Digest: "ignored"}
	hash, err := planDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	plan.Digest = "another-self-digest"
	if got, err := planDigest(plan); err != nil || got != hash {
		t.Fatal("own digest affected plan hash")
	}
	if plan.Digest != "another-self-digest" {
		t.Fatal("hashing mutated caller's plan")
	}
	for i := 0; i < reflect.TypeOf(plan).NumField(); i++ {
		name := reflect.TypeOf(plan).Field(i).Name
		if name == "Digest" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			changed := plan
			field := reflect.ValueOf(&changed).Elem().Field(i)
			switch field.Kind() {
			case reflect.Int:
				field.SetInt(field.Int() + 1)
			case reflect.String:
				field.SetString(field.String() + "-changed")
			case reflect.Bool:
				field.SetBool(!field.Bool())
			case reflect.Slice:
				changed.Warnings = []string{"changed warning"}
			case reflect.Pointer:
				changed.QuiescenceAck = &QuiescenceAck{CheckoutRef: "different", Confirmed: true}
			default:
				t.Fatalf("uncovered plan field %s", name)
			}
			if got, err := planDigest(changed); err != nil || got == hash {
				t.Fatalf("reviewed field omitted from digest: %v", err)
			}
		})
	}
	plan.Warnings = []string{string([]byte{0xff})}
	if hash, err := planDigest(plan); err == nil || hash != "" {
		t.Fatal("plan digest accepted lossy UTF-8")
	}
}
