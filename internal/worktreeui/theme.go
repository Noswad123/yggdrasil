package worktreeui

import "github.com/gdamore/tcell/v2"

// Explicit Catppuccin Mocha colors, independent of the terminal's ANSI palette.
const (
	mochaBase     = 0x1e1e2e
	mochaMantle   = 0x181825
	mochaCrust    = 0x11111b
	mochaSurface0 = 0x313244
	mochaSurface1 = 0x45475a
	mochaText     = 0xcdd6f4
	mochaSubtext0 = 0xa6adc8
	mochaOverlay0 = 0x6c7086
	mochaLavender = 0xb4befe
	mochaBlue     = 0x89b4fa
	mochaMauve    = 0xcba6f7
	mochaGreen    = 0xa6e3a1
	mochaYellow   = 0xf9e2af
	mochaRed      = 0xf38ba8
	mochaPeach    = 0xfab387
	mochaTeal     = 0x94e2d5
)

type semanticTone uint8

const (
	toneText semanticTone = iota
	toneHeader
	toneStatus
	toneBorder
	toneMuted
	toneSelection
	toneField
	toneEditor
	toneControl
	toneWarning
	toneDanger
	toneSuccess
	toneEvidence
)

func themeBaseStyle() tcell.Style {
	return tcell.StyleDefault.Foreground(tcell.NewHexColor(mochaText)).Background(tcell.NewHexColor(mochaBase))
}

// Focus is represented by a semantic background, never terminal reverse video.
func styleForCell(c frameCell) tcell.Style {
	fg, bg, bold := int32(mochaText), int32(mochaBase), false
	switch c.tone {
	case toneHeader:
		fg, bg, bold = mochaLavender, mochaMantle, true
	case toneStatus:
		fg, bg = mochaSubtext0, mochaCrust
	case toneBorder:
		fg = mochaOverlay0
	case toneMuted:
		fg = mochaSubtext0
	case toneSelection:
		fg, bg, bold = mochaLavender, mochaSurface0, true
	case toneField:
		fg, bg = mochaBlue, mochaMantle
	case toneEditor:
		fg, bg, bold = mochaCrust, mochaTeal, true
	case toneControl:
		fg, bg = mochaMauve, mochaMantle
	case toneWarning:
		fg = mochaYellow
	case toneDanger:
		fg, bold = mochaRed, true
	case toneSuccess:
		fg = mochaGreen
	case toneEvidence:
		fg = mochaPeach
	}
	if c.focused && c.tone != toneEditor && c.tone != toneSelection {
		bg, bold = mochaSurface1, true
	}
	return tcell.StyleDefault.Foreground(tcell.NewHexColor(fg)).Background(tcell.NewHexColor(bg)).Bold(bold)
}
