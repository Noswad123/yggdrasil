package collect

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func (s *recoveryStore) openRecoveryData(leaf recoveryLeaf) (*os.File, error) {
	fd, e := unix.Openat(int(leaf.parent.Fd()), leaf.name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	path := s.own(fd, "recovery-metadata")
	held, e := recoveryStat(path)
	if e != nil || held != leaf.state || !held.privateFile(held.size) {
		return nil, errors.Join(ErrRecovery, s.close(path))
	}
	if e = s.private(path, held); e != nil {
		return nil, errors.Join(e, s.close(path))
	}
	// This is our own proc descriptor link, not a caller-controlled pathname.
	fd, e = unix.Open(fmt.Sprintf("/proc/self/fd/%d", path.Fd()), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	ce := s.close(path)
	if e != nil {
		return nil, errors.Join(e, ce)
	}
	f := s.own(fd, "recovery-data")
	if ce != nil {
		return nil, errors.Join(ce, s.close(f))
	}
	return f, nil
}
