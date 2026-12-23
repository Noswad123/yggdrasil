package collect

import (
	"encoding/binary"
	"errors"
)

const privacyDarwinAttrs = uint32(0x80400000)

const (
	// sys/fcntl.h filesec_property_t; C enum and validity output are int32.
	privacyDarwinMode = 4 // FILESEC_MODE
	privacyDarwinACL  = 5 // FILESEC_ACL
)

// Per-call protocol seams, not a configurable backend. The C allocation remains
// opaque; stat must also prove its native output matches the held descriptor.
type privacyDarwinFilesecOps struct {
	init   func() uintptr
	stat   func(uintptr) error
	query  func(uintptr, int32, *int32) error
	free   func(uintptr)
	strict func() error
}

// Protocol derived independently from Apple Libc at
// 71bbe350ab79eef58113991d817ccc6165061a64, gen/filesec.c and sys/statx_np.c.
// A fresh filesec starts invalid. MODE validity witnesses completed acquisition:
// statx1's realloc failure can return zero without populating the object. Only
// then does ACL validity zero positively prove absence (NOACL/no security data).
func privacyDarwinFilesec(ops privacyDarwinFilesecOps) error {
	fsec := ops.init()
	if fsec == 0 {
		return ErrRecovery
	}
	defer ops.free(fsec) // filesec_free is void; no return/errno interpretation.
	if err := ops.stat(fsec); err != nil {
		return errors.Join(ErrRecovery, err)
	}
	valid := int32(-1)
	if err := ops.query(fsec, privacyDarwinMode, &valid); err != nil || valid <= 0 {
		return errors.Join(ErrRecovery, err)
	}
	valid = -1
	if err := ops.query(fsec, privacyDarwinACL, &valid); err != nil || valid < 0 {
		return errors.Join(ErrRecovery, err)
	}
	if valid == 0 {
		return nil
	}
	if err := ops.strict(); err != nil {
		return errors.Join(ErrRecovery, err)
	}
	return nil
}

// Darwin arm64 native-endian getattrlist wire ABI, from XNU bsd/sys/kauth.h
// and bsd/vfs/vfs_attrlist.c: length, returned attribute_set_t (5 uint32s),
// attrreference_t (signed relative offset, uint32 length), kauth_filesec.
// Missing returned bits (including XNU's NULL va_acl case) are NOT absence
// proof. Only an explicitly returned empty/NOACL filesec is accepted.
func privacyDarwinEmptyACL(b []byte) error {
	if len(b) < 32 || len(b) > 16<<10 {
		return ErrRecovery
	}
	u32 := binary.LittleEndian.Uint32
	n := uint64(u32(b))
	if n < 32 || n > uint64(len(b)) || u32(b[4:]) != privacyDarwinAttrs {
		return ErrRecovery
	}
	for i := 8; i < 24; i += 4 {
		if u32(b[i:]) != 0 {
			return ErrRecovery
		}
	}
	start := int64(24) + int64(int32(u32(b[24:])))
	size := uint64(u32(b[28:]))
	if start < 32 || start%4 != 0 || uint64(start) > n || size > n-uint64(start) || size < 44 {
		return ErrRecovery
	}
	f := b[start : uint64(start)+size]
	if u32(f) != 0x012cc16d || u32(f[40:]) != 0 {
		return ErrRecovery
	}
	count := u32(f[36:])
	if (count != 0 && count != ^uint32(0)) || size != 44 {
		return ErrRecovery
	}
	return nil
}
