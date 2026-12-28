package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"

	appTypes "github.com/jesseduffield/lazygit/pkg/app/types"
	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/logs"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

type EmbeddedOptions struct {
	Context   context.Context
	SourceDir string
	ConfigDir string
	StateDir  string
	TempDir   string
	Version   string
	Worktrees worktreebackend.Backend
}

var embeddedRunning atomic.Bool

// RunEmbedded owns the terminal and process cwd for the duration of one UI. The
// caller must not run another TUI or change process cwd/environment concurrently.
// Unlike Start and the static Run wrapper, all setup/run errors return to the host.
func RunEmbedded(opts EmbeddedOptions) (result error) {
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	if !embeddedRunning.CompareAndSwap(false, true) {
		return errors.New("an embedded Git UI is already running")
	}
	defer embeddedRunning.Store(false)
	if err := validateEmbeddedOptions(opts); err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// Switching repositories changes these same variables. Keep ordinary Git
	// config, credentials, hooks, and signing environment intact.
	locationKeys := []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"}
	previous := make(map[string]*string, len(locationKeys))
	for _, key := range locationKeys {
		if value, ok := os.LookupEnv(key); ok {
			previous[key] = &value
		}
	}
	defer func() {
		result = errors.Join(result, os.Chdir(cwd))
		for _, key := range locationKeys {
			if value := previous[key]; value != nil {
				result = errors.Join(result, os.Setenv(key, *value))
			} else {
				result = errors.Join(result, os.Unsetenv(key))
			}
		}
	}()
	for _, key := range locationKeys {
		if err := os.Unsetenv(key); err != nil {
			return err
		}
	}
	if err := os.Chdir(opts.SourceDir); err != nil {
		return err
	}
	// Validate through the shared authority before any configuration/state writes.
	if opts.Worktrees == nil {
		return errors.New("embedded Git UI requires a worktree backend")
	}
	if _, err := opts.Worktrees.List(opts.Context, opts.SourceDir); err != nil {
		return err
	}
	if err := os.MkdirAll(opts.TempDir, 0o700); err != nil {
		return err
	}
	tempDir, err := os.MkdirTemp(opts.TempDir, "git-ui-*")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(tempDir)) }()
	appConfig, err := config.NewEmbeddedConfig(opts.ConfigDir, opts.StateDir, tempDir, opts.Version)
	if err != nil {
		return err
	}
	cmn, err := NewCommon(appConfig, logs.NewProductionLogger())
	if err != nil {
		return err
	}
	cmn.Embedded = &worktreebackend.Services{Worktrees: opts.Worktrees, Context: opts.Context}
	if lifecycle, ok := opts.Worktrees.(worktreebackend.Lifecycle); ok {
		cmn.Embedded.Lifecycle = worktreebackend.NewSession(opts.Context, lifecycle)
		defer func() {
			cmn.Embedded.Lifecycle.CloseAdmission()
			cmn.Embedded.Lifecycle.Wait()
			result = errors.Join(result, cmn.Embedded.Lifecycle.Err())
		}()
	}
	app, err := NewApp(appConfig, nil, "", cmn)
	if app != nil {
		defer func() { result = errors.Join(result, app.Close()) }()
	}
	if err != nil {
		return err
	}
	return app.Run(appTypes.StartArgs{})
}

func validateEmbeddedOptions(opts EmbeddedOptions) error {
	for _, path := range []string{opts.SourceDir, opts.ConfigDir, opts.StateDir, opts.TempDir} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("embedded Git UI requires absolute paths: %q", path)
		}
	}
	info, err := os.Stat(opts.SourceDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("embedded source is not a directory")
	}
	cmd := exec.Command("git", "-C", opts.SourceDir, "rev-parse", "--is-inside-work-tree", "--is-bare-repository")
	cmd.Env = []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("invalid embedded Git checkout: %w", err)
	}
	fields := strings.Fields(string(output))
	if len(fields) != 2 || fields[0] != "true" || fields[1] != "false" {
		return errors.New("embedded Git UI requires an existing non-bare checkout")
	}
	return nil
}
