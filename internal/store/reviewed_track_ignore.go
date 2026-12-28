package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"

	"yggdrasil/internal/hookbridge"
)

// GIT_CONFIG_GLOBAL=/dev/null does not disable Git's default XDG/HOME ignore
// file. That unreviewed dependency is deliberately excluded from ALL reviewed
// Track ignore probes, while repository .gitignore and info/exclude still apply.
const reviewedTrackExcludesConfig = "core.excludesFile=" + os.DevNull

// Unlike guardBudget.gitRun, this fixed query must retain stdout on exit 1 to
// validate --non-matching's four-field protocol. Resource/output accounting and
// environment scrubbing use the SAME guard and inherited cancellation ceiling.
func trackIgnoreEligible(g *guardBudget, m *Manager, path string) error {
	if err := g.spend(1); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	args := []string{"--no-optional-locks", "-c", "core.hooksPath=" + os.DevNull,
		"-c", reviewedTrackExcludesConfig,
		"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false",
		"-c", "core.attributesFile=" + os.DevNull, "-c", "core.pager=cat",
		"-c", "protocol.allow=never", "-c", "core.quotePath=false",
		"-c", "core.bare=false", "--work-tree=" + m.worktree, "--git-dir=" + m.guardAdmin,
		"check-ignore", "-v", "-z", "--non-matching", "--no-index", "--stdin"}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = m.worktree
	// Git requires --stdin with -z. One literal NUL-terminated candidate keeps
	// the requested verbose protocol without pathspec/shell interpretation.
	cmd.Stdin = bytes.NewReader(append([]byte(path), 0))
	cmd.Env = hookbridge.Scrub(append(gitEnvironment(), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"))
	cmd.WaitDelay = 100 * time.Millisecond
	var out bytes.Buffer
	probe := 0
	var mu sync.Mutex
	cmd.Stdout = guardOutput{g: g, probe: &probe, cancel: cancel, out: &out, mu: &mu}
	cmd.Stderr = guardOutput{g: g, probe: &probe, cancel: cancel, mu: &mu}
	err := cmd.Run()
	if e := g.spend(0); e != nil {
		return e
	}
	exit := 0
	if err != nil {
		var code *exec.ExitError
		if !errors.As(err, &code) || code.ExitCode() != 1 {
			return ErrAttachmentBlocked
		}
		exit = 1
	}
	return trackIgnoreRecord(out.Bytes(), path, exit)
}
