//go:build linux

package capture

import (
	"context"
	"fmt"
	"os"
	"syscall"
)

const platformQualified = true

// Linux O_PATH obtains metadata without invoking a leaf device's open handler.
// It is intentionally not an emulation for other operating systems.
const oPath = 0x200000

const directoryFlags = oPath | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC

// Keep the Linux test entry point while sharing the private capture engine.
func captureLinux(ctx context.Context, selected Selection, approval Approval, settings captureSettings) (Result, error) {
	return captureNative(ctx, selected, approval, settings)
}

func openRootDirectory() (*os.File, error) {
	fd, err := syscall.Open("/", directoryFlags, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	return os.NewFile(uintptr(fd), "source-root"), nil
}

func openDirectory(parent int, name string) (*os.File, error) {
	fd, err := syscall.Openat(parent, name, directoryFlags, 0)
	if err != nil {
		return nil, ErrUnsafe
	}
	return os.NewFile(uintptr(fd), "source-directory"), nil
}

func stat(file *os.File) (nativeState, error) {
	var state syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &state); err != nil {
		return nativeState{}, ErrIO
	}
	return nativeState{
		dev: uint64(state.Dev), ino: state.Ino, links: uint64(state.Nlink), size: state.Size,
		mode: state.Mode, uid: state.Uid, gid: state.Gid,
		mtime: timestamp{sec: int64(state.Mtim.Sec), nsec: int64(state.Mtim.Nsec)},
		ctime: timestamp{sec: int64(state.Ctim.Sec), nsec: int64(state.Ctim.Nsec)},
	}, nil
}

func inspectLeaf(parent *os.File, name string) (metadata *os.File, state nativeState, err error) {
	fd, err := syscall.Openat(int(parent.Fd()), name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nativeState{}, ErrUnsafe
	}
	metadata = os.NewFile(uintptr(fd), "source-metadata")
	state, err = stat(metadata)
	if err != nil {
		if closeErr := metadata.Close(); closeErr != nil {
			return nil, nativeState{}, ErrIO
		}
		return nil, nativeState{}, err
	}
	return metadata, state, nil
}

func openLeafData(ref *leafHandle) (*os.File, error) {
	// Reopen the still-owned O_PATH descriptor through trusted Linux procfs,
	// never the mutable source pathname. A replaced leaf cannot substitute a
	// device or symlink between metadata validation and the data-open.
	fd, err := syscall.Open(fmt.Sprintf("/proc/self/fd/%d", ref.metadata.Fd()), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrIO
	}
	return os.NewFile(uintptr(fd), "source-data"), nil
}
