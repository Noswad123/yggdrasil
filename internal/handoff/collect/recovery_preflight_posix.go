//go:build linux || darwin

package collect

import (
	"context"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Read-only traversal uses the very same descriptor privacy proof as Retain.
// No namespace creation, permission repair, adoption or retained stream occurs.
func preflightRemoteRecovery(ctx context.Context, root, captureID string) error {
	return preflightRemoteRecoveryIO(ctx, root, captureID, recoveryDefaultIO())
}

func preflightRemoteRecoveryIO(ctx context.Context, root, captureID string, ops recoveryIO) (err error) {
	if ctx == nil || !collectUUID.MatchString(captureID) {
		return ErrRequest
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	s := &recoveryStore{ctx: ctx, ops: ops, owned: map[*os.File]bool{}}
	defer func() {
		// Check the whole live chain before closing any member. Afterwards close
		// every owned descriptor, even if validation or an earlier close failed.
		if len(s.dirs) > 0 {
			err = errors.Join(err, s.checkDirs(false))
		}
		s.dirs = nil
		err = errors.Join(err, s.closeAll())
	}()
	f, e := s.openRoot(root)
	if e != nil {
		return errors.Join(ErrStorage, e)
	}
	for _, name := range []string{"collect-" + captureID, "capture-" + captureID} {
		_, e = recoveryNamed(f, name)
		if e == nil {
			return ErrRecoveryExists
		}
		if !errors.Is(e, unix.ENOENT) {
			return ErrStorage
		}
	}
	// Match Retain's root-entry cap before contacting the source. Read names
	// only, with the same bound; Retain still rechecks before creating anything.
	entries, readErr := f.Readdirnames(129)
	if readErr != nil && readErr != io.EOF {
		return errors.Join(ErrRecovery, readErr)
	}
	if len(entries) >= 128 {
		return ErrRecovery
	}
	return s.checkDirs(false)
}
