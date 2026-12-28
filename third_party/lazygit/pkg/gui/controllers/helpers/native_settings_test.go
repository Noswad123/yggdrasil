package helpers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nativeSettingsSnapshot struct {
	summary worktreebackend.SettingsSummary
}

func (s *nativeSettingsSnapshot) Summary() worktreebackend.SettingsSummary { return s.summary }

type nativeSettingsBackend struct {
	*nativeFlowBackend
	read      func(context.Context, worktreebackend.Source) (worktreebackend.SettingsSnapshot, error)
	placement func(context.Context, worktreebackend.SettingsSnapshot, string) (worktreebackend.Preparation, error)
	label     func(context.Context, worktreebackend.SettingsSnapshot, worktreebackend.Selection, string) (worktreebackend.Preparation, error)
}

func (b *nativeSettingsBackend) ReadSettings(ctx context.Context, s worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
	return b.read(ctx, s)
}

func (b *nativeSettingsBackend) PreparePlacement(ctx context.Context, s worktreebackend.SettingsSnapshot, value string) (worktreebackend.Preparation, error) {
	return b.placement(ctx, s, value)
}

func (b *nativeSettingsBackend) PrepareLabel(ctx context.Context, s worktreebackend.SettingsSnapshot, target worktreebackend.Selection, value string) (worktreebackend.Preparation, error) {
	return b.label(ctx, s, target, value)
}

func newNativeSettingsTest(t *testing.T, b *nativeSettingsBackend) (*WorktreeHelper, *nativeFlowGUI, *models.Worktree) {
	t.Helper()
	h, g, row := newNativeFlowTest(t, b.nativeFlowBackend)
	h.c.Embedded.Lifecycle.CloseAdmission()
	h.c.Embedded.Worktrees = b
	h.c.Embedded.Lifecycle = worktreebackend.NewSession(context.Background(), b)
	return h, g, row
}

func settingsTestSnapshot(source worktreebackend.Source) *nativeSettingsSnapshot {
	return &nativeSettingsSnapshot{worktreebackend.SettingsSummary{
		Source:    source,
		Placement: worktreebackend.PlacementSetting{Ready: true, Root: "/future/line\nroot"},
		Labels:    worktreebackend.LabelSettings{Ready: true, Values: map[string]string{"physical-target": "old\nlabel", "other": "unrelated"}},
	}}
}

func TestNativeSettingsCurrentValuesAndSinglePendingDocument(t *testing.T) {
	for _, tc := range []struct {
		name, root, label, placementRow, labelRow string
		absent                                    bool
	}{
		{"absent defaults", "", "", "Placement [Current]: Sibling default", "Checkout label [Current]: No label", true},
		{"explicit defaults", "", "", "Placement [Current]: Sibling default", "Checkout label [Current]: No label", false},
		{"custom saved", "/custom/root", "saved label", "Placement [Current]: Custom root: /custom/root", `Checkout label [Current]: "saved label"`, false},
		{"escaped literals", " /~/$HOME/../\"\\\n\x1b\t\u96ea ", " \"\\\n\x1b\t\u96ea ", `Placement [Current]: Custom root:  /~/$HOME/../\"\\\n\x1b\t\u96ea `, `Checkout label [Current]: " \"\\\n\x1b\t\u96ea "`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			b := &nativeSettingsBackend{nativeFlowBackend: &nativeFlowBackend{}, read: func(_ context.Context, source worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
				reads++
				s := &nativeSettingsSnapshot{worktreebackend.SettingsSummary{
					Source:    source,
					Placement: worktreebackend.PlacementSetting{Ready: true, Absent: tc.absent, Root: tc.root},
					Labels:    worktreebackend.LabelSettings{Ready: true, Absent: tc.absent},
				}}
				if !tc.absent {
					s.summary.Labels.Values = map[string]string{"physical-target": tc.label, "other": "untouched"}
				}
				return s, nil
			}}
			h, g, row := newNativeSettingsTest(t, b)
			require.NoError(t, h.NativeSettings(row))
			h.nativeWorkers.Wait()
			require.NoError(t, (<-g.queued)())
			currentPrompt := g.menu.Prompt
			assert.True(t, strings.HasPrefix(currentPrompt, tc.placementRow+"\n"+tc.labelRow+"\n"), currentPrompt)
			assert.Greater(t, strings.Index(currentPrompt, h.c.Tr.NativeSettingsLimits), strings.Index(currentPrompt, tc.labelRow))
			assert.NotContains(t, currentPrompt, "\x1b")
			if tc.absent {
				assert.NotContains(t, currentPrompt, "saved", "current effective defaults must not claim a saved preference file")
			}
			for _, field := range []struct {
				index                          int
				name, title, original, literal string
			}{
				{1, h.c.Tr.NativeSettingsPlacementName, h.c.Tr.NativeSettingsPlacement, tc.placementRow, tc.root},
				{2, h.c.Tr.NativeSettingsLabelName, h.c.Tr.NativeSettingsLabel, tc.labelRow, tc.label},
			} {
				nativeMenuPress(t, g, field.name)
				assert.Equal(t, field.title, g.prompt.Title, "retain detailed edit instructions")
				originalPrefill := g.prompt.InitialContent
				require.NoError(t, g.prompt.HandleConfirm(originalPrefill))
				assert.Equal(t, field.original, g.menu.Items[field.index].Label, "unchanged escaped prefill is Current")
				nativeMenuPress(t, g, field.name)
				require.NoError(t, g.prompt.HandleConfirm("new draft"))
				assert.Contains(t, g.menu.Items[field.index].Label, field.name+" [Unsaved]: ")
				assert.Equal(t, currentPrompt, g.menu.Prompt, "draft never replaces observed current values")
				assert.Len(t, g.menu.Items, 4, "only one document Save")
				other := 3 - field.index
				assert.Contains(t, g.menu.Items[other].Label, "[Current]", "switching documents drops the other pending value")
				nativeMenuPress(t, g, field.name)
				require.NoError(t, g.prompt.HandleConfirm(field.literal))
				assert.Equal(t, field.original, g.menu.Items[field.index].Label, "return to the original literal is Current")
				nativeMenuPress(t, g, field.name)
				require.NoError(t, g.prompt.HandleConfirm("pending before switching documents"))
			}
			nativeMenuPress(t, g, h.c.Tr.NativeSettingsLabelName)
			require.NoError(t, g.prompt.HandleConfirm(""))
			want := "Checkout label [Unsaved]: No label"
			if tc.label == "" {
				want = tc.labelRow
			}
			assert.Equal(t, want, g.menu.Items[2].Label)
			assert.Equal(t, currentPrompt, g.menu.Prompt, "clearing a draft must not clear the observed label")
			assert.Equal(t, 1, reads)
			assert.Empty(t, h.c.Embedded.Lifecycle.Results())
		})
	}
}

func TestNativeSettingsLiteralSingleDocumentReviewAndAdmission(t *testing.T) {
	for _, document := range []string{"placement", "labels"} {
		for _, input := range []string{"", "/absolute/~/$HOME/../ literal ", " line\n\x1b\tvalue ", "unchanged prefill"} {
			t.Run(document+"/"+input, func(t *testing.T) {
				reads, prepares := 0, 0
				var snapshot *nativeSettingsSnapshot
				var captured string
				var selection worktreebackend.Selection
				b := &nativeSettingsBackend{nativeFlowBackend: &nativeFlowBackend{apply: func(_ context.Context, r worktreebackend.Review) (worktreebackend.Outcome, error) {
					return worktreebackend.Outcome{
						Action: "settings", SessionLocal: true, SessionKey: r.Summary().SessionKey, Operation: r.Summary().Operation,
						SettingsEffects: &worktreebackend.SettingsEffects{Document: document, Publication: "synced", NamespaceInitialized: true},
					}, nil
				}}}
				b.read = func(_ context.Context, source worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
					reads++
					snapshot = settingsTestSnapshot(source)
					return snapshot, nil
				}
				prepare := func(s worktreebackend.SettingsSnapshot, value string) worktreebackend.Preparation {
					prepares++
					assert.Same(t, snapshot, s, "retain the original opaque observations")
					captured = value
					return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{
						Action: "settings", SessionKey: "settings-one",
						Operation: worktreebackend.Operation{Source: snapshot.summary.Source}, CheckoutRef: selection.Checkout.Reference,
						Settings: &worktreebackend.SettingsReviewSummary{Document: document, DocumentPath: "/state/doc\npath", StateRoot: "/state", InitLifecycle: true, Previous: "old", Value: value, CheckoutDir: selection.Checkout.Path},
					}}}
				}
				b.placement = func(_ context.Context, s worktreebackend.SettingsSnapshot, value string) (worktreebackend.Preparation, error) {
					assert.Equal(t, "placement", document)
					return prepare(s, value), nil
				}
				b.label = func(_ context.Context, s worktreebackend.SettingsSnapshot, target worktreebackend.Selection, value string) (worktreebackend.Preparation, error) {
					assert.Equal(t, "labels", document)
					selection = target
					return prepare(s, value), nil
				}
				h, g, row := newNativeSettingsTest(t, b)
				require.NoError(t, h.NativeSettings(row))
				h.nativeWorkers.Wait()
				require.NoError(t, (<-g.queued)())
				assert.Equal(t, 1, reads)
				assert.Len(t, g.menu.Items, 3, "opening is read-only and has no Save-all")
				title := h.c.Tr.NativeSettingsPlacementName
				if document == "labels" {
					title = h.c.Tr.NativeSettingsLabelName
				}
				nativeMenuPress(t, g, title)
				assert.True(t, g.prompt.PreserveWhitespace)
				assert.True(t, g.prompt.AllowEmptyInput)
				assert.Nil(t, g.prompt.FindSuggestionsFunc)
				want := input
				if input == "unchanged prefill" {
					input = g.prompt.InitialContent
					want = snapshot.summary.Placement.Root
					if document == "labels" {
						want = snapshot.summary.Labels.Values["physical-target"]
					}
				}
				require.NoError(t, g.prompt.HandleConfirm(input))
				currentPrompt := g.menu.Prompt
				assert.Zero(t, prepares)
				nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
				h.nativeWorkers.Wait()
				require.NoError(t, (<-g.queued)())
				assert.Equal(t, want, captured)
				if document == "labels" {
					assert.Equal(t, "physical-target", selection.Checkout.Reference)
					assert.Equal(t, "physical-source", selection.SourceReference)
				}
				assert.True(t, g.menu.ExplicitReview)
				assert.Equal(t, h.c.Tr.NativeBack, g.menu.Items[0].Label)
				assert.Contains(t, g.menu.Prompt, nativeDisplayText("/state/doc\npath"))
				assert.Contains(t, g.menu.Prompt, h.c.Tr.NativeAttachInitLifecycle+": true")
				assert.NotContains(t, g.menu.Prompt, "\x1b")
				old := g.menu
				require.NoError(t, old.OnCancel())
				assert.Equal(t, h.c.Tr.NativeSettings, g.menu.Title, "Back must return to Settings, never remove")
				assert.Equal(t, currentPrompt, g.menu.Prompt, "Back retains the original observed values")
				assert.ErrorIs(t, old.Items[1].OnPress(), worktreebackend.ErrReviewConsumed)
				nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
				h.nativeWorkers.Wait()
				require.NoError(t, (<-g.queued)())
				review := g.menu
				require.NoError(t, review.Items[1].OnPress())
				h.c.Embedded.Lifecycle.Wait()
				h.nativeWorkers.Wait()
				assert.True(t, review.Skip(), "any admitted Save invalidates the snapshot")
				require.NoError(t, (<-g.queued)())
				assert.Contains(t, g.menu.Prompt, h.c.Tr.NativeSettingsPublication+": synced")
				assert.Contains(t, g.menu.Prompt, h.c.Tr.NativeSettingsNamespace+": true")
				assert.NotContains(t, g.menu.Prompt, h.c.Tr.NativeAttachEffectsUnknown)
				assert.Equal(t, 1, reads)
				assert.Equal(t, "unrelated", snapshot.summary.Labels.Values["other"])
				assert.Zero(t, g.pauses.Load())
				assert.Zero(t, g.statuses.Load())
			})
		}
	}
}

func TestNativeSettingsIndependentDocumentErrorsAndUnavailableSelection(t *testing.T) {
	for _, blocked := range []string{"placement", "labels", "placement unready", "labels unready", "placement unsupported", "labels unsupported", "selection", "nil target", "ineligible", "read"} {
		t.Run(blocked, func(t *testing.T) {
			b := &nativeSettingsBackend{nativeFlowBackend: &nativeFlowBackend{}, read: func(_ context.Context, source worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
				if blocked == "read" {
					return nil, errors.New("read failed\x1b")
				}
				s := settingsTestSnapshot(source)
				if blocked == "placement" {
					s.summary.Placement = worktreebackend.PlacementSetting{Error: "placement failed\x1b"}
				}
				if blocked == "labels" {
					s.summary.Labels = worktreebackend.LabelSettings{Error: "labels failed\x1b"}
				}
				switch blocked {
				case "placement unready":
					s.summary.Placement = worktreebackend.PlacementSetting{}
				case "labels unready":
					s.summary.Labels = worktreebackend.LabelSettings{}
				case "placement unsupported":
					s.summary.Placement = worktreebackend.PlacementSetting{Ready: true, Error: "unsupported document\x1b"}
				case "labels unsupported":
					s.summary.Labels = worktreebackend.LabelSettings{Ready: true, Error: "unsupported document\x1b"}
				}
				return s, nil
			}}
			h, g, row := newNativeSettingsTest(t, b)
			if blocked == "selection" {
				row.Selection = nil
			}
			if blocked == "nil target" {
				row = nil
			}
			if blocked == "ineligible" {
				row.IsPrunable = true
			}
			require.NoError(t, h.NativeSettings(row))
			h.nativeWorkers.Wait()
			err := (<-g.queued)()
			if blocked == "read" {
				require.ErrorContains(t, err, "read failed")
				assert.NotContains(t, err.Error(), "\x1b")
				assert.Empty(t, g.menu.Items)
				return
			}
			require.NoError(t, err)
			bad, good := 1, 2
			if !strings.HasPrefix(blocked, "placement") {
				bad, good = 2, 1
			}
			assert.NotNil(t, g.menu.Items[bad].DisabledReason)
			assert.Contains(t, g.menu.Items[bad].Label, h.c.Tr.NativeSettingsUnavailable)
			for _, text := range []string{g.menu.Items[bad].Label, strings.Split(g.menu.Prompt, "\n")[bad-1]} {
				assert.NotContains(t, text, "[Current]")
				assert.NotContains(t, text, "[Unsaved]")
				assert.NotContains(t, text, "Sibling default")
				assert.NotContains(t, text, "No label")
				assert.NotContains(t, text, "\x1b")
			}
			assert.Nil(t, g.menu.Items[good].DisabledReason)
			require.NoError(t, g.menu.Items[bad].OnPress())
			assert.Nil(t, g.prompt.HandleConfirm)
			require.NoError(t, g.menu.Items[good].OnPress())
			assert.NotNil(t, g.prompt.HandleConfirm)
			assert.Empty(t, h.c.Embedded.Lifecycle.Results())
		})
	}
}

func TestNativeSettingsInvalidationAcrossReadDraftPreparationAndReview(t *testing.T) {
	for _, stage := range []string{"read", "draft", "preparation", "review"} {
		for _, mutation := range []string{"apply", "selection", "physical ref", "target ID", "missing", "source", "context", "new draft", "repo", "stop"} {
			t.Run(stage+"/"+mutation, func(t *testing.T) {
				b := &nativeSettingsBackend{
					nativeFlowBackend: &nativeFlowBackend{apply: func(context.Context, worktreebackend.Review) (worktreebackend.Outcome, error) {
						return worktreebackend.Outcome{}, nil
					}},
					read: func(_ context.Context, s worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
						return settingsTestSnapshot(s), nil
					},
					placement: func(context.Context, worktreebackend.SettingsSnapshot, string) (worktreebackend.Preparation, error) {
						return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{Action: "settings", SessionKey: "settings-stale", Settings: &worktreebackend.SettingsReviewSummary{Document: "placement"}}}}, nil
					},
				}
				h, g, row := newNativeSettingsTest(t, b)
				require.NoError(t, h.NativeSettings(row))
				h.nativeWorkers.Wait()
				var retained types.CreateMenuOptions
				if stage != "read" {
					require.NoError(t, (<-g.queued)())
					nativeMenuPress(t, g, h.c.Tr.NativeSettingsPlacementName)
					require.NoError(t, g.prompt.HandleConfirm("/new"))
					retained = g.menu
					if stage != "draft" {
						nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
						h.nativeWorkers.Wait()
						if stage == "review" {
							require.NoError(t, (<-g.queued)())
							retained = g.menu
						}
					}
				}
				switch mutation {
				case "apply":
					require.NoError(t, h.c.Embedded.Lifecycle.Admit(nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "intervening"}}}, nil))
					h.c.Embedded.Lifecycle.Wait()
				case "selection":
					g.current.(*nativeSwitchListContext).selected = "another"
				case "physical ref":
					row.Selection.Checkout.Reference = "replaced"
				case "target ID":
					*row.Selection.Checkout.ID = "replaced"
				case "missing":
					row.IsPathMissing = true
				case "source":
					g.model.Worktrees[0].Selection.Checkout.Reference = "replaced"
				case "context":
					g.current = &nativeSwitchListContext{}
				case "new draft":
					_, err := h.nativeDraft()
					require.NoError(t, err)
				case "repo":
					g.state.generation++
				case "stop":
					h.StopNativeSwitches()
				}
				if stage == "read" || stage == "preparation" {
					require.NoError(t, (<-g.queued)())
					assert.False(t, g.menu.ExplicitReview)
					if stage == "read" {
						assert.Empty(t, g.menu.Items)
					}
				} else {
					assert.True(t, retained.Skip())
					if stage == "review" {
						require.NoError(t, retained.Items[1].OnPress())
					} else {
						nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
					}
				}
				h.nativeWorkers.Wait()
				assert.Empty(t, g.queued)
				want := 0
				if mutation == "apply" {
					want = 1
				}
				assert.Len(t, h.c.Embedded.Lifecycle.Results(), want)
			})
		}
	}
}

func TestNativeSettingsReadSpanningCompletedApplyIsDiscarded(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	b := &nativeSettingsBackend{nativeFlowBackend: &nativeFlowBackend{apply: func(context.Context, worktreebackend.Review) (worktreebackend.Outcome, error) {
		return worktreebackend.Outcome{}, nil
	}}, read: func(_ context.Context, s worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
		close(started)
		<-release
		return settingsTestSnapshot(s), nil
	}}
	h, g, row := newNativeSettingsTest(t, b)
	// Release the worker even if an assertion fails before normal teardown.
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	require.NoError(t, h.NativeSettings(row))
	<-started
	require.NoError(t, h.c.Embedded.Lifecycle.Admit(nativeFlowReview{worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "during-read"}}}, nil))
	h.c.Embedded.Lifecycle.Wait()
	close(release)
	h.nativeWorkers.Wait()
	assert.Empty(t, g.queued)
	assert.Empty(t, g.menu.Items)
}

func TestNativeSettingsOptionalCapabilityNeverFallsBack(t *testing.T) {
	h, g, row := newNativeFlowTest(t, &nativeFlowBackend{})
	assert.NotNil(t, h.NativeSettingsReason())
	assert.Error(t, h.NativeSettings(row))
	assert.Empty(t, g.menu.Items)
	assert.Nil(t, g.prompt.HandleConfirm)
	assert.Empty(t, g.queued)
}

func TestNativeSettingsReviewBackRoutesNeverEnterCreateOrRemove(t *testing.T) {
	for _, document := range []string{"placement", "placement without target", "labels"} {
		for _, route := range []string{"Back", "cancel", "Enter", "Esc"} {
			t.Run(document+"/"+route, func(t *testing.T) {
				reads, prepares := 0, 0
				b := &nativeSettingsBackend{nativeFlowBackend: &nativeFlowBackend{
					create: func(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
						t.Error("Settings dispatched create")
						return worktreebackend.Preparation{}, nil
					},
					remove: func(context.Context, worktreebackend.Selection, worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
						t.Error("Settings dispatched remove")
						return worktreebackend.Preparation{}, nil
					},
				}}
				b.read = func(_ context.Context, source worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
					reads++
					return settingsTestSnapshot(source), nil
				}
				prepare := func(snapshot worktreebackend.SettingsSnapshot, value string) worktreebackend.Preparation {
					prepares++
					return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{
						Action: "settings", SessionKey: "settings-back", Operation: worktreebackend.Operation{Source: snapshot.Summary().Source},
						Settings: &worktreebackend.SettingsReviewSummary{Document: document, Value: value},
					}}}
				}
				b.placement = func(_ context.Context, s worktreebackend.SettingsSnapshot, value string) (worktreebackend.Preparation, error) {
					assert.NotEqual(t, "labels", document)
					return prepare(s, value), nil
				}
				b.label = func(_ context.Context, s worktreebackend.SettingsSnapshot, target worktreebackend.Selection, value string) (worktreebackend.Preparation, error) {
					assert.Equal(t, "labels", document)
					assert.Equal(t, "physical-target", target.Checkout.Reference)
					return prepare(s, value), nil
				}
				h, g, row := newNativeSettingsTest(t, b)
				if document == "placement without target" {
					row = nil
				}
				require.NoError(t, h.NativeSettings(row))
				h.nativeWorkers.Wait()
				require.NoError(t, (<-g.queued)())
				title := h.c.Tr.NativeSettingsPlacementName
				if document == "labels" {
					title = h.c.Tr.NativeSettingsLabelName
				}
				nativeMenuPress(t, g, title)
				require.NoError(t, g.prompt.HandleConfirm("literal draft"))
				draftMenu := g.menu
				nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
				h.nativeWorkers.Wait()
				require.NoError(t, (<-g.queued)())
				review := g.menu
				require.True(t, review.ExplicitReview)
				switch route {
				case "Back":
					require.NoError(t, review.Items[0].OnPress())
				case "cancel":
					require.NoError(t, review.OnCancel())
				default:
					menu := guiContext.NewMenuContext(&guiContext.ContextCommon{Common: h.c.Common, IGuiCommon: &nativeCancelGUI{}})
					menu.SetMenuItems(review.Items, nil)
					menu.SetOnCancel(review.OnCancel)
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
				assert.Equal(t, h.c.Tr.NativeSettings, g.menu.Title)
				assert.False(t, g.menu.ExplicitReview)
				assert.True(t, review.Skip())
				assert.True(t, draftMenu.Skip(), "Back invalidates retained draft callbacks too")
				assert.ErrorIs(t, review.Items[1].OnPress(), worktreebackend.ErrReviewConsumed)
				nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
				h.nativeWorkers.Wait()
				require.NoError(t, (<-g.queued)())
				assert.True(t, g.menu.ExplicitReview)
				assert.Contains(t, g.menu.Prompt, "literal draft")
				assert.Equal(t, 1, reads, "Back must not reread or rebase the original observations")
				assert.Equal(t, 2, prepares)
				assert.Empty(t, h.c.Embedded.Lifecycle.Results())
			})
		}
	}
}

func TestNativeSettingsFreshReadAfterLabelSaveAndForegroundRefresh(t *testing.T) {
	reads, applies := 0, 0
	persisted := "before save"
	b := &nativeSettingsBackend{nativeFlowBackend: &nativeFlowBackend{}}
	b.read = func(_ context.Context, source worktreebackend.Source) (worktreebackend.SettingsSnapshot, error) {
		reads++
		snapshot := settingsTestSnapshot(source)
		snapshot.summary.Labels.Values["physical-target"] = persisted
		return snapshot, nil
	}
	b.label = func(_ context.Context, snapshot worktreebackend.SettingsSnapshot, target worktreebackend.Selection, value string) (worktreebackend.Preparation, error) {
		return worktreebackend.Preparation{Review: nativeFlowReview{worktreebackend.ReviewSummary{
			Action: "settings", SessionKey: "settings-save-reopen", Operation: worktreebackend.Operation{Source: snapshot.Summary().Source},
			CheckoutRef: target.Checkout.Reference, Settings: &worktreebackend.SettingsReviewSummary{Document: "labels", CheckoutDir: target.Checkout.Path, Value: value},
		}}}, nil
	}
	b.apply = func(_ context.Context, review worktreebackend.Review) (worktreebackend.Outcome, error) {
		applies++
		persisted = review.Summary().Settings.Value
		return worktreebackend.Outcome{
			Action: "settings", SessionLocal: true, SessionKey: review.Summary().SessionKey,
			SettingsEffects: &worktreebackend.SettingsEffects{Document: "labels", Publication: "synced"},
		}, nil
	}
	h, g, row := newNativeSettingsTest(t, b)
	require.NoError(t, h.NativeSettings(row))
	h.nativeWorkers.Wait()
	require.NoError(t, (<-g.queued)())
	nativeMenuPress(t, g, h.c.Tr.NativeSettingsLabelName)
	require.NoError(t, g.prompt.HandleConfirm("saved label"))
	nativeMenuPress(t, g, h.c.Tr.NativeSettingsSave)
	h.nativeWorkers.Wait()
	require.NoError(t, (<-g.queued)())
	nativeMenuPress(t, g, h.c.Tr.NativeApply)
	h.c.Embedded.Lifecycle.Wait()
	h.nativeWorkers.Wait()
	require.NoError(t, (<-g.queued)())
	require.Contains(t, g.menu.Prompt, h.c.Tr.NativeSettingsPublication+": synced")
	nativeMenuPress(t, g, h.c.Tr.NativeBack)
	assert.False(t, h.c.Embedded.Lifecycle.Busy())
	assert.False(t, g.g.Busy())
	assert.Zero(t, g.statuses.Load())
	assert.Zero(t, g.pauses.Load())
	for _, foregroundRefresh := range []bool{false, true} {
		if foregroundRefresh {
			// R's all-scope refresh is foreground work. Hold its task open to
			// distinguish that busy guard from an unfinished native Apply.
			task := g.g.NewTask()
			t.Cleanup(task.Done)
			assert.False(t, h.c.Embedded.Lifecycle.Busy())
			reason := h.NativeSettingsReason()
			require.NotNil(t, reason)
			assert.Equal(t, h.c.Tr.NativeSettingsBusy, reason.Text)
			err := h.NativeSettings(row)
			require.EqualError(t, err, h.c.Tr.NativeSettingsBusy)
			assert.NotErrorIs(t, err, worktreebackend.ErrSessionBusy)
			assert.Empty(t, g.queued, "busy foreground refresh must not start a Settings read")
			task.Done()
		}
		assert.Nil(t, h.NativeSettingsReason())
		require.NoError(t, h.NativeSettings(row), "a completed Save/refresh must allow a fresh Settings draft")
		h.nativeWorkers.Wait()
		require.NoError(t, (<-g.queued)())
		assert.Equal(t, h.c.Tr.NativeSettings, g.menu.Title)
		nativeMenuPress(t, g, h.c.Tr.NativeSettingsLabelName)
		assert.Equal(t, "saved label", g.prompt.InitialContent, "reopen reads current preferences, not the consumed snapshot")
		require.NoError(t, g.prompt.HandleClose())
	}
	assert.Equal(t, 3, reads)
	assert.Equal(t, 1, applies)
	assert.False(t, h.c.Embedded.Lifecycle.Busy())
	assert.False(t, g.g.Busy())
}
