package gitui

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/jesseduffield/lazygit/pkg/app"
	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/worktree"
)

const attachmentKey = hookbridge.EnvKey

// Prepare freezes engine roots and isolated UI paths before the embedded app can
// change cwd or environment. It only reads; it never initializes a private store.
func Prepare(source, dataRoot, stateRoot string) (app.EmbeddedOptions, error) {
	var opts app.EmbeddedOptions
	home, err := os.UserHomeDir()
	if err != nil {
		return opts, err
	}
	xdg := func(key, fallback string) (string, error) {
		root := os.Getenv(key)
		if root == "" {
			root = filepath.Join(home, fallback)
		}
		if !text(root, worktree.MaxPathBytes, true) || !filepath.IsAbs(root) {
			return "", errors.New(key + " must be a bounded absolute path")
		}
		return canonicalDirectory(root)
	}
	if dataRoot == "" {
		base, err := xdg("XDG_DATA_HOME", ".local/share")
		if err != nil {
			return opts, err
		}
		dataRoot = filepath.Join(base, "yggdrasil", "repos")
	}
	if stateRoot == "" {
		base, err := xdg("XDG_STATE_HOME", ".local/state")
		if err != nil {
			return opts, err
		}
		stateRoot = filepath.Join(base, "yggdrasil", "worktrees")
	}
	roots := []*string{&dataRoot, &stateRoot}
	for _, root := range roots {
		if !text(*root, worktree.MaxPathBytes, true) || !filepath.IsAbs(*root) {
			return opts, errors.New("engine roots must be bounded absolute paths")
		}
		*root, err = canonicalDirectory(*root)
		if err != nil {
			return opts, err
		}
	}
	if overlaps(dataRoot, stateRoot) {
		return opts, errors.New("overlapping engine roots")
	}
	for _, entry := range []struct {
		key, fallback string
		target        *string
		suffix        string
	}{
		{"XDG_CONFIG_HOME", ".config", &opts.ConfigDir, ""},
		{"XDG_STATE_HOME", ".local/state", &opts.StateDir, ""},
		{"XDG_CACHE_HOME", ".cache", &opts.TempDir, "tmp"},
	} {
		base, err := xdg(entry.key, entry.fallback)
		if err != nil {
			return opts, err
		}
		expected := filepath.Join(base, "yggdrasil", "git-ui", entry.suffix)
		resolved, err := canonicalDirectory(expected)
		if err != nil || resolved != expected || !path(resolved) {
			return opts, errors.New("UI namespace must not redirect through symlinks")
		}
		*entry.target = resolved
	}
	all := []string{dataRoot, stateRoot, opts.ConfigDir, opts.StateDir, opts.TempDir}
	for i, a := range all {
		for _, b := range all[i+1:] {
			if overlaps(a, b) {
				return opts, errors.New("UI and engine roots must be safely isolated")
			}
		}
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return opts, err
	}
	backend := NewBackend(worktree.Engine{DataRoot: dataRoot, StateRoot: stateRoot}, nil)
	backend.protectedUIRoots = []string{opts.ConfigDir, opts.StateDir, opts.TempDir}
	inventory, err := backend.List(context.Background(), source)
	if err != nil {
		return opts, err
	}
	protected := []string{inventory.CommonDir}
	for _, c := range inventory.Checkouts {
		protected = append(protected, c.Path)
	}
	for _, root := range all {
		for _, p := range protected {
			if overlaps(root, p) {
				return opts, errors.New("Git UI roots must be outside repository checkouts and Git metadata")
			}
		}
	}
	opts.SourceDir, opts.Worktrees, opts.Version = inventory.SourceDir, backend, "yggdrasil (lazygit v0.68.0)"
	return opts, nil
}

func canonicalDirectory(root string) (string, error) {
	resolved, err := worktree.CanonicalPath(root)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err == nil && !info.IsDir() {
		return "", errors.New("Git UI root must be a directory")
	}
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return resolved, nil
}

func overlaps(a, b string) bool {
	within := func(root, p string) bool {
		rel, err := filepath.Rel(root, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return within(a, b) || within(b, a)
}

// Run calls the returning embedded entry point, not upstream's global CLI.
// Like RunEmbedded, it owns process environment for its whole duration.
func Run(opts app.EmbeddedOptions) error { return runWith(opts, app.RunEmbedded) }

func runWith(opts app.EmbeddedOptions, run func(app.EmbeddedOptions) error) (result error) {
	parent := opts.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, gitUISignals()...)
	defer stop()
	opts.Context = ctx
	previous, present := os.LookupEnv(attachmentKey)
	if err := os.Unsetenv(attachmentKey); err != nil {
		return err
	}
	defer func() {
		if present {
			result = errors.Join(result, os.Setenv(attachmentKey, previous))
		} else {
			result = errors.Join(result, os.Unsetenv(attachmentKey))
		}
	}()
	result = run(opts)
	// RunEmbedded joins session workers before returning. Capture cancellation
	// while handlers are still active; stop itself cancels an ordinary quit.
	return errors.Join(result, ctx.Err())
}
