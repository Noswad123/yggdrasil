package gitui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/app"
	"yggdrasil/internal/worktree"
)

func isolatedHomes(t *testing.T, root string) {
	t.Helper()
	t.Setenv("HOME", root)
	for key, suffix := range map[string]string{"XDG_CONFIG_HOME": "config", "XDG_STATE_HOME": "state", "XDG_CACHE_HOME": "cache", "XDG_DATA_HOME": "data"} {
		t.Setenv(key, filepath.Join(root, suffix))
	}
}

func assertAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected footprint at %s: %v", p, err)
		}
	}
}

func TestPrepareFreezesDefaultRootsAndNamespacesWithoutWrites(t *testing.T) {
	root, main, _ := repositoryFixture(t)
	isolatedHomes(t, root)
	subdir := filepath.Join(main, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	opts, err := Prepare(subdir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if opts.SourceDir != main || opts.ConfigDir != filepath.Join(root, "config/yggdrasil/git-ui") ||
		opts.StateDir != filepath.Join(root, "state/yggdrasil/git-ui") || opts.TempDir != filepath.Join(root, "cache/yggdrasil/git-ui/tmp") {
		t.Fatalf("%+v", opts)
	}
	b := opts.Worktrees.(*Backend)
	if !reflect.DeepEqual(b.protectedUIRoots, []string{opts.ConfigDir, opts.StateDir, opts.TempDir}) {
		t.Fatal("native lifecycle UI-root protection was not frozen")
	}
	e := b.engine.(worktree.Engine)
	if e.DataRoot != filepath.Join(root, "data/yggdrasil/repos") || e.StateRoot != filepath.Join(root, "state/yggdrasil/worktrees") {
		t.Fatal(e)
	}
	t.Setenv("XDG_DATA_HOME", "invalid-after-launch")
	t.Setenv("XDG_STATE_HOME", "invalid-after-launch")
	if _, err := b.List(context.Background(), main); err != nil {
		t.Fatalf("frozen engine consulted changed roots: %v", err)
	}
	assertAbsent(t, opts.ConfigDir, opts.StateDir, opts.TempDir, e.DataRoot, e.StateRoot)
}

func TestPrepareHomeFallbacksAndExplicitRoots(t *testing.T) {
	root, main, _ := repositoryFixture(t)
	isolatedHomes(t, root)
	for _, key := range []string{"XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, "")
	}
	opts, err := Prepare(main, filepath.Join(root, "private")+"/", filepath.Join(root, "lifecycle")+"/")
	if err != nil {
		t.Fatal(err)
	}
	e := opts.Worktrees.(*Backend).engine.(worktree.Engine)
	if e.DataRoot != filepath.Join(root, "private") || e.StateRoot != filepath.Join(root, "lifecycle") ||
		opts.ConfigDir != filepath.Join(root, ".config/yggdrasil/git-ui") || opts.StateDir != filepath.Join(root, ".local/state/yggdrasil/git-ui") || opts.TempDir != filepath.Join(root, ".cache/yggdrasil/git-ui/tmp") {
		t.Fatalf("%+v %+v", e, opts)
	}
	assertAbsent(t, e.DataRoot, e.StateRoot, opts.ConfigDir, opts.StateDir, opts.TempDir)
}

func TestPrepareRejectsUnsafeIsolationWithoutWrites(t *testing.T) {
	for _, mode := range []string{"relative data", "relative state", "bad data default", "bad state default", "bad config", "bad cache", "engine overlap", "ui overlap", "ui temp overlap", "ui engine overlap", "source overlap", "metadata overlap", "redirect", "file ancestor", "file namespace", "not repository"} {
		t.Run(mode, func(t *testing.T) {
			root, main, _ := repositoryFixture(t)
			isolatedHomes(t, root)
			data, state, source := "", "", main
			switch mode {
			case "relative data":
				data = "relative"
			case "relative state":
				state = "relative"
			case "bad data default":
				t.Setenv("XDG_DATA_HOME", "relative")
			case "bad state default":
				t.Setenv("XDG_STATE_HOME", "relative")
			case "bad config":
				t.Setenv("XDG_CONFIG_HOME", "relative")
			case "bad cache":
				t.Setenv("XDG_CACHE_HOME", "relative")
			case "engine overlap":
				data = filepath.Join(root, "same")
				state = filepath.Join(data, "nested")
			case "ui overlap":
				t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "state"))
			case "ui temp overlap":
				t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "state"))
			case "ui engine overlap":
				data = filepath.Join(root, "state/yggdrasil/git-ui/private")
			case "source overlap":
				t.Setenv("XDG_CONFIG_HOME", main)
			case "metadata overlap":
				t.Setenv("XDG_CACHE_HOME", filepath.Join(main, ".git"))
			case "redirect":
				if err := os.MkdirAll(filepath.Join(root, "config/yggdrasil"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, "legacy-lazygit"), filepath.Join(root, "config/yggdrasil/git-ui")); err != nil {
					t.Fatal(err)
				}
			case "file ancestor":
				file := filepath.Join(root, "file")
				if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("XDG_CACHE_HOME", file)
			case "file namespace":
				if err := os.MkdirAll(filepath.Join(root, "config/yggdrasil"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "config/yggdrasil/git-ui"), []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "not repository":
				source = root
			}
			if _, err := Prepare(source, data, state); err == nil {
				t.Fatal("unsafe preparation accepted")
			}
			assertAbsent(t, filepath.Join(root, "data"), filepath.Join(root, "state"), filepath.Join(root, "cache"), filepath.Join(root, "legacy-lazygit"))
		})
	}
}

func TestRunnerScrubsOnlyLifecycleAttachmentAndRestoresOnReturn(t *testing.T) {
	for _, present := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			name := "absent"
			if present {
				name = "present"
			}
			if fail {
				name += "-error"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv(attachmentKey, "original")
				if !present {
					if err := os.Unsetenv(attachmentKey); err != nil {
						t.Fatal(err)
					}
				}
				for key, value := range map[string]string{"GIT_CONFIG_GLOBAL": "keep-config", "GIT_SSH_COMMAND": "keep-credentials", "GIT_EDITOR": "keep-editor", "OTHER_TEST_ENV": "keep-other"} {
					t.Setenv(key, value)
				}
				sentinel := errors.New("returned UI failure")
				err := runWith(app.EmbeddedOptions{SourceDir: "/source"}, func(opts app.EmbeddedOptions) error {
					if opts.SourceDir != "/source" {
						t.Fatal(opts)
					}
					if _, ok := os.LookupEnv(attachmentKey); ok {
						t.Fatal("lifecycle authority inherited by UI")
					}
					for key, value := range map[string]string{"GIT_CONFIG_GLOBAL": "keep-config", "GIT_SSH_COMMAND": "keep-credentials", "GIT_EDITOR": "keep-editor", "OTHER_TEST_ENV": "keep-other"} {
						if os.Getenv(key) != value {
							t.Fatalf("runner scrubbed %s", key)
						}
					}
					if fail {
						return sentinel
					}
					return nil
				})
				if fail && !errors.Is(err, sentinel) || !fail && err != nil {
					t.Fatal(err)
				}
				value, ok := os.LookupEnv(attachmentKey)
				if ok != present || present && value != "original" {
					t.Fatal("attachment environment not restored")
				}
			})
		}
	}
}

func TestRunnerContextCancellationIsCapturedBeforeSignalCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	err := runWith(app.EmbeddedOptions{Context: ctx}, func(opts app.EmbeddedOptions) error {
		if opts.Context == nil {
			t.Fatal("missing root lifecycle context")
		}
		cancel()
		<-opts.Context.Done()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("explicit cancellation lost", err)
	}
	err = runWith(app.EmbeddedOptions{}, func(opts app.EmbeddedOptions) error {
		if opts.Context == nil || opts.Context.Err() != nil {
			t.Fatal("ordinary quit already cancelled")
		}
		return nil
	})
	if err != nil {
		t.Fatal("signal cleanup turned ordinary quit into cancellation", err)
	}
}
