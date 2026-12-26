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

const backendTrackBody = "APPROVED-PRIVATE-TRACK-BODY\n"
const backendTrackPath = `local/literal [*] "settings".env`

// Plans always come from Engine. Faults are injected only at the exported
// service boundary, never into private core/store authority.
type backendTrackService struct {
	t       *testing.T
	engine  worktree.Engine
	prepare func(context.Context, worktree.DetailsSelection, string) (*worktree.CheckoutTrackPlan, error)
	apply   func(context.Context, *worktree.CheckoutTrackPlan) (worktree.CheckoutTrackResult, error)
}

func (s *backendTrackService) Handle(context.Context, worktree.Request) worktree.Response {
	s.t.Error("Track used generalized Handler fallback")
	return worktree.Response{}
}

func (s *backendTrackService) PrepareCheckoutTrack(ctx context.Context, selection worktree.DetailsSelection, path string) (*worktree.CheckoutTrackPlan, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > readBudget {
		s.t.Error("Track preview lost bounded deadline")
	}
	if s.prepare != nil {
		return s.prepare(ctx, selection, path)
	}
	return s.engine.PrepareCheckoutTrack(ctx, selection, path)
}

func (s *backendTrackService) ApplyCheckoutTrack(ctx context.Context, p *worktree.CheckoutTrackPlan) (worktree.CheckoutTrackResult, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 120*time.Second {
		s.t.Error("Track apply lost bounded deadline")
	}
	if s.apply != nil {
		return s.apply(ctx, p)
	}
	return s.engine.ApplyCheckoutTrack(ctx, p)
}

func backendTrackFixture(t *testing.T, mode string) (*Backend, *backendTrackService, worktreebackend.Selection, *store.Manager) {
	t.Helper()
	b, e, source := lifecycleFixture(t)
	target := filepath.Join(filepath.Dir(source.SourceDir), "linked")
	if mode == "main" {
		target = source.SourceDir
	}
	if mode == "registered" {
		o, err := b.Apply(context.Background(), createReview(t, b, source, "track-registered"))
		if err != nil || o.Receipt == nil {
			t.Fatal(o, err)
		}
		target = o.Receipt.Path
		// Start a new root UI session; the durable create record remains on disk.
		b = NewBackend(e, nil)
	}
	m, err := store.New(source.SourceDir, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	backendAttachWrite(t, filepath.Join(source.SourceDir, "old.env"), "OTHER-COMMITTED\n")
	if err := m.Track("old.env"); err != nil {
		t.Fatal(err)
	}
	backendAttachWrite(t, filepath.Join(m.Root(), "private", "files", "old.env"), "OTHER-UNSNAPSHOTTED\n")
	backendAttachWrite(t, filepath.Join(target, backendTrackPath), backendTrackBody)
	if target != source.SourceDir {
		backendAttachWrite(t, filepath.Join(source.SourceDir, backendTrackPath), "WRONG-SOURCE-CHECKOUT\n")
	}
	selection := backendAttachSelection(t, b, source.SourceDir, target)
	svc := &backendTrackService{t: t, engine: e}
	b.engine = svc
	b.normalize = func(context.Context, string) (string, error) {
		t.Error("Track used raw source normalization")
		return "", errors.New("unexpected normalization")
	}
	return b, svc, selection, m
}

func backendTrackReview(t *testing.T, b *Backend, s worktreebackend.Selection) worktreebackend.Review {
	t.Helper()
	p, err := b.PrepareTrack(context.Background(), s, backendTrackPath)
	if err != nil || p.Review == nil || p.Outcome != nil {
		t.Fatalf("PrepareTrack: %+v %v", p, err)
	}
	return p.Review
}

func backendTrackIdentity(t *testing.T, out worktreebackend.Outcome, summary worktreebackend.ReviewSummary) {
	t.Helper()
	if !out.SessionLocal || out.SessionKey != summary.SessionKey || out.Operation != summary.Operation || out.Operation.OperationID != "" || out.Receipt != nil || out.TargetPath != summary.Path || out.Action != "track" {
		t.Fatal("lost Track session identity or invented durable operation", out)
	}
}

func TestBackendTrackRealEnginePreviewAndImportOnlyCheckpoint(t *testing.T) {
	for _, mode := range []string{"main", "raw linked", "registered"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, m := backendTrackFixture(t, mode)
			private := filepath.Join(m.Root(), "private")
			prior := strings.TrimSpace(gitFixture(t, private, "rev-parse", "HEAD"))
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			r := backendTrackReview(t, b, s)
			want := r.Summary()
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) || len(b.Outcomes()) != 0 {
				t.Fatal("preview changed body/config/history/metadata or admitted an outcome")
			}
			track := want.Track
			if track == nil || track.CheckoutDir != s.Checkout.Path || track.RelativePath != backendTrackPath || track.SizeBytes != int64(len(backendTrackBody)) || track.PriorCheckpoint != prior || !importBackupRef(track.BackupRef) || !reflect.DeepEqual(track.CentralParents, []string{"local"}) || !track.ExcludeChanged || track.ExcludeScope != "common" || track.StateRoot != svc.engine.StateRoot || track.InitLifecycle != (mode != "registered") {
				t.Fatalf("incomplete/miscorrelated content-free summary: %+v", track)
			}
			if want.Action != "track" || want.Path != filepath.Join(s.Checkout.Path, backendTrackPath) || !strings.HasPrefix(want.SessionKey, "track-") || len(want.SessionKey) != len("track-")+36 || want.Operation.OperationID != "" || want.Operation.Source != (worktreebackend.Source{SourceDir: s.SourceDir, CommonDir: s.CommonDir, RepoID: s.RepoID, Reference: s.SourceReference}) {
				t.Fatal("review confused source/target or durable/session identity", want)
			}
			if mode == "registered" && (s.Checkout.ID == nil || want.CheckoutID != *s.Checkout.ID) || mode != "registered" && s.Checkout.ID != nil {
				t.Fatal("unexpected optional registration identity", s.Checkout)
			}
			display := r.Summary()
			display.Track.CentralParents[0] = "changed"
			display.Track.BackupRef = "changed"
			display.Warnings[0] = "changed"
			clone := worktreebackend.CloneReviewSummary(want)
			clone.Track.CentralParents[0] = "changed"
			clone.Track.StateRoot = "/changed"
			if !reflect.DeepEqual(want, r.Summary()) {
				t.Fatal("review/CloneReviewSummary aliases Track arrays or pointers")
			}
			encoded, _ := json.Marshal(want)
			if strings.Contains(string(encoded), "APPROVED-PRIVATE-TRACK-BODY") || strings.Contains(string(encoded), "OTHER-UNSNAPSHOTTED") {
				t.Fatal("preview exposed private contents")
			}
			o, err := b.Apply(context.Background(), r)
			backendTrackIdentity(t, o, want)
			if err != nil || !o.Native || o.Unconfirmed || o.Disposition != "succeeded" || o.ExitCode != 0 || o.TrackEffects == nil {
				t.Fatal("real import failed", o, err)
			}
			effects := o.TrackEffects
			if effects.MetadataInitialized != track.InitLifecycle || effects.MetadataUnconfirmed || !effects.ImportAttempted || effects.SizeBytes != track.SizeBytes || effects.BytesAcquired != track.SizeBytes || effects.BackupRef != track.BackupRef || effects.OldCheckpoint != prior || !importOID(effects.NewCheckpoint) || effects.NewCheckpoint == prior || !effects.StoreReleaseHealthy || !effects.CleanupHealthy || !effects.CoordinatorReleaseHealthy {
				t.Fatal("lost confirmed import accounting", effects)
			}
			for _, state := range []string{effects.Staging, effects.Central, effects.Objects, effects.Checkpoint, effects.Exclude, effects.Backup, effects.SourceMoved, effects.SourceLink, effects.Config} {
				if state != "confirmed" {
					t.Fatal("incomplete store proof claimed success", effects)
				}
			}
			if o.Phases == nil || *o.Phases != (worktreebackend.Phases{Git: "not_attempted", Attachment: "not_attempted", Setup: "not_requested", Presentation: "not_attempted"}) {
				t.Fatal("private checkpoint masqueraded as lifecycle Git phase", o)
			}
			central := filepath.Join(private, "files", backendTrackPath)
			if link, err := os.Readlink(want.Path); err != nil || link != central {
				t.Fatal("selected checkout did not get exact central link", link, err)
			}
			for _, path := range []string{central, filepath.Join(m.Root(), track.BackupRef)} {
				body, err := os.ReadFile(path)
				if err != nil || string(body) != backendTrackBody {
					t.Fatal("backup/central did not preserve selected checkout body", err)
				}
				st, err := os.Stat(path)
				if err != nil || st.Mode().Perm() != 0600 {
					t.Fatal("retained private file permissions", err)
				}
			}
			if got := gitFixture(t, private, "show", effects.NewCheckpoint+":files/"+backendTrackPath); got != backendTrackBody {
				t.Fatal("checkpoint missing selected file", got)
			}
			if got := gitFixture(t, private, "show", effects.NewCheckpoint+":files/old.env"); got != "OTHER-COMMITTED\n" {
				t.Fatal("import snapshotted unrelated live bytes", got)
			}
			live, err := os.ReadFile(filepath.Join(private, "files", "old.env"))
			if err != nil || string(live) != "OTHER-UNSNAPSHOTTED\n" {
				t.Fatal("import changed unrelated live mapping", err)
			}
			details, err := NewBackend(svc.engine, nil).ReadDetails(context.Background(), s)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, file := range details.PrivateFiles.Files {
				found = found || file.Path == backendTrackPath && file.State == "linked"
			}
			if !found {
				t.Fatal("imported mapping missing from configured private status", details)
			}
			exclude, err := os.ReadFile(filepath.Join(s.CommonDir, "info", "exclude"))
			if err != nil || !strings.Contains(string(exclude), "local/") || !strings.Contains(string(exclude), "settings") {
				t.Fatal("confirmed exclude publication absent", string(exclude), err)
			}
			fresh := backendAttachSelection(t, NewBackend(svc.engine, nil), s.SourceDir, s.Checkout.Path)
			if fresh.SourceDir != s.SourceDir || fresh.SourceReference != s.SourceReference || !reflect.DeepEqual(fresh.Checkout.ID, s.Checkout.ID) {
				t.Fatal("Track switched source or invented registration", fresh)
			}
			if _, err := b.Apply(context.Background(), r); err == nil || len(b.Outcomes()) != 1 {
				t.Fatal("consumed Track review admitted twice")
			}
			retained := b.Outcomes()
			copy := worktreebackend.CloneOutcome(retained[0])
			copy.TrackEffects.Config = "changed"
			copy.Warnings[0] = "changed"
			o.TrackEffects.NewCheckpoint = "changed"
			if !reflect.DeepEqual(retained, b.Outcomes()) {
				t.Fatal("returned/clone TrackEffects aliases retained evidence")
			}
			encoded, _ = json.Marshal(b.Outcomes())
			if strings.Contains(string(encoded), "APPROVED-PRIVATE-TRACK-BODY") || strings.Contains(string(encoded), "OTHER-COMMITTED") || strings.Contains(string(encoded), "OTHER-UNSNAPSHOTTED") {
				t.Fatal("outcome crossed content-free DTO boundary")
			}
		})
	}
}

func TestBackendTrackContentFreeUnreadablePreview(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("body-read denial requires non-root fixture")
	}
	b, _, s, _ := backendTrackFixture(t, "raw linked")
	name := filepath.Join(s.Checkout.Path, backendTrackPath)
	if err := os.Chmod(name, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(name, 0600) })
	if f, err := os.Open(name); err == nil {
		f.Close()
		t.Fatal("fixture does not deny body acquisition")
	}
	r := backendTrackReview(t, b, s)
	if r.Summary().Track.SizeBytes != int64(len(backendTrackBody)) {
		t.Fatal("content-free preview lost size")
	}
}

func TestBackendTrackAuthorityOptionalCapabilityAndLiteralPaths(t *testing.T) {
	b, svc, s, _ := backendTrackFixture(t, "raw linked")
	r := backendTrackReview(t, b, s)
	var typedNil *trackReview
	for _, review := range []worktreebackend.Review{nil, typedNil, displayReview{}} {
		if _, err := b.Apply(context.Background(), review); err == nil {
			t.Fatal("foreign or typed nil review accepted")
		}
	}
	if _, err := NewBackend(svc.engine, nil).Apply(context.Background(), r); err == nil {
		t.Fatal("foreign root accepted review")
	}
	for _, engine := range []Handler{nil, handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Error("missing Track capability used Handler")
		return worktree.Response{}
	})} {
		other := NewBackend(engine, b.normalize)
		if p, err := other.PrepareTrack(context.Background(), s, backendTrackPath); err == nil || p.Review != nil {
			t.Fatal("missing Track capability admitted review", p, err)
		}
	}
	calls := 0
	svc.prepare = func(context.Context, worktree.DetailsSelection, string) (*worktree.CheckoutTrackPlan, error) {
		calls++
		return nil, errors.New("invalid input reached service")
	}
	for _, relative := range []string{"", "/absolute", "../escape", "local/../escape", "./local", "local//file", "local/", "local\x00file"} {
		if p, err := b.PrepareTrack(context.Background(), s, relative); err == nil || p.Review != nil {
			t.Fatal("nonliteral path accepted", relative, p, err)
		}
	}
	if calls != 0 || len(b.Outcomes()) != 0 {
		t.Fatal("invalid inputs dispatched or admitted effects", calls)
	}
}

func TestBackendTrackRealRefusalsAndReviewedVersionDrift(t *testing.T) {
	for _, mode := range []string{"directory", "executable", "symlink", "hardlink", "Git owned", "Git config include", "over cap", "managed preview", "managed apply", "body changed", "absent store"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, m := backendTrackFixture(t, "raw linked")
			name := filepath.Join(s.Checkout.Path, backendTrackPath)
			var review worktreebackend.Review
			if mode == "body changed" || mode == "managed apply" {
				review = backendTrackReview(t, b, s)
			}
			switch mode {
			case "directory", "symlink":
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
				if mode == "directory" {
					if err := os.Mkdir(name, 0700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Symlink(filepath.Join(s.SourceDir, backendTrackPath), name); err != nil {
					t.Fatal(err)
				}
			case "executable":
				if err := os.Chmod(name, 0700); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(name, name+"-other-link"); err != nil {
					t.Fatal(err)
				}
			case "Git owned":
				gitFixture(t, s.Checkout.Path, "add", "--", backendTrackPath)
			case "Git config include":
				include := filepath.Join(filepath.Dir(s.SourceDir), "included-config")
				backendAttachWrite(t, include, "[user]\n\tname = Fixture\n")
				gitFixture(t, s.SourceDir, "config", "include.path", include)
			case "over cap":
				f, err := os.OpenFile(name, os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				err = f.Truncate(maxTrackBytes + 1)
				closeErr := f.Close()
				if err != nil || closeErr != nil {
					t.Fatal(err, closeErr)
				}
			case "managed preview", "managed apply":
				backendAttachWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "managed marker")
			case "body changed":
				backendAttachWrite(t, name, "CHANGED-AFTER-APPROVAL")
			case "absent store":
				// Rename only this fixture's owned store, never real private data.
				if err := os.Rename(m.Root(), m.Root()+"-retained"); err != nil {
					t.Fatal(err)
				}
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			if review == nil {
				if p, err := b.PrepareTrack(context.Background(), s, backendTrackPath); err == nil || p.Review != nil || len(b.Outcomes()) != 0 {
					t.Fatal("unsupported import admitted", p, err)
				}
			} else {
				o, err := b.Apply(context.Background(), review)
				backendTrackIdentity(t, o, review.Summary())
				if err == nil || !o.Native || o.Disposition != "refused" || o.TrackEffects == nil || o.TrackEffects.ImportAttempted || o.TrackEffects.MetadataInitialized || o.TrackEffects.MetadataUnconfirmed {
					t.Fatal("changed approval escaped typed no-import refusal", o, err)
				}
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("refusal changed source/store/history/metadata")
			}
			assertAbsent(t, svc.engine.StateRoot)
		})
	}
}

func TestBackendTrackCopiedRootReviewCannotReplayNativeAuthority(t *testing.T) {
	b, _, s, _ := backendTrackFixture(t, "raw linked")
	r := backendTrackReview(t, b, s)
	copy := *r.(*trackReview) // Copy root capability, not private native fields.
	first, err := b.Apply(context.Background(), r)
	if err != nil || first.Disposition != "succeeded" {
		t.Fatal(first, err)
	}
	second, err := b.Apply(context.Background(), &copy)
	if err == nil || second.Disposition == "succeeded" || second.TrackEffects != nil && second.TrackEffects.ImportAttempted {
		t.Fatal("copied root review replayed consumed native plan", second, err)
	}
}

func backendTrackEffects(state string) worktree.CheckoutTrackEffects {
	return worktree.CheckoutTrackEffects{Staging: state, Central: state, Objects: state, Checkpoint: state, Exclude: state, Backup: state, SourceMoved: state, SourceLink: state, Config: state}
}

func backendTrackSuccess(p worktree.CheckoutTrackSummary) worktree.CheckoutTrackResult {
	return worktree.CheckoutTrackResult{Selection: p.Selection, Path: p.Path, Disposition: "succeeded", MetadataInitialized: p.InitLifecycle, ImportAttempted: true, ImportOutcome: "succeeded", Effects: backendTrackEffects("confirmed"), OldCheckpoint: p.PriorCheckpoint, NewCheckpoint: strings.Repeat("b", 40), BytesAcquired: p.SizeBytes, BackupRef: p.BackupRef, StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true}
}

func backendTrackNotAttempted(p worktree.CheckoutTrackSummary) worktree.CheckoutTrackResult {
	return worktree.CheckoutTrackResult{Selection: p.Selection, Path: p.Path, Disposition: "refused", ImportOutcome: "not_attempted", Effects: backendTrackEffects("not_attempted"), OldCheckpoint: p.PriorCheckpoint, BackupRef: p.BackupRef, StoreReleaseHealthy: true, CleanupHealthy: true, ReleaseHealthy: true, ErrorCode: "checkout_track_blocked"}
}

func TestTrackEndStrictEnvelopeAndSuccess(t *testing.T) {
	p := worktree.CheckoutTrackSummary{Selection: worktree.DetailsSelection{SourceDir: "/source", Path: "/target"}, Path: "local/file.env", SizeBytes: 25, BackupRef: "imports/track-" + strings.Repeat("a", 32) + "/original", PriorCheckpoint: strings.Repeat("a", 40), InitLifecycle: true}
	good := backendTrackSuccess(p)
	if !validTrackEnd(p, good, nil) {
		t.Fatal("genuine-shaped complete success refused")
	}
	mutations := map[string]func(*worktree.CheckoutTrackResult){
		"selection":              func(r *worktree.CheckoutTrackResult) { r.Selection.Path = "/elsewhere" },
		"path":                   func(r *worktree.CheckoutTrackResult) { r.Path = "other.env" },
		"backup":                 func(r *worktree.CheckoutTrackResult) { r.BackupRef = "../escape" },
		"prior checkpoint":       func(r *worktree.CheckoutTrackResult) { r.OldCheckpoint = strings.Repeat("c", 40) },
		"malformed checkpoint":   func(r *worktree.CheckoutTrackResult) { r.NewCheckpoint = "PRIVATE-CHECKPOINT" },
		"zero checkpoint":        func(r *worktree.CheckoutTrackResult) { r.NewCheckpoint = strings.Repeat("0", 40) },
		"unchanged checkpoint":   func(r *worktree.CheckoutTrackResult) { r.NewCheckpoint = r.OldCheckpoint },
		"missing checkpoint":     func(r *worktree.CheckoutTrackResult) { r.NewCheckpoint = "" },
		"negative acquisition":   func(r *worktree.CheckoutTrackResult) { r.BytesAcquired = -1 },
		"over cap":               func(r *worktree.CheckoutTrackResult) { r.BytesAcquired = maxTrackBytes + 2 },
		"incomplete acquisition": func(r *worktree.CheckoutTrackResult) { r.BytesAcquired-- },
		"metadata missing":       func(r *worktree.CheckoutTrackResult) { r.MetadataInitialized = false },
		"metadata contradiction": func(r *worktree.CheckoutTrackResult) { r.MetadataUnconfirmed = true },
		"no attempt":             func(r *worktree.CheckoutTrackResult) { r.ImportAttempted = false },
		"bad import outcome":     func(r *worktree.CheckoutTrackResult) { r.ImportOutcome = "complete" },
		"partial import":         func(r *worktree.CheckoutTrackResult) { r.ImportOutcome = "partial" },
		"store release":          func(r *worktree.CheckoutTrackResult) { r.StoreReleaseHealthy = false },
		"cleanup":                func(r *worktree.CheckoutTrackResult) { r.CleanupHealthy = false },
		"coordinator release":    func(r *worktree.CheckoutTrackResult) { r.ReleaseHealthy = false },
		"raw code":               func(r *worktree.CheckoutTrackResult) { r.ErrorCode = "PRIVATE-ERROR" },
	}
	for name, corrupt := range mutations {
		t.Run(name, func(t *testing.T) {
			r := good
			corrupt(&r)
			if validTrackEnd(p, r, nil) {
				t.Fatal("contradictory success accepted", r)
			}
		})
	}
	if validTrackEnd(p, good, errors.New("error with success")) {
		t.Fatal("success with error accepted")
	}
	withoutInit := p
	withoutInit.InitLifecycle = false
	if validTrackEnd(withoutInit, good, nil) {
		t.Fatal("unreviewed metadata initialization accepted")
	}
}

func TestTrackEndNoImportAndOrderedFailureEvidence(t *testing.T) {
	p := worktree.CheckoutTrackSummary{Path: "file.env", SizeBytes: 25, BackupRef: "imports/track-" + strings.Repeat("a", 32) + "/original", InitLifecycle: true}
	blocked := errors.New("private blocked diagnostic")
	base := backendTrackNotAttempted(p)
	if !validTrackEnd(p, base, blocked) || validTrackEnd(p, base, nil) {
		t.Fatal("healthy typed not-attempted evidence refused or missing error accepted")
	}
	for name, corrupt := range map[string]func(*worktree.CheckoutTrackResult){
		"zero effects are not not_attempted": func(r *worktree.CheckoutTrackResult) { r.Effects = worktree.CheckoutTrackEffects{} },
		"zero store health":                  func(r *worktree.CheckoutTrackResult) { r.StoreReleaseHealthy = false },
		"zero cleanup health":                func(r *worktree.CheckoutTrackResult) { r.CleanupHealthy = false },
		"body acquired":                      func(r *worktree.CheckoutTrackResult) { r.BytesAcquired = 1 },
		"checkpoint":                         func(r *worktree.CheckoutTrackResult) { r.NewCheckpoint = strings.Repeat("b", 40) },
		"metadata initialized refusal":       func(r *worktree.CheckoutTrackResult) { r.MetadataInitialized = true },
		"metadata uncertain refusal":         func(r *worktree.CheckoutTrackResult) { r.MetadataUnconfirmed = true },
		"bad raw code":                       func(r *worktree.CheckoutTrackResult) { r.ErrorCode = "PRIVATE-ERROR" },
	} {
		t.Run(name, func(t *testing.T) {
			r := base
			corrupt(&r)
			if validTrackEnd(p, r, blocked) {
				t.Fatal("contradictory not-attempted evidence accepted", r)
			}
		})
	}
	partial := base
	partial.Disposition, partial.MetadataInitialized = "partial", true
	if !validTrackEnd(p, partial, blocked) {
		t.Fatal("confirmed metadata-only partial discarded")
	}
	unknown := base
	unknown.Disposition, unknown.ReleaseHealthy, unknown.MetadataUnconfirmed = "unknown", false, true
	if !validTrackEnd(p, unknown, blocked) {
		t.Fatal("uncertain metadata evidence discarded")
	}
	// Staging uncertainty is not a permanent live effect: core may report failed
	// import plus unknown coordinator while retaining cleanup/store health.
	staging := base
	staging.Disposition, staging.ReleaseHealthy, staging.ImportAttempted, staging.ImportOutcome = "unknown", false, true, "failed"
	staging.MetadataInitialized = true
	staging.Effects.Staging = "unconfirmed"
	if !validTrackEnd(p, staging, blocked) {
		t.Fatal("valid uncertain staging/failed import rejected")
	}
	knownSubset := base
	knownSubset.Disposition, knownSubset.ImportAttempted, knownSubset.ImportOutcome = "partial", true, "partial"
	knownSubset.MetadataInitialized = true
	knownSubset.Effects.Staging, knownSubset.Effects.Central = "confirmed", "confirmed"
	knownSubset.BytesAcquired = p.SizeBytes
	if !validTrackEnd(p, knownSubset, blocked) {
		t.Fatal("known permanent subset discarded")
	}
	knownSubset.Effects.Central = "unconfirmed"
	if validTrackEnd(p, knownSubset, blocked) {
		t.Fatal("partial claimed uncertainty was confirmed")
	}
	knownSubset.Disposition, knownSubset.ImportOutcome = "unknown", "unknown"
	if !validTrackEnd(p, knownSubset, blocked) {
		t.Fatal("unknown erased nonzero uncertain effects")
	}
	configUnknown := backendTrackSuccess(p)
	configUnknown.Disposition, configUnknown.ImportOutcome, configUnknown.ErrorCode = "unknown", "unknown", "checkout_track_blocked"
	configUnknown.Effects.Config = "unconfirmed"
	configUnknown.StoreReleaseHealthy, configUnknown.ReleaseHealthy = false, false
	if !validTrackEnd(p, configUnknown, blocked) {
		t.Fatal("uncertain config/release erased confirmed checkpoint/backup proof")
	}
	for name, corrupt := range map[string]func(*worktree.CheckoutTrackResult){
		"central before staging":    func(r *worktree.CheckoutTrackResult) { r.Effects.Staging = "not_attempted" },
		"objects before central":    func(r *worktree.CheckoutTrackResult) { r.Effects.Central = "unconfirmed" },
		"checkpoint before objects": func(r *worktree.CheckoutTrackResult) { r.Effects.Objects = "not_attempted" },
		"exclude before checkpoint": func(r *worktree.CheckoutTrackResult) { r.Effects.Checkpoint = "unconfirmed" },
		"backup before exclude":     func(r *worktree.CheckoutTrackResult) { r.Effects.Exclude = "not_attempted" },
		"link before backup":        func(r *worktree.CheckoutTrackResult) { r.Effects.Backup = "not_attempted" },
		"link before moved":         func(r *worktree.CheckoutTrackResult) { r.Effects.SourceMoved = "unconfirmed" },
		"config before link":        func(r *worktree.CheckoutTrackResult) { r.Effects.SourceLink = "not_attempted" },
		"unknown phase value":       func(r *worktree.CheckoutTrackResult) { r.Effects.Config = "complete" },
	} {
		for _, disposition := range []string{"succeeded", "unknown"} {
			t.Run(name+"/"+disposition, func(t *testing.T) {
				r := backendTrackSuccess(p)
				r.Disposition = disposition
				var err error
				if disposition == "unknown" {
					r.ImportOutcome, r.ErrorCode = "unknown", "checkout_track_blocked"
					err = blocked
				}
				corrupt(&r)
				if validTrackEnd(p, r, err) {
					t.Fatal("out-of-order store proof accepted", r)
				}
			})
		}
	}
}

func TestTrackEndRejectsImpossibleAttemptMetadataAndBodyAccounting(t *testing.T) {
	p := worktree.CheckoutTrackSummary{Path: "file.env", SizeBytes: 25, BackupRef: "imports/track-" + strings.Repeat("a", 32) + "/original", InitLifecycle: true}
	blocked := errors.New("private blocked diagnostic")
	for name, corrupt := range map[string]func(*worktree.CheckoutTrackResult){
		"import before reviewed initialization": func(r *worktree.CheckoutTrackResult) { r.MetadataInitialized = false },
		"import with unconfirmed initialization": func(r *worktree.CheckoutTrackResult) {
			r.MetadataInitialized, r.MetadataUnconfirmed = false, true
		},
		"confirmed staging with incomplete acquisition": func(r *worktree.CheckoutTrackResult) { r.BytesAcquired-- },
	} {
		t.Run(name, func(t *testing.T) {
			r := backendTrackSuccess(p)
			r.Disposition, r.ImportOutcome, r.ErrorCode = "unknown", "unknown", "checkout_track_blocked"
			r.ReleaseHealthy = false
			corrupt(&r)
			// Core initializes before entering the store, and confirms staging
			// only after acquisition of the exact reviewed byte count. Overall
			// coordinator uncertainty cannot make contradictory proof valid.
			if validTrackEnd(p, r, blocked) {
				t.Fatal("unknown envelope accepted impossible import proof", r)
			}
		})
	}
}

func TestTrackEndUnknownPreservesCheckpointAndRenameInvariants(t *testing.T) {
	p := worktree.CheckoutTrackSummary{Path: "file.env", SizeBytes: 25, BackupRef: "imports/track-" + strings.Repeat("a", 32) + "/original", PriorCheckpoint: strings.Repeat("a", 40), InitLifecycle: true}
	blocked := errors.New("blocked")
	base := backendTrackSuccess(p)
	base.Disposition, base.ImportOutcome, base.ErrorCode = "unknown", "unknown", "checkout_track_blocked"
	base.Effects.Exclude, base.Effects.Backup, base.Effects.SourceMoved, base.Effects.SourceLink, base.Effects.Config = "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted"
	base.Effects.Checkpoint = "unconfirmed"
	for _, oid := range []string{"", p.PriorCheckpoint} {
		r := base
		r.NewCheckpoint = oid
		if validTrackEnd(p, r, blocked) {
			t.Fatal("unknown checkpoint publication accepted a missing/unchanged candidate", r)
		}
	}
	// The publisher can reject preflight after computing its candidate but before
	// entering publication; preserve that known candidate without claiming a ref.
	preflight := base
	preflight.Effects.Checkpoint = "not_attempted"
	if !validTrackEnd(p, preflight, blocked) {
		t.Fatal("known candidate from refused checkpoint preflight was erased")
	}
	parents := backendTrackSuccess(p)
	parents.Disposition, parents.ImportOutcome, parents.ErrorCode = "unknown", "unknown", "checkout_track_blocked"
	parents.Effects.Backup, parents.Effects.SourceMoved, parents.Effects.SourceLink, parents.Effects.Config = "unconfirmed", "not_attempted", "not_attempted", "not_attempted"
	if !validTrackEnd(p, parents, blocked) {
		t.Fatal("backup-directory creation before original movement is legitimate partial evidence")
	}
	parents.Effects.Backup, parents.Effects.SourceMoved = "not_attempted", "unconfirmed"
	if validTrackEnd(p, parents, blocked) {
		t.Fatal("original movement cannot be attempted without entering backup publication")
	}
}

func TestBackendTrackInjectedResultsRetainEvidenceAndSanitize(t *testing.T) {
	for _, mode := range []string{"success after cancel", "coordinator unknown after cancel", "partial", "staging unknown", "bad result", "raw error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, _ := backendTrackFixture(t, "raw linked")
			const secret = "PRIVATE-ERROR-/operator/secret.env\x1b[31m"
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), struct{}{}, "caller-marker"))
			defer cancel()
			svc.apply = func(native context.Context, p *worktree.CheckoutTrackPlan) (worktree.CheckoutTrackResult, error) {
				if native.Value(struct{}{}) != "caller-marker" {
					t.Error("lost caller context")
				}
				if mode == "panic" {
					panic(secret)
				}
				if mode == "raw error" {
					return worktree.CheckoutTrackResult{}, errors.New(secret)
				}
				r := backendTrackSuccess(p.Summary())
				if strings.Contains(mode, "after cancel") {
					cancel()
				}
				switch mode {
				case "success after cancel":
					return r, nil
				case "bad result":
					r.Effects.Config = "not_attempted"
					return r, nil
				case "coordinator unknown after cancel":
					r.Disposition, r.ReleaseHealthy = "unknown", false
				case "partial":
					r = backendTrackNotAttempted(p.Summary())
					r.Disposition, r.MetadataInitialized = "partial", true
				case "staging unknown":
					r = backendTrackNotAttempted(p.Summary())
					r.Disposition, r.ReleaseHealthy, r.ImportAttempted, r.ImportOutcome = "unknown", false, true, "failed"
					r.MetadataInitialized = true
					r.Effects.Staging = "unconfirmed"
				}
				r.ErrorCode = "checkout_track_blocked"
				return r, errors.New(secret)
			}
			r := backendTrackReview(t, b, s)
			o, err := b.Apply(ctx, r)
			backendTrackIdentity(t, o, r.Summary())
			bad := mode == "bad result" || mode == "raw error" || mode == "panic"
			if bad {
				if err == nil || o.Native || !o.Unconfirmed || o.Disposition != "unknown" || o.ExitCode == 0 || o.TrackEffects != nil {
					t.Fatal("bad reply fabricated typed evidence", o, err)
				}
			} else if !o.Native || o.TrackEffects == nil || (o.ExitCode == 0) != (mode == "success after cancel") {
				t.Fatal("validated typed evidence discarded", o, err)
			}
			if mode == "coordinator unknown after cancel" && (!o.Unconfirmed || o.TrackEffects.Config != "confirmed" || o.TrackEffects.NewCheckpoint == "" || o.Disposition == "succeeded") {
				t.Fatal("coordinator uncertainty erased completed store proof or became success", o)
			}
			encoded, _ := json.Marshal(b.Outcomes())
			if strings.Contains(string(encoded), "PRIVATE-ERROR") || strings.Contains(fmt.Sprint(err), "PRIVATE-ERROR") {
				t.Fatal("raw private error/panic escaped root diagnostics", o, err)
			}
			if len(b.Outcomes()) != 1 || !reflect.DeepEqual(b.Outcomes()[0], o) {
				t.Fatal("admitted outcome not retained")
			}
			// Follow the unknown/panic with genuine Attach success on this same
			// backend. This checks shared capacity/reset, not a Track-only bucket.
			b.engine = &backendAttachService{t: t, engine: svc.engine}
			later := backendAttachReview(t, b, s)
			if next, err := b.Apply(context.Background(), later); err != nil || next.Disposition != "succeeded" || len(b.Outcomes()) != 2 || !reflect.DeepEqual(b.Outcomes()[0], o) {
				t.Fatal("next action lost earlier outcome/capacity after Track", next, err)
			}
		})
	}
}

func TestBackendTrackPrepareCancellationErrorsAndPanic(t *testing.T) {
	for _, mode := range []string{"before", "after success", "after error", "private error", "panic", "nil"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, _ := backendTrackFixture(t, "raw linked")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "before" {
				cancel()
			}
			calls := 0
			svc.prepare = func(native context.Context, selected worktree.DetailsSelection, path string) (*worktree.CheckoutTrackPlan, error) {
				calls++
				if mode == "panic" {
					panic("PRIVATE-ERROR")
				}
				if mode == "nil" {
					return nil, nil
				}
				if mode == "private error" || mode == "after error" {
					if mode == "after error" {
						cancel()
					}
					return nil, errors.New("PRIVATE-ERROR")
				}
				p, err := svc.engine.PrepareCheckoutTrack(native, selected, path)
				cancel()
				return p, err
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			p, err := b.PrepareTrack(ctx, s, backendTrackPath)
			if err == nil || p.Review != nil || p.Outcome != nil || len(b.Outcomes()) != 0 || strings.Contains(err.Error(), "PRIVATE-ERROR") {
				t.Fatal("failed/cancelled preview admitted or leaked", p, err)
			}
			if (mode == "before" || strings.HasPrefix(mode, "after")) && !errors.Is(err, context.Canceled) {
				t.Fatal("known context cancellation lost", err)
			}
			if mode == "before" && calls != 0 {
				t.Fatal("pre-cancelled preview dispatched")
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("failed preparation wrote files")
			}
		})
	}
}

func TestBackendTrackSharedSessionBusyReplayAndCapacity(t *testing.T) {
	b, svc, s, _ := backendTrackFixture(t, "raw linked")
	r := backendTrackReview(t, b, s)
	spare := backendTrackReview(t, b, s)
	b.engine = svc.engine
	attach := backendAttachReview(t, b, s)
	source := r.Summary().Operation.Source
	trackNormalizer := b.normalize
	b.normalize = NewBackend(svc.engine, nil).normalize
	create := createReview(t, b, source, "track-shared-capacity")
	b.normalize = trackNormalizer
	b.engine = svc
	entered, release := make(chan struct{}), make(chan struct{})
	svc.apply = func(_ context.Context, p *worktree.CheckoutTrackPlan) (worktree.CheckoutTrackResult, error) {
		close(entered)
		<-release
		return backendTrackSuccess(p.Summary()), nil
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
		t.Fatal("Session did not dispatch Track")
	}
	for _, review := range []worktreebackend.Review{spare, attach, create} {
		if err := session.Admit(review, nil); !errors.Is(err, worktreebackend.ErrSessionBusy) {
			t.Fatal("Session did not share Track busy ownership", err)
		}
		if _, err := b.Apply(context.Background(), review); err == nil {
			t.Fatal("root admitted concurrent lifecycle effect")
		}
	}
	if p, err := b.PrepareTrack(context.Background(), s, backendTrackPath); err == nil || p.Review != nil {
		t.Fatal("busy root prepared Track")
	}
	close(release)
	released = true
	session.Wait()
	if err := session.Admit(r, nil); !errors.Is(err, worktreebackend.ErrReviewConsumed) {
		t.Fatal("Session reused track UUID", err)
	}
	if len(session.Outcomes()) != 1 || len(b.Outcomes()) != 1 {
		t.Fatal("Session lost Track result")
	}
	copy := session.Outcomes()
	copy[0].TrackEffects.Config = "changed"
	if session.Outcomes()[0].TrackEffects.Config != "confirmed" || b.Outcomes()[0].TrackEffects.Config != "confirmed" {
		t.Fatal("Session cloned TrackEffects shallowly")
	}
	b.mu.Lock()
	for len(b.outcomes) < worktreebackend.MaxSessionOutcomes {
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(b.outcomes[0]))
	}
	b.mu.Unlock()
	for _, review := range []worktreebackend.Review{spare, attach, create} {
		if _, err := b.Apply(context.Background(), review); err == nil {
			t.Fatal("Track outcomes did not share root lifecycle capacity")
		}
	}
	if p, err := b.PrepareTrack(context.Background(), s, backendTrackPath); err == nil || p.Review != nil || len(b.Outcomes()) != worktreebackend.MaxSessionOutcomes {
		t.Fatal("full root prepared Track or grew retained outcomes")
	}
}

func TestBackendTrackExistingSessionCapacityWithEmptyOperationIDs(t *testing.T) {
	b, svc, s, _ := backendTrackFixture(t, "raw linked")
	calls := 0
	svc.apply = func(_ context.Context, p *worktree.CheckoutTrackPlan) (worktree.CheckoutTrackResult, error) {
		calls++
		return backendTrackSuccess(p.Summary()), nil
	}
	session := worktreebackend.NewSession(context.Background(), b)
	t.Cleanup(func() { session.Cancel(); session.Wait() })
	spare := backendTrackReview(t, b, s)
	for i := 0; i < worktreebackend.MaxSessionOutcomes; i++ {
		r := backendTrackReview(t, b, s)
		if r.Summary().SessionKey == spare.Summary().SessionKey {
			t.Fatal("new review reused Track UUID")
		}
		if err := session.Admit(r, nil); err != nil {
			t.Fatalf("Track review %d collided on empty durable ID or exhausted early: %v", i, err)
		}
		session.Wait()
	}
	if err := session.Admit(spare, nil); !errors.Is(err, worktreebackend.ErrSessionCapacity) {
		t.Fatal("existing Session did not bound Track outcomes", err)
	}
	if calls != worktreebackend.MaxSessionOutcomes || len(b.Outcomes()) != calls || len(session.Outcomes()) != calls {
		t.Fatal("Track capacity lost outcomes or dispatched excess effects", calls)
	}
}
