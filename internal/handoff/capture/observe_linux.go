//go:build linux

package capture

import (
	"os"

	"golang.org/x/sys/unix"
)

// pathStatAt preserves errno. Only its exact ENOENT can establish absence.
func pathStatAt(parent *os.File, name string) (nativeState, error) {
	var state unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &state, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nativeState{}, err
	}
	return nativeState{
		dev: uint64(state.Dev), ino: state.Ino, links: uint64(state.Nlink), size: state.Size,
		mode: state.Mode, uid: state.Uid, gid: state.Gid,
		mtime: timestamp{sec: int64(state.Mtim.Sec), nsec: int64(state.Mtim.Nsec)},
		ctime: timestamp{sec: int64(state.Ctim.Sec), nsec: int64(state.Ctim.Nsec)},
	}, nil
}

func observeOpenDirectory(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "observation-directory"), nil
}
