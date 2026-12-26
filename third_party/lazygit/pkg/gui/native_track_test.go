package gui

import (
	"context"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeTrackLiteralPromptDoesNotInheritReviewScrollKeys(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 80, 24)
	apply := 0
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: "Track review", Prompt: strings.Repeat("reviewed effects\n", 80), ExplicitReview: true, HideCancel: true,
		Items: []*types.MenuItem{{Label: "Back", OnPress: func() error { return nil }}, {Label: "APPLY", OnPress: func() error { apply++; return nil }}},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	var captured string
	gui.helpers.Confirmation.CreatePopupPanel(context.Background(), types.CreatePopupPanelOpts{
		Title: gui.Tr.NativeTrackPathPrompt, Editable: true, AllowEmptyInput: true, PreserveWhitespace: true,
		HandleConfirmPrompt: func(path string) error { captured = path; return nil },
	})
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	assert.Equal(t, gui.State.Contexts.Prompt, gui.c.Context().Current())
	for _, key := range []gocui.Key{gocui.NewKeyStrMod("u", gocui.ModCtrl), gocui.NewKeyStrMod("d", gocui.ModCtrl), gocui.NewKeyRune('g'), gocui.NewKeyRune('g'), gocui.NewKeyRune('G'), gocui.NewKeyRune('y'), gocui.NewKeyRune(' ')} {
		handled, err := gui.interceptNativeKey(key)
		require.NoError(t, err)
		assert.False(t, handled, "path editing must never route to the retained review's scroll/approval hook")
	}
	for _, r := range "discard this input" {
		gui.promptEditor(gui.Views.Prompt, gocui.NewKeyRune(r))
	}
	gui.promptEditor(gui.Views.Prompt, gocui.NewKeyStrMod("u", gocui.ModCtrl))
	assert.Empty(t, gui.Views.Prompt.TextArea.GetContent(), "Ctrl+u remains the normal prompt editor's clear-line key")
	literal := `  'quoted "file"' ~/$HOME/[literal]* ggG  `
	for _, r := range literal {
		gui.promptEditor(gui.Views.Prompt, gocui.NewKeyRune(r))
	}
	require.NoError(t, gui.State.Contexts.Prompt.State.OnConfirm())
	assert.Equal(t, literal, captured, "normal prompt confirmation preserves exact filename whitespace and quotes")
	assert.Zero(t, apply)
}

func TestNativeTrackReviewPhysicalVimNavigationNeverApproves(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 80, 24)
	apply := 0
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: gui.Tr.NativeTrack, Prompt: strings.Repeat(gui.Tr.NativeTrackAcquisition+"\n", 40), ExplicitReview: true, HideCancel: true,
		Items: []*types.MenuItem{{Label: gui.Tr.NativeBack, OnPress: func() error { return nil }}, {Label: gui.Tr.NativeApply, OnPress: func() error { apply++; return nil }}},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	for _, key := range []gocui.Key{gocui.NewKeyStrMod("d", gocui.ModCtrl), gocui.NewKeyStrMod("u", gocui.ModCtrl), gocui.NewKeyRune('g'), gocui.NewKeyRune('g'), gocui.NewKeyRune('G'), gocui.NewKeyName(gocui.KeyEnd), gocui.NewKeyRune(' ')} {
		handled, err := gui.interceptNativeKey(key)
		require.NoError(t, err)
		assert.True(t, handled)
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
		assert.Zero(t, apply)
	}
	assert.Contains(t, nativeMenuVisibleText(t, gui), gui.Tr.NativeBack)
	assert.Contains(t, nativeMenuVisibleText(t, gui), gui.Tr.NativeApply)
	handled, err := gui.interceptNativeKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, 1, apply)
}
