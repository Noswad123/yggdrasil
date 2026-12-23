package collect

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Like Capture, Darwin has a cooperative precheck/open window, not Linux's
// O_PATH pin. Recheck the complete native state before reading any bytes.
func applyFSData(s *applyFS, parent *os.File, name string, want recoveryState) (*os.File, error) {
	st, err := recoveryNamed(parent, name)
	if err != nil || st != want || !applyFSRegular(st) {
		return nil, ErrApplyMetadata
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := s.own(fd, "apply-data")
	st, err = recoveryStat(f)
	if err != nil || st != want {
		return nil, errors.Join(ErrConflict, s.close(f))
	}
	return f, nil
}
