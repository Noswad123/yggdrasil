//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Native LP64 syscall layouts from Linux v6.12 include/uapi/linux/btrfs.h
// (GPL-2.0 WITH Linux-syscall-note). Only read-only, unprivileged queries are used.
// No disk structures, device paths, privileged status, mutation or send ioctls.
type btrfsFSInfo struct {
	MaxID, NumDevices                    uint64
	FSID                                 [16]byte
	Nodesize, Sectorsize, CloneAlignment uint32
	CsumType, CsumSize                   uint16
	Flags, Generation                    uint64
	MetadataUUID                         [16]byte
	Reserved                             [944]byte
}
type btrfsDevInfo struct {
	ID          uint64
	UUID        [16]byte
	Used, Total uint64
	FSID        [16]byte
	Unused      [377]uint64
	Path        [1024]byte // Informational only: never interpreted, selected or opened.
}
type btrfsFeatures struct{ Compat, CompatRO, Incompat uint64 }
type btrfsTime struct {
	Sec uint64
	NS  uint32
	_   uint32
}
type btrfsSubvolInfo struct {
	TreeID                             uint64
	Name                               [256]byte
	ParentID, DirID, Generation, Flags uint64
	UUID, ParentUUID, ReceivedUUID     [16]byte
	Ctrans, Otrans, Strans, Rtrans     uint64
	Ctime, Otime, Stime, Rtime         btrfsTime
	Reserved                           [8]uint64
}
type btrfsSpaceRow struct{ Flags, Total, Used uint64 }
type btrfsSpaceInfo struct {
	Slots, Count uint64
	Rows         [64]btrfsSpaceRow
}
type btrfsSample struct {
	FS       btrfsFSInfo
	Device   btrfsDevInfo
	Features btrfsFeatures
	Subvol   btrfsSubvolInfo
	Space    btrfsSpaceInfo
}

const (
	btrfsFSInfoRequest    = 0x8400941f
	btrfsDevInfoRequest   = 0xd000941e // _IOWR includes the full 4096-byte structure.
	btrfsFeaturesRequest  = 0x80189439
	btrfsSpaceRequest     = 0xc0109414 // Encodes the 16-byte header, NOT the full buffer.
	btrfsSubvolRequest    = 0x81f8943c
	btrfsMetadataUUIDFlag = 4
	btrfsGlobalReserve    = uint64(1) << 49
)

var _ [1024 - int(unsafe.Sizeof(btrfsFSInfo{}))]byte
var _ [int(unsafe.Sizeof(btrfsFSInfo{})) - 1024]byte
var _ [4096 - int(unsafe.Sizeof(btrfsDevInfo{}))]byte
var _ [int(unsafe.Sizeof(btrfsDevInfo{})) - 4096]byte
var _ [int((btrfsDevInfoRequest>>16)&0x3fff) - int(unsafe.Sizeof(btrfsDevInfo{}))]byte
var _ [int(unsafe.Sizeof(btrfsDevInfo{})) - int((btrfsDevInfoRequest>>16)&0x3fff)]byte
var _ [504 - int(unsafe.Sizeof(btrfsSubvolInfo{}))]byte
var _ [int(unsafe.Sizeof(btrfsSubvolInfo{})) - 504]byte
var _ [1552 - int(unsafe.Sizeof(btrfsSpaceInfo{}))]byte
var _ [int(unsafe.Sizeof(btrfsSpaceInfo{})) - 1552]byte

func btrfsIoctl(file *os.File, request uintptr, data unsafe.Pointer) error {
	result, _, errno := unix.Syscall(unix.SYS_IOCTL, file.Fd(), request, uintptr(data))
	runtime.KeepAlive(file)
	runtime.KeepAlive(data)
	if errno != 0 || result != 0 {
		return ErrBacking
	}
	return nil
}

// Exactly five bounded userspace query buffers per sample. Kernel CPU time is
// not bounded by these sizes: SPACE_INFO may traverse many block groups.
func readBtrfsSample(ctx context.Context, root *os.File) (s btrfsSample, err error) {
	s.FS.Flags = btrfsMetadataUUIDFlag
	if err := ctx.Err(); err != nil {
		return btrfsSample{}, err
	}
	if err := btrfsIoctl(root, btrfsFSInfoRequest, unsafe.Pointer(&s.FS)); err != nil {
		return btrfsSample{}, err
	}
	if s.FS.NumDevices != 1 || s.FS.MaxID == 0 {
		return btrfsSample{}, ErrBacking
	}
	s.Device.ID = s.FS.MaxID
	queries := []struct {
		request uintptr
		data    unsafe.Pointer
	}{{btrfsDevInfoRequest, unsafe.Pointer(&s.Device)}, {btrfsFeaturesRequest, unsafe.Pointer(&s.Features)}, {btrfsSubvolRequest, unsafe.Pointer(&s.Subvol)}, {btrfsSpaceRequest, unsafe.Pointer(&s.Space)}}
	s.Space.Slots = 64
	for _, query := range queries {
		if err := ctx.Err(); err != nil {
			return btrfsSample{}, err
		}
		if err := btrfsIoctl(root, query.request, query.data); err != nil {
			return btrfsSample{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return btrfsSample{}, err
	}
	return s, nil
}
