package gui

import (
	"context"
	"errors"
	"sync"

	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/utils"
)

// WatchRootContext captures the initialized local g, never the replaceable gui.g.
// Queueing is nonblocking and the watcher is always joined before terminal close.
func WatchRootContext(ctx context.Context, g *gocui.Gui) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go utils.Safe(func() {
		defer close(done)
		select {
		case <-ctx.Done():
			g.UpdateBackground(func(*gocui.Gui) error { return gocui.ErrQuit })
		case <-stop:
		}
	})
	var once sync.Once
	return func() { once.Do(func() { close(stop); <-done }) }
}

func (gui *Gui) CloseNativeAdmission() {
	if gui.Common != nil && gui.Embedded != nil {
		gui.Embedded.Lifecycle.CloseAdmission()
	}
}

func (gui *Gui) WaitNativeApply() {
	if gui.Common != nil && gui.Embedded != nil {
		gui.Embedded.Lifecycle.Wait()
	}
}

// Terminal-window focus does not invoke MenuContext.HandleFocus. Keep input
// prefixes local to that focus lifetime without refocusing (and scrolling) the
// popup or changing any of the existing terminal-focus behavior.
func (gui *Gui) withNativePromptFocusReset(next func(bool) error) func(bool) error {
	return func(focused bool) error {
		if gui.State != nil && gui.State.Contexts != nil && gui.State.Contexts.Menu != nil {
			gui.State.Contexts.Menu.ResetPromptKeySequence()
		}
		return next(focused)
	}
}

func (gui *Gui) interceptNativeKey(key gocui.Key) (bool, error) {
	if gui.Common != nil && gui.Embedded != nil && gui.Embedded.Lifecycle != nil && key.Equals(gocui.NewKeyStrMod("c", gocui.ModCtrl)) {
		if gui.Embedded.Lifecycle.Busy() {
			gui.Embedded.Lifecycle.Cancel()
		}
		if errors.Is(gui.Embedded.Lifecycle.Err(), context.Canceled) {
			return true, gocui.ErrQuit
		}
	}
	if gui.State == nil || gui.State.Contexts == nil || gui.State.Contexts.Menu == nil {
		return false, nil
	}
	menu := gui.State.Contexts.Menu
	if gui.c.Context().Current() != menu || (!menu.ExplicitReview() && !menu.ScrollablePrompt()) {
		return false, nil
	}
	return menu.HandleReviewKey(key)
}
