//go:build !linux && !darwin

package worktree

import "os"

func secureIdentity(os.FileInfo) (string, error) { return "", ErrStateBlocked }
func secureMetadata(os.FileInfo, bool) bool      { return false }
func secureOpen(string, bool) (*os.File, error)  { return nil, ErrStateBlocked }
