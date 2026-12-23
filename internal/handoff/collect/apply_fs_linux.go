package collect

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Pin the type before invoking any leaf data-open handler. Only our still-owned
// typed O_PATH descriptor is reopened through procfs, never a source pathname.
func applyFSData(s *applyFS, parent *os.File, name string, want recoveryState) (_ *os.File, err error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	pin := s.own(fd, "apply-type-pin")
	defer func() { err = errors.Join(err, s.close(pin)) }()
	st, err := recoveryStat(pin)
	if err != nil || st != want || !applyFSRegular(st) {
		return nil, ErrApplyMetadata
	}
	fd, err = unix.Open(fmt.Sprintf("/proc/self/fd/%d", pin.Fd()), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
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
