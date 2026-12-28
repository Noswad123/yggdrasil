package helpers

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/petermattis/goid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const inspectTestID = "12345678-1234-4234-8234-123456789abc"

type nativeInspectBackend struct {
	*nativeFlowBackend
	inspect func(context.Context, worktreebackend.Source, string) (worktreebackend.Inspection, error)
}

// Keep the flow fixture's UI-thread assertions, with a real menu model and
// independent popup/static contexts so completion tests exercise live identity.
type nativeInspectTestGUI struct {
	*nativeFlowGUI
	context *nativeInspectTestContext
	menu    *guiContext.MenuContext
}

type nativeInspectTestContext struct {
	types.IContextMgr
	gui   *nativeFlowGUI
	popup types.Context
}

func (c *nativeInspectTestContext) CurrentStatic() types.Context { return c.gui.current }
func (c *nativeInspectTestContext) Current() types.Context {
	if c.popup != nil {
		return c.popup
	}
	return c.CurrentStatic()
}

func (c *nativeInspectTestContext) Pop() { c.popup = nil }

func (g *nativeInspectTestGUI) Context() types.IContextMgr {
	g.checkUI()
	return g.context
}

func (g *nativeInspectTestGUI) Views() types.Views { return types.Views{} }

func (g *nativeInspectTestGUI) Prompt(opts types.PromptOpts) {
	g.nativeFlowGUI.Prompt(opts)
	g.context.popup = nil
}

func (g *nativeInspectTestGUI) Menu(opts types.CreateMenuOptions) error {
	if opts.Skip != nil && opts.Skip() {
		return nil
	}
	if err := g.nativeFlowGUI.Menu(opts); err != nil {
		return err
	}
	g.menu.SetMenuItems(opts.Items, nil)
	g.menu.SetPrompt(opts.Prompt)
	g.menu.SetOnCancel(opts.OnCancel)
	g.context.popup = g.menu
	return nil
}

func (b *nativeInspectBackend) InspectOperation(ctx context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
	return b.inspect(ctx, source, id)
}

func newNativeInspectTest(t *testing.T, inspect func(context.Context, worktreebackend.Source, string) (worktreebackend.Inspection, error)) (*WorktreeHelper, *nativeFlowGUI) {
	t.Helper()
	b := &nativeInspectBackend{nativeFlowBackend: &nativeFlowBackend{}, inspect: inspect}
	h, g, _ := newNativeFlowTest(t, b.nativeFlowBackend)
	h.c.Embedded.Worktrees = b
	bridge := &nativeInspectTestGUI{nativeFlowGUI: g, context: &nativeInspectTestContext{gui: g}}
	bridge.menu = guiContext.NewMenuContext(&guiContext.ContextCommon{Common: h.c.Common, IGuiCommon: bridge})
	h.c.IGuiCommon = bridge
	return h, g
}

func inspectTestResult(_ context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
	return worktreebackend.Inspection{Source: source, OperationID: id, Historical: true, Disposition: "succeeded", Receipt: &worktreebackend.InspectedReceipt{
		SourceDir: "original source\n\x1b", Summary: worktreebackend.ReceiptSummary{
			OperationID: id, Action: "create", Status: "unknown-future-status", Revision: 7, PendingPhase: "attachment",
			Phases:    worktreebackend.Phases{Git: "done", Attachment: "pending", Setup: "uncertain", Presentation: "not_started"},
			ErrorCode: "recorded-error", Path: "old target\n\x1b", Branch: "old-branch", BaseCommit: "base", CheckoutID: "checkout-id", CheckoutRef: "checkout-ref",
		},
	}}, nil
}

func TestNativeInspectLiteralUUIDBeforeDispatch(t *testing.T) {
	for _, id := range []string{"", " " + inspectTestID, inspectTestID + "\n", strings.ToUpper(inspectTestID), `"` + inspectTestID + `"`, "operation:" + inspectTestID, "session:settings-key", "settings-review-key", "12345678-1234-0234-8234-123456789abc", "12345678-1234-4234-7234-123456789abc"} {
		t.Run(strconv.Quote(id), func(t *testing.T) {
			var calls atomic.Int32
			h, g := newNativeInspectTest(t, func(context.Context, worktreebackend.Source, string) (worktreebackend.Inspection, error) {
				calls.Add(1)
				return worktreebackend.Inspection{}, nil
			})
			require.NoError(t, h.NativeInspectOperation())
			assert.True(t, g.prompt.PreserveWhitespace)
			assert.Nil(t, g.prompt.FindSuggestionsFunc)
			require.EqualError(t, g.prompt.HandleConfirm(id), h.c.Tr.NativeInspectInvalidID)
			h.nativeWorkers.Wait()
			assert.Zero(t, calls.Load())
			assert.Empty(t, g.menu.Items)
			assert.Empty(t, g.queued)
		})
	}
}

func TestNativeInspectCapabilitySourceAndForegroundBusyRefusals(t *testing.T) {
	h, g, _ := newNativeFlowTest(t, &nativeFlowBackend{})
	assert.NotNil(t, h.NativeInspectReason())
	assert.Error(t, h.NativeInspectOperation())
	assert.Nil(t, g.prompt.HandleConfirm)
	var calls atomic.Int32
	h, g = newNativeInspectTest(t, func(ctx context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
		calls.Add(1)
		return inspectTestResult(ctx, source, id)
	})
	g.model.WorktreesAvailable = false
	assert.NotNil(t, h.NativeInspectReason())
	assert.Error(t, h.NativeInspectOperation())
	g.model.WorktreesAvailable = true
	for _, stage := range []string{"open", "confirm"} {
		if stage == "confirm" {
			require.NoError(t, h.NativeInspectOperation())
		}
		task := g.g.NewTask()
		t.Cleanup(task.Done)
		assert.False(t, h.c.Embedded.Lifecycle.Busy())
		reason := h.NativeInspectReason()
		require.NotNil(t, reason)
		assert.Equal(t, h.c.Tr.NativeInspectBusy, reason.Text)
		if stage == "open" {
			assert.EqualError(t, h.NativeInspectOperation(), h.c.Tr.NativeInspectBusy)
		} else {
			assert.EqualError(t, g.prompt.HandleConfirm(inspectTestID), h.c.Tr.NativeInspectBusy)
		}
		task.Done()
		assert.Zero(t, calls.Load(), "finishing foreground work must not automatically retry the read")
		assert.Empty(t, g.queued)
	}
	require.NoError(t, h.NativeInspectOperation())
	prompt := g.prompt
	require.NoError(t, prompt.HandleClose())
	require.NoError(t, prompt.HandleConfirm(inspectTestID))
	assert.Zero(t, calls.Load(), "closed prompt cannot dispatch")
}

func TestNativeInspectReadOnlyHistoricalEvidenceAndSelectionIndependence(t *testing.T) {
	ui := goid.Get()
	var captured worktreebackend.Source
	h, g := newNativeInspectTest(t, func(ctx context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
		assert.NotEqual(t, ui, goid.Get())
		_, bounded := ctx.Deadline()
		assert.True(t, bounded)
		assert.NoError(t, ctx.Err())
		assert.Equal(t, inspectTestID, id)
		captured = source
		value, err := inspectTestResult(ctx, source, id)
		value.PresentationReceipt = &worktreebackend.InspectedReceipt{SourceDir: "presentation source", Summary: worktreebackend.ReceiptSummary{Status: "presentation-unknown", Revision: 9}}
		return value, err
	})
	target := g.model.Worktrees[1]
	target.IsPathMissing, target.IsPrunable, target.Selection = true, true, nil
	assert.Nil(t, h.NativeInspectReason())
	require.NoError(t, h.NativeInspectOperation())
	prompt := g.prompt
	require.NoError(t, prompt.HandleConfirm(inspectTestID))
	loading := g.menu
	require.NoError(t, prompt.HandleClose(), "confirmation close must not cancel its own worker")
	g.current.(*nativeSwitchListContext).selected = "unrelated-row"
	h.nativeWorkers.Wait()
	assert.Equal(t, "physical-source", captured.Reference)
	assert.Equal(t, "repo", captured.RepoID)
	assert.Equal(t, "common", captured.CommonDir)
	require.NoError(t, (<-g.queued)())
	assert.True(t, loading.Skip(), "replaced loading dialog has no remaining callback authority")
	require.NoError(t, loading.OnCancel())
	assert.Same(t, g.menu.Items[0], h.c.Context().Current().(*guiContext.MenuContext).GetSelected())
	assert.True(t, g.menu.ScrollablePrompt)
	assert.True(t, g.menu.HideCancel)
	assert.False(t, g.menu.ExplicitReview)
	require.Len(t, g.menu.Items, 1)
	assert.Equal(t, h.c.Tr.NativeBack, g.menu.Items[0].Label)
	for _, text := range []string{h.c.Tr.NativeInspectTitle, h.c.Tr.NativeInspectLookup + ": " + captured.SourceDir, h.c.Tr.NativeInspectRecorded + `: original source\n\x1b`, inspectTestID, "NOT recorded operation outcome", "unknown-future-status", "Stored receipt revision: 7", "Stored pending phase: attachment", "Recorded Git state: done", "pending", "uncertain", "not_started", "recorded-error", `old target\n\x1b`, "old-branch", "base", "checkout-id", "checkout-ref", "Joined historical presentation receipt", "presentation-unknown", "presentation source", "HISTORICAL ONLY", "does NOT imply no effects"} {
		assert.Contains(t, g.menu.Title+"\n"+g.menu.Prompt, text)
	}
	assert.NotContains(t, g.menu.Prompt, "\x1b")
	assert.Zero(t, g.refreshes)
	assert.Zero(t, g.pauses.Load())
	assert.Zero(t, g.statuses.Load())
	assert.Zero(t, h.c.Embedded.Lifecycle.Generation())
	assert.Empty(t, h.c.Embedded.Lifecycle.Outcomes())
	require.NoError(t, g.menu.Items[0].OnPress())
	assert.True(t, g.menu.Skip())
}

func TestNativeInspectMissingBusyAndDiagnosticsNeverInferEffects(t *testing.T) {
	for _, kind := range []string{"missing", "busy", "error", "wrong source", "wrong ID"} {
		t.Run(kind, func(t *testing.T) {
			h, g := newNativeInspectTest(t, func(_ context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
				v := worktreebackend.Inspection{Source: source, OperationID: id, Disposition: "refused", Error: &worktreebackend.NativeError{Code: kind, Message: "diagnostic\n\x1b"}}
				switch kind {
				case "error":
					return v, errors.New("transport\n\x1b" + strings.Repeat("x", 3000) + "private-tail")
				case "wrong source":
					v.Source.Reference = "replacement"
				case "wrong ID":
					v.OperationID = "replacement"
				}
				return v, nil
			})
			require.NoError(t, h.NativeInspectOperation())
			require.NoError(t, g.prompt.HandleConfirm(inspectTestID))
			h.nativeWorkers.Wait()
			require.NoError(t, (<-g.queued)())
			assert.Contains(t, g.menu.Prompt, "does NOT imply no effects")
			assert.NotContains(t, g.menu.Prompt, "\x1b")
			assert.NotContains(t, g.menu.Prompt, "private-tail")
			assert.NotContains(t, g.menu.Prompt, "replacement")
			require.Len(t, g.menu.Items, 1)
			assert.False(t, g.menu.ExplicitReview)
			assert.Empty(t, h.c.Embedded.Lifecycle.Results())
		})
	}
}

func TestNativeInspectSourceOwnerFencesReadPaintAndDialog(t *testing.T) {
	for _, stage := range []string{"prompt", "paint", "dialog"} {
		for _, change := range []string{"repo generation", "repo state", "static context", "source ref", "source dir", "repo ID", "common dir", "inventory", "request", "new prompt", "stop", "apply"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				h, g := newNativeInspectTest(t, inspectTestResult)
				require.NoError(t, h.NativeInspectOperation())
				prompt := g.prompt
				if stage != "prompt" {
					require.NoError(t, prompt.HandleConfirm(inspectTestID))
					h.nativeWorkers.Wait()
					if stage == "dialog" {
						require.NoError(t, (<-g.queued)())
					}
				}
				old := g.menu
				switch change {
				case "repo generation":
					g.state.generation++
				case "repo state":
					g.state.repo = &nativeRepoState{}
				case "static context":
					g.current = &nativeSwitchListContext{}
				case "source ref":
					g.model.Worktrees[0].Selection.Checkout.Reference = "replacement"
				case "source dir":
					g.model.Worktrees[0].Selection.SourceDir = "replacement"
				case "repo ID":
					g.model.Worktrees[0].Selection.RepoID = "replacement"
				case "common dir":
					g.model.Worktrees[0].Selection.CommonDir = "replacement"
				case "inventory":
					g.model.WorktreesAvailable = false
				case "request":
					h.nativeMutex.Lock()
					h.nativeRequest++
					h.nativeMutex.Unlock()
				case "new prompt":
					require.NoError(t, h.NativeInspectOperation())
				case "stop":
					h.StopNativeSwitches()
				case "apply":
					h.c.Embedded.Worktrees.(*nativeInspectBackend).nativeFlowBackend.apply = func(context.Context, worktreebackend.Review) (worktreebackend.Outcome, error) {
						return worktreebackend.Outcome{}, nil
					}
					require.NoError(t, h.c.Embedded.Lifecycle.Admit(nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "intervening-apply"}}}, nil))
					h.c.Embedded.Lifecycle.Wait()
				}
				if stage == "prompt" {
					require.NoError(t, prompt.HandleConfirm(inspectTestID))
					h.nativeWorkers.Wait()
					assert.Empty(t, g.queued)
				} else {
					assert.True(t, old.Skip())
					if stage == "paint" {
						require.NoError(t, (<-g.queued)())
						assert.Equal(t, old.Prompt, g.menu.Prompt, "stale read cannot paint")
						assert.NotSame(t, h.c.IGuiCommon.(*nativeInspectTestGUI).menu, h.c.Context().Current(), "stale loading menu must be dismissed")
					}
				}
			})
		}
	}
}

func TestNativeInspectPendingReadCancellationAndJoin(t *testing.T) {
	for _, action := range []string{"Back", "Esc", "new request", "quit", "apply during read"} {
		t.Run(action, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var canceled atomic.Bool
			h, g := newNativeInspectTest(t, func(ctx context.Context, source worktreebackend.Source, id string) (worktreebackend.Inspection, error) {
				close(started)
				if action == "apply during read" {
					<-release
					assert.NoError(t, ctx.Err())
				} else {
					<-ctx.Done()
					assert.ErrorIs(t, ctx.Err(), context.Canceled)
					canceled.Store(true)
				}
				return inspectTestResult(ctx, source, id)
			})
			require.NoError(t, h.NativeInspectOperation())
			require.NoError(t, g.prompt.HandleConfirm(inspectTestID))
			<-started
			switch action {
			case "Back":
				require.NoError(t, g.menu.Items[0].OnPress())
			case "Esc":
				require.NoError(t, g.menu.OnCancel())
			case "new request":
				require.NoError(t, h.NativeInspectOperation())
			case "quit":
				h.StopNativeSwitches()
			case "apply during read":
				b := h.c.Embedded.Worktrees.(*nativeInspectBackend)
				b.apply = func(ctx context.Context, _ worktreebackend.Review) (worktreebackend.Outcome, error) {
					assert.NoError(t, ctx.Err())
					return worktreebackend.Outcome{}, nil
				}
				require.NoError(t, h.c.Embedded.Lifecycle.Admit(nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "apply-during-read"}}}, nil))
				h.c.Embedded.Lifecycle.Wait()
				unblock()
			}
			h.nativeWorkers.Wait()
			assert.Equal(t, action != "apply during read", canceled.Load())
			require.Len(t, g.queued, 1, "all worker exits queue nonblocking UI cleanup")
			require.NoError(t, (<-g.queued)())
			assert.NotSame(t, h.c.IGuiCommon.(*nativeInspectTestGUI).menu, h.c.Context().Current())
			assert.Empty(t, g.queued)
		})
	}
}

func TestNativeInspectFullIdentityEscaping(t *testing.T) {
	h, _ := newNativeInspectTest(t, inspectTestResult)
	identity := "\n\x1b" + strings.Repeat("x", 2200) + "-identity-tail"
	s := worktreebackend.ReceiptSummary{OperationID: identity, Action: identity, Status: identity, PendingPhase: identity, ErrorCode: identity, Path: identity, Branch: identity, BaseCommit: identity, CheckoutID: identity, CheckoutRef: identity, Phases: worktreebackend.Phases{Git: identity, Attachment: identity, Setup: identity, Presentation: identity}}
	text := strings.Join(h.nativeInspectionLines(worktreebackend.Inspection{Disposition: identity, Receipt: &worktreebackend.InspectedReceipt{SourceDir: identity, Summary: s}}), "\n")
	assert.Equal(t, 16, strings.Count(text, nativeDisplayText(identity)))
	assert.NotContains(t, text, "\x1b")
}

func TestNativeInspectDoesNotConsumeSessionCapacityOrCancelApply(t *testing.T) {
	h, g := newNativeInspectTest(t, inspectTestResult)
	for range worktreebackend.MaxSessionOutcomes + 1 {
		require.NoError(t, h.NativeInspectOperation())
		require.NoError(t, g.prompt.HandleConfirm(inspectTestID))
		h.nativeWorkers.Wait()
		require.NoError(t, (<-g.queued)())
		require.NoError(t, g.menu.OnCancel())
	}
	assert.Zero(t, h.c.Embedded.Lifecycle.Generation())
	assert.Empty(t, h.c.Embedded.Lifecycle.Results())
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	b := h.c.Embedded.Worktrees.(*nativeInspectBackend)
	b.apply = func(ctx context.Context, _ worktreebackend.Review) (worktreebackend.Outcome, error) {
		close(started)
		<-release
		assert.NoError(t, ctx.Err(), "stopping read workers must not cancel Apply")
		return worktreebackend.Outcome{}, nil
	}
	require.NoError(t, h.c.Embedded.Lifecycle.Admit(nativeFlowReview{summary: worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: inspectTestID}}}, nil))
	<-started
	assert.NotNil(t, h.NativeInspectReason())
	assert.ErrorContains(t, h.NativeInspectOperation(), h.c.Tr.CantSwitchWhileOperationInProgress)
	h.StopNativeSwitches()
	unblock()
	h.c.Embedded.Lifecycle.Wait()
	assert.Len(t, h.c.Embedded.Lifecycle.Results(), 1)
}

var _ worktreebackend.OperationInspector = (*nativeInspectBackend)(nil)
