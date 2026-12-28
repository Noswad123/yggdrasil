package helpers

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Extend the existing native flow double without changing create/remove tests.
func (b *nativeFlowBackend) PrepareAttach(ctx context.Context, s worktreebackend.Selection) (worktreebackend.Preparation, error) {
	return b.remove(ctx, s, worktreebackend.RemoveOptions{})
}

func TestNativeAttachExactSelectionAndCancellation(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(map[bool]string{false: "registered", true: "raw"}[raw], func(t *testing.T) {
			var captured worktreebackend.Selection
			a := &worktreebackend.AttachReviewSummary{
				Paths:   []worktreebackend.AttachPath{{Path: "private\n\x1b", Kind: "directory", State: "missing"}, {Path: "linked", Kind: "file", State: "linked"}},
				Parents: []string{"parent\n"}, ExcludeChanged: true, ExcludeScope: "common", ExcludeParent: true, InitLifecycle: true, StateRoot: "state\x1b",
			}
			b := &nativeFlowBackend{remove: func(_ context.Context, s worktreebackend.Selection, _ worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
				captured = s
				return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Action: "attach", Path: s.Checkout.Path, SessionKey: "attach-key\n", Attachment: a}}}, nil
			}}
			h, g, row := newNativeFlowTest(t, b)
			if raw {
				row.Selection.Checkout.ID = nil
			}
			row.IsMain, row.IsCurrent, row.Selection.Checkout.Main, row.Selection.Checkout.Locked = true, true, true, true
			require.NoError(t, h.NativeAttach(row))
			h.nativeWorkers.Wait()
			require.NoError(t, (<-g.queued)())
			assert.Equal(t, "physical-target", captured.Checkout.Reference)
			assert.Equal(t, "physical-source", captured.SourceReference)
			assert.Equal(t, row.Selection.Checkout.ID == nil, captured.Checkout.ID == nil)
			require.Len(t, g.menu.Items, 2)
			assert.True(t, g.menu.ExplicitReview)
			assert.Contains(t, g.menu.Prompt, `private\n\x1b`)
			assert.Contains(t, g.menu.Prompt, "missing (create)")
			assert.Contains(t, g.menu.Prompt, "linked (leave)")
			assert.Contains(t, g.menu.Prompt, "future edits")
			assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeOperation+":")
			frozen := g.menu.Prompt
			a.Paths[0].Path, a.Parents[0] = "changed", "changed"
			assert.Equal(t, frozen, g.menu.Prompt)
			apply := g.menu.Items[1].OnPress
			if raw {
				require.NoError(t, g.menu.Items[0].OnPress())
			} else {
				require.NoError(t, g.menu.OnCancel())
			}
			assert.True(t, g.menu.Skip())
			assert.ErrorIs(t, apply(), worktreebackend.ErrReviewConsumed)
			assert.Empty(t, h.c.Embedded.Lifecycle.Results())
		})
	}
}

func TestNativeAttachQueuedPreviewInvalidation(t *testing.T) {
	for _, stage := range []string{"queued", "reviewed"} {
		t.Run(stage, func(t *testing.T) {
			for _, mutation := range []string{"row", "repo", "source", "target reference", "ID", "missing", "bare", "prunable", "unavailable", "cancel"} {
				t.Run(mutation, func(t *testing.T) {
					var captured worktreebackend.Selection
					b := &nativeFlowBackend{remove: func(_ context.Context, s worktreebackend.Selection, _ worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
						captured = s
						return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Action: "attach", Attachment: &worktreebackend.AttachReviewSummary{}}}}, nil
					}}
					h, g, row := newNativeFlowTest(t, b)
					require.NoError(t, h.NativeAttach(row))
					h.nativeWorkers.Wait()
					if stage == "reviewed" {
						require.NoError(t, (<-g.queued)())
						require.True(t, g.menu.ExplicitReview)
					}
					switch mutation {
					case "row":
						g.current.(*nativeSwitchListContext).selected = "different"
					case "repo":
						g.state.generation++
					case "source":
						g.model.Worktrees[0].Selection.Checkout.Reference = "replacement"
					case "target reference":
						row.Selection.Checkout.Reference = "replacement"
					case "ID":
						*row.Selection.Checkout.ID = "replacement"
					case "missing":
						row.IsPathMissing = true
					case "bare":
						row.IsBare = true
					case "prunable":
						row.Selection.Checkout.Prunable = true
					case "unavailable":
						g.model.WorktreesAvailable = false
					case "cancel":
						h.StopNativeSwitches()
					}
					assert.Equal(t, "physical-target", captured.Checkout.Reference)
					assert.Equal(t, "physical-source", captured.SourceReference)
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
		})
	}
}

func TestNativeAttachOutcomeIsSessionLocalAndEscaped(t *testing.T) {
	h, g, _ := newNativeFlowTest(t, &nativeFlowBackend{})
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{
		SessionLocal: true, SessionKey: "attach-\n\x1b", TargetPath: "target\x1b", Action: "attach",
		Operation:         worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: "source\n\x1b"}},
		AttachmentEffects: &worktreebackend.AttachEffects{MetadataUnconfirmed: true, AttachmentAttempted: true, LinksCreated: 2},
	}, nil))
	assert.Contains(t, g.menu.Prompt, "Session-local review: attach-\\n\\x1b")
	assert.True(t, g.menu.ScrollablePrompt)
	assert.False(t, g.menu.ExplicitReview)
	assert.Contains(t, g.menu.Prompt, h.c.Tr.NativeSource+": source\\n\\x1b")
	assert.Contains(t, g.menu.Prompt, "Metadata initialization unknown: true")
	assert.Contains(t, g.menu.Prompt, "Store release healthy: false")
	assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeOperation+":")
	assert.False(t, strings.ContainsRune(g.menu.Prompt, '\x1b'))
}

func TestNativeAttachTranslatedReviewAndEffectText(t *testing.T) {
	h, _, _ := newNativeFlowTest(t, &nativeFlowBackend{})
	tr := h.c.Tr
	tr.NativeSessionReview = "translated session"
	tr.NativeAttachPath = "{{.state}} -> {{.kind}} -> {{.path}}"
	tr.NativeAttachLinked = "translated leave"
	tr.NativeAttachMissing = "translated create"
	tr.NativeAttachDirectory = "translated live subtree"
	tr.NativeAttachExcludeScope = "translated scope {{.scope}}"
	tr.NativeAttachMetadataWarning = "translated metadata warning"
	tr.NativeAttachEffectsUnknown = "translated unknown effects"
	tr.NativeAttachStoreNotAttempted = "translated store release not attempted"
	lines := h.nativeAttachReviewLines(worktreebackend.ReviewSummary{SessionKey: "attach-\n", Attachment: &worktreebackend.AttachReviewSummary{
		Paths: []worktreebackend.AttachPath{
			{Path: "dir\n\x1b", Kind: "directory", State: "linked"},
			{Path: "file", Kind: "file", State: "missing"},
			{Path: "unknown", Kind: "kind\x1b", State: "state\x1b"},
		},
		ExcludeScope: "scope\n\x1b",
	}})
	text := strings.Join(lines, "\n")
	for _, want := range []string{`translated session: attach-\n`, `translated leave -> directory -> dir\n\x1b`, "translated create -> file -> file", `state\x1b -> kind\x1b -> unknown`, "translated live subtree", `translated scope scope\n\x1b`, "translated metadata warning"} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "\x1b")
	assert.Equal(t, []string{"translated unknown effects"}, h.nativeAttachEffectLines(nil))
	assert.Contains(t, h.nativeAttachEffectLines(&worktreebackend.AttachEffects{}), "translated store release not attempted")
}

func TestNativeAttachStoreReleaseNotAttemptedIsNotFailedRelease(t *testing.T) {
	h, g, _ := newNativeFlowTest(t, &nativeFlowBackend{})
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{SessionLocal: true, AttachmentEffects: &worktreebackend.AttachEffects{}}, nil))
	assert.Contains(t, g.menu.Prompt, "Store release: not attempted")
	assert.NotContains(t, g.menu.Prompt, "Store release healthy: false")
	assert.Contains(t, g.menu.Prompt, "Attachment attempted: false")
}

func TestNativeAttachAdmissionPauseCompletionAndResetRetention(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "helper reset"}[reset], func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			releaseApply := sync.OnceFunc(func() { close(release) })
			defer releaseApply()
			var gui *nativeFlowGUI
			b := &nativeFlowBackend{
				remove: func(_ context.Context, s worktreebackend.Selection, _ worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
					return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Action: "attach", SessionKey: "attach-owned", Path: s.Checkout.Path, Attachment: &worktreebackend.AttachReviewSummary{}}}}, nil
				},
				apply: func(ctx context.Context, r worktreebackend.Review) (worktreebackend.Outcome, error) {
					assert.EqualValues(t, 1, gui.pauses.Load(), "pause precedes effects")
					assert.Empty(t, r.Summary().Operation.OperationID)
					close(started)
					<-release
					assert.NoError(t, ctx.Err(), "helper reset and ordinary quit must join, not cancel Apply")
					return worktreebackend.Outcome{SessionLocal: true, SessionKey: "attach-owned", Action: "attach", Disposition: "succeeded", TargetPath: "target", AttachmentEffects: &worktreebackend.AttachEffects{MetadataInitialized: true}}, nil
				},
			}
			h, g, row := newNativeFlowTest(t, b)
			gui = g
			require.NoError(t, h.NativeAttach(row))
			h.nativeWorkers.Wait()
			require.NoError(t, (<-g.queued)())
			require.NoError(t, g.menu.Items[1].OnPress())
			<-started
			assert.True(t, h.c.Embedded.Lifecycle.Busy())
			var joined chan struct{}
			if reset {
				joined = make(chan struct{})
				h.c.Embedded.Lifecycle.CloseAdmission()
				go func() { h.StopNativeSwitches(); h.c.Embedded.Lifecycle.Wait(); close(joined) }()
				select {
				case <-joined:
					t.Fatal("reset/quit returned before Apply")
				default:
				}
			}
			releaseApply()
			h.c.Embedded.Lifecycle.Wait()
			h.nativeWorkers.Wait()
			if joined != nil {
				<-joined
			}
			assert.Zero(t, g.pauses.Load())
			assert.Zero(t, g.statuses.Load())
			require.Len(t, h.c.Embedded.Lifecycle.Outcomes(), 1)
			assert.Equal(t, "attach-owned", h.c.Embedded.Lifecycle.Outcomes()[0].SessionKey)
			assert.Empty(t, h.c.Embedded.Lifecycle.Outcomes()[0].Operation.OperationID)
			require.NoError(t, (<-g.queued)())
			if reset {
				assert.Zero(t, g.refreshes)
			} else {
				assert.Equal(t, 1, g.refreshes)
				assert.Contains(t, g.menu.Prompt, "Metadata initialized (confirmed): true")
			}
		})
	}
}
