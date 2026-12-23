//go:build darwin

package capture

import (
	"os"

	"golang.org/x/sys/unix"
)

func pathStatAt(parent *os.File, name string) (nativeState, error) {
	var state unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &state, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nativeState{}, err
	}
	return darwinState(state), nil
}

func observeOpenDirectory(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "observation-directory"), nil
}
