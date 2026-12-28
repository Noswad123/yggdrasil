package helpers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/petermattis/goid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nativeDetailsBackend struct {
	*nativeFlowBackend
	read func(context.Context, worktreebackend.Selection) (worktreebackend.CheckoutDetails, error)
}

func (b *nativeDetailsBackend) ReadDetails(ctx context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
	return b.read(ctx, selection)
}

type nativeDetailsGUI struct {
	*nativeFlowGUI
	rendered []types.RefreshMainOpts
	static   types.Context
}

type nativeDetailsContext struct {
	*nativeSwitchContext
	static types.Context
}

func (c *nativeDetailsContext) CurrentSide() types.Context { return c.current }
func (c *nativeDetailsContext) CurrentStatic() types.Context {
	if c.static != nil {
		return c.static
	}
	return c.current
}

func (g *nativeDetailsGUI) Context() types.IContextMgr {
	g.checkUI()
	return &nativeDetailsContext{nativeSwitchContext: &nativeSwitchContext{current: g.current}, static: g.static}
}

func (g *nativeDetailsGUI) RenderToMainViews(opts types.RefreshMainOpts) {
	g.checkUI()
	g.rendered = append(g.rendered, opts)
}

func (g *nativeDetailsGUI) MainViewPairs() types.MainViewPairs {
	g.checkUI()
	return types.MainViewPairs{}
}

func (g *nativeDetailsGUI) text(t *testing.T) string {
	t.Helper()
	require.NotEmpty(t, g.rendered)
	return g.rendered[len(g.rendered)-1].Main.Task.(*types.GuardedRenderStringTask).Str
}

func newNativeDetailsTest(t *testing.T, read func(context.Context, worktreebackend.Selection) (worktreebackend.CheckoutDetails, error)) (*WorktreeHelper, *nativeDetailsGUI, *models.Worktree) {
	t.Helper()
	base := &nativeFlowBackend{apply: func(_ context.Context, review worktreebackend.Review) (worktreebackend.Outcome, error) {
		return worktreebackend.Outcome{Operation: review.Summary().Operation}, nil
	}}
	helper, gui, target := newNativeFlowTest(t, base)
	wrapped := &nativeDetailsGUI{nativeFlowGUI: gui}
	helper.c.IGuiCommon = wrapped
	helper.c.Embedded.Worktrees = &nativeDetailsBackend{nativeFlowBackend: base, read: read}
	target.Name = "target"
	return helper, wrapped, target
}

func nativeDetailsResult(selection worktreebackend.Selection) worktreebackend.CheckoutDetails {
	return worktreebackend.CheckoutDetails{Selection: selection, PrivateFiles: worktreebackend.PrivateFilesDetails{
		State: "observed", Files: []worktreebackend.PrivateFileStatus{{Path: "private.env", State: "linked"}},
	}}
}

func TestNativeDetailsReadRunsOffUIAndRendersInExistingMainPanel(t *testing.T) {
	ui := goid.Get()
	var captured worktreebackend.Selection
	helper, gui, row := newNativeDetailsTest(t, func(ctx context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
		assert.NotEqual(t, ui, goid.Get())
		assert.NoError(t, ctx.Err())
		_, bounded := ctx.Deadline()
		assert.True(t, bounded)
		captured = selection
		return nativeDetailsResult(selection), nil
	})
	foregroundRefresh := gui.g.NewTask()
	defer foregroundRefresh.Done()
	helper.RenderNativeDetails(row)
	assert.Contains(t, gui.text(t), helper.c.Tr.NativeDetailsLoading)
	helper.nativeWorkers.Wait()
	gui.static = &nativeSwitchListContext{selected: "main pane focus"}
	require.NoError(t, (<-gui.queued)())
	assert.Equal(t, "physical-source", captured.SourceReference)
	assert.Equal(t, row.Path, captured.Checkout.Path)
	assert.Equal(t, "registered-target", *captured.Checkout.ID)
	assert.Equal(t, helper.c.Tr.NativeDetailsTitle, gui.rendered[len(gui.rendered)-1].Main.Title)
	text := gui.text(t)
	assert.Contains(t, text, helper.c.Tr.NativeDetailsRegistered+": registered-target")
	assert.Contains(t, text, helper.c.Tr.NativeDetailsObserved)
	assert.Contains(t, text, "linked  private.env")
	assert.Contains(t, text, helper.c.Tr.NativeDetailsRuntime)
	assert.Contains(t, text, helper.c.Tr.NativeDetailsScope)
	assert.NotContains(t, text, helper.c.Tr.NativeDetailsLoading)
	assert.True(t, gui.rendered[len(gui.rendered)-1].Main.Task.(*types.GuardedRenderStringTask).IsCurrent(), "foreground refresh does not strand a read in Busy/Loading")
	assert.Empty(t, gui.menu.Items, "no extra browser or popup")
	assert.Zero(t, gui.refreshes)
	assert.Zero(t, gui.pauses.Load())
	assert.Empty(t, helper.c.Embedded.Lifecycle.Results())
}

func TestNativeDetailsDiscardStaleCompletions(t *testing.T) {
	for _, stale := range []string{"generation", "repo state", "context", "selection", "source path", "source ref", "target ref", "target ID", "inventory", "admission", "new render", "helper stop"} {
		t.Run(stale, func(t *testing.T) {
			helper, gui, row := newNativeDetailsTest(t, func(_ context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
				return nativeDetailsResult(selection), nil
			})
			helper.RenderNativeDetails(row)
			helper.nativeWorkers.Wait()
			switch stale {
			case "generation":
				gui.state.generation++
			case "repo state":
				gui.state.repo = &nativeRepoState{}
			case "context":
				gui.current = &nativeSwitchListContext{selected: "row"}
			case "selection":
				gui.current.(*nativeSwitchListContext).selected = "different"
			case "source path":
				gui.git.RepoPaths = git_commands.MockRepoPaths(nativePath("/different/repo"))
			case "source ref":
				gui.model.Worktrees[0].Selection.Checkout.Reference = "replaced-source"
			case "target ref":
				row.Selection.Checkout.Reference = "replaced-target"
			case "target ID":
				*row.Selection.Checkout.ID = "changed-ID"
			case "inventory":
				gui.model.WorktreesAvailable = false
			case "admission":
				session := helper.c.Embedded.Lifecycle
				require.NoError(t, session.Admit(nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "between-read-and-render"}}}, nil))
				session.Wait()
			case "new render":
				helper.RenderNativeDetails(nil)
			case "helper stop":
				helper.StopNativeSwitches()
			}
			renders := len(gui.rendered)
			require.NoError(t, (<-gui.queued)())
			assert.Len(t, gui.rendered, renders)
			assert.NotContains(t, gui.text(t), "private.env")
		})
	}
}

func TestNativeDetailsRefusalAndMismatchedResultNeverRenderPrivateRows(t *testing.T) {
	for _, kind := range []string{"error", "source", "source reference", "target", "target reference", "target ID", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			helper, gui, row := newNativeDetailsTest(t, func(ctx context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
				result := nativeDetailsResult(selection)
				switch kind {
				case "error":
					return result, errors.New("state_blocked\x1b[31m\nroot diagnostic")
				case "source":
					result.Selection.SourceDir = nativePath("/other")
				case "source reference":
					result.Selection.SourceReference = "other-source"
				case "target":
					result.Selection.Checkout.Path = nativePath("/other")
				case "target reference":
					result.Selection.Checkout.Reference = "other-target"
				case "target ID":
					id := "other"
					result.Selection.Checkout.ID = &id
				case "cancelled":
					return result, context.DeadlineExceeded
				}
				return result, nil
			})
			helper.RenderNativeDetails(row)
			helper.nativeWorkers.Wait()
			require.NoError(t, (<-gui.queued)())
			assert.Contains(t, gui.text(t), helper.c.Tr.NativeDetailsUnavailable)
			assert.NotContains(t, gui.text(t), "private.env")
			assert.NotContains(t, gui.text(t), "\x1b")
			if kind == "error" {
				assert.Contains(t, gui.text(t), `state_blocked\x1b[31m\nroot diagnostic`)
			}
		})
	}
}

func TestNativeDetailsDoesNotReadMissingOrBusyServices(t *testing.T) {
	for _, reason := range []string{"inventory", "source", "selection", "reader", "busy", "stopped", "empty"} {
		t.Run(reason, func(t *testing.T) {
			helper, gui, row := newNativeDetailsTest(t, func(context.Context, worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
				t.Error("details read despite unavailable/busy source")
				return worktreebackend.CheckoutDetails{}, nil
			})
			switch reason {
			case "inventory":
				gui.model.WorktreesAvailable = false
			case "source":
				gui.model.Worktrees[0].Selection.Checkout.Reference = ""
			case "selection":
				row.Selection = nil
			case "reader":
				helper.c.Embedded.Worktrees = &nativeFlowBackend{}
			case "busy":
				release := make(chan struct{})
				releaseApply := sync.OnceFunc(func() { close(release) })
				defer releaseApply()
				backend := helper.c.Embedded.Worktrees.(*nativeDetailsBackend).nativeFlowBackend
				backend.apply = func(ctx context.Context, _ worktreebackend.Review) (worktreebackend.Outcome, error) {
					<-release
					assert.NoError(t, ctx.Err())
					return worktreebackend.Outcome{}, nil
				}
				require.NoError(t, helper.c.Embedded.Lifecycle.Admit(nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "busy"}}}, nil))
			case "stopped":
				helper.StopNativeSwitches()
			case "empty":
				row = nil
			}
			helper.RenderNativeDetails(row)
			helper.nativeWorkers.Wait()
			assert.Empty(t, gui.queued)
			if reason == "busy" {
				assert.Contains(t, gui.text(t), helper.c.Tr.NativeDetailsBusy)
			}
		})
	}
}

func TestNativeDetailsResetCancelsAndJoinsRead(t *testing.T) {
	started := make(chan struct{})
	helper, gui, row := newNativeDetailsTest(t, func(ctx context.Context, _ worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
		close(started)
		<-ctx.Done()
		return worktreebackend.CheckoutDetails{}, ctx.Err()
	})
	helper.RenderNativeDetails(row)
	<-started
	helper.StopNativeSwitches()
	renders := len(gui.rendered)
	require.NoError(t, (<-gui.queued)())
	assert.Len(t, gui.rendered, renders)
	assert.Empty(t, helper.c.Embedded.Lifecycle.Results())
}

func TestNativeDetailsRepeatedRefreshDoesNotStarvePendingRead(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	releaseRead := sync.OnceFunc(func() { close(release) })
	defer releaseRead()
	var calls atomic.Int32
	helper, gui, row := newNativeDetailsTest(t, func(ctx context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		assert.NoError(t, ctx.Err(), "same-owner refresh does not cancel a slow read")
		return nativeDetailsResult(selection), nil
	})
	helper.RenderNativeDetails(row)
	<-started
	for range 10 {
		helper.RenderNativeDetails(row)
	}
	assert.Len(t, gui.rendered, 1)
	releaseRead()
	helper.nativeWorkers.Wait()
	helper.RenderNativeDetails(row) // Completion queued but not yet processed.
	assert.Len(t, gui.rendered, 1)
	require.NoError(t, (<-gui.queued)())
	assert.EqualValues(t, 1, calls.Load())
	assert.Contains(t, gui.text(t), "linked  private.env")
	helper.RenderNativeDetails(row)
	assert.Contains(t, gui.text(t), helper.c.Tr.NativeDetailsRefreshing)
	assert.True(t, gui.rendered[len(gui.rendered)-1].Main.Task.(*types.GuardedRenderStringTask).PreserveScroll)
	helper.nativeWorkers.Wait()
	require.NoError(t, (<-gui.queued)())
	assert.EqualValues(t, 2, calls.Load())
}

func TestNativeDetailsFinalPaintRetainsOwnershipFence(t *testing.T) {
	for _, stale := range []string{"generation", "side", "selection", "admission", "inventory", "stop", "new target"} {
		t.Run(stale, func(t *testing.T) {
			helper, gui, row := newNativeDetailsTest(t, func(_ context.Context, selection worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
				return nativeDetailsResult(selection), nil
			})
			helper.RenderNativeDetails(row)
			loading := gui.rendered[0].Main.Task.(*types.GuardedRenderStringTask)
			helper.nativeWorkers.Wait()
			require.NoError(t, (<-gui.queued)())
			final := gui.rendered[len(gui.rendered)-1].Main.Task.(*types.GuardedRenderStringTask)
			assert.False(t, loading.IsCurrent(), "older loading task cannot overwrite the result")
			assert.True(t, final.IsCurrent())
			switch stale {
			case "generation":
				gui.state.generation++
			case "side":
				gui.current = &nativeSwitchListContext{selected: "different"}
			case "selection":
				gui.current.(*nativeSwitchListContext).selected = "different"
			case "admission":
				session := helper.c.Embedded.Lifecycle
				require.NoError(t, session.Admit(nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "after-native-callback"}}}, nil))
				session.Wait()
			case "inventory":
				gui.model.WorktreesAvailable = false
			case "stop":
				helper.StopNativeSwitches()
			case "new target":
				helper.RenderNativeDetails(nil)
			}
			assert.False(t, final.IsCurrent(), "the downstream final UI write must reject this stale task")
		})
	}
}

func TestNativeDetailsTextEscapesAndDistinguishesPrivateStates(t *testing.T) {
	helper, _, row := newNativeDetailsTest(t, nil)
	selection := cloneWorktreeSelection(row.Selection)
	raw := strings.Repeat("x", 2100) + "\x1b[31m\n\t\u202e-tail"
	selection.Checkout.Path, selection.Checkout.Branch, selection.Checkout.Head = raw, raw, raw
	selection.Checkout.Reference, selection.CommonDir = raw, raw
	*selection.Checkout.ID = raw
	selection.Checkout.Main, selection.Checkout.Locked, selection.Checkout.Detached = true, true, true
	for _, state := range []string{"observed", "unconfigured", "busy", "blocked", "limit", "unavailable"} {
		details := worktreebackend.CheckoutDetails{Selection: selection, PrivateFiles: worktreebackend.PrivateFilesDetails{
			State: state,
			Files: []worktreebackend.PrivateFileStatus{{Path: raw, State: "linked"}},
		}}
		text := helper.nativeDetailsText(raw, selection, &details, "")
		assert.Contains(t, text, nativeDisplayText(raw))
		assert.Contains(t, text, helper.nativePrivateDetailsState(state))
		assert.Contains(t, text, helper.c.Tr.NativeDetailsRuntime)
		assert.False(t, strings.ContainsAny(text, "\x1b\t\u202e"))
		assert.Contains(t, text, "-tail", "full identities are never truncated")
		if state == "observed" {
			assert.Contains(t, text, "linked  "+nativeDisplayText(raw))
		} else {
			assert.NotContains(t, text, "linked  ", "unavailable states never retain prior private rows")
		}
	}
}
