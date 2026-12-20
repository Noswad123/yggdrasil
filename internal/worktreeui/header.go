package worktreeui

import "github.com/mattn/go-runewidth"

// actionHeader replaces a screen title with its existing actions. They look
// like tab labels, but remain explicit actions, not new navigation/domain state.
// A focused label is kept wholly visible on narrow screens. Body focus anchors
// exclude this fixed row; only fully drawn labels receive mouse targets.
func (f *Frame) actionHeader(m Model) {
	var controls []Control
	for _, control := range m.Controls() {
		if control.Action != "" {
			controls = append(controls, control)
		}
	}
	f.paint(0, 0, f.Width, "", toneControl, false)
	focused := -1
	for i, control := range controls {
		if control == m.GetFocus() {
			focused = i
			break
		}
	}
	start := 0
	if focused >= 0 {
		used := 0
		for i := 0; i <= focused; i++ {
			used += runewidth.StringWidth(headerActionLabel(m, controls[i].Action)) + 1
		}
		// Reserve the overflow markers independently of which side needs one.
		for used+4 > f.Width && start < focused {
			used -= runewidth.StringWidth(headerActionLabel(m, controls[start].Action)) + 1
			start++
		}
	}
	x := 0
	if start > 0 {
		f.paint(x, 0, 2, "< ", toneMuted, false)
		x += 2
	}
	for i := start; i < len(controls); i++ {
		control := controls[i]
		label := headerActionLabel(m, control.Action)
		width := runewidth.StringWidth(label)
		reserve := 0
		if i+1 < len(controls) {
			reserve = 2
		}
		if x+width+reserve > f.Width {
			f.paint(f.Width-1, 0, 1, ">", toneMuted, false)
			break
		}
		f.paint(x, 0, width, label, toneControl, control == m.GetFocus())
		f.hit(m, x, 0, width, Input{Kind: ClickAction, Action: control.Action})
		x += width + 1
	}
}

// Compact only the settings strip; other surfaces retain their action names.
func headerActionLabel(m Model, a Action) string {
	if m.Screen == ScreenSettingsForm {
		switch a {
		case ReviewPlacement:
			return "[Placement]"
		case ReviewPresentation:
			return "[Labels/order]"
		case MovePreferenceUp:
			return "[Up]"
		case MovePreferenceDown:
			return "[Down]"
		case DiscardSelectedPreference:
			return "[Discard]"
		}
	}
	return actionLabel(m, a)
}
