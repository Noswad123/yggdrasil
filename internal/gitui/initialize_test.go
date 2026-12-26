package gitui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/store"
	"yggdrasil/internal/worktree"
)

// Only the exported service boundary is injected. Every capability is prepared
// by Engine; no private native/store authority is forged or edited.
type backendInitializeService struct {
	t       *testing.T
	engine  worktree.Engine
	prepare func(context.Context, worktree.DetailsSelection) (*worktree.PrivateInitializePlan, error)
	apply   func(context.Context, *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error)
}

func (s *backendInitializeService) Handle(context.Context, worktree.Request) worktree.Response {
	s.t.Error("Initialize fell back to generalized Handler")
	return worktree.Response{}
}

func (s *backendInitializeService) PreparePrivateStoreInitialize(ctx context.Context, selection worktree.DetailsSelection) (*worktree.PrivateInitializePlan, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > readBudget {
		s.t.Error("Initialize preview lost bounded deadline")
	}
	if s.prepare != nil {
		return s.prepare(ctx, selection)
	}
	return s.engine.PreparePrivateStoreInitialize(ctx, selection)
}

func (s *backendInitializeService) ApplyPrivateStoreInitialize(ctx context.Context, plan *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 120*time.Second {
		s.t.Error("Initialize apply lost bounded deadline")
	}
	if s.apply != nil {
		return s.apply(ctx, plan)
	}
	return s.engine.ApplyPrivateStoreInitialize(ctx, plan)
}

func backendInitializeFixture(t *testing.T, mode string) (*Backend, *backendInitializeService, worktreebackend.Selection) {
	t.Helper()
	b, e, source := lifecycleFixture(t)
	target := filepath.Join(filepath.Dir(source.SourceDir), "linked")
	if mode == "main" {
		target = source.SourceDir
	}
	if mode == "registered" {
		o, err := b.Apply(context.Background(), createReview(t, b, source, "initialize-registered"))
		if err != nil || o.Receipt == nil {
			t.Fatal(o, err)
		}
		target = o.Receipt.Path
		b = NewBackend(e, nil)
	}
	if mode == "missing parents" {
		e.DataRoot = filepath.Join(filepath.Dir(source.SourceDir), "new", "nested", "data")
	}
	if mode == "existing namespace" {
		o, err := worktree.AcquireOwner(context.Background(), e, source.SourceDir, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "linked source" {
		source.SourceDir, target = target, source.SourceDir
	}
	selection := backendAttachSelection(t, NewBackend(e, nil), source.SourceDir, target)
	svc := &backendInitializeService{t: t, engine: e}
	b.engine = svc
	b.normalize = func(context.Context, string) (string, error) {
		t.Error("Initialize attempted raw source normalization")
		return "", errors.New("unexpected normalization")
	}
	return b, svc, selection
}

func backendInitializeReview(t *testing.T, b *Backend, s worktreebackend.Selection) worktreebackend.Review {
	t.Helper()
	p, err := b.PrepareInitialize(context.Background(), s)
	if err != nil || p.Review == nil || p.Outcome != nil {
		t.Fatalf("PrepareInitialize: %+v, %v", p, err)
	}
	return p.Review
}

func backendInitializeIdentity(t *testing.T, o worktreebackend.Outcome, s worktreebackend.ReviewSummary) {
	t.Helper()
	if !o.SessionLocal || o.SessionKey != s.SessionKey || o.Operation != s.Operation || o.Operation.OperationID != "" || o.Receipt != nil || o.Action != "initialize" || o.TargetPath != s.Path {
		t.Fatal("lost Initialize session identity or invented durable receipt", o)
	}
}

func backendInitializeEmptyStore(t *testing.T, s *worktreebackend.PrivateInitializeReviewSummary) {
	t.Helper()
	files := backendDetailsSnapshot(t, s.StoreRoot)
	if len(files) != 13 { // ten directories and three deterministic metadata files
		t.Fatal("unexpected empty-store layout", files)
	}
	err := filepath.WalkDir(s.StoreRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0600)
		if d.IsDir() {
			want = 0700
		}
		if st.Mode().Perm() != want || !d.IsDir() && !st.Mode().IsRegular() {
			t.Errorf("private layout permission/type %s: %s", path, st.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.StoreRoot, "config.json"))
	var config struct {
		Version   int               `json:"version"`
		CommonDir string            `json:"source_common_dir"`
		Mappings  []json.RawMessage `json:"mappings"`
	}
	if err != nil || json.Unmarshal(b, &config) != nil || config.Version != 2 || config.CommonDir != s.CommonDir || config.Mappings == nil || len(config.Mappings) != 0 {
		t.Fatal("not an empty v2 repository-scoped store", string(b), err)
	}
	private := filepath.Join(s.StoreRoot, "private")
	if gitFixture(t, private, "symbolic-ref", "HEAD") != "refs/heads/main\n" || gitFixture(t, private, "rev-parse", "--show-object-format") != "sha1\n" {
		t.Fatal("private Git is not ordinary unborn SHA1 main")
	}
	assertAbsent(t, filepath.Join(private, ".git", "refs", "heads", "main"), filepath.Join(private, ".git", "index"), filepath.Join(private, ".git", "logs"), filepath.Join(s.StoreRoot, "lock"))
	for _, rel := range []string{"private/files", "private/.git/objects/info", "private/.git/objects/pack", "private/.git/refs/heads", "private/.git/refs/tags"} {
		entries, err := os.ReadDir(filepath.Join(s.StoreRoot, rel))
		if err != nil || len(entries) != 0 {
			t.Fatal("initialization imported data, objects, or history", rel, entries, err)
		}
	}
}

func TestBackendInitializeRealEngineRepositoryWideReadOnlyReview(t *testing.T) {
	for _, mode := range []string{"main", "raw linked", "linked source", "missing parents", "existing namespace", "registered"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, mode)
			backendAttachWrite(t, filepath.Join(s.Checkout.Path, "untouched.env"), "PRIVATE-BODY-NEVER-IMPORTED")
			root := filepath.Dir(s.SourceDir)
			before := backendDetailsSnapshot(t, root)
			gitBefore := backendDetailsSnapshot(t, s.CommonDir)
			r := backendInitializeReview(t, b, s)
			want := r.Summary()
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, root)) || len(b.Outcomes()) != 0 {
				t.Fatal("preview wrote repository/store/lifecycle metadata")
			}
			init := want.Initialize
			if init == nil || init.CheckoutDir != s.Checkout.Path || init.DataRoot != svc.engine.DataRoot || init.StoreRoot != filepath.Join(init.DataRoot, s.RepoID) || init.CommonDir != s.CommonDir || init.StateRoot != svc.engine.StateRoot || init.InitLifecycle != (mode != "existing namespace" && mode != "registered") {
				t.Fatalf("incorrect repository-wide review: %+v", init)
			}
			if want.Operation.Source != (worktreebackend.Source{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, Reference: s.SourceReference}) || want.Operation.OperationID != "" || want.Action != "initialize" || want.Path != init.StoreRoot || !strings.HasPrefix(want.SessionKey, "initialize-") || len(want.SessionKey) != len("initialize-")+36 {
				t.Fatal("wrong source/session identity", want)
			}
			if len(init.Parents) == 0 || init.Parents[len(init.Parents)-1] != init.DataRoot || mode == "missing parents" && len(init.Parents) != 3 {
				t.Fatal("missing DataRoot parent disclosure", init.Parents)
			}
			for i := 1; i < len(init.Parents); i++ {
				if filepath.Dir(init.Parents[i]) != init.Parents[i-1] {
					t.Fatal("parents not creation ordered", init.Parents)
				}
			}
			display := r.Summary()
			display.Initialize.Parents[0] = "/changed"
			display.Initialize.StoreRoot = "/changed"
			display.Warnings[0] = "changed"
			clone := worktreebackend.CloneReviewSummary(want)
			clone.Initialize.Parents[0] = "/changed"
			if !reflect.DeepEqual(want, r.Summary()) {
				t.Fatal("review/clone aliases initialization parents or pointer")
			}
			o, err := b.Apply(context.Background(), r)
			backendInitializeIdentity(t, o, want)
			if err != nil || !o.Native || o.Unconfirmed || o.Disposition != "succeeded" || o.ExitCode != 0 || o.InitializeEffects == nil {
				t.Fatal("real initialization failed", o, err)
			}
			e := o.InitializeEffects
			if !e.InitializeAttempted || e.MetadataInitialized != init.InitLifecycle || e.MetadataUnconfirmed || e.DataRoot != init.DataRoot || e.StoreRoot != init.StoreRoot || e.ParentsCreated != len(init.Parents) || e.Parents != "confirmed" || e.Staging != "confirmed" || e.Publication != "confirmed" || e.Durability != "confirmed" || !e.StoreReleaseHealthy || !e.CleanupHealthy || !e.CoordinatorReleaseHealthy {
				t.Fatal("complete initialization evidence lost", e)
			}
			gitAfter := backendDetailsSnapshot(t, s.CommonDir)
			delete(gitBefore, filepath.Join(s.CommonDir, "yggdrasil-worktree-owner.v1.json"))
			delete(gitAfter, filepath.Join(s.CommonDir, "yggdrasil-worktree-owner.v1.json"))
			if !reflect.DeepEqual(gitBefore, gitAfter) {
				t.Fatal("setup changed source Git/index/excludes beyond reviewed owner pin")
			}
			backendInitializeEmptyStore(t, init)
			body, err := os.ReadFile(filepath.Join(s.Checkout.Path, "untouched.env"))
			if err != nil || string(body) != "PRIVATE-BODY-NEVER-IMPORTED" {
				t.Fatal("setup changed source body", err)
			}
			fresh := backendAttachSelection(t, NewBackend(svc.engine, nil), s.SourceDir, s.Checkout.Path)
			if !reflect.DeepEqual(fresh.Checkout.ID, s.Checkout.ID) || fresh.SourceReference != s.SourceReference {
				t.Fatal("setup registered/switched a checkout", fresh)
			}
			for _, checkout := range []string{s.SourceDir, s.Checkout.Path} {
				if _, err := store.ObserveStatus(context.Background(), checkout, svc.engine.DataRoot); err != nil {
					t.Fatal("repo-wide store unavailable from selected/source checkout", err)
				}
			}
			if _, err := b.Apply(context.Background(), r); err == nil || len(b.Outcomes()) != 1 {
				t.Fatal("consumed review admitted twice")
			}
			retained := b.Outcomes()
			copy := worktreebackend.CloneOutcome(retained[0])
			copy.InitializeEffects.Publication = "changed"
			copy.Warnings[0] = "changed"
			o.InitializeEffects.StoreRoot = "/changed"
			if !reflect.DeepEqual(retained, b.Outcomes()) {
				t.Fatal("outcome/clone aliases retained initialization evidence")
			}
		})
	}
}

func TestBackendInitializeNativeFirstImportAndLegacyCompatibility(t *testing.T) {
	b, svc, s := backendInitializeFixture(t, "main")
	r := backendInitializeReview(t, b, s)
	if o, err := b.Apply(context.Background(), r); err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
	m, err := store.New(s.SourceDir, svc.engine.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Status(); err != nil {
		t.Fatal("legacy store status rejected initialized layout", err)
	}
	if history, err := m.History(); err != nil || len(history) != 0 {
		t.Fatal("initialization created history or broke legacy history", history, err)
	}
	backendAttachWrite(t, filepath.Join(s.Checkout.Path, "first.env"), "first native import\n")
	b.engine = &backendTrackService{t: t, engine: svc.engine}
	p, err := b.PrepareTrack(context.Background(), s, "first.env")
	if err != nil || p.Review == nil || p.Review.Summary().Track.PriorCheckpoint != "" || p.Review.Summary().Track.InitLifecycle {
		t.Fatal("first native Track review incompatible with initialized store", p, err)
	}
	if o, err := b.Apply(context.Background(), p.Review); err != nil || o.Disposition != "succeeded" {
		t.Fatal("native first import failed", o, err)
	}
	backendAttachWrite(t, filepath.Join(s.SourceDir, "legacy.env"), "legacy import\n")
	if err := m.Track("legacy.env"); err != nil {
		t.Fatal("legacy Track rejected initialized store", err)
	}
}

func TestBackendInitializeNoBodyAcquisition(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-denying fixture requires non-root")
	}
	b, _, s := backendInitializeFixture(t, "raw linked")
	name := filepath.Join(s.Checkout.Path, "unreadable.env")
	backendAttachWrite(t, name, "private body must never be acquired")
	if err := os.Chmod(name, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(name, 0600) })
	r := backendInitializeReview(t, b, s)
	if o, err := b.Apply(context.Background(), r); err != nil || o.Disposition != "succeeded" {
		t.Fatal("metadata-only initialization tried to acquire source body", o, err)
	}
}

func TestBackendInitializeRefusesEveryExistingHashedRoot(t *testing.T) {
	for _, kind := range []string{"valid", "empty", "partial", "file", "symlink", "dangling"} {
		t.Run(kind, func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, "raw linked")
			m, err := store.New(s.SourceDir, svc.engine.DataRoot)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(svc.engine.DataRoot, 0700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "valid":
				if err := m.Init(); err != nil {
					t.Fatal(err)
				}
			case "empty":
				if err := os.Mkdir(m.Root(), 0700); err != nil {
					t.Fatal(err)
				}
			case "partial":
				backendAttachWrite(t, filepath.Join(m.Root(), "config.json"), "partial private sentinel")
			case "file":
				backendAttachWrite(t, m.Root(), "private file sentinel")
			case "symlink", "dangling":
				target := filepath.Join(filepath.Dir(s.SourceDir), "foreign")
				if kind == "symlink" {
					backendAttachWrite(t, filepath.Join(target, "untouched"), "foreign private sentinel")
				}
				if err := os.Symlink(target, m.Root()); err != nil {
					t.Fatal(err)
				}
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			if p, err := b.PrepareInitialize(context.Background(), s); err == nil || p.Review != nil || len(b.Outcomes()) != 0 {
				t.Fatal("existing hashroot adopted/repaired", p, err)
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("refused preview changed existing store")
			}
			assertAbsent(t, svc.engine.StateRoot)
		})
	}
}

func TestBackendInitializeSharedMissingAncestorPolicy(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, "raw linked")
			shared := filepath.Join(filepath.Dir(s.SourceDir), "shared")
			svc.engine.DataRoot, svc.engine.StateRoot = filepath.Join(shared, "data"), filepath.Join(shared, "state")
			if existing {
				if err := os.Mkdir(shared, 0700); err != nil {
					t.Fatal(err)
				}
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			p, err := b.PrepareInitialize(context.Background(), s)
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("parent policy preview wrote files")
			}
			if !existing {
				if err == nil || p.Review != nil || len(b.Outcomes()) != 0 {
					t.Fatal("shared missing lifecycle/store ancestor admitted", p, err)
				}
				assertAbsent(t, shared)
				return
			}
			if err != nil || p.Review == nil {
				t.Fatal("existing shared ancestor rejected", p, err)
			}
			if o, err := b.Apply(context.Background(), p.Review); err != nil || o.Disposition != "succeeded" {
				t.Fatal(o, err)
			}
		})
	}
}

func TestBackendInitializeSelectionAndFrozenScopeRefusals(t *testing.T) {
	for _, mode := range []string{"source ref", "common", "target ref", "ID", "managed preview", "winner", "parent", "namespace", "source physical", "target physical", "data root", "state root", "managed apply"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, "missing parents")
			switch mode {
			case "source ref":
				s.SourceReference = "replaced"
			case "common":
				s.CommonDir += "-replaced"
			case "target ref":
				s.Checkout.Reference = "replaced"
			case "ID":
				id := "not-registered"
				s.Checkout.ID = &id
			case "managed preview":
				backendAttachWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "managed marker")
			}
			if mode == "source ref" || mode == "common" || mode == "target ref" || mode == "ID" || mode == "managed preview" {
				before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
				if p, err := b.PrepareInitialize(context.Background(), s); err == nil || p.Review != nil {
					t.Fatal("invalid selection/managed setup admitted", p, err)
				}
				if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
					t.Fatal("refusal wrote files")
				}
				return
			}
			r := backendInitializeReview(t, b, s)
			switch mode {
			case "winner":
				backendAttachWrite(t, filepath.Join(r.Summary().Path, "winner"), "not ours to replace")
			case "parent":
				if err := os.Mkdir(r.Summary().Initialize.Parents[0], 0700); err != nil {
					t.Fatal(err)
				}
			case "namespace":
				o, err := worktree.AcquireOwner(context.Background(), svc.engine, s.SourceDir, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			case "source physical", "target physical":
				name := s.SourceDir
				if mode == "target physical" {
					name = s.Checkout.Path
				}
				if err := os.Rename(name, name+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
			case "data root":
				svc.engine.DataRoot += "-other"
			case "state root":
				svc.engine.StateRoot += "-other"
			case "managed apply":
				backendAttachWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "managed marker")
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			o, err := b.Apply(context.Background(), r)
			backendInitializeIdentity(t, o, r.Summary())
			if err == nil || !o.Native || o.Disposition != "refused" || o.InitializeEffects == nil || o.InitializeEffects.InitializeAttempted || o.InitializeEffects.MetadataInitialized || o.InitializeEffects.MetadataUnconfirmed {
				t.Fatal("stale scope escaped typed no-initialization refusal", o, err)
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("stale setup changed winner/source/parents/metadata")
			}
		})
	}
}

func TestBackendInitializePreservesUnrelatedIndexWorkInProgress(t *testing.T) {
	b, svc, s := backendInitializeFixture(t, "raw linked")
	r := backendInitializeReview(t, b, s)
	backendAttachWrite(t, filepath.Join(s.Checkout.Path, "new-indexed"), "public fixture")
	gitFixture(t, s.Checkout.Path, "add", "new-indexed")
	before := backendDetailsSnapshot(t, s.CommonDir)
	o, err := b.Apply(context.Background(), r)
	if err != nil || o.Disposition != "succeeded" {
		t.Fatal("metadata-only setup unnecessarily depends on unrelated index bytes", o, err)
	}
	after := backendDetailsSnapshot(t, s.CommonDir)
	delete(before, filepath.Join(s.CommonDir, "yggdrasil-worktree-owner.v1.json"))
	delete(after, filepath.Join(s.CommonDir, "yggdrasil-worktree-owner.v1.json"))
	if !reflect.DeepEqual(before, after) {
		t.Fatal("setup changed source index work in progress")
	}
	backendInitializeEmptyStore(t, r.Summary().Initialize)
	if _, err := worktree.ObserveNamespace(context.Background(), svc.engine, s.SourceDir); err != nil {
		t.Fatal("reviewed namespace absent after initialization", err)
	}
}

func backendInitializeSuccess(p worktree.PrivateInitializeSummary) worktree.PrivateInitializeResult {
	return worktree.PrivateInitializeResult{Selection: p.Selection, DataRoot: p.DataRoot, StoreRoot: p.StoreRoot, Disposition: "succeeded", MetadataInitialized: p.InitLifecycle, InitializeAttempted: true, InitializeOutcome: "succeeded", Effects: worktree.PrivateInitializeEffects{Parents: "confirmed", Staging: "confirmed", Publication: "confirmed", Durability: "confirmed"}, ParentsCreated: len(p.Parents), StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true}
}

func backendInitializeNoAttempt(p worktree.PrivateInitializeSummary) worktree.PrivateInitializeResult {
	return worktree.PrivateInitializeResult{Selection: p.Selection, DataRoot: p.DataRoot, StoreRoot: p.StoreRoot, Disposition: "refused", InitializeOutcome: "not_attempted", Effects: worktree.PrivateInitializeEffects{Parents: "not_attempted", Staging: "not_attempted", Publication: "not_attempted", Durability: "not_attempted"}, StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true, ErrorCode: "private_initialize_blocked"}
}

func TestInitializeEndStrictEnvelopeAndSuccessProof(t *testing.T) {
	p := worktree.PrivateInitializeSummary{Selection: worktree.DetailsSelection{SourceDir: "/source", Path: "/selected"}, DataRoot: "/data/root", StoreRoot: "/data/root/repo", Parents: []string{"/data", "/data/root"}, InitLifecycle: true}
	good := backendInitializeSuccess(p)
	if !validInitializeEnd(p, good, nil) {
		t.Fatal("valid complete success rejected")
	}
	for name, corrupt := range map[string]func(*worktree.PrivateInitializeResult){
		"selection":           func(r *worktree.PrivateInitializeResult) { r.Selection.Path = "/other" },
		"data root":           func(r *worktree.PrivateInitializeResult) { r.DataRoot += "-other" },
		"store root":          func(r *worktree.PrivateInitializeResult) { r.StoreRoot += "-other" },
		"negative parents":    func(r *worktree.PrivateInitializeResult) { r.ParentsCreated = -1 },
		"excess parents":      func(r *worktree.PrivateInitializeResult) { r.ParentsCreated++ },
		"missing metadata":    func(r *worktree.PrivateInitializeResult) { r.MetadataInitialized = false },
		"uncertain metadata":  func(r *worktree.PrivateInitializeResult) { r.MetadataUnconfirmed = true },
		"no attempt":          func(r *worktree.PrivateInitializeResult) { r.InitializeAttempted = false },
		"wrong store outcome": func(r *worktree.PrivateInitializeResult) { r.InitializeOutcome = "partial"; r.ParentsCreated = 0 },
		"store release":       func(r *worktree.PrivateInitializeResult) { r.StoreReleaseHealthy = false },
		"cleanup":             func(r *worktree.PrivateInitializeResult) { r.CleanupHealthy = false },
		"coordinator release": func(r *worktree.PrivateInitializeResult) { r.ReleaseHealthy = false },
		"error code":          func(r *worktree.PrivateInitializeResult) { r.ErrorCode = "private_initialize_blocked" },
	} {
		t.Run(name, func(t *testing.T) {
			r := good
			corrupt(&r)
			if validInitializeEnd(p, r, nil) {
				t.Fatal("contradictory success accepted", r)
			}
		})
	}
	if validInitializeEnd(p, good, errors.New("error despite success")) {
		t.Fatal("success with error accepted")
	}
	withoutInit := p
	withoutInit.InitLifecycle = false
	if validInitializeEnd(withoutInit, good, nil) {
		t.Fatal("unreviewed metadata initialization accepted")
	}
}

func TestInitializeEndNoAttemptOrderingAndUnknownFacts(t *testing.T) {
	p := worktree.PrivateInitializeSummary{DataRoot: "/data/root", StoreRoot: "/data/root/repo", Parents: []string{"/data", "/data/root"}, InitLifecycle: true}
	blocked := errors.New("private failure")
	base := backendInitializeNoAttempt(p)
	if !validInitializeEnd(p, base, blocked) || validInitializeEnd(p, base, nil) {
		t.Fatal("healthy explicit not-attempted evidence mishandled")
	}
	for name, corrupt := range map[string]func(*worktree.PrivateInitializeResult){
		"zero effects":        func(r *worktree.PrivateInitializeResult) { r.Effects = worktree.PrivateInitializeEffects{} },
		"zero store health":   func(r *worktree.PrivateInitializeResult) { r.StoreReleaseHealthy = false },
		"zero cleanup health": func(r *worktree.PrivateInitializeResult) { r.CleanupHealthy = false },
		"parents created":     func(r *worktree.PrivateInitializeResult) { r.ParentsCreated = 1 },
		"metadata on refusal": func(r *worktree.PrivateInitializeResult) { r.MetadataInitialized = true },
		"raw error code":      func(r *worktree.PrivateInitializeResult) { r.ErrorCode = "PRIVATE-ERROR" },
	} {
		t.Run(name, func(t *testing.T) {
			r := base
			corrupt(&r)
			if validInitializeEnd(p, r, blocked) {
				t.Fatal("invalid no-attempt proof accepted", r)
			}
		})
	}
	metadataOnly := base
	metadataOnly.Disposition, metadataOnly.MetadataInitialized = "partial", true
	if !validInitializeEnd(p, metadataOnly, blocked) {
		t.Fatal("confirmed metadata-only partial discarded")
	}
	for _, disposition := range []string{"succeeded", "unknown"} {
		for name, corrupt := range map[string]func(*worktree.PrivateInitializeResult){
			"missing metadata before attempt":   func(r *worktree.PrivateInitializeResult) { r.MetadataInitialized = false },
			"uncertain metadata before attempt": func(r *worktree.PrivateInitializeResult) { r.MetadataInitialized, r.MetadataUnconfirmed = false, true },
			"parents not attempted with count":  func(r *worktree.PrivateInitializeResult) { r.Effects.Parents = "not_attempted" },
			"staging before parents":            func(r *worktree.PrivateInitializeResult) { r.Effects.Parents = "unconfirmed" },
			"staging before all parents":        func(r *worktree.PrivateInitializeResult) { r.ParentsCreated-- },
			"publication before staging":        func(r *worktree.PrivateInitializeResult) { r.Effects.Staging = "unconfirmed" },
			"durability before publication":     func(r *worktree.PrivateInitializeResult) { r.Effects.Publication = "not_published" },
			"invalid phase value":               func(r *worktree.PrivateInitializeResult) { r.Effects.Durability = "complete" },
		} {
			t.Run(disposition+"/"+name, func(t *testing.T) {
				r := backendInitializeSuccess(p)
				r.Disposition = disposition
				var err error
				if disposition == "unknown" {
					r.ErrorCode, r.InitializeOutcome = "private_initialize_blocked", "unknown"
					err = blocked
				}
				corrupt(&r)
				if validInitializeEnd(p, r, err) {
					t.Fatal("overall envelope hid contradictory subphase proof", r)
				}
			})
		}
	}
	unknown := backendInitializeSuccess(p)
	unknown.Disposition, unknown.ErrorCode, unknown.ReleaseHealthy = "unknown", "private_initialize_blocked", false
	if !validInitializeEnd(p, unknown, blocked) {
		t.Fatal("coordinator uncertainty discarded completed store proof")
	}
	unknown.InitializeOutcome, unknown.Effects.Durability = "unknown", "unconfirmed"
	if !validInitializeEnd(p, unknown, blocked) {
		t.Fatal("published but not durably confirmed root discarded")
	}
	// A definitive failed no-replace publication is not an uncertain published
	// root. Staging was prepared, but no root belongs to this operation.
	notPublished := backendInitializeSuccess(p)
	notPublished.Disposition, notPublished.ErrorCode = "partial", "private_initialize_blocked"
	notPublished.InitializeOutcome, notPublished.Effects.Publication, notPublished.Effects.Durability = "partial", "not_published", "not_attempted"
	if !validInitializeEnd(p, notPublished, blocked) {
		t.Fatal("definitive nonpublication with confirmed parent effects rejected")
	}
	notPublished.ParentsCreated, notPublished.Effects.Parents, notPublished.InitializeOutcome = 0, "not_attempted", "failed"
	if validInitializeEnd(p, notPublished, blocked) {
		t.Fatal("staging without confirmed parents accepted")
	}
	noParents := p
	noParents.Parents, noParents.InitLifecycle = nil, false
	failedPublication := backendInitializeSuccess(noParents)
	failedPublication.Disposition, failedPublication.ErrorCode, failedPublication.InitializeOutcome = "refused", "private_initialize_blocked", "failed"
	failedPublication.Effects.Publication, failedPublication.Effects.Durability = "not_published", "not_attempted"
	if !validInitializeEnd(noParents, failedPublication, blocked) {
		t.Fatal("definitive no-parent/no-root publication failure rejected")
	}
}

func TestInitializeEndStoreSuccessRemainsStrictWhenCoordinatorUnknown(t *testing.T) {
	p := worktree.PrivateInitializeSummary{DataRoot: "/data", StoreRoot: "/data/repo", Parents: []string{"/data"}, InitLifecycle: true}
	blocked := errors.New("coordinator release blocked")
	for name, corrupt := range map[string]func(*worktree.PrivateInitializeResult){
		"incomplete parents":      func(r *worktree.PrivateInitializeResult) { r.ParentsCreated = 0 },
		"unconfirmed parents":     func(r *worktree.PrivateInitializeResult) { r.Effects.Parents = "unconfirmed" },
		"unconfirmed staging":     func(r *worktree.PrivateInitializeResult) { r.Effects.Staging = "unconfirmed" },
		"unconfirmed publication": func(r *worktree.PrivateInitializeResult) { r.Effects.Publication = "unconfirmed" },
		"unconfirmed durability":  func(r *worktree.PrivateInitializeResult) { r.Effects.Durability = "unconfirmed" },
		"store release unhealthy": func(r *worktree.PrivateInitializeResult) { r.StoreReleaseHealthy = false },
		"cleanup unhealthy":       func(r *worktree.PrivateInitializeResult) { r.CleanupHealthy = false },
	} {
		t.Run(name, func(t *testing.T) {
			r := backendInitializeSuccess(p)
			r.Disposition, r.ErrorCode, r.ReleaseHealthy = "unknown", "private_initialize_blocked", false
			corrupt(&r)
			if validInitializeEnd(p, r, blocked) {
				t.Fatal("coordinator uncertainty excused contradictory succeeded store proof", r)
			}
		})
	}
}

func TestInitializeEndUnconfirmedStagingRequiresOverallUnknown(t *testing.T) {
	for _, parents := range []int{0, 1} {
		p := worktree.PrivateInitializeSummary{DataRoot: "/data", StoreRoot: "/data/repo"}
		if parents != 0 {
			p.Parents = []string{"/data"}
		}
		r := backendInitializeNoAttempt(p)
		r.InitializeAttempted, r.ParentsCreated = true, parents
		r.Effects.Parents, r.Effects.Staging = "confirmed", "unconfirmed"
		r.InitializeOutcome, r.Disposition = "failed", "refused"
		if parents != 0 {
			r.InitializeOutcome, r.Disposition = "partial", "partial"
		}
		blocked := errors.New("blocked")
		if validInitializeEnd(p, r, blocked) {
			t.Fatal("unconfirmed staging accepted in a confirmed envelope", r)
		}
		r.Disposition = "unknown"
		if !validInitializeEnd(p, r, blocked) {
			t.Fatal("valid scratch failure/parent partial evidence was lost under overall unknown", r)
		}
	}
}

func TestBackendInitializeContradictoryStagingRetainedAsNonNativeUnknown(t *testing.T) {
	for _, disposition := range []string{"refused", "partial"} {
		t.Run(disposition, func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, "raw linked")
			owner, err := worktree.AcquireOwner(context.Background(), svc.engine, s.SourceDir, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
			if disposition == "refused" {
				if err := os.MkdirAll(svc.engine.DataRoot, 0700); err != nil {
					t.Fatal(err)
				}
			}
			svc.apply = func(_ context.Context, p *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error) {
				n := p.Summary()
				r := backendInitializeNoAttempt(n)
				r.Disposition, r.InitializeAttempted, r.InitializeOutcome = disposition, true, "failed"
				r.Effects.Parents, r.Effects.Staging = "confirmed", "unconfirmed"
				if disposition == "partial" {
					r.ParentsCreated, r.InitializeOutcome = len(n.Parents), "partial"
				}
				return r, errors.New("PRIVATE-ERROR")
			}
			review := backendInitializeReview(t, b, s)
			outcome, err := b.Apply(context.Background(), review)
			if err == nil || outcome.Native || outcome.Disposition != "unknown" || !outcome.Unconfirmed || outcome.InitializeEffects != nil {
				t.Fatal("contradictory typed staging escaped into retained effects", outcome, err)
			}
			if len(b.Outcomes()) != 1 || !reflect.DeepEqual(outcome, b.Outcomes()[0]) {
				t.Fatal("conservative unknown was not retained")
			}
		})
	}
}

func TestBackendInitializeOptionalCapabilityAuthorityAndCopiedReview(t *testing.T) {
	b, svc, s := backendInitializeFixture(t, "raw linked")
	r := backendInitializeReview(t, b, s)
	var typedNil *initializeReview
	for _, review := range []worktreebackend.Review{nil, typedNil, displayReview{}} {
		if _, err := b.Apply(context.Background(), review); err == nil {
			t.Fatal("foreign/typed nil review accepted")
		}
	}
	if _, err := NewBackend(svc.engine, nil).Apply(context.Background(), r); err == nil {
		t.Fatal("foreign backend accepted review")
	}
	for _, engine := range []Handler{nil, handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Error("missing Initialize capability fell back to Handler")
		return worktree.Response{}
	})} {
		if p, err := NewBackend(engine, b.normalize).PrepareInitialize(context.Background(), s); err == nil || p.Review != nil {
			t.Fatal("unavailable capability admitted setup", p, err)
		}
	}
	copy := *r.(*initializeReview)
	if o, err := b.Apply(context.Background(), r); err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
	if o, err := b.Apply(context.Background(), &copy); err == nil || o.Disposition == "succeeded" || o.InitializeEffects != nil && o.InitializeEffects.InitializeAttempted {
		t.Fatal("copied root review replayed native authority", o, err)
	}
}

func TestBackendInitializePrepareCancellationAndPrivateErrors(t *testing.T) {
	for _, mode := range []string{"before", "after real prepare", "private error", "panic", "nil plan"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, "raw linked")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "before" {
				cancel()
			}
			calls := 0
			svc.prepare = func(native context.Context, selected worktree.DetailsSelection) (*worktree.PrivateInitializePlan, error) {
				calls++
				switch mode {
				case "private error":
					return nil, errors.New("PRIVATE-OS-ERROR-/operator/store")
				case "panic":
					panic("PRIVATE-OS-ERROR-/operator/store")
				case "nil plan":
					return nil, nil
				}
				p, err := svc.engine.PreparePrivateStoreInitialize(native, selected)
				cancel()
				return p, err
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			p, err := b.PrepareInitialize(ctx, s)
			if err == nil || p.Review != nil || p.Outcome != nil || len(b.Outcomes()) != 0 || strings.Contains(err.Error(), "PRIVATE-OS-ERROR") {
				t.Fatal("failed preview published or leaked", p, err)
			}
			if (mode == "before" || mode == "after real prepare") && !errors.Is(err, context.Canceled) {
				t.Fatal("known context error lost", err)
			}
			if mode == "before" && calls != 0 {
				t.Fatal("cancelled preview dispatched")
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("failed preview wrote files")
			}
		})
	}
}

func TestBackendInitializeApplyEvidenceCancellationAndPanicRetention(t *testing.T) {
	for _, mode := range []string{"real success after cancel", "coordinator unknown", "durability unknown", "metadata partial", "bad result", "raw error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s := backendInitializeFixture(t, "raw linked")
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), struct{}{}, "caller-marker"))
			defer cancel()
			svc.apply = func(native context.Context, plan *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error) {
				if native.Value(struct{}{}) != "caller-marker" {
					t.Error("lost caller context")
				}
				if mode == "real success after cancel" {
					r, err := svc.engine.ApplyPrivateStoreInitialize(native, plan)
					cancel()
					return r, err
				}
				if mode == "panic" {
					panic("PRIVATE-OS-ERROR-/operator/store\x1b[31m")
				}
				if mode == "raw error" {
					return worktree.PrivateInitializeResult{}, errors.New("PRIVATE-OS-ERROR-/operator/store")
				}
				r := backendInitializeSuccess(plan.Summary())
				if mode == "bad result" {
					r.Effects.Durability = "not_attempted"
					return r, nil
				}
				if mode == "metadata partial" {
					r = backendInitializeNoAttempt(plan.Summary())
					r.Disposition, r.MetadataInitialized = "partial", true
				} else {
					r.Disposition, r.ReleaseHealthy = "unknown", false
					if mode == "durability unknown" {
						r.InitializeOutcome, r.Effects.Durability = "unknown", "unconfirmed"
					}
					cancel()
				}
				r.ErrorCode = "private_initialize_blocked"
				return r, errors.New("PRIVATE-OS-ERROR-/operator/store")
			}
			r := backendInitializeReview(t, b, s)
			o, err := b.Apply(ctx, r)
			backendInitializeIdentity(t, o, r.Summary())
			bad := mode == "bad result" || mode == "raw error" || mode == "panic"
			if bad {
				if err == nil || o.Native || !o.Unconfirmed || o.Disposition != "unknown" || o.InitializeEffects != nil || o.ExitCode == 0 {
					t.Fatal("malformed/panic reply fabricated native facts", o, err)
				}
			} else if !o.Native || o.InitializeEffects == nil || (o.ExitCode == 0) != (mode == "real success after cancel") {
				t.Fatal("validated initialization facts discarded", o, err)
			}
			if strings.Contains(mode, "unknown") && (!o.Unconfirmed || o.InitializeEffects.Publication != "confirmed" || o.Disposition == "succeeded") {
				t.Fatal("unknown erased published root or became success", o)
			}
			encoded, _ := json.Marshal(b.Outcomes())
			if strings.Contains(string(encoded), "PRIVATE-OS-ERROR") || strings.Contains(fmt.Sprint(err), "PRIVATE-OS-ERROR") || len(b.Outcomes()) != 1 || !reflect.DeepEqual(b.Outcomes()[0], o) {
				t.Fatal("raw error leaked or admitted evidence lost", o, err)
			}
			// Resume on the same root after a panic/unknown. Preparation is fresh,
			// and later success cannot erase the earlier sticky outcome.
			b.engine = svc.engine
			b.normalize = NewBackend(svc.engine, nil).normalize
			next := createReview(t, b, r.Summary().Operation.Source, "initialize-next")
			if later, err := b.Apply(context.Background(), next); err != nil || later.Disposition != "succeeded" || len(b.Outcomes()) != 2 || !reflect.DeepEqual(b.Outcomes()[0], o) {
				t.Fatal("next capacity not restored or earlier outcome erased", later, err)
			}
		})
	}
}

func TestBackendInitializeSharedSessionBusyCapacityAndNoStartup(t *testing.T) {
	b, svc, s := backendInitializeFixture(t, "raw linked")
	if len(b.Outcomes()) != 0 {
		t.Fatal("backend startup initialized private storage")
	}
	assertAbsent(t, svc.engine.DataRoot, svc.engine.StateRoot)
	r := backendInitializeReview(t, b, s)
	spare := backendInitializeReview(t, b, s)
	b.engine = svc.engine
	b.normalize = NewBackend(svc.engine, nil).normalize
	created, err := b.Apply(context.Background(), createReview(t, b, r.Summary().Operation.Source, "initialize-removable"))
	if err != nil || created.Receipt == nil {
		t.Fatal(created, err)
	}
	removeSelection := backendAttachSelection(t, b, s.SourceDir, created.Receipt.Path)
	remove, err := b.PrepareRemove(context.Background(), removeSelection, worktreebackend.RemoveOptions{Quiescent: true})
	if err != nil || remove.Review == nil {
		t.Fatal("remove busy-test fixture", remove, err)
	}
	create := createReview(t, b, r.Summary().Operation.Source, "initialize-busy-create")
	// All capabilities belong to this backend. Prepare Attach/Track after adding
	// fixture configuration; the earlier Initialize plan is now intentionally
	// stale, but its injected service never executes it. Busy/capacity rejection
	// must happen before any native plan, stale or fresh, can be dispatched.
	m, err := store.New(s.SourceDir, svc.engine.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	backendAttachWrite(t, filepath.Join(s.SourceDir, "old.env"), "fixture old mapping")
	if err := m.Track("old.env"); err != nil {
		t.Fatal(err)
	}
	attach := backendAttachReview(t, b, s)
	backendAttachWrite(t, filepath.Join(s.Checkout.Path, "new.env"), "fixture new import")
	track, err := b.PrepareTrack(context.Background(), s, "new.env")
	if err != nil || track.Review == nil {
		t.Fatal("Track busy-test fixture", track, err)
	}
	b.engine = svc
	entered, release := make(chan struct{}), make(chan struct{})
	svc.apply = func(_ context.Context, p *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error) {
		close(entered)
		<-release
		return backendInitializeSuccess(p.Summary()), nil
	}
	session := worktreebackend.NewSession(context.Background(), b)
	released := false
	t.Cleanup(func() {
		if !released {
			close(release)
		}
		session.Cancel()
		session.Wait()
	})
	if err := session.Admit(r, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Session did not dispatch initialization")
	}
	for _, review := range []worktreebackend.Review{spare, create, remove.Review, attach, track.Review} {
		if err := session.Admit(review, nil); !errors.Is(err, worktreebackend.ErrSessionBusy) {
			t.Fatal("Session busy ownership not shared", err)
		}
		if _, err := b.Apply(context.Background(), review); err == nil {
			t.Fatal("root admitted concurrent lifecycle effect")
		}
	}
	if p, err := b.PrepareInitialize(context.Background(), s); err == nil || p.Review != nil {
		t.Fatal("busy root prepared initialization")
	}
	close(release)
	released = true
	session.Wait()
	if err := session.Admit(r, nil); !errors.Is(err, worktreebackend.ErrReviewConsumed) {
		t.Fatal("Session replayed initialize UUID", err)
	}
	copy := session.Outcomes()
	if len(copy) != 1 {
		t.Fatal("Session lost Initialize outcome")
	}
	copy[0].InitializeEffects.Durability = "changed"
	if session.Outcomes()[0].InitializeEffects.Durability != "confirmed" || b.Outcomes()[1].InitializeEffects.Durability != "confirmed" {
		t.Fatal("Session aliases InitializeEffects")
	}
	b.mu.Lock()
	for len(b.outcomes) < worktreebackend.MaxSessionOutcomes {
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(b.outcomes[0]))
	}
	b.mu.Unlock()
	for _, review := range []worktreebackend.Review{spare, create, remove.Review, attach, track.Review} {
		if _, err := b.Apply(context.Background(), review); err == nil {
			t.Fatal("Initialize outcomes did not share root lifecycle capacity")
		}
	}
	if p, err := b.PrepareInitialize(context.Background(), s); err == nil || p.Review != nil || len(b.Outcomes()) != worktreebackend.MaxSessionOutcomes {
		t.Fatal("full root admitted initialization or exceeded reporting bound")
	}
}

func TestBackendInitializeExistingSessionCapacityAndParentPredicate(t *testing.T) {
	b, svc, s := backendInitializeFixture(t, "raw linked")
	calls := 0
	svc.apply = func(_ context.Context, p *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error) {
		calls++
		return backendInitializeSuccess(p.Summary()), nil
	}
	session := worktreebackend.NewSession(context.Background(), b)
	t.Cleanup(func() { session.Cancel(); session.Wait() })
	spare := backendInitializeReview(t, b, s)
	for i := 0; i < worktreebackend.MaxSessionOutcomes; i++ {
		r := backendInitializeReview(t, b, s)
		if r.Summary().SessionKey == spare.Summary().SessionKey {
			t.Fatal("fresh review reused Initialize UUID")
		}
		if err := session.Admit(r, nil); err != nil {
			t.Fatalf("Initialize %d collided on empty durable ID or exhausted early: %v", i, err)
		}
		session.Wait()
	}
	if err := session.Admit(spare, nil); !errors.Is(err, worktreebackend.ErrSessionCapacity) || calls != worktreebackend.MaxSessionOutcomes || len(session.Outcomes()) != calls || len(b.Outcomes()) != calls {
		t.Fatal("existing Session did not bound Initialize outcomes", calls, err)
	}
	for _, test := range []struct {
		child, parent string
		want          bool
	}{{"/data/nested/root", "/data", true}, {"/data", "/data", true}, {"/database/root", "/data", false}, {"/data", "/data/nested", false}} {
		if got := withinRoot(test.child, test.parent); got != test.want {
			t.Fatal("parent-scope predicate", test, got)
		}
	}
}
