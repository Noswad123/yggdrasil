//go:build linux || darwin

package store

import (
	"fmt"
	"os"
	"syscall"
)

func guardIdentity(st os.FileInfo) (string, error) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ErrAttachmentBlocked
	}
	return fmt.Sprintf("%x:%x:%x", s.Dev, s.Ino, uint32(s.Mode)&syscall.S_IFMT), nil
}

func guardOwned(st os.FileInfo, mode os.FileMode, single bool) error {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok || s.Uid != uint32(os.Geteuid()) || st.Mode().Perm() != mode || st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || single && s.Nlink != 1 {
		return ErrAttachmentBlocked
	}
	return nil
}

func guardOpen(p string) (*os.File, error) {
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), p), nil
}

func guardPlatform() error { return nil }
