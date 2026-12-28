package git_commands

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-errors/errors"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/commands/oscommands"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type inventoryBackend struct {
	inventory worktreebackend.Inventory
	err       error
	source    string
}

func (b *inventoryBackend) List(_ context.Context, source string) (worktreebackend.Inventory, error) {
	b.source = source
	return b.inventory, b.err
}

func (b *inventoryBackend) ResolveSwitch(context.Context, worktreebackend.Selection) (worktreebackend.Checkout, error) {
	panic("list must not resolve switches")
}

func TestEmbeddedWorktreeInventory(t *testing.T) {
	id := "registration"
	b := &inventoryBackend{inventory: worktreebackend.Inventory{
		SourceDir: "/linked", RepoID: "repo", CommonDir: "/main/.git",
		Checkouts: []worktreebackend.Checkout{
			{Path: "/bare", Main: true, Bare: true},
			{Path: "/missing", Reference: "missing"},
			{Path: "/prunable", Prunable: true, Available: true},
			{Path: "/linked", Reference: "physical", ID: &id, Available: true, Locked: true, Detached: true, Head: "abc"},
		},
	}}
	runner := oscommands.NewFakeRunner(t)
	runner.ExpectGitArgs([]string{"-C", "/linked", "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, "/main/.git/worktrees/linked", nil)
	cmn := buildGitCommon(commonDeps{runner: runner, fs: afero.NewMemMapFs(), repoPaths: &RepoPaths{
		worktreePath: "/linked", repoPath: "/main", worktreeGitDirPath: "/main/.git/worktrees/linked", repoGitDirPath: "/main/.git",
	}})
	cmn.Embedded = &worktreebackend.Services{Worktrees: b}
	rows, err := NewWorktreeLoader(cmn).GetWorktrees()
	require.NoError(t, err)
	require.Len(t, rows, 4)
	assert.Equal(t, "/linked", b.source)
	assert.True(t, rows[0].IsCurrent)
	assert.False(t, rows[0].IsMain)
	assert.Equal(t, "abc", rows[0].Head)
	assert.True(t, rows[0].Selection.Checkout.Locked)
	assert.True(t, rows[0].Selection.Checkout.Detached)
	assert.Equal(t, "physical", rows[0].Selection.Checkout.Reference)
	assert.Equal(t, "repo", rows[0].Selection.RepoID)
	assert.True(t, rows[1].IsBare)
	assert.True(t, rows[1].IsMain)
	assert.True(t, rows[2].IsPathMissing)
	assert.True(t, rows[3].IsPrunable)
	id = "changed"
	assert.Equal(t, "registration", *rows[0].Selection.Checkout.ID)
}

func TestEmbeddedWorktreeInventoryFailsClosed(t *testing.T) {
	for name, backend := range map[string]worktreebackend.Backend{
		"missing backend": nil,
		"backend refusal": &inventoryBackend{err: errors.New("host refusal")},
	} {
		t.Run(name, func(t *testing.T) {
			cmn := buildGitCommon(commonDeps{runner: oscommands.NewFakeRunner(t), fs: afero.NewMemMapFs(), repoPaths: &RepoPaths{}})
			cmn.Embedded = &worktreebackend.Services{Worktrees: backend}
			rows, err := NewWorktreeLoader(cmn).GetWorktrees()
			assert.Error(t, err)
			assert.Nil(t, rows)
		})
	}
}

func TestEmbeddedWorktreeLabelsArePresentationOnly(t *testing.T) {
	id := "registration"
	b := &inventoryBackend{inventory: worktreebackend.Inventory{
		SourceDir: "/source", RepoID: "repo", CommonDir: "/source/.git",
		Checkouts: []worktreebackend.Checkout{
			{Path: "/first/topic", Reference: "physical", ID: &id, Branch: "refs/heads/topic", Head: "abc", Available: true},
			{Path: "/second/topic", Reference: "other", ID: &id, Available: true},
			{Path: "/first/topic", Reference: "replacement", Available: true},
			{Path: "/unreferenced", Available: true},
			{Path: "/missing", Reference: "missing"},
			{Path: "/bare", Reference: "bare", Bare: true, Available: true},
			{Path: "/prunable", Reference: "prunable", Prunable: true, Available: true},
		},
		Labels: map[string]string{
			"physical":      "Release candidate",
			"/second/topic": "not a reference",
			"registration":  "not a registration lookup",
			"":              "not an empty reference lookup",
			"unknown":       "not an inventoried reference",
			"missing":       "not an available checkout",
			"bare":          "not a non-bare checkout",
			"prunable":      "not a non-prunable checkout",
		},
	}}
	runner := oscommands.NewFakeRunner(t)
	for range 2 {
		for _, checkout := range b.inventory.Checkouts[:4] {
			runner.ExpectGitArgs([]string{"-C", checkout.Path, "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, "/source/.git/worktrees/linked", nil)
		}
	}
	cmn := buildGitCommon(commonDeps{runner: runner, fs: afero.NewMemMapFs(), repoPaths: &RepoPaths{worktreePath: "/source"}})
	cmn.Embedded = &worktreebackend.Services{Worktrees: b}
	loader := NewWorktreeLoader(cmn)
	rows, err := loader.GetWorktrees()
	require.NoError(t, err)
	require.Len(t, rows, 7)
	assert.Equal(t, "Release candidate", rows[0].NativeLabel)
	for i, row := range rows {
		assert.Equal(t, b.inventory.Checkouts[i].Path, row.Path)
		assert.Equal(t, row.Path, row.ID())
		assert.Equal(t, b.inventory.Checkouts[i], row.Selection.Checkout)
		assert.Equal(t, "repo", row.Selection.RepoID)
		if i != 0 {
			assert.Empty(t, row.NativeLabel, "labels must not alias paths, registrations, empty references, or ineligible checkouts")
		}
	}
	assert.Equal(t, "first/topic", rows[0].Name)
	assert.Equal(t, "second/topic", rows[1].Name)
	assert.Equal(t, "first/topic", rows[2].Name)
	assert.Equal(t, "first/topic", rows[0].RefName())
	assert.Equal(t, "first/topic", rows[0].Description())
	selection := *rows[0].Selection
	b.inventory.Labels["physical"] = "Renamed label"
	refreshed, err := loader.GetWorktrees()
	require.NoError(t, err)
	assert.Equal(t, "Release candidate", rows[0].NativeLabel)
	assert.Equal(t, "Renamed label", refreshed[0].NativeLabel)
	assert.Equal(t, rows[0].Name, refreshed[0].Name)
	assert.Equal(t, rows[0].ID(), refreshed[0].ID())
	assert.Equal(t, selection, *refreshed[0].Selection, "label changes must not change native checkout requests")
}

func TestEmbeddedWorktreeLabelsErrorPreservesInventory(t *testing.T) {
	b := &inventoryBackend{inventory: worktreebackend.Inventory{
		Checkouts:   []worktreebackend.Checkout{{Path: "/first", Reference: "first", Available: true}, {Path: "/second", Reference: "second"}},
		Labels:      map[string]string{"first": "stale label", "second": "also stale"},
		LabelsError: "label metadata could not be read",
	}}
	runner := oscommands.NewFakeRunner(t)
	runner.ExpectGitArgs([]string{"-C", "/first", "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, "/common/worktrees/first", nil)
	cmn := buildGitCommon(commonDeps{runner: runner, fs: afero.NewMemMapFs(), repoPaths: &RepoPaths{}})
	cmn.Embedded = &worktreebackend.Services{Worktrees: b}
	rows, err := NewWorktreeLoader(cmn).GetWorktrees()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		assert.Equal(t, b.inventory.LabelsError, row.NativeLabelsError)
		assert.Empty(t, row.NativeLabel)
		require.NotNil(t, row.Selection)
		assert.Equal(t, row.Path, row.Selection.Checkout.Path)
	}
}

func TestEmbeddedWorktreeRebaseAndBisectEnrichment(t *testing.T) {
	for _, state := range []struct{ name, file, content string }{
		{"rebase merge", "rebase-merge/head-name", "refs/heads/topic\n"},
		{"rebase apply", "rebase-apply/head-name", "refs/heads/topic\n"},
		{"bisect", "BISECT_START", "topic\n"},
	} {
		t.Run(state.name, func(t *testing.T) {
			runner := oscommands.NewFakeRunner(t)
			runner.ExpectGitArgs([]string{"-C", "/linked", "rev-parse", "--path-format=absolute", "--absolute-git-dir"}, "/common/worktrees/linked", nil)
			fs := afero.NewMemMapFs()
			require.NoError(t, fs.MkdirAll("/common/worktrees/linked/rebase-merge", 0o755))
			require.NoError(t, fs.MkdirAll("/common/worktrees/linked/rebase-apply", 0o755))
			require.NoError(t, afero.WriteFile(fs, "/common/worktrees/linked/"+state.file, []byte(state.content), 0o600))
			cmn := buildGitCommon(commonDeps{runner: runner, fs: fs, repoPaths: &RepoPaths{worktreePath: "/linked", worktreeGitDirPath: "/common/worktrees/linked"}})
			cmn.Embedded = &worktreebackend.Services{Worktrees: &inventoryBackend{inventory: worktreebackend.Inventory{Checkouts: []worktreebackend.Checkout{{Path: "/linked", Available: true, Detached: true}}}}}
			rows, err := NewWorktreeLoader(cmn).GetWorktrees()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, "topic", rows[0].Branch)
			assert.True(t, rows[0].IsRebasingOrBisecting)
			assert.Empty(t, rows[0].Selection.Checkout.Branch, "enrichment must not mutate the captured host selection")
		})
	}
}

type boundedEnrichmentRunner struct {
	*oscommands.FakeCmdObjRunner
	active atomic.Int32
	peak   atomic.Int32
	calls  atomic.Int32
}

func (r *boundedEnrichmentRunner) RunWithOutput(*oscommands.CmdObj) (string, error) {
	active := r.active.Add(1)
	defer r.active.Add(-1)
	for peak := r.peak.Load(); active > peak; peak = r.peak.Load() {
		if r.peak.CompareAndSwap(peak, active) {
			break
		}
	}
	r.calls.Add(1)
	time.Sleep(time.Millisecond)
	return "/common", nil
}

func TestEmbeddedWorktreeEnrichmentIsBounded(t *testing.T) {
	runner := &boundedEnrichmentRunner{FakeCmdObjRunner: oscommands.NewFakeRunner(t)}
	cmn := buildGitCommon(commonDeps{cmd: oscommands.NewDummyCmdObjBuilder(runner), fs: afero.NewMemMapFs(), repoPaths: &RepoPaths{}})
	b := &inventoryBackend{}
	for i := range 40 {
		b.inventory.Checkouts = append(b.inventory.Checkouts, worktreebackend.Checkout{Path: fmt.Sprintf("/checkout-%d", i), Available: true})
	}
	cmn.Embedded = &worktreebackend.Services{Worktrees: b}
	rows, err := NewWorktreeLoader(cmn).GetWorktrees()
	require.NoError(t, err)
	assert.Len(t, rows, 40)
	assert.EqualValues(t, 40, runner.calls.Load())
	assert.LessOrEqual(t, runner.peak.Load(), int32(8))
}

func TestGetWorktrees(t *testing.T) {
	type scenario struct {
		testName          string
		repoPaths         *RepoPaths
		before            func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn)
		expectedWorktrees []*models.Worktree
		expectedErr       string
	}

	scenarios := []scenario{
		{
			testName: "Single worktree (main)",
			repoPaths: &RepoPaths{
				repoPath:           "/path/to/repo",
				worktreePath:       "/path/to/repo",
				repoGitDirPath:     "/path/to/repo/.git",
				worktreeGitDirPath: "/path/to/repo/.git",
			},
			before: func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn) {
				runner.ExpectGitArgs([]string{"worktree", "list", "--porcelain"},
					`worktree /path/to/repo
HEAD d85cc9d281fa6ae1665c68365fc70e75e82a042d
branch refs/heads/mybranch
`,
					nil)

				gitArgsMainWorktree := append(append([]string{"-C", "/path/to/repo"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsMainWorktree, "/path/to/repo/.git", nil)
				_ = fs.MkdirAll("/path/to/repo/.git", 0o755)
			},
			expectedWorktrees: []*models.Worktree{
				{
					IsMain:        true,
					IsCurrent:     true,
					Path:          "/path/to/repo",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git",
					Branch:        "mybranch",
					Head:          "d85cc9d281fa6ae1665c68365fc70e75e82a042d",
					Name:          "repo",
				},
			},
			expectedErr: "",
		},
		{
			testName: "Multiple worktrees (main + linked)",
			repoPaths: &RepoPaths{
				repoPath:           "/path/to/repo",
				worktreePath:       "/path/to/repo",
				repoGitDirPath:     "/path/to/repo/.git",
				worktreeGitDirPath: "/path/to/repo/.git",
			},
			before: func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn) {
				runner.ExpectGitArgs([]string{"worktree", "list", "--porcelain"},
					`worktree /path/to/repo
HEAD d85cc9d281fa6ae1665c68365fc70e75e82a042d
branch refs/heads/mybranch

worktree /path/to/repo-worktree
HEAD 775955775e79b8f5b4c4b56f82fbf657e2d5e4de
branch refs/heads/mybranch-worktree
`,
					nil)
				gitArgsMainWorktree := append(append([]string{"-C", "/path/to/repo"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsMainWorktree, "/path/to/repo/.git", nil)
				gitArgsLinkedWorktree := append(append([]string{"-C", "/path/to/repo-worktree"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsLinkedWorktree, "/path/to/repo/.git/worktrees/repo-worktree", nil)

				_ = fs.MkdirAll("/path/to/repo/.git", 0o755)
				_ = fs.MkdirAll("/path/to/repo-worktree", 0o755)
				_ = fs.MkdirAll("/path/to/repo/.git/worktrees/repo-worktree", 0o755)
				_ = afero.WriteFile(fs, "/path/to/repo-worktree/.git", []byte("gitdir: /path/to/repo/.git/worktrees/repo-worktree"), 0o755)
			},
			expectedWorktrees: []*models.Worktree{
				{
					IsMain:        true,
					IsCurrent:     true,
					Path:          "/path/to/repo",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git",
					Branch:        "mybranch",
					Head:          "d85cc9d281fa6ae1665c68365fc70e75e82a042d",
					Name:          "repo",
				},
				{
					IsMain:        false,
					IsCurrent:     false,
					Path:          "/path/to/repo-worktree",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git/worktrees/repo-worktree",
					Branch:        "mybranch-worktree",
					Head:          "775955775e79b8f5b4c4b56f82fbf657e2d5e4de",
					Name:          "repo-worktree",
				},
			},
			expectedErr: "",
		},
		{
			testName: "Worktree missing path",
			repoPaths: &RepoPaths{
				repoPath:           "/path/to/repo",
				worktreePath:       "/path/to/repo",
				repoGitDirPath:     "/path/to/repo/.git",
				worktreeGitDirPath: "/path/to/repo/.git",
			},
			before: func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn) {
				runner.ExpectGitArgs([]string{"worktree", "list", "--porcelain"},
					`worktree /path/to/worktree
HEAD 775955775e79b8f5b4c4b56f82fbf657e2d5e4de
branch refs/heads/missingbranch
`,
					nil)

				_ = fs.MkdirAll("/path/to/repo/.git", 0o755)
			},
			expectedWorktrees: []*models.Worktree{
				{
					IsMain:        false,
					IsCurrent:     false,
					Path:          "/path/to/worktree",
					IsPathMissing: true,
					GitDir:        "",
					Branch:        "missingbranch",
					Head:          "775955775e79b8f5b4c4b56f82fbf657e2d5e4de",
					Name:          "worktree",
				},
			},
			expectedErr: "",
		},
		{
			testName: "In linked worktree",
			repoPaths: &RepoPaths{
				repoPath:           "/path/to/repo",
				worktreePath:       "/path/to/repo-worktree",
				repoGitDirPath:     "/path/to/repo/.git",
				worktreeGitDirPath: "/path/to/repo/.git/worktrees/repo-worktree",
			},
			before: func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn) {
				runner.ExpectGitArgs([]string{"worktree", "list", "--porcelain"},
					`worktree /path/to/repo
HEAD d85cc9d281fa6ae1665c68365fc70e75e82a042d
branch refs/heads/mybranch

worktree /path/to/repo-worktree
HEAD 775955775e79b8f5b4c4b56f82fbf657e2d5e4de
branch refs/heads/mybranch-worktree
`,
					nil)
				gitArgsMainWorktree := append(append([]string{"-C", "/path/to/repo"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsMainWorktree, "/path/to/repo/.git", nil)
				gitArgsLinkedWorktree := append(append([]string{"-C", "/path/to/repo-worktree"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsLinkedWorktree, "/path/to/repo/.git/worktrees/repo-worktree", nil)

				_ = fs.MkdirAll("/path/to/repo/.git", 0o755)
				_ = fs.MkdirAll("/path/to/repo-worktree", 0o755)
				_ = fs.MkdirAll("/path/to/repo/.git/worktrees/repo-worktree", 0o755)
				_ = afero.WriteFile(fs, "/path/to/repo-worktree/.git", []byte("gitdir: /path/to/repo/.git/worktrees/repo-worktree"), 0o755)
			},
			expectedWorktrees: []*models.Worktree{
				{
					IsMain:        false,
					IsCurrent:     true,
					Path:          "/path/to/repo-worktree",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git/worktrees/repo-worktree",
					Branch:        "mybranch-worktree",
					Head:          "775955775e79b8f5b4c4b56f82fbf657e2d5e4de",
					Name:          "repo-worktree",
				},
				{
					IsMain:        true,
					IsCurrent:     false,
					Path:          "/path/to/repo",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git",
					Branch:        "mybranch",
					Head:          "d85cc9d281fa6ae1665c68365fc70e75e82a042d",
					Name:          "repo",
				},
			},
			expectedErr: "",
		},
		{
			testName: "In a submodule",
			repoPaths: &RepoPaths{
				repoPath:           "/path/to/repo/mysubmodule",
				worktreePath:       "/path/to/repo/mysubmodule",
				repoGitDirPath:     "/path/to/repo/.git/modules/mysubmodule",
				worktreeGitDirPath: "/path/to/repo/.git/modules/mysubmodule",
			},
			before: func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn) {
				// A submodule's git dir doesn't live inside its working tree, and
				// `git worktree list` reports the git dir rather than the working
				// tree it belongs to.
				runner.ExpectGitArgs([]string{"worktree", "list", "--porcelain"},
					`worktree /path/to/repo/.git/modules/mysubmodule
HEAD d85cc9d281fa6ae1665c68365fc70e75e82a042d
branch refs/heads/mybranch
`,
					nil)

				gitArgs := append(append([]string{"-C", "/path/to/repo/.git/modules/mysubmodule"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgs, "/path/to/repo/.git/modules/mysubmodule", nil)

				_ = fs.MkdirAll("/path/to/repo/.git/modules/mysubmodule", 0o755)
			},
			expectedWorktrees: []*models.Worktree{
				{
					IsMain:        true,
					IsCurrent:     true,
					Path:          "/path/to/repo/.git/modules/mysubmodule",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git/modules/mysubmodule",
					Branch:        "mybranch",
					Head:          "d85cc9d281fa6ae1665c68365fc70e75e82a042d",
					Name:          "mysubmodule",
				},
			},
			expectedErr: "",
		},
		{
			testName: "Detached HEAD worktree",
			repoPaths: &RepoPaths{
				repoPath:           "/path/to/repo",
				worktreePath:       "/path/to/repo",
				repoGitDirPath:     "/path/to/repo/.git",
				worktreeGitDirPath: "/path/to/repo/.git",
			},
			before: func(runner *oscommands.FakeCmdObjRunner, fs afero.Fs, getRevParseArgs argFn) {
				runner.ExpectGitArgs([]string{"worktree", "list", "--porcelain"},
					`worktree /path/to/repo
HEAD d85cc9d281fa6ae1665c68365fc70e75e82a042d
branch refs/heads/mybranch

worktree /path/to/repo-worktree
HEAD 775955775e79b8f5b4c4b56f82fbf657e2d5e4de
detached
`,
					nil)
				gitArgsMainWorktree := append(append([]string{"-C", "/path/to/repo"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsMainWorktree, "/path/to/repo/.git", nil)
				gitArgsLinkedWorktree := append(append([]string{"-C", "/path/to/repo-worktree"}, getRevParseArgs()...), "--absolute-git-dir")
				runner.ExpectGitArgs(gitArgsLinkedWorktree, "/path/to/repo/.git/worktrees/repo-worktree", nil)

				_ = fs.MkdirAll("/path/to/repo/.git", 0o755)
				_ = fs.MkdirAll("/path/to/repo-worktree", 0o755)
				_ = fs.MkdirAll("/path/to/repo/.git/worktrees/repo-worktree", 0o755)
			},
			expectedWorktrees: []*models.Worktree{
				{
					IsMain:        true,
					IsCurrent:     true,
					Path:          "/path/to/repo",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git",
					Branch:        "mybranch",
					Head:          "d85cc9d281fa6ae1665c68365fc70e75e82a042d",
					Name:          "repo",
				},
				{
					IsMain:        false,
					IsCurrent:     false,
					Path:          "/path/to/repo-worktree",
					IsPathMissing: false,
					GitDir:        "/path/to/repo/.git/worktrees/repo-worktree",
					Branch:        "",
					Head:          "775955775e79b8f5b4c4b56f82fbf657e2d5e4de",
					Name:          "repo-worktree",
				},
			},
			expectedErr: "",
		},
	}

	for _, s := range scenarios {
		t.Run(s.testName, func(t *testing.T) {
			runner := oscommands.NewFakeRunner(t)
			fs := afero.NewMemMapFs()
			version, err := GetGitVersion(oscommands.NewDummyOSCommand())
			if err != nil {
				t.Fatal(err)
			}

			getRevParseArgs := func() []string {
				return []string{"rev-parse", "--path-format=absolute"}
			}

			s.before(runner, fs, getRevParseArgs)

			loader := &WorktreeLoader{
				GitCommon: buildGitCommon(commonDeps{runner: runner, fs: fs, repoPaths: s.repoPaths, gitVersion: version}),
			}

			worktrees, err := loader.GetWorktrees()
			if s.expectedErr != "" {
				assert.EqualError(t, errors.New(s.expectedErr), err.Error())
			} else {
				assert.NoError(t, err)
				assert.EqualValues(t, s.expectedWorktrees, worktrees)
				for _, worktree := range worktrees {
					assert.Empty(t, worktree.NativeLabel, "raw Git must not project native labels")
					assert.Empty(t, worktree.NativeLabelsError)
					assert.Nil(t, worktree.Selection)
					assert.Equal(t, worktree.Path, worktree.ID())
				}
			}
		})
	}
}

func TestGetUniqueNamesFromPaths(t *testing.T) {
	for _, scenario := range []struct {
		input    []string
		expected []string
	}{
		{
			input:    []string{},
			expected: []string{},
		},
		{
			input: []string{
				"/my/path/feature/one",
			},
			expected: []string{
				"one",
			},
		},
		{
			input: []string{
				"/my/path/feature/one/",
			},
			expected: []string{
				"one",
			},
		},
		{
			input: []string{
				"/a/b/c/d",
				"/a/b/c/e",
				"/a/b/f/d",
				"/a/e/c/d",
			},
			expected: []string{
				"b/c/d",
				"e",
				"f/d",
				"e/c/d",
			},
		},
		{
			input: []string{
				"/a/b/c",
				"/a/b/c",
			},
			expected: []string{
				"c",
				"c",
			},
		},
		{
			input: []string{
				"/a/b/c",
				"/a/b/c/",
				"/a/d/c",
			},
			expected: []string{
				"b/c",
				"b/c",
				"d/c",
			},
		},
	} {
		actual := getUniqueNamesFromPaths(scenario.input)
		assert.EqualValues(t, scenario.expected, actual)
	}
}
