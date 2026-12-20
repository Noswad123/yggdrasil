//go:build linux || darwin

package worktreeui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

func settingsDrain(t *testing.T, ctx context.Context, backend Backend, m Model, effects []Effect) Model {
	t.Helper()
	for n := 0; len(effects) != 0; n++ {
		if len(effects) != 1 || n > 16 {
			t.Fatal("settings violated single-flight/bounded effect flow")
		}
		e := effects[0]
		var c Completion
		if preferencesEffect(e.Kind) {
			c = executePreferences(ctx, backend, e)
		} else {
			req, err := PrepareEffect(e)
			if err != nil {
				t.Fatal(err)
			}
			if e.Kind == PreviewCreate || e.Kind == PreviewRemove || recoveryPreview(e.Kind) {
				e.OperationID, e.AttemptID = req.OperationID, req.AttemptID
				if recoveryPreview(e.Kind) {
					e.RequestID = req.RequestID
				}
			}
			c = Completion{Effect: e, Response: backend.Handle(ctx, req)}
		}
		m, effects = Complete(m, c)
	}
	return m
}

func settingsStart(t *testing.T, ctx context.Context, engine worktree.Engine, source string) Model {
	t.Helper()
	m := NewModel(Options{SourceDir: source})
	m.PreferencesAvailable = true
	m, effects := Start(m)
	m = settingsDrain(t, ctx, engine, m, effects)
	if m.RepositorySource != source || len(m.Page.Items) == 0 {
		t.Fatal("native inventory did not load", m.Message)
	}
	return m
}

func settingsClick(t *testing.T, ctx context.Context, backend Backend, m Model, action Action) Model {
	t.Helper()
	m, effects := click(m, action)
	return settingsDrain(t, ctx, backend, m, effects)
}

func settingsEdit(m Model, field Field, value string) Model {
	m = focus(m, field)
	m, _ = Update(m, Input{Kind: ClearField})
	m, _ = Update(m, Input{Kind: Paste, Text: value})
	m, _ = Update(m, Input{Kind: ExitInsert})
	return m
}

func settingsContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func settingsAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected filesystem effect at %s: %v", path, err)
		}
	}
}

func TestSettingsPlacementReadReviewAndFirstSaveMetadataOnly(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	before := clone(m.Page)
	m.SourceInput = filepath.Join(base, "uncommitted")
	m = settingsClick(t, ctx, engine, m, ActionSettings)
	if !m.Settings.PlacementReady || !m.Settings.PresentationReady || !m.Settings.Placement.Expected().Absent || !m.Settings.Presentation.Expected().Absent || m.GetFocus().Field != PreferencesRootField {
		t.Fatal("read-only Settings did not expose explicit absent observations", m.Message)
	}
	choice := filepath.Join(base, "future-worktrees")
	m = settingsEdit(m, PreferencesRootField, choice)
	m = settingsClick(t, ctx, engine, m, ReviewPlacement)
	if m.Screen != SettingsReview || m.FrozenPreferences == nil || m.FrozenPreferences.DocumentKind != PlacementPreferences || m.FrozenPreferences.RootChoice != choice {
		t.Fatal("placement did not produce a separate bound preferences review", m.Message)
	}
	settingsAbsent(t, engine.StateRoot, engine.DataRoot, choice)
	m.Focus = 1
	next, effects := Update(m, Input{Kind: KeyEnter})
	if len(effects) != 0 || next.Busy || next.FrozenPreferences == nil {
		t.Fatal("Enter submitted Save")
	}
	for _, input := range []Input{{Kind: Paste, Text: "y"}, {Kind: Text, Text: "y"}, {Kind: EnterInsert}, {Kind: Paste, Text: "y"}} {
		next, effects = Update(next, input)
		if len(effects) != 0 || next.Busy {
			t.Fatal("text/paste/Insert admitted Save")
		}
	}
	m, effects = click(m, SavePreferences)
	if len(effects) != 1 || effects[0].Kind != SavePreferencesEffect || m.FrozenPreferences != nil || !m.Busy {
		t.Fatal("Save did not consume the frozen capability before admission")
	}
	if again, extra := click(m, SavePreferences); len(extra) != 0 || !again.Busy {
		t.Fatal("double Save queued work")
	}
	m = settingsDrain(t, ctx, engine, m, effects)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err != nil || m.PreferenceOutcome.Result.Publication != worktree.PublishedSynced || !m.PreferenceOutcome.Result.NamespaceInitialized || !m.LatestWasPreferences || !m.PlacementRootKnown || m.PlacementRoot != choice {
		t.Fatal("placement Save result not applied/retained", m.Message)
	}
	if m.Settings.PlacementReady || m.Settings.PresentationReady || m.Settings.Placement != nil || m.Settings.Presentation != nil {
		t.Fatal("Save retained reusable observations")
	}
	if _, effects := click(m, ReviewPlacement); len(effects) != 0 {
		t.Fatal("Save reused old observation without reload")
	}
	ns, err := worktree.ObserveNamespace(ctx, engine, repo)
	if err != nil {
		t.Fatal(err)
	}
	settingsAbsent(t, engine.DataRoot, choice, filepath.Join(ns.Root, "ui-preferences.json"), filepath.Join(ns.Root, "operations", "checkouts.json"))
	operations, err := os.ReadDir(filepath.Join(ns.Root, "operations"))
	if err != nil || len(operations) != 0 {
		t.Fatal("preferences Save allocated a native operation")
	}
	if !reflect.DeepEqual(before, m.Page) {
		t.Fatal("placement Save changed native inventory")
	}
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsClick(t, ctx, engine, m, Create)
	m = settingsEdit(m, BranchField, "future")
	m = settingsClick(t, ctx, engine, m, Preview)
	if m.Frozen == nil || m.Frozen.Plan.Path != filepath.Join(choice, filepath.Base(repo), "future") {
		t.Fatal("native create preview did not consume saved placement root", m.Message)
	}
	if _, err := os.Stat(repo); err != nil {
		t.Fatal("existing checkout moved", err)
	}
	settingsAbsent(t, choice, engine.DataRoot)
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsClick(t, ctx, engine, m, ActionSettings)
	m = settingsEdit(m, LabelField, "not part of placement Save")
	m = settingsEdit(m, PreferencesRootField, "")
	m = settingsClick(t, ctx, engine, m, ReviewPlacement)
	if m.FrozenPreferences == nil || !bytes.Equal(m.FrozenPreferences.ProposedBytes, []byte("{\"version\":1}\n")) {
		t.Fatal("empty root did not review explicit version-1 sibling default")
	}
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome.Err != nil || m.PlacementRoot != "" || !m.PlacementRootKnown || m.Settings.Label != "not part of placement Save" {
		t.Fatal("placement-only default Save lost independent label draft", m.Message)
	}
	settingsAbsent(t, filepath.Join(ns.Root, "ui-preferences.json"), engine.DataRoot, choice)
}

func TestSettingsLabelsOrdinaryGitReloadOrderAndOffPagePreservation(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	linked := filepath.Join(base, "ordinary-linked")
	fixtureGit(t, repo, "worktree", "add", "-b", "topic", linked)
	m := settingsStart(t, ctx, engine, repo)
	page := clone(m.Page)
	var mainRef, linkedRef string
	for _, row := range m.Page.Items {
		if row.CheckoutID != nil {
			t.Fatal("ordinary Git inventory unexpectedly has lifecycle UUID")
		}
		if row.Main {
			mainRef = row.CheckoutRef
		} else {
			linkedRef = row.CheckoutRef
		}
	}
	for _, target := range []struct{ ref, label string }{{mainRef, "Ordinary Main"}, {linkedRef, "Ordinary Linked"}} {
		m.Selected = UISelectionIndexByRef(m.VisibleRows(), target.ref)
		m = settingsClick(t, ctx, engine, m, ActionLabel)
		if m.GetFocus().Field != LabelField {
			t.Fatal("Label did not focus eligible ordinary Git target")
		}
		m = settingsEdit(m, LabelField, target.label)
		m = settingsClick(t, ctx, engine, m, ReviewPresentation)
		if m.FrozenPreferences == nil || m.FrozenPreferences.DocumentKind != PresentationPreferences {
			t.Fatal("presentation review unavailable", m.Message)
		}
		m = settingsClick(t, ctx, engine, m, SavePreferences)
		if m.PreferenceOutcome.Err != nil || m.PreferenceOutcome.Result.Publication != worktree.PublishedSynced {
			t.Fatal("label Save failed", m.Message)
		}
		m = settingsClick(t, ctx, engine, m, Back)
	}
	// Seed pre-existing off-page/stale data; the page is not global inventory.
	observation, err := engine.ReadPresentationPreferences(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	p, err := DecodeUIPreferences(observation.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	off, stale := preferenceTestRef(800), preferenceTestRef(900)
	p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: off, Label: "off-page"}, UIPreferenceEntry{CheckoutRef: stale, Label: "stale"})
	p.Order = []string{off, mainRef, stale, linkedRef}
	data, err := EncodeUIPreferences(p)
	if err != nil {
		t.Fatal(err)
	}
	r, err := engine.ReviewPresentationPreferences(ctx, observation, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := engine.SavePreferences(ctx, r); err != nil || result.Publication != worktree.PublishedSynced {
		t.Fatal("seed", err)
	}
	m.Selected = UISelectionIndexByRef(m.VisibleRows(), linkedRef)
	m = settingsClick(t, ctx, engine, m, Refresh)
	selected, ok := m.SelectedCheckout()
	if !ok || selected.CheckoutRef != linkedRef || !reflect.DeepEqual(m.UIPreferences, p) {
		t.Fatal("autoload lost labels/order or exact selection")
	}
	if !reflect.DeepEqual(page.Items, m.Page.Items) {
		t.Fatal("preference metadata changed physical inventory rows")
	}
	// Refresh may legitimately observe a new namespace-backed inventory revision.
	page = clone(m.Page)
	m = settingsClick(t, ctx, engine, m, MovePreferenceUp)
	if !reflect.DeepEqual(m.Settings.UIPreferences.Order, []string{off, linkedRef, stale, mainRef}) || m.Settings.UIPreferences.Entries[len(p.Entries)-1].Label != "stale" {
		t.Fatal("draft order lost off-page/stale data")
	}
	unchanged, err := engine.ReadPresentationPreferences(ctx, repo)
	if err != nil || !bytes.Equal(unchanged.Bytes(), data) {
		t.Fatal("J/K persisted without review/Save")
	}
	m = settingsClick(t, ctx, engine, m, ReviewPresentation)
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err != nil {
		t.Fatal("order Save failed", m.Message)
	}
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsEdit(m, SearchField, "ordinary linked")
	selected, ok = m.SelectedCheckout()
	if !ok || selected.CheckoutRef != linkedRef || len(m.VisibleRows()) != 1 {
		t.Fatal("display label search/selection failed")
	}
	refused, effects := click(m, MovePreferenceDown)
	if len(effects) != 0 || refused.Busy {
		t.Fatal("filtered order edit admitted work")
	}
	m = settingsEdit(m, SearchField, "")
	selected, ok = m.SelectedCheckout()
	if !ok || selected.CheckoutRef != linkedRef {
		t.Fatal("clearing search retargeted the selected row")
	}
	if !reflect.DeepEqual(page.Items, m.Page.Items) || page.Revision != m.Page.Revision || page.NextCursor != m.Page.NextCursor {
		t.Fatal("presentation edits changed native page identity")
	}
	ns, err := worktree.ObserveNamespace(ctx, engine, repo)
	if err != nil {
		t.Fatal(err)
	}
	settingsAbsent(t, engine.DataRoot, filepath.Join(ns.Root, "operations", "checkouts.json"), filepath.Join(ns.Root, "preferences.json"))
	reloaded := settingsStart(t, ctx, engine, repo)
	if !reflect.DeepEqual(reloaded.UIPreferences, m.UIPreferences) {
		t.Fatal("fresh UI did not project persisted preferences")
	}
}

func TestSettingsMalformedOrUnsupportedDocumentNeverOverwritten(t *testing.T) {
	for _, text := range []string{`{"version":2,"entries":[],"order":[]}`, `{"version":1,"entries":null,"order":[]}`, `{"version":1,"entries":[],"order":[],"unknown":true}`, `{"version":1,"entries":[{"checkout_ref":"bad","label":"x"}],"order":[]}`} {
		t.Run(text, func(t *testing.T) {
			_, repo, engine := ownedFixture(t)
			ctx := settingsContext(t)
			o, err := engine.ReadPresentationPreferences(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			data, err := EncodeUIPreferences(DefaultUIPreferences())
			if err != nil {
				t.Fatal(err)
			}
			r, err := engine.ReviewPresentationPreferences(ctx, o, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := engine.SavePreferences(ctx, r); err != nil {
				t.Fatal(err)
			}
			ns, err := worktree.ObserveNamespace(ctx, engine, repo)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(ns.Root, "ui-preferences.json")
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			m := settingsStart(t, ctx, engine, repo)
			if m.UIPreferencesError == "" || len(m.VisibleRows()) != 1 || len(m.UIPreferences.Entries) != 0 {
				t.Fatal("bad autoload hid native inventory or silently adopted defaults")
			}
			m = settingsClick(t, ctx, engine, m, ActionLabel)
			if m.Settings.PresentationReady || m.Settings.Presentation != nil {
				t.Fatal("malformed document exposed editable authority")
			}
			for _, action := range []Action{ReviewPresentation, SavePreferences} {
				if _, effects := click(m, action); len(effects) != 0 {
					t.Fatal("malformed document admitted review/Save")
				}
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != text {
				t.Fatal("malformed/future document normalized or overwritten")
			}
		})
	}
}

func TestSettingsOpaqueCapabilitiesSurviveAllSnapshotWrappers(t *testing.T) {
	_, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "immutable label")
	m, effects := click(m, ReviewPresentation)
	c := executePreferences(ctx, engine, effects[0])
	if c.Err != nil || c.Settings.Frozen == nil {
		t.Fatal("review", c.Err)
	}
	copyCompletion := clone(c)
	if !reflect.DeepEqual(copyCompletion, c) {
		t.Fatal("Completion snapshot lost opaque review/observations")
	}
	m, _ = Complete(m, copyCompletion)
	copyModel := clone(m)
	if !reflect.DeepEqual(copyModel, m) || copyModel.Settings.Presentation == nil || copyModel.FrozenPreferences == nil {
		t.Fatal("Model snapshot lost opaque capabilities")
	}
	copyModel.FrozenPreferences.ProposedBytes[0] = '!'
	copyModel.Settings.TouchedRefs[0] = preferenceTestRef(999)
	if m.FrozenPreferences.ProposedBytes[0] != '{' || m.Settings.TouchedRefs[0] == preferenceTestRef(999) {
		t.Fatal("mutable metadata aliases Model snapshot")
	}
	methodBytes := m.FrozenPreferences.Review.ProposedBytes()
	methodRefs := m.FrozenPreferences.Review.TouchedRefs()
	methodBytes[0], methodRefs[0] = '!', preferenceTestRef(888)
	if m.FrozenPreferences.Review.ProposedBytes()[0] != '{' || m.FrozenPreferences.Review.TouchedRefs()[0] == preferenceTestRef(888) {
		t.Fatal("opaque review exposes mutable authority")
	}
	m, effects = click(m, SavePreferences)
	copyEffect := clone(effects[0])
	copyWrapper := clone(*copyEffect.Settings)
	copyEffect.Settings = &copyWrapper
	if !validFrozenPreferences(copyEffect) {
		t.Fatal("Effect/SettingsEffect snapshots lost process-local authority")
	}
	copyResult := clone(*copyCompletion.Settings)
	if !reflect.DeepEqual(copyResult, *c.Settings) {
		t.Fatal("SettingsResult snapshot lost opaque authority")
	}
	save := executePreferences(ctx, engine, copyEffect)
	if save.Err != nil || save.Settings.SaveResult.Publication != worktree.PublishedSynced {
		t.Fatal("cloned review could not save", save.Err)
	}
	m, _ = Complete(m, save)
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	draft := clone(m.Settings)
	if !reflect.DeepEqual(draft, m.Settings) {
		t.Fatal("SettingsDraft snapshot lost opaque observation")
	}
	expected := draft.Presentation.Expected()
	expected.State.Data[0] = '!'
	draft.Presentation.Bytes()[0] = '!'
	if draft.Presentation.Bytes()[0] != '{' || m.Settings.Presentation.Bytes()[0] != '{' {
		t.Fatal("observed bytes alias mutable callers")
	}
	if _, err := engine.ReviewPresentationPreferences(ctx, *draft.Presentation, m.Settings.Presentation.Bytes(), []string{m.Settings.SelectedRef}); err != nil {
		t.Fatal("cloned observation lost scope", err)
	}
}

func TestSettingsStaleReviewCompletionsCannotExposeSave(t *testing.T) {
	_, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "reviewed label")
	m, effects := click(m, ReviewPresentation)
	c := executePreferences(ctx, engine, effects[0])
	if c.Err != nil || c.Settings.Frozen == nil {
		t.Fatal(c.Err)
	}
	for name, change := range map[string]func(*Model, *Completion){
		"draft revision":                func(m *Model, _ *Completion) { m.FormRevision++ },
		"source generation":             func(m *Model, _ *Completion) { m.SourceGeneration++ },
		"selected physical replacement": func(m *Model, _ *Completion) { m.Page.Items[0].CheckoutRef = preferenceTestRef(999) },
		"selected target":               func(m *Model, _ *Completion) { m.Settings.SelectedRef = preferenceTestRef(999) },
		"proposal":                      func(_ *Model, c *Completion) { c.Settings.Frozen.ProposedBytes[0] = '!' },
		"expected metadata":             func(_ *Model, c *Completion) { c.Settings.Frozen.Expected.Absent = false },
		"document substitution":         func(_ *Model, c *Completion) { c.Settings.Frozen.DocumentKind = PlacementPreferences },
		"ref substitution":              func(_ *Model, c *Completion) { c.Settings.Frozen.TouchedRefs[0] = preferenceTestRef(999) },
		"root substitution":             func(_ *Model, c *Completion) { c.Settings.Frozen.RootChoice = "/other-root" },
		"effect choices":                func(_ *Model, c *Completion) { c.Effect.Settings.Draft.Label = "substitute" },
	} {
		t.Run(name, func(t *testing.T) {
			n, completion := clone(m), clone(c)
			change(&n, &completion)
			n, next := Complete(n, completion)
			if len(next) != 0 || n.FrozenPreferences != nil {
				t.Fatal("stale/substituted completion exposed Save")
			}
			if _, save := click(n, SavePreferences); len(save) != 0 {
				t.Fatal("stale review admitted Save")
			}
		})
	}
	settingsAbsent(t, engine.StateRoot, engine.DataRoot)
	m, _ = Complete(m, c)
	replaced := clone(m)
	replaced.Page.Items[0].CheckoutRef = preferenceTestRef(999)
	replaced, save := click(replaced, SavePreferences)
	if len(save) != 0 || replaced.FrozenPreferences != nil {
		t.Fatal("physical target change retained/admitted old Save capability")
	}
	for _, field := range []Field{LabelField, PreferencesRootField, SourceField, SearchField} {
		n := clone(m)
		n.setText(field, "changed")
		if n.FrozenPreferences != nil || n.Screen == SettingsReview {
			t.Fatal("field edit retained review", field)
		}
	}
}

func TestSettingsStalePhysicalMetadataSaveFailureRetainedWithoutRetry(t *testing.T) {
	_, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "reviewed")
	m = settingsClick(t, ctx, engine, m, ReviewPresentation)
	// An independent placement Save changes the original metadata expectations.
	o, err := engine.ReadPlacementPreferences(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	r, err := engine.ReviewPlacementPreferences(ctx, o, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.SavePreferences(ctx, r); err != nil {
		t.Fatal(err)
	}
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err == nil || m.PreferenceOutcome.Result.Publication != worktree.NotPublished || !m.LatestWasPreferences || len(m.UIPreferences.Entries) != 0 {
		t.Fatal("stale metadata Save was applied or lost", m.Message)
	}
	if m.Settings.PresentationReady || m.FrozenPreferences != nil {
		t.Fatal("failed Save kept replayable authority")
	}
	for _, action := range []Action{SavePreferences, ReviewPresentation} {
		if _, effects := click(m, action); len(effects) != 0 {
			t.Fatal("failed/unconfirmed Save automatically retried")
		}
	}
}

func TestSettingsUnconfirmedSaveNeverAppliesOrRetries(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionSettings)
	m = settingsEdit(m, PreferencesRootField, filepath.Join(base, "not-confirmed"))
	m = settingsClick(t, ctx, engine, m, ReviewPlacement)
	m, effects := click(m, SavePreferences)
	backend := preferencesTestBackend{Backend: engine, save: func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
		return worktree.PreferencesSaveResult{Publication: worktree.PublishedUnconfirmed, NamespaceInitialized: true}, errors.New("sync unconfirmed")
	}}
	m = settingsDrain(t, ctx, backend, m, effects)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Result.Publication != worktree.PublishedUnconfirmed || !m.PreferenceOutcome.Result.NamespaceInitialized || m.PreferenceOutcome.Err == nil || m.Settings.PlacementReady || m.FrozenPreferences != nil || m.PlacementRoot != "" {
		t.Fatal("unconfirmed publication not retained as uncertain")
	}
	if _, again := click(m, SavePreferences); len(again) != 0 {
		t.Fatal("unconfirmed Save was replayed")
	}
}

func TestSettingsChangedPhysicalDocumentCannotBeOverwrittenByOldReview(t *testing.T) {
	_, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "original")
	m = settingsClick(t, ctx, engine, m, ReviewPresentation)
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err != nil {
		t.Fatal("initial Save", m.Message)
	}
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "must not overwrite")
	m = settingsClick(t, ctx, engine, m, ReviewPresentation)
	if m.FrozenPreferences == nil || m.FrozenPreferences.Expected.Absent {
		t.Fatal("review has no original physical document expectation")
	}
	ns, err := worktree.ObserveNamespace(ctx, engine, repo)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ns.Root, "ui-preferences.json")
	changed := append(append([]byte(nil), m.FrozenPreferences.Expected.State.Data...), ' ')
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome.Err == nil || m.PreferenceOutcome.Result.Publication != worktree.NotPublished || m.DisplayLabel(m.Page.Items[0]) != "original" {
		t.Fatal("old review overwrote changed physical metadata", m.Message)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, changed) {
		t.Fatal("failed Save changed the newer physical document")
	}
}

func TestSettingsReplacedPhysicalTargetRefCannotSaveOrAdoptLabel(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	linked, moved := filepath.Join(base, "linked"), filepath.Join(base, "moved-old-checkout")
	fixtureGit(t, repo, "worktree", "add", "-b", "topic", linked)
	m := settingsStart(t, ctx, engine, repo)
	ref := ""
	for _, row := range m.Page.Items {
		if row.Path == linked {
			ref = row.CheckoutRef
		}
	}
	if ref == "" {
		t.Fatal("missing linked physical target")
	}
	m.Selected = UISelectionIndexByRef(m.VisibleRows(), ref)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "old target label")
	m = settingsClick(t, ctx, engine, m, ReviewPresentation)
	if m.FrozenPreferences == nil {
		t.Fatal("target review", m.Message)
	}
	// Keep the old physical directory/admin alive so inode reuse cannot make
	// the new checkout look like the originally observed physical checkout.
	fixtureGit(t, repo, "worktree", "move", linked, moved)
	fixtureGit(t, repo, "worktree", "add", "-b", "replacement", linked)
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err == nil || m.PreferenceOutcome.Result.Publication != worktree.NotPublished {
		t.Fatal("replaced physical target accepted old review", m.Message)
	}
	settingsAbsent(t, engine.StateRoot, engine.DataRoot)
	m = settingsClick(t, ctx, engine, m, Back)
	m = settingsClick(t, ctx, engine, m, Refresh)
	for _, row := range m.Page.Items {
		if row.Path == linked && (row.CheckoutRef == ref || m.DisplayLabel(row) != "") {
			t.Fatal("replacement adopted old physical identity or label")
		}
	}
}

func TestSettingsFreshReadRestoresRootKnowledgeAfterUncertainSave(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	oldRoot := filepath.Join(base, "confirmed-root")
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionSettings)
	m = settingsEdit(m, PreferencesRootField, oldRoot)
	m = settingsClick(t, ctx, engine, m, ReviewPlacement)
	m = settingsClick(t, ctx, engine, m, SavePreferences)
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err != nil || !m.PlacementRootKnown || m.PlacementRoot != oldRoot {
		t.Fatal("initial confirmed root was not known", m.Message)
	}
	for _, test := range []struct {
		name        string
		publication worktree.Publication
		err         error
	}{
		{"unconfirmed without error", worktree.PublishedUnconfirmed, nil},
		{"unconfirmed with error", worktree.PublishedUnconfirmed, errors.New("sync unconfirmed")},
		{"synced with error", worktree.PublishedSynced, errors.New("close failed")},
		{"not published", worktree.NotPublished, errors.New("observation changed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			m = settingsClick(t, ctx, engine, m, Back)
			m = settingsClick(t, ctx, engine, m, ActionSettings)
			m = settingsEdit(m, PreferencesRootField, filepath.Join(base, "unconfirmed-new-root"))
			m = settingsClick(t, ctx, engine, m, ReviewPlacement)
			var effects []Effect
			m, effects = click(m, SavePreferences)
			saves := 0
			backend := preferencesTestBackend{Backend: engine, save: func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
				saves++
				return worktree.PreferencesSaveResult{Publication: test.publication}, test.err
			}}
			m = settingsDrain(t, ctx, backend, m, effects)
			if saves != 1 || m.PlacementRootKnown || m.PreferenceOutcome == nil || m.PreferenceOutcome.Err == nil {
				t.Fatal("uncertain/failed Save kept old root knowledge", m.Message)
			}
			callID := m.PreferenceOutcome.CallID
			m = settingsClick(t, ctx, engine, m, Back)
			m = settingsClick(t, ctx, engine, m, ActionSettings)
			if !m.PlacementRootKnown || m.PlacementRoot != oldRoot || m.Settings.Root != oldRoot || !m.Settings.PlacementReady || saves != 1 {
				t.Fatal("fresh settings read failed to restore actually observed root", m.Message)
			}
			if m.PreferenceOutcome.CallID != callID || m.PreferenceOutcome.Err == nil {
				t.Fatal("fresh read erased retained Save failure")
			}
		})
	}
}
