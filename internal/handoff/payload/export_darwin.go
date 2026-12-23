//go:build darwin

package payload

import (
	"os"

	"golang.org/x/sys/unix"
)

func exportNativeState(s unix.Stat_t) exportState {
	return exportState{dev: uint64(uint32(s.Dev)), ino: s.Ino, links: uint64(s.Nlink), size: s.Size, mode: uint32(s.Mode), uid: s.Uid, gid: s.Gid, mtime: s.Mtim, ctime: s.Ctim}
}

func exportPin(parent *os.File, name string) (*os.File, exportState, error) {
	state, err := exportNamed(parent, name)
	return nil, state, err
}

// Darwin has no Linux-equivalent O_PATH reopen here. Fstatat validates a static
// leaf before Openat; the common engine compares ALL opened metadata before read.
// A noncooperating substitution in that window could invoke a special-file open
// handler before refusal. O_NONBLOCK is not handler exclusion. This backend is
// only for private quiescent snapshots with stable cooperating ancestors.
func exportData(leaf *exportLeaf, _ *os.File) (*os.File, error) {
	fd, err := unix.Openat(int(leaf.parent.Fd()), leaf.name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "retained-data"), nil
}
