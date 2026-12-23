//go:build linux && (amd64 || arm64)

package destination

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// These tests exercise ABI and synthetic metadata only. They do not qualify a
// native filesystem, kernel topology, NVMe device, or destination for admission.
func TestXFSGeometryABI(t *testing.T) {
	g := xfsGeometry{}
	for _, tc := range []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"size", unsafe.Sizeof(g), 256},
		{"Logstart", unsafe.Offsetof(g.Logstart), 56},
		{"UUID", unsafe.Offsetof(g.UUID), 64},
		{"Version", unsafe.Offsetof(g.Version), 88},
		{"Sick", unsafe.Offsetof(g.Sick), 112},
		{"Reserved", unsafe.Offsetof(g.Reserved), 120},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %d; want %d", tc.name, tc.got, tc.want)
		}
	}
	if xfsGeometryRequest != 0x8100587e {
		t.Fatalf("geometry ioctl request = %#x", xfsGeometryRequest)
	}
}

func TestValidateXFSGeometry(t *testing.T) {
	valid := xfsGeometry{Blocksize: 4096, Agblocks: 1024, Agcount: 4, Logblocks: 128, Datablocks: 4096, Logstart: 256, UUID: [16]byte{1}, Version: 5}
	if err := validateGeometry(valid, 4096); err != nil {
		t.Fatalf("version 5 internal log, zero realtime capacity: %v", err)
	}
	for name, mutate := range map[string]func(*xfsGeometry){
		"external-log":     func(g *xfsGeometry) { g.Logstart = 0 },
		"realtime-blocks":  func(g *xfsGeometry) { g.Rtblocks = 1 },
		"realtime-extents": func(g *xfsGeometry) { g.Rtextents = 1 },
		"old-version":      func(g *xfsGeometry) { g.Version = 4 },
		"future-version":   func(g *xfsGeometry) { g.Version = 6 },
		"sick":             func(g *xfsGeometry) { g.Sick = 1 },
		"zero-block":       func(g *xfsGeometry) { g.Blocksize = 0 },
		"small-block":      func(g *xfsGeometry) { g.Blocksize = 256 },
		"large-block":      func(g *xfsGeometry) { g.Blocksize = 131072 },
		"non-power-block":  func(g *xfsGeometry) { g.Blocksize = 3072 },
		"zero-data":        func(g *xfsGeometry) { g.Datablocks = 0 },
		"zero-agblocks":    func(g *xfsGeometry) { g.Agblocks = 0 },
		"zero-agcount":     func(g *xfsGeometry) { g.Agcount = 0 },
		"zero-log":         func(g *xfsGeometry) { g.Logblocks = 0 },
		"log-at-end":       func(g *xfsGeometry) { g.Logstart = g.Datablocks },
		"log-beyond-end":   func(g *xfsGeometry) { g.Logstart = ^uint64(0) },
		"log-overrun":      func(g *xfsGeometry) { g.Logblocks = uint32(g.Datablocks - g.Logstart + 1) },
		"missing-uuid":     func(g *xfsGeometry) { g.UUID = [16]byte{} },
	} {
		t.Run(name, func(t *testing.T) {
			g := valid
			mutate(&g)
			if err := validateGeometry(g, uint64(g.Blocksize)); !errors.Is(err, ErrBacking) {
				t.Fatalf("invalid geometry accepted: %+v, %v", g, err)
			}
		})
	}
	for _, unit := range []uint64{0, 512, 3072, 8192, ^uint64(0)} {
		if err := validateGeometry(valid, unit); !errors.Is(err, ErrBacking) {
			t.Errorf("unit %d accepted: %v", unit, err)
		}
	}
	boundary := valid
	boundary.Logstart = boundary.Datablocks - uint64(boundary.Logblocks)
	if err := validateGeometry(boundary, 4096); err != nil {
		t.Fatalf("log ending exactly at data boundary refused: %v", err)
	}
}

func TestMatchMountSyntheticRecords(t *testing.T) {
	const valid = "42 1 259:2 / /owned rw,nosuid - xfs fixture rw,attr2\n"
	for _, text := range []string{valid, strings.Replace(valid, " - ", " shared:7 - ", 1), "41 1 8:1 / /other rw - ext4 fixture rw\n" + valid, strings.Replace(valid, "/owned", `/owned\040space`, 1)} {
		if err := matchMount([]byte(text), 42, "259:2"); err != nil {
			t.Fatalf("valid synthetic record refused: %q: %v", text, err)
		}
	}
	for name, text := range map[string]string{
		"wrong-id":              strings.Replace(valid, "42 ", "43 ", 1),
		"leading-zero-id":       strings.Replace(valid, "42 ", "042 ", 1),
		"signed-id":             strings.Replace(valid, "42 ", "+42 ", 1),
		"overflow-id":           strings.Replace(valid, "42 ", "18446744073709551616 ", 1),
		"wrong-device":          strings.Replace(valid, "259:2", "259:3", 1),
		"wrong-filesystem":      strings.Replace(valid, " xfs ", " ext4 ", 1),
		"subtree":               strings.Replace(valid, " / /owned", " /subtree /owned", 1),
		"escaped-root":          strings.Replace(valid, " / /owned", ` /\056 /owned`, 1),
		"mount-ro":              strings.Replace(valid, "rw,nosuid", "ro,nosuid", 1),
		"super-ro":              strings.Replace(valid, "rw,attr2", "ro,attr2", 1),
		"contradictory-ro":      strings.Replace(valid, "rw,nosuid", "rw,ro", 1),
		"no-mount-rw":           strings.Replace(valid, "rw,nosuid", "nosuid", 1),
		"no-super-rw":           strings.Replace(valid, "rw,attr2", "attr2", 1),
		"duplicate":             valid + valid,
		"short":                 "42 1 259:2 / /owned rw - xfs\n",
		"missing-separator":     strings.Replace(valid, " - ", " ", 1),
		"double-separator":      strings.Replace(valid, " - ", " - - ", 1),
		"trailing-field":        strings.TrimSuffix(valid, "\n") + " extra\n",
		"malformed-escape-root": strings.Replace(valid, " / /owned", ` /\04 /owned`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := matchMount([]byte(text), 42, "259:2"); !errors.Is(err, ErrBacking) {
				t.Fatalf("malformed/mismatched record: %q: %v", text, err)
			}
		})
	}
	for name, text := range map[string]string{
		"empty":          "",
		"truncated":      strings.TrimSuffix(valid, "\n"),
		"nul":            strings.Replace(valid, "fixture", "fix\x00ture", 1),
		"oversize-line":  "42 1 259:2 / /" + strings.Repeat("x", 16<<10) + " rw - xfs fixture rw\n",
		"oversize-input": strings.Repeat("x", 1<<20) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := matchMount([]byte(text), 42, "259:2"); !errors.Is(err, ErrLimit) {
				t.Fatalf("unbounded/incomplete record: %v", err)
			}
		})
	}
}

func TestReadMetadataOwnedFixtures(t *testing.T) {
	for _, tc := range []struct {
		name, contents string
		limit          int
		want           error
	}{
		{"empty", "", 0, nil},
		{"below-cap", "abc", 4, nil},
		{"exact-cap", "abcd", 4, nil},
		{"over-cap", "abcde", 4, ErrLimit},
		{"zero-cap", "a", 0, ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(destinationTemp(t), "metadata")
			destinationFile(t, path, tc.contents)
			f := destinationOpen(t, path)
			got, err := readMetadata(f, tc.limit)
			if !errors.Is(err, tc.want) || tc.want == nil && string(got) != tc.contents || tc.want != nil && got != nil {
				t.Fatalf("readMetadata = %q, %v", got, err)
			}
			destinationClosed(t, f)
			contents, err := os.ReadFile(path)
			if err != nil || string(contents) != tc.contents {
				t.Fatalf("underlying fixture changed: %q, %v", contents, err)
			}
		})
	}
	t.Run("directory-type", func(t *testing.T) {
		f := destinationOpen(t, destinationTemp(t))
		got, err := readMetadata(f, 128)
		if got != nil || !errors.Is(err, ErrBacking) {
			t.Fatalf("directory accepted: %q, %v", got, err)
		}
		destinationClosed(t, f)
	})
	t.Run("closed-file", func(t *testing.T) {
		path := filepath.Join(destinationTemp(t), "metadata")
		destinationFile(t, path, "value")
		f := destinationOpen(t, path)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := readMetadata(f, 128)
		if got != nil || !errors.Is(err, ErrBacking) {
			t.Fatalf("closed file accepted: %q, %v", got, err)
		}
		destinationClosed(t, f)
	})
	t.Run("write-only-io", func(t *testing.T) {
		path := filepath.Join(destinationTemp(t), "metadata")
		destinationFile(t, path, "value")
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		got, err := readMetadata(f, 128)
		if got != nil || !errors.Is(err, ErrIO) {
			t.Fatalf("unreadable metadata accepted: %q, %v", got, err)
		}
		destinationClosed(t, f)
	})
}

func TestOpenBeneathOwnedSyntheticRoot(t *testing.T) {
	base := destinationTemp(t)
	root := filepath.Join(base, "root")
	destinationMkdir(t, root)
	destinationMkdir(t, filepath.Join(root, "directory"))
	destinationFile(t, filepath.Join(root, "directory", "value"), "inside")
	destinationFile(t, filepath.Join(base, "outside"), "outside")
	for name, target := range map[string]string{
		"confined":       "directory/value",
		"directory-link": "directory",
		"escape":         "../outside",
		"absolute":       filepath.Join(base, "outside"),
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	parent := destinationOpen(t, root)
	before := destinationState(t, base)
	for _, tc := range []struct {
		path  string
		links bool
		ok    bool
	}{
		{"directory/value", false, true},
		{"directory/value", true, true},
		{"confined", false, false},
		{"confined", true, true},
		{"directory-link/value", false, false},
		{"directory-link/value", true, true},
		{"escape", false, false},
		{"escape", true, false},
		{"absolute", true, false},
		{"../outside", true, false},
		{filepath.Join(base, "outside"), true, false},
		{"directory/../directory/value", true, false},
		{"directory//value", true, false},
		{"directory/value/", true, false},
		{"", true, false},
		{".", true, false},
		{"directory\x00/value", true, false},
		{"directory\\value", true, false},
		{"directory\nvalue", true, false},
		{strings.Repeat("x", 4097), true, false},
	} {
		f, err := openBeneath(parent, tc.path, unix.O_RDONLY|unix.O_NONBLOCK, tc.links)
		if f != nil {
			t.Cleanup(func() { _ = f.Close() })
		}
		if !tc.ok {
			if err == nil || f != nil {
				t.Fatalf("unconfined path %q (links=%t) accepted: %v", tc.path, tc.links, err)
			}
			continue
		}
		if err != nil || f == nil {
			t.Fatalf("confined path %q (links=%t) refused: %v", tc.path, tc.links, err)
		}
		got, err := readMetadata(f, 16)
		if err != nil || string(got) != "inside" {
			t.Fatalf("wrong synthetic target: %q, %v", got, err)
		}
		destinationClosed(t, f)
	}
	if _, err := parent.Stat(); err != nil {
		t.Fatalf("child operation closed parent: %v", err)
	}
	if after := destinationState(t, base); !reflect.DeepEqual(before, after) {
		t.Fatalf("synthetic tree changed: %v -> %v", before, after)
	}
}
