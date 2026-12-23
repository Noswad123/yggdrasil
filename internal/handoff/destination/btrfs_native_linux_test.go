//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

// Synthetic evidence only: no native profile probe, ioctl, live sysfs or device.
// Owned-tree staging uses production root checks and only its own proc FD pins.
func TestBtrfsNativeABI(t *testing.T) {
	fs, dev, sub, space := btrfsFSInfo{}, btrfsDevInfo{}, btrfsSubvolInfo{}, btrfsSpaceInfo{}
	for _, tc := range []struct {
		name      string
		got, want uintptr
	}{
		{"FS_INFO size", unsafe.Sizeof(fs), 1024},
		{"FS_INFO Flags", unsafe.Offsetof(fs.Flags), 48},
		{"FS_INFO MetadataUUID", unsafe.Offsetof(fs.MetadataUUID), 64},
		{"DEV_INFO size", unsafe.Sizeof(dev), 4096},
		{"DEV_INFO FSID", unsafe.Offsetof(dev.FSID), 40},
		{"DEV_INFO Path", unsafe.Offsetof(dev.Path), 3072},
		{"features", unsafe.Sizeof(btrfsFeatures{}), 24},
		{"subvolume size", unsafe.Sizeof(sub), 504},
		{"subvolume TreeID", unsafe.Offsetof(sub.TreeID), 0},
		{"subvolume Flags", unsafe.Offsetof(sub.Flags), 288},
		{"subvolume UUID", unsafe.Offsetof(sub.UUID), 296},
		{"subvolume Reserved", unsafe.Offsetof(sub.Reserved), 440},
		{"timespec", unsafe.Sizeof(btrfsTime{}), 16},
		{"space buffer", unsafe.Sizeof(space), 1552},
		{"space header", unsafe.Offsetof(space.Rows), 16},
		{"space row", unsafe.Sizeof(btrfsSpaceRow{}), 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("LP64 ABI = %d; want %d", tc.got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name      string
		got, want uint64
	}{
		{"FS_INFO", btrfsFSInfoRequest, 0x8400941f},
		{"DEV_INFO", btrfsDevInfoRequest, 0xd000941e},
		{"features", btrfsFeaturesRequest, 0x80189439},
		{"space", btrfsSpaceRequest, 0xc0109414},
		{"subvolume", btrfsSubvolRequest, 0x81f8943c},
	} {
		if tc.got != tc.want {
			t.Errorf("%s request = %#x; want %#x", tc.name, tc.got, tc.want)
		}
	}
	if size := (uint64(btrfsSpaceRequest) >> 16) & 0x3fff; size != 16 || size == uint64(unsafe.Sizeof(space)) {
		t.Fatalf("SPACE_INFO encodes %d bytes, not the 16-byte header", size)
	}
	for _, tc := range []struct {
		name          string
		request, size uint64
		direction     uint64
		number        uint64
	}{
		{"FS_INFO", btrfsFSInfoRequest, uint64(unsafe.Sizeof(btrfsFSInfo{})), 2, 31},
		{"DEV_INFO", btrfsDevInfoRequest, uint64(unsafe.Sizeof(btrfsDevInfo{})), 3, 30},
		{"FEATURES", btrfsFeaturesRequest, uint64(unsafe.Sizeof(btrfsFeatures{})), 2, 57},
		{"SPACE_INFO", btrfsSpaceRequest, 16, 3, 20},
		{"SUBVOL_INFO", btrfsSubvolRequest, uint64(unsafe.Sizeof(btrfsSubvolInfo{})), 2, 60},
	} {
		if (tc.request>>16)&0x3fff != tc.size || tc.request>>30 != tc.direction || (tc.request>>8)&0xff != 0x94 || tc.request&0xff != tc.number {
			t.Fatalf("%s request fields do not encode native structure: %#x", tc.name, tc.request)
		}
	}
}

type btrfsNativeFixture struct {
	identity                       rootSignature
	fs                             unix.Statfs_t
	capacity                       Capacity
	s                              btrfsSample
	q                              btrfsNativeQueries
	samples, proofs, mounts, stats int
}

func newBtrfsNativeFixture(t *testing.T, partition bool, tree uint64, epoch uint64) *btrfsNativeFixture {
	t.Helper()
	s, _, _ := btrfsFixture(partition)
	if tree == 5 {
		s.Subvol = btrfsSubvolInfo{TreeID: 5}
	} else {
		s.Subvol.TreeID = tree
	}
	s.FS.Generation, s.Subvol.Generation = epoch, epoch
	// Large logical headroom is still supplied as matching SPACE_INFO/sysfs
	// evidence, never by manufacturing a validated dynamicResources pointer.
	s.Device.Total = 1 << 40
	s.Space.Rows[1].Total, s.Space.Rows[2].Total = 16<<20, 256<<20
	f := &btrfsNativeFixture{
		identity: rootSignature{dev: unix.Mkdev(0, 73), mount: 42},
		fs:       unix.Statfs_t{Type: unix.BTRFS_SUPER_MAGIC, Bsize: 4096, Frsize: 4096, Fsid: unix.Fsid{Val: [2]int32{7, 9}}},
		capacity: destinationSample().capacity,
		s:        s,
	}
	f.capacity.Files, f.capacity.FreeInodes = 0, 0
	f.q = btrfsNativeQueries{
		sample: func() (btrfsSample, error) {
			f.samples++
			return f.s, nil
		},
		metadata: func() btrfsMetadata {
			f.proofs++
			_, metadata, _ := btrfsFixture(partition)
			for _, group := range []struct {
				name string
				row  int
			}{{"system", 1}, {"metadata", 2}} {
				metadata.texts[btrfsTestBase+"/allocation/"+group.name+"/total_bytes"] = strconv.FormatUint(f.s.Space.Rows[group.row].Total, 10)
				metadata.texts[btrfsTestBase+"/allocation/"+group.name+"/bytes_used"] = strconv.FormatUint(f.s.Space.Rows[group.row].Used, 10)
			}
			return metadata
		},
		mountinfo: func() ([]byte, error) {
			f.mounts++
			// Neither anonymous root st_dev nor this mountinfo device is the
			// selected 259:0 namespace or 259:2 partition. Only MountID joins.
			return []byte(fmt.Sprintf("42 1 0:91 /descriptive /owned rw - btrfs /untrusted-source rw,subvolid=%d\n", f.s.Subvol.TreeID)), nil
		},
		statfs: func() (unix.Statfs_t, Capacity, error) {
			f.stats++
			return f.fs, f.capacity, nil
		},
	}
	return f
}

func (f *btrfsNativeFixture) verify(ctx context.Context) (storageSample, error) {
	return verifyBtrfsSamples(ctx, f.identity, f.fs, f.capacity, f.q)
}

func TestBtrfsNativeStableIdentityAndOrdinaryProgress(t *testing.T) {
	for _, partition := range []bool{false, true} {
		for _, tree := range []uint64{5, 256} {
			t.Run(fmt.Sprintf("partition=%t/tree=%d", partition, tree), func(t *testing.T) {
				f := newBtrfsNativeFixture(t, partition, tree, 1)
				before, err := f.verify(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if f.samples != 4 || f.proofs != 2 || f.mounts != 2 || f.stats != 1 {
					t.Fatalf("query counts: %+v", f)
				}
				wantDevice := "259:0"
				if partition {
					wantDevice = "259:2"
				}
				if before.filesystem != "btrfs" || before.profile != btrfsProfile || before.dataDevice != wantDevice || before.namespaceDevice != "259:0" || len(before.fingerprint) != 64 || before.dynamic == nil || !before.dynamic.validated {
					t.Fatalf("lost validated evidence: %+v", before)
				}
				key, _, err := validateBtrfsLayout(f.s)
				if err != nil {
					t.Fatal(err)
				}
				f.samples, f.proofs, f.mounts, f.stats = 0, 0, 0, 0
				mountinfo := f.q.mountinfo
				f.q.mountinfo = func() ([]byte, error) {
					data, err := mountinfo()
					if f.mounts == 2 {
						data = bytes.Replace(data, []byte("0:91"), []byte("0:92"), 1)
					}
					return data, err
				}
				statfs := f.q.statfs
				f.q.statfs = func() (unix.Statfs_t, Capacity, error) {
					fs, capacity, err := statfs()
					capacity.AvailableBlocks--
					return fs, capacity, err
				}
				f.q.sample = func() (btrfsSample, error) {
					f.samples++
					f.s.FS.Generation++
					f.s.Subvol.Generation++
					f.s.Subvol.Ctrans++
					f.s.Device.Used++
					for i := 0; i < 4; i++ {
						f.s.Space.Rows[i].Used++
						f.s.Space.Rows[i].Total++
					}
					return f.s, nil
				}
				after, err := f.verify(context.Background())
				if err != nil {
					t.Fatalf("ordinary accounting/transaction progress refused: %v", err)
				}
				freshKey, _, err := validateBtrfsLayout(f.s)
				if err != nil || freshKey != key || after.fingerprint != before.fingerprint || f.samples != 4 || f.proofs != 2 || after.capacity.AvailableBlocks != before.capacity.AvailableBlocks-1 || after.dynamic == nil || *after.dynamic == *before.dynamic {
					t.Fatalf("RootProofKey changed or accounting frozen: %+v %+v %v", before, after, err)
				}
				// referenceEpochNote: root 5 need not have a UUID; root 256 must.
				// Transaction epochs are not root/subvolume identity or ancestry.
				otherEpoch := newBtrfsNativeFixture(t, partition, tree, 999)
				other, err := otherEpoch.verify(context.Background())
				if err != nil || other.fingerprint != before.fingerprint {
					t.Fatalf("epoch entered identity: %v", err)
				}
			})
		}
	}
}

func TestBtrfsNativeLateSampleDrift(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*btrfsSample)
		want   error
	}{
		"layout":          {func(s *btrfsSample) { s.FS.NumDevices = 2 }, ErrBacking},
		"unknown-feature": {func(s *btrfsSample) { s.Features.Incompat |= 1 << 63 }, ErrBacking},
		"feature-drift":   {func(s *btrfsSample) { s.Features.CompatRO = 0xb }, ErrChanged},
		"profile-drift":   {func(s *btrfsSample) { s.Space.Rows[2].Flags = 4 }, ErrChanged},
		"fsid": {func(s *btrfsSample) {
			s.FS.FSID[0]++
			s.FS.MetadataUUID = s.FS.FSID
			s.Device.FSID = s.FS.FSID
		}, ErrChanged},
		"metadata-uuid": {func(s *btrfsSample) { s.FS.MetadataUUID[0]++ }, ErrBacking},
		"readonly":      {func(s *btrfsSample) { s.Subvol.Flags = 1 }, ErrBacking},
		"member-uuid":   {func(s *btrfsSample) { s.Device.UUID[0]++ }, ErrChanged},
		"subvolume":     {func(s *btrfsSample) { s.Subvol.UUID[0]++ }, ErrChanged},
	} {
		for _, at := range []int{2, 4} {
			t.Run(fmt.Sprintf("%s/sample=%d", name, at), func(t *testing.T) {
				f := newBtrfsNativeFixture(t, false, 256, 1)
				f.q.sample = func() (btrfsSample, error) {
					f.samples++
					s := f.s
					if f.samples == at {
						tc.mutate(&s)
					}
					return s, nil
				}
				got, err := f.verify(context.Background())
				if !errors.Is(err, tc.want) || got != (storageSample{}) || f.samples != at || f.stats != 0 {
					t.Fatalf("late evidence admitted: %+v %v; want %v at %d", got, err, tc.want, at)
				}
			})
		}
	}
}

func TestBtrfsNativeSecondProofAndMountRefusals(t *testing.T) {
	for _, kind := range []string{"mount-id", "subvolid", "root-device", "member", "topology", "member-link"} {
		t.Run(kind, func(t *testing.T) {
			f := newBtrfsNativeFixture(t, false, 256, 1)
			mountinfo, metadata := f.q.mountinfo, f.q.metadata
			f.q.mountinfo = func() ([]byte, error) {
				data, err := mountinfo()
				if f.mounts == 2 {
					switch kind {
					case "mount-id":
						data = bytes.Replace(data, []byte("42 "), []byte("43 "), 1)
					case "subvolid":
						data = bytes.Replace(data, []byte("subvolid=256"), []byte("subvolid=257"), 1)
					case "root-device":
						data = bytes.Replace(data, []byte("0:91"), []byte("0:091"), 1)
					}
				}
				return data, err
			}
			f.q.metadata = func() btrfsMetadata {
				q := metadata().(*btrfsFake)
				if f.proofs == 2 {
					switch kind {
					case "member":
						q.texts[btrfsTestMember+"/missing"] = "1"
					case "topology":
						q.texts[nvmeTestNamespace+"/nsid"] = "2"
					case "member-link":
						q.memberLinks[btrfsTestBase+"/devices/kernel-member-name"] = nvmeTestPartition
					}
				}
				return q
			}
			got, err := f.verify(context.Background())
			want := ErrBacking
			if kind == "topology" {
				want = ErrChanged
			}
			if !errors.Is(err, want) || got != (storageSample{}) || f.stats != 0 {
				t.Fatalf("second pass: %+v %v; want %v", got, err, want)
			}
		})
	}
}

func TestBtrfsNativeFinalStatContradictions(t *testing.T) {
	for name, mutate := range map[string]func(*unix.Statfs_t, *Capacity){
		"fsid":          func(fs *unix.Statfs_t, _ *Capacity) { fs.Fsid.Val[0]++ },
		"type":          func(fs *unix.Statfs_t, _ *Capacity) { fs.Type = unix.EXT4_SUPER_MAGIC },
		"block-unit":    func(fs *unix.Statfs_t, _ *Capacity) { fs.Bsize = 8192 },
		"fragment-unit": func(fs *unix.Statfs_t, _ *Capacity) { fs.Frsize = 8192 },
		"flags":         func(fs *unix.Statfs_t, _ *Capacity) { fs.Flags = unix.ST_RDONLY },
		"capacity-unit": func(_ *unix.Statfs_t, c *Capacity) { c.AllocationUnit = 8192 },
		"readonly":      func(_ *unix.Statfs_t, c *Capacity) { c.ReadOnly = true },
		"files":         func(_ *unix.Statfs_t, c *Capacity) { c.Files = 1 },
		"free-inodes":   func(_ *unix.Statfs_t, c *Capacity) { c.FreeInodes = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newBtrfsNativeFixture(t, false, 256, 1)
			f.q.statfs = func() (unix.Statfs_t, Capacity, error) {
				f.stats++
				fs, c := f.fs, f.capacity
				mutate(&fs, &c)
				return fs, c, nil
			}
			got, err := f.verify(context.Background())
			if got != (storageSample{}) || !(errors.Is(err, ErrChanged) || errors.Is(err, ErrResources)) || f.samples != 4 || f.proofs != 2 || f.stats != 1 {
				t.Fatalf("final contradictory stat admitted: %+v %v", got, err)
			}
		})
	}
}

func TestBtrfsNativeInitialRefusals(t *testing.T) {
	for _, kind := range []string{"nil-context", "type", "files", "free-inodes", "readonly", "unit"} {
		t.Run(kind, func(t *testing.T) {
			f := newBtrfsNativeFixture(t, false, 256, 1)
			ctx, want := context.Background(), ErrResources
			switch kind {
			case "nil-context":
				ctx, want = nil, ErrUnsafe
			case "type":
				f.fs.Type, want = unix.EXT4_SUPER_MAGIC, ErrUnsupported
			case "files":
				f.capacity.Files = 1
			case "free-inodes":
				f.capacity.FreeInodes = 1
			case "readonly":
				f.capacity.ReadOnly = true
			case "unit":
				f.capacity.AllocationUnit, want = 8192, ErrUnsupported
			}
			got, err := f.verify(ctx)
			if !errors.Is(err, want) || got != (storageSample{}) || f.proofs != 0 || f.mounts != 0 || f.stats != 0 {
				t.Fatalf("initial contradiction: %+v %v; want %v", got, err, want)
			}
		})
	}
}

func TestBtrfsNativeCancellationAndErrorWrapping(t *testing.T) {
	for _, at := range []string{"before", "sample", "mount", "metadata", "statfs"} {
		t.Run("cancel/"+at, func(t *testing.T) {
			f := newBtrfsNativeFixture(t, false, 256, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sample, mount, metadata, statfs := f.q.sample, f.q.mountinfo, f.q.metadata, f.q.statfs
			switch at {
			case "before":
				cancel()
			case "sample":
				f.q.sample = func() (btrfsSample, error) {
					s, err := sample()
					cancel()
					return s, err
				}
			case "mount":
				f.q.mountinfo = func() ([]byte, error) {
					b, err := mount()
					cancel()
					return b, err
				}
			case "metadata":
				f.q.metadata = func() btrfsMetadata {
					q := metadata().(*btrfsFake)
					q.after = func(int) { cancel() }
					return q
				}
			case "statfs":
				f.q.statfs = func() (unix.Statfs_t, Capacity, error) {
					fs, c, err := statfs()
					cancel()
					return fs, c, err
				}
			}
			got, err := f.verify(ctx)
			if !errors.Is(err, context.Canceled) || got != (storageSample{}) {
				t.Fatalf("cancellation: %+v %v", got, err)
			}
			if at == "before" && (f.samples != 0 || f.mounts != 0 || f.proofs != 0 || f.stats != 0) {
				t.Fatal("pre-canceled query advanced")
			}
		})
	}
	for _, at := range []string{"sample-one", "sample-four", "mount", "metadata", "statfs"} {
		for _, cause := range []error{ErrIO, ErrLimit, os.ErrPermission} {
			t.Run("error/"+at+"/"+cause.Error(), func(t *testing.T) {
				f := newBtrfsNativeFixture(t, false, 256, 1)
				wrapped := fmt.Errorf("synthetic query: %w", cause)
				switch at {
				case "sample-one", "sample-four":
					f.q.sample = func() (btrfsSample, error) {
						f.samples++
						if at == "sample-one" || f.samples == 4 {
							return btrfsSample{}, wrapped
						}
						return f.s, nil
					}
				case "mount":
					f.q.mountinfo = func() ([]byte, error) { return nil, wrapped }
				case "metadata":
					metadata := f.q.metadata
					f.q.metadata = func() btrfsMetadata {
						q := metadata().(*btrfsFake)
						q.fail["read:"+btrfsTestBase+"/exclusive_operation"] = wrapped
						return q
					}
				case "statfs":
					f.q.statfs = func() (unix.Statfs_t, Capacity, error) { return unix.Statfs_t{}, Capacity{}, wrapped }
				}
				got, err := f.verify(context.Background())
				if !errors.Is(err, cause) || got != (storageSample{}) || at == "metadata" && !errors.Is(err, ErrBacking) {
					t.Fatalf("cause/zero sample lost: %+v %v; want %v", got, err, cause)
				}
			})
		}
	}
}

func TestBtrfsNativeHeldRootAdmissionAndStage(t *testing.T) {
	const oldPolicy = "ygg.destination.v1;linux-amd64-arm64;statx-mnt-id;xfs-geometry5-internal-log-zero-rt-capacity;direct-pcie-nvme;private0700-safe-ancestors;root-entries128;dirs20000;objects16;bytes=2rounded+65536objects+67108864;inodes=objects+max1024ceil10pct"
	oldSum := sha256.Sum256([]byte(oldPolicy))
	oldDigest := hex.EncodeToString(oldSum[:])
	newPolicyDigest := PolicyDigest()
	if oldDigest == newPolicyDigest || !strings.HasPrefix(policy, "ygg.destination.v2;") {
		t.Fatal("Btrfs policy did not acquire a new identity")
	}
	for _, kind := range []string{"stage", "old-admission-policy", "old-stage-policy", "old-snapshot-policy", "changed-root"} {
		t.Run(kind, func(t *testing.T) {
			root := filepath.Join(destinationTemp(t), "root")
			destinationMkdir(t, root)
			destinationFile(t, filepath.Join(root, "retained"), "owned retained bytes")
			retained := destinationState(t, filepath.Join(root, "retained"))
			data := "owned synthetic Btrfs-backed payload"
			sum := sha256.Sum256([]byte(data))
			m := resourceFixture(handoff.File{Path: "src/file", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular})
			i := destinationInspection(t, root)
			held, identity := i.file, i.chain[len(i.chain)-1]
			probes := 0
			probe := func(ctx context.Context, file *os.File, state rootSignature) (storageSample, error) {
				probes++
				if file != held || state != identity {
					t.Fatal("held root signature or descriptor substituted")
				}
				f := newBtrfsNativeFixture(t, true, 256, uint64(probes))
				// Keep the real owned-tree signature unchanged. Fake only storage
				// observations and join its actual MountID, not its real st_dev.
				f.identity = state
				f.q.mountinfo = func() ([]byte, error) {
					return []byte(fmt.Sprintf("%d 1 0:91 / /owned rw - btrfs ignored rw,subvolid=256\n", state.mount)), nil
				}
				sample, err := f.verify(ctx)
				if err == nil && (f.samples != 4 || f.proofs != 2) {
					t.Fatal("private probe skipped complete Btrfs validation")
				}
				return sample, err
			}
			approval := destinationApproval(t, i, m)
			if kind == "old-admission-policy" {
				approval.DestinationPolicyDigest = oldDigest
			}
			before := destinationState(t, root)
			a, err := openApproved(context.Background(), i, m, approval, probe)
			if a != nil {
				t.Cleanup(func() { _ = a.Close() })
			}
			if kind == "old-admission-policy" {
				if a != nil || !errors.Is(err, ErrApproval) || probes != 0 {
					t.Fatalf("old admission policy accepted: %v", err)
				}
				destinationClosed(t, held)
				if !reflect.DeepEqual(before, destinationState(t, root)) {
					t.Fatal("old approval changed tree")
				}
				return
			}
			if err != nil || a == nil {
				t.Fatalf("validated private admission: %v", err)
			}
			snapshot := a.Snapshot()
			if a.file != held || i.file != nil || snapshot.Root != i.Ref() || snapshot.DestinationPolicyDigest != newPolicyDigest || snapshot.InodeAccounting != "dynamic_not_reported" || snapshot.Capacity.Files != 0 || snapshot.Capacity.FreeInodes != 0 || snapshot.MetadataHeadroom != (256<<20)-30-15-500 || snapshot.SystemHeadroom != (16<<20)-20-15 {
				t.Fatalf("descriptive accounting or held root lost: %+v", snapshot)
			}
			if !errors.Is(CheckCapacity(snapshot.Requirements, snapshot.Capacity), ErrResources) {
				t.Fatal("public capacity inferred inodes from zeros")
			}
			if !reflect.DeepEqual(before, destinationState(t, root)) {
				t.Fatal("admission wrote tree")
			}
			stageApproval := newStageApproval(t, a, m)
			switch kind {
			case "old-stage-policy":
				stageApproval.DestinationPolicyDigest = oldDigest
			case "old-snapshot-policy":
				a.snapshot.DestinationPolicyDigest = oldDigest
			case "changed-root":
				// Both paths remain under the same framework-owned temporary tree.
				if err := os.Rename(root, filepath.Join(filepath.Dir(root), "held")); err != nil {
					t.Fatal(err)
				}
				destinationMkdir(t, root)
			}
			wire := stageTestEncode(t, m, map[string]string{"src/file": data})
			reader := bytes.NewReader(wire)
			stageBefore := destinationState(t, root)
			result, err := stage(context.Background(), a, m, stageApproval, reader, stageDeps{probe: probe, io: nativeStageIO()})
			destinationClosed(t, held)
			if a.file != nil {
				t.Fatal("stage retained consumed admission")
			}
			if kind != "stage" {
				want := ErrApproval
				if kind == "changed-root" {
					want = ErrChanged
				}
				if !errors.Is(err, want) || result.Receipt != nil || result.Creation != "not_attempted" || probes != 1 || !reflect.DeepEqual(stageBefore, destinationState(t, root)) {
					t.Fatalf("pre-effect refusal: %+v %v probes=%d", result, err, probes)
				}
				if kind != "changed-root" && reader.Len() != len(wire) {
					t.Fatal("old destination policy read stream bytes")
				}
				return
			}
			if err != nil || result.Receipt == nil || result.Disposition != "receiver_ready" || result.Transfer != "verified" || result.Publication != "acknowledged" || result.Receipt.DestinationPolicyDigest != newPolicyDigest || probes != 3 {
				t.Fatalf("private Btrfs stage: %+v %v probes=%d", result, err, probes)
			}
			stageTestBytes(t, filepath.Join(root, snapshot.Namespace, "source/src/file"), []byte(data))
			if !reflect.DeepEqual(retained, destinationState(t, filepath.Join(root, "retained"))) {
				t.Fatal("stage changed retained work")
			}
		})
	}
}
