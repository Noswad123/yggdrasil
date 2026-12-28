package helpers

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands"
	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/i18n"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/petermattis/goid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedWorktreeHelperMutationsHaveNoEffects(t *testing.T) {
	helper := NewWorktreeHelper(&HelperCommon{Common: &common.Common{Embedded: &worktreebackend.Services{}}}, nil, nil, nil)
	// No GUI, Git, refs or suggestion doubles: a prompt, task, callback or
	// command before the policy guard would dereference a nil dependency.
	for name, action := range map[string]func() error{
		"picker":        helper.NewWorktree,
		"picker value":  func() error { return helper.newWorktreeForPickerValue("branch") },
		"branch":        func() error { return helper.NewWorktreeMenuForBranch(nil) },
		"remote branch": func() error { return helper.NewWorktreeMenuForRemoteBranch(nil) },
		"commit":        func() error { return helper.NewWorktreeMenuForCommit(nil) },
		"tag":           func() error { return helper.NewWorktreeMenuForTag(nil) },
		"stash":         func() error { return helper.NewWorktreeMenuForStash(nil) },
		"remove": func() error {
			return helper.Remove(nil, func(gocui.Task) error { t.Fatal("continuation ran"); return nil })
		},
		"force remove": func() error { return helper.remove(nil, true, nil) },
		"detach": func() error {
			return helper.Detach(nil, func(gocui.Task) error { t.Fatal("continuation ran"); return nil })
		},
		"create":                 func() error { return helper.createWorktree(git_commands.NewWorktreeOpts{}, "") },
		"name prompt":            func() error { return helper.promptForName("", "", nil) },
		"location prompt":        func() error { return helper.promptForWorktreeLocation("", "", nil) },
		"branch creation prompt": func() error { return helper.startNewBranchWorktree("", "", nil) },
	} {
		t.Run(name, func(t *testing.T) { assert.ErrorIs(t, action(), worktreebackend.ErrMutationUnavailable) })
	}
}

func TestCloneWorktreeSelection(t *testing.T) {
	id := "registered"
	selection := &worktreebackend.Selection{SourceDir: "linked", RepoID: "repo", CommonDir: "common", Checkout: worktreebackend.Checkout{Reference: "physical", ID: &id}}
	cloned := cloneWorktreeSelection(selection)
	id = "changed"
	selection.SourceDir = "changed"
	assert.Equal(t, "linked", cloned.SourceDir)
	assert.Equal(t, "physical", cloned.Checkout.Reference)
	assert.Equal(t, "registered", *cloned.Checkout.ID)
}

type nativeSwitchBackend struct {
	resolve func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error)
}

func (b *nativeSwitchBackend) List(context.Context, string) (worktreebackend.Inventory, error) {
	panic("switch must not reload inventory")
}

func (b *nativeSwitchBackend) ResolveSwitch(ctx context.Context, selection worktreebackend.Selection) (worktreebackend.Checkout, error) {
	return b.resolve(ctx, selection)
}

type nativeSwitchState struct {
	types.IStateAccessor
	generation int
	repo       types.IRepoStateAccessor
}

func (s *nativeSwitchState) GetRepoGeneration() int                 { return s.generation }
func (s *nativeSwitchState) GetRepoState() types.IRepoStateAccessor { return s.repo }

type (
	nativeRepoState     struct{ types.IRepoStateAccessor }
	nativeSwitchContext struct {
		types.IContextMgr
		current types.Context
	}
)

func (s *nativeSwitchContext) Current() types.Context       { return s.current }
func (s *nativeSwitchContext) CurrentStatic() types.Context { return s.current }

type nativeSwitchListContext struct {
	types.IListContext
	selected string
}

func (s *nativeSwitchListContext) GetSelectedItemId() string { return s.selected }

type nativeSwitchGUI struct {
	types.IGuiCommon
	t          *testing.T
	uiThread   int64
	g          *gocui.Gui
	state      *nativeSwitchState
	git        *commands.GitCommand
	queued     chan func() error
	workerGate <-chan struct{}
	toasts     int
	current    types.Context
}

func (g *nativeSwitchGUI) checkUI() {
	assert.Equal(g.t, g.uiThread, goid.Get(), "UI-owned state accessed from worker")
}
func (g *nativeSwitchGUI) State() types.IStateAccessor { g.checkUI(); return g.state }
func (g *nativeSwitchGUI) Git() *commands.GitCommand   { g.checkUI(); return g.git }
func (g *nativeSwitchGUI) Context() types.IContextMgr {
	g.checkUI()
	return &nativeSwitchContext{current: g.current}
}
func (g *nativeSwitchGUI) GocuiGui() *gocui.Gui { g.checkUI(); return g.g }
func (g *nativeSwitchGUI) ErrorToast(string)    { g.checkUI(); g.toasts++ }
func (g *nativeSwitchGUI) OnWorkerBackground(f func(gocui.Task) error) {
	g.checkUI()
	gate := g.workerGate
	go func() {
		if gate != nil {
			<-gate
		}
		assert.NoError(g.t, f(gocui.NewFakeTask()))
	}()
}

func (g *nativeSwitchGUI) OnUIThreadBackground(f func() error) {
	assert.NotEqual(g.t, g.uiThread, goid.Get(), "completion must be dispatched from a worker")
	g.queued <- f
}

func newNativeSwitchTest(t *testing.T, backend worktreebackend.Backend) (*WorktreeHelper, *nativeSwitchGUI, *models.Worktree) {
	t.Helper()
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
	require.NoError(t, err)
	t.Cleanup(g.Close)
	gui := &nativeSwitchGUI{
		t: t, uiThread: goid.Get(), g: g,
		state: &nativeSwitchState{repo: &nativeRepoState{}},
		git:   &commands.GitCommand{RepoPaths: &git_commands.RepoPaths{}}, queued: make(chan func() error, 8), current: &nativeSwitchListContext{selected: "row"},
	}
	c := &HelperCommon{Common: &common.Common{Embedded: &worktreebackend.Services{Worktrees: backend}, Tr: i18n.EnglishTranslationSet()}, IGuiCommon: gui}
	helper := NewWorktreeHelper(c, NewRecentReposHelper(c, nil, nil), nil, nil)
	t.Cleanup(helper.StopNativeSwitches)
	return helper, gui, &models.Worktree{Path: "target", Selection: &worktreebackend.Selection{RepoID: "shared", CommonDir: "shared-common", Checkout: worktreebackend.Checkout{Reference: "physical", Available: true}}}
}

func TestNativeSwitchResolutionRunsOnWorker(t *testing.T) {
	ui := goid.Get()
	refusal := errors.New("host refused")
	backend := &nativeSwitchBackend{resolve: func(_ context.Context, selection worktreebackend.Selection) (worktreebackend.Checkout, error) {
		assert.NotEqual(t, ui, goid.Get())
		assert.Equal(t, "physical", selection.Checkout.Reference)
		return worktreebackend.Checkout{}, refusal
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	require.NoError(t, helper.Switch(row, ""))
	helper.nativeWorkers.Wait()
	assert.ErrorIs(t, (<-gui.queued)(), refusal)
}

func TestNativeSwitchUnavailableFailsClosedOnWorker(t *testing.T) {
	for _, missing := range []string{"backend", "selection"} {
		t.Run(missing, func(t *testing.T) {
			var backend worktreebackend.Backend
			if missing == "selection" {
				backend = &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
					t.Fatal("resolve called without selection")
					return worktreebackend.Checkout{}, nil
				}}
			}
			helper, gui, row := newNativeSwitchTest(t, backend)
			if missing == "selection" {
				row.Selection = nil
			}
			require.NoError(t, helper.Switch(row, ""))
			helper.nativeWorkers.Wait()
			assert.EqualError(t, (<-gui.queued)(), helper.c.Tr.WorktreeBackendUnavailable)
		})
	}
}

func TestNativeSwitchRejectsStaleAndLateBusyResults(t *testing.T) {
	for _, change := range []string{"generation", "state", "context", "selection", "superseded", "shutdown", "busy"} {
		t.Run(change, func(t *testing.T) {
			backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
				return worktreebackend.Checkout{Path: "must-not-chdir", Available: true}, nil
			}}
			helper, gui, row := newNativeSwitchTest(t, backend)
			require.NoError(t, helper.Switch(row, ""))
			helper.nativeWorkers.Wait()
			completion := <-gui.queued
			switch change {
			case "generation":
				gui.state.generation++ // main and linked share RepoID/CommonDir
			case "state":
				gui.state.repo = &nativeRepoState{}
			case "context":
				gui.current = &nativeSwitchListContext{selected: "row"}
			case "selection":
				gui.current.(*nativeSwitchListContext).selected = "another-row"
			case "superseded":
				require.NoError(t, helper.Switch(row, ""))
				helper.nativeWorkers.Wait()
			case "shutdown":
				helper.StopNativeSwitches()
			case "busy":
				task := gui.g.NewTask()
				defer task.Done()
			}
			assert.NoError(t, completion())
			assert.Equal(t, map[bool]int{true: 1, false: 0}[change == "busy"], gui.toasts)
		})
	}
}

func TestNativeSwitchShutdownCancelsAndJoins(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	backend := &nativeSwitchBackend{resolve: func(ctx context.Context, _ worktreebackend.Selection) (worktreebackend.Checkout, error) {
		close(started)
		<-ctx.Done()
		close(finished)
		return worktreebackend.Checkout{}, ctx.Err()
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	require.NoError(t, helper.Switch(row, ""))
	<-started
	helper.StopNativeSwitches()
	<-finished
	assert.NoError(t, (<-gui.queued)())
}

func TestNativeSwitchStopBeforeWorkerStarts(t *testing.T) {
	backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
		t.Error("cancelled, not-yet-started worker must not resolve")
		return worktreebackend.Checkout{}, nil
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	gate := make(chan struct{})
	gui.workerGate = gate
	require.NoError(t, helper.Switch(row, ""))
	cancel := helper.nativeCancel
	helper.nativeCancel = func() {
		cancel()
		// Model a goroutine dispatched directly but not scheduled until reset.
		close(gate)
	}
	helper.StopNativeSwitches()
	assert.Empty(t, gui.queued)
	// Repeated shutdown and calls through retired helpers cannot touch UI state.
	helper.StopNativeSwitches()
	gui.state, gui.git, gui.current = nil, nil, nil
	assert.NoError(t, helper.Switch(row, ""))
}

func TestNativeSwitchHelperReplacementInvalidatesQueuedCompletion(t *testing.T) {
	refusal := errors.New("new helper result")
	backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
		return worktreebackend.Checkout{}, refusal
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	require.NoError(t, helper.Switch(row, ""))
	helper.nativeWorkers.Wait()
	oldCompletion := <-gui.queued
	helper.StopNativeSwitches()
	replacement := NewWorktreeHelper(helper.c, helper.reposHelper, nil, nil)
	t.Cleanup(replacement.StopNativeSwitches)
	require.NoError(t, replacement.Switch(row, ""))
	replacement.nativeWorkers.Wait()
	assert.NoError(t, oldCompletion())
	assert.ErrorIs(t, (<-gui.queued)(), refusal)
}

func TestNativeSwitchQueuedCompletionAfterExitDoesNotReadUIState(t *testing.T) {
	backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
		return worktreebackend.Checkout{Path: "must-not-switch", Available: true}, nil
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	require.NoError(t, helper.Switch(row, ""))
	helper.nativeWorkers.Wait()
	completion := <-gui.queued
	helper.StopNativeSwitches()
	gui.state, gui.git, gui.current = nil, nil, nil
	assert.NoError(t, completion())
}

func TestNativeSwitchRowPolicy(t *testing.T) {
	backend := &nativeSwitchBackend{}
	for _, s := range []struct {
		name     string
		row      models.Worktree
		disabled bool
	}{
		{"bare", models.Worktree{IsBare: true}, true},
		{"missing", models.Worktree{IsPathMissing: true}, true},
		{"prunable", models.Worktree{IsPrunable: true}, true},
		{"locked", models.Worktree{Selection: &worktreebackend.Selection{Checkout: worktreebackend.Checkout{Available: true, Locked: true}}}, false},
		{"detached", models.Worktree{Selection: &worktreebackend.Selection{Checkout: worktreebackend.Checkout{Available: true, Detached: true}}}, false},
	} {
		t.Run(s.name, func(t *testing.T) {
			c := &HelperCommon{Common: &common.Common{Embedded: &worktreebackend.Services{Worktrees: backend}, Tr: i18n.EnglishTranslationSet()}}
			helper := NewWorktreeHelper(c, nil, nil, nil)
			assert.Equal(t, s.disabled, helper.SwitchDisabledReason(&s.row) != nil)
			if s.disabled {
				assert.Error(t, helper.Switch(&s.row, ""))
			}
		})
	}
}

func TestNativeSwitchRejectsUnavailableResolvedCheckout(t *testing.T) {
	for _, checkout := range []worktreebackend.Checkout{
		{Path: "must-not-chdir", Available: true, Bare: true},
		{Path: "must-not-chdir", Available: true, Prunable: true},
		{Path: "must-not-chdir", Available: false},
		{Available: true},
	} {
		backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
			return checkout, nil
		}}
		helper, gui, row := newNativeSwitchTest(t, backend)
		require.NoError(t, helper.Switch(row, ""))
		helper.nativeWorkers.Wait()
		assert.EqualError(t, (<-gui.queued)(), helper.c.Tr.ErrWorktreeMovedOrRemoved)
	}
}

func TestNativeSwitchRefusesInitialBusy(t *testing.T) {
	backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
		t.Error("busy switch must not resolve")
		return worktreebackend.Checkout{}, errors.New("unexpected resolution")
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	task := gui.g.NewTask()
	defer task.Done()
	assert.NoError(t, helper.Switch(row, ""))
	assert.Equal(t, 1, gui.toasts)
	assert.Empty(t, gui.queued)
}

func TestNativeSwitchRejectsInventoryFromAnotherSource(t *testing.T) {
	backend := &nativeSwitchBackend{resolve: func(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
		t.Error("stale source must not resolve")
		return worktreebackend.Checkout{}, errors.New("unexpected resolution")
	}}
	helper, gui, row := newNativeSwitchTest(t, backend)
	row.Selection.SourceDir = "another-checkout"
	require.NoError(t, helper.Switch(row, ""))
	helper.nativeWorkers.Wait()
	assert.EqualError(t, (<-gui.queued)(), helper.c.Tr.WorktreeSwitchSourceChanged)
}

// nativePath rewrites a forward-slash test path into one that is valid on the
// host OS, so the scenarios below can be written with readable Unix-style
// paths. On Windows a leading slash is not absolute (filepath.IsAbs wants a
// drive letter), so we graft one on; relative paths are left untouched.
func nativePath(p string) string {
	if runtime.GOOS == "windows" && strings.HasPrefix(p, "/") {
		p = "C:" + p
	}
	return filepath.FromSlash(p)
}

func TestWorktreeParentDirCandidates(t *testing.T) {
	scenarios := []struct {
		name                string
		repoPath            string
		linkedWorktreePaths []string
		defaultPath         string
		expected            []string
	}{
		{
			name:                "no worktrees and no default path falls back to the repo's parent",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: nil,
			defaultPath:         "",
			expected:            []string{"/code"},
		},
		{
			name:                "uses the parent of each linked worktree, in order",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: []string{"/code/worktrees/foo", "/elsewhere/bar"},
			defaultPath:         "",
			expected:            []string{"/code/worktrees", "/elsewhere"},
		},
		{
			name:                "de-duplicates parents shared by multiple worktrees",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: []string{"/code/worktrees/foo", "/code/worktrees/bar"},
			defaultPath:         "",
			expected:            []string{"/code/worktrees"},
		},
		{
			name:                "appends the default path after the worktree parents",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: []string{"/code/worktrees/foo"},
			defaultPath:         "/somewhere/else",
			expected:            []string{"/code/worktrees", "/somewhere/else"},
		},
		{
			name:                "resolves a relative default path against the repo path",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: nil,
			defaultPath:         "../worktrees",
			expected:            []string{"/code/worktrees"},
		},
		{
			name:                "resolves a dot-relative default path inside the repo",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: nil,
			defaultPath:         ".worktrees",
			expected:            []string{"/code/myrepo/.worktrees"},
		},
		{
			name:                "de-duplicates the default path against a worktree parent",
			repoPath:            "/code/myrepo",
			linkedWorktreePaths: []string{"/code/worktrees/foo"},
			defaultPath:         "/code/worktrees",
			expected:            []string{"/code/worktrees"},
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			result := worktreeParentDirCandidates(
				nativePath(s.repoPath),
				lo.Map(s.linkedWorktreePaths, func(p string, _ int) string { return nativePath(p) }),
				nativePath(s.defaultPath),
			)
			expected := lo.Map(s.expected, func(p string, _ int) string { return nativePath(p) })
			assert.Equal(t, expected, result)
		})
	}
}
