//go:build linux || darwin

package worktree

import (
	"fmt"
	"os"
	"syscall"
)

func secureIdentity(info os.FileInfo) (string, error) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ErrStateBlocked
	}
	return fmt.Sprintf("%x:%x:%x", s.Dev, s.Ino, uint32(s.Mode)&syscall.S_IFMT), nil
}

func secureMetadata(info os.FileInfo, dir bool) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok || s.Uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return info.IsDir() && info.Mode() == os.ModeDir|0700
	}
	return info.Mode().IsRegular() && info.Mode() == 0600 && s.Nlink == 1
}

func secureOpen(path string, dir bool) (*os.File, error) {
	flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	if dir {
		flags |= syscall.O_DIRECTORY
	}
	fd, err := syscall.Open(path, flags, 0)
	if err != nil {
		return nil, ErrStateBlocked
	}
	return os.NewFile(uintptr(fd), path), nil
}
