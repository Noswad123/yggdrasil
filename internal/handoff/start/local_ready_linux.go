//go:build linux

package start

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func readyNativeState(s unix.Stat_t) readyState {
	return readyState{dev: uint64(s.Dev), ino: s.Ino, links: uint64(s.Nlink), size: s.Size,
		mode: s.Mode, uid: s.Uid, gid: s.Gid, mtime: s.Mtim, ctime: s.Ctim}
}

func readyOpenRecord(parent *os.File, name string, expected readyState) (*os.File, error) {
	// Pin metadata without invoking a substituted special-file open handler.
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStorage
	}
	pin := os.NewFile(uintptr(fd), "local-ready-metadata")
	held, err := readyStat(pin)
	if err != nil || held != expected || !held.private(false) {
		_ = pin.Close()
		return nil, ErrStorage
	}
	fd, err = unix.Open(fmt.Sprintf("/proc/self/fd/%d", pin.Fd()), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	closeErr := pin.Close()
	if err != nil {
		return nil, ErrStorage
	}
	file := os.NewFile(uintptr(fd), "local-ready-record")
	if closeErr != nil {
		_ = file.Close()
		return nil, ErrStorage
	}
	return file, nil
}
