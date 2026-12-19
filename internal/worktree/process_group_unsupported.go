//go:build !linux && !darwin

package worktree

import (
	"os"
	"os/exec"
)

func processGroupSupported() bool { return false }

func configureProcessGroup(_ *exec.Cmd, _ int) bool { return false }

func processGroupExpectedExit(_ *os.ProcessState, _ error, _ byte) bool { return false }
