package gocui_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stefanhaller/tcell/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type joinReview struct{}

func (joinReview) Summary() worktreebackend.ReviewSummary {
	return worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "raw-join"}}
}

type joinBackend struct {
	apply func(context.Context) (worktreebackend.Outcome, error)
}

func (*joinBackend) PrepareCreate(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
	panic("unexpected prepare")
}

func (*joinBackend) PrepareRemove(context.Context, worktreebackend.Selection, worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
	panic("unexpected prepare")
}

func (b *joinBackend) Apply(ctx context.Context, _ worktreebackend.Review) (worktreebackend.Outcome, error) {
	return b.apply(ctx)
}

func TestQuitThenRawPhysicalCtrlCCancelsJoinBeforeTerminalClose(t *testing.T) {
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
	require.NoError(t, err)
	closeTerminal := sync.OnceFunc(g.Close)
	t.Cleanup(closeTerminal)
	started, interrupted, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseApply := sync.OnceFunc(func() { close(release) })
	session := worktreebackend.NewSession(context.Background(), &joinBackend{apply: func(ctx context.Context) (worktreebackend.Outcome, error) {
		close(started)
		<-ctx.Done()
		close(interrupted)
		<-release // A cancellation-aware backend still owns its effect cleanup.
		return worktreebackend.Outcome{Action: "create", Disposition: "unknown", Unconfirmed: true}, ctx.Err()
	}})
	g.SetPhysicalInterruptHandler(session.Cancel)
	g.SetManager(gocui.ManagerFunc(func(*gocui.Gui) error { return nil }))
	_, _ = g.SetView("main", 0, 0, 40, 10, 0)
	_, err = g.SetCurrentView("main")
	require.NoError(t, err)
	g.SetKeybinding("main", gocui.NewKeyRune('q'), func(*gocui.Gui, *gocui.View) error { return gocui.ErrQuit })
	require.NoError(t, session.Admit(joinReview{}, nil))
	<-started
	finished := make(chan error, 1)
	closed := make(chan struct{})
	go utils.Safe(func() {
		err := g.MainLoop()
		session.CloseAdmission()
		session.Wait()
		// Same restoration ordering as the embedded runner: retain/join first.
		err = errors.Join(err, session.Err())
		closeTerminal()
		close(closed)
		finished <- err
	})
	t.Cleanup(func() {
		select {
		case <-closed:
		default:
			g.UpdateBackground(func(*gocui.Gui) error { return gocui.ErrQuit })
		}
		session.Cancel()
		releaseApply()
		<-closed
	})
	input := gocui.Screen.EventQ()
	send := func(event tcell.Event) {
		select {
		case input <- event:
		case <-time.After(5 * time.Second):
			t.Fatal("input reader stopped draining during join")
		}
	}
	send(tcell.NewEventKey(tcell.KeyRune, "q", tcell.ModNone))
	select {
	case <-g.LoopExited():
	case <-time.After(5 * time.Second):
		t.Fatal("q did not exit the UI loop")
	}
	assert.NoError(t, session.Err(), "ordinary q must not cancel")
	send(tcell.NewEventPaste(true))
	send(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	send(tcell.NewEventPaste(false))
	send(tcell.NewEventInterrupt(nil))
	// More input than the old bounded UI channel could hold must not strand
	// the raw input reader while the UI no longer consumes events.
	for range 64 {
		send(tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone))
	}
	send(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	select {
	case <-interrupted:
	case <-time.After(5 * time.Second):
		t.Fatal("raw Ctrl-C did not cancel during join")
	}
	assert.ErrorIs(t, session.Err(), context.Canceled)
	select {
	case <-closed:
		t.Fatal("terminal closed before effect cleanup finished")
	default:
	}
	releaseApply()
	select {
	case err := <-finished:
		assert.ErrorIs(t, err, context.Canceled)
		assert.ErrorIs(t, err, gocui.ErrQuit)
	case <-time.After(5 * time.Second):
		t.Fatal("joined completion did not restore the terminal")
	}
	require.Len(t, session.Results(), 1)
	assert.True(t, session.Outcomes()[0].Unconfirmed)
	assert.Equal(t, "unknown", session.Outcomes()[0].Disposition)
	assert.False(t, session.Busy())
}
