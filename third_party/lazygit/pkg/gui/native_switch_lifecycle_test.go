package gui

import (
	"testing"

	appTypes "github.com/jesseduffield/lazygit/pkg/app/types"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/gui/controllers/helpers"
	"github.com/jesseduffield/lazygit/pkg/i18n"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
)

func TestGuiRunFailureStopsNativeSwitches(t *testing.T) {
	c := &helpers.HelperCommon{Common: &common.Common{
		Embedded: &worktreebackend.Services{}, Tr: i18n.EnglishTranslationSet(),
	}}
	helper := helpers.NewWorktreeHelper(c, nil, nil, nil)
	gui := &Gui{c: c, helpers: &helpers.Helpers{Worktree: helper}}
	// An invalid socket path fails before terminal initialization on all OSes.
	assert.Error(t, gui.Run(appTypes.StartArgs{ListenPath: "\x00"}))
	// A retired helper must stop before consulting its absent UI dependencies.
	assert.NoError(t, helper.Switch(&models.Worktree{}, ""))
	gui.StopNativeSwitches()
	assert.NoError(t, helper.Switch(&models.Worktree{}, ""))
}

func TestGuiStopNativeSwitchesBeforeHelperInitialization(t *testing.T) {
	gui := &Gui{}
	assert.NotPanics(t, gui.StopNativeSwitches)
	gui.helpers = &helpers.Helpers{}
	assert.NotPanics(t, gui.StopNativeSwitches)
}
