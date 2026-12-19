//go:build !linux && !darwin

package store

import "os"

// No permission or no-follow approximation on unsupported platforms.
func guardPlatform() error                            { return ErrAttachmentBlocked }
func guardIdentity(os.FileInfo) (string, error)       { return "", ErrAttachmentBlocked }
func guardOwned(os.FileInfo, os.FileMode, bool) error { return ErrAttachmentBlocked }
func guardOpen(string) (*os.File, error)              { return nil, ErrAttachmentBlocked }
