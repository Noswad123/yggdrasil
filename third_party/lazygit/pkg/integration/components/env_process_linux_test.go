//go:build linux

package components

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetachedEnvironment(t *testing.T) {
	base := t.TempDir()
	for _, key := range []string{"LAZYGIT_TEST_HOME", "TMPDIR", "GOTMPDIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"} {
		path := filepath.Join(base, key)
		require.NoError(t, os.Mkdir(path, 0o700))
		t.Setenv(key, path)
	}
	t.Setenv("GIT_DIR", "host-repository-must-not-leak")
	t.Setenv("GIT_ASKPASS", "host-credentials-must-not-leak")
	env, err := NewTestEnvironment(base)
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestDetachedEnvironmentChild$", "--", base)
	cmd.Env = append(env, "LAZYGIT_COMPONENT_ENV_CHILD=1")
	// Detach the session, but still wait for this direct child. This tests only
	// environment inheritance; outer supervision owns leaked descendants.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

func TestDetachedEnvironmentChild(t *testing.T) {
	if os.Getenv("LAZYGIT_COMPONENT_ENV_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	base := os.Args[len(os.Args)-1]
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(base, "LAZYGIT_TEST_HOME"), home)
	for _, key := range []string{"TMPDIR", "GOTMPDIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"} {
		assert.Equal(t, filepath.Join(base, key), os.Getenv(key))
	}
	assert.Equal(t, filepath.Join(base, "TMPDIR"), os.TempDir())
	temporary, err := os.MkdirTemp("", "env-child-")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.Remove(temporary)) })
	assert.Equal(t, filepath.Join(base, "TMPDIR"), filepath.Dir(temporary))
	assert.Empty(t, os.Getenv("GIT_DIR"))
	assert.Empty(t, os.Getenv("GIT_ASKPASS"))
	assert.Empty(t, os.Getenv("LAZYGIT_TEST_HOME"))
}
