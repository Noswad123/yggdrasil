package start

import (
	"encoding/binary"
	"errors"
	"reflect"
	"testing"
)

func TestRootDarwinFilesecProtocol(t *testing.T) {
	fault := errors.New("native query failed")
	for _, tt := range []struct {
		name                string
		null, statFail      bool
		mode, acl           int32
		modeFail, aclFail   bool
		modeUnset, aclUnset bool
		strictFail, wantOK  bool
		wantCalls           []string
	}{
		{name: "init null", null: true, wantCalls: []string{"init"}},
		{name: "stat failure", statFail: true, wantCalls: []string{"init", "stat", "free"}},
		{name: "mode failure", modeFail: true, wantCalls: []string{"init", "stat", "mode", "free"}},
		{name: "mode invalid", mode: 0, wantCalls: []string{"init", "stat", "mode", "free"}},
		{name: "mode negative", mode: -2, wantCalls: []string{"init", "stat", "mode", "free"}},
		{name: "mode unset", modeUnset: true, wantCalls: []string{"init", "stat", "mode", "free"}},
		{name: "acl failure", mode: 1, aclFail: true, wantCalls: []string{"init", "stat", "mode", "acl", "free"}},
		{name: "acl negative", mode: 1, acl: -2, wantCalls: []string{"init", "stat", "mode", "acl", "free"}},
		{name: "acl unset", mode: 1, aclUnset: true, wantCalls: []string{"init", "stat", "mode", "acl", "free"}},
		{name: "positive absence", mode: 1, acl: 0, wantOK: true, wantCalls: []string{"init", "stat", "mode", "acl", "free"}},
		{name: "present accepted", mode: 1, acl: 1, wantOK: true, wantCalls: []string{"init", "stat", "mode", "acl", "strict", "free"}},
		{name: "positive validity", mode: 2, acl: 2, wantOK: true, wantCalls: []string{"init", "stat", "mode", "acl", "strict", "free"}},
		{name: "strict failure", mode: 1, acl: 1, strictFail: true, wantCalls: []string{"init", "stat", "mode", "acl", "strict", "free"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			check := func(p uintptr) {
				if p != 42 {
					t.Fatalf("wrong filesec pointer: %d", p)
				}
			}
			err := rootDarwinFilesec(rootDarwinFilesecOps{
				init: func() uintptr {
					calls = append(calls, "init")
					if tt.null {
						return 0
					}
					return 42
				},
				stat: func(p uintptr) error {
					check(p)
					calls = append(calls, "stat")
					if tt.statFail {
						return fault
					}
					return nil
				},
				query: func(p uintptr, property int32, valid *int32) error {
					check(p)
					if *valid != -1 {
						t.Fatalf("validity was not reset: %d", *valid)
					}
					switch property {
					case rootDarwinMode:
						calls = append(calls, "mode")
						if tt.modeFail {
							*valid = 1 // A failed query never supplies evidence.
							return fault
						}
						if !tt.modeUnset {
							*valid = tt.mode
						}
					case rootDarwinACL:
						calls = append(calls, "acl")
						if tt.aclFail {
							*valid = 0
							return fault
						}
						if !tt.aclUnset {
							*valid = tt.acl
						}
					default:
						t.Fatalf("unknown property: %d", property)
					}
					return nil
				},
				free: func(p uintptr) { check(p); calls = append(calls, "free") },
				strict: func() error {
					calls = append(calls, "strict")
					if tt.strictFail {
						return fault
					}
					return nil
				},
			})
			if (err == nil) != tt.wantOK || (err != nil && !errors.Is(err, ErrStorage)) {
				t.Fatalf("result = %v, wantOK %v", err, tt.wantOK)
			}
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, tt.wantCalls)
			}
			if (tt.statFail || tt.modeFail || tt.aclFail || tt.strictFail) && !errors.Is(err, fault) {
				t.Fatalf("lost native failure: %v", err)
			}
		})
	}
}

func rootDarwinACLFixture(count uint32) []byte {
	n := count
	if count == ^uint32(0) {
		n = 0
	}
	b := make([]byte, 32+44+24*int(n))
	put := binary.LittleEndian.PutUint32
	put(b, uint32(len(b)))
	put(b[4:], rootDarwinAttrs)
	put(b[24:], 8)
	put(b[28:], uint32(len(b)-32))
	put(b[32:], 0x012cc16d)
	put(b[68:], count)
	for i := uint32(0); i < n; i++ {
		ace := b[76+24*int(i):]
		for j := 0; j < 16; j++ {
			ace[j] = byte(i + uint32(j)) // GUID bytes are opaque.
		}
		put(ace[16:], 2)
		put(ace[20:], 16) // XNU KAUTH_VNODE_DELETE = 1<<4, ordinary HOME deny-delete.
	}
	return b
}

func TestRootDarwinACLPrivacy(t *testing.T) {
	put := binary.LittleEndian.PutUint32
	for _, tt := range []struct {
		name       string
		count      uint32
		mutate     func([]byte) []byte
		ancestorOK bool
		privateOK  bool
	}{
		{name: "empty", ancestorOK: true, privateOK: true},
		{name: "noacl", count: ^uint32(0), ancestorOK: true, privateOK: true},
		{name: "home deny delete", count: 1, ancestorOK: true},
		{name: "bounded deny list", count: 128, ancestorOK: true},
		{name: "excessive count", count: 129},
		{name: "zero deny rights", count: 1, mutate: func(b []byte) []byte { put(b[96:], 0); return b }, ancestorOK: true},
		{name: "broad deny rights", count: 1, mutate: func(b []byte) []byte { put(b[96:], 0x001e07bf); return b }},
		{name: "deny add subdirectory", count: 1, mutate: func(b []byte) []byte { put(b[96:], 32); return b }},
		{name: "deny search", count: 1, mutate: func(b []byte) []byte { put(b[96:], 8); return b }},
		{name: "deny write", count: 1, mutate: func(b []byte) []byte { put(b[96:], 4); return b }},
		{name: "allow", count: 1, mutate: func(b []byte) []byte { put(b[92:], 1); return b }},
		{name: "audit", count: 1, mutate: func(b []byte) []byte { put(b[92:], 3); return b }},
		{name: "alarm", count: 1, mutate: func(b []byte) []byte { put(b[92:], 4); return b }},
		{name: "inherited", count: 1, mutate: func(b []byte) []byte { put(b[92:], 0x12); return b }},
		{name: "file inherit", count: 1, mutate: func(b []byte) []byte { put(b[92:], 0x22); return b }},
		{name: "directory inherit", count: 1, mutate: func(b []byte) []byte { put(b[92:], 0x42); return b }},
		{name: "limit inherit", count: 1, mutate: func(b []byte) []byte { put(b[92:], 0x82); return b }},
		{name: "inherit only", count: 1, mutate: func(b []byte) []byte { put(b[92:], 0x102); return b }},
		{name: "unknown ace flags", count: 1, mutate: func(b []byte) []byte { put(b[92:], 0x80000002); return b }},
		{name: "reserved rights", count: 1, mutate: func(b []byte) []byte { put(b[96:], 0x40); return b }},
		{name: "generic rights", count: 1, mutate: func(b []byte) []byte { put(b[96:], 0x80000000); return b }},
		{name: "mixed deny allow", count: 2, mutate: func(b []byte) []byte { put(b[116:], 1); return b }},
		{name: "missing returned bits", mutate: func(b []byte) []byte { put(b[4:], 0x80000000); return b }},
		{name: "missing returned marker", mutate: func(b []byte) []byte { put(b[4:], 0x00400000); return b }},
		{name: "unexpected common bits", mutate: func(b []byte) []byte { put(b[4:], rootDarwinAttrs|1); return b }},
		{name: "unexpected volume bits", mutate: func(b []byte) []byte { put(b[8:], 1); return b }},
		{name: "unexpected directory bits", mutate: func(b []byte) []byte { put(b[12:], 1); return b }},
		{name: "unexpected file bits", mutate: func(b []byte) []byte { put(b[16:], 1); return b }},
		{name: "unexpected fork bits", mutate: func(b []byte) []byte { put(b[20:], 1); return b }},
		{name: "wrong magic", mutate: func(b []byte) []byte { put(b[32:], 0); return b }},
		{name: "protected header", mutate: func(b []byte) []byte { put(b[72:], 1); return b }},
		{name: "unknown header flags", mutate: func(b []byte) []byte { put(b[72:], 0x80000000); return b }},
		{name: "negative offset", mutate: func(b []byte) []byte { put(b[24:], 0x80000000); return b }},
		{name: "offset overflow", mutate: func(b []byte) []byte { put(b[24:], 0x7fffffff); return b }},
		{name: "offset minus one", mutate: func(b []byte) []byte { put(b[24:], ^uint32(0)); return b }},
		{name: "overlap fixed header", mutate: func(b []byte) []byte { put(b[24:], 4); return b }},
		{name: "misaligned offset", mutate: func(b []byte) []byte { put(b[24:], 9); return b }},
		{name: "size overflow", mutate: func(b []byte) []byte { put(b[28:], ^uint32(0)); return b }},
		{name: "short filesec", mutate: func(b []byte) []byte { put(b[28:], 43); return b }},
		{name: "reported length short", mutate: func(b []byte) []byte { put(b, 31); return b }},
		{name: "reported length long", mutate: func(b []byte) []byte { put(b, uint32(len(b)+1)); return b }},
		{name: "payload outside returned length", mutate: func(b []byte) []byte { put(b, uint32(len(b)-1)); return b }},
		{name: "count without entries", mutate: func(b []byte) []byte { put(b[68:], 1); return b }},
		{name: "count overflow", mutate: func(b []byte) []byte { put(b[68:], 0xfffffffe); return b }},
		{name: "entry under empty count", count: 1, mutate: func(b []byte) []byte { put(b[68:], 0); return b }},
		{name: "entry under noacl count", count: 1, mutate: func(b []byte) []byte { put(b[68:], ^uint32(0)); return b }},
		{name: "trailing acl byte", count: 1, mutate: func(b []byte) []byte {
			b = append(b, 0)
			put(b, uint32(len(b)))
			put(b[28:], uint32(len(b)-32))
			return b
		}},
		{name: "oversize buffer", mutate: func(b []byte) []byte { return append(b, make([]byte, (16<<10)+1-len(b))...) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := rootDarwinACLFixture(tt.count)
			if tt.mutate != nil {
				b = tt.mutate(b)
			}
			for _, private := range []bool{false, true} {
				want := tt.ancestorOK
				if private {
					want = tt.privateOK
				}
				err := rootDarwinACLPrivacy(b, private)
				if (err == nil) != want || (err != nil && !errors.Is(err, ErrStorage)) {
					t.Fatalf("private=%v: result=%v, wantOK=%v", private, err, want)
				}
			}
		})
	}
}

func TestRootDarwinACLTruncation(t *testing.T) {
	for _, count := range []uint32{0, ^uint32(0), 1, 128} {
		b := rootDarwinACLFixture(count)
		for n := 0; n < len(b); n++ {
			for _, private := range []bool{false, true} {
				if !errors.Is(rootDarwinACLPrivacy(b[:n], private), ErrStorage) {
					t.Fatalf("accepted truncated count=%d length=%d private=%v", count, n, private)
				}
			}
		}
	}
}

func TestRootDarwinFlagsSafe(t *testing.T) {
	const benign = uint32(0x00000001 | 0x00008000 | 0x00080000)
	if !rootDarwinFlagsSafe(0) || !rootDarwinFlagsSafe(benign) {
		t.Fatal("known benign flags refused")
	}
	for bit := uint(0); bit < 32; bit++ {
		flag := uint32(1) << bit
		want := flag&benign != 0
		if rootDarwinFlagsSafe(flag) != want || rootDarwinFlagsSafe(flag|benign) != want {
			t.Fatalf("flag %#x: want safe=%v", flag, want)
		}
	}
}
