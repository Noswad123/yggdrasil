package helpers

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/petermattis/goid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nativeFlowBackend struct {
	nativeSwitchBackend
	create func(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error)
	remove func(context.Context, worktreebackend.Selection, worktreebackend.RemoveOptions) (worktreebackend.Preparation, error)
	apply  func(context.Context, worktreebackend.Review) (worktreebackend.Outcome, error)
}

func (b *nativeFlowBackend) PrepareCreate(ctx context.Context, s worktreebackend.Source, o worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
	return b.create(ctx, s, o)
}

func (b *nativeFlowBackend) PrepareRemove(ctx context.Context, s worktreebackend.Selection, o worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
	return b.remove(ctx, s, o)
}

func (b *nativeFlowBackend) Apply(ctx context.Context, r worktreebackend.Review) (worktreebackend.Outcome, error) {
	return b.apply(ctx, r)
}

type nativeFlowReview struct{ summary worktreebackend.ReviewSummary }

func (r nativeFlowReview) Summary() worktreebackend.ReviewSummary { return r.summary }

type nativeFlowGUI struct {
	*nativeSwitchGUI
	model     types.Model
	menu      types.CreateMenuOptions
	prompt    types.PromptOpts
	refreshes int
	pauses    atomic.Int32
	statuses  atomic.Int32
}

func (g *nativeFlowGUI) Model() *types.Model { g.checkUI(); return &g.model }
func (g *nativeFlowGUI) Menu(opts types.CreateMenuOptions) error {
	g.checkUI()
	g.menu = opts
	return nil
}
func (g *nativeFlowGUI) Prompt(opts types.PromptOpts) { g.checkUI(); g.prompt = opts }
func (g *nativeFlowGUI) Refresh(types.RefreshOptions) { g.checkUI(); g.refreshes++ }
func (g *nativeFlowGUI) PauseBackgroundRefreshes(pause bool) {
	if pause {
		g.pauses.Add(1)
	} else {
		g.pauses.Add(-1)
	}
}

func (g *nativeFlowGUI) ShowWaitingStatus(string) func() {
	g.checkUI()
	g.statuses.Add(1)
	return sync.OnceFunc(func() { g.statuses.Add(-1) })
}

func newNativeFlowTest(t *testing.T, b *nativeFlowBackend) (*WorktreeHelper, *nativeFlowGUI, *models.Worktree) {
	t.Helper()
	helper, base, target := newNativeSwitchTest(t, b)
	sourcePath := nativePath("/captured/source")
	base.git.RepoPaths = git_commands.MockRepoPaths(sourcePath)
	gui := &nativeFlowGUI{nativeSwitchGUI: base}
	gui.model.WorktreesAvailable = true
	gui.model.Worktrees = []*models.Worktree{{IsCurrent: true, Path: sourcePath, Selection: &worktreebackend.Selection{
		SourceDir: sourcePath, RepoID: "repo", CommonDir: "common", Checkout: worktreebackend.Checkout{Path: sourcePath, Available: true, Reference: "physical-source"},
	}}}
	id := "registered-target"
	target.Path = nativePath("/captured/target")
	target.Selection = &worktreebackend.Selection{SourceDir: sourcePath, RepoID: "repo", CommonDir: "common", Checkout: worktreebackend.Checkout{Path: target.Path, Available: true, Reference: "physical-target", ID: &id}}
	gui.model.Worktrees = append(gui.model.Worktrees, target)
	helper.c.IGuiCommon = gui
	helper.c.Embedded.Lifecycle = worktreebackend.NewSession(context.Background(), b)
	t.Cleanup(func() { helper.c.Embedded.Lifecycle.CloseAdmission(); helper.c.Embedded.Lifecycle.Wait() })
	return helper, gui, target
}

func nativeMenuPress(t *testing.T, gui *nativeFlowGUI, prefix string) {
	t.Helper()
	for _, item := range gui.menu.Items {
		if strings.HasPrefix(item.Label, prefix) {
			require.NoError(t, item.OnPress())
			return
		}
	}
	t.Fatalf("missing menu item %q", prefix)
}

func TestNativeCreateDraftChoicesPreviewAndOneShotApply(t *testing.T) {
	ui := goid.Get()
	var capturedSource worktreebackend.Source
	var capturedOptions worktreebackend.CreateOptions
	backend := &nativeFlowBackend{create: func(ctx context.Context, source worktreebackend.Source, options worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
		assert.NotEqual(t, ui, goid.Get())
		capturedSource, capturedOptions = source, options
		return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{Source: source, OperationID: "create-one"}, Action: "create", Path: "resolved-path", BranchMode: options.Mode, Branch: options.Branch}}}, nil
	}, apply: func(ctx context.Context, review worktreebackend.Review) (worktreebackend.Outcome, error) {
		assert.NotEqual(t, ui, goid.Get())
		return worktreebackend.Outcome{Operation: review.Summary().Operation, Action: "create", Disposition: "complete"}, nil
	}}
	helper, gui, _ := newNativeFlowTest(t, backend)
	require.NoError(t, helper.NativeNewWorktree())
	require.NoError(t, gui.prompt.HandleConfirm("feature"))
	assert.Equal(t, helper.c.Tr.NativeBack, gui.menu.Items[0].Label)
	nativeMenuPress(t, gui, helper.c.Tr.NativeMode)
	assert.Contains(t, gui.menu.Items[1].Label, string(worktreebackend.BranchExisting))
	for _, item := range gui.menu.Items {
		assert.False(t, strings.HasPrefix(item.Label, helper.c.Tr.NativeBase))
	}
	nativeMenuPress(t, gui, helper.c.Tr.NativePreview)
	helper.nativeWorkers.Wait()
	require.NoError(t, (<-gui.queued)())
	assert.Equal(t, "physical-source", capturedSource.Reference)
	assert.Equal(t, worktreebackend.CreateOptions{Mode: worktreebackend.BranchExisting, Branch: "feature"}, capturedOptions)
	assert.True(t, gui.menu.ExplicitReview)
	assert.True(t, gui.menu.HideCancel)
	require.Len(t, gui.menu.Items, 2)
	assert.Contains(t, gui.menu.Prompt, "resolved-path")
	apply := gui.menu.Items[1].OnPress
	require.NoError(t, apply())
	assert.ErrorIs(t, apply(), worktreebackend.ErrReviewConsumed)
	helper.c.Embedded.Lifecycle.Wait()
	helper.nativeWorkers.Wait()
	require.Len(t, helper.c.Embedded.Lifecycle.Outcomes(), 1)
	require.NoError(t, (<-gui.queued)())
	assert.Equal(t, 1, gui.refreshes)
}

func TestNativeRemoveDraftAcknowledgementsAndCapturedTarget(t *testing.T) {
	var selection worktreebackend.Selection
	var options worktreebackend.RemoveOptions
	backend := &nativeFlowBackend{remove: func(_ context.Context, s worktreebackend.Selection, o worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
		selection, options = s, o
		return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "remove-one"}}}}, nil
	}}
	helper, gui, target := newNativeFlowTest(t, backend)
	require.NoError(t, helper.NativeRemoveWorktree(target))
	for _, item := range gui.menu.Items {
		if item.Label == helper.c.Tr.NativePreview {
			assert.EqualError(t, item.OnPress(), helper.c.Tr.NativeAcknowledgements)
		}
	}
	nativeMenuPress(t, gui, helper.c.Tr.NativeQuiescent)
	nativeMenuPress(t, gui, helper.c.Tr.NativeForce)
	assert.Equal(t, types.MenuWidgetCheckboxUnselected, gui.menu.Items[1].Widget, "changing force resets target quiescence")
	nativeMenuPress(t, gui, helper.c.Tr.NativeQuiescent)
	for _, item := range gui.menu.Items {
		if item.Label == helper.c.Tr.NativePreview {
			assert.EqualError(t, item.OnPress(), helper.c.Tr.NativeAcknowledgements)
		}
	}
	nativeMenuPress(t, gui, helper.c.Tr.NativeForceLoss)
	nativeMenuPress(t, gui, helper.c.Tr.NativePreview)
	*target.Selection.Checkout.ID = "changed-after-dispatch"
	target.Selection.Checkout.Reference = "changed-after-dispatch"
	helper.nativeWorkers.Wait()
	assert.Equal(t, "registered-target", *selection.Checkout.ID)
	assert.Equal(t, "physical-target", selection.Checkout.Reference)
	assert.Equal(t, "physical-source", selection.SourceReference)
	assert.Equal(t, worktreebackend.RemoveOptions{Quiescent: true, Force: true, ForceLoss: true}, options)
}

func TestNativeRemoveNormalPreviewNeverEscalatesForce(t *testing.T) {
	calls := 0
	backend := &nativeFlowBackend{remove: func(_ context.Context, _ worktreebackend.Selection, options worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
		calls++
		assert.Equal(t, worktreebackend.RemoveOptions{Quiescent: true}, options)
		return worktreebackend.Preparation{Outcome: &worktreebackend.Outcome{Disposition: "refused", Diagnostic: "force required"}}, nil
	}}
	helper, gui, row := newNativeFlowTest(t, backend)
	require.NoError(t, helper.NativeRemoveWorktree(row))
	nativeMenuPress(t, gui, helper.c.Tr.NativeQuiescent)
	nativeMenuPress(t, gui, helper.c.Tr.NativePreview)
	helper.nativeWorkers.Wait()
	require.NoError(t, (<-gui.queued)())
	assert.Equal(t, 1, calls)
	assert.False(t, gui.menu.ExplicitReview)
	assert.Contains(t, gui.menu.Prompt, "refused")
	assert.Empty(t, helper.c.Embedded.Lifecycle.Results())
}

func TestNativePreviewCompletionRejectsStaleRead(t *testing.T) {
	for _, stale := range []string{"generation", "selection", "physical source", "draft", "replacement draft", "inventory unavailable", "helper stop"} {
		t.Run(stale, func(t *testing.T) {
			backend := &nativeFlowBackend{create: func(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
				return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "preview"}}}}, nil
			}}
			helper, gui, _ := newNativeFlowTest(t, backend)
			draft, err := helper.nativeDraft()
			require.NoError(t, err)
			require.NoError(t, helper.nativePreview(draft))
			helper.nativeWorkers.Wait()
			switch stale {
			case "generation":
				gui.state.generation++
			case "selection":
				gui.current.(*nativeSwitchListContext).selected = "another-row"
			case "physical source":
				gui.model.Worktrees[0].Selection.Checkout.Reference = "replaced-source"
			case "draft":
				draft.version++
			case "replacement draft":
				_, err := helper.nativeDraft()
				require.NoError(t, err)
			case "inventory unavailable":
				gui.model.WorktreesAvailable = false
			case "helper stop":
				helper.StopNativeSwitches()
			}
			require.NoError(t, (<-gui.queued)())
			assert.False(t, gui.menu.ExplicitReview)
		})
	}
}

type nativeCancelContext struct{ types.IContextMgr }

func (*nativeCancelContext) Pop() {}

type nativeCancelGUI struct{ types.IGuiCommon }

func (*nativeCancelGUI) Views() types.Views         { return types.Views{} }
func (*nativeCancelGUI) Context() types.IContextMgr { return &nativeCancelContext{} }

func TestNativeReviewBackAndCancelInvalidateRetainedApply(t *testing.T) {
	for _, exit := range []string{"Back", "cancel", "Enter", "Esc", "Back unavailable", "cancel unavailable", "Enter unavailable", "Esc unavailable"} {
		t.Run(exit, func(t *testing.T) {
			helper, gui, _ := newNativeFlowTest(t, &nativeFlowBackend{apply: func(context.Context, worktreebackend.Review) (worktreebackend.Outcome, error) {
				return worktreebackend.Outcome{}, nil
			}})
			draft, err := helper.nativeDraft()
			require.NoError(t, err)
			review := nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{Source: draft.source, OperationID: "canceled-review"}, Action: "create", Path: "resolved"}}
			require.NoError(t, helper.nativeReview(draft, review))
			old := gui.menu
			apply := old.Items[1].OnPress
			version := draft.version
			if strings.HasSuffix(exit, " unavailable") {
				gui.model.WorktreesAvailable = false
			}
			route := strings.TrimSuffix(exit, " unavailable")
			switch route {
			case "Back":
				require.NoError(t, old.Items[0].OnPress())
			case "cancel":
				require.NoError(t, old.OnCancel())
			default:
				menu := guiContext.NewMenuContext(&guiContext.ContextCommon{Common: helper.c.Common, IGuiCommon: &nativeCancelGUI{}})
				menu.SetMenuItems(old.Items, nil)
				menu.SetOnCancel(old.OnCancel)
				menu.SetExplicitReview(true)
				menu.SetSelection(1)
				key := gocui.KeyEnter
				if route == "Esc" {
					key = gocui.KeyEsc
				}
				handled, err := menu.HandleReviewKey(gocui.NewKeyName(key))
				require.NoError(t, err)
				assert.True(t, handled)
			}
			gui.model.WorktreesAvailable = true
			assert.Greater(t, draft.version, version)
			assert.True(t, draft.valid(), "review Back may return to the same draft")
			assert.True(t, old.Skip())
			assert.ErrorIs(t, apply(), worktreebackend.ErrReviewConsumed)
			helper.c.Embedded.Lifecycle.Wait()
			helper.nativeWorkers.Wait()
			assert.Empty(t, helper.c.Embedded.Lifecycle.Results(), "retained callback must never admit the canceled review")
			assert.False(t, helper.c.Embedded.Lifecycle.Busy())
			// A new review still works: Back did not close or cancel the session.
			review.summary.Operation.OperationID = "fresh-review"
			require.NoError(t, helper.nativeReview(draft, review))
			fresh := gui.menu
			require.NoError(t, old.OnCancel())
			assert.False(t, fresh.Skip(), "repeated old cancellation must not invalidate the fresh review")
			require.NoError(t, fresh.Items[1].OnPress())
			helper.c.Embedded.Lifecycle.Wait()
			helper.nativeWorkers.Wait()
			require.Len(t, helper.c.Embedded.Lifecycle.Results(), 1)
		})
	}
}

func TestNativeDraftExitInvalidatesRetainedPromptsAndMenuCallbacks(t *testing.T) {
	for _, exit := range []string{"initial prompt", "Back", "menu cancel", "edit prompt", "initial prompt unavailable", "Back unavailable", "menu cancel unavailable", "edit prompt unavailable"} {
		t.Run(exit, func(t *testing.T) {
			helper, gui, _ := newNativeFlowTest(t, &nativeFlowBackend{create: func(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
				t.Error("canceled draft prepared again")
				return worktreebackend.Preparation{}, errors.New("unexpected preview")
			}})
			require.NoError(t, helper.NativeNewWorktree())
			initial := gui.prompt
			var old types.CreateMenuOptions
			var edit types.PromptOpts
			cancel := func(close func() error) {
				if strings.HasSuffix(exit, " unavailable") {
					gui.model.WorktreesAvailable = false
				}
				require.NoError(t, close())
				gui.model.WorktreesAvailable = true
			}
			route := strings.TrimSuffix(exit, " unavailable")
			if route == "initial prompt" {
				cancel(initial.HandleClose)
			} else {
				require.NoError(t, initial.HandleConfirm("feature"))
				old = gui.menu
				switch route {
				case "Back":
					cancel(old.Items[0].OnPress)
				case "menu cancel":
					cancel(old.OnCancel)
				case "edit prompt":
					nativeMenuPress(t, gui, helper.c.Tr.NativeBranch)
					edit = gui.prompt
					cancel(edit.HandleClose)
				}
				assert.True(t, old.Skip())
			}
			gui.menu = types.CreateMenuOptions{}
			gui.prompt = types.PromptOpts{}
			require.NoError(t, initial.HandleConfirm("resurrected"))
			for _, item := range old.Items {
				require.NoError(t, item.OnPress())
			}
			if edit.HandleConfirm != nil {
				require.NoError(t, edit.HandleConfirm("resurrected-edit"))
			}
			helper.nativeWorkers.Wait()
			assert.Empty(t, gui.menu.Items)
			assert.Nil(t, gui.prompt.HandleConfirm)
			assert.Empty(t, gui.queued)
			assert.Empty(t, helper.c.Embedded.Lifecycle.Results())
			require.NoError(t, helper.NativeNewWorktree(), "canceling a draft must not close admission")
			require.NoError(t, gui.prompt.HandleConfirm("fresh"))
			assert.NotEmpty(t, gui.menu.Items)
		})
	}
}

func TestNativeDraftCancelInvalidatesQueuedPreviewCompletion(t *testing.T) {
	helper, gui, _ := newNativeFlowTest(t, &nativeFlowBackend{create: func(_ context.Context, source worktreebackend.Source, _ worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
		return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Action: "create", Operation: worktreebackend.Operation{Source: source, OperationID: "pending"}}}}, nil
	}})
	require.NoError(t, helper.NativeNewWorktree())
	require.NoError(t, gui.prompt.HandleConfirm("feature"))
	cancel := gui.menu.OnCancel
	nativeMenuPress(t, gui, helper.c.Tr.NativePreview)
	helper.nativeWorkers.Wait()
	require.NoError(t, cancel())
	gui.menu = types.CreateMenuOptions{}
	require.NoError(t, (<-gui.queued)())
	assert.Empty(t, gui.menu.Items)
}

func TestNativeUnavailableInventoryRejectsRetainedRowsAndReview(t *testing.T) {
	helper, gui, target := newNativeFlowTest(t, &nativeFlowBackend{})
	draft, err := helper.nativeDraft()
	require.NoError(t, err)
	require.NoError(t, helper.nativeReview(draft, nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{Source: draft.source, OperationID: "stale-inventory"}, Action: "remove"}}))
	apply, skip := gui.menu.Items[1].OnPress, gui.menu.Skip
	gui.model.WorktreesAvailable = false
	require.NotEmpty(t, gui.model.Worktrees, "last-good rows remain visible")
	_, err = helper.nativeSource()
	assert.Error(t, err)
	assert.NotNil(t, helper.NativeDisabledReason())
	assert.NotNil(t, helper.NativeRemoveReason(target))
	assert.Error(t, helper.NativeNewWorktree())
	assert.Error(t, helper.NativeRemoveWorktree(target))
	assert.True(t, skip())
	require.NoError(t, apply())
	assert.Empty(t, helper.c.Embedded.Lifecycle.Results())
	assert.False(t, helper.c.Embedded.Lifecycle.Busy())
}

func TestNativeReviewLabelsActionSourceTargetAndApplicableChoices(t *testing.T) {
	for _, action := range []string{"create", "remove"} {
		t.Run(action, func(t *testing.T) {
			helper, gui, _ := newNativeFlowTest(t, &nativeFlowBackend{})
			draft, err := helper.nativeDraft()
			require.NoError(t, err)
			summary := worktreebackend.ReviewSummary{
				Action: action, Operation: worktreebackend.Operation{Source: draft.source, OperationID: "labelled"},
				Path: "resolved-target", BranchMode: worktreebackend.BranchNew, Branch: "feature", BaseCommit: "base-commit", Force: true, Quiescent: true,
				CheckoutRef: "opaque-target-reference", Warnings: []string{"native warning"},
			}
			require.NoError(t, helper.nativeReview(draft, nativeFlowReview{summary}))
			prompt := gui.menu.Prompt
			assert.Contains(t, prompt, helper.c.Tr.NativeAction+": "+action)
			assert.Contains(t, prompt, helper.c.Tr.NativeSource+": "+draft.source.SourceDir)
			assert.Contains(t, prompt, helper.c.Tr.NativeTarget+": resolved-target")
			assert.Contains(t, prompt, helper.c.Tr.NativeWarnings+": native warning")
			assert.NotContains(t, prompt, "opaque-target-reference")
			assert.NotContains(t, prompt, draft.source.Reference)
			if action == "create" {
				assert.Contains(t, prompt, helper.c.Tr.NativeBranchMode+": new")
				assert.Contains(t, prompt, helper.c.Tr.NativeBranch+": feature")
				assert.Contains(t, prompt, helper.c.Tr.NativeBaseCommit+": base-commit")
				summary.BranchMode = worktreebackend.BranchExisting
				require.NoError(t, helper.nativeReview(draft, nativeFlowReview{summary}))
				assert.NotContains(t, gui.menu.Prompt, helper.c.Tr.NativeBaseCommit)
			} else {
				assert.Contains(t, prompt, helper.c.Tr.NativeForceState+": true")
				assert.Contains(t, prompt, helper.c.Tr.NativeQuietState+": true")
				assert.NotContains(t, prompt, helper.c.Tr.NativeBranchMode)
				assert.NotContains(t, prompt, helper.c.Tr.NativeBaseCommit)
			}
			require.NoError(t, helper.nativeOutcome(worktreebackend.Outcome{Action: action, Operation: summary.Operation, Disposition: "complete", Receipt: &worktreebackend.ReceiptSummary{Path: summary.Path}}, nil))
			assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeAction+": "+action)
			assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeSource+": "+draft.source.SourceDir)
			assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeTarget+": resolved-target")
		})
	}
}

func TestNativePreviewErrorPreservesEscapedRootDiagnostic(t *testing.T) {
	for _, code := range []string{"state_blocked", "invalid_branch"} {
		t.Run(code, func(t *testing.T) {
			helper, gui, _ := newNativeFlowTest(t, &nativeFlowBackend{create: func(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
				return worktreebackend.Preparation{}, errors.New("native create refused (" + code + "): \x1b[31mcontrolled\nroot diagnostic\r\t\u202e; verify --data-root and --state-root")
			}})
			draft, err := helper.nativeDraft()
			require.NoError(t, err)
			require.NoError(t, helper.nativePreview(draft))
			helper.nativeWorkers.Wait()
			err = (<-gui.queued)()
			require.Error(t, err)
			message := err.Error()
			assert.Contains(t, message, code)
			assert.Contains(t, message, "--data-root and --state-root")
			assert.Contains(t, message, `\x1b[31mcontrolled\nroot diagnostic\r\t\u202e`)
			assert.False(t, strings.ContainsAny(message, "\x1b\n\r\t\u202e"))
			assert.NotContains(t, message, "no operation was admitted")
			assert.Empty(t, helper.c.Embedded.Lifecycle.Results())
		})
	}
}

func TestNativeDiagnosticTextBoundsAndEscapesControls(t *testing.T) {
	message := nativeDiagnosticText("invalid_branch \x1b\n" + strings.Repeat("\x00", 3000) + "not-rendered-tail")
	assert.LessOrEqual(t, len(message), 2048*4+3)
	assert.True(t, strings.HasSuffix(message, "..."))
	assert.Contains(t, message, `invalid_branch \x1b\n`)
	assert.NotContains(t, message, "not-rendered-tail")
	assert.False(t, strings.ContainsAny(message, "\x1b\n\x00"))
}

func TestNativeRemoveRejectsUnsafeTargetsAndMissingInventory(t *testing.T) {
	helper, gui, target := newNativeFlowTest(t, &nativeFlowBackend{})
	for _, mutate := range []func(*models.Worktree){
		func(r *models.Worktree) { r.IsCurrent = true },
		func(r *models.Worktree) { r.IsMain = true },
		func(r *models.Worktree) { r.IsBare = true },
		func(r *models.Worktree) { r.IsPrunable = true },
		func(r *models.Worktree) { r.IsPathMissing = true },
		func(r *models.Worktree) { r.Selection.Checkout.Locked = true },
		func(r *models.Worktree) { r.Selection.Checkout.Available = false },
		func(r *models.Worktree) { r.Selection.Checkout.ID = nil },
	} {
		row := *target
		selection := cloneWorktreeSelection(target.Selection)
		row.Selection = &selection
		mutate(&row)
		assert.NotNil(t, helper.NativeRemoveReason(&row))
		assert.Error(t, helper.NativeRemoveWorktree(&row))
	}
	gui.model.Worktrees = nil
	assert.Error(t, helper.NativeNewWorktree())
	assert.Error(t, helper.NativeRemoveWorktree(target))
}

func TestNativeCapabilityMissingAndRawMutatorsStayDenied(t *testing.T) {
	helper, _, _ := newNativeSwitchTest(t, &nativeSwitchBackend{})
	assert.NotNil(t, helper.NativeDisabledReason())
	assert.ErrorIs(t, helper.NativeNewWorktree(), worktreebackend.ErrMutationUnavailable)
	helper.c.Embedded.Lifecycle = worktreebackend.NewSession(context.Background(), &nativeFlowBackend{})
	assert.ErrorIs(t, helper.NewWorktree(), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.Remove(nil, nil), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.Detach(nil, nil), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.NewWorktreeMenuForBranch(nil), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.NewWorktreeMenuForCommit(nil), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.NewWorktreeMenuForTag(nil), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.NewWorktreeMenuForRemoteBranch(nil), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.NewWorktreeMenuForStash(nil), worktreebackend.ErrMutationUnavailable)
}

func TestNativeSessionBusySynchronouslyRefusesNavigation(t *testing.T) {
	release := make(chan struct{})
	backend := &nativeFlowBackend{apply: func(context.Context, worktreebackend.Review) (worktreebackend.Outcome, error) {
		<-release
		return worktreebackend.Outcome{Unconfirmed: true}, errors.New("unknown")
	}}
	helper, gui, row := newNativeFlowTest(t, backend)
	defer close(release)
	require.NoError(t, helper.c.Embedded.Lifecycle.Admit(nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "busy"}}}, nil))
	assert.NoError(t, helper.Switch(row, ""))
	assert.Equal(t, 1, gui.toasts)
	assert.Empty(t, gui.queued)
	assert.NotNil(t, helper.NativeDisabledReason())
}

func TestNativeHelperResetDoesNotCancelOrLoseAdmittedApply(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	releaseApply := sync.OnceFunc(func() { close(release) })
	defer releaseApply()
	var applyContext context.Context
	backend := &nativeFlowBackend{apply: func(ctx context.Context, review worktreebackend.Review) (worktreebackend.Outcome, error) {
		applyContext = ctx
		close(started)
		<-release
		return worktreebackend.Outcome{Operation: review.Summary().Operation, Unconfirmed: true}, errors.New("uncertain")
	}}
	helper, gui, _ := newNativeFlowTest(t, backend)
	draft, err := helper.nativeDraft()
	require.NoError(t, err)
	review := nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{Source: draft.source, OperationID: "persistent"}}}
	require.NoError(t, helper.nativeReview(draft, review))
	require.NoError(t, gui.menu.Items[1].OnPress())
	<-started
	stopped := make(chan struct{})
	go func() { helper.StopNativeSwitches(); close(stopped) }()
	assert.True(t, helper.c.Embedded.Lifecycle.Busy())
	assert.EqualValues(t, 1, gui.pauses.Load())
	assert.EqualValues(t, 1, gui.statuses.Load())
	assert.NoError(t, applyContext.Err(), "helper reset must only cancel reads and the optional observer")
	replacement := NewWorktreeHelper(helper.c, helper.reposHelper, nil, nil)
	defer replacement.StopNativeSwitches()
	assert.True(t, replacement.c.Embedded.Lifecycle.Busy())
	releaseApply()
	<-stopped
	helper.c.Embedded.Lifecycle.Wait()
	require.Len(t, replacement.c.Embedded.Lifecycle.Results(), 1)
	assert.True(t, replacement.c.Embedded.Lifecycle.Outcomes()[0].Unconfirmed)
	assert.Zero(t, gui.pauses.Load())
	assert.Zero(t, gui.statuses.Load())
	require.NoError(t, (<-gui.queued)(), "stale completion never needs UI work to release its pause")
}

func TestNativeMenusEscapeAllExternalDisplayValuesWithoutChangingCapability(t *testing.T) {
	raw := nativePath("/captured/") + strings.Repeat("x", 2100) + "\x1b[31m\n\t\u202e\u00e9-identity-tail"
	quote := strconv.QuoteToASCII(raw)
	escaped := quote[1 : len(quote)-1]
	var applied worktreebackend.Review
	helper, gui, target := newNativeFlowTest(t, &nativeFlowBackend{apply: func(_ context.Context, review worktreebackend.Review) (worktreebackend.Outcome, error) {
		applied = review
		return worktreebackend.Outcome{Action: "create", Operation: review.Summary().Operation, Disposition: raw, Phases: &worktreebackend.Phases{Git: raw, Attachment: raw, Setup: raw, Presentation: raw}, Receipt: &worktreebackend.ReceiptSummary{Path: raw}}, nil
	}})
	gui.git.RepoPaths = git_commands.MockRepoPaths(raw)
	gui.model.Worktrees[0].Path = raw
	gui.model.Worktrees[0].Selection.SourceDir = raw
	gui.model.Worktrees[0].Selection.Checkout.Path = raw
	target.Selection.SourceDir = raw
	target.Path, target.Selection.Checkout.Path = raw+"-target", raw+"-target"
	require.NoError(t, helper.NativeRemoveWorktree(target))
	assert.Equal(t, escaped+"\n"+escaped+"-target", gui.menu.Prompt)
	draft, err := helper.nativeDraft()
	require.NoError(t, err)
	draft.create = worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: raw, Base: raw, Path: raw}
	require.NoError(t, helper.nativeDraftMenu(draft))
	assert.Equal(t, escaped, gui.menu.Prompt)
	for _, label := range []string{helper.c.Tr.NativeBranch, helper.c.Tr.NativeBase, helper.c.Tr.NativePath} {
		nativeMenuPress(t, gui, label)
		assert.Equal(t, escaped, gui.prompt.InitialContent)
		require.NoError(t, gui.prompt.HandleConfirm(gui.prompt.InitialContent))
	}
	assert.Equal(t, raw, draft.create.Branch)
	assert.Equal(t, raw, draft.create.Base)
	assert.Equal(t, raw, draft.create.Path)
	for _, item := range gui.menu.Items {
		assert.False(t, strings.ContainsAny(item.Label, "\x1b\n\t\u202e\u00e9"))
	}
	review := &nativeFlowReview{summary: worktreebackend.ReviewSummary{
		Action: "create", Operation: worktreebackend.Operation{Source: draft.source, OperationID: raw}, Path: raw,
		BranchMode: worktreebackend.BranchNew, Branch: raw, BaseCommit: raw,
	}}
	original := review.Summary()
	require.NoError(t, helper.nativeReview(draft, review))
	for _, label := range []string{helper.c.Tr.NativeSource, helper.c.Tr.NativeTarget, helper.c.Tr.NativeOperation, helper.c.Tr.NativeBranch, helper.c.Tr.NativeBaseCommit} {
		assert.Contains(t, gui.menu.Prompt, label+": "+escaped)
	}
	assert.NotContains(t, gui.menu.Prompt, "\x1b")
	assert.NotContains(t, gui.menu.Prompt, "\t")
	assert.NotContains(t, gui.menu.Prompt, "\u202e")
	assert.NotContains(t, gui.menu.Prompt, "\u00e9")
	assert.Equal(t, original, review.Summary())
	require.NoError(t, gui.menu.Items[1].OnPress())
	helper.c.Embedded.Lifecycle.Wait()
	helper.nativeWorkers.Wait()
	assert.Same(t, review, applied)
	assert.Equal(t, original, applied.Summary())
	require.NoError(t, (<-gui.queued)())
	assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeSource+": "+escaped)
	assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeTarget+": "+escaped)
	assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeDisposition+": "+escaped)
	assert.Equal(t, raw, helper.c.Embedded.Lifecycle.Outcomes()[0].Operation.Source.SourceDir)
	assert.False(t, strings.ContainsAny(gui.menu.Prompt, "\x1b\t\u202e\u00e9"))
}

func TestNativeApplyPausePrecedesEffectAndSurvivesQuitJoinWithoutUICompletion(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	releaseApply := sync.OnceFunc(func() { close(release) })
	defer releaseApply()
	var gui *nativeFlowGUI
	backend := &nativeFlowBackend{apply: func(ctx context.Context, _ worktreebackend.Review) (worktreebackend.Outcome, error) {
		assert.EqualValues(t, 1, gui.pauses.Load(), "pause must precede the first engine effect")
		assert.EqualValues(t, 1, gui.statuses.Load())
		close(started)
		<-release
		assert.NoError(t, ctx.Err(), "ordinary quit must not cancel Apply")
		return worktreebackend.Outcome{Unconfirmed: true}, nil
	}}
	helper, driver, _ := newNativeFlowTest(t, backend)
	gui = driver
	draft, err := helper.nativeDraft()
	require.NoError(t, err)
	require.NoError(t, helper.nativeReview(draft, nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{Source: draft.source, OperationID: "paused"}, Action: "create"}}))
	require.NoError(t, gui.menu.Items[1].OnPress())
	<-started
	helper.c.Embedded.Lifecycle.CloseAdmission()
	joined := make(chan struct{})
	go func() { helper.StopNativeSwitches(); helper.c.Embedded.Lifecycle.Wait(); close(joined) }()
	assert.EqualValues(t, 1, gui.pauses.Load())
	select {
	case <-joined:
		t.Fatal("quit joined before the effect completed")
	default:
	}
	releaseApply()
	<-joined
	assert.Zero(t, gui.pauses.Load())
	assert.Zero(t, gui.statuses.Load())
	assert.False(t, gui.g.Busy())
	require.Len(t, helper.c.Embedded.Lifecycle.Results(), 1)
	assert.True(t, helper.c.Embedded.Lifecycle.Outcomes()[0].Unconfirmed)
	// The UI callback is intentionally never delivered.
	assert.Zero(t, gui.refreshes)
}

func TestNativeAdmissionFailureBalancesPauseAndWaitingStatus(t *testing.T) {
	helper, gui, _ := newNativeFlowTest(t, &nativeFlowBackend{})
	draft, err := helper.nativeDraft()
	require.NoError(t, err)
	require.NoError(t, helper.nativeReview(draft, nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "closed"}, Action: "create"}}))
	helper.c.Embedded.Lifecycle.CloseAdmission()
	assert.ErrorIs(t, gui.menu.Items[1].OnPress(), worktreebackend.ErrSessionClosed)
	assert.Zero(t, gui.pauses.Load())
	assert.Zero(t, gui.statuses.Load())
	helper.nativeWorkers.Wait()
	assert.Empty(t, gui.queued)
}

func TestNativeRemoveCompletionSurvivesItsOwnTargetDisappearing(t *testing.T) {
	helper, gui, target := newNativeFlowTest(t, &nativeFlowBackend{
		remove: func(_ context.Context, selection worktreebackend.Selection, options worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
			return worktreebackend.Preparation{Review: nativeFlowReview{summary: worktreebackend.ReviewSummary{
				Action: "remove", Path: selection.Checkout.Path, Quiescent: options.Quiescent,
				Operation: worktreebackend.Operation{OperationID: "removed-target", Source: worktreebackend.Source{SourceDir: selection.SourceDir, RepoID: selection.RepoID, CommonDir: selection.CommonDir, Reference: selection.SourceReference}},
			}}}, nil
		},
		apply: func(_ context.Context, review worktreebackend.Review) (worktreebackend.Outcome, error) {
			return worktreebackend.Outcome{Action: "remove", Operation: review.Summary().Operation, Disposition: "complete"}, nil
		},
	})
	require.NoError(t, helper.NativeRemoveWorktree(target))
	nativeMenuPress(t, gui, helper.c.Tr.NativeQuiescent)
	nativeMenuPress(t, gui, helper.c.Tr.NativePreview)
	helper.nativeWorkers.Wait()
	require.NoError(t, (<-gui.queued)())
	require.NoError(t, gui.menu.Items[1].OnPress())
	helper.c.Embedded.Lifecycle.Wait()
	helper.nativeWorkers.Wait()
	gui.model.Worktrees = gui.model.Worktrees[:1]
	gui.current.(*nativeSwitchListContext).selected = "new-selection-after-removal"
	require.NoError(t, (<-gui.queued)())
	assert.Contains(t, gui.menu.Prompt, helper.c.Tr.NativeAction+": remove")
	assert.Contains(t, gui.menu.Prompt, "removed-target")
	assert.Equal(t, 1, gui.refreshes)
	assert.Zero(t, gui.pauses.Load())
	assert.Zero(t, gui.statuses.Load())
}
