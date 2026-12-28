package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedConfigIsolationAndReloadPolicy(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "legacy")
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	legacyFile := filepath.Join(legacy, ConfigFilename)
	legacyContent := []byte("this is not valid config: [")
	require.NoError(t, os.WriteFile(legacyFile, legacyContent, 0o600))
	for _, key := range []string{"CONFIG_DIR", "LG_CONFIG_FILE", "LG_BASE_CONFIG_FILE", "LG_OVERRIDE_CONFIG_FILE", "LAZYGIT_LOG_PATH"} {
		t.Setenv(key, legacyFile)
	}
	t.Setenv("CONFIG_DIR", legacy)
	configDir, stateDir, tempDir := filepath.Join(root, "config"), filepath.Join(root, "state"), filepath.Join(root, "temp")
	c, err := NewEmbeddedConfig(configDir, stateDir, tempDir, "host-version")
	require.NoError(t, err)
	assert.Equal(t, "ygg", c.GetName())
	assert.Equal(t, "host-version", c.GetVersion())
	assert.Equal(t, filepath.Join(stateDir, stateFileName), c.appStatePath)
	assert.Equal(t, filepath.Join(stateDir, githubPullRequestsCacheFileName), c.githubPullRequestCache.path)
	checkPolicy := func() {
		u := c.GetUserConfig()
		assert.False(t, u.Git.AutoFetch)
		assert.Equal(t, "none", u.Git.AutoForwardBranches)
		assert.False(t, u.Git.AutoStageResolvedConflicts)
		assert.Equal(t, "never", u.Update.Method)
		assert.Zero(t, u.Update.Days)
		assert.True(t, u.DisableStartupPopups)
		assert.False(t, u.Gui.ShowRandomTip)
		assert.True(t, u.Git.AutoRefresh)
	}
	checkPolicy()
	policyOverride := []byte("git:\n  autoFetch: true\n  autoForwardBranches: allBranches\n  autoStageResolvedConflicts: true\nupdate:\n  method: background\n  days: 1\n")
	require.NoError(t, os.WriteFile(filepath.Join(configDir, ConfigFilename), policyOverride, 0o600))
	changedTime := c.userConfigFiles[0].modDate.Add(time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(configDir, ConfigFilename), changedTime, changedTime))
	err, changed := c.ReloadChangedUserConfigFiles()
	require.NoError(t, err)
	assert.True(t, changed)
	checkPolicy()
	// Repo/ancestor files must not even be opened; an invalid file is harmless.
	require.NoError(t, c.ReloadUserConfigForRepo([]*ConfigFile{{Path: legacyFile, Policy: ConfigFilePolicyErrorIfMissing}}))
	checkPolicy()
	assert.Equal(t, []string{filepath.Join(configDir, ConfigFilename)}, c.GetUserConfigPaths())
	require.NoError(t, c.UpdateAppState(func(state *AppState) { state.RecentRepos = []string{"host-repo"} }))
	require.NoError(t, c.SaveCachedGithubPullRequests("host-repo", []CachedPullRequest{{Number: 42}}))
	content, err := os.ReadFile(legacyFile)
	require.NoError(t, err)
	assert.Equal(t, legacyContent, content)
	entries, err := os.ReadDir(legacy)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestEmbeddedConfigRejectsRelativePathsBeforeWrites(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "must-not-exist")
	_, err := NewEmbeddedConfig(newDir, "relative", newDir, "test")
	require.Error(t, err)
	_, err = os.Stat(newDir)
	assert.True(t, os.IsNotExist(err))
}

func TestStandaloneConfigDefaultsRemainUnchanged(t *testing.T) {
	u := GetDefaultConfig()
	assert.True(t, u.Git.AutoFetch)
	assert.True(t, u.Git.AutoStageResolvedConflicts)
	assert.Equal(t, "onlyMainBranches", u.Git.AutoForwardBranches)
}
