package gui

import (
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeInitializeReviewPhysicalApprovalAndRepositoryScopeLayout(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 80, 24)
	apply, back := 0, 0
	open := func() {
		t.Helper()
		require.NoError(t, gui.createMenu(types.CreateMenuOptions{
			Title: gui.Tr.NativeInitialize, ExplicitReview: true, HideCancel: true,
			OnCancel: func() error { back++; return nil },
			Prompt:   gui.Tr.NativeInitializeScope + "\n" + strings.Repeat(gui.Tr.NativeInitializePublication+"\n", 40),
			Items:    []*types.MenuItem{{Label: gui.Tr.NativeBack, OnPress: func() error { back++; return nil }}, {Label: gui.Tr.NativeApply, OnPress: func() error { apply++; return nil }}},
		}))
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
	}
	open()
	for _, key := range []gocui.Key{gocui.NewKeyRune('g'), gocui.NewKeyRune('g'), gocui.NewKeyStrMod("d", gocui.ModCtrl), gocui.NewKeyStrMod("u", gocui.ModCtrl), gocui.NewKeyRune('G'), gocui.NewKeyRune(' ')} {
		handled, err := gui.interceptNativeKey(key)
		require.NoError(t, err)
		assert.True(t, handled)
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
		assert.Zero(t, apply)
		assert.Zero(t, back)
	}
	assert.Contains(t, nativeMenuVisibleText(t, gui), gui.Tr.NativeBack)
	assert.Contains(t, nativeMenuVisibleText(t, gui), gui.Tr.NativeApply)
	nativeMenuScrollKey(t, gui, gocui.KeyHome)
	assert.Contains(t, nativeMenuVisibleText(t, gui), "REPOSITORY-WIDE")
	for _, key := range []gocui.KeyName{gocui.KeyEnter, gocui.KeyEsc} {
		handled, err := gui.interceptNativeKey(gocui.NewKeyName(key))
		require.NoError(t, err)
		assert.True(t, handled)
		assert.Zero(t, apply)
		open()
	}
	assert.Equal(t, 2, back)
	handled, err := gui.interceptNativeKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, 1, apply)
}

func TestNativeInitializeReadOnlyOutcomeLayoutStartsAtFacts(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 140, 42)
	prompt := gui.Tr.NativeOutcomeKeys + "\n" + gui.Tr.NativeSource + ": /source\n" + gui.Tr.NativeTarget + ": /data/store\n" +
		gui.Tr.NativeInitializeDataRoot + ": /data\n" + gui.Tr.NativeInitializeStoreRoot + ": /data/store\n" +
		gui.Tr.NativeInitializePublicationPhase + ": not_published\n" + gui.Tr.NativeInitializeDurability + ": unconfirmed\n" + strings.Repeat("retained warning\n", 80)
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: gui.Tr.NativeOutcome, Prompt: prompt, HideCancel: true, ScrollablePrompt: true,
		Items: []*types.MenuItem{{Label: gui.Tr.NativeBack, OnPress: func() error { return nil }}},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	assert.Zero(t, gui.Views.Menu.OriginY())
	for _, fact := range []string{"/source", "/data/store", "not_published", "unconfirmed"} {
		assert.Contains(t, nativeMenuVisibleText(t, gui), fact)
	}
	for _, key := range []gocui.Key{gocui.NewKeyStrMod("d", gocui.ModCtrl), gocui.NewKeyStrMod("u", gocui.ModCtrl), gocui.NewKeyRune('g'), gocui.NewKeyRune('g'), gocui.NewKeyRune('G')} {
		handled, err := gui.interceptNativeKey(key)
		require.NoError(t, err)
		assert.True(t, handled)
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
	}
	assert.Contains(t, nativeMenuVisibleText(t, gui), gui.Tr.NativeBack)
	handled, err := gui.interceptNativeKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.False(t, handled, "outcomes remain ordinary read-only menus, not approval prompts")
}
