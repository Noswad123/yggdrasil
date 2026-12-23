//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

func TestAdmissionManifestLimitsKeepClassificationAndClose(t *testing.T) {
	i := destinationInspection(t, destinationTemp(t))
	held := i.file
	m := resourceFixture(resourceFile("file", handoff.MaxFileBytes+1))
	a, err := openApproved(context.Background(), i, m, Approval{}, func(context.Context, *os.File, rootSignature) (storageSample, error) {
		t.Fatal("invalid manifest reached native probe")
		return storageSample{}, nil
	})
	if a != nil || !errors.Is(err, ErrLimit) || !errors.Is(err, handoff.ErrLimitExceeded) {
		t.Fatalf("limit classification: %v %v", a, err)
	}
	destinationClosed(t, held)
}

func TestNativeSamplingOrchestrationDriftAndFailures(t *testing.T) {
	for _, kind := range []string{"success", "filesystem", "initial-geometry", "mount-one", "mount-two", "proof-drift", "geometry-one", "geometry-two", "mount-io", "nvme-io", "geometry-io", "statfs-io", "fsid", "flags", "blocksize", "canceled", "budget"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			identity := rootSignature{dev: unix.Mkdev(259, 2), mount: 42}
			fs := unix.Statfs_t{Type: unix.XFS_SUPER_MAGIC, Bsize: 4096, Frsize: 4096}
			capacity := destinationSample().capacity
			g := xfsGeometry{Blocksize: 4096, Agblocks: 1024, Agcount: 4, Logblocks: 128, Datablocks: 4096, Logstart: 256, UUID: [16]byte{1}, Version: 5}
			mounts, proofs, geometries := 0, 0, 0
			ops := nativeSamples{
				mountinfo: func() ([]byte, error) {
					mounts++
					if kind == "mount-io" {
						return nil, ErrIO
					}
					if kind == "canceled" {
						cancel()
					}
					dev := "259:2"
					if kind == "mount-one" || kind == "mount-two" && mounts == 2 {
						dev = "259:3"
					}
					return []byte("42 1 " + dev + " / /fixture rw - xfs /untrusted-name rw\n"), nil
				},
				nvme: func(device string) (nvmeProof, error) {
					proofs++
					if device != "259:2" {
						t.Fatal("selected unrelated device")
					}
					if kind == "nvme-io" {
						return nvmeProof{}, ErrIO
					}
					if kind == "budget" {
						return nvmeProof{}, ErrLimit
					}
					p := nvmeProof{DataDevice: device, NamespaceDevice: "259:0"}
					if kind == "proof-drift" && proofs == 2 {
						p.NamespaceID = "changed"
					}
					return p, nil
				},
				geometry: func() (xfsGeometry, error) {
					geometries++
					if kind == "geometry-io" {
						return xfsGeometry{}, ErrIO
					}
					fresh := g
					if kind == "geometry-one" || kind == "geometry-two" && geometries == 2 {
						fresh.Logstart++
					}
					return fresh, nil
				},
				statfs: func() (unix.Statfs_t, Capacity, error) {
					fresh := fs
					c := capacity
					c.AvailableBlocks--
					if kind == "statfs-io" {
						return fresh, c, ErrIO
					}
					if kind == "fsid" {
						fresh.Fsid.Val[0]++
					}
					if kind == "flags" {
						fresh.Flags = unix.ST_RDONLY
					}
					if kind == "blocksize" {
						fresh.Bsize++
					}
					return fresh, c, nil
				},
			}
			if kind == "filesystem" {
				fs.Type = unix.EXT4_SUPER_MAGIC
			}
			if kind == "initial-geometry" {
				g.Logstart = 0
			}
			got, err := verifyBackingSamples(ctx, identity, fs, capacity, g, ops)
			if kind == "success" {
				if err != nil || got.dataDevice != "259:2" || got.namespaceDevice != "259:0" || mounts != 2 || proofs != 2 || geometries != 2 || got.capacity.AvailableBlocks != capacity.AvailableBlocks-1 {
					t.Fatalf("samples: %+v %v", got, err)
				}
			} else {
				want := ErrChanged
				switch kind {
				case "filesystem":
					want = ErrUnsupported
				case "initial-geometry", "mount-one", "mount-two":
					want = ErrBacking
				case "mount-io", "nvme-io", "geometry-io", "statfs-io":
					want = ErrIO
				case "canceled":
					want = context.Canceled
				case "budget":
					want = ErrLimit
				}
				if !errors.Is(err, want) || got != (storageSample{}) {
					t.Fatalf("drift/error admitted or misclassified: %+v %v want %v", got, err, want)
				}
				if kind == "canceled" && (mounts != 1 || proofs != 0 || geometries != 0) {
					t.Fatal("canceled sampling advanced native stages")
				}
			}
		})
	}
}

func TestNativeQueryBudgetAndCancellation(t *testing.T) {
	k := kernelMetadata{ctx: context.Background()}
	for range 64 {
		if err := k.budget(); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(k.budget(), ErrLimit) {
		t.Fatal("query budget exceeded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	k = kernelMetadata{ctx: ctx}
	if !errors.Is(k.budget(), context.Canceled) || k.queries != 0 {
		t.Fatal("canceled metadata query advanced")
	}
}
