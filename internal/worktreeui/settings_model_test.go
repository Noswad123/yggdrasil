package worktreeui

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

func settingsModel() Model {
	m := NewModel(Options{SourceDir: "/repo"})
	m.RepositorySource = m.SourceDir
	m.PreferencesAvailable = true
	m.Page = worktree.Page{Items: []worktree.Checkout{preferenceTestRow(1), preferenceTestRow(2)}, Revision: "native", Total: 900, NextCursor: "opaque"}
	m.Page.Items[0].Main = true
	return m
}

func TestSettingsOptionalServiceAndReadOnlyAutoload(t *testing.T) {
	for _, available := range []bool{false, true} {
		m := NewModel(Options{SourceDir: "/repo"})
		if m.PreferencesAvailable {
			t.Fatal("pure NewModel opted into service effects")
		}
		m.PreferencesAvailable = available
		m, effects := m.start(Effect{Kind: LoadPage})
		m, effects = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Repository: &worktree.Repository{SourceDir: "/repo"}, Page: &worktree.Page{Items: []worktree.Checkout{preferenceTestRow(1)}}}})
		if available {
			if len(effects) != 1 || effects[0].Kind != LoadUIPreferences || effects[0].SourceDir != "/repo" {
				t.Fatal("native page did not request read-only UI preferences")
			}
		} else if len(effects) != 0 || m.Busy {
			t.Fatal("legacy backend gained hidden preference effects")
		}
	}
	m := settingsModel()
	m.PreferencesAvailable = false
	next, effects := click(m, ActionSettings)
	if len(effects) != 0 || next.Busy || next.Message != ErrPreferencesUnavailable.Error() {
		t.Fatal("unsupported backend did not report unavailability honestly")
	}
	m = settingsModel()
	m.SourceInput = "/uncommitted-input"
	next, effects = click(m, ActionSettings)
	if len(effects) != 1 || effects[0].Kind != LoadSettings || effects[0].SourceDir != "/repo" || next.Settings.SourceDir != "/repo" || next.Screen != ScreenSettingsForm {
		t.Fatal("Settings used editable source input rather than committed repository")
	}
	if !reflect.DeepEqual(m.Page, next.Settings.NativePage) {
		t.Fatal("Settings did not capture the unfiltered native page")
	}
	next.Settings.NativePage.Items[0].Path = "detached"
	if m.Page.Items[0].Path == "detached" {
		t.Fatal("Settings page aliases inventory")
	}
}

func TestSettingsProjectionPreservesExactSelectionAndSourceIsolation(t *testing.T) {
	m := settingsModel()
	a, b := m.Page.Items[0], m.Page.Items[1]
	m.UIPreferences.Entries = []UIPreferenceEntry{{CheckoutRef: a.CheckoutRef, Label: "first display"}, {CheckoutRef: b.CheckoutRef, Label: "second display"}}
	m.UIPreferences.Order = []string{b.CheckoutRef, a.CheckoutRef}
	m.Selected = 1 // a, after preference projection.
	before := clone(m)
	m = focus(m, SearchField)
	m, _ = Update(m, Input{Kind: Text, Text: "first display"})
	row, ok := m.SelectedCheckout()
	if !ok || row.CheckoutRef != a.CheckoutRef || m.Selected != 0 || !reflect.DeepEqual(m.Page, before.Page) {
		t.Fatal("search retargeted selection or mutated native page")
	}
	m, _ = Update(m, Input{Kind: ClearField})
	row, ok = m.SelectedCheckout()
	if !ok || row.CheckoutRef != a.CheckoutRef || m.Selected != 1 {
		t.Fatal("clearing search lost actual selected physical ref")
	}
	m, _ = Update(m, Input{Kind: Text, Text: "no match"})
	if _, ok := m.SelectedCheckout(); ok {
		t.Fatal("absent search selection still authorizes a row")
	}
	m.InputMode, m.Search = NormalMode, ""
	m.PreferenceOutcome = &PreferencesOutcome{SourceDir: "/repo", CallID: 7, Err: errors.New("old Save failure")}
	m.LatestWasPreferences = true
	m.SourceInput = "/other"
	m, _ = click(m, UseSource)
	if len(m.UIPreferences.Entries) != 0 || len(m.UIPreferences.Order) != 0 || m.RepositorySource != "" || m.FrozenPreferences != nil || m.PlacementRootKnown {
		t.Fatal("source switch adopted previous repository preferences")
	}
	if m.PreferenceOutcome == nil || m.PreferenceOutcome.Err == nil || !m.LatestWasPreferences {
		t.Fatal("source switch discarded independently retained Save outcome")
	}
}

func TestSettingsDraftEditsAreDetachedAndNeverPersist(t *testing.T) {
	m := settingsModel()
	m.Screen = ScreenSettingsForm
	m.Settings = SettingsDraft{SourceDir: m.SourceDir, SourceGeneration: m.SourceGeneration, NativePage: clone(m.Page), SelectedRef: m.Page.Items[0].CheckoutRef,
		Root: "/future", PlacementReady: true, PresentationReady: true, UIPreferences: DefaultUIPreferences()}
	before := clone(m)
	m = focus(m, LabelField)
	m, effects := Update(m, Input{Kind: Paste, Text: "ordinary main"})
	if len(effects) != 0 || m.Busy || m.Settings.Label != "ordinary main" || m.Settings.Root != "/future" || m.DisplayLabel(m.Page.Items[0]) != "" {
		t.Fatal("label draft persisted, lost root draft, or changed committed projection")
	}
	if before.Settings.Label != "" || len(before.Settings.UIPreferences.Entries) != 0 {
		t.Fatal("draft edit mutated its input snapshot")
	}
	m, effects = click(m, MovePreferenceDown)
	if len(effects) != 0 || m.Busy || len(m.Settings.UIPreferences.Order) != 2 || !reflect.DeepEqual(m.Page, before.Page) {
		t.Fatal("order edit did not remain a pure native-page draft")
	}
	m, effects = click(m, DiscardSelectedPreference)
	if len(effects) != 0 || m.Settings.Label != "" || len(m.Settings.UIPreferences.Entries) != 1 || len(m.Settings.UIPreferences.Order) != 1 || m.Settings.Root != "/future" {
		t.Fatal("discard changed more than the selected ref's presentation entry")
	}
	m.Settings.Search, m.Search = "topic", "topic"
	before = clone(m)
	m, effects = click(m, MovePreferenceUp)
	if len(effects) != 0 || !reflect.DeepEqual(m.Settings.UIPreferences, before.Settings.UIPreferences) || !strings.Contains(m.Message, "unfiltered") {
		t.Fatal("filtered order edit was not refused")
	}
	// A readiness flag without an opaque observation cannot authorize review.
	m, effects = click(m, ReviewPresentation)
	if len(effects) != 0 || m.Busy {
		t.Fatal("nil protected-authority fallback exposed a review")
	}
}

func TestSettingsFailedAutoloadRemapsSelectionBeforeDroppingProjection(t *testing.T) {
	m := settingsModel()
	a, b := m.Page.Items[0].CheckoutRef, m.Page.Items[1].CheckoutRef
	m.UIPreferences.Entries = []UIPreferenceEntry{{CheckoutRef: a}, {CheckoutRef: b}}
	m.UIPreferences.Order = []string{b, a}
	m.Selected = 0
	m, effects := m.start(Effect{Kind: LoadUIPreferences})
	m, _ = Complete(m, Completion{Effect: effects[0], Err: errors.New("read timed out")})
	selected, ok := m.SelectedCheckout()
	if !ok || selected.CheckoutRef != b || m.Selected != 1 || m.UIPreferencesError == "" {
		t.Fatal("failed read retargeted selection while dropping old projection")
	}
}

func TestSettingsOutcomeRetentionAndLatestWriteInterleaving(t *testing.T) {
	m := settingsModel()
	admitFailure := func(m Model, call uint64, err error) Model {
		e := Effect{Kind: SavePreferencesEffect, CallID: call, SourceDir: "/original-source", SourceGeneration: 1,
			Settings: &SettingsEffect{DocumentKind: PresentationPreferences}}
		m.Pending, m.Busy = &e, true
		m.SourceDir, m.SourceGeneration, m.Closing = "/new-source", 5, true
		next, effects := Complete(m, Completion{Effect: e, Settings: &SettingsResult{SaveResult: worktree.PreferencesSaveResult{Publication: worktree.PublishedUnconfirmed, NamespaceInitialized: true}}, Err: err})
		if len(effects) != 0 || next.Busy || next.PreferenceOutcome == nil || next.PreferenceOutcome.SourceDir != "/original-source" || next.PreferenceOutcome.CallID != call || !next.PreferenceOutcome.Result.NamespaceInitialized || !next.LatestWasPreferences {
			t.Fatal("matched admitted Save outcome lost after source change/close")
		}
		return next
	}
	failure := errors.New("uncertain Save")
	m = admitFailure(m, 10, failure)
	if !errors.Is(m.PreferenceOutcome.Err, failure) {
		t.Fatal("Save error was lost by Model clone")
	}
	old := Completion{Effect: Effect{Kind: SavePreferencesEffect, CallID: 10}, Settings: &SettingsResult{SaveResult: worktree.PreferencesSaveResult{Publication: worktree.PublishedSynced}}}
	m = admitFailure(m, 11, errors.New("new failure"))
	m, _ = Complete(m, old)
	if m.PreferenceOutcome.CallID != 11 || m.PreferenceOutcome.Err.Error() != "new failure" {
		t.Fatal("old success masked new failure")
	}
	plan := worktree.Plan{Action: "create", SourceDir: "/native-source"}
	e := Effect{Kind: ApplyPlan, CallID: 12, SourceDir: "/native-source", Plan: &plan}
	m.Pending, m.Busy = &e, true
	m, _ = Complete(m, Completion{Effect: e, Err: errors.New("native Apply failed")})
	if m.LatestWasPreferences || m.LatestMutation == nil || m.PreferenceOutcome.CallID != 11 {
		t.Fatal("native Apply did not become latest without deleting preference history")
	}
	m = admitFailure(m, 13, failure)
	summary := clone(ExitSummary{PreferenceOutcome: m.PreferenceOutcome, LatestWasPreferences: m.LatestWasPreferences, LatestMutation: m.LatestMutation})
	if !summary.LatestWasPreferences || !errors.Is(summary.PreferenceOutcome.Err, failure) || summary.LatestMutation == nil {
		t.Fatal("exit snapshot lost latest preferences status or native outcome")
	}
}

func TestSettingsUncertainOrFailedSaveInvalidatesPlacementKnowledge(t *testing.T) {
	for _, kind := range []PreferencesDocumentKind{PlacementPreferences, PresentationPreferences} {
		for _, result := range []struct {
			name        string
			publication worktree.Publication
			err         error
		}{
			{"not published", worktree.NotPublished, nil},
			{"unconfirmed", worktree.PublishedUnconfirmed, nil},
			{"unconfirmed error", worktree.PublishedUnconfirmed, errors.New("sync failed")},
			{"synced with error", worktree.PublishedSynced, errors.New("close failed")},
			{"unsupported publication", worktree.Publication(255), nil},
		} {
			t.Run(string(kind)+"/"+result.name, func(t *testing.T) {
				m := settingsModel()
				m.PlacementRoot, m.PlacementRootKnown = "/old-confirmed-root", true
				e := Effect{Kind: SavePreferencesEffect, CallID: 20, SourceDir: m.SourceDir, SourceGeneration: m.SourceGeneration,
					Settings: &SettingsEffect{DocumentKind: kind}}
				m.Pending, m.Busy = &e, true
				before := clone(m)
				n, effects := Complete(m, Completion{Effect: e, Settings: &SettingsResult{SaveResult: worktree.PreferencesSaveResult{Publication: result.publication}}, Err: result.err})
				if n.PlacementRootKnown || n.PlacementRoot != before.PlacementRoot || len(effects) != 0 || n.PreferenceOutcome == nil || n.PreferenceOutcome.Err == nil {
					t.Fatal("uncertain/failed Save retained authoritative old placement root")
				}
				if !m.PlacementRootKnown || !reflect.DeepEqual(m, before) {
					t.Fatal("Save completion mutated its input snapshot")
				}
				// An old source's Save must not clear or adopt another source's root.
				m.SourceDir, m.RepositorySource, m.SourceGeneration = "/other", "/other", m.SourceGeneration+1
				m.PlacementRoot = "/other-confirmed-root"
				n, _ = Complete(m, Completion{Effect: e, Settings: &SettingsResult{SaveResult: worktree.PreferencesSaveResult{Publication: result.publication}}, Err: result.err})
				if !n.PlacementRootKnown || n.PlacementRoot != "/other-confirmed-root" {
					t.Fatal("old source completion changed current source placement knowledge")
				}
			})
		}
	}
}

func TestSettingsFailedOrStaleReadInvalidatesPlacementKnowledge(t *testing.T) {
	for _, mode := range []string{"read error", "missing result", "placement error", "stale draft"} {
		t.Run(mode, func(t *testing.T) {
			m := settingsModel()
			m.PlacementRoot, m.PlacementRootKnown = "/old-root", true
			m, effects := click(m, ActionSettings)
			c := Completion{Effect: effects[0]}
			switch mode {
			case "read error":
				c.Err = errors.New("read failed")
			case "placement error":
				c.Settings = &SettingsResult{PlacementError: "observation changed"}
			case "stale draft":
				m.FormRevision++
				c.Settings = &SettingsResult{}
			}
			n, next := Complete(m, c)
			if n.PlacementRootKnown || len(next) != 0 {
				t.Fatal("failed/stale settings read retained known old placement root")
			}
			m.SourceDir, m.RepositorySource, m.SourceGeneration = "/other", "/other", m.SourceGeneration+1
			m.PlacementRoot = "/other-root"
			n, _ = Complete(m, c)
			if !n.PlacementRootKnown || n.PlacementRoot != "/other-root" {
				t.Fatal("old source read changed current source placement knowledge")
			}
		})
	}
}
