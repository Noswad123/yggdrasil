package worktreeui

import (
	"testing"

	"github.com/gdamore/tcell/v2"
)

func TestMochaPalette(t *testing.T) {
	for _, p := range []struct{ got, want int32 }{
		{mochaBase, 0x1e1e2e}, {mochaMantle, 0x181825}, {mochaCrust, 0x11111b},
		{mochaSurface0, 0x313244}, {mochaSurface1, 0x45475a}, {mochaText, 0xcdd6f4},
		{mochaSubtext0, 0xa6adc8}, {mochaOverlay0, 0x6c7086}, {mochaLavender, 0xb4befe},
		{mochaBlue, 0x89b4fa}, {mochaMauve, 0xcba6f7}, {mochaGreen, 0xa6e3a1},
		{mochaYellow, 0xf9e2af}, {mochaRed, 0xf38ba8}, {mochaPeach, 0xfab387}, {mochaTeal, 0x94e2d5},
	} {
		if p.got != p.want {
			t.Fatalf("palette: %06x != %06x", p.got, p.want)
		}
	}
	fg, bg, _ := themeBaseStyle().Decompose()
	if fg.Hex() != mochaText || bg.Hex() != mochaBase {
		t.Fatal("base style not Mocha")
	}
}

func TestSemanticStylesOnSimulationScreen(t *testing.T) {
	s := tcell.NewSimulationScreen("UTF-8")
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	s.SetSize(20, 2)
	for i, tc := range []struct {
		tone   semanticTone
		fg, bg int32
		bold   bool
	}{
		{toneHeader, mochaLavender, mochaMantle, true},
		{toneStatus, mochaSubtext0, mochaCrust, false},
		{toneBorder, mochaOverlay0, mochaBase, false},
		{toneSelection, mochaLavender, mochaSurface0, true},
		{toneField, mochaBlue, mochaMantle, false},
		{toneEditor, mochaCrust, mochaTeal, true},
		{toneWarning, mochaYellow, mochaBase, false},
		{toneDanger, mochaRed, mochaBase, true},
		{toneSuccess, mochaGreen, mochaBase, false},
		{toneEvidence, mochaPeach, mochaBase, false},
	} {
		s.SetContent(i, 0, 'x', nil, styleForCell(frameCell{tone: tc.tone}))
		_, _, style, _ := s.GetContent(i, 0)
		fg, bg, attrs := style.Decompose()
		if fg.Hex() != tc.fg || bg.Hex() != tc.bg || (attrs&tcell.AttrBold != 0) != tc.bold || attrs&tcell.AttrReverse != 0 {
			t.Errorf("tone %d: wrong simulated style %v", tc.tone, style)
		}
	}
	fg, bg, attrs := styleForCell(frameCell{tone: toneField, focused: true}).Decompose()
	if fg.Hex() != mochaBlue || bg.Hex() != mochaSurface1 || attrs&tcell.AttrReverse != 0 {
		t.Fatal("focused field uses reverse or loses semantic color")
	}
}
