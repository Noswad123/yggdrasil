package controllers

import (
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/gui/controllers/helpers"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/i18n"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
)

type nativeWorktreeHelpers struct{ helpers *helpers.Helpers }

func (h nativeWorktreeHelpers) Helpers() *helpers.Helpers { return h.helpers }

func TestWorktreesDetailsDoesNotAddAnotherBrowserAction(t *testing.T) {
	for _, services := range []*worktreebackend.Services{nil, {}} {
		c := &helpers.HelperCommon{Common: &common.Common{Tr: i18n.EnglishTranslationSet(), Embedded: services}}
		helper := helpers.NewWorktreeHelper(c, nil, nil, nil)
		controller := &WorktreesController{
			c:                   &ControllerCommon{HelperCommon: c, IGetHelpers: nativeWorktreeHelpers{helpers: &helpers.Helpers{Worktree: helper}}},
			ListControllerTrait: &ListControllerTrait[*models.Worktree]{},
		}
		cfg := config.GetDefaultConfig().Keybinding
		assert.Equal(t, config.Keybinding{"a"}, cfg.Worktrees.Attach)
		assert.Equal(t, config.Keybinding{"t"}, cfg.Worktrees.Track)
		assert.Equal(t, config.Keybinding{"i"}, cfg.Worktrees.Initialize)
		assert.Equal(t, config.Keybinding{"I"}, cfg.Worktrees.Inspect)
		assert.Equal(t, config.Keybinding{"S"}, cfg.Worktrees.Settings)
		cfg.Worktrees.Attach = config.Keybinding{"z"}
		cfg.Worktrees.Track = config.Keybinding{"<pgdown>"}
		cfg.Worktrees.Initialize = config.Keybinding{"<c-d>"}
		cfg.Worktrees.Settings = config.Keybinding{"<c-s>"}
		cfg.Worktrees.Inspect = config.Keybinding{"<c-i>"}
		bindings := controller.GetKeybindings(types.KeybindingsOpts{Config: cfg, GetKeys: config.GetValidatedKeyBindingKeys})
		want := 5
		if services != nil {
			want = 10
			assert.Equal(t, config.GetValidatedKeyBindingKeys(cfg.Worktrees.Settings), bindings[5].Keys)
			assert.Equal(t, c.Tr.NativeSettings, bindings[5].Description)
			assert.NotNil(t, bindings[5].GetDisabledReason(), "missing embedded lifecycle blocks Settings")
			assert.Equal(t, config.GetValidatedKeyBindingKeys(cfg.Worktrees.Attach), bindings[6].Keys)
			assert.Equal(t, config.GetValidatedKeyBindingKeys(cfg.Worktrees.Track), bindings[7].Keys)
			assert.Equal(t, c.Tr.NativeTrackLimits, bindings[7].Tooltip)
			assert.Equal(t, config.GetValidatedKeyBindingKeys(cfg.Worktrees.Initialize), bindings[8].Keys)
			assert.Equal(t, c.Tr.NativeInitializeLimits, bindings[8].Tooltip)
			assert.Equal(t, config.GetValidatedKeyBindingKeys(cfg.Worktrees.Inspect), bindings[9].Keys)
			assert.Equal(t, c.Tr.NativeInspectTitle, bindings[9].Description)
			assert.NotNil(t, bindings[9].GetDisabledReason())
			assert.Error(t, bindings[9].Handler(), "inspection does not require a selected item")
		}
		assert.Len(t, bindings, want, "only embedded settings/attach/track/initialize/known-operation inspection add actions; no browser")
		for _, binding := range bindings {
			assert.NotEqual(t, config.GetValidatedKeyBindingKeys(cfg.Universal.ShowCommitMessage), binding.Keys)
		}
	}
}
