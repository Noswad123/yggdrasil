package gui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type inspectLifecycleBackend struct {
	transactionBackend
	lifecycleBackend
	inspect func(context.Context, worktreebackend.Source, string) (worktreebackend.Inspection, error)
}

// The fixture has no event loop. Dispatch popup creation synchronously on its
// test/UI thread, but keep worker completions queued until the test paints them.
type inspectLifecycleGUI struct {
	*transactionGUI
	gui          *Gui
	pendingMenus chan types.CreateMenuOptions
}

func (g *inspectLifecycleGUI) Menu(opts types.CreateMenuOptions) error {
	if g.pendingMenus != nil {
		g.pendingMenus <- opts
		return nil
	}
	return g.gui.createMenu(opts)
}

func (g *inspectLifecycleGUI) Prompt(opts types.PromptOpts) {
	g.gui.helpers.Confirmation.CreatePopupPanel(context.Background(), types.CreatePopupPanelOpts{
		Title: opts.Title, Editable: true, HandleConfirmPrompt: opts.HandleConfirm,
		HandleClose: opts.HandleClose, PreserveWhitespace: opts.PreserveWhitespace,
	})
}

func (b *inspectLifecycleBackend) InspectOperation(ctx context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
	return b.inspect(ctx, source, id)
}

func TestNativeInspectLoadingRealMenuLifecycle(t *testing.T) {
	for _, change := range []string{"source ref", "inventory unavailable", "session completed", "session busy", "replacement menu", "replacement menu and source ref", "replacement prompt", "new request", "Back", "reset", "quit", "deadline", "selection only", "queued result replaced", "queued result source changed"} {
		t.Run(change, func(t *testing.T) {
			gui := nativeMenuLayoutFixture(t, 100, 30)
			driver := gui.c.IGuiCommon.(*transactionGUI)
			bridge := &inspectLifecycleGUI{transactionGUI: driver, gui: gui}
			gui.c.IGuiCommon = bridge
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			applyRelease := make(chan struct{})
			unblockApply := sync.OnceFunc(func() { close(applyRelease) })
			defer unblockApply()
			backend := &inspectLifecycleBackend{}
			backend.inspect = func(ctx context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
				if change == "deadline" {
					assert.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
				}
				// Even a backend returning evidence after cancellation must not
				// promote it to a result dialog.
				return worktreebackend.Inspection{Source: source, OperationID: id, Historical: true, Disposition: "inspection-evidence"}, nil
			}
			backend.apply = func(ctx context.Context) (worktreebackend.Outcome, error) {
				if change == "session busy" {
					<-applyRelease
				}
				assert.NoError(t, ctx.Err(), "inspection cleanup must not cancel admitted Apply")
				return worktreebackend.Outcome{Disposition: "mutation-outcome", Unconfirmed: true}, nil
			}
			gui.Embedded.Worktrees = backend
			session := worktreebackend.NewSession(context.Background(), backend)
			gui.Embedded.Lifecycle = session
			t.Cleanup(func() { session.CloseAdmission(); session.Wait() })
			source := gui.git.RepoPaths.WorktreePath()
			gui.State.Model.WorktreesAvailable = true
			gui.State.Model.Worktrees = []*models.Worktree{
				{Path: source, IsCurrent: true, Selection: &worktreebackend.Selection{
					SourceDir: source, RepoID: "repo", CommonDir: "common", Checkout: worktreebackend.Checkout{Path: source, Reference: "physical-source", Available: true},
				}},
				{Path: source + "/missing", IsPrunable: true, IsPathMissing: true},
			}
			gui.State.ContextMgr.Push(gui.State.Contexts.Worktrees, types.OnFocusOpts{})
			if change != "selection only" {
				gui.State.Contexts.Worktrees.SetSelection(1)
			}
			if change == "deadline" {
				ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
				defer cancel()
				gui.Embedded.Context = ctx
			}
			require.NoError(t, gui.helpers.Worktree.NativeInspectOperation())
			gui.Views.Prompt.TextArea.TypeString("12345678-1234-4234-8234-123456789abc")
			require.NoError(t, gui.State.Contexts.Prompt.State.OnConfirm())
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("inspection worker did not start")
			}
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
			menu := gui.State.Contexts.Menu
			require.Same(t, menu, gui.c.Context().Current())
			require.Contains(t, menu.GetPrompt(), gui.Tr.NativeInspectLoading)
			loadingItem := menu.GetSelected()
			replacement := &types.MenuItem{Label: "unrelated replacement", OnPress: func() error { return nil }}
			switch change {
			case "source ref":
				gui.State.Model.Worktrees[0].Selection.Checkout.Reference = "replacement-source"
			case "inventory unavailable":
				gui.State.Model.WorktreesAvailable = false
			case "session completed", "session busy":
				require.NoError(t, session.Admit(lifecycleReview{}, nil))
				if change == "session completed" {
					session.Wait()
				}
			case "replacement menu", "replacement menu and source ref":
				if change == "replacement menu and source ref" {
					gui.State.Model.Worktrees[0].Selection.Checkout.Reference = "replacement-source"
				}
				require.NoError(t, gui.createMenu(types.CreateMenuOptions{
					Title: "replacement", Prompt: "unrelated popup must survive", HideCancel: true,
					Items: []*types.MenuItem{replacement},
				}))
			case "replacement prompt":
				gui.c.Prompt(types.PromptOpts{Title: "unrelated prompt"})
			case "new request":
				require.NoError(t, gui.helpers.Worktree.NativeInspectOperation())
			case "Back":
				require.NoError(t, menu.OnMenuPress(loadingItem))
			case "reset", "quit":
				gui.StopNativeSwitches()
			case "selection only":
				// A missing/prunable target still has no bearing on this
				// repository-scoped read's source ownership.
				gui.State.Contexts.Worktrees.SetSelection(1)
			case "queued result replaced", "queued result source changed":
				bridge.pendingMenus = make(chan types.CreateMenuOptions, 1)
			}
			before := session.Results()
			if change != "deadline" {
				unblock()
			}
			var completion func() error
			select {
			case completion = <-driver.completion:
			case <-time.After(5 * time.Second):
				t.Fatal("finished inspection did not queue UI cleanup")
			}
			require.NoError(t, completion())
			if bridge.pendingMenus != nil {
				require.Len(t, bridge.pendingMenus, 1)
				pending := <-bridge.pendingMenus
				if change == "queued result replaced" {
					require.NoError(t, gui.createMenu(types.CreateMenuOptions{
						Title: "replacement", Prompt: "unrelated popup must survive", HideCancel: true,
						Items: []*types.MenuItem{replacement},
					}))
				} else {
					gui.State.Model.WorktreesAvailable = false
				}
				require.NoError(t, gui.createMenu(pending), "queued creation must recheck live ownership too")
			}
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
			assert.Equal(t, before, session.Results(), "read cleanup cannot alter mutation outcomes")
			switch change {
			case "replacement menu", "replacement menu and source ref", "queued result replaced":
				assert.Same(t, menu, gui.c.Context().Current())
				assert.Same(t, replacement, menu.GetSelected())
				assert.Equal(t, "unrelated popup must survive", menu.GetPrompt())
				assert.Contains(t, nativeMenuVisibleText(t, gui), "unrelated popup must survive")
			case "replacement prompt", "new request":
				assert.Same(t, gui.State.Contexts.Prompt, gui.c.Context().Current())
				assert.True(t, gui.Views.Prompt.Visible)
			case "selection only":
				assert.Same(t, menu, gui.c.Context().Current())
				assert.Contains(t, menu.GetPrompt(), "inspection-evidence")
				assert.NotContains(t, menu.GetPrompt(), gui.Tr.NativeInspectLoading)
			default:
				assert.NotSame(t, menu, gui.c.Context().Current(), "finished/stale loading dialog must actually close")
				assert.False(t, gui.Views.Menu.Visible)
			}
			if change != "selection only" {
				assert.NotContains(t, menu.GetPrompt(), "inspection-evidence", "stale evidence cannot be promoted")
			}
			unblockApply()
			session.Wait()
			if strings.HasPrefix(change, "session ") {
				require.Len(t, session.Outcomes(), 1)
				assert.Equal(t, "mutation-outcome", session.Outcomes()[0].Disposition)
				assert.True(t, session.Outcomes()[0].Unconfirmed)
			} else {
				assert.Zero(t, session.Generation())
				assert.Empty(t, session.Results())
			}
		})
	}
}

func TestNativeInspectReadOnlyScrollableLayout(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {140, 42}} {
		gui := nativeMenuLayoutFixture(t, size[0], size[1])
		back := 0
		open := func() {
			t.Helper()
			require.NoError(t, gui.createMenu(types.CreateMenuOptions{
				Title: gui.Tr.NativeInspectTitle, HideCancel: true, ScrollablePrompt: true,
				Prompt:   gui.Tr.NativeInspectNotice + "\n" + gui.Tr.NativeInspectLookup + ": /current\n" + strings.Repeat("historical evidence\n", 80) + "evidence-tail",
				OnCancel: func() error { back++; return nil },
				Items:    []*types.MenuItem{{Label: gui.Tr.NativeBack, OnPress: func() error { back++; return nil }}},
			}))
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
		}
		open()
		assert.Zero(t, gui.Views.Menu.OriginY())
		assert.Contains(t, nativeMenuVisibleText(t, gui), "HISTORICAL ONLY")
		for _, key := range []gocui.Key{gocui.NewKeyStrMod("d", gocui.ModCtrl), gocui.NewKeyStrMod("u", gocui.ModCtrl), gocui.NewKeyRune('g'), gocui.NewKeyRune('g'), gocui.NewKeyRune('G')} {
			handled, err := gui.interceptNativeKey(key)
			require.NoError(t, err)
			assert.True(t, handled)
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
		}
		assert.Contains(t, nativeMenuVisibleText(t, gui), "evidence-tail")
		assert.Contains(t, nativeMenuVisibleText(t, gui), gui.Tr.NativeBack)
		handled, err := gui.interceptNativeKey(gocui.NewKeyRune('y'))
		require.NoError(t, err)
		assert.False(t, handled, "ordinary y is not a native Apply action")
		assert.Zero(t, back)
		for _, route := range []string{"Enter", "Esc"} {
			menu := gui.State.Contexts.Menu
			assert.False(t, menu.ExplicitReview())
			// Ordinary menu confirmation and cancellation both close this
			// Back-only dialog; neither routes through review approval.
			if route == "Enter" {
				require.NoError(t, menu.OnMenuPress(menu.GetSelected()))
			} else {
				require.NoError(t, menu.OnMenuPress(nil))
			}
			open()
		}
		assert.Equal(t, 2, back)
	}
}
