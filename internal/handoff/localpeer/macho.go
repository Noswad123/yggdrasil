package localpeer

import (
	"encoding/binary"
	"io"
)

const artifactARM64 = 0x0100000c

func artifactARMSubtype(sub uint32) bool {
	// Capability bits, including arm64e pointer-authentication ABI bits, do
	// not change the base subtype. The OS still decides loader compatibility.
	sub &= 0x00ffffff
	return sub == 0 || sub == 1 || sub == 2 // ALL, V8, E
}

// artifactMachO is bounded format/provenance admission, not code safety, code
// signature verification, or independent trust. The OS loader remains decisive.
// Fixed-size reads avoid allocating from disk-controlled counts (debug/macho
// does not provide this admission boundary). Unknown future formats fail closed.
func artifactMachO(r io.ReaderAt, size int64) bool {
	if r == nil || size < 32 || size > MaxArtifactBytes {
		return false
	}
	read := func(off uint64, b []byte) bool {
		if off > uint64(size) || uint64(len(b)) > uint64(size)-off {
			return false
		}
		n, err := r.ReadAt(b, int64(off))
		return n == len(b) && err == nil
	}
	var magic [8]byte
	if !read(0, magic[:]) {
		return false
	}
	if binary.LittleEndian.Uint32(magic[:]) == 0xfeedfacf {
		cpu, sub, ok := artifactMachOThin(r, 0, uint64(size))
		return ok && cpu == artifactARM64 && artifactARMSubtype(sub)
	}
	var order binary.ByteOrder
	wide := false
	switch binary.BigEndian.Uint32(magic[:]) {
	case 0xcafebabe:
		order = binary.BigEndian
	case 0xbebafeca:
		order = binary.LittleEndian
	case 0xcafebabf:
		order, wide = binary.BigEndian, true
	case 0xbfbafeca:
		order, wide = binary.LittleEndian, true
	default:
		return false
	}
	count := order.Uint32(magic[4:])
	if count == 0 || count > 64 {
		return false
	}
	width := uint64(20)
	if wide {
		width = 32
	}
	end := 8 + uint64(count)*width
	if end > uint64(size) {
		return false
	}
	var ranges [64]struct{ off, size uint64 }
	usable := 0
	for i := uint32(0); i < count; i++ {
		var entry [32]byte
		if !read(8+uint64(i)*width, entry[:width]) {
			return false
		}
		cpu, sub := order.Uint32(entry[:]), order.Uint32(entry[4:])
		off, length := uint64(order.Uint32(entry[8:])), uint64(order.Uint32(entry[12:]))
		align := order.Uint32(entry[16:])
		if wide {
			off, length, align = order.Uint64(entry[8:]), order.Uint64(entry[16:]), order.Uint32(entry[24:])
			if order.Uint32(entry[28:]) != 0 {
				return false
			}
		}
		if align > 63 || off&((uint64(1)<<align)-1) != 0 || off < end || off > uint64(size) || length < 32 || length > uint64(size)-off {
			return false
		}
		for j := uint32(0); j < i; j++ {
			other := ranges[j]
			if off < other.off+other.size && other.off < off+length {
				return false
			}
		}
		ranges[i].off, ranges[i].size = off, length
		gotCPU, gotSub, ok := artifactMachOThin(r, off, length)
		if !ok || gotCPU != cpu || gotSub != sub {
			return false
		}
		if cpu == artifactARM64 && artifactARMSubtype(sub) {
			usable++
		}
	}
	// Selecting among multiple compatible slices would make admission ambiguous.
	return usable == 1
}

func artifactMachOThin(r io.ReaderAt, base, size uint64) (cpu, sub uint32, ok bool) {
	read := func(off uint64, b []byte) bool {
		if off > size || uint64(len(b)) > size-off {
			return false
		}
		n, err := r.ReadAt(b, int64(base+off))
		return n == len(b) && err == nil
	}
	var header [32]byte
	if !read(0, header[:]) {
		return
	}
	b := binary.LittleEndian
	cpu, sub = b.Uint32(header[4:]), b.Uint32(header[8:])
	if b.Uint32(header[:]) != 0xfeedfacf || b.Uint32(header[12:]) != 2 || b.Uint32(header[28:]) != 0 {
		return
	}
	ncmds, commandBytes := b.Uint32(header[16:]), uint64(b.Uint32(header[20:]))
	// These admission limits comfortably exceed ordinary executables while
	// bounding CPU work independently of the 128 MiB container limit.
	if ncmds > 4096 || commandBytes > 16<<20 || commandBytes > size-32 || uint64(ncmds)*8 > commandBytes {
		return
	}
	end, off := 32+commandBytes, uint64(32)
	for i := uint32(0); i < ncmds; i++ {
		var cmd [8]byte
		if off > end || end-off < 8 || !read(off, cmd[:]) {
			return cpu, sub, false
		}
		kind, length := b.Uint32(cmd[:]), uint64(b.Uint32(cmd[4:]))
		if length < 8 || length%8 != 0 || length > end-off || kind == 1 { // LC_SEGMENT is 32-bit only.
			return cpu, sub, false
		}
		if kind == 0x19 { // LC_SEGMENT_64
			var segment [72]byte
			if length < 72 || !read(off, segment[:]) {
				return cpu, sub, false
			}
			fileoff, filesize := b.Uint64(segment[40:]), b.Uint64(segment[48:])
			nsects := uint64(b.Uint32(segment[64:]))
			if fileoff > size || filesize > size-fileoff || nsects > (length-72)/80 || length != 72+nsects*80 {
				return cpu, sub, false
			}
			for j := uint64(0); j < nsects; j++ {
				var section [80]byte
				if !read(off+72+j*80, section[:]) {
					return cpu, sub, false
				}
				sectionSize, sectionOff := b.Uint64(section[40:]), uint64(b.Uint32(section[48:]))
				sectionType := b.Uint32(section[64:]) & 0xff
				if sectionType != 1 && sectionType != 0xc && sectionType != 0x12 && sectionSize != 0 {
					if sectionOff < fileoff || sectionOff > fileoff+filesize || sectionSize > fileoff+filesize-sectionOff {
						return cpu, sub, false
					}
				}
			}
		}
		off += length
	}
	return cpu, sub, off == end
}
