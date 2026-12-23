package collect

import (
	"os"

	"golang.org/x/sys/unix"
)

func (s *recoveryStore) openRecoveryData(leaf recoveryLeaf) (*os.File, error) {
	before, e := recoveryNamed(leaf.parent, leaf.name)
	if e != nil || before != leaf.state || !before.privateFile(before.size) {
		return nil, ErrRecovery
	}
	fd, e := unix.Openat(int(leaf.parent.Fd()), leaf.name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	return s.own(fd, "recovery-data"), nil
}
