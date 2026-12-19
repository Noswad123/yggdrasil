//go:build linux || darwin

package worktree

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// PathIdentity identifies a physical filesystem object, excluding mutable times.
func PathIdentity(path string) (string, error) {
	p, err := CanonicalPath(path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", errors.New("cannot identify path")
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("filesystem identity unavailable")
	}
	return fmt.Sprintf("%x:%x:%x", s.Dev, s.Ino, uint32(s.Mode)&syscall.S_IFMT), nil
}
