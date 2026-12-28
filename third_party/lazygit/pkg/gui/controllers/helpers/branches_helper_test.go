package helpers

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands"
	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/commands/oscommands"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type worktreeBranchGUI struct {
	types.IGuiCommon
	model *types.Model
}

func (g *worktreeBranchGUI) Model() *types.Model { return g.model }

type ordinaryBranchGUI struct {
	*worktreeBranchGUI
	git *commands.GitCommand
}

func (g *ordinaryBranchGUI) Git() *commands.GitCommand { return g.git }
func (g *ordinaryBranchGUI) WithWaitingStatus(_ string, f func(gocui.Task) error) error {
	return f(gocui.NewFakeTask())
}
func (g *ordinaryBranchGUI) LogAction(string)                       {}
func (g *ordinaryBranchGUI) LogCommand(string, bool)                {}
func (g *ordinaryBranchGUI) OnUIThread(func() error)                {}
func (g *ordinaryBranchGUI) RefreshFromWorker(types.RefreshOptions) {}

func TestAutoForwardBranchesHonorsEmbeddedPolicy(t *testing.T) {
	// No config or GUI: embedded policy must stop before either is consulted.
	c := &HelperCommon{Common: &common.Common{Embedded: &worktreebackend.Services{}}}
	helper := NewBranchesHelper(c, nil)
	assert.NotPanics(t, func() { helper.AutoForwardBranches(true) })
	assert.NotPanics(t, func() { helper.AutoForwardBranches(false) })
	// Standalone still honors the user's disabled setting.
	u := config.GetDefaultConfig()
	u.Git.AutoForwardBranches = "none"
	c.Common = common.NewDummyCommonWithUserConfig(u)
	assert.NotPanics(t, func() { helper.AutoForwardBranches(false) })
}

func TestOrdinaryBranchDeleteRemainsAvailable(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		t.Run(map[bool]string{false: "upstream", true: "embedded"}[embedded], func(t *testing.T) {
			userConfig := config.GetDefaultConfig()
			userConfig.Git.MainBranches = []string{}
			cmn := common.NewDummyCommonWithUserConfig(userConfig)
			if embedded {
				cmn.Embedded = &worktreebackend.Services{Worktrees: &branchInventoryBackend{inventory: worktreebackend.Inventory{
					SourceDir: "source", CommonDir: filepath.Join("source", ".git"),
				}}}
			}
			runner := oscommands.NewFakeRunner(t)
			runner.ExpectGitArgs([]string{"rev-list", "--max-count=1", "ordinary", "^HEAD", "--"}, "", nil)
			runner.ExpectGitArgs([]string{"branch", "-D", "ordinary"}, "", nil)
			cmd := oscommands.NewDummyCmdObjBuilder(runner)
			gitCommon := git_commands.NewGitCommon(cmn, nil, cmd, nil, nil, nil, nil)
			gui := &ordinaryBranchGUI{worktreeBranchGUI: &worktreeBranchGUI{model: &types.Model{
				Worktrees: []*models.Worktree{{Branch: "occupied"}}, WorktreesAvailable: true, MainBranches: git_commands.NewMainBranches(cmn, cmd),
			}}, git: &commands.GitCommand{Branch: git_commands.NewBranchCommands(gitCommon), RepoPaths: git_commands.MockRepoPaths("source")}}
			c := &HelperCommon{Common: cmn, IGuiCommon: gui}
			helper := NewBranchesHelper(c, NewWorktreeHelper(c, nil, nil, nil))
			assert.NoError(t, helper.ConfirmLocalDelete([]*models.Branch{{Name: "ordinary"}}))
			runner.CheckForMissingCalls()
		})
	}
}

func TestEmbeddedWorktreeBranchRemovalHasNoEffects(t *testing.T) {
	c := &HelperCommon{Common: &common.Common{Embedded: &worktreebackend.Services{}}, IGuiCommon: &worktreeBranchGUI{model: &types.Model{
		Worktrees: []*models.Worktree{{Path: "other", Branch: "occupied"}}, WorktreesAvailable: true,
	}}}
	helper := NewBranchesHelper(c, NewWorktreeHelper(c, nil, nil, nil))
	branch := &models.Branch{Name: "occupied"}
	for name, action := range map[string]func() error{
		"local delete occupied":             func() error { return helper.ConfirmLocalDelete([]*models.Branch{branch}) },
		"local and remote delete occupied":  func() error { return helper.ConfirmLocalAndRemoteDelete([]*models.Branch{branch}) },
		"mixed local delete":                func() error { return helper.ConfirmLocalDelete([]*models.Branch{{Name: "ordinary"}, branch}) },
		"mixed local and remote delete":     func() error { return helper.ConfirmLocalAndRemoteDelete([]*models.Branch{{Name: "ordinary"}, branch}) },
		"menu":                              func() error { return helper.RemoveWorktreeMenu(nil) },
		"remove and local delete":           func() error { return helper.RemoveWorktreeAndDeleteBranch(nil, nil) },
		"remove and both delete":            func() error { return helper.RemoveWorktreeAndDeleteBothBranches(nil, nil) },
		"branch prompt":                     func() error { return helper.promptWorktreeBranchDelete(nil, "", "", nil) },
		"prepare forwarding other checkout": func() error { _, err := helper.PrepareFastForward([]*models.Branch{branch}); return err },
		"forward other checkout": func() error {
			return helper.forwardBranches(nil, []*branchToForward{{branch: branch, worktree: &models.Worktree{Path: "other"}}})
		},
		"continuation": func() error { return helper.removeWorktreeAndDelete(nil, nil, nil) },
	} {
		t.Run(name, func(t *testing.T) { assert.ErrorIs(t, action(), worktreebackend.ErrMutationUnavailable) })
	}
}

type branchInventoryBackend struct {
	inventory  worktreebackend.Inventory
	err        error
	sources    []string
	beforeList func(int)
}

func (b *branchInventoryBackend) List(_ context.Context, source string) (worktreebackend.Inventory, error) {
	b.sources = append(b.sources, source)
	if b.beforeList != nil {
		b.beforeList(len(b.sources))
	}
	return b.inventory, b.err
}

func (*branchInventoryBackend) ResolveSwitch(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
	panic("branch actions must not resolve switches")
}

func TestEmbeddedInventoryFailureRefusesBranchActionsBeforePrompts(t *testing.T) {
	model := &types.Model{}
	rows := []*models.Worktree{{Path: "other", Branch: "occupied"}}
	model.SetWorktrees(rows, nil)
	require.True(t, model.WorktreesAvailable)
	refusal := errors.New("source inventory refused")
	model.SetWorktrees(nil, refusal)
	assert.Same(t, rows[0], model.Worktrees[0])
	assert.False(t, model.WorktreesAvailable)
	// Missing GUI methods panic if preflight reaches a prompt, Git or a task.
	c := &HelperCommon{Common: common.NewDummyCommon(), IGuiCommon: &worktreeBranchGUI{model: model}}
	c.Embedded = &worktreebackend.Services{}
	helper := NewBranchesHelper(c, NewWorktreeHelper(c, nil, nil, nil))
	branches := []*models.Branch{{Name: "ordinary", UpstreamBranch: "ordinary", UpstreamRemote: "origin"}}
	assert.ErrorIs(t, helper.ConfirmLocalDelete(branches), refusal)
	assert.ErrorIs(t, helper.ConfirmLocalAndRemoteDelete(branches), refusal)
	_, err := helper.PrepareFastForward(branches)
	assert.ErrorIs(t, err, refusal)
	model.SetWorktrees(rows, nil)
	assert.True(t, model.WorktreesAvailable)
	assert.NoError(t, helper.branchOccupancyGuard(branches))
}

func TestEmbeddedCompoundDeleteRevalidatesBeforeAnyEffect(t *testing.T) {
	for _, state := range []string{"refused", "occupied", "current", "missing backend"} {
		t.Run(state, func(t *testing.T) {
			backend := &branchInventoryBackend{inventory: worktreebackend.Inventory{
				SourceDir: "pinned-source", CommonDir: filepath.Join("pinned-source", ".git"),
			}}
			cmn := common.NewDummyCommon()
			cmn.Embedded = &worktreebackend.Services{Worktrees: backend}
			model := &types.Model{}
			model.SetWorktrees([]*models.Worktree{{Branch: "previous"}}, nil)
			c := &HelperCommon{Common: cmn, IGuiCommon: &worktreeBranchGUI{model: model}}
			helper := NewBranchesHelper(c, nil)
			branches := []*models.Branch{{Name: "ordinary", UpstreamRemote: "origin", UpstreamBranch: "ordinary"}}
			require.NoError(t, helper.branchOccupancyGuard(branches))
			refusal := errors.New("new inventory refused")
			switch state {
			case "refused":
				backend.err = refusal
			case "occupied", "current":
				backend.inventory.Checkouts = []worktreebackend.Checkout{{Path: state, Branch: "refs/heads/ordinary"}}
				if state == "current" {
					backend.inventory.Checkouts[0].Path = "pinned-source"
				}
			case "missing backend":
				cmn.Embedded.Worktrees = nil
			}
			// No effect-capable Git commands, and no worker UI model access.
			c.IGuiCommon = nil
			git := &commands.GitCommand{RepoPaths: git_commands.MockRepoPaths("pinned-source")}
			err := helper.doDeleteLocalAndRemoteBranches(git, gocui.NewFakeTask(), branches)
			require.Error(t, err)
			if state == "refused" {
				assert.ErrorIs(t, err, refusal)
			}
			if state == "occupied" || state == "current" {
				assert.ErrorIs(t, err, worktreebackend.ErrMutationUnavailable)
			}
			if state != "missing backend" {
				assert.Equal(t, []string{"pinned-source"}, backend.sources)
			}
		})
	}
}

func TestEmbeddedOrdinaryCompoundDeleteWithFreshInventory(t *testing.T) {
	backend := &branchInventoryBackend{inventory: worktreebackend.Inventory{
		SourceDir: "pinned-source", CommonDir: filepath.Join("pinned-source", ".git"),
		Checkouts: []worktreebackend.Checkout{{Branch: "refs/heads/occupied"}},
	}}
	cmn := common.NewDummyCommon()
	cmn.Embedded = &worktreebackend.Services{Worktrees: backend}
	runner := oscommands.NewFakeRunner(t)
	runner.ExpectGitArgs([]string{"push", "origin", "--delete", "refs/heads/ordinary"}, "", nil)
	runner.ExpectGitArgs([]string{"branch", "-D", "ordinary"}, "", nil)
	cmd := oscommands.NewDummyCmdObjBuilder(runner)
	gitCommon := git_commands.NewGitCommon(cmn, nil, cmd, nil, nil, nil, nil)
	git := &commands.GitCommand{
		RepoPaths: git_commands.MockRepoPaths("pinned-source"),
		Branch:    git_commands.NewBranchCommands(gitCommon), Remote: git_commands.NewRemoteCommands(gitCommon),
	}
	gui := &ordinaryBranchGUI{worktreeBranchGUI: &worktreeBranchGUI{model: &types.Model{WorktreesAvailable: true}}, git: git}
	helper := NewBranchesHelper(&HelperCommon{Common: cmn, IGuiCommon: gui}, nil)
	require.NoError(t, helper.doDeleteLocalAndRemoteBranches(git, gocui.NewFakeTask(), []*models.Branch{{Name: "ordinary", UpstreamRemote: "origin", UpstreamBranch: "ordinary"}}))
	assert.Equal(t, []string{"pinned-source", "pinned-source"}, backend.sources)
	runner.CheckForMissingCalls()
}

type forwardBranchState struct{ types.IStateAccessor }

func (*forwardBranchState) GetItemOperation(types.HasUrn) types.ItemOperation {
	return types.ItemOperationNone
}

type forwardBranchGUI struct {
	*ordinaryBranchGUI
	worker bool
}

func (g *forwardBranchGUI) Model() *types.Model {
	if g.worker {
		panic("forward worker must not read the UI model")
	}
	return g.model
}

func (g *forwardBranchGUI) State() types.IStateAccessor {
	if g.worker {
		panic("forward worker must not read UI state")
	}
	return &forwardBranchState{}
}

func newEmbeddedForwardTest(t *testing.T) (*BranchesHelper, *forwardBranchGUI, *branchInventoryBackend, *oscommands.FakeCmdObjRunner, *models.Branch) {
	t.Helper()
	cmn := common.NewDummyCommon()
	cmn.Fs = afero.NewMemMapFs()
	backend := &branchInventoryBackend{inventory: worktreebackend.Inventory{
		SourceDir: "source", CommonDir: filepath.Join("source", ".git"),
		Checkouts: []worktreebackend.Checkout{{Path: "source", Branch: "refs/heads/main", Available: true}},
	}}
	cmn.Embedded = &worktreebackend.Services{Worktrees: backend}
	runner := oscommands.NewFakeRunner(t)
	t.Cleanup(runner.CheckForMissingCalls)
	cmd := oscommands.NewDummyCmdObjBuilder(runner)
	gitCommon := git_commands.NewGitCommon(cmn, nil, cmd, nil, git_commands.MockRepoPaths("source"), nil, nil)
	git := &commands.GitCommand{
		RepoPaths: git_commands.MockRepoPaths("source"), Branch: git_commands.NewBranchCommands(gitCommon),
		Sync: git_commands.NewSyncCommands(gitCommon), Loaders: commands.Loaders{Worktrees: git_commands.NewWorktreeLoader(gitCommon)},
	}
	model := &types.Model{}
	model.SetWorktrees([]*models.Worktree{{Path: "source", Branch: "main", IsCurrent: true}}, nil)
	gui := &forwardBranchGUI{ordinaryBranchGUI: &ordinaryBranchGUI{worktreeBranchGUI: &worktreeBranchGUI{model: model}, git: git}}
	c := &HelperCommon{Common: cmn, IGuiCommon: gui}
	helper := NewBranchesHelper(c, NewWorktreeHelper(c, nil, nil, nil))
	return helper, gui, backend, runner, &models.Branch{
		Name: "main", Head: true, UpstreamRemote: "origin", UpstreamBranch: "main", BehindForPull: "2", AheadForPull: "0",
	}
}

func TestEmbeddedPrepareFastForwardCurrentCheckoutWorkerSuccess(t *testing.T) {
	helper, gui, backend, runner, branch := newEmbeddedForwardTest(t)
	for range 2 {
		runner.ExpectGitArgs([]string{"-C", "source", "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, filepath.Join("source", ".git"), nil)
	}
	runner.ExpectGitArgs([]string{"fetch", "--no-write-fetch-head", "origin", "+refs/heads/main:refs/remotes/origin/main"}, "", nil)
	runner.ExpectGitArgs([]string{"merge-base", "--is-ancestor", "refs/heads/main", "refs/remotes/origin/main"}, "", nil)
	runner.ExpectGitArgs([]string{"merge", "--ff-only", "refs/remotes/origin/main"}, "", nil)
	worker, err := helper.PrepareFastForward([]*models.Branch{branch})
	require.NoError(t, err)
	gui.worker = true
	done := make(chan error, 1)
	go func() { done <- worker(gocui.NewFakeTask()) }()
	require.NoError(t, <-done)
	assert.Equal(t, []string{"source", "source"}, backend.sources)
}

func TestEmbeddedPrepareFastForwardWorkerRefusesUnsafeInventory(t *testing.T) {
	for _, stage := range []string{"before fetch", "after fetch"} {
		for _, state := range []string{"unavailable", "other checkout", "source changed", "checkout changed", "rebase", "bisect"} {
			t.Run(stage+"/"+state, func(t *testing.T) {
				helper, gui, backend, runner, branch := newEmbeddedForwardTest(t)
				worker, err := helper.PrepareFastForward([]*models.Branch{branch})
				require.NoError(t, err)
				load := 1
				if stage == "after fetch" {
					load = 2
					runner.ExpectGitArgs([]string{"-C", "source", "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, filepath.Join("source", ".git"), nil)
					runner.ExpectGitArgs([]string{"fetch", "--no-write-fetch-head", "origin", "+refs/heads/main:refs/remotes/origin/main"}, "", nil)
				}
				refusal := errors.New("inventory refused")
				backend.beforeList = func(call int) {
					if call != load {
						return
					}
					switch state {
					case "unavailable":
						backend.err = refusal
					case "other checkout":
						backend.inventory.Checkouts[0].Path = "other"
					case "source changed":
						backend.inventory.SourceDir = "other-source"
					case "checkout changed":
						backend.inventory.Checkouts[0].Branch = "refs/heads/another"
					case "rebase", "bisect":
						backend.inventory.Checkouts[0].Branch = ""
						backend.inventory.Checkouts[0].Detached = true
						path, content := filepath.Join("source", ".git", "BISECT_START"), "main"
						if state == "rebase" {
							path, content = filepath.Join("source", ".git", "rebase-merge", "head-name"), "refs/heads/main"
						}
						assert.NoError(t, helper.c.Fs.MkdirAll(filepath.Dir(path), 0o700))
						assert.NoError(t, afero.WriteFile(helper.c.Fs, path, []byte(content), 0o600))
					}
				}
				if state != "unavailable" {
					path := "source"
					if state == "other checkout" {
						path = "other"
					}
					runner.ExpectGitArgs([]string{"-C", path, "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, filepath.Join(path, ".git"), nil)
				}
				gui.worker = true
				done := make(chan error, 1)
				go func() { done <- worker(gocui.NewFakeTask()) }()
				err = <-done
				require.Error(t, err)
				if state == "unavailable" {
					assert.ErrorIs(t, err, refusal)
				}
				assert.Len(t, backend.sources, load)
				for _, source := range backend.sources {
					assert.Equal(t, "source", source)
				}
			})
		}
	}
}

func TestEmbeddedCurrentCheckoutDeletionStillRefused(t *testing.T) {
	helper, gui, backend, _, branch := newEmbeddedForwardTest(t)
	gui.worker = true
	assert.ErrorIs(t, helper.doDeleteLocalBranches(gui.git, []*models.Branch{branch}), worktreebackend.ErrMutationUnavailable)
	assert.ErrorIs(t, helper.doDeleteLocalAndRemoteBranches(gui.git, gocui.NewFakeTask(), []*models.Branch{branch}), worktreebackend.ErrMutationUnavailable)
	assert.Equal(t, []string{"source", "source"}, backend.sources)
}

func TestEmbeddedBranchDeletionRefusesReplacedSourceIdentity(t *testing.T) {
	for _, changed := range []string{"common directory", "source directory", "missing common directory"} {
		t.Run(changed, func(t *testing.T) {
			helper, gui, backend, _, branch := newEmbeddedForwardTest(t)
			branch.Name, branch.Head = "unoccupied", false
			require.NoError(t, helper.branchOccupancyGuard([]*models.Branch{branch}))
			switch changed {
			case "common directory":
				backend.inventory.CommonDir = filepath.Join("replacement", ".git")
			case "source directory":
				backend.inventory.SourceDir = "replacement"
			case "missing common directory":
				backend.inventory.CommonDir = ""
			}
			gui.worker = true
			// No Git commands are expected, especially no remote-first deletion.
			assert.EqualError(t, helper.doDeleteLocalBranches(gui.git, []*models.Branch{branch}), helper.c.Tr.WorktreeSwitchSourceChanged)
			assert.EqualError(t, helper.doDeleteLocalAndRemoteBranches(gui.git, gocui.NewFakeTask(), []*models.Branch{branch}), helper.c.Tr.WorktreeSwitchSourceChanged)
			assert.Equal(t, []string{"source", "source"}, backend.sources)
		})
	}
}

func TestEmbeddedPrepareFastForwardUnoccupiedBranchRefusesReplacedCommonDirectory(t *testing.T) {
	for _, stage := range []string{"before fetch", "after fetch"} {
		t.Run(stage, func(t *testing.T) {
			helper, gui, backend, runner, branch := newEmbeddedForwardTest(t)
			branch.Name, branch.UpstreamBranch, branch.Head = "unoccupied", "unoccupied", false
			worker, err := helper.PrepareFastForward([]*models.Branch{branch})
			require.NoError(t, err)
			load := 1
			if stage == "after fetch" {
				load = 2
				runner.ExpectGitArgs([]string{"fetch", "--no-write-fetch-head", "origin", "+refs/heads/unoccupied:refs/remotes/origin/unoccupied"}, "", nil)
			}
			for range load {
				runner.ExpectGitArgs([]string{"-C", "source", "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, filepath.Join("source", ".git"), nil)
			}
			backend.beforeList = func(call int) {
				if call == load {
					backend.inventory.CommonDir = filepath.Join("replacement", ".git")
				}
			}
			gui.worker = true
			done := make(chan error, 1)
			go func() { done <- worker(gocui.NewFakeTask()) }()
			assert.EqualError(t, <-done, helper.c.Tr.WorktreeSwitchSourceChanged)
			assert.Equal(t, "source", backend.inventory.SourceDir)
			assert.Len(t, backend.sources, load)
			// No ancestry planning or ref-update commands may follow the refusal.
		})
	}
}
