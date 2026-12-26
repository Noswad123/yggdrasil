//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/store"
)

const checkoutTrackFixtureBody = "reviewed-track-fixture-only\n"

func checkoutTrackFixture(t *testing.T, linked bool) (string, string, Engine, *store.Manager) {
	t.Helper()
	root, e, _ := checkpointFixture(t)
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	target := root
	if linked {
		target = filepath.Join(t.TempDir(), "linked")
		fixtureGit(t, root, "worktree", "add", "--detach", target)
	}
	if err := os.Mkdir(filepath.Join(target, "local"), 0700); err != nil {
		t.Fatal(err)
	}
	createWrite(t, filepath.Join(target, "local", "new.env"), checkoutTrackFixtureBody, 0600)
	return root, target, e, m
}

func checkoutTrackAssertImport(t *testing.T, target string, m *store.Manager, s CheckoutTrackSummary, r CheckoutTrackResult) {
	t.Helper()
	if r.Disposition != "succeeded" || !r.ImportAttempted || r.ImportOutcome != "succeeded" || !r.ReleaseHealthy || !r.StoreReleaseHealthy || !r.CleanupHealthy || r.MetadataUnconfirmed || r.ErrorCode != "" {
		t.Fatalf("import result: %+v", r)
	}
	if r.BytesAcquired != int64(len(checkoutTrackFixtureBody)) || r.NewCheckpoint == "" || r.Path != s.Path || r.BackupRef != s.BackupRef || r.OldCheckpoint != s.PriorCheckpoint {
		t.Fatal("import intent/accounting lost")
	}
	if r.Effects != (CheckoutTrackEffects{"confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed"}) {
		t.Fatalf("phases: %+v", r.Effects)
	}
	link, err := os.Readlink(filepath.Join(target, s.Path))
	if err != nil || link != filepath.Join(m.Root(), "private", "files", s.Path) {
		t.Fatal("source link not approved mapping", err)
	}
	for _, path := range []string{filepath.Join(m.Root(), s.BackupRef), filepath.Join(m.Root(), "private", "files", s.Path)} {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != checkoutTrackFixtureBody {
			t.Fatal("import/backup body mismatch", err)
		}
	}
	if fixtureGit(t, filepath.Join(m.Root(), "private"), "show", r.NewCheckpoint+":files/"+s.Path) != strings.TrimSuffix(checkoutTrackFixtureBody, "\n") {
		t.Fatal("import checkpoint missing approved file")
	}
}

func TestCheckoutTrackInitializationAndExactEffects(t *testing.T) {
	for _, mode := range []string{"main", "linked", "locked", "linked-source", "existing", "seed", "registered"} {
		t.Run(mode, func(t *testing.T) {
			root, target, e, m := checkoutTrackFixture(t, mode != "main")
			source := root
			if mode == "linked-source" {
				source = target
			}
			if mode == "locked" {
				fixtureGit(t, root, "worktree", "lock", target)
			}
			var registeredID string
			if mode == "registered" {
				req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(filepath.Dir(e.StateRoot), "registered")}))
				record := attachmentSucceeded(t, e.createReviewed(fixtureContext(t), req), "already_attached", 0)
				target, registeredID = record.Plan.Path, record.CheckoutID
				if err := os.Mkdir(filepath.Join(target, "local"), 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(target, "local", "new.env"), checkoutTrackFixtureBody, 0600)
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
			selection := detailsSelection(t, source, target)
			if registeredID != "" {
				selection.CheckoutID = &registeredID
			}
			if mode == "seed" {
				seed := filepath.Join(e.StateRoot, selection.RepositoryID)
				if err := os.MkdirAll(seed, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(seed, "preferences.json"), "{}\n", 0600)
			}
			before := removalAdmissionSnapshot(t, root, target, filepath.Dir(e.StateRoot))
			previewCtx, cancelPreview := context.WithCancel(fixtureContext(t))
			p, err := e.PrepareCheckoutTrack(previewCtx, selection, "local/new.env")
			cancelPreview()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, target, filepath.Dir(e.StateRoot))) {
				t.Fatal("preview changed files")
			}
			s := p.Summary()
			wantInit := mode != "existing" && mode != "registered"
			if s.InitLifecycle != wantInit || s.StateRoot != e.StateRoot || s.SizeBytes != int64(len(checkoutTrackFixtureBody)) || s.Path != "local/new.env" || s.BackupRef == "" || s.ExcludeScope != "common" || !s.ExcludeChanged {
				t.Fatalf("summary: %+v", s)
			}
			if len(s.CentralParents) != 1 || s.CentralParents[0] != "local" {
				t.Fatal("central parent not disclosed")
			}
			s.CentralParents[0] = "foreign"
			if p.Summary().CentralParents[0] != "local" {
				t.Fatal("summary aliases authority")
			}
			if s.Selection.CheckoutID != nil {
				*s.Selection.CheckoutID = "foreign"
				if *p.Summary().Selection.CheckoutID != registeredID {
					t.Fatal("summary ID aliases authority")
				}
			}
			var beforeLifecycle map[string]string
			if !wantInit {
				beforeLifecycle = fixtureFiles(t, e.StateRoot)
			}
			copied := *p
			r, err := e.ApplyCheckoutTrack(fixtureContext(t), p)
			if err != nil {
				t.Fatalf("import: %+v %v", r, err)
			}
			checkoutTrackAssertImport(t, target, m, p.Summary(), r)
			if r.MetadataInitialized != wantInit {
				t.Fatal("initialization accounting")
			}
			if !wantInit {
				checkpointUnchanged(t, e.StateRoot, beforeLifecycle)
			}
			if mode != "registered" {
				ns, err := ObserveNamespace(fixtureContext(t), e, root)
				if err != nil {
					t.Fatal(err)
				}
				reg, _, receipts, _, err := readRegistryScope(ns)
				if err != nil || reg.ID != "" || len(reg.Entries) != 0 || len(receipts) != 0 {
					t.Fatal("import invented adoption/history", err)
				}
			}
			for _, used := range []*CheckoutTrackPlan{p, &copied} {
				got, err := e.ApplyCheckoutTrack(fixtureContext(t), used)
				if err == nil || got.Disposition != "refused" || got.ImportAttempted || got.Path != p.Summary().Path || got.BackupRef != p.Summary().BackupRef {
					t.Fatal("consumed/copy authority accepted or intent lost")
				}
			}
			createAbsent(t, filepath.Join(selection.CommonDir, ownerLockName), filepath.Join(selection.CommonDir, managedHookLockName), filepath.Join(m.Root(), "lock"))
		})
	}
}

func TestCheckoutTrackContentFreePreviewAndCommittedOtherMapping(t *testing.T) {
	root, target, e, m := checkoutTrackFixture(t, false)
	createWrite(t, filepath.Join(root, "old.env"), "committed fixture", 0600)
	if err := m.Track("old.env"); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(m.Root(), "private")
	old := fixtureGit(t, private, "rev-parse", "HEAD")
	createWrite(t, filepath.Join(private, "files", "old.env"), "unsnapshotted fixture", 0600)
	path := filepath.Join(target, "local", "new.env")
	if os.Geteuid() != 0 {
		if err := os.Chmod(path, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	}
	p, err := e.PrepareCheckoutTrack(fixtureContext(t), detailsSelection(t, root, target), "local/new.env")
	if err != nil {
		t.Fatal(err)
	}
	if p.Summary().PriorCheckpoint != old {
		t.Fatal("prior checkpoint omitted")
	}
	// Changing permissions after review must invalidate that review; prepare a
	// fresh approval for execution, while keeping unrelated live bytes changed.
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	p, err = e.PrepareCheckoutTrack(fixtureContext(t), detailsSelection(t, root, target), "local/new.env")
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.ApplyCheckoutTrack(fixtureContext(t), p)
	if err != nil {
		t.Fatalf("import: %+v %v", r, err)
	}
	checkoutTrackAssertImport(t, target, m, p.Summary(), r)
	if fixtureGit(t, private, "show", r.NewCheckpoint+":files/old.env") != "committed fixture" {
		t.Fatal("checkpoint captured unrelated live change")
	}
	body, err := os.ReadFile(filepath.Join(private, "files", "old.env"))
	if err != nil || string(body) != "unsnapshotted fixture" {
		t.Fatal("unrelated live mapping changed", err)
	}
}

func TestCheckoutTrackRefusesStaleReview(t *testing.T) {
	for _, mode := range []string{"source-ref", "target-ref", "id", "path", "source", "target", "head", "index", "git-config", "exclude", "store-config", "history", "central-parent", "managed", "foreign", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			root, target, e, m := checkoutTrackFixture(t, true)
			s := detailsSelection(t, root, target)
			p, err := e.PrepareCheckoutTrack(fixtureContext(t), s, "local/new.env")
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
				if _, err := e.PrepareCheckoutTrack(ctx, s, "local/new.env"); err == nil {
					t.Fatal("stale selection accepted")
				}
				return
			case "path":
				path := filepath.Join(target, "local", "new.env")
				if err := os.Rename(path, path+"-retained"); err != nil {
					t.Fatal(err)
				}
				createWrite(t, path, checkoutTrackFixtureBody, 0600)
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
			case "index":
				createWrite(t, filepath.Join(target, "public"), "fixture", 0600)
				fixtureGit(t, target, "add", "public")
			case "git-config":
				fixtureGit(t, root, "config", "alias.reviewed-drift", "status")
			case "exclude":
				createWrite(t, filepath.Join(s.CommonDir, "info", "exclude"), "# drift\n", 0600)
			case "store-config":
				path := filepath.Join(m.Root(), "config.json")
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				createWrite(t, path, string(b)+"\n", 0600)
			case "history":
				createWrite(t, filepath.Join(m.Root(), "private", ".git", "packed-refs"), "foreign", 0600)
			case "central-parent":
				if err := os.Mkdir(filepath.Join(m.Root(), "private", "files", "local"), 0700); err != nil {
					t.Fatal(err)
				}
			case "managed":
				createWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "{}", 0600)
			case "foreign":
				e.DataRoot += "-other"
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			r, err := e.ApplyCheckoutTrack(ctx, p)
			if err == nil || r.Disposition != "refused" || r.MetadataInitialized || r.MetadataUnconfirmed || r.ImportAttempted || r.ErrorCode != "checkout_track_blocked" {
				t.Fatalf("stale import: %+v %v", r, err)
			}
			createAbsent(t, e.StateRoot, filepath.Join(s.CommonDir, ownerPinName))
		})
	}
	if r, err := (Engine{}).ApplyCheckoutTrack(context.Background(), nil); err == nil || r.Disposition != "refused" {
		t.Fatal("nil authority accepted")
	}
}

func TestCheckoutTrackInitialRefusalsNeverInitialize(t *testing.T) {
	for _, mode := range []string{"absent-store", "v1", "directory", "symlink", "managed", "busy", "partial", "wrong-pin", "literal"} {
		t.Run(mode, func(t *testing.T) {
			root, target, e, m := checkoutTrackFixture(t, false)
			s := detailsSelection(t, root, target)
			path := "local/new.env"
			switch mode {
			case "absent-store":
				if err := os.RemoveAll(m.Root()); err != nil {
					t.Fatal(err)
				}
			case "v1":
				b, err := json.Marshal(map[string]any{"version": 1, "source_common_dir": s.CommonDir, "managed_paths": []string{}})
				if err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(m.Root(), "config.json"), string(b), 0600)
			case "directory":
				path = "local"
			case "symlink":
				if err := os.Remove(filepath.Join(target, path)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../other", filepath.Join(target, path)); err != nil {
					t.Fatal(err)
				}
			case "managed":
				createWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "{}", 0600)
			case "busy":
				createWrite(t, filepath.Join(s.CommonDir, ownerLockName), checkpointOperationID+"\n", 0600)
			case "partial":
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
			case "literal":
				for _, bad := range []string{"", "../local/new.env", "./local/new.env", "/absolute", "local//new.env", "local/new.env/", "local/../new.env", "nul\x00path"} {
					if _, err := e.PrepareCheckoutTrack(fixtureContext(t), s, bad); err == nil {
						t.Fatal("normalized invalid literal")
					}
				}
				return
			}
			before := removalAdmissionSnapshot(t, root, filepath.Dir(e.StateRoot))
			if _, err := e.PrepareCheckoutTrack(fixtureContext(t), s, path); err == nil {
				t.Fatal("unsafe initial import accepted")
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, filepath.Dir(e.StateRoot))) {
				t.Fatal("refusal initialized/repaired state")
			}
		})
	}
}

func TestCheckoutTrackCoordinatorFailuresKeepPhaseEvidence(t *testing.T) {
	for _, mode := range []string{"metadata-only", "existing-metadata-only", "under-lock", "preflight-release", "initialization", "owner-release", "hook-release", "cancel-before-import", "cancel-after-import", "scope-after-import"} {
		t.Run(mode, func(t *testing.T) {
			root, target, e, _ := checkoutTrackFixture(t, true)
			s := detailsSelection(t, root, target)
			if mode == "existing-metadata-only" {
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			}
			p, err := e.PrepareCheckoutTrack(fixtureContext(t), s, "local/new.env")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(fixtureContext(t))
			defer cancel()
			hooks := checkoutTrackHooks{}
			switch mode {
			case "metadata-only", "existing-metadata-only":
				hooks.beforeImport = func() { createWrite(t, filepath.Join(target, p.Summary().Path), "changed fixture", 0600) }
			case "under-lock", "preflight-release":
				hooks.owner.fileSync = func(f *os.File) error {
					createWrite(t, filepath.Join(s.CommonDir, "info", "exclude"), "# drift\n", 0600)
					return f.Sync()
				}
				if mode == "preflight-release" {
					hooks.owner.unlock = func(string) error { return ErrStateBlocked }
				}
			case "initialization":
				hooks.owner.initializing = func(Namespace) { createWrite(t, filepath.Join(s.CommonDir, ownerPinName), "partial", 0600) }
			case "owner-release":
				hooks.owner.unlock = func(string) error { return errors.New("private fault never exported") }
			case "hook-release":
				hooks.beforeRelease = func() {
					if err := os.Remove(filepath.Join(s.CommonDir, managedHookLockName)); err != nil {
						t.Fatal(err)
					}
				}
			case "cancel-before-import":
				hooks.beforeImport = cancel
			case "cancel-after-import":
				hooks.afterImport = cancel
			case "scope-after-import":
				hooks.afterImport = func() { fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "drift") }
			}
			r, err := e.applyCheckoutTrack(ctx, p, hooks)
			want := "unknown"
			if mode == "metadata-only" {
				want = "partial"
			}
			if mode == "under-lock" || mode == "existing-metadata-only" {
				want = "refused"
			}
			if err == nil || r.Disposition != want || r.ErrorCode != "checkout_track_blocked" || r.Path != p.Summary().Path || r.BackupRef != p.Summary().BackupRef {
				t.Fatalf("fault classification: %+v %v", r, err)
			}
			attempted := mode == "owner-release" || mode == "hook-release" || mode == "cancel-after-import" || mode == "scope-after-import"
			if r.ImportAttempted != attempted {
				t.Fatalf("attempt lost: %+v", r)
			}
			if attempted && (r.ImportOutcome != "succeeded" || r.Effects.Config != "confirmed" || r.Effects.Checkpoint != "confirmed" || r.NewCheckpoint == "" || r.BytesAcquired != int64(len(checkoutTrackFixtureBody))) {
				t.Fatalf("known successful phases erased: %+v", r)
			}
			if mode == "initialization" && (!r.MetadataUnconfirmed || r.MetadataInitialized || r.ReleaseHealthy) {
				t.Fatalf("initialization uncertainty lost: %+v", r)
			}
			if mode == "preflight-release" && (r.MetadataUnconfirmed || r.MetadataInitialized || r.ReleaseHealthy) {
				t.Fatalf("pre-initialization release failure conflated with namespace creation: %+v", r)
			}
			if mode == "under-lock" {
				createAbsent(t, e.StateRoot, filepath.Join(s.CommonDir, ownerPinName), filepath.Join(s.CommonDir, ownerLockName))
			}
		})
	}
}

func TestCheckoutTrackPhaseFacts(t *testing.T) {
	e := checkoutTrackNoEffects()
	if e.unconfirmed() || e.persistent() {
		t.Fatal("empty effects claim progress")
	}
	e.Staging = "confirmed"
	if e.persistent() {
		t.Fatal("cleaned isolated staging classified as live effect")
	}
	e.Objects = "confirmed"
	if !e.persistent() || e.unconfirmed() {
		t.Fatal("known objects not persistent")
	}
	e.Config = "unconfirmed"
	if !e.unconfirmed() {
		t.Fatal("unconfirmed config lost")
	}
}

func TestCheckoutTrackLiteralNamesRemainLiteral(t *testing.T) {
	for _, path := range []string{" leading and trailing ", "~literal", "$literal", "a*b"} {
		t.Run(path, func(t *testing.T) {
			root, target, e, m := checkoutTrackFixture(t, false)
			createWrite(t, filepath.Join(target, path), checkoutTrackFixtureBody, 0600)
			p, err := e.PrepareCheckoutTrack(fixtureContext(t), detailsSelection(t, root, target), path)
			if err != nil {
				t.Fatal(err)
			}
			if p.Summary().Path != path {
				t.Fatal("literal path was normalized or expanded")
			}
			r, err := e.ApplyCheckoutTrack(fixtureContext(t), p)
			if err != nil {
				t.Fatalf("literal import: %+v %v", r, err)
			}
			checkoutTrackAssertImport(t, target, m, p.Summary(), r)
		})
	}
}
