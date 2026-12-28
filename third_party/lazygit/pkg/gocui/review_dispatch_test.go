package gocui

import (
	"testing"

	"github.com/stefanhaller/tcell/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test-only bridge lets client-controller tests exercise the real event decoder
// without starting a terminal polling goroutine or exporting a production API.
func DispatchTcellEventForTest(g *Gui, event tcell.Event) error {
	ev := gocuiEventFromTcellEvent(event)
	return g.handleEvent(&ev)
}

func ResetMouseStateForTest() { resetMouseState() }

func TestEventInterruptDoesNotInvokePhysicalCancellation(t *testing.T) {
	g := newTestGui(t)
	calls := 0
	g.InterceptKey = func(Key) (bool, error) { calls++; return true, nil }
	require.NoError(t, DispatchTcellEventForTest(g, tcell.NewEventInterrupt(nil)))
	assert.Zero(t, calls)
}

func TestPhysicalKeyInterceptPrecedesRemappedConfirmAndIgnoresPaste(t *testing.T) {
	g := newTestGui(t)
	_, _ = g.SetView("review", 0, 0, 40, 10, 0)
	_, err := g.SetCurrentView("review")
	require.NoError(t, err)
	approved, configured := 0, 0
	g.InterceptKey = func(key Key) (bool, error) {
		if key.Equals(NewKeyRune('y')) {
			approved++
			return true, nil
		}
		if key.Equals(NewKeyName(KeyEnter)) || key.Equals(NewKeyRune(' ')) {
			return true, nil
		}
		return false, nil
	}
	for _, key := range []Key{NewKeyRune('y'), NewKeyName(KeyEnter), NewKeyRune(' ')} {
		g.SetKeybinding("review", key, func(*Gui, *View) error { configured++; return nil })
	}
	for _, event := range []tcell.Event{
		tcell.NewEventPaste(true),
		tcell.NewEventKey(tcell.KeyRune, "y", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone),
		tcell.NewEventPaste(false),
		tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone),
	} {
		ev := gocuiEventFromTcellEvent(event)
		require.NoError(t, g.handleEvent(&ev))
	}
	assert.Zero(t, approved)
	assert.Zero(t, configured)
	ev := gocuiEventFromTcellEvent(tcell.NewEventKey(tcell.KeyRune, "y", tcell.ModNone))
	require.NoError(t, g.handleEvent(&ev))
	assert.Equal(t, 1, approved)
	assert.Zero(t, configured)
}

func TestPhysicalVimNavigationPrecedesRemappedConfirmAndIgnoresPaste(t *testing.T) {
	g := newTestGui(t)
	_, _ = g.SetView("review", 0, 0, 40, 10, 0)
	_, err := g.SetCurrentView("review")
	require.NoError(t, err)
	keys := []Key{NewKeyStrMod("d", ModCtrl), NewKeyStrMod("u", ModCtrl), NewKeyRune('g'), NewKeyRune('G')}
	intercepted, configured := 0, 0
	g.InterceptKey = func(key Key) (bool, error) {
		for _, reserved := range keys {
			if key.Equals(reserved) {
				intercepted++
				return true, nil
			}
		}
		return false, nil
	}
	for _, key := range keys {
		g.SetKeybinding("review", key, func(*Gui, *View) error { configured++; return nil })
	}
	events := []tcell.Event{
		// Match the terminal decoder's control-character events, including the
		// Ctrl modifier (without it this tcell version describes plain d/u).
		tcell.NewEventKey(tcell.KeyCtrlD, "", tcell.ModCtrl),
		tcell.NewEventKey(tcell.KeyCtrlU, "", tcell.ModCtrl),
		tcell.NewEventKey(tcell.KeyRune, "g", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, "g", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, "G", tcell.ModNone),
	}
	for i, expected := range []Key{keys[0], keys[1], keys[2], keys[2], keys[3]} {
		require.True(t, gocuiEventFromTcellEvent(events[i]).Key.Equals(expected), "fixture must decode to the same key as terminal input")
	}
	require.NoError(t, DispatchTcellEventForTest(g, tcell.NewEventPaste(true)))
	for _, event := range events {
		require.NoError(t, DispatchTcellEventForTest(g, event))
	}
	require.NoError(t, DispatchTcellEventForTest(g, tcell.NewEventPaste(false)))
	assert.Zero(t, intercepted, "paste is not physical Vim navigation")
	assert.Zero(t, configured, "paste must not reach a colliding configured confirm")
	for _, event := range events {
		require.NoError(t, DispatchTcellEventForTest(g, event))
	}
	assert.Equal(t, len(events), intercepted, "decoded Ctrl+d/u and gg/G are intercepted before configured confirm")
	assert.Zero(t, configured)
}
