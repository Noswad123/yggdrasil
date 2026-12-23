//go:build linux && (amd64 || arm64)

package destination_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/transfer"
)

// Do not create fixtures unless the runner has selected safe, physical,
// disk-backed cache storage. t.TempDir owns cleanup, including failure paths.
func collectFixtureRoot(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TMPDIR")
	cache, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(base) || !filepath.IsAbs(cache) {
		t.Skip("runner must supply a disk-backed cache TMPDIR")
	}
	physical, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Skipf("runner TMPDIR unavailable: %v", err)
	}
	cache, err = filepath.EvalSymlinks(cache)
	if err != nil {
		t.Skipf("runner cache unavailable: %v", err)
	}
	if physical != filepath.Clean(base) || !strings.HasPrefix(physical, filepath.Join(cache, "agent-test-runs")+"/") {
		t.Skip("TMPDIR must be physical and beneath the runner's cache/agent-test-runs")
	}
	for p := physical; ; p = filepath.Dir(p) {
		var s unix.Stat_t
		collectMust(t, unix.Lstat(p, &s))
		var fs unix.Statfs_t
		collectMust(t, unix.Statfs(p, &fs))
		if s.Mode&unix.S_IFMT != unix.S_IFDIR || s.Mode&(0022|unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) != 0 || (s.Uid != 0 && s.Uid != uint32(os.Geteuid())) || fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
			t.Skip("TMPDIR requires safe ancestors on disk-backed storage")
		}
		if p == "/" {
			break
		}
	}
	root := t.TempDir()
	collectMust(t, os.Chmod(root, 0700))
	var s unix.Stat_t
	collectMust(t, unix.Lstat(root, &s))
	if s.Mode != unix.S_IFDIR|0700 || s.Uid != uint32(os.Geteuid()) {
		t.Fatal("fixture root is not owned and private")
	}
	return root
}

func collectMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func collectDigest(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	collectMust(t, err)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Only fixture-owned names are inspected, never a source-tree walk. Omit atime
// but retain ctime, mtime, ownership, inode, mode and link counts as well as bytes.
func collectSnapshot(t *testing.T, root string, names []string) map[string]string {
	t.Helper()
	state := map[string]string{}
	for _, name := range names {
		path := filepath.Join(root, name)
		var s unix.Stat_t
		err := unix.Lstat(path, &s)
		if errors.Is(err, unix.ENOENT) {
			state[name] = "absent"
			continue
		}
		collectMust(t, err)
		state[name] = fmt.Sprintf("%d:%d:%o:%d:%d:%d:%d:%v:%v", s.Dev, s.Ino, s.Mode, s.Uid, s.Gid, s.Nlink, s.Size, s.Mtim, s.Ctim)
		switch s.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			b, err := os.ReadFile(path)
			collectMust(t, err)
			state[name] += ":" + string(b)
		case unix.S_IFLNK:
			link, err := os.Readlink(path)
			collectMust(t, err)
			state[name] += ":" + link
		}
	}
	return state
}

func collectMembers(t *testing.T, root string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	collectMust(t, err)
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("members of %s: %v, want %v", root, got, want)
	}
}

func TestPublishedCollectRetainRoundTrip(t *testing.T) {
	for _, scenario := range []string{"mixed", "all-deleted", "no-changes"} {
		t.Run(scenario, func(t *testing.T) {
			localRoot := collectFixtureRoot(t) // Check storage before either fixture.
			root, base, originalReceipt, source := destination.PublishedCollectFixture(t)
			ctx := context.Background()
			wantData := map[string]string{"deleted": "gone\n", "mode": "mode\n", "modified": "old\n", "unchanged": "same\n"}
			wantChanges := []handoff.Change{}
			write := func(path, data string) {
				t.Helper()
				collectMust(t, os.WriteFile(filepath.Join(source, path), []byte(data), 0600))
			}
			// Explicit fixture edits model work after acknowledged publication.
			switch scenario {
			case "mixed":
				write("added", "new\n")
				write("modified", "edited\n")
				collectMust(t, os.Remove(filepath.Join(source, "deleted")))
				collectMust(t, os.Chmod(filepath.Join(source, "mode"), 0700))
				delete(wantData, "deleted")
				wantData["added"], wantData["modified"] = "new\n", "edited\n"
				wantChanges = []handoff.Change{{Path: "added", Action: handoff.Add}, {Path: "deleted", Action: handoff.Delete}, {Path: "mode", Action: handoff.Modify}, {Path: "modified", Action: handoff.Modify}}
			case "all-deleted":
				for _, f := range base.Files {
					collectMust(t, os.Remove(filepath.Join(source, f.Path)))
					delete(wantData, f.Path)
					wantChanges = append(wantChanges, handoff.Change{Path: f.Path, Action: handoff.Delete})
				}
			}
			collectMust(t, os.Mkdir(filepath.Join(source, ".cache"), 0700))
			write(".cache/opaque", "unselected\n")
			collectMust(t, unix.Mkfifo(filepath.Join(source, "unselected-fifo"), 0600))
			collectMust(t, os.Symlink("missing", filepath.Join(source, "unselected-link")))
			paths := []string{"absent-new", "added", "deleted", "mode", "modified", "unchanged"}
			approval := handoff.Approval{Approved: true, Digest: strings.Repeat("b", 64), Paths: paths}
			captureID := "44444444-4444-4444-8444-444444444444"
			baselineDigest, err := base.Digest()
			collectMust(t, err)
			receiptDigest, err := destination.WorkspaceReceiptDigest(base, originalReceipt)
			collectMust(t, err)
			// Correlation comes from trusted fixture inputs, not received headers.
			expected := remotecollect.Expected{OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation,
				CaptureID: captureID, BaselineDigest: baselineDigest, WorkspaceReceiptDigest: receiptDigest, CurrentPolicyDigest: approval.Digest}
			r := remotecollect.Request{Root: root, Baseline: base, Receipt: originalReceipt, CaptureID: captureID, CurrentApproval: approval,
				Excluded: []string{}, Confirmed: true, AcknowledgedWorkspace: true, Quiescent: true}
			collectMust(t, r.Validate())
			wantFiles := []handoff.File{}
			var total int64
			for path, data := range wantData {
				total += int64(len(data))
				sum := sha256.Sum256([]byte(data))
				mode := handoff.Regular
				if scenario == "mixed" && path == "mode" {
					mode = handoff.Executable
				}
				wantFiles = append(wantFiles, handoff.File{Path: path, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Mode: mode})
			}
			sort.Slice(wantFiles, func(i, j int) bool { return wantFiles[i].Path < wantFiles[j].Path })
			namespace := filepath.Dir(source)
			controls := []string{"intent.json", "manifest.json", "ready.json", "source", "verified.json"}
			collectMembers(t, namespace, controls)
			beforeControls := collectSnapshot(t, namespace, controls)
			names := append(append([]string{".", ".cache", ".cache/opaque", "unselected-fifo", "unselected-link"}, paths...), "missing")
			beforeSource := collectSnapshot(t, source, names)
			info, err := os.Lstat(source)
			collectMust(t, err)
			if info.Mode() != os.ModeDir|0700 {
				t.Fatal("published source must remain private 0700")
			}
			watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			collectMust(t, err)
			t.Cleanup(func() { collectMust(t, unix.Close(watch)) })
			for _, path := range []string{".cache", ".cache/opaque"} {
				_, err = unix.InotifyAddWatch(watch, filepath.Join(source, path), unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY)
				collectMust(t, err)
			}
			var events [512]byte
			// Positive control proves this inode's data opens are observable.
			_, err = os.ReadFile(filepath.Join(source, ".cache", "opaque"))
			collectMust(t, err)
			n, err := unix.Read(watch, events[:])
			collectMust(t, err)
			if n == 0 {
				t.Fatal("inotify positive control produced no events")
			}
			var output bytes.Buffer
			collectMust(t, remotecollect.Produce(ctx, r, &output))
			// The independent helper uses the same fixed producer only after
			// strict intent decoding and separate CLI acknowledgment/confirmation.
			intent := remotecollect.Intent{Contract: remotecollect.IntentContract, Version: remotecollect.Version,
				RootPath: root.Path, RootIdentity: root.Identity, Receipt: originalReceipt, Baseline: base,
				CaptureID: captureID, PolicyDigest: approval.Digest, Paths: paths, Excluded: []string{}}
			intentData, err := json.Marshal(intent)
			collectMust(t, err)
			intentDigest, err := intent.Digest()
			collectMust(t, err)
			var helperOutput, diagnostic bytes.Buffer
			code := collecthelper.Run(ctx, []string{"capture", "--confirm-intent", intentDigest, "--acknowledge-workspace", "--quiescent"},
				bytes.NewReader(intentData), &helperOutput, &diagnostic)
			if code != 0 || diagnostic.Len() != 0 || !bytes.Equal(output.Bytes(), helperOutput.Bytes()) {
				t.Fatalf("helper differs from approved producer: exit=%d diagnostics=%q", code, diagnostic.String())
			}
			n, err = unix.Read(watch, events[:])
			if n > 0 || !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("producer opened/accessed/wrote unselected cache: %d, %v", n, err)
			}
			d, err := remotecollect.Open(ctx, bytes.NewReader(output.Bytes()), expected, base, approval)
			collectMust(t, err)
			c := d.Collection()
			if c.OperationID != expected.OperationID || c.WorkspaceID != expected.WorkspaceID || c.Incarnation != expected.Incarnation || c.CaptureID != captureID || c.BaselineDigest != baselineDigest || !reflect.DeepEqual(c.Changes, wantChanges) || !reflect.DeepEqual(c.Files, wantFiles) {
				t.Fatalf("incomplete or incorrect collection: %+v", c)
			}
			collectMust(t, c.ValidateAgainst(base, approval))
			for _, f := range d.Manifest().Files {
				var data bytes.Buffer
				collectMust(t, d.ReadFile(&data))
				if data.String() != wantData[f.Path] {
					t.Fatalf("decoded %s: %q", f.Path, data.String())
				}
			}
			verified, err := d.Finish() // bytes.Reader exposes actual EOF, not a limited prefix.
			collectMust(t, err)
			h := d.Header()
			manifest := d.Manifest()
			manifestDigest, err := manifest.Digest()
			collectMust(t, err)
			if h.CaptureID != captureID || h.BaselineDigest != baselineDigest || h.WorkspaceReceiptDigest != receiptDigest || h.CurrentPolicyDigest != approval.Digest || h.CollectionDigest != collectDigest(t, c) || h.ReturnManifestDigest != manifestDigest || manifest.PolicyDigest != approval.Digest || !reflect.DeepEqual(manifest.Files, wantFiles) {
				t.Fatalf("capture header/manifest bindings: %+v", h)
			}
			if verified.Disposition != "capture_stream_verified" || verified.HeaderDigest != collectDigest(t, h) || verified.CaptureID != captureID || verified.BaselineDigest != baselineDigest || verified.WorkspaceReceiptDigest != receiptDigest || verified.CurrentPolicyDigest != approval.Digest || verified.CollectionDigest != h.CollectionDigest || verified.ReturnManifestDigest != manifestDigest || verified.Transfer.Disposition != "stream_verified" {
				t.Fatalf("capture verification: %+v", verified)
			}
			wantTransfer := transfer.Verified{Contract: transfer.VerificationContract, Version: transfer.Version, Disposition: "stream_verified",
				OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: approval.Digest,
				ManifestDigest: manifestDigest, Files: len(wantFiles), Bytes: total}
			if verified.Transfer != wantTransfer {
				t.Fatalf("nested transfer verification: %+v, want %+v", verified.Transfer, wantTransfer)
			}
			// Locate the ORIGINAL transfer prefix only after the decoder accepted
			// the header. No re-encoding, reconstructed framing or new protocol.
			wire := output.Bytes()
			prefix := len(remotecollect.Magic) + 4
			if len(wire) < prefix {
				t.Fatal("missing capture framing")
			}
			headerLen := uint64(binary.BigEndian.Uint32(wire[len(remotecollect.Magic):prefix]))
			if headerLen == 0 || headerLen > remotecollect.MaxHeaderBytes || headerLen > uint64(len(wire)-prefix) {
				t.Fatal("capture header offset out of bounds")
			}
			suffix := wire[prefix+int(headerLen):]
			if !bytes.HasPrefix(suffix, []byte(transfer.Magic)) {
				t.Fatal("capture suffix is not the existing transfer protocol")
			}
			spec := collect.RecoverySpec{Baseline: base, Collection: d.Collection(), Approval: approval}
			// Trusted low-level caller, disjoint private disk-backed toy storage
			// only. This is NOT public Mac Recover or native storage qualification.
			rr, err := collect.Retain(ctx, localRoot, spec, io.NopCloser(bytes.NewReader(suffix)))
			collectMust(t, err)
			wantReceipt := collect.RecoveryReceipt{Contract: "ygg.handoff.recovery.v1", Disposition: "verified", OperationID: base.OperationID,
				WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: captureID, Directory: filepath.Join(localRoot, "collect-"+captureID),
				BaselineDigest: baselineDigest, CollectionDigest: collectDigest(t, c), PolicyDigest: approval.Digest, ManifestDigest: manifestDigest, Files: len(wantFiles), Bytes: total}
			if rr != wantReceipt {
				t.Fatalf("recovery receipt: %+v, want %+v", rr, wantReceipt)
			}
			for name, value := range map[string]any{"ready.json": rr, "baseline.json": base, "collection.json": c, "returned-manifest.json": manifest} {
				got, err := os.ReadFile(filepath.Join(rr.Directory, name))
				collectMust(t, err)
				want, err := json.Marshal(value)
				collectMust(t, err)
				if !bytes.Equal(got, want) {
					t.Fatalf("retained %s differs", name)
				}
			}
			collectMembers(t, rr.Directory, []string{"baseline.json", "collection.json", "files", "ready.json", "returned-manifest.json"})
			ordinals := []string{}
			for i, f := range wantFiles {
				name := fmt.Sprintf("%06d.bin", i)
				ordinals = append(ordinals, name)
				path := filepath.Join(rr.Directory, "files", name)
				got, err := os.ReadFile(path)
				collectMust(t, err)
				info, err := os.Lstat(path)
				collectMust(t, err)
				if string(got) != wantData[f.Path] || info.Mode() != 0600 {
					t.Fatalf("ordinal %s bytes/mode differ", name)
				}
			}
			collectMembers(t, filepath.Join(rr.Directory, "files"), ordinals)
			for _, path := range append([]string{"source", ".cache"}, paths...) {
				if _, err := os.Lstat(filepath.Join(rr.Directory, path)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("source path materialized as recovery target %s: %v", path, err)
				}
			}
			// Reject malformed original transfer suffixes without publishing ready.
			for _, fault := range []string{"tampered", "truncated", "trailing"} {
				t.Run(fault, func(t *testing.T) {
					bad := append([]byte{}, suffix...)
					switch fault {
					case "tampered":
						bad[0] ^= 1
					case "truncated":
						bad = bad[:len(bad)-1]
					case "trailing":
						bad = append(bad, 'x')
					}
					badRoot := collectFixtureRoot(t)
					r, err := collect.Retain(ctx, badRoot, spec, io.NopCloser(bytes.NewReader(bad)))
					if err == nil || r.Disposition == "verified" {
						t.Fatal("malformed stream retained as verified")
					}
					if _, err := os.Lstat(filepath.Join(badRoot, "collect-"+captureID, "ready.json")); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("malformed stream published readiness: %v", err)
					}
				})
			}
			collectMembers(t, namespace, controls)
			if !reflect.DeepEqual(beforeControls, collectSnapshot(t, namespace, controls)) || !reflect.DeepEqual(beforeSource, collectSnapshot(t, source, names)) {
				t.Fatal("capture/recovery changed source or namespace controls beyond atime")
			}
			// Verified readiness is retained evidence, never future application
			// authority, native qualification, or transport/process ACK evidence.
		})
	}
}
