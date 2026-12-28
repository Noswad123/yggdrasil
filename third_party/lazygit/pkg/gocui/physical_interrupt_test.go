package gocui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stefanhaller/tcell/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPhysicalInterruptPollingHonorsReaderPasteModifiersAndRelease(t *testing.T) {
	g := newTestGui(t)
	calls := 0
	g.SetPhysicalInterruptHandler(func() { calls++ })
	poll := func(event tcell.Event) GocuiEvent {
		input := Screen.EventQ()
		sent := make(chan struct{})
		go safe(func() { input <- event; close(sent) })
		for {
			ev := g.pollEvent()
			// The simulated terminal can report its startup size before the
			// injected input. Join each send so later inputs cannot overtake it.
			if ev.Type == eventResize {
				t.Log("consumed simulated terminal startup resize")
				continue
			}
			<-sent
			require.Equal(t, gocuiEventFromTcellEvent(event).Type, ev.Type)
			return ev
		}
	}
	poll(tcell.NewEventPaste(true))
	ev := poll(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	assert.True(t, ev.Pasted)
	assert.False(t, g.isPasting, "reader must not depend on the unprocessed UI paste flag")
	poll(tcell.NewEventPaste(false))
	for _, event := range []tcell.Event{
		tcell.NewEventInterrupt(nil),
		tcell.NewEventKey(tcell.KeyRune, "c", tcell.ModNone),
		tcell.NewEventKeyEx(tcell.KeyRune, "c", tcell.ModCtrl|tcell.ModAlt, true, 0, 1),
		tcell.NewEventKeyEx(tcell.KeyRune, "c", tcell.ModCtrl|tcell.ModShift, true, 0, 1),
		tcell.NewEventKeyEx(tcell.KeyRune, "c", tcell.ModCtrl, false, 0, 1),
	} {
		poll(event)
	}
	assert.Zero(t, calls)
	for _, event := range []tcell.Event{
		tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModNone),
		tcell.NewEventKeyEx(tcell.KeyRune, "c", tcell.ModCtrl, true, 0, 1),
		tcell.NewEventKeyEx(tcell.KeyRune, "c", tcell.ModLCtrl, true, 0, 1),
	} {
		ev := poll(event)
		assert.False(t, ev.Pasted)
		assert.True(t, ev.Key.Equals(NewKeyStrMod("c", ModCtrl)))
	}
	assert.Equal(t, 3, calls)
}

func TestReaderPastedAndReleasedKeysCannotReachUIInterceptor(t *testing.T) {
	g := newTestGui(t)
	calls := 0
	g.InterceptKey = func(Key) (bool, error) { calls++; return true, nil }
	for _, event := range []GocuiEvent{
		{Type: eventKey, Key: NewKeyStrMod("c", ModCtrl), Pasted: true},
		{Type: eventKey, Key: NewKeyStrMod("c", ModCtrl), Released: true},
	} {
		require.NoError(t, g.handleEvent(&event))
	}
	assert.Zero(t, calls)
}

func TestPhysicalInputReaderCannotBlockBehindUIThreadJoin(t *testing.T) {
	g := newTestGui(t)
	joining, release := make(chan struct{}), make(chan struct{})
	interrupt := sync.OnceFunc(func() { close(release) })
	g.SetPhysicalInterruptHandler(interrupt)
	g.SetManager(ManagerFunc(func(*Gui) error { return nil }))
	_, _ = g.SetView("main", 0, 0, 40, 10, 0)
	_, err := g.SetCurrentView("main")
	require.NoError(t, err)
	g.SetKeybinding("main", NewKeyRune('j'), func(*Gui, *View) error {
		close(joining)
		<-release
		return ErrQuit
	})
	input := Screen.EventQ()
	producerDone := make(chan struct{})
	go safe(func() {
		defer close(producerDone)
		send := func(event tcell.Event) bool {
			select {
			case input <- event:
				return true
			case <-g.LoopExited():
				return false
			}
		}
		if !send(tcell.NewEventKey(tcell.KeyRune, "j", tcell.ModNone)) {
			return
		}
		select {
		case <-joining:
		case <-g.LoopExited():
			return
		}
		for range 64 {
			if !send(tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone)) {
				return
			}
		}
		send(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	})
	var timedOut atomic.Bool
	timer := time.AfterFunc(5*time.Second, func() {
		timedOut.Store(true)
		interrupt()
		g.UpdateBackground(func(*Gui) error { return ErrQuit })
	})
	err = g.MainLoop()
	timer.Stop()
	interrupt()
	<-producerDone
	assert.ErrorIs(t, err, ErrQuit)
	assert.False(t, timedOut.Load(), "the reader must cancel even when the UI is blocked and its old event channel would be full")
	assert.False(t, g.Busy())
}
