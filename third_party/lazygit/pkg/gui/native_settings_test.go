package gui

import (
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeSettingsCurrentHeaderAndShortRowsRealLayout(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 80, 24)
	field := func(name, status, value string) string {
		return utils.ResolvePlaceholderString(gui.Tr.NativeSettingsField, map[string]string{"field": name, "status": status, "value": value})
	}
	placement := field(gui.Tr.NativeSettingsPlacementName, gui.Tr.NativeSettingsCurrent, gui.Tr.NativeSettingsSibling)
	label := field(gui.Tr.NativeSettingsLabelName, gui.Tr.NativeSettingsCurrent, `"saved name"`)
	draft := field(gui.Tr.NativeSettingsLabelName, gui.Tr.NativeSettingsUnsaved, gui.Tr.NativeSettingsNoLabel)
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: gui.Tr.NativeSettings, HideCancel: true,
		Prompt: placement + "\n" + label + "\n/source\n/checkout\n" + gui.Tr.NativeSettingsLimits,
		Items: []*types.MenuItem{
			{Label: gui.Tr.NativeBack},
			{Label: placement},
			{Label: draft},
			{Label: gui.Tr.NativeSettingsSave + ": labels"},
		},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	visible := nativeMenuVisibleText(t, gui)
	assert.Contains(t, visible, placement)
	assert.Contains(t, visible, label, "observed current label stays visible above explanatory text")
	assert.Contains(t, visible, draft, "concise row keeps the unsaved marker and value visible")
}

func TestNativeSettingsReviewUsesPhysicalApprovalAndStartsBack(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 80, 24)
	apply, back := 0, 0
	open := func() {
		t.Helper()
		require.NoError(t, gui.createMenu(types.CreateMenuOptions{
			Title: gui.Tr.NativeReview, ExplicitReview: true, HideCancel: true,
			OnCancel: func() error { back++; return nil },
			Prompt: gui.Tr.NativeSettingsDocument + ": labels\n" + gui.Tr.NativeSettingsDocumentPath + ": /state/labels.json\n" +
				strings.Repeat(gui.Tr.NativeSettingsLimits+"\n", 10),
			Items: []*types.MenuItem{{Label: gui.Tr.NativeBack, OnPress: func() error { back++; return nil }}, {Label: gui.Tr.NativeApply, OnPress: func() error { apply++; return nil }}},
		}))
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
		assert.Zero(t, gui.State.Contexts.Menu.GetSelectedLineIdx())
		assert.Nil(t, gui.Views.Menu.OnPaste, "review has no pasted approval handler")
	}
	for _, key := range []gocui.KeyName{gocui.KeyEnter, gocui.KeyEsc} {
		open()
		handled, err := gui.interceptNativeKey(gocui.NewKeyName(key))
		require.NoError(t, err)
		assert.True(t, handled)
		assert.Zero(t, apply)
	}
	assert.Equal(t, 2, back)
	open()
	handled, err := gui.interceptNativeKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, 1, apply)
	open()
	menu := gui.State.Contexts.Menu
	menu.SetSelection(1)
	require.NoError(t, menu.OnMenuPress(menu.GetSelected()))
	assert.Equal(t, 1, apply, "generic menu confirmation is not approval")
	require.NotNil(t, menu.GetOnDoubleClick())
	require.NoError(t, menu.GetOnDoubleClick()())
	assert.Equal(t, 2, apply, "double-clicking Apply uses the explicit approval control")
}
