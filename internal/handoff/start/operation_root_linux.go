package start

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
)

type rootFilesystemIdentity struct {
	Device uint64
	Type   int64
	ID     unix.Fsid
	Flags  int64
}

func rootFilesystem(f *os.File) (rootFilesystemIdentity, error) {
	var fs unix.Statfs_t
	var st unix.Stat_t
	if unix.Fstatfs(int(f.Fd()), &fs) != nil || unix.Fstat(int(f.Fd()), &st) != nil || fs.Flags&unix.ST_RDONLY != 0 {
		return rootFilesystemIdentity{}, ErrStorage
	}
	return rootFilesystemIdentity{Device: uint64(st.Dev), Type: int64(fs.Type), ID: fs.Fsid, Flags: int64(fs.Flags)}, nil
}

func rootPrivacy(f *os.File, _ bool) error {
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		_, err := unix.Fgetxattr(int(f.Fd()), name, nil)
		if !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP) {
			return ErrStorage
		}
	}
	// ACL absence alone says nothing about immutable/append/inherited flags.
	flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err != nil {
		return ErrStorage
	}
	// Known layout, compression, backup, atime and sync policy flags do not
	// grant access. Refuse everything else, including immutable/append and
	// unknown security policy. Inheritance of these flags is still rechecked.
	const benign = 0x00080000 | 0x20000000 | 0x00000004 | 0x00000400 | 0x00800000 | 0x00000040 | 0x00000080 | 0x00000008 | 0x00010000 | 0x00020000
	if flags & ^int(benign) != 0 {
		return ErrStorage
	}
	return nil
}
