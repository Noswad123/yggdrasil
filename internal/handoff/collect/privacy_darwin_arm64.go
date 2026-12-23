package collect

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Same libSystem C-call bridge and address trampoline pattern as x/sys/unix
// syscall_darwin_libSystem.go and zsyscall_darwin_arm64.{go,s}. No raw traps.
//
//go:linkname privacySyscall6 syscall.syscall6
//go:uintptrescapes
func privacySyscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err unix.Errno)

var privacyFgetattrlistAddr uintptr
var privacyFilesecInitAddr uintptr
var privacyFstatxAddr uintptr
var privacyFilesecQueryAddr uintptr
var privacyFilesecFreeAddr uintptr

//go:cgo_import_dynamic privacy_libc_fgetattrlist fgetattrlist "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic privacy_libc_filesec_init filesec_init "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic privacy_libc_fstatx_np fstatx_np "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic privacy_libc_filesec_query_property filesec_query_property "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic privacy_libc_filesec_free filesec_free "/usr/lib/libSystem.B.dylib"

func recoveryPrivacy(f *os.File) error {
	before, err := recoveryStat(f)
	if err != nil {
		return ErrRecovery
	}
	return privacyDarwinQuery(f, func(st unix.Stat_t) error { return privacyDarwinMetadata(before, st) })
}

// The caller supplies a fixed native-state predicate; recovery retains its exact
// private-only predicate, independently of the source apply metadata policy.
func privacyDarwinQuery(f *os.File, validate func(unix.Stat_t) error) error {
	return privacyDarwinFilesec(privacyDarwinFilesecOps{
		init: func() uintptr {
			p, _, _ := privacySyscall6(privacyFilesecInitAddr, 0, 0, 0, 0, 0, 0)
			return p // NULL is failure even if errno was not set.
		},
		stat: func(p uintptr) error {
			// sys/stat.h declares fstatx_np with __DARWIN_INODE64. On
			// arm64 (only-64-bit inodes) the plain symbol uses unix.Stat_t,
			// just like x/sys's plain fstat. Do not use this ABI on amd64.
			var st unix.Stat_t
			r, _, errno := privacySyscall6(privacyFstatxAddr, f.Fd(), uintptr(unsafe.Pointer(&st)), p, 0, 0, 0)
			runtime.KeepAlive(f)
			runtime.KeepAlive(&st)
			if int32(r) != 0 || errno != 0 {
				return ErrRecovery
			}
			return validate(st)
		},
		query: func(p uintptr, property int32, valid *int32) error {
			r, _, errno := privacySyscall6(privacyFilesecQueryAddr, p, uintptr(property), uintptr(unsafe.Pointer(valid)), 0, 0, 0)
			runtime.KeepAlive(valid)
			if int32(r) != 0 || errno != 0 {
				return ErrRecovery
			}
			return nil
		},
		free: func(p uintptr) {
			// C void return: the bridge's registers/errno are meaningless.
			privacySyscall6(privacyFilesecFreeAddr, p, 0, 0, 0, 0, 0)
		},
		strict: func() error { return privacyDarwinStrict(f) },
	})
}

func privacyDarwinMetadata(before recoveryState, st unix.Stat_t) error {
	after := recoveryNative(st)
	if after != before || after.ino == 0 || after.links == 0 || !(after.safeDir(true) || after.privateFile(after.size)) {
		return ErrRecovery
	}
	return nil
}

func privacyDarwinStrict(f *os.File) error {
	a := unix.Attrlist{Bitmapcount: 5, Commonattr: privacyDarwinAttrs}
	var b [16 << 10]byte
	r, _, errno := privacySyscall6(privacyFgetattrlistAddr, f.Fd(), uintptr(unsafe.Pointer(&a)), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0)
	runtime.KeepAlive(f)
	runtime.KeepAlive(&a)
	runtime.KeepAlive(&b)
	if errno != 0 {
		return errno
	}
	if int32(r) != 0 {
		return ErrRecovery
	}
	return privacyDarwinEmptyACL(b[:])
}
