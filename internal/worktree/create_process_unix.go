//go:build linux || darwin

package worktree

import (
	"os/exec"
	"syscall"
)

func configureCreateCancellation(cmd *exec.Cmd) bool {
	// Signal only the actual owned Process object. Never guess a PGID after
	// reaping. WaitDelay escalates for the direct child, not an entire tree.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	return true
}
