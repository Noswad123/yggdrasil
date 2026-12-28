//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/store"
)

func TestPrivateInitializeSharedMissingAncestorRefusesBeforeEffects(t *testing.T) {
	for _, mode := range []string{"missing-shared", "existing-shared", "distinct-prefix"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			existing := filepath.Join(storage, "existing")
			if err := os.Mkdir(existing, 0700); err != nil {
				t.Fatal(err)
			}
			shared := filepath.Join(existing, "new-shared")
			e.StateRoot, e.DataRoot = filepath.Join(shared, "state"), filepath.Join(shared, "data")
			if mode == "existing-shared" {
				if err := os.Mkdir(shared, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "distinct-prefix" {
				e.StateRoot = filepath.Join(existing, "new-shared-state")
			}
			s := detailsSelection(t, root, root)
			before := removalAdmissionSnapshot(t, root, existing)
			p, err := e.PreparePrivateStoreInitialize(fixtureContext(t), s)
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, existing)) {
				t.Fatal("prepare changed filesystem")
			}
			if mode == "missing-shared" {
				if p != nil || !errors.Is(err, ErrStateBlocked) {
					t.Fatalf("shared missing ancestor was not refused: %v", err)
				}
				createAbsent(t, shared, e.StateRoot, e.DataRoot, filepath.Join(e.DataRoot, s.RepositoryID), filepath.Join(s.CommonDir, ownerPinName), filepath.Join(s.CommonDir, ownerLockName), filepath.Join(s.CommonDir, managedHookLockName))
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !p.Summary().InitLifecycle {
				t.Fatal("lifecycle initialization not disclosed")
			}
			r, err := e.ApplyPrivateStoreInitialize(fixtureContext(t), p)
			if err != nil || r.Disposition != "succeeded" || !r.MetadataInitialized || !r.InitializeAttempted || !r.ReleaseHealthy {
				t.Fatalf("supported parent layout refused: %+v %v", r, err)
			}
			privateInitializeAssertEmptyStore(t, p.Summary())
		})
	}
}

func TestPrivateInitializeReviewAndRepositoryWideEffects(t *testing.T) {
	for _, mode := range []string{"main", "raw", "locked", "linked-source", "existing", "seed", "registered", "missing-parents"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			target, source := root, root
			if mode != "main" {
				target = filepath.Join(t.TempDir(), "linked")
				fixtureGit(t, root, "worktree", "add", "--detach", target)
			}
			if mode == "locked" {
				fixtureGit(t, root, "worktree", "lock", target)
			}
			if mode == "linked-source" {
				source = target
			}
			var id string
			if mode == "registered" {
				req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "registered")}))
				record := createCompleted(t, e.createReviewed(fixtureContext(t), req))
				target, id = record.Plan.Path, record.CheckoutID
			}
			if mode == "existing" {
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "missing-parents" {
				e.DataRoot = filepath.Join(storage, "missing", "nested", "data")
			}
			s := detailsSelection(t, source, target)
			if id != "" {
				s.CheckoutID = &id
			}
			if mode == "seed" {
				seed := filepath.Join(e.StateRoot, s.RepositoryID)
				if err := os.MkdirAll(seed, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(seed, "preferences.json"), "{}\n", 0600)
			}
			createWrite(t, filepath.Join(target, "untouched.env"), "owned-fixture-only", 0600)
			witness, err := os.Lstat(filepath.Join(target, "untouched.env"))
			if err != nil {
				t.Fatal(err)
			}
			before := removalAdmissionSnapshot(t, root, target, storage)
			previewCtx, cancelPreview := context.WithCancel(fixtureContext(t))
			p, err := e.PreparePrivateStoreInitialize(previewCtx, s)
			cancelPreview()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, target, storage)) {
				t.Fatal("preview wrote repository/store/lifecycle state")
			}
			summary := p.Summary()
			wantInit := mode != "existing" && mode != "registered"
			if summary.InitLifecycle != wantInit || summary.DataRoot != e.DataRoot || summary.StoreRoot != filepath.Join(e.DataRoot, s.RepositoryID) || summary.CommonDir != s.CommonDir || summary.StateRoot != e.StateRoot {
				t.Fatalf("review scope: %+v", summary)
			}
			wantParents := 1
			if mode == "missing-parents" {
				wantParents = 3
			}
			if len(summary.Parents) != wantParents || summary.Parents[len(summary.Parents)-1] != e.DataRoot {
				t.Fatalf("missing parent disclosure: %+v", summary.Parents)
			}
			for i := 1; i < len(summary.Parents); i++ {
				if filepath.Dir(summary.Parents[i]) != summary.Parents[i-1] {
					t.Fatal("parents not ordered")
				}
			}
			summary.Parents[0] = "foreign"
			if p.Summary().Parents[0] == "foreign" {
				t.Fatal("summary aliases parent authority")
			}
			if summary.Selection.CheckoutID != nil {
				*summary.Selection.CheckoutID = "foreign"
				if *p.Summary().Selection.CheckoutID != id {
					t.Fatal("summary aliases checkout ID")
				}
			}
			var lifecycleBefore map[string]string
			if !wantInit {
				lifecycleBefore = fixtureFiles(t, e.StateRoot)
			}
			rawBefore, err := Discover(fixtureContext(t), source)
			if err != nil {
				t.Fatal(err)
			}
			gitBefore := fixtureFiles(t, s.CommonDir)
			copied := *p
			r, err := e.ApplyPrivateStoreInitialize(fixtureContext(t), p)
			if err != nil || r.Disposition != "succeeded" || !r.InitializeAttempted || r.InitializeOutcome != "succeeded" || !r.ReleaseHealthy || !r.StoreReleaseHealthy || !r.CleanupHealthy || r.MetadataUnconfirmed || r.MetadataInitialized != wantInit || r.ErrorCode != "" {
				t.Fatalf("initialize: %+v %v", r, err)
			}
			if r.Effects.Publication != "confirmed" || r.Effects.Durability != "confirmed" || r.Effects.unconfirmed() || r.ParentsCreated != wantParents {
				t.Fatalf("publication/parent facts: %+v", r)
			}
			if r.DataRoot != p.Summary().DataRoot || r.StoreRoot != p.Summary().StoreRoot {
				t.Fatal("reviewed result roots lost")
			}
			privateInitializeAssertEmptyStore(t, p.Summary())
			// A linked/main selection does not narrow repository-wide availability.
			for _, checkout := range []string{root, target} {
				if _, err := store.ObserveStatus(fixtureContext(t), checkout, e.DataRoot); err != nil {
					t.Fatal("initialized store unavailable to linked checkout", err)
				}
			}
			after, err := os.Lstat(filepath.Join(target, "untouched.env"))
			if err != nil || !os.SameFile(witness, after) || !after.Mode().IsRegular() || after.Mode() != witness.Mode() || after.Size() != witness.Size() || !after.ModTime().Equal(witness.ModTime()) {
				t.Fatal("initialization imported/linked/changed source file", err)
			}
			rawAfter, err := Discover(fixtureContext(t), source)
			if err != nil || rawAfter.Repository != rawBefore.Repository || rawAfter.Revision != rawBefore.Revision {
				t.Fatal("initialization changed source Git inventory", err)
			}
			gitAfter := fixtureFiles(t, s.CommonDir)
			delete(gitBefore, filepath.Join(s.CommonDir, ownerPinName))
			delete(gitAfter, filepath.Join(s.CommonDir, ownerPinName))
			if !reflect.DeepEqual(gitBefore, gitAfter) {
				t.Fatal("initialization changed source Git metadata/index/excludes")
			}
			if !wantInit {
				checkpointUnchanged(t, e.StateRoot, lifecycleBefore)
			} else {
				ns, err := ObserveNamespace(fixtureContext(t), e, source)
				if err != nil {
					t.Fatal(err)
				}
				reg, _, records, _, err := readRegistryScope(ns)
				if err != nil || reg.ID != "" || len(reg.Entries) != 0 || len(records) != 0 {
					t.Fatal("initialization created registry/adoption/receipt history", err)
				}
			}
			for _, used := range []*PrivateInitializePlan{p, &copied} {
				got, err := e.ApplyPrivateStoreInitialize(fixtureContext(t), used)
				if err == nil || got.Disposition != "refused" || got.InitializeAttempted || got.StoreRoot != p.Summary().StoreRoot || got.Effects != privateInitializeNoEffects() || !got.StoreReleaseHealthy || !got.CleanupHealthy {
					t.Fatal("consumed/copy authority accepted or empty effects lost")
				}
			}
			createAbsent(t, filepath.Join(s.CommonDir, ownerLockName), filepath.Join(s.CommonDir, managedHookLockName), filepath.Join(r.StoreRoot, "lock"))
		})
	}
}

func privateInitializeAssertEmptyStore(t *testing.T, s PrivateInitializeSummary) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.StoreRoot, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Version   int               `json:"version"`
		CommonDir string            `json:"source_common_dir"`
		Mappings  []json.RawMessage `json:"mappings"`
	}
	if json.Unmarshal(b, &config) != nil || config.Version != 2 || config.CommonDir != s.CommonDir || len(config.Mappings) != 0 {
		t.Fatal("store not empty v2 repository-scoped metadata")
	}
	if fixtureGit(t, filepath.Join(s.StoreRoot, "private"), "symbolic-ref", "HEAD") != "refs/heads/main" {
		t.Fatal("private Git main HEAD missing")
	}
	createAbsent(t, filepath.Join(s.StoreRoot, "private", ".git", "refs", "heads", "main"))
	entries, err := os.ReadDir(filepath.Join(s.StoreRoot, "private", "files"))
	if err != nil || len(entries) != 0 {
		t.Fatal("initialization imported source data", err)
	}
}

func TestPrivateInitializeStaleScopeAndWinnerRefusal(t *testing.T) {
	for _, mode := range []string{"source-ref", "target-ref", "id", "source", "target", "head", "namespace", "ancestor", "parents", "winner", "managed", "foreign-data", "foreign-state", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			target := filepath.Join(t.TempDir(), "linked")
			fixtureGit(t, root, "worktree", "add", "--detach", target)
			if err := os.MkdirAll(filepath.Join(storage, "existing"), 0700); err != nil {
				t.Fatal(err)
			}
			e.DataRoot = filepath.Join(storage, "existing", "missing", "data")
			s := detailsSelection(t, root, target)
			p, err := e.PreparePrivateStoreInitialize(fixtureContext(t), s)
			if err != nil {
				t.Fatal(err)
			}
			ctx := fixtureContext(t)
			switch mode {
			case "source-ref", "target-ref", "id":
				if mode == "source-ref" {
					s.SourceReference = "wrong"
				}
				if mode == "target-ref" {
					s.CheckoutRef = "wrong"
				}
				if mode == "id" {
					id := "wrong"
					s.CheckoutID = &id
				}
				if _, err := e.PreparePrivateStoreInitialize(ctx, s); err == nil {
					t.Fatal("stale selection accepted")
				}
				return
			case "source", "target":
				path := target
				if mode == "source" {
					path = root
				}
				if err := os.Rename(path, path+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "head":
				fixtureGit(t, target, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "drift")
			case "namespace":
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			case "ancestor":
				path := filepath.Join(storage, "existing")
				if err := os.Rename(path, path+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "parents":
				if err := os.Mkdir(filepath.Join(storage, "existing", "missing"), 0700); err != nil {
					t.Fatal(err)
				}
			case "winner":
				if err := os.MkdirAll(p.Summary().StoreRoot, 0700); err != nil {
					t.Fatal(err)
				}
			case "managed":
				createWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "{}", 0600)
			case "foreign-data":
				e.DataRoot += "-other"
			case "foreign-state":
				e.StateRoot += "-other"
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			var metadataBefore map[string]string
			if mode == "namespace" {
				metadataBefore = fixtureFiles(t, e.StateRoot)
			}
			r, err := e.ApplyPrivateStoreInitialize(ctx, p)
			if err == nil || r.Disposition != "refused" || r.InitializeAttempted || r.MetadataInitialized || r.MetadataUnconfirmed || r.Effects != privateInitializeNoEffects() || !r.StoreReleaseHealthy || !r.CleanupHealthy || r.ErrorCode != "private_initialize_blocked" || r.StoreRoot != p.Summary().StoreRoot || r.DataRoot != p.Summary().DataRoot {
				t.Fatalf("stale initialize: %+v %v", r, err)
			}
			if mode == "namespace" {
				checkpointUnchanged(t, e.StateRoot, metadataBefore)
			} else {
				createAbsent(t, e.StateRoot, filepath.Join(s.CommonDir, ownerPinName))
			}
			if mode == "winner" {
				entries, err := os.ReadDir(p.Summary().StoreRoot)
				if err != nil || len(entries) != 0 {
					t.Fatal("winner adopted or repaired", err)
				}
			}
		})
	}
	if r, err := (Engine{}).ApplyPrivateStoreInitialize(context.Background(), nil); err == nil || r.Disposition != "refused" || r.InitializeAttempted {
		t.Fatal("nil plan accepted")
	}
}

func TestPrivateInitializeInitialRefusalsPreserveState(t *testing.T) {
	for _, mode := range []string{"empty-root", "partial-root", "initialized-root", "managed", "busy", "partial-namespace", "wrong-pin", "unsettled", "incompatible-data"} {
		t.Run(mode, func(t *testing.T) {
			root, e, _ := checkpointFixture(t)
			s := detailsSelection(t, root, root)
			storeRoot := filepath.Join(e.DataRoot, s.RepositoryID)
			switch mode {
			case "empty-root", "partial-root":
				if err := os.MkdirAll(storeRoot, 0700); err != nil {
					t.Fatal(err)
				}
				if mode == "partial-root" {
					createWrite(t, filepath.Join(storeRoot, "config.json"), "{}", 0600)
				}
			case "initialized-root":
				p, err := e.PreparePrivateStoreInitialize(fixtureContext(t), s)
				if err != nil {
					t.Fatal(err)
				}
				if r, err := e.ApplyPrivateStoreInitialize(fixtureContext(t), p); err != nil || r.Disposition != "succeeded" {
					t.Fatalf("fixture initialization: %+v %v", r, err)
				}
			case "managed":
				createWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "{}", 0600)
			case "busy":
				createWrite(t, filepath.Join(s.CommonDir, ownerLockName), checkpointOperationID+"\n", 0600)
			case "partial-namespace":
				if err := os.MkdirAll(filepath.Join(e.StateRoot, s.RepositoryID), 0700); err != nil {
					t.Fatal(err)
				}
			case "wrong-pin":
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
				e.StateRoot += "-other"
			case "unsettled":
				original, plan := arc47Plan(t, root, e, checkpointOperationID)
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				arc47Prepare(t, NewLedger(o), original, plan)
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			case "incompatible-data":
				req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(filepath.Dir(e.StateRoot), "created")}))
				createCompleted(t, e.createReviewed(fixtureContext(t), req))
				e.DataRoot += "-other"
			}
			before := removalAdmissionSnapshot(t, root, filepath.Dir(e.StateRoot))
			if _, err := e.PreparePrivateStoreInitialize(fixtureContext(t), s); err == nil {
				t.Fatal("unsafe/existing state accepted")
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, filepath.Dir(e.StateRoot))) {
				t.Fatal("refusal changed state")
			}
		})
	}
}

func TestPrivateInitializeCoordinatorFailuresRetainPublication(t *testing.T) {
	for _, mode := range []string{"metadata-only", "existing-metadata-only", "under-lock", "preflight-release", "namespace-initialization", "owner-release", "hook-release", "cancel-before", "cancel-after", "scope-after"} {
		t.Run(mode, func(t *testing.T) {
			root, e, _ := checkpointFixture(t)
			s := detailsSelection(t, root, root)
			if mode == "existing-metadata-only" {
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			}
			p, err := e.PreparePrivateStoreInitialize(fixtureContext(t), s)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(fixtureContext(t))
			defer cancel()
			hooks := privateInitializeHooks{}
			switch mode {
			case "metadata-only", "existing-metadata-only":
				hooks.beforeInitialize = func() {
					if err := os.MkdirAll(p.Summary().StoreRoot, 0700); err != nil {
						t.Fatal(err)
					}
				}
			case "under-lock", "preflight-release":
				hooks.owner.fileSync = func(f *os.File) error {
					if err := os.MkdirAll(p.Summary().StoreRoot, 0700); err != nil {
						t.Fatal(err)
					}
					return f.Sync()
				}
				if mode == "preflight-release" {
					hooks.owner.unlock = func(string) error { return ErrStateBlocked }
				}
			case "namespace-initialization":
				hooks.owner.initializing = func(Namespace) { createWrite(t, filepath.Join(s.CommonDir, ownerPinName), "partial", 0600) }
			case "owner-release":
				hooks.owner.unlock = func(string) error { return ErrStateBlocked }
			case "hook-release":
				hooks.beforeRelease = func() {
					if err := os.Remove(filepath.Join(s.CommonDir, managedHookLockName)); err != nil {
						t.Fatal(err)
					}
				}
			case "cancel-before":
				hooks.beforeInitialize = cancel
			case "cancel-after":
				hooks.afterInitialize = cancel
			case "scope-after":
				hooks.afterInitialize = func() { fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "drift") }
			}
			r, err := e.applyPrivateStoreInitialize(ctx, p, hooks)
			want := "unknown"
			if mode == "metadata-only" {
				want = "partial"
			}
			if mode == "existing-metadata-only" || mode == "under-lock" {
				want = "refused"
			}
			if err == nil || r.Disposition != want || r.ErrorCode != "private_initialize_blocked" || r.StoreRoot != p.Summary().StoreRoot {
				t.Fatalf("coordinator fault: %+v %v", r, err)
			}
			attempted := mode == "owner-release" || mode == "hook-release" || mode == "cancel-after" || mode == "scope-after"
			if r.InitializeAttempted != attempted {
				t.Fatalf("attempt accounting: %+v", r)
			}
			if attempted {
				if r.InitializeOutcome != "succeeded" || r.Effects.Publication != "confirmed" || r.Effects.Durability != "confirmed" || r.ParentsCreated != len(p.Summary().Parents) || !r.StoreReleaseHealthy || !r.CleanupHealthy {
					t.Fatalf("known store publication facts erased: %+v", r)
				}
				privateInitializeAssertEmptyStore(t, p.Summary())
			} else if r.Effects != privateInitializeNoEffects() || r.InitializeOutcome != "not_attempted" || !r.StoreReleaseHealthy || !r.CleanupHealthy {
				t.Fatal("unattempted store phases overstated")
			}
			if mode == "namespace-initialization" && (!r.MetadataUnconfirmed || r.MetadataInitialized || r.ReleaseHealthy) {
				t.Fatalf("namespace uncertainty lost: %+v", r)
			}
			if mode == "preflight-release" && (r.MetadataUnconfirmed || r.MetadataInitialized || r.ReleaseHealthy) {
				t.Fatalf("coordination release failure conflated with initialization: %+v", r)
			}
			if mode == "under-lock" {
				createAbsent(t, e.StateRoot, filepath.Join(s.CommonDir, ownerPinName), filepath.Join(s.CommonDir, ownerLockName))
			}
		})
	}
}

func TestPrivateInitializeDispositionFacts(t *testing.T) {
	base := PrivateInitializeResult{InitializeAttempted: true, InitializeOutcome: "failed", Effects: privateInitializeNoEffects(), StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true}
	for _, tc := range []struct {
		name, want string
		change     func(*PrivateInitializeResult)
	}{
		{"cleaned-staging", "refused", func(r *PrivateInitializeResult) {
			r.Effects.Staging = "confirmed"
			r.Effects.Publication = "not_published"
		}},
		{"metadata-only", "partial", func(r *PrivateInitializeResult) { r.MetadataInitialized = true }},
		{"metadata-uncertain", "unknown", func(r *PrivateInitializeResult) { r.MetadataUnconfirmed = true }},
		{"parent-subset", "partial", func(r *PrivateInitializeResult) {
			r.ParentsCreated = 1
			r.Effects.Parents = "confirmed"
			r.Effects.Publication = "not_published"
		}},
		{"parent-uncertain", "unknown", func(r *PrivateInitializeResult) { r.ParentsCreated = 1; r.Effects.Parents = "unconfirmed" }},
		{"publication-uncertain", "unknown", func(r *PrivateInitializeResult) { r.Effects.Publication = "unconfirmed" }},
		{"published-not-durable", "unknown", func(r *PrivateInitializeResult) {
			r.Effects.Publication = "confirmed"
			r.Effects.Durability = "unconfirmed"
		}},
		{"published-durability-not-attempted", "unknown", func(r *PrivateInitializeResult) { r.Effects.Publication = "confirmed" }},
		{"cleanup-uncertain", "unknown", func(r *PrivateInitializeResult) { r.CleanupHealthy = false }},
		{"release-uncertain", "unknown", func(r *PrivateInitializeResult) { r.StoreReleaseHealthy = false }},
		{"success", "succeeded", func(r *PrivateInitializeResult) {
			r.InitializeOutcome = "succeeded"
			r.Effects = PrivateInitializeEffects{"confirmed", "confirmed", "confirmed", "confirmed"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			tc.change(&r)
			if got := r.disposition(false, false); got != tc.want {
				t.Fatalf("disposition %s, want %s", got, tc.want)
			}
		})
	}
}
