package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingEmbeddedBackend struct {
	err error
}

func (b failingEmbeddedBackend) List(context.Context, string) (worktreebackend.Inventory, error) {
	return worktreebackend.Inventory{}, b.err
}

func (b failingEmbeddedBackend) ResolveSwitch(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
	return worktreebackend.Checkout{}, b.err
}

func TestRunEmbeddedRejectsSourceBeforeConfigWrites(t *testing.T) {
	root := t.TempDir()
	opts := EmbeddedOptions{
		SourceDir: root, ConfigDir: filepath.Join(root, "config"),
		StateDir: filepath.Join(root, "state"), TempDir: filepath.Join(root, "temp"),
	}
	assert.Error(t, RunEmbedded(opts))
	for _, dir := range []string{opts.ConfigDir, opts.StateDir, opts.TempDir} {
		_, err := os.Stat(dir)
		assert.True(t, os.IsNotExist(err))
	}
	opts.SourceDir = "relative"
	assert.ErrorContains(t, RunEmbedded(opts), "absolute")
}

func TestRunEmbeddedBackendFailureRestoresProcessBeforeWrites(t *testing.T) {
	root := t.TempDir()
	// Unit tests must not inherit a rebase's repository location.
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	cmd := exec.Command("git", "-c", "init.templateDir=", "init", root)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	t.Setenv("GIT_DIR", "unrelated-repo")
	t.Setenv("GIT_WORK_TREE", "unrelated-tree")
	t.Setenv("GIT_COMMON_DIR", "unrelated-common")
	t.Setenv("GIT_INDEX_FILE", "unrelated-index")
	want := errors.New("host inventory unavailable")
	opts := EmbeddedOptions{
		SourceDir: root, ConfigDir: filepath.Join(root, "config"),
		StateDir: filepath.Join(root, "state"), TempDir: filepath.Join(root, "temp"),
		Worktrees: failingEmbeddedBackend{err: want},
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	assert.ErrorIs(t, RunEmbedded(opts), want)
	after, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, cwd, after)
	assert.Equal(t, "unrelated-repo", os.Getenv("GIT_DIR"))
	assert.Equal(t, "unrelated-tree", os.Getenv("GIT_WORK_TREE"))
	assert.Equal(t, "unrelated-common", os.Getenv("GIT_COMMON_DIR"))
	assert.Equal(t, "unrelated-index", os.Getenv("GIT_INDEX_FILE"))
	for _, dir := range []string{opts.ConfigDir, opts.StateDir, opts.TempDir} {
		_, err := os.Stat(dir)
		assert.True(t, os.IsNotExist(err))
	}
}

func TestEmbeddedSetupRepoNeverOffersInitOrRecentFallback(t *testing.T) {
	app := &App{Common: &common.Common{Embedded: &worktreebackend.Services{}}}
	showRecent, err := app.setupRepo(nil, "")
	assert.Error(t, err)
	assert.False(t, showRecent)
}
