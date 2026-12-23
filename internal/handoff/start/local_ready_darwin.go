//go:build darwin

package start

import (
	"os"

	"golang.org/x/sys/unix"
)

func readyNativeState(s unix.Stat_t) readyState {
	return readyState{dev: uint64(uint32(s.Dev)), ino: s.Ino, links: uint64(s.Nlink), size: s.Size,
		mode: uint32(s.Mode), uid: s.Uid, gid: s.Gid, mtime: s.Mtim, ctime: s.Ctim}
}

func readyOpenRecord(parent *os.File, name string, expected readyState) (*os.File, error) {
	// Darwin has no O_PATH equivalent here. Reject static special files before
	// open and compare opened metadata before read. Stable cooperating writers
	// are required: NONBLOCK is not a hostile device-open-handler sandbox.
	before, err := readyNamed(parent, name)
	if err != nil || before != expected || !before.private(false) {
		return nil, ErrStorage
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStorage
	}
	return os.NewFile(uintptr(fd), "local-ready-record"), nil
}
