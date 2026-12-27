package start

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

type rootFilesystemIdentity struct {
	Device uint64
	Type   uint32
	ID     unix.Fsid
	Flags  uint32
}

func rootFilesystem(f *os.File) (rootFilesystemIdentity, error) {
	var fs unix.Statfs_t
	var st unix.Stat_t
	if unix.Fstatfs(int(f.Fd()), &fs) != nil || unix.Fstat(int(f.Fd()), &st) != nil || fs.Flags&unix.MNT_RDONLY != 0 {
		return rootFilesystemIdentity{}, ErrStorage
	}
	return rootFilesystemIdentity{Device: uint64(st.Dev), Type: fs.Type, ID: fs.Fsid, Flags: fs.Flags}, nil
}

// Same libSystem C-call/address trampoline ABI as x/sys/unix on Darwin arm64.
// No raw traps, alternate stat layouts, or mode-only fallback.
//
//go:linkname rootPrivacySyscall6 syscall.syscall6
//go:uintptrescapes
func rootPrivacySyscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err unix.Errno)

var rootPrivacyFgetattrlistAddr uintptr
var rootPrivacyFilesecInitAddr uintptr
var rootPrivacyFstatxAddr uintptr
var rootPrivacyFilesecQueryAddr uintptr
var rootPrivacyFilesecFreeAddr uintptr

//go:cgo_import_dynamic root_privacy_libc_fgetattrlist fgetattrlist "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic root_privacy_libc_filesec_init filesec_init "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic root_privacy_libc_fstatx_np fstatx_np "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic root_privacy_libc_filesec_query_property filesec_query_property "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic root_privacy_libc_filesec_free filesec_free "/usr/lib/libSystem.B.dylib"

func rootPrivacy(f *os.File, private bool) error {
	var before, acquired, after unix.Stat_t
	if unix.Fstat(int(f.Fd()), &before) != nil || !rootDarwinFlagsSafe(before.Flags) ||
		!rootTrusted(RootDirectoryIdentity{Device: uint64(before.Dev), Inode: before.Ino, UID: before.Uid, Mode: uint32(before.Mode)}, false, private) {
		return ErrStorage
	}
	err := rootDarwinFilesec(rootDarwinFilesecOps{
		init: func() uintptr {
			p, _, _ := rootPrivacySyscall6(rootPrivacyFilesecInitAddr, 0, 0, 0, 0, 0, 0)
			return p // NULL is failure even without errno.
		},
		stat: func(p uintptr) error {
			// arm64 has only 64-bit inodes: plain fstatx_np takes the same
			// unix.Stat_t as plain fstat. This is not the amd64 stat ABI.
			r, _, errno := rootPrivacySyscall6(rootPrivacyFstatxAddr, f.Fd(), uintptr(unsafe.Pointer(&acquired)), p, 0, 0, 0)
			runtime.KeepAlive(f)
			runtime.KeepAlive(&acquired)
			if int32(r) != 0 || errno != 0 || acquired != before {
				return ErrStorage
			}
			return nil
		},
		query: func(p uintptr, property int32, valid *int32) error {
			r, _, errno := rootPrivacySyscall6(rootPrivacyFilesecQueryAddr, p, uintptr(property), uintptr(unsafe.Pointer(valid)), 0, 0, 0)
			runtime.KeepAlive(valid)
			if int32(r) != 0 || errno != 0 {
				return ErrStorage
			}
			return nil
		},
		free: func(p uintptr) {
			rootPrivacySyscall6(rootPrivacyFilesecFreeAddr, p, 0, 0, 0, 0, 0)
		},
		strict: func() error {
			a := unix.Attrlist{Bitmapcount: 5, Commonattr: rootDarwinAttrs}
			var b [16 << 10]byte
			r, _, errno := rootPrivacySyscall6(rootPrivacyFgetattrlistAddr, f.Fd(), uintptr(unsafe.Pointer(&a)), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0)
			runtime.KeepAlive(f)
			runtime.KeepAlive(&a)
			runtime.KeepAlive(&b)
			if int32(r) != 0 || errno != 0 {
				return ErrStorage
			}
			return rootDarwinACLPrivacy(b[:], private)
		},
	})
	// Full stat equality brackets both filesec and getattrlist acquisition,
	// including UID/GID/mode/flags/dev/inode and change timestamps. A racing
	// metadata change is refusal, never a reason to retry or repair permissions.
	if err != nil || unix.Fstat(int(f.Fd()), &after) != nil || after != before || after != acquired {
		return ErrStorage
	}
	return nil
}
