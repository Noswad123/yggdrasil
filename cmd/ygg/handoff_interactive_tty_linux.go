package main

import "golang.org/x/sys/unix"

// The descriptor is borrowed from the caller's owned /dev/tty file.
func handoffInteractiveTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	return err == nil
}
