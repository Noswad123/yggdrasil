//go:build linux || darwin

package worktree

import (
	"os"
	"os/exec"
	"syscall"
)

func processGroupSupported() bool { return true }

func configureProcessGroup(cmd *exec.Cmd, pid int) bool {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = pid
	return true
}

func processGroupExpectedExit(state *os.ProcessState, err error, mode byte) bool {
	if state == nil {
		return false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		return false
	}
	switch mode {
	case processAnchorRelease:
		return err == nil && status.Exited() && status.ExitStatus() == 0
	case processAnchorTerminate:
		return status.Signaled() && status.Signal() == syscall.SIGKILL
	default:
		return false
	}
}
