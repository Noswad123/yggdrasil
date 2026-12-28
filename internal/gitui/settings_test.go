package gitui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
	"yggdrasil/internal/worktreeui"
)

type settingsService struct {
	worktree.Engine
	readLabels func(context.Context, string) (worktree.PreferencesObservation, error)
	placement  func(context.Context, worktree.PlacementObservation, string) (worktree.PreferencesReview, error)
	labels     func(context.Context, worktree.PreferencesObservation, []byte, []string) (worktree.PreferencesReview, error)
	save       func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error)
}

func (s *settingsService) ReadPresentationPreferences(ctx context.Context, source string) (worktree.PreferencesObservation, error) {
	if s.readLabels != nil {
		return s.readLabels(ctx, source)
	}
	return s.Engine.ReadPresentationPreferences(ctx, source)
}

func (s *settingsService) ReviewPlacementPreferences(ctx context.Context, o worktree.PlacementObservation, value string) (worktree.PreferencesReview, error) {
	if s.placement != nil {
		return s.placement(ctx, o, value)
	}
	return s.Engine.ReviewPlacementPreferences(ctx, o, value)
}

func (s *settingsService) ReviewPresentationPreferences(ctx context.Context, o worktree.PreferencesObservation, data []byte, refs []string) (worktree.PreferencesReview, error) {
	if s.labels != nil {
		return s.labels(ctx, o, data, refs)
	}
	return s.Engine.ReviewPresentationPreferences(ctx, o, data, refs)
}

func (s *settingsService) SavePreferences(ctx context.Context, r worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
	if s.save != nil {
		return s.save(ctx, r)
	}
	return s.Engine.SavePreferences(ctx, r)
}

func readSettings(t *testing.T, b *Backend, source worktreebackend.Source) worktreebackend.SettingsSnapshot {
	t.Helper()
	s, err := b.ReadSettings(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func settingsPlacement(t *testing.T, b *Backend, s worktreebackend.SettingsSnapshot, value string) worktreebackend.Review {
	t.Helper()
	p, err := b.PreparePlacement(context.Background(), s, value)
	if err != nil || p.Review == nil || p.Outcome != nil {
		t.Fatal(p, err)
	}
	return p.Review
}

func settingsLabel(t *testing.T, b *Backend, s worktreebackend.SettingsSnapshot, selection worktreebackend.Selection, value string) worktreebackend.Review {
	t.Helper()
	p, err := b.PrepareLabel(context.Background(), s, selection, value)
	if err != nil || p.Review == nil || p.Outcome != nil {
		t.Fatal(p, err)
	}
	return p.Review
}

func settingsSaved(t *testing.T, b *Backend, r worktreebackend.Review, initialized bool) {
	t.Helper()
	s := r.Summary()
	o, err := b.Apply(context.Background(), r)
	if err != nil || o.Disposition != "succeeded" || o.Unconfirmed || o.ExitCode != 0 || !o.Native || !o.SessionLocal || o.SessionKey != s.SessionKey ||
		o.Operation != s.Operation || o.Operation.OperationID != "" || o.Receipt != nil || o.Action != "settings" || o.TargetPath != s.Path ||
		o.SettingsEffects == nil || o.SettingsEffects.Publication != "synced" || o.SettingsEffects.NamespaceInitialized != initialized || o.SettingsEffects.Document != s.Settings.Document {
		t.Fatal(o, err)
	}
}

func TestSettingsIndependentSavesPreserveEntriesAndOrder(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	ctx := context.Background()
	selection := backendAttachSelection(t, b, source.SourceDir, source.SourceDir)
	s := readSettings(t, b, source)
	if summary := s.Summary(); !summary.Placement.Ready || !summary.Placement.Absent || !summary.Labels.Ready || !summary.Labels.Absent {
		t.Fatal(summary)
	}
	r := settingsPlacement(t, b, s, "")
	summary := r.Summary()
	if !strings.HasPrefix(summary.SessionKey, "settings-") || summary.Settings.Value != "" || !summary.Settings.InitLifecycle || summary.Settings.StateRoot != e.StateRoot {
		t.Fatal(summary)
	}
	for _, p := range []string{e.StateRoot, e.DataRoot} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal("read or preparation initialized storage", p, err)
		}
	}
	summary.Settings.Value = "display mutation"
	settingsSaved(t, b, r, true)
	placementPath := r.Summary().Settings.DocumentPath
	before, err := os.ReadFile(placementPath)
	if err != nil || string(before) != "{\"version\":1}\n" {
		t.Fatal(string(before), err)
	}
	if _, err := b.PrepareLabel(ctx, s, selection, "old"); err == nil {
		t.Fatal("save did not invalidate snapshot")
	}
	// Seed off-page/stale preferences through the native API, not an adapter shortcut.
	stale := strings.Repeat("a", 64)
	prefs := worktreeui.UIPreferences{Version: 1,
		Entries: []worktreeui.UIPreferenceEntry{{CheckoutRef: stale, Label: "stale"}, {CheckoutRef: selection.Checkout.Reference, Label: "old"}},
		Order:   []string{stale, selection.Checkout.Reference}}
	data, err := worktreeui.EncodeUIPreferences(prefs)
	if err != nil {
		t.Fatal(err)
	}
	o, err := e.ReadPresentationPreferences(ctx, source.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	n, err := e.ReviewPresentationPreferences(ctx, o, data, []string{selection.Checkout.Reference})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.SavePreferences(ctx, n); err != nil {
		t.Fatal(err)
	}
	s = readSettings(t, b, source)
	display := s.Summary()
	display.Labels.Values[stale] = "tampered"
	if s.Summary().Labels.Values[stale] != "stale" {
		t.Fatal("snapshot summary aliases authority")
	}
	r = settingsLabel(t, b, s, selection, "")
	if r.Summary().Settings.Previous != "old" || r.Summary().CheckoutRef != selection.Checkout.Reference || r.Summary().Settings.CheckoutDir != selection.Checkout.Path {
		t.Fatal(r.Summary())
	}
	settingsSaved(t, b, r, false)
	inv, err := b.List(ctx, source.SourceDir)
	if err != nil || inv.LabelsError != "" || len(inv.Labels) != 0 {
		t.Fatal("projected stale or empty label", inv, err)
	}
	o, err = e.ReadPresentationPreferences(ctx, source.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := worktreeui.DecodeUIPreferences(o.Bytes())
	prefs.Entries[1].Label = ""
	if err != nil || !reflect.DeepEqual(got, prefs) {
		t.Fatal("lost untouched entries/order or cleared order-only entry", got, err)
	}
	after, err := os.ReadFile(placementPath)
	if err != nil || string(before) != string(after) {
		t.Fatal("label save changed placement", err)
	}
	labelBytes := string(o.Bytes())
	s = readSettings(t, b, source)
	r = settingsPlacement(t, b, s, filepath.Join(filepath.Dir(source.SourceDir), "future"))
	settingsSaved(t, b, r, false)
	o, err = e.ReadPresentationPreferences(ctx, source.SourceDir)
	if err != nil || string(o.Bytes()) != labelBytes {
		t.Fatal("placement save changed labels", err)
	}
	if _, err := b.Apply(ctx, r); err == nil {
		t.Fatal("consumed review reused")
	}
}

func TestSettingsIndependentDocumentErrors(t *testing.T) {
	for _, document := range []string{"placement", "labels"} {
		for _, body := range []string{"{", `{"version":2}`, `{"version":1,"unsupported":true}`} {
			t.Run(document+body, func(t *testing.T) {
				b, e, source := lifecycleFixture(t)
				s := readSettings(t, b, source)
				var r worktreebackend.Review
				selection := backendAttachSelection(t, b, source.SourceDir, source.SourceDir)
				if document == "placement" {
					r = settingsPlacement(t, b, s, "")
				} else {
					r = settingsLabel(t, b, s, selection, "label")
				}
				settingsSaved(t, b, r, true)
				file := r.Summary().Settings.DocumentPath
				if err := os.WriteFile(file, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				s = readSettings(t, b, source)
				summary := s.Summary()
				if document == "placement" {
					if summary.Placement.Ready || summary.Placement.Absent || summary.Placement.Error == "" || !summary.Labels.Ready {
						t.Fatal(summary)
					}
					if _, err := b.PreparePlacement(context.Background(), s, ""); err == nil {
						t.Fatal("malformed placement treated as default")
					}
					r = settingsLabel(t, b, s, selection, "independent")
				} else {
					if summary.Labels.Ready || summary.Labels.Absent || summary.Labels.Error == "" || !summary.Placement.Ready {
						t.Fatal(summary)
					}
					inv, err := b.List(context.Background(), source.SourceDir)
					if err != nil || len(inv.Checkouts) == 0 || inv.LabelsError == "" || inv.Labels != nil {
						t.Fatal("malformed labels hid inventory or supplied defaults", inv, err)
					}
					if _, err := b.PrepareLabel(context.Background(), s, selection, "replacement"); err == nil {
						t.Fatal("malformed labels treated as default")
					}
					r = settingsPlacement(t, b, s, "")
				}
				settingsSaved(t, b, r, false)
				data, err := os.ReadFile(file)
				if err != nil || string(data) != body {
					t.Fatal("unavailable document changed", string(data), err)
				}
				if _, err := os.Lstat(e.DataRoot); !os.IsNotExist(err) {
					t.Fatal("settings created data root", err)
				}
			})
		}
	}
}

func TestSettingsAuthorityAndStaleObservation(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	ctx := context.Background()
	s := readSettings(t, b, source)
	r := settingsPlacement(t, b, s, "")
	other := NewBackend(e, nil)
	if _, err := other.PreparePlacement(ctx, s, ""); err == nil {
		t.Fatal("foreign snapshot")
	}
	if _, err := other.Apply(ctx, r); err == nil {
		t.Fatal("foreign review")
	}
	wrong := source
	wrong.Reference = strings.Repeat("f", 64)
	if _, err := b.ReadSettings(ctx, wrong); err == nil {
		t.Fatal("wrong physical source")
	}
	selection := backendAttachSelection(t, b, source.SourceDir, source.SourceDir)
	selection.Checkout.Reference = strings.Repeat("f", 64)
	if _, err := b.PrepareLabel(ctx, s, selection, "wrong"); err == nil {
		t.Fatal("stale physical selection")
	}
	// External native save does not advance the adapter generation: the native
	// original-observation fence must still reject both preparation and saving.
	o, err := e.ReadPlacementPreferences(ctx, source.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	n, err := e.ReviewPlacementPreferences(ctx, o, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.SavePreferences(ctx, n); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PreparePlacement(ctx, s, ""); err == nil {
		t.Fatal("rebased stale observation")
	}
	out, err := b.Apply(ctx, r)
	if err == nil || out.Disposition != "unknown" || !out.Unconfirmed || len(b.Outcomes()) != 1 {
		t.Fatal(out, err)
	}
}

func TestSettingsRejectsReobservedNativeReview(t *testing.T) {
	for _, document := range []string{"placement", "labels"} {
		t.Run(document, func(t *testing.T) {
			b, e, source := lifecycleFixture(t)
			svc := &settingsService{Engine: e}
			b.engine = svc
			s := readSettings(t, b, source)
			svc.placement = func(ctx context.Context, _ worktree.PlacementObservation, value string) (worktree.PreferencesReview, error) {
				o, err := e.ReadPlacementPreferences(ctx, source.SourceDir)
				if err != nil {
					return worktree.PreferencesReview{}, err
				}
				return e.ReviewPlacementPreferences(ctx, o, value)
			}
			svc.labels = func(ctx context.Context, _ worktree.PreferencesObservation, data []byte, refs []string) (worktree.PreferencesReview, error) {
				o, err := e.ReadPresentationPreferences(ctx, source.SourceDir)
				if err != nil {
					return worktree.PreferencesReview{}, err
				}
				return e.ReviewPresentationPreferences(ctx, o, data, refs)
			}
			var err error
			if document == "placement" {
				_, err = b.PreparePlacement(context.Background(), s, "")
			} else {
				selection := backendAttachSelection(t, b, source.SourceDir, source.SourceDir)
				_, err = b.PrepareLabel(context.Background(), s, selection, "label")
			}
			if err == nil || len(b.Outcomes()) != 0 {
				t.Fatal("accepted equal metadata with different observation provenance")
			}
		})
	}
}

func TestSettingsGenerationInvalidatedByFailedLifecycleAdmission(t *testing.T) {
	b, _, source := lifecycleFixture(t)
	ctx := context.Background()
	s := readSettings(t, b, source)
	r := settingsPlacement(t, b, s, "")
	create := createReview(t, b, source, "failed-create")
	b.engine = handlerFunc(func(context.Context, worktree.Request) worktree.Response { panic("failed admission") })
	if _, err := b.Apply(ctx, create); err == nil {
		t.Fatal("expected native panic")
	}
	if _, err := b.Apply(ctx, r); err == nil || len(b.Outcomes()) != 1 {
		t.Fatal("failed lifecycle did not invalidate settings review")
	}
}

func TestSettingsSaveEvidenceAndRetention(t *testing.T) {
	for _, mode := range []string{"not published", "unconfirmed", "synced error", "panic", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			b, e, source := lifecycleFixture(t)
			svc := &settingsService{Engine: e}
			b.engine = svc
			r := settingsPlacement(t, b, readSettings(t, b, source), "")
			svc.save = func(ctx context.Context, _ worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
				if mode == "panic" {
					panic("secret\x1b[31m")
				}
				if mode == "cancel" && ctx.Err() == nil {
					t.Error("lost cancellation")
				}
				publication := worktree.NotPublished
				if mode == "unconfirmed" {
					publication = worktree.PublishedUnconfirmed
				} else if mode == "synced error" {
					publication = worktree.PublishedSynced
				}
				return worktree.PreferencesSaveResult{Publication: publication, NamespaceInitialized: true}, errors.New("secret\x1b[31m")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancel" {
				cancel()
			}
			out, err := b.Apply(ctx, r)
			if err == nil || out.Disposition != "unknown" || !out.Unconfirmed || out.ExitCode == 0 || strings.Contains(err.Error()+out.Diagnostic, "secret") {
				t.Fatal(out, err)
			}
			want := "not_published"
			if mode == "unconfirmed" {
				want = "unconfirmed"
			} else if mode == "synced error" {
				want = "synced"
			}
			if mode == "panic" {
				if out.SettingsEffects != nil {
					t.Fatal("panic retained invented effect evidence", out.SettingsEffects)
				}
			} else if out.SettingsEffects == nil || out.SettingsEffects.Publication != want || !out.SettingsEffects.NamespaceInitialized {
				t.Fatal(out.SettingsEffects)
			}
			history := b.Outcomes()
			if len(history) != 1 || !reflect.DeepEqual(history[0], out) {
				t.Fatal(history, out)
			}
			if out.SettingsEffects != nil {
				out.SettingsEffects.Publication = "mutation"
				if b.Outcomes()[0].SettingsEffects.Publication != want {
					t.Fatal("outcome aliases history")
				}
			}
			if _, err := b.Apply(ctx, r); err == nil {
				t.Fatal("automatically reusable after failure")
			}
		})
	}
}

func TestSettingsPanicAfterPublicationRetainsUnknownEffects(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	ctx := context.Background()
	svc := &settingsService{Engine: e}
	b.engine = svc
	s := readSettings(t, b, source)
	r := settingsPlacement(t, b, s, "")
	other := settingsPlacement(t, b, s, "")
	calls := 0
	svc.save = func(ctx context.Context, native worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
		calls++
		raw, err := e.SavePreferences(ctx, native)
		if err != nil || raw.Publication != worktree.PublishedSynced || !raw.NamespaceInitialized {
			t.Fatalf("real native save did not initialize and publish: %+v, %v", raw, err)
		}
		panic("secret post-publication failure")
	}
	out, err := b.Apply(ctx, r)
	if err == nil || out.Disposition != "unknown" || !out.Unconfirmed || out.ExitCode == 0 || out.SettingsEffects != nil ||
		out.SessionKey != r.Summary().SessionKey || strings.Contains(err.Error()+out.Diagnostic, "secret") {
		t.Fatal(out, err)
	}
	if history := b.Outcomes(); len(history) != 1 || !reflect.DeepEqual(history[0], out) {
		t.Fatal("panic outcome not retained", history, out)
	}
	if _, err := worktree.ObserveNamespace(ctx, e, source.SourceDir); err != nil {
		t.Fatal("published lifecycle metadata missing", err)
	}
	if data, err := os.ReadFile(r.Summary().Settings.DocumentPath); err != nil || string(data) != "{\"version\":1}\n" {
		t.Fatal("published document missing", string(data), err)
	}
	if !r.(*settingsReview).used || b.settingsCurrent(s.(*settingsSnapshot).generation) {
		t.Fatal("panic did not consume review and invalidate generation")
	}
	if _, err := b.PreparePlacement(ctx, s, ""); err == nil {
		t.Fatal("old snapshot accepted after panic")
	}
	for _, review := range []worktreebackend.Review{r, other} {
		if _, err := b.Apply(ctx, review); err == nil {
			t.Fatal("consumed or generation-stale review accepted")
		}
	}
	if calls != 1 || len(b.Outcomes()) != 1 {
		t.Fatal("panic caused retry or extra admission", calls, b.Outcomes())
	}
}

func TestSettingsLabelProjectionAndReadFences(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	ctx := context.Background()
	selection := backendAttachSelection(t, b, source.SourceDir, source.SourceDir)
	settingsSaved(t, b, settingsLabel(t, b, readSettings(t, b, source), selection, "native label"), true)
	inv, err := b.List(ctx, source.SourceDir)
	if err != nil || inv.LabelsError != "" || !reflect.DeepEqual(inv.Labels, map[string]string{selection.Checkout.Reference: "native label"}) {
		t.Fatal(inv, err)
	}
	svc := &settingsService{Engine: e}
	b.engine = svc
	svc.readLabels = func(ctx context.Context, source string) (worktree.PreferencesObservation, error) {
		o, err := e.ReadPresentationPreferences(ctx, source)
		// Model an admitted action spanning the read, even if that action fails.
		b.mu.Lock()
		b.generation++
		b.mu.Unlock()
		return o, err
	}
	inv, err = b.List(ctx, source.SourceDir)
	if err != nil || len(inv.Checkouts) == 0 || inv.Labels != nil || inv.LabelsError == "" {
		t.Fatal("read spanning mutation presented labels", inv, err)
	}
	if _, err := b.ReadSettings(ctx, source); err == nil {
		t.Fatal("settings read spanning mutation accepted")
	}
	svc.readLabels = func(context.Context, string) (worktree.PreferencesObservation, error) {
		return worktree.PreferencesObservation{}, errors.New("secret\x1b[31m")
	}
	inv, err = b.List(ctx, source.SourceDir)
	if err != nil || len(inv.Checkouts) == 0 || inv.LabelsError == "" || strings.Contains(inv.LabelsError, "secret") {
		t.Fatal("label error hid inventory or leaked error", inv, err)
	}
	// Unsupported optional capability does not break read-only inventory.
	b.engine = handlerFunc(e.Handle)
	if _, err := b.ReadSettings(ctx, source); err == nil {
		t.Fatal("unsupported preferences capability accepted")
	}
	if inv, err := b.List(ctx, source.SourceDir); err != nil || len(inv.Checkouts) == 0 || inv.LabelsError == "" {
		t.Fatal(inv, err)
	}
}

func TestSettingsExactSourceTargetAndSessionBounds(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	ctx := context.Background()
	s := readSettings(t, b, source)
	selection := backendAttachSelection(t, b, source.SourceDir, source.SourceDir)
	for _, mutate := range []func(*worktreebackend.Selection){
		func(s *worktreebackend.Selection) { s.SourceReference = strings.Repeat("f", 64) },
		func(s *worktreebackend.Selection) { s.SourceDir = filepath.Join(s.SourceDir, "subdirectory") },
		func(s *worktreebackend.Selection) { s.RepoID = "foreign" },
		func(s *worktreebackend.Selection) { s.CommonDir = filepath.Dir(s.CommonDir) },
		func(s *worktreebackend.Selection) { s.Checkout.Head = "changed" },
		func(s *worktreebackend.Selection) { s.Checkout.Available = false },
	} {
		wrong := selection
		mutate(&wrong)
		if _, err := b.PrepareLabel(ctx, s, wrong, "bad"); err == nil {
			t.Fatal("accepted stale source/target", wrong)
		}
	}
	r := settingsPlacement(t, b, s, "")
	b.mu.Lock()
	b.applying = true
	b.mu.Unlock()
	if _, err := b.Apply(ctx, r); err == nil {
		t.Fatal("concurrent apply admitted")
	}
	b.mu.Lock()
	b.applying = false
	b.outcomes = make([]worktreebackend.Outcome, worktreebackend.MaxSessionOutcomes)
	b.mu.Unlock()
	if _, err := b.Apply(ctx, r); err == nil || r.(*settingsReview).used {
		t.Fatal("capacity exhausted admission consumed review")
	}
	b.mu.Lock()
	b.outcomes = nil
	b.mu.Unlock()
	// A physical source replacement changes its ref even when the path is equal.
	old := source.SourceDir + "-old"
	if err := os.Rename(source.SourceDir, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(source.SourceDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(old, ".git"), filepath.Join(source.SourceDir, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReadSettings(ctx, source); err == nil {
		t.Fatal("stale physical source accepted")
	}
	if _, err := b.PreparePlacement(ctx, s, ""); err == nil {
		t.Fatal("snapshot rebased to replacement source")
	}
	if out, err := b.Apply(ctx, r); err == nil || out.Disposition != "unknown" {
		t.Fatal("review saved against replacement source", out, err)
	}
	if _, err := os.Lstat(e.StateRoot); !os.IsNotExist(err) {
		t.Fatal("stale source initialized state", err)
	}
}
