package localpeer

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"testing"
)

func machoTestThin(cpu, sub uint32) []byte {
	b := make([]byte, 256)
	le := binary.LittleEndian
	le.PutUint32(b, 0xfeedfacf)
	le.PutUint32(b[4:], cpu)
	le.PutUint32(b[8:], sub)
	le.PutUint32(b[12:], 2)
	le.PutUint32(b[16:], 1)
	le.PutUint32(b[20:], 72)
	le.PutUint32(b[32:], 0x19)
	le.PutUint32(b[36:], 72)
	le.PutUint64(b[32+48:], uint64(len(b)))
	return b
}

func machoTestFat(order binary.ByteOrder, wide bool, slices ...[]byte) []byte {
	width, magic := 20, uint32(0xcafebabe)
	if wide {
		width, magic = 32, 0xcafebabf
	}
	start := (8 + len(slices)*width + 255) / 256 * 256
	b := make([]byte, start+len(slices)*256)
	order.PutUint32(b, magic)
	order.PutUint32(b[4:], uint32(len(slices)))
	for i, s := range slices {
		e := b[8+i*width:]
		order.PutUint32(e, binary.LittleEndian.Uint32(s[4:]))
		order.PutUint32(e[4:], binary.LittleEndian.Uint32(s[8:]))
		off := uint64(start + i*256)
		if wide {
			order.PutUint64(e[8:], off)
			order.PutUint64(e[16:], uint64(len(s)))
			order.PutUint32(e[24:], 8)
		} else {
			order.PutUint32(e[8:], uint32(off))
			order.PutUint32(e[12:], uint32(len(s)))
			order.PutUint32(e[16:], 8)
		}
		copy(b[off:], s)
	}
	return b
}

// Reject even a single oversized or out-of-container read. Malformed counts
// must not become allocation sizes or speculative disk reads.
type machoTestReader struct {
	t     *testing.T
	data  []byte
	reads int
}

func (r *machoTestReader) ReadAt(p []byte, off int64) (int, error) {
	r.t.Helper()
	r.reads++
	if len(p) > 80 || off < 0 || off > int64(len(r.data)) || int64(len(p)) > int64(len(r.data))-off || r.reads > 10000 {
		r.t.Fatalf("unbounded read: offset=%d length=%d reads=%d", off, len(p), r.reads)
	}
	return bytes.NewReader(r.data).ReadAt(p, off)
}

func machoTestAdmission(t *testing.T, b []byte, want bool) {
	t.Helper()
	r := &machoTestReader{t: t, data: b}
	if got := artifactMachO(r, int64(len(b))); got != want {
		t.Fatalf("admission=%v want=%v (%d bytes, %d reads)", got, want, len(b), r.reads)
	}
}

func TestMachOThinAdmission(t *testing.T) {
	for _, sub := range []uint32{0, 1, 2, 0x80000000, 0x80000002, 0xff000002} {
		t.Run(fmt.Sprintf("subtype-%08x", sub), func(t *testing.T) {
			machoTestAdmission(t, machoTestThin(artifactARM64, sub), true)
		})
	}
	// A bounded unknown command remains loader policy, not an implicit claim
	// that this format check implements every load-command semantic.
	b := machoTestThin(artifactARM64, 0)
	binary.LittleEndian.PutUint32(b[32:], 0x80000028)
	machoTestAdmission(t, b, true)
}

func TestMachOUniversalAdmission(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		for _, wide := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-wide-%v", order, wide), func(t *testing.T) {
				arm, x86 := machoTestThin(artifactARM64, 0x80000002), machoTestThin(0x01000007, 3)
				machoTestAdmission(t, machoTestFat(order, wide, arm), true)
				machoTestAdmission(t, machoTestFat(order, wide, x86, arm), true)
				machoTestAdmission(t, machoTestFat(order, wide, arm, x86), true)
				slices := make([][]byte, 64)
				for i := range slices {
					slices[i] = x86
				}
				slices[63] = arm
				machoTestAdmission(t, machoTestFat(order, wide, slices...), true)
			})
		}
	}
}

func TestMachOCommandCountBoundary(t *testing.T) {
	b := make([]byte, 32+4096*8)
	copy(b, machoTestThin(artifactARM64, 0)[:32])
	le := binary.LittleEndian
	le.PutUint32(b[16:], 4096)
	le.PutUint32(b[20:], 4096*8)
	for off := 32; off < len(b); off += 8 {
		le.PutUint32(b[off:], 0x80000028)
		le.PutUint32(b[off+4:], 8)
	}
	machoTestAdmission(t, b, true)
	le.PutUint32(b[16:], 4097)
	machoTestAdmission(t, b, false)
}

func TestMachOThinRefusals(t *testing.T) {
	le := binary.LittleEndian
	for _, tc := range []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{"script", func(b []byte) []byte { copy(b, "#!/bin/sh\n"); return b }},
		{"ELF", func(b []byte) []byte { copy(b, "\x7fELF"); return b }},
		{"32bit", func(b []byte) []byte { le.PutUint32(b, 0xfeedface); return b }},
		{"big-endian", func(b []byte) []byte { binary.BigEndian.PutUint32(b, 0xfeedfacf); return b }},
		{"x86", func(b []byte) []byte { le.PutUint32(b[4:], 0x01000007); return b }},
		{"subtype", func(b []byte) []byte { le.PutUint32(b[8:], 3); return b }},
		{"object", func(b []byte) []byte { le.PutUint32(b[12:], 1); return b }},
		{"dylib", func(b []byte) []byte { le.PutUint32(b[12:], 6); return b }},
		{"reserved", func(b []byte) []byte { le.PutUint32(b[28:], 1); return b }},
		{"huge-count", func(b []byte) []byte { le.PutUint32(b[16:], ^uint32(0)); return b }},
		{"count-cap", func(b []byte) []byte { le.PutUint32(b[16:], 4097); return b }},
		{"huge-command-bytes", func(b []byte) []byte { le.PutUint32(b[20:], ^uint32(0)); return b }},
		{"command-byte-cap", func(b []byte) []byte { le.PutUint32(b[20:], (16<<20)+8); return b }},
		{"count-exceeds-bytes", func(b []byte) []byte { le.PutUint32(b[16:], 10); return b }},
		{"extra-command-bytes", func(b []byte) []byte { le.PutUint32(b[20:], 80); return b }},
		{"zero-count-with-bytes", func(b []byte) []byte { le.PutUint32(b[16:], 0); return b }},
		{"zero-command-size", func(b []byte) []byte { le.PutUint32(b[36:], 0); return b }},
		{"short-command-size", func(b []byte) []byte { le.PutUint32(b[36:], 4); return b }},
		{"unaligned-command", func(b []byte) []byte { le.PutUint32(b[36:], 71); return b }},
		{"command-past-end", func(b []byte) []byte { le.PutUint32(b[36:], 80); return b }},
		{"command-size-overflow", func(b []byte) []byte { le.PutUint32(b[36:], 0xfffffff8); return b }},
		{"short-segment", func(b []byte) []byte { le.PutUint32(b[20:], 8); le.PutUint32(b[36:], 8); return b }},
		{"32bit-segment", func(b []byte) []byte { le.PutUint32(b[32:], 1); return b }},
		{"segment-off-overflow", func(b []byte) []byte { le.PutUint64(b[72:], ^uint64(0)); return b }},
		{"segment-size-overflow", func(b []byte) []byte { le.PutUint64(b[80:], ^uint64(0)); return b }},
		{"segment-outside", func(b []byte) []byte { le.PutUint64(b[72:], 200); return b }},
		{"huge-nsects", func(b []byte) []byte { le.PutUint32(b[96:], ^uint32(0)); return b }},
		{"nsects-outside-command", func(b []byte) []byte { le.PutUint32(b[96:], 1); return b }},
		{"truncated-header", func(b []byte) []byte { return b[:31] }},
		{"truncated-commands", func(b []byte) []byte { return b[:103] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machoTestAdmission(t, tc.mutate(machoTestThin(artifactARM64, 0)), false)
		})
	}
}

func TestMachOSections(t *testing.T) {
	b := machoTestThin(artifactARM64, 0)
	le := binary.LittleEndian
	le.PutUint32(b[20:], 152)
	le.PutUint32(b[36:], 152)
	le.PutUint32(b[96:], 1)
	le.PutUint64(b[104+40:], 16)
	le.PutUint32(b[104+48:], 240)
	machoTestAdmission(t, b, true)
	for _, tc := range []struct {
		name string
		off  uint32
		size uint64
	}{
		{"past-file", 256, 1},
		{"overflow", 240, ^uint64(0)},
		{"before-segment", 0, 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := bytes.Clone(b)
			le.PutUint64(bad[72:], 184)
			le.PutUint64(bad[80:], 72)
			le.PutUint64(bad[144:], tc.size)
			le.PutUint32(bad[152:], tc.off)
			machoTestAdmission(t, bad, false)
		})
	}
	// Zerofill sections have no file-backed byte range.
	le.PutUint64(b[144:], ^uint64(0))
	le.PutUint32(b[168:], 1)
	machoTestAdmission(t, b, true)
}

func TestMachOFatRefusals(t *testing.T) {
	arm, x86 := machoTestThin(artifactARM64, 0), machoTestThin(0x01000007, 3)
	for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		for _, wide := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-wide-%v", order, wide), func(t *testing.T) {
				width, alignAt := 20, 24
				if wide {
					width, alignAt = 32, 32
				}
				setOff := func(b []byte, off uint64) {
					if wide {
						order.PutUint64(b[16:], off)
					} else {
						order.PutUint32(b[16:], uint32(off))
					}
				}
				setSize := func(b []byte, size uint64) {
					if wide {
						order.PutUint64(b[24:], size)
					} else {
						order.PutUint32(b[20:], uint32(size))
					}
				}
				for _, tc := range []struct {
					name   string
					mutate func([]byte) []byte
				}{
					{"zero-count", func(b []byte) []byte { order.PutUint32(b[4:], 0); return b }},
					{"huge-count", func(b []byte) []byte { order.PutUint32(b[4:], ^uint32(0)); return b }},
					{"count-cap", func(b []byte) []byte { order.PutUint32(b[4:], 65); return b }},
					{"truncated-table", func(b []byte) []byte { return b[:8+width-1] }},
					{"offset-in-table", func(b []byte) []byte { setOff(b, 0); return b }},
					{"offset-overflow", func(b []byte) []byte { setOff(b, ^uint64(0)); return b }},
					{"size-overflow", func(b []byte) []byte { setSize(b, ^uint64(0)); return b }},
					{"slice-too-short", func(b []byte) []byte { setSize(b, 31); return b }},
					{"slice-outside", func(b []byte) []byte { setSize(b, uint64(len(b))); return b }},
					{"misaligned", func(b []byte) []byte { setOff(b, 257); return b }},
					{"align-overflow", func(b []byte) []byte { order.PutUint32(b[alignAt:], 64); return b }},
					{"overlap", func(b []byte) []byte { setSize(b, 512); return b }},
					{"cpu-mismatch", func(b []byte) []byte { order.PutUint32(b[8:], 0x01000007); return b }},
					{"subtype-mismatch", func(b []byte) []byte { order.PutUint32(b[12:], 2); return b }},
					{"capability-mismatch", func(b []byte) []byte { order.PutUint32(b[12:], 0x80000000); return b }},
					{"bad-slice", func(b []byte) []byte { b[256] = 0; return b }},
					{"slice-command-outside", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[276:], 256); return b }},
				} {
					t.Run(tc.name, func(t *testing.T) {
						machoTestAdmission(t, tc.mutate(machoTestFat(order, wide, arm, x86)), false)
					})
				}
				if wide {
					b := machoTestFat(order, wide, arm)
					order.PutUint32(b[36:], 1)
					machoTestAdmission(t, b, false)
				}
				machoTestAdmission(t, machoTestFat(order, wide, arm, arm), false)
				machoTestAdmission(t, machoTestFat(order, wide, arm, machoTestThin(artifactARM64, 2)), false)
				machoTestAdmission(t, machoTestFat(order, wide, x86), false)
				machoTestAdmission(t, machoTestFat(order, wide, machoTestThin(artifactARM64, 3)), false)
			})
		}
	}
}

type machoTestFailedReader struct{}

func (machoTestFailedReader) ReadAt([]byte, int64) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestMachOReaderAndSizeBounds(t *testing.T) {
	for _, size := range []int64{-1, 0, 31, MaxArtifactBytes + 1, 1<<63 - 1} {
		if artifactMachO(&machoTestReader{t: t}, size) {
			t.Fatalf("bad size accepted: %d", size)
		}
	}
	if artifactMachO(nil, 256) || artifactMachO(machoTestFailedReader{}, 256) {
		t.Fatal("unreadable input accepted")
	}
	// Every truncation of the header/command area is refused, without reading
	// beyond the advertised (and actually available) container.
	b := machoTestThin(artifactARM64, 0)
	for i := 0; i < 104; i++ {
		machoTestAdmission(t, b[:i], false)
	}
}
