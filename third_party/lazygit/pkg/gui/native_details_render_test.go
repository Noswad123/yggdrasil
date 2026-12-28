package gui

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/tasks"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func detailsRenderView(t *testing.T) *gocui.View {
	t.Helper()
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
	require.NoError(t, err)
	t.Cleanup(g.Close)
	view, err := g.SetView("details", 0, 0, 40, 10, 0)
	require.ErrorIs(t, err, gocui.ErrUnknownView)
	view.SetContent(strings.Repeat("previous content\n", 30))
	view.SetOrigin(0, 8)
	view.SetCursor(2, 3)
	return view
}

func TestGuardedStringTaskFinalUIBoundary(t *testing.T) {
	for _, invalidation := range []string{"owner", "stop", "nil", "new content"} {
		t.Run(invalidation, func(t *testing.T) {
			view := detailsRenderView(t)
			current, onUI, guardCalls, paints := true, false, 0, 0
			task := &types.GuardedRenderStringTask{Str: "stale details", IsCurrent: func() bool {
				assert.True(t, onUI, "ownership must only be read on the UI thread")
				guardCalls++
				return current
			}}
			if invalidation == "nil" {
				task.IsCurrent = nil
			}
			queued := make(chan func(), 1)
			release := make(chan struct{})
			releaseUI := sync.OnceFunc(func() { close(release) })
			returned := make(chan error, 1)
			t.Cleanup(releaseUI)
			stop := make(chan struct{})
			f := guardedStringTask(task, func(callback func()) error {
				queued <- callback
				<-release
				return nil
			}, func() {
				paints++ // includes the decoration/search writes after content
				setGuardedStringContent(view, task.Str, task.PreserveScroll)
			})
			go func() { returned <- f(tasks.TaskOpts{Stop: stop}) }()
			// This is the second async boundary: the worker has queued its final
			// write but the UI has not executed it yet.
			callback := <-queued
			assert.Zero(t, guardCalls)
			switch invalidation {
			case "owner":
				current = false
			case "stop":
				close(stop)
			case "new content":
				view.SetContent("new owner's content\nsecond line")
				view.SetOrigin(0, 1)
				view.SetCursor(1, 0)
				current = false
			}
			before := view.Buffer()
			ox, oy := view.Origin()
			cx, cy := view.Cursor()
			onUI = true
			callback()
			onUI = false
			releaseUI()
			require.NoError(t, <-returned)
			if invalidation == "stop" {
				assert.Zero(t, guardCalls, "stopped tasks must not consult UI ownership")
			}
			assert.Zero(t, paints)
			assert.Equal(t, before, view.Buffer())
			assert.Equal(t, ox, view.OriginX())
			assert.Equal(t, oy, view.OriginY())
			assert.Equal(t, cx, view.CursorX())
			assert.Equal(t, cy, view.CursorY())
		})
	}
}

func TestGuardedStringTaskViewport(t *testing.T) {
	for _, preserve := range []bool{false, true} {
		t.Run(map[bool]string{false: "changed target", true: "same target"}[preserve], func(t *testing.T) {
			view := detailsRenderView(t)
			task := &types.GuardedRenderStringTask{
				Str: strings.Repeat("refreshed content\n", 30), PreserveScroll: preserve,
				IsCurrent: func() bool { return true },
			}
			paint := func() { setGuardedStringContent(view, task.Str, task.PreserveScroll) }
			f := guardedStringTask(task, func(f func()) error { f(); return nil }, paint)
			require.NoError(t, f(tasks.TaskOpts{}))
			assert.Contains(t, view.Buffer(), "refreshed content")
			if preserve {
				assert.Equal(t, 8, view.OriginY())
				assert.Equal(t, 3, view.CursorY())
			} else {
				assert.Zero(t, view.OriginY())
				assert.Zero(t, view.CursorY())
				assert.Zero(t, view.CursorX())
			}
			// A shorter same-owner result clamps rather than showing blank space.
			task.Str = "short"
			require.NoError(t, f(tasks.TaskOpts{}))
			assert.Zero(t, view.OriginY())
			assert.Zero(t, view.CursorY())
		})
	}
}

func TestGuardedStringTaskChangedTargetStillResetsWhenLoadingIsSuperseded(t *testing.T) {
	view := detailsRenderView(t)
	gui := &Gui{}
	gui.paintGuardedStringContent(view, &types.GuardedRenderStringTask{Str: strings.Repeat("target A\n", 30), Key: "A"})
	view.SetOrigin(0, 18)
	view.SetCursor(2, 3)
	var callbacks []func()
	queue := func(f func()) error { callbacks = append(callbacks, f); return nil }
	loadingCurrent := true
	loading := &types.GuardedRenderStringTask{Str: "loading B", Key: "B", IsCurrent: func() bool { return loadingCurrent }}
	result := &types.GuardedRenderStringTask{Str: strings.Repeat("target B\n", 10), Key: "B", PreserveScroll: true, IsCurrent: func() bool { return true }}
	require.NoError(t, guardedStringTask(loading, queue, func() { gui.paintGuardedStringContent(view, loading) })(tasks.TaskOpts{}))
	loadingCurrent = false
	require.NoError(t, guardedStringTask(result, queue, func() { gui.paintGuardedStringContent(view, result) })(tasks.TaskOpts{}))
	for _, callback := range callbacks {
		callback()
	}
	assert.Contains(t, view.Buffer(), "target B")
	assert.Zero(t, view.OriginY(), "an unpainted loading task cannot consume B's reset")
	assert.Zero(t, view.CursorY())
	assert.Zero(t, view.CursorX())
}

func TestGuardedStringTaskPreservesOnlyActuallyDisplayedOwner(t *testing.T) {
	view := detailsRenderView(t)
	gui := &Gui{}
	task := &types.GuardedRenderStringTask{Str: strings.Repeat("target A\n", 30), Key: "A", PreserveScroll: true}
	gui.paintGuardedStringContent(view, task)
	view.SetOrigin(0, 12)
	view.SetCursor(1, 2)
	gui.paintGuardedStringContent(view, task)
	assert.Equal(t, 12, view.OriginY(), "same displayed target retains its viewport")
	assert.Equal(t, 2, view.CursorY())
	view.SetContent(strings.Repeat("another panel\n", 30))
	view.SetOrigin(0, 8)
	gui.paintGuardedStringContent(view, task)
	assert.Zero(t, view.OriginY(), "returning to Worktrees must not inherit another panel's viewport")
	view.SetOrigin(0, 12)
	task.Str = "shorter observation"
	gui.paintGuardedStringContent(view, task)
	assert.Zero(t, view.OriginY(), "same-target shorter content clamps")
}

type detailsRenderCompletion struct {
	gocui.Task
	done chan struct{}
}

func (task *detailsRenderCompletion) Done() {
	task.Task.Done()
	close(task.done)
}

func TestGuardedStringTaskManagerDoesNotPaintOutsideGuard(t *testing.T) {
	view := detailsRenderView(t)
	before := view.Buffer()
	queued := make(chan func(), 1)
	release, done := make(chan struct{}), make(chan struct{})
	releaseUI := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseUI)
	onUI := func(f func()) error { queued <- f; <-release; return nil }
	unguarded := func() { panic("string tasks must not invoke manager loading/reset/swap callbacks") }
	manager := tasks.NewViewBufferManager(utils.NewDummyLog(), view,
		unguarded, unguarded, unguarded, unguarded, unguarded, unguarded,
		func() gocui.Task { return &detailsRenderCompletion{Task: gocui.NewFakeTask(), done: done} }, onUI)
	task := &types.GuardedRenderStringTask{Str: "must not paint", Key: "source/generation/physical-checkout"}
	require.NoError(t, manager.NewTask(guardedStringTask(task, onUI, func() {
		setGuardedStringContent(view, task.Str, false)
	}), task.Key))
	select {
	case callback := <-queued:
		assert.Equal(t, task.Key, manager.GetTaskKey())
		callback() // nil guard fails closed, even when manager key changed
		releaseUI()
	case <-time.After(time.Second):
		t.Fatal("final UI write was not queued")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("render task did not finish")
	}
	assert.Equal(t, before, view.Buffer())
	assert.Equal(t, 8, view.OriginY())
	assert.Equal(t, 3, view.CursorY())
	assert.False(t, manager.IsLoading())
	assert.False(t, types.ContentIsDiff(task))
	assert.False(t, types.ContentIsDiff(types.NewRenderStringTask("ordinary message")))
}
