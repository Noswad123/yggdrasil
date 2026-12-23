//go:build linux

package main

import (
	"os"
	"runtime"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/destination"
)

func nativePlatform() (platform, error) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return platform{}, destination.ErrUnsupported
	}
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return platform{}, err
	}
	var release []byte
	for _, c := range u.Release {
		if c == 0 {
			break
		}
		release = append(release, byte(c))
	}
	return platform{OS: runtime.GOOS, Arch: runtime.GOARCH, Kernel: string(release), UID: uint32(os.Getuid()), EUID: uint32(os.Geteuid())}, nil
}

func bundleEUID() uint32 { return uint32(os.Geteuid()) }

func bundleOpenAt(parent *os.File, name string, directory bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd := unix.AT_FDCWD
	if parent != nil {
		fd = int(parent.Fd())
	}
	n, err := unix.Openat(fd, name, flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(n), name), nil
}

func bundleStat(f *os.File) (bundleStamp, error) {
	var s unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &s); err != nil {
		return bundleStamp{}, err
	}
	return bundleStamp{Dev: uint64(s.Dev), Ino: uint64(s.Ino), UID: s.Uid, GID: s.Gid, Mode: s.Mode, Links: uint64(s.Nlink), Size: s.Size, MtimeSec: int64(s.Mtim.Sec), MtimeNS: int64(s.Mtim.Nsec), CtimeSec: int64(s.Ctim.Sec), CtimeNS: int64(s.Ctim.Nsec)}, nil
}

func bundleSelf() (*os.File, error) {
	// This is the sole intentional symlink traversal: the kernel's own current
	// image, never argv[0], PATH, or another process's proc entry.
	return os.Open("/proc/self/exe")
}
