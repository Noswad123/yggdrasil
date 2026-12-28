package helpers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/petermattis/goid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nativeInitializeBackend struct {
	*nativeFlowBackend
	initialize func(context.Context, worktreebackend.Selection) (worktreebackend.Preparation, error)
}

func (b *nativeInitializeBackend) PrepareInitialize(ctx context.Context, s worktreebackend.Selection) (worktreebackend.Preparation, error) {
	return b.initialize(ctx, s)
}

// Read-only observations and other actions deliberately report an absent store;
// none has a fallback call to this backend's initializer.
func (*nativeInitializeBackend) ReadDetails(_ context.Context, s worktreebackend.Selection) (worktreebackend.CheckoutDetails, error) {
	return worktreebackend.CheckoutDetails{Selection: s, PrivateFiles: worktreebackend.PrivateFilesDetails{State: "unconfigured"}}, nil
}

func (*nativeInitializeBackend) PrepareTrack(context.Context, worktreebackend.Selection, string) (worktreebackend.Preparation, error) {
	return worktreebackend.Preparation{}, errors.New("private store absent")
}

func newNativeInitializeTest(t *testing.T, b *nativeInitializeBackend) (*WorktreeHelper, *nativeFlowGUI, *models.Worktree) {
	t.Helper()
	h, g, row := newNativeFlowTest(t, b.nativeFlowBackend)
	h.c.Embedded.Lifecycle.CloseAdmission()
	h.c.Embedded.Lifecycle.Wait()
	h.c.Embedded.Worktrees = b
	h.c.Embedded.Lifecycle = worktreebackend.NewSession(context.Background(), b)
	return h, g, row
}

func nativeInitializeTestReview(s worktreebackend.Selection) *nativeFlowReview {
	id := ""
	if s.Checkout.ID != nil {
		id = *s.Checkout.ID
	}
	data := nativePath("/storage/data root\n\x1b")
	store := data + "/derived-hash"
	return &nativeFlowReview{summary: worktreebackend.ReviewSummary{
		Action: "initialize", SessionKey: "initialize-reviewed\n\x1b", Path: store,
		Operation:  worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, Reference: s.SourceReference}},
		CheckoutID: id, CheckoutRef: s.Checkout.Reference,
		Initialize: &worktreebackend.PrivateInitializeReviewSummary{
			CheckoutDir: s.Checkout.Path, CommonDir: s.CommonDir, DataRoot: data, StoreRoot: store,
			Parents: []string{nativePath("/storage/first\n\x1b"), nativePath("/storage/first\n\x1b/second")}, InitLifecycle: true, StateRoot: nativePath("/lifecycle/state\n\x1b"),
		},
	}}
}

func TestNativeInitializeExactSelectionRepositoryWideReviewAndCancellation(t *testing.T) {
	for _, kind := range []string{"registered", "raw", "main locked", "current"} {
		t.Run(kind, func(t *testing.T) {
			ui := goid.Get()
			var captured worktreebackend.Selection
			var review *nativeFlowReview
			b := &nativeInitializeBackend{nativeFlowBackend: &nativeFlowBackend{}, initialize: func(ctx context.Context, s worktreebackend.Selection) (worktreebackend.Preparation, error) {
				assert.NotEqual(t, ui, goid.Get())
				_, bounded := ctx.Deadline()
				assert.True(t, bounded)
				captured = s
				review = nativeInitializeTestReview(s)
				return worktreebackend.Preparation{Review: review}, nil
			}}
			h, g, row := newNativeInitializeTest(t, b)
			switch kind {
			case "raw":
				row.Selection.Checkout.ID = nil
			case "main locked":
				row.IsMain, row.Selection.Checkout.Main, row.Selection.Checkout.Locked = true, true, true
			case "current":
				row = g.model.Worktrees[0]
			}
			require.NoError(t, h.NativeInitialize(row))
			assert.Nil(t, g.prompt.HandleConfirm, "initialize has no input/options form")
			h.nativeWorkers.Wait()
			assert.Equal(t, row.Path, captured.Checkout.Path)
			assert.Equal(t, row.Selection.Checkout.Reference, captured.Checkout.Reference)
			assert.Equal(t, "physical-source", captured.SourceReference)
			assert.Equal(t, row.Selection.Checkout.ID == nil, captured.Checkout.ID == nil)
			if row.Selection.Checkout.ID != nil {
				assert.NotSame(t, row.Selection.Checkout.ID, captured.Checkout.ID)
			}
			require.NoError(t, (<-g.queued)())
			require.Len(t, g.menu.Items, 2)
			assert.True(t, g.menu.ExplicitReview)
			assert.Equal(t, h.c.Tr.NativeBack, g.menu.Items[0].Label)
			for _, value := range []string{review.summary.Operation.Source.SourceDir, row.Path, captured.CommonDir, review.summary.Path, review.summary.Initialize.DataRoot, review.summary.Initialize.StateRoot, review.summary.SessionKey} {
				assert.Contains(t, g.menu.Prompt, nativeDisplayText(value))
			}
			for order, parent := range review.summary.Initialize.Parents {
				assert.Contains(t, g.menu.Prompt, "(0700): "+nativeDisplayText(parent))
				if order > 0 {
					assert.Less(t, strings.Index(g.menu.Prompt, nativeDisplayText(review.summary.Initialize.Parents[order-1])), strings.Index(g.menu.Prompt, nativeDisplayText(parent)))
				}
			}
			for _, text := range []string{"REPOSITORY-WIDE", "all linked checkouts", "fully absent hashed store root", "valid, empty, partial, file, and symlink", "Managed hooks", "private/files", "private/.git/objects/info", "private/.git/objects/pack", "private/.git/refs/heads", "private/.git/refs/tags", "config.json", "(0600): private/.git/HEAD", "(0600): private/.git/config", "empty v2", "unborn main", "No source bodies", "No source Git changes", "no-replace rename", "No permanent data-root pin", "owner pin", "separate binding", "never rolled back", "share a missing ancestor"} {
				assert.Contains(t, g.menu.Prompt, text)
			}
			assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeOperation+":")
			assert.NotContains(t, g.menu.Prompt, "\x1b")
			frozen := g.menu.Prompt
			review.summary.Initialize.Parents[0] = "changed-parent"
			assert.Equal(t, frozen, g.menu.Prompt)
			apply := g.menu.Items[1].OnPress
			if kind == "raw" {
				require.NoError(t, g.menu.OnCancel())
			} else {
				require.NoError(t, g.menu.Items[0].OnPress())
			}
			assert.True(t, g.menu.Skip())
			assert.ErrorIs(t, apply(), worktreebackend.ErrReviewConsumed)
			assert.Empty(t, h.c.Embedded.Lifecycle.Results())
		})
	}
}

func TestNativeInitializeQueuedAndRetainedReviewsRejectStaleContext(t *testing.T) {
	for _, stage := range []string{"queued", "reviewed"} {
		for _, mutation := range []string{"row", "repo", "source ref", "target ref", "ID", "nil ID", "draft version", "inventory", "missing", "bare", "prunable", "stop", "replacement draft"} {
			t.Run(stage+"/"+mutation, func(t *testing.T) {
				var captured worktreebackend.Selection
				b := &nativeInitializeBackend{nativeFlowBackend: &nativeFlowBackend{}, initialize: func(_ context.Context, s worktreebackend.Selection) (worktreebackend.Preparation, error) {
					captured = s
					return worktreebackend.Preparation{Review: nativeInitializeTestReview(s)}, nil
				}}
				h, g, row := newNativeInitializeTest(t, b)
				d, err := h.nativeSelectedDraft(row, h.NativeInitializeReason)
				require.NoError(t, err)
				d.initialize = true
				require.NoError(t, h.nativePreview(d))
				h.nativeWorkers.Wait()
				if stage == "reviewed" {
					require.NoError(t, (<-g.queued)())
					require.True(t, g.menu.ExplicitReview)
				}
				switch mutation {
				case "row":
					g.current.(*nativeSwitchListContext).selected = "different-row"
				case "repo":
					g.state.generation++
				case "source ref":
					g.model.Worktrees[0].Selection.Checkout.Reference = "replacement"
				case "target ref":
					row.Selection.Checkout.Reference = "replacement"
				case "ID":
					*row.Selection.Checkout.ID = "replacement"
				case "nil ID":
					row.Selection.Checkout.ID = nil
				case "draft version":
					d.version++
				case "inventory":
					g.model.WorktreesAvailable = false
				case "missing":
					row.IsPathMissing = true
				case "bare":
					row.IsBare = true
				case "prunable":
					row.Selection.Checkout.Prunable = true
				case "stop":
					h.StopNativeSwitches()
				case "replacement draft":
					_, err := h.nativeDraft()
					require.NoError(t, err)
				}
				assert.Equal(t, "physical-source", captured.SourceReference)
				assert.Equal(t, "physical-target", captured.Checkout.Reference)
				assert.Equal(t, "registered-target", *captured.Checkout.ID)
				if stage == "reviewed" {
					assert.True(t, g.menu.Skip())
					require.NoError(t, g.menu.Items[1].OnPress())
					assert.Empty(t, h.c.Embedded.Lifecycle.Results())
				} else {
					require.NoError(t, (<-g.queued)())
					assert.False(t, g.menu.ExplicitReview)
				}
			})
		}
	}
}

func TestNativeInitializeCapabilityIsExplicitAndNeverAutomatic(t *testing.T) {
	h, g, row := newNativeFlowTest(t, &nativeFlowBackend{})
	assert.NotNil(t, h.NativeInitializeReason(row))
	assert.Error(t, h.NativeInitialize(row))
	assert.Empty(t, g.queued)
	assert.Empty(t, g.menu.Items)
	var calls atomic.Int32
	b := &nativeInitializeBackend{nativeFlowBackend: &nativeFlowBackend{remove: func(context.Context, worktreebackend.Selection, worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
		return worktreebackend.Preparation{}, errors.New("private store absent")
	}}, initialize: func(context.Context, worktreebackend.Selection) (worktreebackend.Preparation, error) {
		calls.Add(1)
		return worktreebackend.Preparation{}, errors.New("unexpected initializer")
	}}
	h, g, row = newNativeInitializeTest(t, b)
	assert.Zero(t, calls.Load(), "constructing UI/session never initializes a store")
	wrapped := &nativeDetailsGUI{nativeFlowGUI: g}
	h.c.IGuiCommon = wrapped
	h.RenderNativeDetails(row)
	h.nativeWorkers.Wait()
	require.NoError(t, (<-g.queued)())
	assert.Contains(t, wrapped.text(t), h.c.Tr.NativeDetailsUnconfigured)
	assert.Zero(t, calls.Load(), "read-only details must not close the setup gap by mutation")
	h.c.IGuiCommon = g
	require.NoError(t, h.NativeAttach(row))
	h.nativeWorkers.Wait()
	require.Error(t, (<-g.queued)())
	require.NoError(t, h.NativeTrack(row))
	require.NoError(t, g.prompt.HandleConfirm("file"))
	h.nativeWorkers.Wait()
	require.Error(t, (<-g.queued)())
	assert.Zero(t, calls.Load(), "Attach/Track absence failures never fall back to Initialize")
	assert.Empty(t, h.c.Embedded.Lifecycle.Results())
}

func TestNativeInitializeSharedApplyPauseResetAndCancellationJoin(t *testing.T) {
	for _, mode := range []string{"completion", "reset and quit", "cancel and join"} {
		t.Run(mode, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			releaseApply := sync.OnceFunc(func() { close(release) })
			defer releaseApply()
			var g *nativeFlowGUI
			var frozen worktreebackend.Review
			b := &nativeInitializeBackend{nativeFlowBackend: &nativeFlowBackend{}, initialize: func(_ context.Context, s worktreebackend.Selection) (worktreebackend.Preparation, error) {
				frozen = nativeInitializeTestReview(s)
				return worktreebackend.Preparation{Review: frozen}, nil
			}}
			b.apply = func(ctx context.Context, r worktreebackend.Review) (worktreebackend.Outcome, error) {
				assert.EqualValues(t, 1, g.pauses.Load(), "refresh pause must precede initializer effects")
				assert.Same(t, frozen, r)
				assert.Empty(t, r.Summary().Operation.OperationID)
				close(started)
				<-release
				if mode == "cancel and join" {
					assert.ErrorIs(t, ctx.Err(), context.Canceled)
				} else {
					assert.NoError(t, ctx.Err(), "ordinary quit/reset must join without canceling")
				}
				return worktreebackend.Outcome{
					SessionLocal: true, SessionKey: r.Summary().SessionKey, Action: "initialize", TargetPath: r.Summary().Path, Operation: r.Summary().Operation,
					Unconfirmed: ctx.Err() != nil, Disposition: "succeeded", InitializeEffects: &worktreebackend.PrivateInitializeEffects{InitializeAttempted: true, Publication: "confirmed"},
				}, ctx.Err()
			}
			h, gui, row := newNativeInitializeTest(t, b)
			g = gui
			require.NoError(t, h.NativeInitialize(row))
			h.nativeWorkers.Wait()
			require.NoError(t, (<-g.queued)())
			apply := g.menu.Items[1].OnPress
			require.NoError(t, apply())
			assert.ErrorIs(t, apply(), worktreebackend.ErrReviewConsumed)
			<-started
			assert.NotNil(t, h.NativeInitializeReason(row))
			assert.NotNil(t, h.NativeAttachReason(row), "all mutation actions share one busy session")
			assert.NotNil(t, h.NativeTrackReason(row))
			joined := make(chan struct{})
			if mode != "completion" {
				if mode == "cancel and join" {
					h.c.Embedded.Lifecycle.Cancel()
				} else {
					h.c.Embedded.Lifecycle.CloseAdmission()
				}
				go func() { h.StopNativeSwitches(); h.c.Embedded.Lifecycle.Wait(); close(joined) }()
				select {
				case <-joined:
					t.Fatal("quit/reset abandoned in-flight initialization")
				default:
				}
			}
			releaseApply()
			h.c.Embedded.Lifecycle.Wait()
			h.nativeWorkers.Wait()
			if mode != "completion" {
				<-joined
			}
			assert.Zero(t, g.pauses.Load())
			assert.Zero(t, g.statuses.Load())
			require.Len(t, h.c.Embedded.Lifecycle.Outcomes(), 1)
			assert.True(t, h.c.Embedded.Lifecycle.Outcomes()[0].SessionLocal)
			assert.Empty(t, h.c.Embedded.Lifecycle.Outcomes()[0].Operation.OperationID)
			assert.Equal(t, mode == "cancel and join", h.c.Embedded.Lifecycle.Outcomes()[0].Unconfirmed)
			require.NoError(t, (<-g.queued)())
			if mode == "completion" {
				assert.Equal(t, 1, g.refreshes)
				assert.Contains(t, g.menu.Prompt, "No-replace publication phase: confirmed")
			} else {
				assert.Zero(t, g.refreshes)
			}
		})
	}
}

func TestNativeInitializeFullEscapedReviewAndEffectsUseTranslations(t *testing.T) {
	h, g, row := newNativeFlowTest(t, &nativeFlowBackend{})
	identity := nativePath("/escaped/\n\x1b") + strings.Repeat("x", 2200) + "-identity-tail"
	r := nativeInitializeTestReview(*row.Selection).Summary()
	r.Initialize.DataRoot, r.Initialize.StoreRoot, r.Initialize.CommonDir, r.Initialize.CheckoutDir, r.Initialize.StateRoot = identity, identity, identity, identity, identity
	r.Initialize.Parents = []string{identity}
	text := strings.Join(h.nativeInitializeReviewLines(r), "\n")
	assert.Contains(t, text, nativeDisplayText(identity))
	assert.NotContains(t, text, "\x1b")
	e := &worktreebackend.PrivateInitializeEffects{
		MetadataInitialized: true, MetadataUnconfirmed: true, InitializeAttempted: true, DataRoot: identity, StoreRoot: identity, ParentsCreated: 3,
		Parents: "confirmed", Staging: "confirmed", Publication: "not_published", Durability: "unconfirmed",
	}
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{
		Action: "initialize", SessionLocal: true, SessionKey: "initialize-key\n\x1b", TargetPath: identity,
		Operation: worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: identity}}, InitializeEffects: e,
	}, nil))
	assert.True(t, g.menu.ScrollablePrompt)
	assert.False(t, g.menu.ExplicitReview)
	for _, label := range []string{h.c.Tr.NativeSource, h.c.Tr.NativeTarget, h.c.Tr.NativeInitializeDataRoot, h.c.Tr.NativeInitializeStoreRoot} {
		assert.Contains(t, g.menu.Prompt, label+": "+nativeDisplayText(identity))
	}
	for _, value := range []string{"Metadata initialized (confirmed): true", "Metadata initialization unknown: true", "Storage parents created (count): 3", "Storage parent creation phase: confirmed", "Empty-store staging phase: confirmed", "No-replace publication phase: not_published", "Store durability phase: unconfirmed", "Store release healthy: false", "Initialize cleanup healthy: false", "Coordinator release healthy: false"} {
		assert.Contains(t, g.menu.Prompt, value)
	}
	assert.NotContains(t, g.menu.Prompt, "\x1b")
	assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeOperation+":")
	assert.NotContains(t, g.menu.Prompt, "Attachment effects")
	assert.NotContains(t, g.menu.Prompt, "Track effects")
	e.InitializeAttempted = false
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{Action: "initialize", SessionLocal: true, InitializeEffects: e}, nil))
	assert.Contains(t, g.menu.Prompt, "Store release: not attempted")
	assert.Contains(t, g.menu.Prompt, "Initialize cleanup: not attempted")
	assert.NotContains(t, g.menu.Prompt, "Store release healthy: false")
	h.c.Tr.NativeInitializeScope = "translated repository scope"
	h.c.Tr.NativeInitializeParent = "{{.path}} translated mode 0700 order {{.order}}"
	h.c.Tr.NativeInitializeEffectsUnknown = "translated initialize uncertainty"
	text = strings.Join(h.nativeInitializeReviewLines(r), "\n")
	assert.Contains(t, text, "translated repository scope")
	assert.Contains(t, text, nativeDisplayText(identity)+" translated mode 0700 order 1")
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{Action: "initialize", SessionLocal: true}, nil))
	assert.Contains(t, g.menu.Prompt, "translated initialize uncertainty")
}

func TestNativeInitializeRefusalExplainsLimitsWithoutCreatingAnything(t *testing.T) {
	b := &nativeInitializeBackend{nativeFlowBackend: &nativeFlowBackend{}, initialize: func(context.Context, worktreebackend.Selection) (worktreebackend.Preparation, error) {
		return worktreebackend.Preparation{}, errors.New("initialize refused: safe parent layout required\n\x1b")
	}}
	h, g, row := newNativeInitializeTest(t, b)
	require.NoError(t, h.NativeInitialize(row))
	h.nativeWorkers.Wait()
	err := (<-g.queued)()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `safe parent layout required\n\x1b`)
	assert.Contains(t, err.Error(), h.c.Tr.NativeInitializeLimits)
	assert.NotContains(t, err.Error(), "\x1b")
	assert.NotContains(t, err.Error(), "uninstall")
	assert.Empty(t, h.c.Embedded.Lifecycle.Results())
}
