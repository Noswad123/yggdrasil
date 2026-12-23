package collect

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func applyFSMetadata(f *os.File, before recoveryState, directory bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil || recoveryNative(st) != before || st.Flags != 0 {
		return errors.Join(ErrApplyMetadata, err)
	}
	if !directory {
		n, err := unix.Flistxattr(int(f.Fd()), nil)
		if err != nil || n != 0 {
			return errors.Join(ErrApplyMetadata, err)
		}
	}
	err := privacyDarwinQuery(f, func(st unix.Stat_t) error {
		if recoveryNative(st) != before || st.Flags != 0 || before.ino == 0 || before.links == 0 || !(directory && applyFSDirectory(before, false) || !directory && applyFSRegular(before)) {
			return ErrApplyMetadata
		}
		return nil
	})
	after, e := recoveryStat(f)
	if err != nil || e != nil || after != before {
		return errors.Join(ErrApplyMetadata, err, e)
	}
	return nil
}
