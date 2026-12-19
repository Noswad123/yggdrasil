//go:build !linux && !darwin

package worktree

import "os/exec"

func configureCreateCancellation(*exec.Cmd) bool { return false }
