package worktreeui

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

func settingsRenderModel() Model {
	m := settingsModel()
	m.Screen = ScreenSettingsForm
	m.Settings = SettingsDraft{SourceDir: m.SourceDir, SourceGeneration: m.SourceGeneration,
		NativePage: clone(m.Page), SelectedRef: m.Page.Items[0].CheckoutRef,
		PlacementReady: true, PresentationReady: true, Root: "/future", UIPreferences: DefaultUIPreferences()}
	m.PlacementRootKnown, m.PlacementRoot = true, "/current"
	return m
}

func settingsRenderReview() Model {
	m := settingsRenderModel()
	m.Screen = SettingsReview
	m.FrozenPreferences = &FrozenPrefsReview{SourceDir: m.SourceDir, SourceGeneration: m.SourceGeneration,
		DraftRevision: m.FormRevision, SelectedRef: m.Settings.SelectedRef, DocumentKind: PlacementPreferences,
		Expected: worktree.PreferencesExpected{Absent: true}, RootChoice: m.Settings.Root, WorktreeRoot: "/future",
		ProposedBytes: []byte(`{"version":1,"worktree_root":"/future"}`)}
	return m
}

func settingsBodyText(m Model, width, height int) string {
	first := Render(m, width, height, 0)
	var b strings.Builder
	for offset := 0; offset <= first.MaxScroll; offset++ {
		f := Render(m, width, height, offset)
		rows := strings.Split(frameText(f), "\n")
		if offset == first.MaxScroll {
			b.WriteString(strings.Join(rows[3:f.Height-2], ""))
		} else {
			b.WriteString(rows[3])
		}
	}
	return b.String()
}

func TestSettingsRenderFormScopeReadinessAndBounds(t *testing.T) {
	m := settingsRenderModel()
	m.Settings.Label = "main label"
	m.Settings.PlacementError = "placement refused"
	m.Settings.PresentationError = "presentation refused"
	m.Settings.TouchedRefs = []string{m.Settings.SelectedRef}
	before := clone(m)
	for _, size := range [][2]int{{24, 8}, {40, 12}, {80, 24}, {120, 30}} {
		body := settingsBodyText(m, size[0], size[1])
		for _, want := range []string{"CURRENT repository source", "/repo", "backend-managed", "Current root: /current", "Draft root: /future", "sibling default", "Future creations ONLY", "moves nothing", "placement refused", "presentation refused", "Exact ref:", m.Settings.SelectedRef, "Git path:", "PAGE-LOCAL ORDER", "Off-page entries preserved", "not inferred stale", "private config/store and Git untouched", "No Save all transaction"} {
			// Remove wrapping whitespace from both sides, preserving all text.
			normalize := func(s string) string { return strings.Join(strings.Fields(s), "") }
			if !strings.Contains(normalize(body), normalize(want)) {
				t.Errorf("%v missing %q", size, want)
			}
		}
		first := Render(m, size[0], size[1], 0)
		seen := map[Control]bool{}
		for offset := 0; offset <= first.MaxScroll; offset++ {
			f := Render(m, size[0], size[1], offset)
			for _, hit := range f.hits {
				if hit.x < 0 || hit.x+hit.width > f.Width || (hit.input.Kind == ClickAction && hit.y != 0) || (hit.input.Kind != ClickAction && (hit.y < 3 || hit.y >= f.Height-2)) {
					t.Fatal("settings hit outside its header/body surface", hit)
				}
				seen[Control{Field: hit.input.Field, Action: hit.input.Action}] = true
			}
		}
		for i, c := range m.Controls() {
			if c.Action != "" {
				focused := m
				focused.Focus = i
				for _, hit := range Render(focused, size[0], size[1], 0).hits {
					seen[Control{Field: hit.input.Field, Action: hit.input.Action}] = true
				}
			}
			if !seen[c] {
				t.Error("control unreachable by scrolling", size, c)
			}
		}
	}
	if !reflect.DeepEqual(m, before) {
		t.Fatal("render mutated settings or native page")
	}
	m.Settings.PlacementReady, m.Settings.PresentationReady = false, false
	for _, hit := range Render(m, 120, 30, 0).hits {
		if hit.input.Action != Back {
			t.Fatal("unready settings exposed editing", hit)
		}
	}
}

func TestSettingsRenderReviewMetadataOnlyAndPublicDetails(t *testing.T) {
	m := settingsRenderReview()
	for _, size := range [][2]int{{24, 8}, {40, 12}, {120, 30}} {
		body := settingsBodyText(m, size[0], size[1])
		normalize := func(s string) string { return strings.Join(strings.Fields(s), "") }
		for _, want := range []string{"ONE placement document", "not Save all", "Old root: /current", "New root: /future", "Future creations ONLY", "even on failure", "root-pin metadata", "Private config/store untouched", "no native Git Apply"} {
			if !strings.Contains(normalize(body), normalize(want)) {
				t.Error("missing review safety disclosure", size, want)
			}
		}
		f := Render(m, size[0], size[1], 0)
		if !strings.Contains(frameText(f), "y Save | n/Esc Back") || !strings.Contains(frameText(f), "Enter NEVER saves") {
			t.Fatal("missing fixed settings review footer", size)
		}
		found := 0
		for _, hit := range f.hits {
			if hit.input.Action == Apply {
				t.Fatal("preferences exposed native Apply")
			}
			if hit.input.Action == SavePreferences {
				found++
				if hit.y != 0 || f.cells[hit.y*f.Width+hit.x].tone != toneControl {
					t.Fatal("metadata Save not visible/Mauve")
				}
			}
		}
		if found != 1 {
			t.Fatal("Save must have exactly one header mouse target", found)
		}
	}
	m.PlacementRootKnown = false
	if !strings.Contains(settingsBodyText(m, 120, 30), "Old root: unknown") {
		t.Fatal("unknown old root presented as committed actual root")
	}
	m.ShowDetails = true
	body := settingsBodyText(m, 120, 30)
	if !strings.Contains(body, "ORIGINAL DOCUMENT") || !strings.Contains(body, "PROPOSED DOCUMENT") || !strings.Contains(body, `"worktree_root":"/future"`) || strings.Contains(body, `"Review"`) {
		t.Fatal("public byte details missing or opaque review serialized")
	}
}

func TestSettingsPrimaryLayoutAndBottomMetadata(t *testing.T) {
	for _, m := range []Model{settingsRenderModel(), settingsRenderReview()} {
		for _, size := range [][2]int{{80, 24}, {120, 30}} {
			f := Render(m, size[0], size[1], 0)
			rows := strings.Split(frameText(f), "\n")
			if f.BodyHeight != f.Height-5 {
				t.Fatal("body geometry changed")
			}
			if m.Screen == ScreenSettingsForm {
				if !strings.Contains(rows[4], "Draft root:") || !strings.Contains(rows[5], "Draft label:") {
					t.Fatal("editable settings are not primary", frameText(f))
				}
				if strings.Count(settingsBodyText(m, size[0], size[1]), "Draft root:") != 1 {
					t.Fatal("duplicate noneditable draft root")
				}
				if size[0] == 80 {
					t.Logf("80x24 settings primary:\n%s", frameText(f))
				}
			} else if !strings.Contains(rows[4], "Old root:") || !strings.Contains(rows[6], "New root:") {
				t.Fatal("human root diff is not primary", frameText(f))
			}
			body := settingsBodyText(m, size[0], size[1])
			if strings.Contains(body, "[Back]") || strings.Contains(body, "[Placement]") || strings.Contains(body, "[Save]") {
				t.Fatal("settings navigation duplicated in body")
			}
			// At maximum scroll all metadata is reachable, with no overlay on primary content.
			for offset := 0; offset <= f.MaxScroll; offset++ {
				g := Render(m, size[0], size[1], offset)
				visible := strings.Split(frameText(g), "\n")
				for y := 3; y < g.Height-2; y++ {
					if strings.TrimSpace(visible[y]) == "METADATA" && y >= 5 && (strings.TrimSpace(visible[y-1]) != "" || strings.TrimSpace(visible[y-2]) != "") {
						t.Fatal("metadata lacks two blank rows of separation", size, offset)
					}
				}
			}
			if f.MaxScroll == 0 && strings.TrimSpace(rows[f.Height-3]) == "" {
				t.Fatal("fitting metadata was not padded toward the bottom", size)
			}
		}
	}
}

func TestSettingsMetadataLongIdentityAndSourceErrorRemainReachable(t *testing.T) {
	m := settingsRenderModel()
	// Native physical references are exactly 64 lowercase hexadecimal bytes.
	// Use a valid ref so the selected identity is eligible, then verify wrapping.
	ref := strings.Repeat("a", 64)
	m.Settings.NativePage.Items[0].CheckoutRef = ref
	m.Settings.SelectedRef = ref
	m.LastResponse = &worktree.Response{Error: &worktree.Error{Code: "source-error", Message: "source unavailable"}}
	for _, size := range [][2]int{{24, 8}, {40, 12}, {80, 24}, {120, 30}} {
		body := settingsBodyText(m, size[0], size[1])
		normalize := func(s string) string { return strings.Join(strings.Fields(s), "") }
		for _, want := range []string{ref, "Git path: " + m.Settings.NativePage.Items[0].Path, "source-error", "source unavailable"} {
			if !strings.Contains(normalize(body), normalize(want)) {
				t.Fatal("lost scrollable identity or source error", size, want)
			}
		}
		if strings.Index(body, "METADATA") > strings.Index(body, "Exact ref:") {
			t.Fatal("selected identity escaped metadata")
		}
	}
	m.ShowDetails = true
	body := settingsBodyText(m, 120, 30)
	for _, want := range []string{"NATIVE PAGE / complete native evidence", safeJSON(m.Settings.NativePage), "DRAFT PREFERENCES / public data", safeJSON(m.Settings.UIPreferences), "LATEST RESPONSE / complete native evidence"} {
		if !strings.Contains(body, want) {
			t.Fatal("full settings details unavailable", want)
		}
	}
}

func TestSettingsRenderPresentationDiffAndInventoryProjection(t *testing.T) {
	m := settingsRenderReview()
	a, b := m.Page.Items[0], m.Page.Items[1]
	old := DefaultUIPreferences()
	old.Entries = []UIPreferenceEntry{{CheckoutRef: a.CheckoutRef, Label: "old label"}, {CheckoutRef: b.CheckoutRef, Label: "second label"}}
	old.Order = []string{a.CheckoutRef, b.CheckoutRef}
	next := detachedUIPreferences(old)
	next.Entries[0].Label = "new label"
	next.Order = []string{b.CheckoutRef, a.CheckoutRef}
	oldBytes, _ := EncodeUIPreferences(old)
	nextBytes, _ := EncodeUIPreferences(next)
	f := m.FrozenPreferences
	f.DocumentKind, f.ProposedBytes = PresentationPreferences, nextBytes
	f.Expected = worktree.PreferencesExpected{State: worktree.StateFile{Identity: "observed", Data: oldBytes}}
	f.TouchedRefs = []string{a.CheckoutRef, b.CheckoutRef}
	body := settingsBodyText(m, 120, 30)
	for _, want := range []string{"ONE presentation document", "Entries: 2 -> 2", "changed refs: 2", "Label: old label -> new label", "Order slot: 1 -> 2"} {
		if !strings.Contains(body, want) {
			t.Error("missing human diff", want)
		}
	}
	if strings.Contains(body, `"entries"`) {
		t.Fatal("raw JSON replaced primary diff")
	}
	m.Screen, m.UIPreferences, m.Selected = Inventory, next, 1
	before := clone(m.Page)
	body = settingsBodyText(m, 120, 30)
	if !strings.Contains(body, "new label") || !strings.Contains(body, "Branch: "+a.Branch) || !reflect.DeepEqual(m.Page, before) {
		t.Fatal("display label changed native branch/page or was not displayed")
	}
	m.Search = "new label"
	if rows := renderRows(m); len(rows) != 1 || rows[0].CheckoutRef != a.CheckoutRef {
		t.Fatal("renderer bypassed label-aware exact-ref projection")
	}
}

func TestSettingsRenderOutcomeIndependentFlagsAndNativeResults(t *testing.T) {
	for _, publication := range []worktree.Publication{worktree.NotPublished, worktree.PublishedUnconfirmed, worktree.PublishedSynced} {
		for _, failed := range []bool{false, true} {
			m := settingsRenderModel()
			m.PreferenceOutcome = &PreferencesOutcome{SourceDir: "/saved-source", DocumentKind: PresentationPreferences,
				Result: worktree.PreferencesSaveResult{Publication: publication, NamespaceInitialized: true}}
			m.LatestWasPreferences = true
			if failed {
				m.PreferenceOutcome.Err = errors.New("save uncertain error")
			}
			m.Screen = Result
			m.Operation = &worktree.Response{Disposition: "failed", RequestID: "retained-native"}
			body := settingsBodyText(m, 120, 30)
			for _, want := range []string{"Namespace initialized: true", "Observations retired", "ORIGINAL CREATE/REMOVE OUTCOME", "Operation receipt: failed"} {
				if !strings.Contains(body, want) {
					t.Error("lost independent result", want)
				}
			}
			if failed && !strings.Contains(body, "Save error: save uncertain error") {
				t.Fatal("save error hidden by publication")
			}
			if (failed || publication != worktree.PublishedSynced) && strings.Contains(frameText(Render(m, 120, 30, 0))+body, "settings saved") {
				t.Fatal("uncertain/failed outcome falsely called saved")
			}
			if publication == worktree.PublishedUnconfirmed && !strings.Contains(body, "durability unconfirmed") {
				t.Fatal("uncertain publication not disclosed")
			}
		}
	}
}

func TestSettingsRenderStaleBusyTinyReviewNoSaveHits(t *testing.T) {
	for _, state := range []string{"stale", "busy", "closing", "tiny", "consumed"} {
		m := settingsRenderReview()
		w := 40
		switch state {
		case "stale":
			m.FrozenPreferences.DraftRevision++
		case "busy":
			m.Busy = true
		case "closing":
			m.Closing = true
		case "tiny":
			w = 23
		case "consumed":
			m.FrozenPreferences = nil
		}
		for _, hit := range Render(m, w, 12, 0).hits {
			if hit.input.Action == SavePreferences {
				t.Fatal("unavailable review has Save hit", state)
			}
		}
	}
	for _, data := range []string{`{"version":1,"worktree_root":"relative"}`, `{"version":1,"worktree_root":"/a/../b"}`, `{"version":2,"worktree_root":"/safe"}`, `{"version":1,"worktree_root":"/safe","extra":true}`} {
		if _, ok := previewPlacementRoot([]byte(data)); ok {
			t.Fatal("unsafe/unsupported placement preview accepted", data)
		}
	}
}
