//go:build linux || darwin

package worktree

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func placementFixture(t *testing.T) (string, Engine, string, Snapshot) {
	t.Helper()
	root, e, storage := checkpointFixture(t)
	s, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	return root, e, storage, s
}

func placementWrite(t *testing.T, e Engine, s Snapshot, text string) string {
	t.Helper()
	dir := filepath.Join(e.StateRoot, s.Repository.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "preferences.json")
	createWrite(t, path, text, 0600)
	return path
}

func placementJSON(t *testing.T, root string) string {
	t.Helper()
	b, err := json.Marshal(struct {
		Version int    `json:"version"`
		Root    string `json:"worktree_root"`
	}{1, root})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPlacementPreferencesAbsentAndDefaultPreservePlan(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	params := CreateParams{BranchMode: "new", Branch: "topic/test"}
	req := checkpointRequest(t, root, "create", params)
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	baseline := checkpointPlan(t, e.createPreview(fixtureContext(t), req, s, params))
	want := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-topic-test")
	if baseline.Path != want {
		t.Fatalf("sibling placement: %q, want %q", baseline.Path, want)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	createAbsent(t, e.StateRoot, e.DataRoot, filepath.Join(s.Repository.CommonDir, ownerPinName))
	for _, settings := range []string{"", `{"version":1}`} {
		path := placementWrite(t, e, s, `{"version":1}`)
		if settings == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		before := fixtureFiles(t, storage)
		plan := checkpointPlan(t, e.createPreview(fixtureContext(t), req, s, params))
		if !reflect.DeepEqual(plan, baseline) {
			t.Fatal("absent/default settings changed legacy plan fields or digest")
		}
		checkpointUnchanged(t, storage, before)
	}
	createAbsent(t, filepath.Join(e.StateRoot, s.Repository.ID, "namespace.json"), filepath.Join(s.Repository.CommonDir, ownerPinName))
}

func TestPlacementPreferencesGeneratedPathAndExplicitChoices(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	preferred := filepath.Join(storage, "preferred")
	path := placementWrite(t, e, s, placementJSON(t, preferred))
	params := CreateParams{BranchMode: "new"}
	req := checkpointRequest(t, root, "create", params)
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	plan := checkpointPlan(t, e.createPreview(fixtureContext(t), req, s, params))
	want := filepath.Join(preferred, filepath.Base(root), branchSlug("worktree/"+strings.ReplaceAll(req.OperationID, "-", "")))
	if plan.Path != want {
		t.Fatalf("preferred generated path: %q, want %q", plan.Path, want)
	}
	req.Apply, req.Plan = true, &plan
	req.Expected = &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}
	if err := e.validateCreatePlan(fixtureContext(t), req, s, params, plan.OriginalIntentDigest); err != nil {
		t.Fatalf("current preference-derived path rejected: %v", err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	createAbsent(t, preferred, filepath.Join(e.StateRoot, s.Repository.ID, "namespace.json"), filepath.Join(s.Repository.CommonDir, ownerPinName))
	createWrite(t, path, placementJSON(t, filepath.Join(storage, "changed")), 0600)
	beforeRepo, beforeState = fixtureFiles(t, root), fixtureFiles(t, storage)
	if err := e.validateCreatePlan(fixtureContext(t), req, s, params, plan.OriginalIntentDigest); err != ErrPlanChanged {
		t.Fatalf("changed preference-derived path accepted: %v", err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	// Neither explicit choice consumes preferences, including invalid bytes.
	for _, settings := range []string{placementJSON(t, preferred), `{"version":99}`} {
		createWrite(t, path, settings, 0600)
		for _, explicitPath := range []bool{false, true} {
			p := CreateParams{BranchMode: "new", Branch: "topic"}
			want := filepath.Join(storage, "override", filepath.Base(root), "topic")
			if explicitPath {
				p.Path = filepath.Join(storage, "exact")
				want = p.Path
			} else {
				p.WorktreeRoot = filepath.Join(storage, "override")
			}
			r := checkpointRequest(t, root, "create", p)
			plan := checkpointPlan(t, e.createPreview(fixtureContext(t), r, s, p))
			if plan.Path != want {
				t.Fatalf("explicit placement: %q, want %q", plan.Path, want)
			}
			r.Apply, r.Plan = true, &plan
			r.Expected = &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}
			if err := e.validateCreatePlan(fixtureContext(t), r, s, p, plan.OriginalIntentDigest); err != nil {
				t.Fatalf("explicit placement consumed preferences: %v", err)
			}
		}
	}
}

func TestPlacementPreferenceChangeRejectsFirstAdmissionWithoutEffects(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	params := CreateParams{BranchMode: "new", Branch: "topic"}
	// Freeze the legacy default before preferences are introduced.
	req := createRequest(t, e, checkpointRequest(t, root, "create", params))
	placementWrite(t, e, s, placementJSON(t, filepath.Join(storage, "changed")))
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	if err := e.validateCreatePlan(fixtureContext(t), req, s, params, req.Plan.OriginalIntentDigest); err != ErrPlanChanged {
		t.Fatalf("changed preference accepted stale path: %v", err)
	}
	r := e.createReviewed(fixtureContext(t), req)
	if r.Error == nil || r.Error.Code != "plan_changed" || r.Receipt != nil {
		t.Fatalf("stale first apply was admitted: %+v", r)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	createAbsent(t, req.Plan.Path, e.DataRoot, filepath.Join(e.StateRoot, s.Repository.ID, "namespace.json"), filepath.Join(s.Repository.CommonDir, ownerPinName))
}

func TestPlacementPreferencesOnlySeedFirstCreatePreservesFile(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	preferred := filepath.Join(storage, "preferred")
	path := placementWrite(t, e, s, placementJSON(t, preferred)+"\n")
	before, err := readPrivateFile(path, maxPlacementPreferencesBytes)
	if err != nil {
		t.Fatal(err)
	}
	seedID, err := privateDirectory(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "topic"}))
	want := filepath.Join(preferred, filepath.Base(root), "topic")
	if req.Plan.Path != want {
		t.Fatalf("seed placement: %q, want %q", req.Plan.Path, want)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	createAbsent(t, preferred, filepath.Join(filepath.Dir(path), "namespace.json"), filepath.Join(s.Repository.CommonDir, ownerPinName))
	first := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	if first.Plan.Path != want {
		t.Fatal("first admission lost preference-derived placement")
	}
	after, err := readPrivateFile(path, maxPlacementPreferencesBytes)
	if err != nil || !sameStateFile(before, after) {
		t.Fatal("first admission replaced or changed preference bytes", err)
	}
	ns, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil || ns.RootIdentity != seedID {
		t.Fatal("first admission replaced the seed directory", err)
	}
	beforeRepo, beforeState = fixtureFiles(t, root), fixtureFiles(t, storage)
	replay := e.createReviewed(fixtureContext(t), req)
	if replay.Error != nil || !replay.Historical || replay.Receipt == nil || !reflect.DeepEqual(*replay.Receipt, first) {
		t.Fatalf("seed create did not replay exactly: %+v", replay)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
}

func TestPlacementHistoricalReplayBeforeChangedOrMalformedPreferences(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "topic"}))
	first := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	for _, settings := range []string{placementJSON(t, filepath.Join(storage, "changed")), `{"version":1,broken`} {
		placementWrite(t, e, s, settings)
		beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
		replay := e.createReviewed(fixtureContext(t), req)
		if replay.Error != nil || !replay.Historical || replay.Receipt == nil || !reflect.DeepEqual(*replay.Receipt, first) {
			t.Fatalf("historical replay consumed current placement preferences: %+v", replay)
		}
		checkpointUnchanged(t, root, beforeRepo)
		checkpointUnchanged(t, storage, beforeState)
		createAbsent(t, filepath.Join(storage, "changed"))
	}
	path := filepath.Join(e.StateRoot, s.Repository.ID, "preferences.json")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	blocked := e.createReviewed(fixtureContext(t), req)
	if blocked.Error == nil || blocked.Error.Code != "state_blocked" || blocked.Historical || blocked.Receipt != nil {
		t.Fatalf("historical lookup ignored unsafe preference metadata: %+v", blocked)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
}

func TestPlacementExplicitCreateBypassesMalformedSeedSemantics(t *testing.T) {
	for _, exactPath := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "path"}[exactPath], func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			path := placementWrite(t, e, s, `{"version":broken`)
			before, err := readPrivateFile(path, maxPlacementPreferencesBytes)
			if err != nil {
				t.Fatal(err)
			}
			p := CreateParams{BranchMode: "new", Branch: "topic", WorktreeRoot: filepath.Join(storage, "override")}
			if exactPath {
				p.Path, p.WorktreeRoot = filepath.Join(storage, "exact"), ""
			}
			req := createRequest(t, e, checkpointRequest(t, root, "create", p))
			createCompleted(t, e.createReviewed(fixtureContext(t), req))
			after, err := readPrivateFile(path, maxPlacementPreferencesBytes)
			if err != nil || !sameStateFile(before, after) {
				t.Fatal("explicit create changed malformed preference file", err)
			}
		})
	}
}

func TestPlacementPreferencesRejectUnsupportedBytes(t *testing.T) {
	for name, data := range map[string]string{
		"empty": "", "object": `{}`, "array": `[]`, "null": `null`,
		"version": `{"version":2}`, "version_type": `{"version":"1"}`,
		"unknown": `{"version":1,"extra":true}`, "alias": `{"Version":1}`,
		"duplicate": `{"version":1,"version":1}`, "trailing": `{"version":1} {}`,
		"null_root": `{"version":1,"worktree_root":null}`, "root_type": `{"version":1,"worktree_root":1}`,
		"empty_root": `{"version":1,"worktree_root":""}`, "relative": `{"version":1,"worktree_root":"relative"}`,
		"nul":        `{"version":1,"worktree_root":"/bad\u0000root"}`,
		"surrogate":  `{"version":1,"worktree_root":"/bad\ud800"}`,
		"utf8":       "{\"version\":1,\"worktree_root\":\"/\xff\"}",
		"path_limit": `{"version":1,"worktree_root":"/` + strings.Repeat("a", MaxPathBytes) + `"}`,
		"file_limit": `{"version":1}` + strings.Repeat(" ", maxPlacementPreferencesBytes),
	} {
		t.Run(name, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			placementWrite(t, e, s, data)
			beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
			if _, err := e.placementWorktreeRoot(s.Repository); err != ErrStateBlocked {
				t.Fatalf("unsupported preference accepted: %v", err)
			}
			p := CreateParams{BranchMode: "new", Branch: "topic"}
			checkpointError(t, e.createPreview(fixtureContext(t), checkpointRequest(t, root, "create", p), s, p), "state_blocked")
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeState)
		})
	}
}

func TestPlacementPreferencesPhysicalReadLimits(t *testing.T) {
	for _, kind := range []string{"file_mode", "state_mode", "repo_mode", "symlink", "dangling", "hardlink", "directory", "repo_link", "state_link", "byte_boundary"} {
		t.Run(kind, func(t *testing.T) {
			_, e, storage, s := placementFixture(t)
			path := placementWrite(t, e, s, `{"version":1}`)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "file_mode":
				must(os.Chmod(path, 0644))
			case "state_mode":
				must(os.Chmod(e.StateRoot, 0755))
			case "repo_mode":
				must(os.Chmod(filepath.Dir(path), 0755))
			case "symlink", "dangling":
				target := filepath.Join(storage, "target")
				if kind == "symlink" {
					must(os.Rename(path, target))
				} else {
					must(os.Remove(path))
				}
				must(os.Symlink(target, path))
			case "hardlink":
				must(os.Link(path, filepath.Join(storage, "linked")))
			case "directory":
				must(os.Remove(path))
				must(os.Mkdir(path, 0700))
			case "repo_link", "state_link":
				dir := filepath.Dir(path)
				if kind == "state_link" {
					dir = e.StateRoot
				}
				target := filepath.Join(storage, "moved")
				must(os.Rename(dir, target))
				must(os.Symlink(target, dir))
			case "byte_boundary":
				data := `{"version":1}`
				createWrite(t, path, data+strings.Repeat(" ", maxPlacementPreferencesBytes-len(data)), 0600)
			}
			before := fixtureFiles(t, storage)
			got, err := e.placementWorktreeRoot(s.Repository)
			if kind == "byte_boundary" {
				if err != nil || got != "" {
					t.Fatalf("exact byte bound rejected: %q %v", got, err)
				}
			} else if err != ErrStateBlocked {
				t.Fatalf("unsafe physical preference accepted: %q %v", got, err)
			}
			checkpointUnchanged(t, storage, before)
		})
	}
}
