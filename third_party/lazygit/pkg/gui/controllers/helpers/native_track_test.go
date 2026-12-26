package helpers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/petermattis/goid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nativeTrackBackend struct {
	*nativeFlowBackend
	track func(context.Context, worktreebackend.Selection, string) (worktreebackend.Preparation, error)
}

func (b *nativeTrackBackend) PrepareTrack(ctx context.Context, s worktreebackend.Selection, path string) (worktreebackend.Preparation, error) {
	return b.track(ctx, s, path)
}

func newNativeTrackTest(t *testing.T, b *nativeTrackBackend) (*WorktreeHelper, *nativeFlowGUI, *models.Worktree) {
	t.Helper()
	h, g, row := newNativeFlowTest(t, b.nativeFlowBackend)
	h.c.Embedded.Lifecycle.CloseAdmission()
	h.c.Embedded.Lifecycle.Wait()
	h.c.Embedded.Worktrees = b
	h.c.Embedded.Lifecycle = worktreebackend.NewSession(context.Background(), b)
	return h, g, row
}

func nativeTrackTestReview(s worktreebackend.Selection, literal string) *nativeFlowReview {
	return &nativeFlowReview{summary: worktreebackend.ReviewSummary{
		Action: "track", Path: s.Checkout.Path + "/" + literal, SessionKey: "track-reviewed\n\x1b",
		Operation:   worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, Reference: s.SourceReference}},
		CheckoutRef: s.Checkout.Reference,
		Track: &worktreebackend.TrackReviewSummary{
			CheckoutDir: s.Checkout.Path, RelativePath: literal, SizeBytes: 123,
			BackupRef: "backups/original\n\x1b", CentralParents: []string{"central/parent\n\x1b"},
			ExcludeChanged: true, ExcludeScope: "common", ExcludeParent: true, InitLifecycle: true, StateRoot: "state\n\x1b",
		},
	}}
}

func TestNativeTrackLiteralPromptExactSelectionAndContentFreeReview(t *testing.T) {
	for _, literal := range []string{" file with spaces ", `"quoted"`, "~/$HOME/[literal]*", "line\n\x1b\tname", "\t"} {
		for _, raw := range []bool{false, true} {
			t.Run(literal+map[bool]string{false: "/registered", true: "/raw"}[raw], func(t *testing.T) {
				ui := goid.Get()
				var captured worktreebackend.Selection
				var capturedPath string
				var review *nativeFlowReview
				b := &nativeTrackBackend{nativeFlowBackend: &nativeFlowBackend{}, track: func(_ context.Context, s worktreebackend.Selection, path string) (worktreebackend.Preparation, error) {
					assert.NotEqual(t, ui, goid.Get(), "preview belongs on the bounded worker")
					captured, capturedPath = s, path
					review = nativeTrackTestReview(s, path)
					if s.Checkout.ID != nil {
						review.summary.CheckoutID = *s.Checkout.ID
					}
					return worktreebackend.Preparation{Review: review}, nil
				}}
				h, g, row := newNativeTrackTest(t, b)
				if raw {
					row.Selection.Checkout.ID = nil
				}
				row.IsMain, row.Selection.Checkout.Main, row.Selection.Checkout.Locked = true, true, true
				require.NoError(t, h.NativeTrack(row))
				assert.True(t, g.prompt.PreserveWhitespace)
				assert.True(t, g.prompt.AllowEmptyInput)
				assert.Empty(t, g.prompt.InitialContent)
				assert.Nil(t, g.prompt.FindSuggestionsFunc, "no picker or path completion")
				require.NoError(t, g.prompt.HandleConfirm(literal))
				require.NoError(t, g.prompt.HandleConfirm("retained handler must not change the preview path"))
				h.nativeWorkers.Wait()
				assert.Equal(t, literal, capturedPath, "never trim, expand, clean, or unquote literal input")
				assert.Equal(t, "physical-source", captured.SourceReference)
				assert.Equal(t, "physical-target", captured.Checkout.Reference)
				assert.Equal(t, raw, captured.Checkout.ID == nil)
				if !raw {
					assert.NotSame(t, row.Selection.Checkout.ID, captured.Checkout.ID)
				}
				require.NoError(t, (<-g.queued)())
				require.Len(t, g.menu.Items, 2)
				assert.True(t, g.menu.ExplicitReview)
				assert.Equal(t, h.c.Tr.NativeBack, g.menu.Items[0].Label)
				for _, value := range []string{row.Path, literal, "backups/original\n\x1b", "central/parent\n\x1b", "state\n\x1b", "track-reviewed\n\x1b"} {
					assert.Contains(t, g.menu.Prompt, nativeDisplayText(value))
				}
				for _, text := range []string{"only after approval", "inode/ctime", "not immutable preview bytes", "0600", "previously committed", "unsnapshotted", "SHA-1", "ordinary index", "managed hooks", "v2 mapping", "Unborn"} {
					assert.Contains(t, g.menu.Prompt, text)
				}
				assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeOperation+":")
				assert.NotContains(t, g.menu.Prompt, "\x1b")
				frozen := g.menu.Prompt
				review.summary.Track.CentralParents[0] = "changed-parent"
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
}

func TestNativeTrackBlankCancelAndStalePromptNeverPreview(t *testing.T) {
	for _, action := range []string{"blank", "cancel", "row", "source", "target ID", "repo", "replacement draft"} {
		t.Run(action, func(t *testing.T) {
			b := &nativeTrackBackend{nativeFlowBackend: &nativeFlowBackend{}, track: func(context.Context, worktreebackend.Selection, string) (worktreebackend.Preparation, error) {
				t.Error("stale/canceled prompt dispatched a preview")
				return worktreebackend.Preparation{}, nil
			}}
			h, g, row := newNativeTrackTest(t, b)
			require.NoError(t, h.NativeTrack(row))
			confirm := g.prompt.HandleConfirm
			switch action {
			case "blank":
				require.NoError(t, confirm(""))
			case "cancel":
				require.NoError(t, g.prompt.HandleClose())
			case "row":
				g.current.(*nativeSwitchListContext).selected = "another-row"
			case "source":
				g.model.Worktrees[0].Selection.Checkout.Reference = "replaced-source"
			case "target ID":
				*row.Selection.Checkout.ID = "replaced-ID"
			case "repo":
				g.state.generation++
			case "replacement draft":
				_, err := h.nativeDraft()
				require.NoError(t, err)
			}
			require.NoError(t, confirm("literal"))
			h.nativeWorkers.Wait()
			assert.Empty(t, g.queued)
			assert.False(t, g.menu.ExplicitReview)
		})
	}
}

func TestNativeTrackQueuedAndRetainedReviewsRejectStaleSelectionAndPathVersion(t *testing.T) {
	for _, stage := range []string{"queued", "reviewed"} {
		for _, mutation := range []string{"row", "repo", "source", "target ref", "ID", "nil ID", "path version", "unavailable", "missing", "bare", "prunable", "stop", "new draft"} {
			t.Run(stage+"/"+mutation, func(t *testing.T) {
				var captured worktreebackend.Selection
				var capturedPath string
				b := &nativeTrackBackend{nativeFlowBackend: &nativeFlowBackend{}, track: func(_ context.Context, s worktreebackend.Selection, path string) (worktreebackend.Preparation, error) {
					captured, capturedPath = s, path
					return worktreebackend.Preparation{Review: nativeTrackTestReview(s, path)}, nil
				}}
				h, g, row := newNativeTrackTest(t, b)
				d, err := h.nativeSelectedDraft(row, h.NativeTrackReason)
				require.NoError(t, err)
				d.track = true
				require.NoError(t, h.nativeTrackPrompt(d))
				require.NoError(t, g.prompt.HandleConfirm(" exact path "))
				h.nativeWorkers.Wait()
				if stage == "reviewed" {
					require.NoError(t, (<-g.queued)())
					require.True(t, g.menu.ExplicitReview)
				}
				switch mutation {
				case "row":
					g.current.(*nativeSwitchListContext).selected = "another"
				case "repo":
					g.state.generation++
				case "source":
					g.model.Worktrees[0].Selection.Checkout.Reference = "replacement"
				case "target ref":
					row.Selection.Checkout.Reference = "replacement"
				case "ID":
					*row.Selection.Checkout.ID = "replacement"
				case "nil ID":
					row.Selection.Checkout.ID = nil
				case "path version":
					d.relativePath = "changed"
					d.version++
				case "unavailable":
					g.model.WorktreesAvailable = false
				case "missing":
					row.IsPathMissing = true
				case "bare":
					row.IsBare = true
				case "prunable":
					row.Selection.Checkout.Prunable = true
				case "stop":
					h.StopNativeSwitches()
				case "new draft":
					_, err := h.nativeDraft()
					require.NoError(t, err)
				}
				assert.Equal(t, " exact path ", capturedPath)
				assert.Equal(t, "registered-target", *captured.Checkout.ID)
				assert.Equal(t, "physical-target", captured.Checkout.Reference)
				assert.Equal(t, "physical-source", captured.SourceReference)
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

func TestNativeTrackOptionalCapabilityNeverFallsBackAndCurrentCheckoutAllowed(t *testing.T) {
	h, g, row := newNativeFlowTest(t, &nativeFlowBackend{})
	assert.NotNil(t, h.NativeTrackReason(row))
	assert.Error(t, h.NativeTrack(row))
	assert.Nil(t, g.prompt.HandleConfirm)
	b := &nativeTrackBackend{nativeFlowBackend: &nativeFlowBackend{}, track: func(_ context.Context, s worktreebackend.Selection, path string) (worktreebackend.Preparation, error) {
		return worktreebackend.Preparation{Review: nativeTrackTestReview(s, path)}, nil
	}}
	h, g, _ = newNativeTrackTest(t, b)
	current := g.model.Worktrees[0]
	current.IsMain, current.Selection.Checkout.Main, current.Selection.Checkout.Locked = true, true, true
	require.NoError(t, h.NativeTrack(current))
	require.NoError(t, g.prompt.HandleConfirm("file"))
	h.nativeWorkers.Wait()
	require.NoError(t, (<-g.queued)())
	assert.Contains(t, g.menu.Prompt, nativeDisplayText(current.Path))
}

func TestNativeTrackApplyPauseAndResetJoinRetention(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "reset and quit"}[reset], func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			releaseApply := sync.OnceFunc(func() { close(release) })
			defer releaseApply()
			var g *nativeFlowGUI
			var frozen worktreebackend.Review
			b := &nativeTrackBackend{nativeFlowBackend: &nativeFlowBackend{}, track: func(_ context.Context, s worktreebackend.Selection, path string) (worktreebackend.Preparation, error) {
				frozen = nativeTrackTestReview(s, path)
				return worktreebackend.Preparation{Review: frozen}, nil
			}}
			b.apply = func(ctx context.Context, r worktreebackend.Review) (worktreebackend.Outcome, error) {
				assert.EqualValues(t, 1, g.pauses.Load(), "pause before Apply effects")
				assert.Same(t, frozen, r)
				assert.Empty(t, r.Summary().Operation.OperationID)
				close(started)
				<-release
				assert.NoError(t, ctx.Err(), "reset/ordinary quit joins rather than canceling import")
				return worktreebackend.Outcome{
					SessionLocal: true, SessionKey: r.Summary().SessionKey, Action: "track", TargetPath: r.Summary().Path,
					Operation: r.Summary().Operation, Disposition: "succeeded", TrackEffects: &worktreebackend.TrackEffects{ImportAttempted: true, SourceLink: "confirmed"},
				}, nil
			}
			h, gui, row := newNativeTrackTest(t, b)
			g = gui
			require.NoError(t, h.NativeTrack(row))
			require.NoError(t, g.prompt.HandleConfirm("imported"))
			h.nativeWorkers.Wait()
			require.NoError(t, (<-g.queued)())
			apply := g.menu.Items[1].OnPress
			require.NoError(t, apply())
			assert.ErrorIs(t, apply(), worktreebackend.ErrReviewConsumed)
			<-started
			assert.NotNil(t, h.NativeTrackReason(row), "session capacity is shared")
			joined := make(chan struct{})
			if reset {
				h.c.Embedded.Lifecycle.CloseAdmission()
				go func() { h.StopNativeSwitches(); h.c.Embedded.Lifecycle.Wait(); close(joined) }()
				select {
				case <-joined:
					t.Fatal("quit returned before import completed")
				default:
				}
			}
			releaseApply()
			h.c.Embedded.Lifecycle.Wait()
			h.nativeWorkers.Wait()
			if reset {
				<-joined
			}
			assert.Zero(t, g.pauses.Load())
			assert.Zero(t, g.statuses.Load())
			require.Len(t, h.c.Embedded.Lifecycle.Outcomes(), 1)
			assert.Empty(t, h.c.Embedded.Lifecycle.Outcomes()[0].Operation.OperationID)
			assert.True(t, h.c.Embedded.Lifecycle.Outcomes()[0].SessionLocal)
			require.NoError(t, (<-g.queued)())
			if reset {
				assert.Zero(t, g.refreshes)
			} else {
				assert.Equal(t, 1, g.refreshes)
				assert.Contains(t, g.menu.Prompt, "Shared source link phase: confirmed")
			}
		})
	}
}

func TestNativeTrackOutcomeAllFactsEscapedAndNotAttachment(t *testing.T) {
	h, g, _ := newNativeFlowTest(t, &nativeFlowBackend{})
	identity := "identity\n\x1b" + strings.Repeat("x", 2200) + "-tail"
	e := &worktreebackend.TrackEffects{
		MetadataInitialized: true, MetadataUnconfirmed: true, ImportAttempted: true,
		RelativePath: identity, BackupRef: identity, SizeBytes: 123, BytesAcquired: 122,
		OldCheckpoint: identity, NewCheckpoint: identity, Staging: "confirmed", Central: "unconfirmed", Objects: "confirmed", Checkpoint: "unconfirmed",
		Exclude: "not_attempted", Backup: "confirmed", SourceMoved: "confirmed", SourceLink: "unconfirmed", Config: "not_attempted",
	}
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{
		SessionLocal: true, SessionKey: identity, TargetPath: identity, Action: "track",
		Operation: worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: identity}}, TrackEffects: e,
	}, nil))
	assert.True(t, g.menu.ScrollablePrompt)
	assert.False(t, g.menu.ExplicitReview)
	assert.Contains(t, g.menu.Prompt, nativeDisplayText(identity))
	for _, label := range []string{h.c.Tr.NativeSource, h.c.Tr.NativeTarget, h.c.Tr.NativeTrackRelativePath, h.c.Tr.NativeTrackBackup, h.c.Tr.NativeTrackPriorCheckpoint, h.c.Tr.NativeTrackNewCheckpoint} {
		assert.Contains(t, g.menu.Prompt, label+": "+nativeDisplayText(identity))
	}
	for _, text := range []string{"123", "122", "Private import staging phase: confirmed", "Private central copy phase: unconfirmed", "Private history objects phase: confirmed", "Private checkpoint phase: unconfirmed", "Git exclude phase: not_attempted", "Original backup phase: confirmed", "Original source moved phase: confirmed", "Shared source link phase: unconfirmed", "Mapping configuration phase: not_attempted", "Import cleanup healthy: false"} {
		assert.Contains(t, g.menu.Prompt, text)
	}
	assert.NotContains(t, g.menu.Prompt, "\x1b")
	assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeOperation+":")
	assert.NotContains(t, g.menu.Prompt, "Attachment effects")
	e.ImportAttempted = false
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{Action: "track", SessionLocal: true, TrackEffects: e}, nil))
	assert.Contains(t, g.menu.Prompt, "Store release: not attempted")
	assert.Contains(t, g.menu.Prompt, "Import cleanup: not attempted")
	assert.NotContains(t, g.menu.Prompt, "Store release healthy: false")
	h.c.Tr.NativeTrackEffectsUnknown = "translated track uncertainty"
	require.NoError(t, h.nativeOutcome(worktreebackend.Outcome{Action: "track", SessionLocal: true}, nil))
	assert.Contains(t, g.menu.Prompt, "translated track uncertainty")
	assert.NotContains(t, g.menu.Prompt, "Attachment effects")
}

func TestNativeTrackRefusalPreservesSanitizedDiagnosticAndFirstSliceHelp(t *testing.T) {
	b := &nativeTrackBackend{nativeFlowBackend: &nativeFlowBackend{}, track: func(context.Context, worktreebackend.Selection, string) (worktreebackend.Preparation, error) {
		return worktreebackend.Preparation{}, errors.New("native track refused: managed hooks\n\x1b")
	}}
	h, g, row := newNativeTrackTest(t, b)
	require.NoError(t, h.NativeTrack(row))
	require.NoError(t, g.prompt.HandleConfirm("file"))
	h.nativeWorkers.Wait()
	err := (<-g.queued)()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `managed hooks\n\x1b`)
	assert.Contains(t, err.Error(), h.c.Tr.NativeTrackLimits)
	assert.NotContains(t, err.Error(), "\x1b")
	assert.NotContains(t, err.Error(), "uninstall")
	assert.Empty(t, h.c.Embedded.Lifecycle.Results())
}

func TestNativeTrackRenderingUsesTranslatedPolicyLabels(t *testing.T) {
	h, _, row := newNativeFlowTest(t, &nativeFlowBackend{})
	tr := h.c.Tr
	tr.NativeTrackAcquisition = "translated acquisition policy"
	tr.NativeTrackCheckpointPolicy = "translated checkpoint policy"
	tr.NativeTrackBackupPrivacy = "translated backup privacy"
	tr.NativeTrackLifecycleWarning = "translated lifecycle warning"
	tr.NativeTrackCleanupNotAttempted = "translated cleanup not attempted"
	tr.NativeTrackRelativePath = "translated relative path"
	review := nativeTrackTestReview(*row.Selection, " file ")
	text := strings.Join(h.nativeTrackReviewLines(review.Summary()), "\n")
	for _, value := range []string{tr.NativeTrackAcquisition, tr.NativeTrackCheckpointPolicy, tr.NativeTrackBackupPrivacy, tr.NativeTrackLifecycleWarning, "translated relative path:  file "} {
		assert.Contains(t, text, value)
	}
	assert.Contains(t, h.nativeTrackEffectLines(&worktreebackend.TrackEffects{}), tr.NativeTrackCleanupNotAttempted)
}
