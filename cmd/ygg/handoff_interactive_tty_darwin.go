package main

import "golang.org/x/sys/unix"

// IoctlGetTermios uses the native libSystem wrapper on Darwin.
func handoffInteractiveTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TIOCGETA)
	return err == nil
}
