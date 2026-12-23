package collect

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

func privacyTestBlob(count uint32) []byte {
	b := make([]byte, 76)
	put := binary.LittleEndian.PutUint32
	put(b, uint32(len(b)))
	put(b[4:], privacyDarwinAttrs)
	put(b[24:], 8)
	put(b[28:], 44)
	put(b[32:], 0x012cc16d)
	put(b[68:], count)
	return b
}

func privacyFilesecTestOps(t *testing.T, kind string, calls *[]string) privacyDarwinFilesecOps {
	t.Helper()
	check := func(p uintptr, call string) {
		t.Helper()
		if p != 123 {
			t.Fatalf("%s: wrong opaque handle %d", call, p)
		}
		*calls = append(*calls, call)
	}
	fault := errors.New("filesec fixture error")
	return privacyDarwinFilesecOps{
		init: func() uintptr {
			*calls = append(*calls, "init")
			if kind == "nil" {
				return 0
			}
			return 123
		},
		stat: func(p uintptr) error {
			check(p, "stat")
			if kind == "stat-error" || kind == "metadata-error" {
				return fault
			}
			return nil
		},
		query: func(p uintptr, property int32, valid *int32) error {
			if *valid != -1 {
				t.Fatal("query output not reset to sentinel")
			}
			switch property {
			case privacyDarwinMode:
				check(p, "mode")
				if kind == "mode-untouched" {
					return nil
				}
				*valid = 16 // Native validity is a bit mask, not necessarily 1.
				switch kind {
				case "mode-error":
					return fault
				case "mode-negative":
					*valid = -2
				case "mode-zero", "false-success-realloc":
					*valid = 0 // stat wrote metadata but never populated filesec.
				}
			case privacyDarwinACL:
				check(p, "acl")
				if kind == "acl-untouched" {
					return nil
				}
				*valid = 0
				switch kind {
				case "acl-error":
					return fault
				case "acl-negative":
					*valid = -2
				case "empty", "noacl", "nonempty", "flags", "missing-mask", "fallback-error":
					*valid = 32
				}
			default:
				t.Fatalf("unexpected property %d", property)
			}
			return nil
		},
		free: func(p uintptr) { check(p, "free") },
		strict: func() error {
			*calls = append(*calls, "strict")
			b := privacyTestBlob(0)
			switch kind {
			case "noacl":
				binary.LittleEndian.PutUint32(b[68:], ^uint32(0))
			case "nonempty":
				b = append(b, make([]byte, 24)...)
				binary.LittleEndian.PutUint32(b, uint32(len(b)))
				binary.LittleEndian.PutUint32(b[28:], 68)
				binary.LittleEndian.PutUint32(b[68:], 1)
				binary.LittleEndian.PutUint32(b[92:], 1) // Extended allow ACE.
			case "flags":
				binary.LittleEndian.PutUint32(b[72:], 1<<17)
			case "missing-mask":
				binary.LittleEndian.PutUint32(b[4:], 0x80000000)
			case "fallback-error":
				return fault
			case "empty":
			default:
				t.Fatalf("unexpected fallback for %s", kind)
			}
			return privacyDarwinEmptyACL(b)
		},
	}
}

func TestPrivacyDarwinFilesecProtocol(t *testing.T) {
	for _, tc := range []struct {
		kind, calls string
		accept      bool
	}{
		{"absent", "init stat mode acl free", true},
		{"empty", "init stat mode acl strict free", true},
		{"noacl", "init stat mode acl strict free", true},
		{"nonempty", "init stat mode acl strict free", false},
		{"flags", "init stat mode acl strict free", false},
		{"missing-mask", "init stat mode acl strict free", false},
		{"fallback-error", "init stat mode acl strict free", false},
		{"nil", "init", false},
		{"stat-error", "init stat free", false},
		{"metadata-error", "init stat free", false},
		{"false-success-realloc", "init stat mode free", false},
		{"mode-error", "init stat mode free", false},
		{"mode-untouched", "init stat mode free", false},
		{"mode-negative", "init stat mode free", false},
		{"mode-zero", "init stat mode free", false},
		{"acl-error", "init stat mode acl free", false},
		{"acl-negative", "init stat mode acl free", false},
		{"acl-untouched", "init stat mode acl free", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var calls []string
			ops := privacyFilesecTestOps(t, tc.kind, &calls)
			// Every invocation must initialize and free its own object; no
			// previously populated object may witness a later false success.
			for range 2 {
				calls = nil
				err := privacyDarwinFilesec(ops)
				if (err == nil) != tc.accept || err != nil && !errors.Is(err, ErrRecovery) {
					t.Fatalf("accepted=%v: %v", tc.accept, err)
				}
				if got := strings.Join(calls, " "); got != tc.calls {
					t.Fatalf("calls %q, want %q", got, tc.calls)
				}
			}
		})
	}
}

func TestPrivacyDarwinFullACLFlagsRefused(t *testing.T) {
	for _, count := range []uint32{0, ^uint32(0)} {
		for bit := range 32 {
			b := privacyTestBlob(count)
			binary.LittleEndian.PutUint32(b[72:], uint32(1)<<bit)
			if err := privacyDarwinEmptyACL(b); !errors.Is(err, ErrRecovery) {
				t.Fatalf("accepted count=%x header flag bit=%d: %v", count, bit, err)
			}
		}
	}
}

func TestPrivacyDarwinParser(t *testing.T) {
	for _, count := range []uint32{0, ^uint32(0)} {
		if err := privacyDarwinEmptyACL(privacyTestBlob(count)); err != nil {
			t.Fatalf("explicit absence %x: %v", count, err)
		}
	}
	for _, tc := range []struct {
		name  string
		off   int
		value uint32
	}{
		{"length-short", 0, 31}, {"length-large", 0, 77},
		{"returned-missing", 4, 0x80000000}, {"returned-unknown", 4, privacyDarwinAttrs | 1},
		{"other-group", 8, 1}, {"negative-ref", 24, ^uint32(0)},
		{"ref-overflow", 24, 0x7fffffff}, {"ref-header", 24, 0}, {"ref-unaligned", 24, 9},
		{"payload-short", 28, 43}, {"payload-overflow", 28, ^uint32(0)},
		{"magic", 32, 0}, {"unknown-flags", 72, 1},
		{"allow", 68, 1}, {"multiple-aces", 68, 2}, {"count-overflow", 68, 0xfffffffe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := privacyTestBlob(0)
			binary.LittleEndian.PutUint32(b[tc.off:], tc.value)
			if privacyDarwinEmptyACL(b) == nil {
				t.Fatal("accepted malformed or nonempty ACL")
			}
		})
	}
	for n := 0; n < 76; n++ {
		if privacyDarwinEmptyACL(privacyTestBlob(0)[:n]) == nil {
			t.Fatalf("accepted truncation at %d", n)
		}
	}
	for _, kind := range []uint32{1, 2, 0xf} {
		b := append(privacyTestBlob(1), make([]byte, 24)...)
		binary.LittleEndian.PutUint32(b, uint32(len(b)))
		binary.LittleEndian.PutUint32(b[28:], 68)
		binary.LittleEndian.PutUint32(b[92:], kind)
		if privacyDarwinEmptyACL(b) == nil {
			t.Fatalf("accepted ACE kind %d", kind)
		}
	}
	b := append(privacyTestBlob(2), make([]byte, 48)...)
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	binary.LittleEndian.PutUint32(b[28:], 92)
	if privacyDarwinEmptyACL(b) == nil {
		t.Fatal("accepted multiple complete ACEs")
	}
	if privacyDarwinEmptyACL(make([]byte, (16<<10)+1)) == nil {
		t.Fatal("accepted oversized result")
	}
}
