package worktreeui

import (
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

func TestInventoryActionsReplaceTitleAndStayFixed(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	m.Page.Items = []worktree.Checkout{{Path: "/repo", Branch: "main", Main: true, Available: true}}
	f := Render(m, 120, 24, 0)
	rows := strings.Split(frameText(f), "\n")
	if strings.Contains(rows[0], "YGGDRASIL") || !strings.Contains(rows[0], "[Use source] [Refresh]") {
		t.Fatal("action strip did not replace the inventory title", rows[0])
	}
	for _, control := range m.Controls() {
		if control.Action == "" {
			continue
		}
		label := actionLabel(m, control.Action)
		if strings.Count(frameText(f), label) != 1 || !strings.Contains(rows[0], label) {
			t.Fatal("action duplicated in body or missing from header", label)
		}
	}
	for _, hit := range f.hits {
		if hit.input.Kind == ClickAction && hit.y != 0 {
			t.Fatal("inventory action is not in the fixed header", hit)
		}
	}
	last := Render(m, 120, 24, f.MaxScroll)
	if strings.Split(frameText(last), "\n")[0] != rows[0] {
		t.Fatal("body scrolling moved the action strip")
	}
}

func TestNarrowHeaderKeepsFocusedActionFullyVisible(t *testing.T) {
	for _, width := range []int{24, 40, 80, 120} {
		m := NewModel(Options{SourceDir: "/repo"})
		for i, control := range m.Controls() {
			if control.Action == "" {
				continue
			}
			m.Focus = i
			f := Render(m, width, 12, 0)
			label := actionLabel(m, control.Action)
			if !strings.Contains(strings.Split(frameText(f), "\n")[0], label) {
				t.Fatal("narrow action strip clipped its focused label", width, label)
			}
			found := false
			for _, hit := range f.hits {
				if hit.y != 0 {
					continue
				}
				row := strings.Split(frameText(f), "\n")[0]
				if hit.x < 0 || hit.x+hit.width > width || !strings.Contains(row[hit.x:hit.x+hit.width], actionLabel(m, hit.input.Action)) {
					t.Fatal("header action is clipped or has stale coordinates", hit)
				}
				for x := hit.x; x < hit.x+hit.width; x++ {
					if f.cells[x].tone != toneControl {
						t.Fatal("header action lost its purple tab styling", hit)
					}
				}
				found = found || hit.input.Action == control.Action
			}
			if !found || f.FocusLine != -1 {
				t.Fatal("header focus is missing or masquerades as a body anchor", control)
			}
		}
	}
}

func TestHeaderHasNoActionHitsWhenUnavailable(t *testing.T) {
	for _, state := range []string{"busy", "closing", "tiny"} {
		m := NewModel(Options{})
		width := 80
		switch state {
		case "busy":
			m.Busy = true
		case "closing":
			m.Closing = true
		case "tiny":
			width = 23
		}
		if len(Render(m, width, 24, 0).hits) != 0 {
			t.Fatal("unavailable action strip exposes mouse targets", state)
		}
	}
}

func TestSettingsHeaderIsPlainAndFocusVisible(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	for i, c := range m.Controls() {
		if c.Action == ActionSettings {
			m.Focus = i
		}
	}
	for _, width := range []int{24, 40, 120} {
		f := Render(m, width, 12, 0)
		header := strings.Split(frameText(f), "\n")[0]
		if !strings.Contains(header, "[Settings]") || strings.Contains(header, "[S ") || actionLabel(m, ActionSettings) != "[Settings]" {
			t.Fatal("Settings header is clipped or repeats shortcut prefix", header)
		}
		for _, hit := range f.hits {
			if hit.input.Action == ActionSettings && (hit.y != 0 || f.cells[hit.x].tone != toneControl) {
				t.Fatal("Settings left the purple fixed action strip", hit)
			}
		}
	}
}

func TestSettingsScreensUseFixedCompactActionHeader(t *testing.T) {
	form := settingsRenderModel()
	form.Settings.TouchedRefs = []string{form.Settings.SelectedRef}
	for _, m := range []Model{form, settingsRenderReview()} {
		for _, size := range [][2]int{{24, 8}, {40, 12}, {80, 24}, {120, 30}} {
			for index, control := range m.Controls() {
				if control.Action == "" {
					continue
				}
				m.Focus = index
				f := Render(m, size[0], size[1], 0)
				rows := strings.Split(frameText(f), "\n")
				label := headerActionLabel(m, control.Action)
				if strings.Contains(frameText(f), "YGGDRASIL") || !strings.Contains(rows[0], label) || f.FocusLine != -1 {
					t.Fatal("settings header clipped, branded, or anchored to body", size, control, rows[0])
				}
				found := false
				for _, hit := range f.hits {
					if hit.input.Kind != ClickAction {
						continue
					}
					if hit.y != 0 || hit.x < 0 || hit.x+hit.width > f.Width || rows[0][hit.x:hit.x+hit.width] != headerActionLabel(m, hit.input.Action) {
						t.Fatal("settings action is duplicated or not fully drawn", hit)
					}
					for x := hit.x; x < hit.x+hit.width; x++ {
						if f.cells[x].tone != toneControl {
							t.Fatal("settings action lost purple styling", hit)
						}
					}
					found = found || hit.input.Action == control.Action
				}
				if !found {
					t.Fatal("focused header action has no hit", size, control)
				}
				last := Render(m, size[0], size[1], f.MaxScroll)
				if strings.Split(frameText(last), "\n")[0] != rows[0] {
					t.Fatal("settings header moved with body scroll")
				}
			}
		}
	}
}
