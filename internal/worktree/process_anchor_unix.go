//go:build linux || darwin

package worktree

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

func runProcessAnchor() int {
	control := os.NewFile(3, "process-anchor-control")
	if control == nil {
		return 2
	}
	defer control.Close()
	ready := os.NewFile(4, "process-anchor-ready")
	if ready == nil {
		return 2
	}
	defer ready.Close()

	controlInfo, err := control.Stat()
	if err != nil || controlInfo.Mode()&os.ModeType != os.ModeNamedPipe {
		return 2
	}
	readyInfo, err := ready.Stat()
	if err != nil || readyInfo.Mode()&os.ModeType != os.ModeNamedPipe || os.SameFile(controlInfo, readyInfo) {
		return 2
	}
	controlFlags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 3, syscall.F_GETFL, 0)
	if errno != 0 || controlFlags&syscall.O_ACCMODE != syscall.O_RDONLY {
		return 2
	}
	readyFlags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 4, syscall.F_GETFL, 0)
	if errno != 0 || readyFlags&syscall.O_ACCMODE != syscall.O_WRONLY {
		return 2
	}
	ownPID := os.Getpid()
	if ownPID <= 1 || syscall.Getpgrp() != ownPID {
		return 2
	}

	// Survive our own TERM so the group leader pins its PGID until KILL.
	signal.Ignore(syscall.SIGTERM)
	n, writeErr := ready.Write([]byte{processAnchorReady})
	closeErr := ready.Close()
	if writeErr == nil && n == 1 && closeErr == nil {
		var command [1]byte
		n, err = control.Read(command[:])
		if err == nil && n == 1 && command[0] == processAnchorRelease {
			return 0
		}
		// T, EOF, read errors, and all other bytes request termination. EOF on
		// parent death is best-effort only, not complete descendant containment:
		// inherited writers can delay EOF and descendants can leave the group.
	}

	// Readiness failure also fails closed, but only after validating all startup
	// inputs and our own identity. Never accept a caller-supplied signal target.
	_ = syscall.Kill(-ownPID, syscall.SIGTERM)
	time.Sleep(createTerminationGrace)
	_ = syscall.Kill(-ownPID, syscall.SIGKILL)
	return 2 // Reached only if self-KILL failed; readiness was not guaranteed.
}
