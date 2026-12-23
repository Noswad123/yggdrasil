//go:build darwin

package capture

import (
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// The owner selected public API enablement after the exact private engine passed
// reviewed native arm64/APFS fixtures. Intel is still compile-only and fails
// closed. This architecture gate is not a profile/approval or a claim that every
// Mac/filesystem is qualified; Capture still requires fresh exact local approval.
const platformQualified = runtime.GOARCH == "arm64"

const directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

func openRootDirectory() (*os.File, error) {
	fd, err := unix.Open("/", directoryFlags, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	return os.NewFile(uintptr(fd), "source-root"), nil
}

func openDirectory(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, directoryFlags, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	return os.NewFile(uintptr(fd), "source-directory"), nil
}

func darwinState(state unix.Stat_t) nativeState {
	return nativeState{
		dev: uint64(uint32(state.Dev)), ino: state.Ino, links: uint64(state.Nlink), size: state.Size,
		mode: uint32(state.Mode), uid: state.Uid, gid: state.Gid,
		mtime: timestamp{sec: state.Mtim.Sec, nsec: state.Mtim.Nsec},
		ctime: timestamp{sec: state.Ctim.Sec, nsec: state.Ctim.Nsec},
	}
}

func stat(file *os.File) (nativeState, error) {
	var state unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &state); err != nil {
		return nativeState{}, ErrIO
	}
	return darwinState(state), nil
}

func inspectLeaf(parent *os.File, name string) (*os.File, nativeState, error) {
	var state unix.Stat_t
	// Inspect without opening a leaf data handle. The shared regular/UID/GID/
	// mode/link/device checks reject static special leaves before openLeafData.
	if err := unix.Fstatat(int(parent.Fd()), name, &state, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nativeState{}, ErrUnsafe
	}
	return nil, darwinState(state), nil
}

func openLeafData(ref *leafHandle) (*os.File, error) {
	// Darwin has no Linux O_PATH/procfs equivalent here. The parent descriptor
	// remains anchored, but the final name can change after Fstatat. The common
	// engine verifies the opened descriptor's complete state BEFORE reading.
	// A noncooperating special-file substitution can invoke an open handler
	// before refusal; O_NONBLOCK does not eliminate that side effect. This is
	// scoped to owned, quiescent ordinary source trees, NOT Linux-equivalent
	// pre-open-handler exclusion or a hostile-directory sandbox.
	fd, err := unix.Openat(int(ref.parent.Fd()), ref.name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	return os.NewFile(uintptr(fd), "source-data"), nil
}
