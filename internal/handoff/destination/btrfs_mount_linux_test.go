//go:build linux && (amd64 || arm64)

package destination

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func btrfsMountFixture(root, device, mountOptions, superOptions string) []byte {
	return []byte(fmt.Sprintf("42 1 %s %s /destination %s - btrfs /dev/ignored %s\n", device, root, mountOptions, superOptions))
}

func TestBtrfsMountSupportedRootsAndAnonymousDevices(t *testing.T) {
	for _, tc := range []struct {
		root string
		tree uint64
	}{
		{"/", 5}, {"/@home", 256}, {"/@home/interior", 256}, {"/alias", 9876543210},
		{`/@home/with\040space`, 256}, {`/@home/with\011tab`, 256},
		{`/@home/with\012newline`, 256}, {`/@home/with\134slash`, 256},
	} {
		for _, device := range []string{"0:1", "0:999", "259:42"} {
			super := fmt.Sprintf("rw,ssd,space_cache=v2,subvolid=%d,subvol=%s", tc.tree, tc.root)
			data := btrfsMountFixture(tc.root, device, "rw,relatime", super)
			if err := matchBtrfsMount(data, 42, tc.tree); err != nil {
				t.Fatalf("root %q tree %d device %s: %v", tc.root, tc.tree, device, err)
			}
		}
	}
}

func TestBtrfsMountSupportedOptions(t *testing.T) {
	for _, mount := range []string{
		"rw", "rw,relatime", "rw,noatime,nodiratime", "rw,strictatime,lazytime,seclabel,nosuid,nodev,noexec",
	} {
		for _, extra := range []string{
			"", ",ssd", ",nossd,nossd_spread", ",ssd,ssd_spread", ",discard", ",discard=async", ",nodiscard",
			",space_cache=v2", ",compress=zlib", ",compress=zlib:9", ",compress=lzo", ",compress=zstd:15",
			",compress-force=zstd:1", ",compress-force=lzo", ",datacow,datasum,noautodefrag", ",flushoncommit", ",noflushoncommit",
			",commit=300,thread_pool=1024,max_inline=65536,metadata_ratio=1024,user_subvol_rm_allowed", ",max_inline=0,metadata_ratio=0",
		} {
			data := btrfsMountFixture("/@home", "0:99", mount, "rw,subvolid=256"+extra)
			if err := matchBtrfsMount(data, 42, 256); err != nil {
				t.Fatalf("mount %q extra %q: %v", mount, extra, err)
			}
		}
	}
}

func TestBtrfsMountOptionRefusals(t *testing.T) {
	for _, extra := range []string{
		"ro", "rw", "nobarrier", "degraded", "rescue", "rescue=all", "nologreplay", "norecovery", "usebackuproot",
		"autodefrag", "nodatacow", "nodatasum", "future_token", "barrier", "ssd=1", "ssd,nossd", "ssd,ssd",
		"ssd_spread,nossd_spread", "discard,nodiscard", "discard=sync", "discard=async,discard", "space_cache=v1", "space_cache",
		"compress", "compress=none", "compress=zstd:16", "compress=zlib:10", "compress=lzo:1", "compress=zstd:0",
		"compress=zstd:01", "compress=zstd:-1", "compress=zstd:1:2", "compress=zstd,compress-force=zstd",
		"commit=0", "commit=301", "commit=01", "thread_pool=0", "thread_pool=1025", "max_inline=65537", "metadata_ratio=1025",
		"commit=1,commit=2", "flushoncommit,noflushoncommit", "subvolid=256", "subvol=/a,subvol=/b", "subvol=relative",
		"subvol=/a/../b", `subvol=/bad\041escape`, "", "datacow=1", "user_subvol_rm_allowed=1",
	} {
		t.Run("super/"+extra, func(t *testing.T) {
			data := btrfsMountFixture("/", "0:1", "rw", "rw,subvolid=256,"+extra)
			if err := matchBtrfsMount(data, 42, 256); !errors.Is(err, ErrBacking) {
				t.Fatalf("unsafe super option %q: %v", extra, err)
			}
		})
	}
	for _, mount := range []string{"ro", "relatime", "rw,ro", "rw,rw", "rw,relatime,noatime", "rw,nodev,nodev", "rw,unknown", "rw,ssd", "rw,relatime=1", "rw,"} {
		if err := matchBtrfsMount(btrfsMountFixture("/", "0:1", mount, "rw,subvolid=256"), 42, 256); !errors.Is(err, ErrBacking) {
			t.Fatalf("unsafe mount options %q: %v", mount, err)
		}
	}
	for _, super := range []string{"ro,subvolid=256", "subvolid=256", "rw", "rw,subvolid=0256", "rw,subvolid=5", "rw,subvolid=18446744073709551616"} {
		if err := matchBtrfsMount(btrfsMountFixture("/", "0:1", "rw", super), 42, 256); !errors.Is(err, ErrBacking) {
			t.Fatalf("unsafe super options %q: %v", super, err)
		}
	}
}

func TestBtrfsMountIdentityAndLayoutRefusals(t *testing.T) {
	base := string(btrfsMountFixture("/@home", "0:1", "rw,relatime", "rw,subvolid=256,subvol=/@home"))
	for name, data := range map[string]string{
		"missing ID":          strings.Replace(base, "42 ", "43 ", 1),
		"duplicate ID":        base + base,
		"leading zero ID":     "0" + base,
		"negative ID":         "-" + base,
		"zero ID":             strings.Replace(base, "42 ", "0 ", 1),
		"overflow ID":         strings.Replace(base, "42 ", "18446744073709551616 ", 1),
		"parent":              strings.Replace(base, "42 1 ", "42 01 ", 1),
		"fstype":              strings.Replace(base, " - btrfs ", " - xfs ", 1),
		"missing separator":   strings.Replace(base, " - ", " ", 1),
		"extra separator":     strings.Replace(base, " - ", " - - ", 1),
		"extra field":         strings.TrimSuffix(base, "\n") + " extra\n",
		"double space":        strings.Replace(base, "42 1", "42  1", 1),
		"tab layout":          strings.Replace(base, "42 1", "42\t1", 1),
		"empty line":          base + "\n",
		"bad unrelated ID":    "01 unrelated\n" + base,
		"major leading zero":  strings.Replace(base, "0:1", "00:1", 1),
		"minor leading zero":  strings.Replace(base, "0:1", "0:01", 1),
		"device extra colon":  strings.Replace(base, "0:1", "0:1:2", 1),
		"device overflow":     strings.Replace(base, "0:1", "4294967296:1", 1),
		"relative root":       strings.Replace(base, " /@home ", " @home ", 1),
		"unclean root":        strings.Replace(base, " /@home ", " /a/../@home ", 1),
		"trailing slash":      strings.Replace(base, " /@home ", " /@home/ ", 1),
		"unknown escape":      strings.Replace(base, " /@home ", ` /bad\141 `, 1),
		"truncated escape":    strings.Replace(base, " /@home ", ` /bad\04 `, 1),
		"raw carriage return": strings.Replace(base, " /@home ", " /bad\r ", 1),
		"relative mountpoint": strings.Replace(base, "/destination", "destination", 1),
		"duplicate optional":  strings.Replace(base, " - ", " shared:1 shared:2 - ", 1),
		"bad optional":        strings.Replace(base, " - ", " shared:01 - ", 1),
		"unknown optional":    strings.Replace(base, " - ", " future:1 - ", 1),
		"excess fields":       strings.Replace(base, " - ", strings.Repeat(" shared:1", 65)+" - ", 1),
		"excess options":      strings.Replace(base, "rw,relatime", "rw"+strings.Repeat(",nodev", 65), 1),
		"oversize path":       strings.Replace(base, " /@home ", " /"+strings.Repeat("x", 4096)+" ", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := matchBtrfsMount([]byte(data), 42, 256); !errors.Is(err, ErrBacking) {
				t.Fatalf("layout refusal: %v", err)
			}
		})
	}
	for _, tree := range []uint64{0, 1, 6, 255, 257} {
		if err := matchBtrfsMount([]byte(base), 42, tree); !errors.Is(err, ErrBacking) {
			t.Fatalf("invalid/mismatched tree %d: %v", tree, err)
		}
	}
	if err := matchBtrfsMount([]byte(base), 0, 256); !errors.Is(err, ErrBacking) {
		t.Fatalf("zero requested mount ID: %v", err)
	}
}

func TestBtrfsMountInputBounds(t *testing.T) {
	base := btrfsMountFixture("/", "0:1", "rw", "rw,subvolid=5")
	for _, data := range [][]byte{
		nil, base[:len(base)-1], []byte("42 \x00\n"),
		[]byte("42 " + strings.Repeat("x", 16<<10) + "\n"),
		[]byte(strings.Repeat("x", 1<<20) + "\n"),
	} {
		if err := matchBtrfsMount(data, 42, 5); !errors.Is(err, ErrLimit) {
			t.Fatalf("input bound refusal: %v", err)
		}
	}
	// An unrelated filesystem's options and paths are outside this proof.
	data := append([]byte("7 arbitrary unrelated filesystem fields\n"), base...)
	if err := matchBtrfsMount(data, 42, 5); err != nil {
		t.Fatalf("unrelated metadata overparsed: %v", err)
	}
	data = []byte(strings.Replace(string(base), " - ", " shared:1 master:2 propagate_from:3 - ", 1))
	if err := matchBtrfsMount(data, 42, 5); err != nil {
		t.Fatalf("ordinary propagation fields: %v", err)
	}
	// Source pathname is descriptive, not compared with a DEV_INFO member path.
	data = []byte(strings.Replace(string(base), "/dev/ignored", "none", 1))
	if err := matchBtrfsMount(data, 42, 5); err != nil {
		t.Fatalf("source pathname used as authority: %v", err)
	}
}
