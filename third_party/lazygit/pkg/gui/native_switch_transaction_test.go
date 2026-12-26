package gui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	appTypes "github.com/jesseduffield/lazygit/pkg/app/types"
	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/commands/oscommands"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/env"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type transactionConfig struct {
	config.AppConfigurer
	reloadErr error
}

func (c *transactionConfig) ReloadUserConfigForRepo(files []*config.ConfigFile) error {
	if c.reloadErr != nil {
		return c.reloadErr
	}
	return c.AppConfigurer.ReloadUserConfigForRepo(files)
}

type transactionBackend struct{ target string }

func (*transactionBackend) List(context.Context, string) (worktreebackend.Inventory, error) {
	panic("native completion must not fall back to inventory loading")
}

func (b *transactionBackend) ResolveSwitch(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
	return worktreebackend.Checkout{Path: b.target, Available: true}, nil
}

// Only native resolution runs on a worker. Other UI work remains queued in the
// headless GUI, without starting its event loop or unattended refresh routines.
type transactionGUI struct {
	types.IGuiCommon
	completion chan func() error
}

func (g *transactionGUI) OnWorkerBackground(f func(gocui.Task) error) {
	go func() { _ = f(gocui.NewFakeTask()) }()
}

func (g *transactionGUI) OnUIThreadBackground(f func() error) { g.completion <- f }
func (g *transactionGUI) OnUIThread(func() error)             {}

func nativeTransactionFixture(t *testing.T) (*Gui, *transactionConfig, *transactionGUI, string, string) {
	t.Helper()
	root := t.TempDir()
	original, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Chdir(original)) })
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_COUNT"} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for _, repo := range []struct{ path, branch string }{{source, "source-branch"}, {target, "target-branch"}} {
		output, err := exec.Command("git", "init", "--initial-branch="+repo.branch, repo.path).CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	require.NoError(t, os.Chdir(source))
	cmn := common.NewDummyCommon()
	cmn.Embedded = &worktreebackend.Services{Worktrees: &transactionBackend{target: target}}
	cfg := &transactionConfig{AppConfigurer: config.NewDummyAppConfig()}
	gui, err := NewGui(cmn, cfg, &git_commands.GitVersion{Major: 2, Minor: 40}, nil, false, source, nil)
	require.NoError(t, err)
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 120, Height: 40})
	require.NoError(t, err)
	t.Cleanup(g.Close)
	gui.g = g
	g.SetManager(gocui.ManagerFunc(gui.layout))
	require.NoError(t, gui.createAllViews())
	driver := &transactionGUI{IGuiCommon: gui.c.IGuiCommon, completion: make(chan func() error, 8)}
	gui.c.IGuiCommon = driver
	require.NoError(t, gui.onNewRepo(appTypes.StartArgs{}, guiContext.NO_CONTEXT))
	t.Cleanup(gui.StopNativeSwitches)
	return gui, cfg, driver, source, target
}

func nativeTransactionCompletion(t *testing.T, gui *Gui, driver *transactionGUI, source, target string) func() error {
	t.Helper()
	row := &models.Worktree{Path: target, Selection: &worktreebackend.Selection{SourceDir: source, Checkout: worktreebackend.Checkout{Path: target, Available: true}}}
	require.NoError(t, gui.helpers.Worktree.Switch(row, guiContext.WORKTREES_CONTEXT_KEY))
	select {
	case completion := <-driver.completion:
		return completion
	case <-time.After(5 * time.Second):
		t.Fatal("native completion was not queued")
		return nil
	}
}

func TestNativeCompletionFailurePreservesSourceBinding(t *testing.T) {
	for _, failure := range []string{"target initialization", "config reload"} {
		t.Run(failure, func(t *testing.T) {
			gui, cfg, driver, source, target := nativeTransactionFixture(t)
			sourceGit, sourceState, sourceHelpers := gui.git, gui.State, gui.helpers
			sourceModel, sourceContext := gui.State.Model, gui.c.Context().CurrentStatic()
			generation := gui.repoGeneration.Load()
			breadcrumb := types.RepoLocation{Path: "original-breadcrumb"}
			gui.RepoPathStack.Push(breadcrumb)
			// Explicit source env must survive even though target discovery clears it.
			env.SetGitLocationEnvVars([]string{"GIT_DIR=" + filepath.Join(source, ".git"), "GIT_WORK_TREE=" + source})
			sourceEnv := env.GetGitLocationEnvVars()
			completion := nativeTransactionCompletion(t, gui, driver, source, target)
			refusal := errors.New("injected " + failure + " failure")
			if failure == "config reload" {
				cfg.reloadErr = refusal
			} else {
				runner := oscommands.NewFakeRunner(t)
				t.Cleanup(runner.CheckForMissingCalls)
				runner.ExpectGitArgs([]string{"rev-parse", "--git-dir"}, filepath.Join(target, ".git"), nil)
				runner.ExpectGitArgs([]string{"-C", target, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--show-superproject-working-tree"}, "", refusal)
				runner.ExpectGitArgs([]string{"-C", target, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir"}, "", refusal)
				gui.os.Cmd = oscommands.NewDummyCmdObjBuilder(runner)
			}
			require.ErrorContains(t, completion(), refusal.Error())
			cwd, err := os.Getwd()
			require.NoError(t, err)
			assert.Equal(t, source, cwd)
			assert.Equal(t, sourceEnv, env.GetGitLocationEnvVars())
			assert.Same(t, sourceGit, gui.git)
			assert.Same(t, sourceState, gui.State)
			assert.Same(t, sourceModel, gui.State.Model)
			assert.Same(t, sourceContext, gui.c.Context().CurrentStatic())
			assert.Same(t, sourceHelpers, gui.helpers)
			assert.Equal(t, generation, gui.repoGeneration.Load())
			assert.Equal(t, breadcrumb, gui.RepoPathStack.Pop())
			assert.True(t, gui.RepoPathStack.IsEmpty())
			_, published := gui.RepoStateMap[Repo(target)]
			assert.False(t, published, "failed target must not be published")
			// The source command builder remains usable, not just the restored cwd.
			branch, err := gui.git.Branch.CurrentBranchName()
			require.NoError(t, err)
			assert.Equal(t, "source-branch", branch)
		})
	}
}

func TestNativeCompletionSuccessRebindsBeforePublishingTarget(t *testing.T) {
	gui, _, driver, source, target := nativeTransactionFixture(t)
	sourceGit, sourceState := gui.git, gui.State
	generation := gui.repoGeneration.Load()
	breadcrumb := types.RepoLocation{Path: "original-breadcrumb"}
	gui.RepoPathStack.Push(breadcrumb)
	completion := nativeTransactionCompletion(t, gui, driver, source, target)
	assert.Same(t, sourceGit, gui.git)
	assert.Same(t, sourceState, gui.State)
	_, published := gui.RepoStateMap[Repo(target)]
	assert.False(t, published)
	require.NoError(t, completion())
	cwd, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, target, cwd)
	assert.NotSame(t, sourceGit, gui.git)
	assert.Equal(t, target, gui.git.RepoPaths.WorktreePath())
	assert.NotSame(t, sourceState, gui.State)
	assert.Same(t, sourceState, gui.RepoStateMap[Repo(source)])
	assert.Same(t, gui.State, gui.RepoStateMap[Repo(target)])
	assert.Equal(t, generation+1, gui.repoGeneration.Load())
	assert.Equal(t, gui.State.Contexts.Worktrees, gui.c.Context().CurrentStatic())
	assert.Equal(t, breadcrumb, gui.RepoPathStack.Pop())
	assert.True(t, gui.RepoPathStack.IsEmpty())
	branch, err := gui.git.Branch.CurrentBranchName()
	require.NoError(t, err)
	assert.Equal(t, "target-branch", branch)
}
