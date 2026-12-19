//go:build !linux && !darwin

package worktree

import "errors"

func PathIdentity(path string) (string, error) {
	return "", errors.New("filesystem identity unsupported on this platform")
}
