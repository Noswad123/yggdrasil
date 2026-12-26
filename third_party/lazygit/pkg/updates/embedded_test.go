package updates

import (
	"testing"

	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
)

func TestEmbeddedUpdaterRejectsAllEffects(t *testing.T) {
	// No config/store/client is supplied: every public embedded path must stop
	// before reading state, contacting the network, or probing the executable.
	u := NewUpdater(&common.Common{Embedded: &worktreebackend.Services{}}, nil)
	assert.False(t, u.ChecksEnabled())
	assert.False(t, u.CanInstallInPlace())
	assert.Nil(t, u.CurrentVersion())
	assert.NoError(t, u.CheckForUpdateIfDue())
	_, err := u.CheckForUpdate()
	assert.Error(t, err)
	assert.Error(t, u.CheckCanInstall())
	assert.Error(t, u.Install(nil))
	u.CleanUpAfterUpdate()
	u.RemindTomorrow()
	u.SkipVersion(nil)
	assert.Equal(t, Status{}, u.RefreshStatus())
	assert.Equal(t, Status{}, u.Status())
	assert.Nil(t, u.DueReminder())
	assert.Nil(t, u.VersionToInstallInBackground())
	assert.False(t, u.IsUpdateInstalled())
	u.WaitForInstallToFinish()
}
