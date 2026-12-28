package components

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunTestContainedPaths(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LAZYGIT_TEST_RESULTS_DIR", filepath.Join(base, "results"))
	t.Setenv("LAZYGIT_TEST_HOME", filepath.Join(base, "home"))
	root, err := utils.FindLazygitRootDirectory()
	require.NoError(t, err)
	overrides, err := integrationPathOverrides()
	require.NoError(t, err)
	const name = "misc/contained_case"
	assert.Equal(t, filepath.Join(root, "test", "_results", name), integrationTestPaths(root, name, nil).Root())
	paths := integrationTestPaths(root, name, overrides)
	expectedRoot := filepath.Join(base, "results", name)
	assert.Equal(t, expectedRoot, paths.Root())
	test := NewIntegrationTest(NewIntegrationTestArgs{
		Description: unitTestDescription,
		SetupRepo: func(shell *Shell) {
			assert.Equal(t, filepath.Join(expectedRoot, "actual", "repo"), shell.dir)
			assert.Contains(t, shell.env, "HOME="+filepath.Join(base, "home"))
			shell.CreateFile("fixture.txt", "owned fixture")
		},
		Run: func(*TestDriver, config.KeybindingConfig) {},
	})
	test.name = name
	version, err := getGitVersion()
	require.NoError(t, err)
	called := false
	err = runTest(test, RunTestArgs{
		TempDir: base,
		RunCmd: func(cmd *exec.Cmd) (int, error) {
			called = true
			assert.Equal(t, filepath.Join(expectedRoot, "actual", "repo"), cmd.Dir)
			assert.Contains(t, cmd.Args, "--use-config-dir="+filepath.Join(expectedRoot, "used_config"))
			assert.DirExists(t, filepath.Join(expectedRoot, "used_config"))
			assert.DirExists(t, filepath.Join(cmd.Dir, ".git"))
			content, err := os.ReadFile(filepath.Join(cmd.Dir, "fixture.txt"))
			require.NoError(t, err)
			assert.Equal(t, "owned fixture", string(content))
			assert.Contains(t, cmd.Env, "HOME="+filepath.Join(base, "home"))
			assert.Contains(t, cmd.Env, "GIT_CONFIG_GLOBAL="+globalGitConfigPath(root))
			assert.Equal(t, filepath.Join(base, "test_lazygit"), cmd.Path)
			return 0, nil
		},
	}, paths, root, version)
	require.NoError(t, err)
	assert.True(t, called)
}
