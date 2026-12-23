//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

// The parent runner supplies a disk-backed TMPDIR with safe physical ancestors.
// Do not fall back to the host's temporary directory or repair its permissions.
func destinationTemp(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TMPDIR")
	if !filepath.IsAbs(base) {
		t.Fatal("runner must supply an absolute disk-backed TMPDIR")
	}
	physical, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"/tmp", "/dev/shm", "/proc", "/sys", "/dev"} {
		if physical == forbidden || strings.HasPrefix(physical, forbidden+"/") {
			t.Fatalf("runner TMPDIR must be disk-backed outside %s", forbidden)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, physical+string(os.PathSeparator)) {
		t.Fatal("temporary fixture escaped runner TMPDIR")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func destinationMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
}

func destinationFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func destinationOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func destinationInspection(t *testing.T, path string) *Inspection {
	t.Helper()
	i, err := InspectRoot(context.Background(), path)
	if err != nil {
		t.Fatalf("InspectRoot(%q): %v", path, err)
	}
	t.Cleanup(func() { _ = i.Close() })
	// Keep a cleanup reference even after the single-use field is cleared.
	held := i.file
	t.Cleanup(func() { _ = held.Close() })
	return i
}

func destinationApproval(t *testing.T, i *Inspection, m handoff.Export) Approval {
	t.Helper()
	digest, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return Approval{Approved: true, Quiescent: true, Root: i.Ref(), ManifestDigest: digest, DestinationPolicyDigest: PolicyDigest()}
}

func destinationSample() storageSample {
	return storageSample{
		filesystem: "fake-xfs", profile: "synthetic-only", dataDevice: "259:2", namespaceDevice: "259:0",
		capacity: Capacity{AllocationUnit: 4096, Blocks: 1 << 24, FreeBlocks: 1 << 23, AvailableBlocks: 1 << 22, Files: 1 << 20, FreeInodes: 1 << 19},
	}
}

// Readdir may update atime. Compare identities, modes, sizes and mtimes instead.
func destinationState(t *testing.T, path string) []string {
	t.Helper()
	var state []string
	err := filepath.WalkDir(path, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		s := info.Sys().(*syscall.Stat_t)
		state = append(state, fmt.Sprintf("%s:%d:%d:%v:%d:%v", p, s.Dev, s.Ino, info.Mode(), info.Size(), info.ModTime()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func destinationClosed(t *testing.T, held *os.File) {
	t.Helper()
	if _, err := held.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("original os.File remains open: Stat error %v", err)
	}
}

func destinationRefused(t *testing.T, ctx context.Context, i *Inspection, m handoff.Export, a Approval, want error, calls int, probe func(context.Context, *os.File, rootSignature) (storageSample, error)) {
	t.Helper()
	held := i.file
	before := destinationState(t, i.ref.Path)
	n := 0
	got, err := openApproved(ctx, i, m, a, func(ctx context.Context, f *os.File, s rootSignature) (storageSample, error) {
		n++
		return probe(ctx, f, s)
	})
	if got != nil {
		t.Cleanup(func() { _ = got.Close() })
		t.Fatal("refusal returned an admission")
	}
	if !errors.Is(err, want) || n != calls || i.file != nil {
		t.Fatalf("refusal: err=%v, calls=%d, consumed=%t; want %v, %d", err, n, i.file == nil, want, calls)
	}
	destinationClosed(t, held)
	if after := destinationState(t, i.ref.Path); !reflect.DeepEqual(before, after) {
		t.Fatalf("admission refusal wrote fixture: before=%v after=%v", before, after)
	}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInspectRootHeldReference(t *testing.T) {
	root := destinationTemp(t)
	i := destinationInspection(t, root)
	s, err := signature(i.file)
	if err != nil {
		t.Fatal(err)
	}
	want := RootRef{Path: root, Identity: fmt.Sprintf("%x:%x:%x", s.dev, s.ino, s.mount)}
	if i.Ref() != want || !safeDirectory(s, true) || len(i.chain) != len(strings.Split(strings.TrimPrefix(root, "/"), "/"))+1 || i.chain[len(i.chain)-1] != s {
		t.Fatalf("inspection did not retain exact reference: %+v, %+v", i, want)
	}
	held := i.file
	info, err := held.Stat()
	if err != nil {
		t.Fatal(err)
	}
	pathInfo, err := os.Stat(root)
	if err != nil || !os.SameFile(info, pathInfo) {
		t.Fatalf("held descriptor differs from root: %v", err)
	}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	destinationClosed(t, held)
	if err := i.Close(); err != nil || i.file != nil || i.Ref() != want {
		t.Fatalf("non-idempotent close: %v", err)
	}
}

func TestOpenApprovedSyntheticSuccess(t *testing.T) {
	root := destinationTemp(t)
	destinationFile(t, filepath.Join(root, "retained"), "unchanged")
	i := destinationInspection(t, root)
	held, ref := i.file, i.Ref()
	m := resourceFixture(resourceFile("src/file", 4097))
	a := destinationApproval(t, i, m)
	before := destinationState(t, root)
	sample := destinationSample()
	calls := 0
	got, err := openApproved(context.Background(), i, m, a, func(_ context.Context, f *os.File, s rootSignature) (storageSample, error) {
		calls++
		if f != held || s != i.chain[len(i.chain)-1] {
			t.Fatal("probe did not receive reviewed descriptor and signature")
		}
		return sample, nil
	})
	if got != nil {
		t.Cleanup(func() { _ = got.Close() })
	}
	if err != nil || got == nil || calls != 1 || i.file != nil || got.file != held {
		t.Fatalf("synthetic admission: %+v, %v, calls=%d", got, err, calls)
	}
	req, err := PlanResources(m, 4096)
	if err != nil {
		t.Fatal(err)
	}
	want := Snapshot{Root: ref, Namespace: "workspace-" + m.WorkspaceID, ManifestDigest: a.ManifestDigest, DestinationPolicyDigest: PolicyDigest(), Filesystem: sample.filesystem, Profile: sample.profile, DataDevice: sample.dataDevice, NamespaceDevice: sample.namespaceDevice, Requirements: req, Capacity: sample.capacity}
	if got.Snapshot() != want {
		t.Fatalf("snapshot = %+v; want %+v", got.Snapshot(), want)
	}
	if _, err := held.Stat(); err != nil {
		t.Fatalf("admission did not hold descriptor: %v", err)
	}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := openApproved(context.Background(), i, m, a, func(context.Context, *os.File, rootSignature) (storageSample, error) {
		t.Fatal("reused inspection reached probe")
		return storageSample{}, nil
	})
	if again != nil {
		t.Cleanup(func() { _ = again.Close() })
	}
	if again != nil || !errors.Is(err, ErrUnsafe) {
		t.Fatalf("reused inspection accepted: %v", err)
	}
	if _, err := held.Stat(); err != nil {
		t.Fatalf("reuse refusal closed admission descriptor: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, want.Namespace)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("namespace was created: %v", err)
	}
	if after := destinationState(t, root); !reflect.DeepEqual(before, after) {
		t.Fatalf("root changed: %v -> %v", before, after)
	}
	if err := got.Close(); err != nil {
		t.Fatal(err)
	}
	destinationClosed(t, held)
	if err := got.Close(); err != nil || got.file != nil || got.Snapshot() != want {
		t.Fatalf("non-idempotent admission close: %v", err)
	}
}

func TestOpenApprovedPreflightRefusals(t *testing.T) {
	for _, name := range []string{"approval", "quiescent", "root-path", "root-identity", "digest", "destination-policy", "source-policy", "invalid-manifest", "nil-context", "cancel"} {
		t.Run(name, func(t *testing.T) {
			i := destinationInspection(t, destinationTemp(t))
			m := resourceFixture(resourceFile("file", 1))
			a := destinationApproval(t, i, m)
			ctx := context.Background()
			want := ErrApproval
			switch name {
			case "approval":
				a.Approved = false
			case "quiescent":
				a.Quiescent = false
			case "root-path":
				a.Root.Path += "-other"
			case "root-identity":
				a.Root.Identity += "0"
			case "digest":
				a.ManifestDigest = strings.Repeat("b", 64)
			case "destination-policy":
				a.DestinationPolicyDigest = strings.Repeat("b", 64)
			case "source-policy":
				m.PolicyDigest = strings.Repeat("b", 64)
			case "invalid-manifest":
				m.Files[0].Path = "../file"
				want = ErrManifest
			case "nil-context":
				ctx, want = nil, ErrUnsafe
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			}
			destinationRefused(t, ctx, i, m, a, want, 0, func(context.Context, *os.File, rootSignature) (storageSample, error) {
				t.Fatal("preflight refusal reached probe")
				return storageSample{}, nil
			})
		})
	}
}

func TestInspectRootUnsafePaths(t *testing.T) {
	for _, name := range []string{"symlink-root", "symlink-ancestor", "writable-ancestor", "sticky-ancestor", "wrong-root-mode", "sticky-root"} {
		t.Run(name, func(t *testing.T) {
			base := destinationTemp(t)
			parent := filepath.Join(base, "parent")
			destinationMkdir(t, parent)
			root := filepath.Join(parent, "root")
			destinationMkdir(t, root)
			path := root
			switch name {
			case "symlink-root":
				path = filepath.Join(parent, "link")
				if err := os.Symlink("root", path); err != nil {
					t.Fatal(err)
				}
			case "symlink-ancestor":
				if err := os.Symlink("parent", filepath.Join(base, "link")); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(base, "link", "root")
			case "writable-ancestor":
				if err := os.Chmod(parent, 0722); err != nil {
					t.Fatal(err)
				}
			case "sticky-ancestor":
				if err := os.Chmod(parent, 0700|os.ModeSticky); err != nil {
					t.Fatal(err)
				}
			case "wrong-root-mode":
				if err := os.Chmod(root, 0750); err != nil {
					t.Fatal(err)
				}
			case "sticky-root":
				if err := os.Chmod(root, 0700|os.ModeSticky); err != nil {
					t.Fatal(err)
				}
			}
			i, err := InspectRoot(context.Background(), path)
			if i != nil {
				t.Cleanup(func() { _ = i.Close() })
			}
			if i != nil || !errors.Is(err, ErrUnsafe) {
				t.Fatalf("unsafe path accepted: %+v, %v", i, err)
			}
		})
	}
}

func TestSafeDirectorySyntheticOwnershipAndModes(t *testing.T) {
	valid := rootSignature{uid: uint32(os.Geteuid()), mode: unix.S_IFDIR | 0700}
	if !safeDirectory(valid, true) || !safeDirectory(valid, false) {
		t.Fatal("private owned directory refused")
	}
	for _, mode := range []uint32{unix.S_IFREG | 0700, unix.S_IFLNK | 0700, unix.S_IFDIR | 0777, unix.S_IFDIR | 0700 | unix.S_ISVTX, unix.S_IFDIR | 0700 | unix.S_ISUID, unix.S_IFDIR | 0700 | unix.S_ISGID} {
		s := valid
		s.mode = mode
		if safeDirectory(s, true) || safeDirectory(s, false) {
			t.Errorf("unsafe mode %#o accepted", mode)
		}
	}
	other := valid
	// A synthetic UID distinct from both the caller and root; no chown needed.
	other.uid = 1
	if other.uid == valid.uid {
		other.uid = 2
	}
	if safeDirectory(other, true) || safeDirectory(other, false) {
		t.Fatal("untrusted synthetic owner accepted")
	}
	ancestor := valid
	ancestor.uid, ancestor.mode = 0, unix.S_IFDIR|0755
	if !safeDirectory(ancestor, false) || safeDirectory(ancestor, true) {
		t.Fatal("safe root-owned ancestor confused with private final root")
	}
}

func TestOpenApprovedIdentityDrift(t *testing.T) {
	for _, name := range []string{"root-replaced", "ancestor-replaced", "root-permissions", "ancestor-permissions", "mount-signature", "ancestor-mount-signature"} {
		t.Run(name, func(t *testing.T) {
			base := destinationTemp(t)
			parent := filepath.Join(base, "parent")
			destinationMkdir(t, parent)
			root := filepath.Join(parent, "root")
			destinationMkdir(t, root)
			i := destinationInspection(t, root)
			m := resourceFixture()
			a := destinationApproval(t, i, m)
			switch name {
			case "root-replaced":
				if err := os.Rename(root, root+"-old"); err != nil {
					t.Fatal(err)
				}
				destinationMkdir(t, root)
			case "ancestor-replaced":
				if err := os.Rename(parent, parent+"-old"); err != nil {
					t.Fatal(err)
				}
				destinationMkdir(t, parent)
				// Retain the exact root inode under a different ancestor inode.
				if err := os.Rename(filepath.Join(parent+"-old", "root"), root); err != nil {
					t.Fatal(err)
				}
			case "root-permissions":
				if err := os.Chmod(root, 0750); err != nil {
					t.Fatal(err)
				}
			case "ancestor-permissions":
				if err := os.Chmod(parent, 0750); err != nil {
					t.Fatal(err)
				}
			case "mount-signature":
				i.chain[len(i.chain)-1].mount ^= 1
			case "ancestor-mount-signature":
				i.chain[len(i.chain)-2].mount ^= 1
			}
			destinationRefused(t, context.Background(), i, m, a, ErrChanged, 0, func(context.Context, *os.File, rootSignature) (storageSample, error) {
				t.Fatal("identity drift reached probe")
				return storageSample{}, nil
			})
		})
	}
}

func TestOpenApprovedExistingNamespace(t *testing.T) {
	for _, kind := range []string{"file", "directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := destinationTemp(t)
			m := resourceFixture()
			path := filepath.Join(root, "workspace-"+m.WorkspaceID)
			switch kind {
			case "file":
				destinationFile(t, path, "do not adopt")
			case "directory":
				destinationMkdir(t, path)
			case "symlink":
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
			}
			i := destinationInspection(t, root)
			destinationRefused(t, context.Background(), i, m, destinationApproval(t, i, m), ErrNamespace, 0, func(context.Context, *os.File, rootSignature) (storageSample, error) {
				t.Fatal("existing namespace reached probe")
				return storageSample{}, nil
			})
		})
	}
}

func TestOpenApprovedRootEntryBoundary(t *testing.T) {
	for _, count := range []int{127, 128} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			root := destinationTemp(t)
			for n := 0; n < count; n++ {
				destinationFile(t, filepath.Join(root, fmt.Sprintf("retained-%03d", n)), "")
			}
			i := destinationInspection(t, root)
			m := resourceFixture()
			a := destinationApproval(t, i, m)
			probe := func(context.Context, *os.File, rootSignature) (storageSample, error) { return destinationSample(), nil }
			if count == 128 {
				destinationRefused(t, context.Background(), i, m, a, ErrLimit, 0, probe)
				return
			}
			before := destinationState(t, root)
			got, err := openApproved(context.Background(), i, m, a, probe)
			if got != nil {
				t.Cleanup(func() { _ = got.Close() })
			}
			if err != nil || got == nil {
				t.Fatalf("127 entries refused: %v", err)
			}
			if after := destinationState(t, root); !reflect.DeepEqual(before, after) {
				t.Fatal("boundary admission wrote root")
			}
		})
	}
}

func TestOpenApprovedProbeRefusals(t *testing.T) {
	for _, name := range []string{"bytes", "inodes", "unit", "io", "cancel", "probe-drift"} {
		t.Run(name, func(t *testing.T) {
			i := destinationInspection(t, destinationTemp(t))
			m := resourceFixture(resourceFile("file", 1))
			a := destinationApproval(t, i, m)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			want := ErrResources
			if name == "io" {
				want = ErrIO
			} else if name == "cancel" {
				want = context.Canceled
			} else if name == "probe-drift" {
				want = ErrChanged
			}
			destinationRefused(t, ctx, i, m, a, want, 1, func(context.Context, *os.File, rootSignature) (storageSample, error) {
				s := destinationSample()
				switch name {
				case "bytes":
					s.capacity.AvailableBlocks = 1
				case "inodes":
					s.capacity.FreeInodes = 1
				case "unit":
					s.capacity.AllocationUnit = 0
				case "io":
					return storageSample{}, ErrIO
				case "cancel":
					cancel()
				case "probe-drift":
					// Synthetic stale mount identity, without mounts or fixture writes.
					i.chain[len(i.chain)-1].mount ^= 1
				}
				return s, nil
			})
		})
	}
}
