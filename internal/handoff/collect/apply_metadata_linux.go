package collect

import (
	"bytes"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func applyFSMetadata(f *os.File, before recoveryState, directory bool) error {
	n, err := unix.Flistxattr(int(f.Fd()), nil)
	if err != nil || n < 0 || n > 64<<10 {
		return errors.Join(ErrApplyMetadata, err)
	}
	if n != 0 {
		if !directory {
			return ErrApplyMetadata
		}
		b := make([]byte, n)
		got, e := unix.Flistxattr(int(f.Fd()), b)
		if e != nil || got != n {
			return errors.Join(ErrApplyMetadata, e)
		}
		if b[len(b)-1] != 0 {
			return ErrApplyMetadata
		}
		for _, name := range bytes.Split(b[:len(b)-1], []byte{0}) {
			// Only inert user attributes on directories are retained. ACLs,
			// security labels/capabilities and unknown privileged namespaces
			// cannot silently become inherited stage metadata.
			if !bytes.HasPrefix(name, []byte("user.")) {
				return ErrApplyMetadata
			}
		}
	}
	flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	// No supported proof is not proof of empty flags. ENOTTY/ENOTSUP fail closed.
	// EXTENTS is storage layout, not security metadata. All other flags refuse.
	if err != nil || flags & ^int(0x00080000) != 0 {
		return errors.Join(ErrApplyMetadata, err)
	}
	after, err := recoveryStat(f)
	if err != nil || before != after {
		return errors.Join(ErrApplyMetadata, err)
	}
	return nil
}
