//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

type stageTestFixture struct {
	root, namespace string
	manifest        handoff.Export
	data            map[string]string
	wire            []byte
	admission       *Admission
	approval        StageApproval
	held            *os.File
	deps            stageDeps
	closed          []*os.File
}

func newStageApproval(t *testing.T, a *Admission, m handoff.Export) StageApproval {
	t.Helper()
	digest, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return StageApproval{Confirmed: true, Quiescent: true, Root: a.Snapshot().Root,
		ManifestDigest: digest, DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest()}
}

func stageTestEncode(t *testing.T, m handoff.Export, data map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := transfer.Encode(context.Background(), &out, m, func(file handoff.File) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(data[file.Path])), nil
	}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func newStageTestFixture(t *testing.T, files ...stageTreeTestFile) *stageTestFixture {
	t.Helper()
	f := &stageTestFixture{root: filepath.Join(destinationTemp(t), "root"), manifest: resourceFixture(), data: map[string]string{}}
	destinationMkdir(t, f.root)
	for _, file := range files {
		sum := sha256.Sum256([]byte(file.data))
		mode := handoff.Regular
		if file.executable {
			mode = handoff.Executable
		}
		f.manifest.Files = append(f.manifest.Files, handoff.File{Path: file.path, Size: int64(len(file.data)), SHA256: hex.EncodeToString(sum[:]), Mode: mode})
		f.data[file.path] = file.data
	}
	sort.Slice(f.manifest.Files, func(i, j int) bool { return f.manifest.Files[i].Path < f.manifest.Files[j].Path })
	f.wire = stageTestEncode(t, f.manifest, f.data)
	i := destinationInspection(t, f.root)
	probe := func(context.Context, *os.File, rootSignature) (storageSample, error) { return destinationSample(), nil }
	var err error
	f.admission, err = openApproved(context.Background(), i, f.manifest, destinationApproval(t, i, f.manifest), probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.admission.Close() })
	f.held = f.admission.file
	t.Cleanup(func() { _ = f.held.Close() })
	f.approval = newStageApproval(t, f.admission, f.manifest)
	f.namespace = filepath.Join(f.root, f.admission.Snapshot().Namespace)
	f.deps = stageDeps{probe: probe, io: nativeStageIO()}
	closeFile := f.deps.io.close
	f.deps.io.close = func(file *os.File) error {
		f.closed = append(f.closed, file)
		return closeFile(file)
	}
	t.Cleanup(func() {
		for _, file := range f.closed {
			destinationClosed(t, file)
			_ = file.Close()
		}
	})
	return f
}

func (f *stageTestFixture) run(t *testing.T) (StageResult, error) {
	t.Helper()
	result, err := stage(context.Background(), f.admission, f.manifest, f.approval, bytes.NewReader(f.wire), f.deps)
	if f.admission.file != nil {
		t.Error("stage did not consume admission")
	}
	destinationClosed(t, f.held)
	return result, err
}

func TestStageCancellationDuringFinalCloseKeepsPublicationUnknown(t *testing.T) {
	f := newStageTestFixture(t, stageTreeTestFile{path: "main.ts", data: "owned fixture\n"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closeFile := f.deps.io.close
	f.deps.io.close = func(file *os.File) error {
		err := closeFile(file)
		if file == f.held {
			cancel()
		}
		return err
	}
	result, err := stage(ctx, f.admission, f.manifest, f.approval, bytes.NewReader(f.wire), f.deps)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrPublication) || result.Receipt != nil || result.Disposition != "publication_unknown" || result.Publication != "visible_unconfirmed" || result.Transfer != "verified" {
		t.Fatalf("final cancellation became acknowledgement: %+v %v", result, err)
	}
	destinationClosed(t, f.held)
	if _, err := os.Stat(filepath.Join(f.namespace, "ready.json")); err != nil {
		t.Fatal("published evidence was removed", err)
	}
	stageTestBytes(t, filepath.Join(f.namespace, "source", "main.ts"), []byte("owned fixture\n"))
}

func stageTestAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected absent %s: %v", path, err)
	}
}

func stageTestBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s bytes = %q, %v; want %q", path, got, err, want)
	}
}

func stageTestJSON(t *testing.T, path string, want any) {
	t.Helper()
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	stageTestBytes(t, path, data)
}

func stageTestFailure(t *testing.T, f *stageTestFixture, result StageResult, err error, disposition string, visible bool) {
	t.Helper()
	if err == nil || result.Receipt != nil || result.Disposition != disposition || errors.Is(err, ErrPublication) != visible {
		t.Fatalf("failure = %+v, %v; want %s, visible=%t", result, err, disposition, visible)
	}
	publication := "not_attempted"
	if visible {
		publication = "visible_unconfirmed"
	}
	if result.Publication != publication {
		t.Fatalf("publication = %q; want %q", result.Publication, publication)
	}
	if visible {
		if _, err := os.Lstat(filepath.Join(f.namespace, "ready.json")); err != nil {
			t.Fatalf("visible marker lost: %v", err)
		}
	} else {
		stageTestAbsent(t, filepath.Join(f.namespace, "ready.json"))
	}
}

func TestStageOwnedSourceLayouts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []stageTreeTestFile
	}{
		{name: "empty"},
		{name: "zero", files: []stageTreeTestFile{{path: "zero"}}},
		{name: "typescript", files: []stageTreeTestFile{{path: "app/src/main.ts", data: "export const value = 7;\n"}, {path: "app/src/empty.ts"}, {path: "tools/check.ts", data: "// synthetic executable bytes\n", executable: true}}},
		{name: "python", files: []stageTreeTestFile{{path: "app/pkg/main.py", data: "value = 7\n"}, {path: "app/pkg/empty.py"}, {path: "tools/check.py", data: "# synthetic executable bytes\n", executable: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStageTestFixture(t, tc.files...)
			destinationFile(t, filepath.Join(f.root, "retained"), "existing work")
			retained := destinationState(t, filepath.Join(f.root, "retained"))
			var phases []string
			f.deps.checkpoint = func(at string) error { phases = append(phases, at); return nil }
			result, err := f.run(t)
			if err != nil || result.Contract != "ygg.handoff.destination-stage.v1" || result.Disposition != "receiver_ready" || result.Creation != "created" || result.Transfer != "verified" || result.Publication != "acknowledged" || result.Namespace != filepath.Base(f.namespace) || result.Receipt == nil {
				t.Fatalf("stage = %+v, %v", result, err)
			}
			m := f.manifest
			var total int64
			expected := map[string]os.FileMode{".": os.ModeDir | 0700, "source": os.ModeDir | 0700}
			for _, name := range []string{"intent.json", "manifest.json", "verified.json", "ready.json"} {
				expected[name] = 0600
			}
			for _, file := range m.Files {
				total += file.Size
				name := filepath.Join("source", file.Path)
				mode := os.FileMode(0600)
				if file.Mode == handoff.Executable {
					mode = 0700
				}
				expected[name] = mode
				for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
					expected[parent] = os.ModeDir | 0700
				}
				stageTestBytes(t, filepath.Join(f.namespace, name), []byte(f.data[file.Path]))
			}
			want := WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready", OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: f.approval.ManifestDigest, DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest(), Files: len(m.Files), Bytes: total}
			if *result.Receipt != want {
				t.Fatalf("receipt = %+v; want %+v", result.Receipt, want)
			}
			stageTestJSON(t, filepath.Join(f.namespace, "ready.json"), want)
			stageTestJSON(t, filepath.Join(f.namespace, "manifest.json"), m)
			stageTestJSON(t, filepath.Join(f.namespace, "intent.json"), stageIntent{"ygg.handoff.destination-intent.v1", m.OperationID, m.WorkspaceID, m.Incarnation, f.approval.ManifestDigest, m.PolicyDigest, PolicyDigest(), StagingPolicyDigest()})
			verified, err := transfer.Verify(context.Background(), bytes.NewReader(f.wire), transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: f.approval.ManifestDigest})
			if err != nil {
				t.Fatal(err)
			}
			stageTestJSON(t, filepath.Join(f.namespace, "verified.json"), struct {
				Contract     string            `json:"contract"`
				Disposition  string            `json:"disposition"`
				Verification transfer.Verified `json:"verification"`
			}{"ygg.handoff.tree-verified.v1", "tree_verified", verified})
			seen := map[string]os.FileMode{}
			if err := filepath.WalkDir(f.namespace, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(f.namespace, path)
				if err != nil {
					return err
				}
				seen[rel] = info.Mode()
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(seen, expected) {
				t.Fatalf("namespace is not exact source-only/control layout: %v; want %v", seen, expected)
			}
			wantPhases := []string{"before_create", "namespace_created", "intent_durable"}
			for range m.Files {
				wantPhases = append(wantPhases, "before_file", "file_written")
			}
			wantPhases = append(wantPhases, "stream_verified", "tree_verified", "before_publication", "before_link", "after_link", "after_unlink")
			if !reflect.DeepEqual(phases, wantPhases) || !reflect.DeepEqual(retained, destinationState(t, filepath.Join(f.root, "retained"))) {
				t.Fatalf("phase order or retained work changed: %v", phases)
			}
			before := destinationState(t, f.root)
			again, err := f.run(t)
			if !errors.Is(err, ErrUnsafe) || again.Receipt != nil || !reflect.DeepEqual(before, destinationState(t, f.root)) {
				t.Fatalf("consumed admission replay: %+v, %v", again, err)
			}
			// A durable marker is not permission to reopen/adopt this namespace.
			i := destinationInspection(t, f.root)
			held := i.file
			a, err := openApproved(context.Background(), i, m, destinationApproval(t, i, m), f.deps.probe)
			if a != nil {
				t.Cleanup(func() { _ = a.Close() })
			}
			if a != nil || !errors.Is(err, ErrNamespace) {
				t.Fatalf("ready namespace adopted: %v", err)
			}
			destinationClosed(t, held)
			if !reflect.DeepEqual(before, destinationState(t, f.root)) {
				t.Fatal("adoption refusal changed ready namespace")
			}
		})
	}
}

func TestStagePreEffectRefusals(t *testing.T) {
	for _, fault := range []string{"nil-context", "cancel", "nil-input", "unconfirmed", "readonly-approval", "quiescent", "root-path", "root-identity", "manifest-digest", "destination-policy", "staging-policy", "manifest", "header", "operation", "workspace", "incarnation", "source-policy", "inventory", "capacity-bytes", "capacity-inodes", "fingerprint", "filesystem", "profile", "data-device", "namespace-device", "root-replaced"} {
		t.Run(fault, func(t *testing.T) {
			f := newStageTestFixture(t, stageTreeTestFile{path: "data", data: "synthetic payload"})
			ctx := context.Background()
			want := ErrApproval
			maxRead := 0
			sample := destinationSample()
			switch fault {
			case "nil-context":
				ctx, want = nil, ErrUnsafe
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "nil-input":
				want = transfer.ErrProtocol
			case "unconfirmed":
				f.approval.Confirmed = false
			case "readonly-approval":
				f.approval = StageApproval{}
			case "quiescent":
				f.approval.Quiescent = false
			case "root-path":
				f.approval.Root.Path += "-other"
			case "root-identity":
				f.approval.Root.Identity += "0"
			case "manifest-digest":
				f.approval.ManifestDigest = strings.Repeat("b", 64)
			case "destination-policy":
				f.approval.DestinationPolicyDigest = strings.Repeat("b", 64)
			case "staging-policy":
				f.approval.StagingPolicyDigest = strings.Repeat("b", 64)
			case "manifest":
				f.manifest.Files[0].Path = "../data"
				want = ErrManifest
			case "header":
				f.wire[0] ^= 1
				want = transfer.ErrProtocol
				maxRead = len(transfer.Magic)
			case "operation", "workspace", "incarnation", "source-policy", "inventory":
				m := f.manifest
				m.Files = append([]handoff.File{}, m.Files...)
				switch fault {
				case "operation":
					m.OperationID = "44444444-4444-4444-8444-444444444444"
				case "workspace":
					m.WorkspaceID = "44444444-4444-4444-8444-444444444444"
				case "incarnation":
					m.Incarnation = "44444444-4444-4444-8444-444444444444"
				case "source-policy":
					m.PolicyDigest = strings.Repeat("b", 64)
				case "inventory":
					m.Files[0].Mode = handoff.Executable
				}
				f.wire = stageTestEncode(t, m, f.data)
				want = handoff.ErrIdentityMismatch
				maxRead = len(f.wire) - len(transfer.End) - len(f.data["data"])
			case "capacity-bytes":
				sample.capacity.AvailableBlocks = 1
				want = ErrResources
			case "capacity-inodes":
				sample.capacity.FreeInodes = 1
				want = ErrResources
			case "fingerprint":
				sample.fingerprint = "changed"
				want = ErrChanged
			case "filesystem":
				sample.filesystem += "-changed"
				want = ErrChanged
			case "profile":
				sample.profile += "-changed"
				want = ErrChanged
			case "data-device":
				sample.dataDevice += "0"
				want = ErrChanged
			case "namespace-device":
				sample.namespaceDevice += "0"
				want = ErrChanged
			case "root-replaced":
				if err := os.Rename(f.root, f.root+"-old"); err != nil {
					t.Fatal(err)
				}
				destinationMkdir(t, f.root)
				want = ErrChanged
			}
			if strings.HasPrefix(fault, "capacity-") || fault == "fingerprint" || fault == "filesystem" || fault == "profile" || fault == "data-device" || fault == "namespace-device" || fault == "root-replaced" {
				maxRead = len(f.wire) - len(transfer.End) - len(f.data["data"])
			}
			f.deps.probe = func(context.Context, *os.File, rootSignature) (storageSample, error) { return sample, nil }
			before := destinationState(t, f.root)
			reader := bytes.NewReader(f.wire)
			var input io.Reader = reader
			if fault == "nil-input" {
				input = nil
			}
			result, err := stage(ctx, f.admission, f.manifest, f.approval, input, f.deps)
			stageTestFailure(t, f, result, err, "refused", false)
			if !errors.Is(err, want) || result.Creation != "not_attempted" || result.Transfer != "not_attempted" || len(f.wire)-reader.Len() != maxRead {
				t.Fatalf("preflight = %+v, %v, read=%d; want %v, read=%d", result, err, len(f.wire)-reader.Len(), want, maxRead)
			}
			if f.admission.file != nil || !reflect.DeepEqual(before, destinationState(t, f.root)) {
				t.Fatal("preflight did not consume admission or wrote fixture")
			}
			destinationClosed(t, f.held)
			stageTestAbsent(t, f.namespace)
		})
	}
}

func TestStageExistingNamespaceEveryType(t *testing.T) {
	for _, kind := range []string{"file", "directory", "symlink", "fifo", "socket"} {
		t.Run(kind, func(t *testing.T) {
			f := newStageTestFixture(t, stageTreeTestFile{path: "data", data: "payload"})
			switch kind {
			case "file":
				destinationFile(t, f.namespace, "retained")
			case "directory":
				destinationMkdir(t, f.namespace)
				destinationFile(t, filepath.Join(f.namespace, "retained"), "work")
			case "symlink":
				if err := os.Symlink("missing", f.namespace); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := unix.Mkfifo(f.namespace, 0600); err != nil {
					t.Fatal(err)
				}
			case "socket":
				// An inert socket inode needs no listener, process, or procfs path.
				if err := unix.Mknod(f.namespace, unix.S_IFSOCK|0600, 0); err != nil {
					t.Fatal(err)
				}
			}
			before := destinationState(t, f.root)
			reader := bytes.NewReader(f.wire)
			result, err := stage(context.Background(), f.admission, f.manifest, f.approval, reader, f.deps)
			if !errors.Is(err, ErrNamespace) || result.Disposition != "existing_workspace" || result.Receipt != nil || result.Creation != "not_attempted" || reader.Len() != len("payload")+len(transfer.End) {
				t.Fatalf("existing namespace = %+v, %v, unread=%d", result, err, reader.Len())
			}
			destinationClosed(t, f.held)
			if f.admission.file != nil || !reflect.DeepEqual(before, destinationState(t, f.root)) {
				t.Fatal("existing namespace adopted or changed")
			}
		})
	}
}

func TestStageIncompleteTransferRetainsPrivateEvidence(t *testing.T) {
	for _, fault := range []string{"truncated", "wrong-hash", "missing-trailer", "trailing"} {
		t.Run(fault, func(t *testing.T) {
			f := newStageTestFixture(t, stageTreeTestFile{path: "a/data", data: "synthetic payload"})
			payload := len(f.wire) - len(transfer.End) - len(f.data["a/data"])
			want := transfer.ErrTruncated
			switch fault {
			case "truncated":
				f.wire = f.wire[:payload+3]
			case "wrong-hash":
				f.wire[payload] ^= 1
				want = handoff.ErrContentMismatch
			case "missing-trailer":
				f.wire = f.wire[:len(f.wire)-len(transfer.End)]
			case "trailing":
				f.wire = append(f.wire, 'x')
				want = transfer.ErrTrailing
			}
			result, err := f.run(t)
			stageTestFailure(t, f, result, err, "partial", false)
			if !errors.Is(err, want) || result.Transfer != "incomplete" || result.Creation != "created" {
				t.Fatalf("transfer failure = %+v, %v", result, err)
			}
			for _, name := range []string{"intent.json", "manifest.json", "source/a/data"} {
				if _, err := os.Lstat(filepath.Join(f.namespace, name)); err != nil {
					t.Fatalf("partial evidence %s removed: %v", name, err)
				}
			}
			stageTestAbsent(t, filepath.Join(f.namespace, "verified.json"))
			if fault == "missing-trailer" || fault == "trailing" {
				stageTestBytes(t, filepath.Join(f.namespace, "source/a/data"), []byte(f.data["a/data"]))
			}
		})
	}
}

func TestStageCheckpointFailures(t *testing.T) {
	for _, point := range []string{"before_create", "namespace_created", "intent_durable", "before_file", "file_written", "stream_verified", "tree_verified", "before_publication", "before_link", "after_link", "after_unlink"} {
		t.Run(point, func(t *testing.T) {
			f := newStageTestFixture(t, stageTreeTestFile{path: "a/data", data: "bytes"})
			injected := errors.New("checkpoint failure")
			hit := false
			var evidence []string
			f.deps.checkpoint = func(at string) error {
				if at == point {
					hit = true
					evidence = destinationState(t, f.root)
					return injected
				}
				return nil
			}
			result, err := f.run(t)
			disposition := "partial"
			visible := point == "after_link" || point == "after_unlink"
			if point == "before_create" {
				disposition = "refused"
			}
			if visible {
				disposition = "publication_unknown"
			}
			stageTestFailure(t, f, result, err, disposition, visible)
			if !hit || !errors.Is(err, injected) || !reflect.DeepEqual(evidence, destinationState(t, f.root)) {
				t.Fatal("checkpoint not propagated or failure rolled back evidence")
			}
		})
	}
}

func TestStageMutationRefusesReadiness(t *testing.T) {
	for _, point := range []string{"stream_verified", "before_publication", "after_link", "after_unlink"} {
		for _, mutation := range []string{"identical-file", "directory", "source", "namespace", "root", "control-content", "extra-source", "extra-control", "file-mode", "directory-mode", "hardlink"} {
			t.Run(point+"/"+mutation, func(t *testing.T) {
				f := newStageTestFixture(t, stageTreeTestFile{path: "a/data", data: "same bytes"})
				// Retain displaced inodes under the same owned fixture, outside the namespace.
				retained := filepath.Join(f.root, "displaced")
				mutated := false
				var evidence []string
				f.deps.checkpoint = func(at string) error {
					// Allow only the normal forward progress before the next check:
					// verified.json creation and the publisher's own staging unlink.
					if mutated && (at == "before_publication" || at == "after_unlink") {
						evidence = destinationState(t, f.root)
					}
					if at != point {
						return nil
					}
					must := func(err error) {
						t.Helper()
						if err != nil {
							t.Fatal(err)
						}
					}
					file := filepath.Join(f.namespace, "source/a/data")
					switch mutation {
					case "identical-file":
						must(os.Rename(file, retained))
						destinationFile(t, file, "same bytes")
						must(os.Chmod(file, 0600))
					case "directory":
						must(os.Rename(filepath.Dir(file), retained))
						destinationMkdir(t, filepath.Dir(file))
						destinationFile(t, file, "same bytes")
						must(os.Chmod(file, 0600))
					case "source":
						must(os.Rename(filepath.Join(f.namespace, "source"), retained))
						destinationMkdir(t, filepath.Join(f.namespace, "source"))
					case "namespace":
						must(os.Rename(f.namespace, retained))
						destinationMkdir(t, f.namespace)
					case "root":
						must(os.Chmod(f.root, 0750))
					case "control-content":
						must(os.WriteFile(filepath.Join(f.namespace, "intent.json"), []byte("{}"), 0600))
					case "extra-source":
						destinationFile(t, filepath.Join(f.namespace, "source/extra"), "retained")
					case "extra-control":
						destinationFile(t, filepath.Join(f.namespace, "extra"), "retained")
					case "file-mode":
						must(os.Chmod(file, 0700))
					case "directory-mode":
						must(os.Chmod(filepath.Dir(file), 0750))
					case "hardlink":
						must(os.Link(file, retained))
					}
					mutated = true
					evidence = destinationState(t, f.root)
					return nil
				}
				result, err := f.run(t)
				visible := point == "after_link" || point == "after_unlink"
				want := "partial"
				if visible {
					want = "publication_unknown"
				}
				// A detached namespace retains the marker under its displaced name.
				if mutation == "namespace" && visible {
					f.namespace = retained
				}
				stageTestFailure(t, f, result, err, want, visible)
				if !mutated || result.Transfer != "verified" || !reflect.DeepEqual(evidence, destinationState(t, f.root)) {
					t.Fatalf("mutation adopted/rolled back or transfer conflated with tree readiness: %+v, %v", result, err)
				}
			})
		}
	}
}

func TestStageBackendChangesBeforeReadiness(t *testing.T) {
	f := newStageTestFixture(t, stageTreeTestFile{path: "data", data: "bytes"})
	calls := 0
	f.deps.probe = func(context.Context, *os.File, rootSignature) (storageSample, error) {
		calls++
		s := destinationSample()
		if calls == 2 {
			s.fingerprint = "different"
		}
		return s, nil
	}
	result, err := f.run(t)
	stageTestFailure(t, f, result, err, "partial", false)
	if calls != 2 || !errors.Is(err, ErrChanged) || result.Transfer != "verified" {
		t.Fatalf("backend drift: %+v, %v, probes=%d", result, err, calls)
	}
	stageTestBytes(t, filepath.Join(f.namespace, "source/data"), []byte("bytes"))
	if _, err := os.Stat(filepath.Join(f.namespace, "verified.json")); err != nil {
		t.Fatal(err)
	}
}

func TestStageStreamVerifiedDoesNotCertifyStoredBytes(t *testing.T) {
	f := newStageTestFixture(t, stageTreeTestFile{path: "data", data: "bytes"})
	m := f.manifest
	verified, err := transfer.Verify(context.Background(), bytes.NewReader(f.wire), transfer.Expected{
		OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation,
		PolicyDigest: m.PolicyDigest, ManifestDigest: f.approval.ManifestDigest,
	})
	if err != nil || verified.Disposition != "stream_verified" {
		t.Fatalf("independent transfer verification: %+v, %v", verified, err)
	}
	write := f.deps.io.write
	f.deps.io.write = func(file *os.File, data []byte) (int, error) {
		if file.Name() == "stage-source-file" {
			wrong := append([]byte(nil), data...)
			wrong[0] ^= 1
			return write(file, wrong)
		}
		return write(file, data)
	}
	result, err := f.run(t)
	stageTestFailure(t, f, result, err, "partial", false)
	if result.Transfer != "verified" || !errors.Is(err, handoff.ErrContentMismatch) {
		t.Fatalf("stored content was not independently checked: %+v, %v", result, err)
	}
	stageTestAbsent(t, filepath.Join(f.namespace, "verified.json"))
}

func TestStageEveryIOFailurePreservesPublicationBoundary(t *testing.T) {
	// Discover a bounded successful operation's call counts, then fail each
	// individual write/sync/close. Close faults still close the actual descriptor.
	counts := map[string]int{}
	baseline := newStageTestFixture(t, stageTreeTestFile{path: "a/data", data: "bytes"})
	write, syncFile, closeFile := baseline.deps.io.write, baseline.deps.io.sync, baseline.deps.io.close
	baseline.deps.io.write = func(file *os.File, data []byte) (int, error) { counts["write"]++; return write(file, data) }
	baseline.deps.io.sync = func(file *os.File) error { counts["sync"]++; return syncFile(file) }
	baseline.deps.io.close = func(file *os.File) error { counts["close"]++; return closeFile(file) }
	if result, err := baseline.run(t); err != nil || result.Receipt == nil {
		t.Fatalf("baseline: %+v, %v", result, err)
	}
	for _, operation := range []string{"write", "sync", "close"} {
		for failAt := 1; failAt <= counts[operation]; failAt++ {
			t.Run(fmt.Sprintf("%s-%d", operation, failAt), func(t *testing.T) {
				f := newStageTestFixture(t, stageTreeTestFile{path: "a/data", data: "bytes"})
				calls, linked := 0, false
				link := f.deps.io.link
				f.deps.io.link = func(a int, b string, c int, d string, flags int) error {
					err := link(a, b, c, d, flags)
					if err == nil {
						linked = true
					}
					return err
				}
				fault := errors.New("injected IO failure")
				switch operation {
				case "write":
					write := f.deps.io.write
					f.deps.io.write = func(file *os.File, data []byte) (int, error) {
						calls++
						if calls == failAt {
							return 0, fault
						}
						return write(file, data)
					}
				case "sync":
					syncFile := f.deps.io.sync
					f.deps.io.sync = func(file *os.File) error {
						calls++
						if calls == failAt {
							return fault
						}
						return syncFile(file)
					}
				case "close":
					closeFile := f.deps.io.close
					f.deps.io.close = func(file *os.File) error {
						calls++
						err := closeFile(file)
						if calls == failAt {
							return fault
						}
						return err
					}
				}
				result, err := f.run(t)
				want := "partial"
				if linked {
					want = "publication_unknown"
				}
				stageTestFailure(t, f, result, err, want, linked)
				if calls < failAt {
					t.Fatal("fault not reached")
				}
				if operation == "close" && failAt == counts["close"] {
					if !linked || !errors.Is(err, ErrIO) || result.Transfer != "verified" {
						t.Fatalf("final held-root close lost publication uncertainty: %+v, %v", result, err)
					}
					var marker WorkspaceReceipt
					data, readErr := os.ReadFile(filepath.Join(f.namespace, "ready.json"))
					if readErr != nil || json.Unmarshal(data, &marker) != nil || marker.Disposition != "receiver_ready" {
						t.Fatal("final close failure removed completed marker")
					}
					before := destinationState(t, f.root)
					again, replayErr := f.run(t)
					if !errors.Is(replayErr, ErrUnsafe) || again.Receipt != nil || !reflect.DeepEqual(before, destinationState(t, f.root)) {
						t.Fatal("visible marker allowed replay after final close failure")
					}
					i := destinationInspection(t, f.root)
					held := i.file
					adopted, adoptErr := openApproved(context.Background(), i, f.manifest, destinationApproval(t, i, f.manifest), f.deps.probe)
					if adopted != nil {
						t.Cleanup(func() { _ = adopted.Close() })
					}
					if adopted != nil || !errors.Is(adoptErr, ErrNamespace) {
						t.Fatalf("uncertain marker granted adoption: %v", adoptErr)
					}
					destinationClosed(t, held)
					if !reflect.DeepEqual(before, destinationState(t, f.root)) {
						t.Fatal("uncertain marker adoption refusal changed evidence")
					}
				}
			})
		}
	}
}

func TestStagePublicEntryKeepsNativeProbe(t *testing.T) {
	// Check wiring without ever invoking the native backend or reading topology.
	file, err := parser.ParseFile(token.NewFileSet(), "stage_linux.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "stagePlatform" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			field, ok := node.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, ok := field.Key.(*ast.Ident)
			if !ok || key.Name != "probe" {
				return true
			}
			value, ok := field.Value.(*ast.Ident)
			if !ok || value.Name != "probeLinux" {
				t.Fatal("public stage does not select native probe")
			}
			found = true
			return true
		})
	}
	if !found {
		t.Fatal("public stage native probe wiring not found")
	}
	result, err := Stage(context.Background(), nil, handoff.Export{}, StageApproval{}, nil)
	if !errors.Is(err, ErrUnsafe) || result.Receipt != nil || result.Creation != "not_attempted" {
		t.Fatalf("nil public admission: %+v, %v", result, err)
	}
}
