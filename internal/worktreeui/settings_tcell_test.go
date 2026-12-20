package worktreeui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func TestSettingsTerminalInventoryShortcutsAndDraftOnlyOrdering(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(120, 30)
	m := settingsModel()
	m.SourceInput = "/not-loaded"
	for _, tc := range []struct {
		key    rune
		action Action
	}{{'S', ActionSettings}, {'L', ActionLabel}, {'J', MovePreferenceDown}, {'K', MovePreferenceUp}} {
		drawSimulation(t, d, m)
		in := d.key(tcell.NewEventKey(tcell.KeyRune, tc.key, tcell.ModNone))
		if in != (Input{Kind: ClickAction, Action: tc.action}) {
			t.Fatal("wrong inventory settings shortcut", tc.key, in)
		}
		next, effects := Update(m, in)
		if next.Screen != ScreenSettingsForm || len(effects) != 1 || effects[0].Kind != LoadSettings || effects[0].SourceDir != m.SourceDir {
			t.Fatal("settings shortcut bypassed read-only Settings entry", tc.key, effects)
		}
	}
	m.Page.Items[0].Available = false
	drawSimulation(t, d, m)
	if in := d.key(tcell.NewEventKey(tcell.KeyRune, 'L', tcell.ModNone)); in.Kind != "" {
		t.Fatal("label shortcut accepted ineligible selection", in)
	}
	m = settingsRenderModel()
	drawSimulation(t, d, m)
	before := clone(m.Page)
	ref := m.Settings.SelectedRef
	in := d.key(tcell.NewEventKey(tcell.KeyRune, 'J', tcell.ModNone))
	next, effects := Update(m, in)
	if len(effects) != 0 || next.Busy || !reflect.DeepEqual(next.Page, before) || next.Settings.SelectedRef != ref || len(next.Settings.UIPreferences.Order) != 2 || len(next.UIPreferences.Order) != 0 {
		t.Fatal("order shortcut saved, retargeted, or mutated native inventory")
	}
	drawSimulation(t, d, next)
	in = d.key(tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone))
	next, effects = Update(next, in)
	if in.Action != DiscardSelectedPreference || len(effects) != 0 || !reflect.DeepEqual(next.Page, before) || next.Settings.SelectedRef != ref {
		t.Fatal("discard shortcut deleted Git state or lost exact selection")
	}
	next.Settings.Search, next.Search = "topic", "topic"
	drawSimulation(t, d, next)
	for _, key := range []rune{'J', 'K'} {
		if in := d.key(tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone)); in.Kind != "" {
			t.Fatal("filtered settings accepted order edit", in)
		}
	}
}

func TestSettingsTerminalInsertAndPasteAreLiteral(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(80, 24)
	for _, field := range []Field{SourceField, SearchField, PreferencesRootField, LabelField} {
		m := settingsRenderModel()
		if field == SourceField || field == SearchField {
			m.Screen = Inventory
		}
		m = focus(m, field)
		drawSimulation(t, d, m)
		for _, key := range "SLJKPxy" {
			in := d.key(tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone))
			if in.Kind != Text || in.Text != string(key) {
				t.Fatal("insert dispatched settings action", field, key, in)
			}
			var effects []Effect
			m, effects = Update(m, in)
			if len(effects) != 0 {
				t.Fatal("literal text launched service effect")
			}
			drawSimulation(t, d, m)
		}
		_ = pollSimulation(t, d, s, tcell.NewEventPaste(true))
		for _, key := range "SLJKPxy" {
			if in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone)); in.Kind != "" {
				t.Fatal("paste dispatched settings action")
			}
		}
		if in := pollSimulation(t, d, s, tcell.NewEventPaste(false)); in.Kind != Paste || in.Text != "SLJKPxy" {
			t.Fatal("paste changed settings text", in)
		}
	}
	m := settingsModel()
	drawSimulation(t, d, m)
	if in := d.key(tcell.NewEventKey(tcell.KeyRune, 's', tcell.ModNone)); in.Field != SourceField || in.Kind != ClickField {
		t.Fatal("uppercase Settings stole lowercase source shortcut")
	}
}

func TestSettingsTerminalSmallFormControlsMouseKeyboardAndResize(t *testing.T) {
	for _, size := range [][2]int{{24, 8}, {40, 12}} {
		d, s := simulationDriver(t)
		s.SetSize(size[0], size[1])
		m := settingsRenderModel()
		m.Settings.TouchedRefs = []string{m.Settings.SelectedRef}
		for index, c := range m.Controls() {
			m.Focus = index
			drawSimulation(t, d, m)
			found := false
			for _, hit := range d.frame.hits {
				if hit.input.Field != c.Field || hit.input.Action != c.Action {
					continue
				}
				found = true
				_ = pollSimulation(t, d, s, tcell.NewEventMouse(0, 0, tcell.ButtonNone, tcell.ModNone))
				in := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone))
				if in != hit.input {
					t.Fatal("focused settings control not mouse accessible", c, in)
				}
			}
			if !found {
				t.Fatal("focused control not auto-scrolled into small viewport", size, c)
			}
			if c.Action != "" && d.frame.FocusLine != -1 {
				t.Fatal("fixed settings action became a body scroll anchor", c)
			}
			if c.Field != "" {
				if d.frame.FocusLine < d.scroll || d.frame.FocusLine >= d.scroll+d.frame.BodyHeight {
					t.Fatal("settings field lost its body scroll anchor", c)
				}
				for _, event := range []*tcell.EventKey{tcell.NewEventKey(tcell.KeyRune, 'i', tcell.ModNone), tcell.NewEventKey(tcell.KeyRune, 'a', tcell.ModNone), tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone)} {
					next, effects := Update(m, d.key(event))
					if next.InputMode != InsertMode || next.GetFocus() != c || len(effects) != 0 {
						t.Fatal("settings field inaccessible by keyboard", c)
					}
				}
			}
			_ = pollSimulation(t, d, s, tcell.NewEventResize(size[0], size[1]))
			drawSimulation(t, d, m)
			if m.GetFocus() != c || d.focus != c {
				t.Fatal("resize lost settings focus")
			}
		}
		m.InputMode = NormalMode
		drawSimulation(t, d, m)
		if in := d.key(tcell.NewEventKey(tcell.KeyRune, 'j', tcell.ModNone)); in.Kind != KeyDown {
			t.Fatal("form j did not navigate controls")
		}
	}
}

func TestSettingsTerminalReviewExplicitSaveAndFrozenViewport(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(24, 8)
	m := settingsRenderReview()
	m.Focus = 1 // Even focused Save is never activated by Enter.
	drawSimulation(t, d, m)
	if in := d.key(tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone)); in != (Input{Kind: ClickAction, Action: SavePreferences}) {
		t.Fatal("matching frozen Settings review did not expose metadata Save", in)
	}
	next, effects := Update(m, d.key(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone)))
	if len(effects) != 0 || next.FrozenPreferences == nil {
		t.Fatal("Enter saved preferences")
	}
	for _, key := range []rune{'j', 'k'} {
		if in := d.key(tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone)); in.Kind != "" {
			t.Fatal("review scroll changed model focus/selection", in)
		}
	}
	for _, hit := range d.frame.hits {
		if hit.input.Action != SavePreferences {
			continue
		}
		in := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone))
		if in != (Input{Kind: ClickAction, Action: SavePreferences}) {
			t.Fatal("visible mouse Save not equivalent to y", in)
		}
		if in := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone)); in.Kind != "" {
			t.Fatal("held mouse repeated Save")
		}
	}
	for _, change := range []func(*Model){
		func(m *Model) { m.FrozenPreferences = nil },
		func(m *Model) { m.FrozenPreferences.DraftRevision++ },
		func(m *Model) { m.FrozenPreferences.SourceGeneration++ },
		func(m *Model) { m.FrozenPreferences.SourceDir = "/other" },
		func(m *Model) { m.Settings.SelectedRef = "other-ref" },
		func(m *Model) { m.Busy = true },
		func(m *Model) { m.Closing = true },
	} {
		n := settingsRenderReview()
		change(&n)
		drawSimulation(t, d, n)
		if in := d.key(tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone)); in.Kind != "" {
			t.Fatal("unavailable or stale frozen review accepted Save", in)
		}
	}
	m = settingsRenderReview()
	drawSimulation(t, d, m)
	for _, event := range []*tcell.EventKey{tcell.NewEventKey(tcell.KeyRune, 'n', tcell.ModNone), tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone)} {
		next, effects := Update(m, d.key(event))
		if next.Screen != ScreenSettingsForm || next.FrozenPreferences != nil || len(effects) != 0 {
			t.Fatal("settings review Back saved or lost draft")
		}
	}
	d.scroll = d.frame.MaxScroll
	m.FrozenPreferences.ProposedBytes = []byte(`{"version":1,"worktree_root":"/different"}`)
	drawSimulation(t, d, m)
	if d.scroll != 0 {
		t.Fatal("public review bytes changed without resetting scroll")
	}
	if strings.Contains(d.context, `"Review"`) {
		t.Fatal("opaque capability serialized in driver context")
	}
	s.SetSize(23, 7)
	drawSimulation(t, d, m)
	if in := d.key(tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone)); in.Kind != "" || len(d.frame.hits) != 0 {
		t.Fatal("tiny settings review activated invisible Save")
	}
}

func TestSettingsTerminalReviewButtonsReadinessAndBodyScroll(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(40, 12)
	m := settingsRenderModel()
	m.Settings.TouchedRefs = []string{m.Settings.SelectedRef}
	drawSimulation(t, d, m)
	for _, tc := range []struct {
		key    rune
		action Action
	}{{'p', ReviewPlacement}, {'P', ReviewPresentation}, {'x', DiscardSelectedPreference}} {
		if in := d.key(tcell.NewEventKey(tcell.KeyRune, tc.key, tcell.ModNone)); in != (Input{Kind: ClickAction, Action: tc.action}) {
			t.Fatal("settings shortcut did not match its one-document control", tc.key, in)
		}
	}
	before := m.GetFocus()
	if in := pollSimulation(t, d, s, tcell.NewEventMouse(0, 4, tcell.WheelDown, tcell.ModNone)); in.Kind != "" || d.scroll == 0 || d.model.GetFocus() != before {
		t.Fatal("mouse wheel cannot inspect settings explanations independently of focus")
	}
	for _, unavailable := range []string{"unready", "busy", "tiny"} {
		n := settingsRenderModel()
		n.Settings.TouchedRefs = []string{n.Settings.SelectedRef}
		s.SetSize(40, 12)
		switch unavailable {
		case "unready":
			n.Settings.PlacementReady, n.Settings.PresentationReady = false, false
		case "busy":
			n.Busy = true
		case "tiny":
			s.SetSize(23, 7)
		}
		drawSimulation(t, d, n)
		for _, key := range "pPxJK" {
			if in := d.key(tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone)); in.Kind != "" {
				t.Fatal("unavailable settings activated action", unavailable, key, in)
			}
		}
	}
}
