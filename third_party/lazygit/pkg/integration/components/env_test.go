package components

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func clearIntegrationPaths(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"LAZYGIT_TEST_RESULTS_DIR", "LAZYGIT_TEST_HOME", "TMPDIR", "GOTMPDIR",
		"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR",
	} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
}

func TestTestEnvironmentDefaults(t *testing.T) {
	clearIntegrationPaths(t)
	t.Setenv("HOME", "ignored-host-home")
	t.Setenv("GIT_CONFIG_GLOBAL", "ignored-host-config")
	t.Setenv("GIT_DIR", "ignored-host-repo")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_ASKPASS", "ignored-host-credentials")
	t.Setenv("PATH", "test-path")
	t.Setenv("TERM", "test-term")
	root := filepath.Join(string(filepath.Separator), "source")
	env, err := NewTestEnvironment(root)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"PATH=test-path", "TERM=test-term", "HOME=" + testPath(root),
		"GIT_CONFIG_GLOBAL=" + globalGitConfigPath(root), "GH_TELEMETRY=disabled",
	}, env)
}

func TestTestEnvironmentAbsolutePaths(t *testing.T) {
	base := t.TempDir()
	clearIntegrationPaths(t)
	keys := []string{"TMPDIR", "GOTMPDIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"}
	for _, key := range append(keys, "LAZYGIT_TEST_RESULTS_DIR", "LAZYGIT_TEST_HOME") {
		t.Setenv(key, filepath.Join(base, key))
	}
	root, err := utils.FindLazygitRootDirectory()
	require.NoError(t, err)
	env, err := NewTestEnvironment(root)
	require.NoError(t, err)
	for _, key := range keys {
		assert.Contains(t, env, key+"="+filepath.Join(base, key))
	}
	assert.Contains(t, env, "HOME="+filepath.Join(base, "LAZYGIT_TEST_HOME"))
	assert.Contains(t, env, "GIT_CONFIG_GLOBAL="+globalGitConfigPath(root))
	for _, entry := range env {
		assert.False(t, strings.HasPrefix(entry, "LAZYGIT_TEST_"))
	}

	// Check the actual app command, not just the environment builder.
	paths := NewPaths(filepath.Join(base, "case"))
	require.NoError(t, os.MkdirAll(paths.Actual(), 0o700))
	test := NewIntegrationTest(NewIntegrationTestArgs{
		Description: unitTestDescription,
		SetupRepo: func(shell *Shell) {
			for _, entry := range env {
				assert.Contains(t, shell.env, entry)
			}
		},
		Run: func(*TestDriver, config.KeybindingConfig) {},
	})
	cmd, err := getLazygitCommand(test, RunTestArgs{TempDir: base}, paths, root, base)
	require.NoError(t, err)
	for _, entry := range env {
		assert.Contains(t, cmd.Env, entry)
	}
	require.NoError(t, os.MkdirAll(paths.ActualRepo(), 0o700))
	_, err = createFixture(test, paths, root)
	require.NoError(t, err)

	overrides, err := integrationPathOverrides()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(base, "LAZYGIT_TEST_RESULTS_DIR"), overrides["LAZYGIT_TEST_RESULTS_DIR"])
}

func TestIntegrationPathsFailClosed(t *testing.T) {
	clearIntegrationPaths(t)
	for _, key := range []string{
		"LAZYGIT_TEST_RESULTS_DIR", "LAZYGIT_TEST_HOME", "TMPDIR", "GOTMPDIR",
		"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR",
	} {
		for _, value := range []string{"relative/path", ""} {
			t.Run(key+"/"+value, func(t *testing.T) {
				t.Setenv(key, value)
				env, err := NewTestEnvironment("unused")
				assert.ErrorContains(t, err, key+" must be an absolute path")
				assert.Nil(t, env)
				// No callbacks, build, chdir, or fallback directories may be reached.
				assert.ErrorContains(t, RunTests(RunTestArgs{}), key+" must be an absolute path")
				cmd, err := getLazygitCommand(nil, RunTestArgs{}, Paths{}, "unused", "unused")
				assert.ErrorContains(t, err, key+" must be an absolute path")
				assert.Nil(t, cmd)
				workingDir, err := createFixture(nil, Paths{}, "unused")
				assert.ErrorContains(t, err, key+" must be an absolute path")
				assert.Empty(t, workingDir)
			})
		}
	}
}
