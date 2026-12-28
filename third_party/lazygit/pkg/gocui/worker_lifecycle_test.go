package gocui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestBackgroundWorkerStartsWithoutUILoop(t *testing.T) {
	// Native switch shutdown joins dispatched workers on the UI thread. Their
	// start must not depend on an event loop draining UI callbacks.
	g := &Gui{taskManager: newTaskManager(), userEvents: newUserEventQueue(), loopExited: make(chan struct{})}
	close(g.loopExited)
	done := make(chan struct{})
	g.OnWorkerBackground(func(Task) error {
		g.UpdateBackground(func(*Gui) error { t.Error("UI callback must not run"); return nil })
		close(done)
		return nil
	})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("background worker waited for the stopped UI loop")
	}
	event, queued := g.userEvents.dequeue()
	assert.True(t, queued, "completion enqueue must not wait for UI execution")
	if queued {
		event.task.Done()
	}
	g.WaitUntilIdle()
}
