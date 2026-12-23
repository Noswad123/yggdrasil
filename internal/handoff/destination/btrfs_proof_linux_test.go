//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

// All evidence is fake metadata. No mounts, ioctls, devices or live sysfs.
type btrfsFake struct {
	*nvmeFake
	names       map[string]string
	memberLinks map[string]string
}

func (f *btrfsFake) SingleName(p string) (string, error) {
	if err := f.call("single", p); err != nil {
		return "", err
	}
	if value, ok := f.names[p]; ok {
		return value, nil
	}
	return "", os.ErrNotExist
}

func (f *btrfsFake) LinkDir(p string) (string, error) {
	if err := f.call("link", p); err != nil {
		return "", err
	}
	if value, ok := f.memberLinks[p]; ok {
		return value, nil
	}
	return "", os.ErrNotExist
}

const btrfsTestUUID = "01234567-89ab-cdef-0123-456789abcdef"
const btrfsTestBase = "fs/btrfs/" + btrfsTestUUID
const btrfsTestMember = btrfsTestBase + "/devinfo/7"

func btrfsFixture(partition bool) (btrfsSample, *btrfsFake, nvmeProof) {
	n, _, want := nvmeFixture(partition)
	fsid := [16]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	s := btrfsSample{
		FS:       btrfsFSInfo{Flags: 4, NumDevices: 1, MaxID: 7, FSID: fsid, MetadataUUID: fsid, Nodesize: 16384, Sectorsize: 4096, CloneAlignment: 4096},
		Device:   btrfsDevInfo{ID: 7, UUID: [16]byte{2}, FSID: fsid, Total: 100000, Used: 1},
		Features: btrfsFeatures{CompatRO: 3, Incompat: 0x037b},
		Subvol:   btrfsSubvolInfo{TreeID: 256, UUID: [16]byte{3}, ParentUUID: [16]byte{4}, ReceivedUUID: [16]byte{5}},
		Space: btrfsSpaceInfo{Slots: 64, Count: 4, Rows: [64]btrfsSpaceRow{
			{Flags: 1, Total: 10000, Used: 100},
			{Flags: 0x22, Total: 2000, Used: 20},
			{Flags: 0x24, Total: 3000, Used: 30},
			{Flags: btrfsGlobalReserve, Total: 500, Used: 1},
		}},
	}
	selected := nvmeTestNamespace
	if partition {
		selected = nvmeTestPartition
	}
	f := &btrfsFake{nvmeFake: n,
		names:       map[string]string{btrfsTestBase + "/devinfo": "7", btrfsTestBase + "/devices": "kernel-member-name"},
		memberLinks: map[string]string{btrfsTestBase + "/devices/kernel-member-name": selected},
	}
	for p, value := range map[string]string{
		btrfsTestBase + "/exclusive_operation": "none\n",
		btrfsTestBase + "/metadata_uuid":       btrfsTestUUID + "\n",
		btrfsTestBase + "/temp_fsid":           "0\n",
		btrfsTestMember + "/fsid":              btrfsTestUUID + "\n",
		btrfsTestMember + "/in_fs_metadata":    "1\n",
		btrfsTestMember + "/missing":           "0\n",
		btrfsTestMember + "/replace_target":    "0\n",
		btrfsTestMember + "/writeable":         "1\n",
	} {
		f.texts[p] = value
	}
	for _, group := range []struct {
		name        string
		total, used uint64
	}{{"metadata", 3000, 30}, {"system", 2000, 20}} {
		for attr, value := range map[string]uint64{"total_bytes": group.total, "bytes_used": group.used, "bytes_pinned": 1, "bytes_reserved": 2, "bytes_may_use": 3, "bytes_readonly": 4, "bytes_zone_unusable": 5} {
			f.texts[btrfsTestBase+"/allocation/"+group.name+"/"+attr] = strconv.FormatUint(value, 10) + "\n"
		}
	}
	return s, f, want
}

func TestBtrfsProof(t *testing.T) {
	for _, partition := range []bool{false, true} {
		for _, top := range []bool{false, true} {
			s, f, wantNVMe := btrfsFixture(partition)
			if top {
				s.Subvol = btrfsSubvolInfo{TreeID: 5}
			}
			// The informational DEV_INFO path is never queried or interpreted.
			copy(s.Device.Path[:], "/dev/definitely-not-the-member")
			p, r, err := proveBtrfs(context.Background(), s, f)
			if err != nil || p.NVMe != wantNVMe || p.MemberPath != f.memberLinks[btrfsTestBase+"/devices/kernel-member-name"] || f.calls > 64 {
				t.Fatalf("partition=%t top=%t: %+v, %v, calls=%d", partition, top, p, err, f.calls)
			}
			wantResources := btrfsResources{Metadata: btrfsCounters{3000, 30, 1, 2, 3, 4, 5}, System: btrfsCounters{2000, 20, 1, 2, 3, 4, 5}, GlobalReserve: 500}
			if r != wantResources || p.SubvolTreeID != s.Subvol.TreeID || p.SubvolUUID != s.Subvol.UUID || p.ParentUUID != s.Subvol.ParentUUID || p.ReceivedUUID != s.Subvol.ReceivedUUID {
				t.Fatalf("proof/resources lost: %+v %+v", p, r)
			}
			f.calls = 0
			again, _, err := proveBtrfs(context.Background(), s, f)
			if err != nil || again != p || f.calls > 64 {
				t.Fatalf("second complete pass: %+v, %v, calls=%d", again, err, f.calls)
			}
		}
	}
	s, _, _ := btrfsFixture(false)
	if got := btrfsUUID(s.FS.FSID); got != btrfsTestUUID {
		t.Fatalf("UUID: %q", got)
	}
}

func TestBtrfsLayoutRejects(t *testing.T) {
	cases := map[string]func(*btrfsSample){
		"fs flags absent": func(s *btrfsSample) { s.FS.Flags = 0 },
		"fs flags extra":  func(s *btrfsSample) { s.FS.Flags = 5 },
		"extra device":    func(s *btrfsSample) { s.FS.NumDevices = 2 },
		"missing device":  func(s *btrfsSample) { s.FS.NumDevices = 0 },
		"max id zero":     func(s *btrfsSample) { s.FS.MaxID = 0 },
		"device id":       func(s *btrfsSample) { s.Device.ID = 1 },
		"zero fsid": func(s *btrfsSample) {
			s.FS.FSID = [16]byte{}
			s.FS.MetadataUUID = [16]byte{}
		},
		"metadata uuid":           func(s *btrfsSample) { s.FS.MetadataUUID[0]++ },
		"member fsid":             func(s *btrfsSample) { s.Device.FSID[0]++ },
		"member uuid":             func(s *btrfsSample) { s.Device.UUID = [16]byte{} },
		"member total":            func(s *btrfsSample) { s.Device.Total = 0 },
		"member used":             func(s *btrfsSample) { s.Device.Used = s.Device.Total + 1 },
		"small sector":            func(s *btrfsSample) { s.FS.Sectorsize = 2048 },
		"large sector":            func(s *btrfsSample) { s.FS.Sectorsize = 131072 },
		"odd sector":              func(s *btrfsSample) { s.FS.Sectorsize = 4097 },
		"small node":              func(s *btrfsSample) { s.FS.Nodesize = 2048 },
		"large node":              func(s *btrfsSample) { s.FS.Nodesize = 131072 },
		"odd node":                func(s *btrfsSample) { s.FS.Nodesize = 16385 },
		"clone unit":              func(s *btrfsSample) { s.FS.CloneAlignment = 1 },
		"compat":                  func(s *btrfsSample) { s.Features.Compat = 1 },
		"compat ro absent":        func(s *btrfsSample) { s.Features.CompatRO = 0 },
		"compat ro unknown":       func(s *btrfsSample) { s.Features.CompatRO = 7 },
		"raw RO 1":                func(s *btrfsSample) { s.Subvol.Flags = 1 },
		"raw flag 2":              func(s *btrfsSample) { s.Subvol.Flags = 2 },
		"dead subvol":             func(s *btrfsSample) { s.Subvol.Flags = 1 << 48 },
		"internal tree":           func(s *btrfsSample) { s.Subvol.TreeID = 255 },
		"zero tree":               func(s *btrfsSample) { s.Subvol.TreeID = 0 },
		"subvol uuid":             func(s *btrfsSample) { s.Subvol.UUID = [16]byte{} },
		"top parent":              func(s *btrfsSample) { s.Subvol.TreeID, s.Subvol.ParentID = 5, 256 },
		"top dir":                 func(s *btrfsSample) { s.Subvol.TreeID, s.Subvol.DirID = 5, 1 },
		"slots":                   func(s *btrfsSample) { s.Space.Slots = 4 },
		"missing row":             func(s *btrfsSample) { s.Space.Count = 3 },
		"extra row":               func(s *btrfsSample) { s.Space.Count = 5 },
		"truncated":               func(s *btrfsSample) { s.Space.Count = 64 },
		"overflow count":          func(s *btrfsSample) { s.Space.Count = ^uint64(0) },
		"duplicate":               func(s *btrfsSample) { s.Space.Rows[1] = s.Space.Rows[2] },
		"zero ordinary total":     func(s *btrfsSample) { s.Space.Rows[0].Total, s.Space.Rows[0].Used = 0, 0 },
		"used over total":         func(s *btrfsSample) { s.Space.Rows[0].Used = 10001 },
		"reserve used over total": func(s *btrfsSample) { s.Space.Rows[3].Used = 501 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s, f, _ := btrfsFixture(false)
			mutate(&s)
			p, profiles, err := validateBtrfsLayout(s)
			if !errors.Is(err, ErrBacking) || p != (btrfsProof{}) || profiles != (btrfsProfiles{}) {
				t.Fatalf("layout: %+v %+v %v", p, profiles, err)
			}
			btrfsReject(t, s, f, ErrBacking)
			if f.calls != 0 {
				t.Fatal("invalid layout queried metadata")
			}
		})
	}
	for bit := uint(0); bit < 64; bit++ {
		if (uint64(1)<<bit)&0x037b == 0 {
			s, f, _ := btrfsFixture(false)
			s.Features.Incompat |= uint64(1) << bit
			btrfsReject(t, s, f, ErrBacking)
		}
	}
	for _, flags := range []uint64{0, 3, 5, 6, 7, 0x11, 0x41, 0x81, 0x101, 0x201, 0x401, 0x21, 1 << 63} {
		s, f, _ := btrfsFixture(false)
		s.Space.Rows[0].Flags = flags
		btrfsReject(t, s, f, ErrBacking)
	}
	for row := 0; row < 4; row++ {
		for _, extra := range []uint64{8, 16, 64, 128, 256, 512, 1024, 1 << 63} {
			s, f, _ := btrfsFixture(false)
			s.Space.Rows[row].Flags |= extra
			btrfsReject(t, s, f, ErrBacking)
		}
	}
}

func btrfsReject(t *testing.T, s btrfsSample, f *btrfsFake, want error) {
	t.Helper()
	p, r, err := proveBtrfs(context.Background(), s, f)
	if !errors.Is(err, want) || p != (btrfsProof{}) || r != (btrfsResources{}) || f.calls > 64 {
		t.Fatalf("got %+v %+v %v, calls=%d; want zero evidence and %v", p, r, err, f.calls, want)
	}
}

func TestBtrfsLayoutStableEquality(t *testing.T) {
	s, _, _ := btrfsFixture(false)
	want, _, err := validateBtrfsLayout(s)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*btrfsSample){
		"transactions": func(s *btrfsSample) {
			s.FS.Generation++
			s.Subvol.Generation++
			s.Subvol.Ctrans++
			s.Subvol.Otrans++
			s.Subvol.Strans++
			s.Subvol.Rtrans++
			s.Subvol.Ctime.Sec++
			s.Subvol.Otime.NS++
			s.Subvol.Stime.Sec++
			s.Subvol.Rtime.NS++
		},
		"accounting": func(s *btrfsSample) {
			s.Device.Used++
			for i := 0; i < 4; i++ {
				s.Space.Rows[i].Total++
				s.Space.Rows[i].Used++
			}
		},
		"informational": func(s *btrfsSample) { s.Device.Path[0], s.Subvol.Name[0] = 255, 'x' },
	} {
		t.Run(name, func(t *testing.T) {
			changed := s
			mutate(&changed)
			got, _, err := validateBtrfsLayout(changed)
			if err != nil || got != want {
				t.Fatalf("unstable: %+v %v", got, err)
			}
		})
	}
	for name, mutate := range map[string]func(*btrfsSample){
		"fsid": func(s *btrfsSample) {
			s.FS.FSID[0]++
			s.FS.MetadataUUID = s.FS.FSID
			s.Device.FSID = s.FS.FSID
		},
		"member uuid":      func(s *btrfsSample) { s.Device.UUID[0]++ },
		"member total":     func(s *btrfsSample) { s.Device.Total++ },
		"max id":           func(s *btrfsSample) { s.FS.MaxID, s.Device.ID = 8, 8 },
		"tree":             func(s *btrfsSample) { s.Subvol.TreeID++ },
		"uuid":             func(s *btrfsSample) { s.Subvol.UUID[0]++ },
		"parent":           func(s *btrfsSample) { s.Subvol.ParentUUID[0]++ },
		"received":         func(s *btrfsSample) { s.Subvol.ReceivedUUID[0]++ },
		"node":             func(s *btrfsSample) { s.FS.Nodesize *= 2 },
		"sector":           func(s *btrfsSample) { s.FS.Sectorsize, s.FS.CloneAlignment = 8192, 8192 },
		"features":         func(s *btrfsSample) { s.Features.CompatRO = 0xb },
		"system profile":   func(s *btrfsSample) { s.Space.Rows[1].Flags = 2 },
		"metadata profile": func(s *btrfsSample) { s.Space.Rows[2].Flags = 4 },
	} {
		t.Run(name, func(t *testing.T) {
			changed := s
			mutate(&changed)
			got, _, err := validateBtrfsLayout(changed)
			if err != nil || got == want {
				t.Fatalf("identity drift lost: %+v %v", got, err)
			}
		})
	}
	// No ancestry authorization is inferred from nonzero parent/received UUIDs.
	s.Subvol.ParentID, s.Subvol.DirID = 999, 123
	s.Features.Incompat = 0
	s.Space.Rows[3].Total, s.Space.Rows[3].Used = 0, 0
	s.Space.Rows[0], s.Space.Rows[3] = s.Space.Rows[3], s.Space.Rows[0]
	if _, _, err := validateBtrfsLayout(s); err != nil {
		t.Fatal(err)
	}
}

func TestBtrfsMetadataRejects(t *testing.T) {
	for name, mutate := range map[string]func(*btrfsFake){
		"metadata uuid":       func(f *btrfsFake) { f.texts[btrfsTestBase+"/metadata_uuid"] = strings.ToUpper(btrfsTestUUID) },
		"member fsid":         func(f *btrfsFake) { f.texts[btrfsTestMember+"/fsid"] = "00000000-0000-0000-0000-000000000000" },
		"seeding":             func(f *btrfsFake) { f.texts[btrfsTestBase+"/temp_fsid"] = "1" },
		"missing":             func(f *btrfsFake) { f.texts[btrfsTestMember+"/missing"] = "1" },
		"replace":             func(f *btrfsFake) { f.texts[btrfsTestMember+"/replace_target"] = "1" },
		"not metadata":        func(f *btrfsFake) { f.texts[btrfsTestMember+"/in_fs_metadata"] = "0" },
		"not writable":        func(f *btrfsFake) { f.texts[btrfsTestMember+"/writeable"] = "0" },
		"dev id":              func(f *btrfsFake) { f.names[btrfsTestBase+"/devinfo"] = "8" },
		"noncanonical dev id": func(f *btrfsFake) { f.names[btrfsTestBase+"/devinfo"] = "07" },
		"overflow dev id":     func(f *btrfsFake) { f.names[btrfsTestBase+"/devinfo"] = "18446744073709551616" },
		"crossbinding":        func(f *btrfsFake) { f.links["dev/block/259:0"] = nvmeTestPartition },
		"dead controller":     func(f *btrfsFake) { f.texts[nvmeTestController+"/state"] = "dead" },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := btrfsFixture(false)
			mutate(f)
			btrfsReject(t, s, f, ErrBacking)
		})
	}
	for _, name := range []string{"", ".", "..", "a/b", "a\\b", "a\n", "a\x00", "a\x1f", "a\x7f", strings.Repeat("a", 256)} {
		s, f, _ := btrfsFixture(false)
		f.names[btrfsTestBase+"/devices"] = name
		btrfsReject(t, s, f, ErrBacking)
	}
	for _, link := range []string{"", ".", "..", "../devices/x", "/devices/x", "devices/../x", "devices//x", "devices/x/", "devices/x\x00", "devices/x\t", "devices/x\\y", strings.Repeat("x", 4097)} {
		s, f, _ := btrfsFixture(false)
		f.memberLinks[btrfsTestBase+"/devices/kernel-member-name"] = link
		btrfsReject(t, s, f, ErrBacking)
	}
	for _, numeric := range []string{"0259:0", "259:00", "0:0", "259:4294967296", "259:0\n\n", "259:0\r\n", "259:0 ", "259:0\x00"} {
		s, f, _ := btrfsFixture(false)
		f.texts[nvmeTestNamespace+"/dev"] = numeric
		btrfsReject(t, s, f, ErrBacking)
	}
}

func TestBtrfsCounters(t *testing.T) {
	for _, group := range []string{"metadata", "system"} {
		for _, attr := range []string{"total_bytes", "bytes_used", "bytes_pinned", "bytes_reserved", "bytes_may_use", "bytes_readonly", "bytes_zone_unusable"} {
			p := btrfsTestBase + "/allocation/" + group + "/" + attr
			for _, text := range []string{"", "\n", "00", "01", "+1", "-1", " 1", "1 ", "1\r\n", "1\n\n", "1\x00", "18446744073709551616", strings.Repeat("9", 129)} {
				s, f, _ := btrfsFixture(false)
				f.texts[p] = text
				btrfsReject(t, s, f, ErrBacking)
			}
			if attr == "total_bytes" || attr == "bytes_used" {
				s, f, _ := btrfsFixture(false)
				f.texts[p] = "0\n"
				btrfsReject(t, s, f, ErrChanged)
			} else {
				for _, text := range []string{"0", "0\n", "18446744073709551615", "18446744073709551615\n"} {
					s, f, _ := btrfsFixture(false)
					f.texts[p] = text
					if _, _, err := proveBtrfs(context.Background(), s, f); err != nil {
						t.Fatalf("canonical %s=%q: %v", p, text, err)
					}
				}
			}
		}
	}
}

func TestBtrfsFullProofEquality(t *testing.T) {
	s, f, _ := btrfsFixture(false)
	want, resources, err := proveBtrfs(context.Background(), s, f)
	if err != nil {
		t.Fatal(err)
	}
	s.FS.Generation++
	s.Subvol.Generation++
	s.Subvol.Ctime.Sec++
	s.Device.Used++
	s.Space.Rows[2].Total++
	s.Space.Rows[2].Used++
	s.Space.Rows[3].Total++
	f.texts[btrfsTestBase+"/allocation/metadata/total_bytes"] = "3001"
	f.texts[btrfsTestBase+"/allocation/metadata/bytes_used"] = "31"
	f.texts[btrfsTestBase+"/allocation/metadata/bytes_pinned"] = "999"
	for p, text := range f.texts {
		f.texts[p] = strings.TrimSuffix(text, "\n")
	}
	f.calls = 0
	again, updated, err := proveBtrfs(context.Background(), s, f)
	if err != nil || again != want || updated == resources || updated.Metadata.Pinned != 999 || updated.GlobalReserve != 501 || f.calls > 64 {
		t.Fatalf("dynamic accounting leaked into identity: %+v %+v %v", again, updated, err)
	}
	f.calls = 0
	f.texts[nvmeTestNamespace+"/nsid"] = "2"
	drift, _, err := proveBtrfs(context.Background(), s, f)
	if err != nil || drift == want || drift.NVMe.NamespaceID != "2" {
		t.Fatalf("NVMe identity drift lost: %+v %v", drift, err)
	}
	// Keep the same numeric dev but move every namespace path consistently.
	newNamespace := nvmeTestController + "/nvme0n2"
	links := make(map[string]string)
	for p, target := range f.links {
		links[strings.ReplaceAll(p, nvmeTestNamespace, newNamespace)] = strings.ReplaceAll(target, nvmeTestNamespace, newNamespace)
	}
	f.links = links
	texts := make(map[string]string)
	for p, text := range f.texts {
		texts[strings.ReplaceAll(p, nvmeTestNamespace, newNamespace)] = text
	}
	f.texts = texts
	delete(f.empty, nvmeTestNamespace+"/slaves")
	f.empty[newNamespace+"/slaves"] = nil
	f.memberLinks[btrfsTestBase+"/devices/kernel-member-name"] = newNamespace
	f.calls = 0
	moved, _, err := proveBtrfs(context.Background(), s, f)
	if err != nil || moved == drift || moved.MemberPath != newNamespace || f.calls > 64 {
		t.Fatalf("member path drift lost: %+v %v", moved, err)
	}
}

func TestBtrfsCrossDeviceChange(t *testing.T) {
	s, f, _ := btrfsFixture(false)
	// Ten checkpoint calls, member link, dev, reverse link, then dev again.
	f.after = func(n int) {
		if n == 14 {
			f.texts[nvmeTestNamespace+"/dev"] = "259:9"
		}
	}
	btrfsReject(t, s, f, ErrChanged)
}

func TestBtrfsMissingAndReaderErrors(t *testing.T) {
	_, base, _ := btrfsFixture(false)
	for p := range base.texts {
		t.Run("missing/"+p, func(t *testing.T) {
			s, f, _ := btrfsFixture(false)
			delete(f.texts, p)
			btrfsReject(t, s, f, ErrBacking)
		})
	}
	for p := range base.names {
		s, f, _ := btrfsFixture(false)
		delete(f.names, p)
		btrfsReject(t, s, f, ErrBacking)
	}
	for p := range base.memberLinks {
		s, f, _ := btrfsFixture(false)
		delete(f.memberLinks, p)
		btrfsReject(t, s, f, ErrBacking)
	}
	for _, op := range []string{"read:" + btrfsTestBase + "/exclusive_operation", "single:" + btrfsTestBase + "/devinfo", "single:" + btrfsTestBase + "/devices", "link:" + btrfsTestBase + "/devices/kernel-member-name", "resolve:dev/block/259:0", "read:" + btrfsTestBase + "/allocation/metadata/bytes_used", "empty:" + nvmeTestNamespace + "/slaves"} {
		for _, cause := range []error{ErrLimit, ErrIO, os.ErrPermission} {
			s, f, _ := btrfsFixture(false)
			f.fail[op] = cause
			p, r, err := proveBtrfs(context.Background(), s, f)
			if !errors.Is(err, cause) || !errors.Is(err, ErrBacking) || p != (btrfsProof{}) || r != (btrfsResources{}) {
				t.Fatalf("reader cause lost: %+v %+v %v", p, r, err)
			}
		}
	}
}

func TestBtrfsBracketsAndCancellation(t *testing.T) {
	for _, partition := range []bool{false, true} {
		s, base, _ := btrfsFixture(partition)
		if _, _, err := proveBtrfs(context.Background(), s, base); err != nil {
			t.Fatal(err)
		}
		if base.calls > 64 {
			t.Fatalf("complete pass calls=%d", base.calls)
		}
		for at := 0; at <= base.calls; at++ {
			s, f, _ := btrfsFixture(partition)
			ctx, cancel := context.WithCancel(context.Background())
			if at == 0 {
				cancel()
			}
			f.after = func(n int) {
				if n == at {
					cancel()
				}
			}
			p, r, err := proveBtrfs(ctx, s, f)
			cancel()
			if !errors.Is(err, context.Canceled) || p != (btrfsProof{}) || r != (btrfsResources{}) || f.calls != at {
				t.Fatalf("cancel at %d: %+v %+v %v calls=%d", at, p, r, err, f.calls)
			}
		}
		for _, change := range []struct {
			p, value string
			names    bool
			want     error
		}{
			{btrfsTestBase + "/exclusive_operation", "balance", false, ErrChanged},
			{btrfsTestBase + "/metadata_uuid", "different", false, ErrBacking},
			{btrfsTestBase + "/temp_fsid", "1", false, ErrBacking},
			{btrfsTestMember + "/writeable", "0", false, ErrBacking},
			{btrfsTestMember + "/fsid", "different", false, ErrBacking},
			{btrfsTestMember + "/in_fs_metadata", "0", false, ErrBacking},
			{btrfsTestMember + "/missing", "1", false, ErrBacking},
			{btrfsTestMember + "/replace_target", "1", false, ErrBacking},
			{btrfsTestBase + "/devinfo", "8", true, ErrBacking},
			{btrfsTestBase + "/devices", "new-member", true, ErrChanged},
		} {
			s, f, _ := btrfsFixture(partition)
			// The last ten calls are the second complete checkpoint.
			f.after = func(n int) {
				if n == base.calls-9 {
					if change.names {
						f.names[change.p] = change.value
					} else {
						f.texts[change.p] = change.value
					}
				}
			}
			btrfsReject(t, s, f, change.want)
		}
		for _, cause := range []error{ErrLimit, ErrIO, os.ErrPermission} {
			s, f, _ := btrfsFixture(partition)
			f.after = func(n int) {
				if n == base.calls-9 {
					f.fail["read:"+btrfsTestBase+"/exclusive_operation"] = cause
				}
			}
			btrfsReject(t, s, f, cause)
		}
	}
	s, f, _ := btrfsFixture(false)
	f.texts[btrfsTestBase+"/exclusive_operation"] = "balance"
	btrfsReject(t, s, f, ErrChanged)
	if p, r, err := proveBtrfs(context.Background(), s, nil); !errors.Is(err, ErrBacking) || p != (btrfsProof{}) || r != (btrfsResources{}) {
		t.Fatalf("nil reader: %+v %+v %v", p, r, err)
	}
}
