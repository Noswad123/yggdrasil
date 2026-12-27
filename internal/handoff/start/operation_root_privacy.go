package start

import (
	"encoding/binary"
	"errors"
)

const rootDarwinAttrs = uint32(0x80400000)

const (
	rootDarwinMode = 4 // FILESEC_MODE; C enum and validity output are int32.
	rootDarwinACL  = 5 // FILESEC_ACL
)

// Per-call protocol seams, not a configurable backend. stat must bind the
// opaque filesec acquisition to native metadata from the held descriptor.
type rootDarwinFilesecOps struct {
	init   func() uintptr
	stat   func(uintptr) error
	query  func(uintptr, int32, *int32) error
	free   func(uintptr)
	strict func() error
}

// A fresh filesec is invalid. MODE validity must witness acquisition before
// ACL validity zero can prove absence: Libc statx1 can return success following
// realloc failure without populating the object. filesec_free returns void.
func rootDarwinFilesec(ops rootDarwinFilesecOps) error {
	p := ops.init()
	if p == 0 {
		return ErrStorage
	}
	defer ops.free(p)
	if err := ops.stat(p); err != nil {
		return errors.Join(ErrStorage, err)
	}
	valid := int32(-1)
	if err := ops.query(p, rootDarwinMode, &valid); err != nil || valid <= 0 {
		return errors.Join(ErrStorage, err)
	}
	valid = -1
	if err := ops.query(p, rootDarwinACL, &valid); err != nil || valid < 0 {
		return errors.Join(ErrStorage, err)
	}
	if valid == 0 {
		return nil
	}
	if err := ops.strict(); err != nil {
		return errors.Join(ErrStorage, err)
	}
	return nil
}

// Only known non-access-granting stat flags are accepted: UF_NODUMP,
// UF_HIDDEN and SF_RESTRICTED. Immutable, append, inherited/unknown policy
// flags are refused, including on ancestors; no flags are ever repaired.
func rootDarwinFlagsSafe(flags uint32) bool {
	const benign = uint32(0x00000001 | 0x00008000 | 0x00080000)
	return flags & ^benign == 0
}

// Native little-endian arm64 getattrlist wire ABI: length, attribute_set_t
// (5 uint32s), attrreference_t (signed relative offset, uint32 size), then
// kauth_filesec (44-byte header plus 24 bytes per kauth_ace). Missing returned
// attributes are not positive absence, even if the buffer otherwise looks empty.
func rootDarwinACLPrivacy(b []byte, private bool) error {
	if len(b) < 32 || len(b) > 16<<10 {
		return ErrStorage
	}
	u32 := binary.LittleEndian.Uint32
	n := uint64(u32(b))
	if n < 32 || n > uint64(len(b)) || u32(b[4:]) != rootDarwinAttrs {
		return ErrStorage
	}
	for i := 8; i < 24; i += 4 {
		if u32(b[i:]) != 0 {
			return ErrStorage
		}
	}
	start := int64(24) + int64(int32(u32(b[24:])))
	size := uint64(u32(b[28:]))
	if start < 32 || start%4 != 0 || uint64(start) > n || size > n-uint64(start) || size < 44 {
		return ErrStorage
	}
	f := b[start : uint64(start)+size]
	if u32(f) != 0x012cc16d || u32(f[40:]) != 0 {
		return ErrStorage
	}
	count := u32(f[36:])
	if count == 0 || count == ^uint32(0) {
		if size != 44 {
			return ErrStorage
		}
		return nil
	}
	if private || count > 128 || size != 44+24*uint64(count) {
		return ErrStorage
	}
	// Admit only the ordinary HOME non-inheriting deny-delete case. Broader
	// deny rights can override owner mode bits for search or add-subdirectory;
	// a generic W_OK probe alone does not establish those distinct ACL rights.
	// XNU bsd/sys/kauth.h: DELETE is 1<<4; ADD_SUBDIRECTORY is 1<<5.
	const rights = uint32(1 << 4)
	for i := uint32(0); i < count; i++ {
		ace := f[44+24*uint64(i):]
		// GUID[16], flags uint32, rights uint32. Exactly DENY: no
		// allow/audit/alarm, inherited or inheritance/unknown flag bits.
		if u32(ace[16:]) != 0x2 || u32(ace[20:]) & ^rights != 0 {
			return ErrStorage
		}
	}
	return nil
}
