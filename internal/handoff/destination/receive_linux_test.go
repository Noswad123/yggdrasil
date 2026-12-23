//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

type receiveTestReader func([]byte) (int, error)

func (f receiveTestReader) Read(p []byte) (int, error) { return f(p) }

type receiveTestFixture struct {
	root, namespace  string
	manifest         handoff.Export
	data             map[string]string
	wire             []byte
	headerBytes      int
	approval         ReceiveApproval
	deps             receiveDeps
	inspects, admits int
}

func newReceiveTestFixture(t *testing.T, files ...stageTreeTestFile) *receiveTestFixture {
	t.Helper()
	f := &receiveTestFixture{root: filepath.Join(destinationTemp(t), "root"), manifest: resourceFixture(), data: map[string]string{}}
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
	f.wire = stageTestEncode(t, f.manifest, f.data)
	header, err := json.Marshal(f.manifest)
	if err != nil {
		t.Fatal(err)
	}
	f.headerBytes = len(transfer.Magic) + 4 + len(header)
	i := destinationInspection(t, f.root)
	digest, err := f.manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.approval = ReceiveApproval{Confirmed: true, Quiescent: true, Root: i.Ref(),
		Expected: transfer.Expected{OperationID: f.manifest.OperationID, WorkspaceID: f.manifest.WorkspaceID,
			Incarnation: f.manifest.Incarnation, PolicyDigest: f.manifest.PolicyDigest, ManifestDigest: digest},
		DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest()}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	f.namespace = filepath.Join(f.root, "workspace-"+f.manifest.WorkspaceID)
	probe := func(context.Context, *os.File, rootSignature) (storageSample, error) { return destinationSample(), nil }
	f.deps = receiveDeps{
		inspect: func(ctx context.Context, path string) (*Inspection, error) {
			f.inspects++
			inspection, err := InspectRoot(ctx, path)
			if inspection != nil {
				held := inspection.file
				t.Cleanup(func() { _ = inspection.Close(); _ = held.Close() })
				t.Cleanup(func() { destinationClosed(t, held) })
			}
			return inspection, err
		},
		admit: func(ctx context.Context, inspection *Inspection, manifest handoff.Export, approval Approval) (*Admission, error) {
			f.admits++
			if !reflect.DeepEqual(manifest, f.manifest) || approval != (Approval{Approved: true, Quiescent: true, Root: f.approval.Root, ManifestDigest: digest, DestinationPolicyDigest: PolicyDigest()}) {
				t.Fatal("receive changed trusted admission identity/approval")
			}
			admission, err := openApproved(ctx, inspection, manifest, approval, probe)
			if admission != nil {
				held := admission.file
				t.Cleanup(func() { _ = admission.Close(); _ = held.Close() })
				t.Cleanup(func() { destinationClosed(t, held) })
			}
			return admission, err
		},
		stage: stageDeps{probe: probe, io: nativeStageIO()},
	}
	stageTestAbsent(t, f.namespace)
	return f
}

func TestReceiveOwnedLayoutsDecodeHeaderOnce(t *testing.T) {
	for _, layout := range []struct {
		name  string
		files []stageTreeTestFile
	}{
		{"typescript", []stageTreeTestFile{{path: "app/main.ts", data: "export const synthetic = 7;\n"}, {path: "tools/check.ts", data: "// inert fixture\n", executable: true}}},
		{"python", []stageTreeTestFile{{path: "pkg/main.py", data: "synthetic = 7\n"}, {path: "tools/check.py", data: "# inert fixture\n", executable: true}}},
		{"empty", nil},
	} {
		t.Run(layout.name, func(t *testing.T) {
			f := newReceiveTestFixture(t, layout.files...)
			destinationFile(t, filepath.Join(f.root, "retained"), "unrelated work")
			retained := destinationState(t, filepath.Join(f.root, "retained"))
			reader := bytes.NewReader(f.wire)
			read, eof := 0, 0
			input := receiveTestReader(func(p []byte) (int, error) {
				if len(p) > transfer.BufferBytes {
					t.Fatal("unbounded receive read")
				}
				if len(p) > 7 {
					p = p[:7]
				}
				n, err := reader.Read(p)
				read += n
				if err == io.EOF {
					eof++
				}
				return n, err
			})
			inspect, admit := f.deps.inspect, f.deps.admit
			f.deps.inspect = func(ctx context.Context, path string) (*Inspection, error) {
				if read != f.headerBytes {
					t.Fatalf("inspection before exact header validation or after body read: %d != %d", read, f.headerBytes)
				}
				stageTestAbsent(t, f.namespace)
				return inspect(ctx, path)
			}
			f.deps.admit = func(ctx context.Context, i *Inspection, m handoff.Export, a Approval) (*Admission, error) {
				if read != f.headerBytes {
					t.Fatal("admission consumed body or decoded header again")
				}
				stageTestAbsent(t, f.namespace)
				return admit(ctx, i, m, a)
			}
			beforeCreate := 0
			f.deps.stage.checkpoint = func(at string) error {
				if at == "before_create" {
					beforeCreate++
					stageTestAbsent(t, f.namespace)
					if read != f.headerBytes || f.inspects != 1 || f.admits != 1 {
						t.Fatal("mkdir preceded validation or reread header")
					}
				}
				return nil
			}
			r, err := receive(context.Background(), f.approval, input, f.deps)
			if err != nil || r.Disposition != "receiver_ready" || r.Creation != "created" || r.Transfer != "verified" || r.Publication != "acknowledged" || r.Namespace != filepath.Base(f.namespace) || r.Receipt == nil || beforeCreate != 1 || read != len(f.wire) || eof != 1 || f.inspects != 1 || f.admits != 1 {
				t.Fatalf("receive = %+v, %v; read=%d EOF=%d", r, err, read, eof)
			}
			var total int64
			for _, file := range f.manifest.Files {
				total += file.Size
				stageTestBytes(t, filepath.Join(f.namespace, "source", file.Path), []byte(f.data[file.Path]))
				info, err := os.Stat(filepath.Join(f.namespace, "source", file.Path))
				mode := os.FileMode(0600)
				if file.Mode == handoff.Executable {
					mode = 0700
				}
				if err != nil || info.Mode() != mode {
					t.Fatalf("source mode: %v (%v)", info, err)
				}
			}
			want := WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
				OperationID: f.manifest.OperationID, WorkspaceID: f.manifest.WorkspaceID, Incarnation: f.manifest.Incarnation,
				PolicyDigest: f.manifest.PolicyDigest, ManifestDigest: f.approval.Expected.ManifestDigest,
				DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest(), Files: len(f.manifest.Files), Bytes: total}
			if *r.Receipt != want || !reflect.DeepEqual(retained, destinationState(t, filepath.Join(f.root, "retained"))) {
				t.Fatalf("receipt mismatch or unrelated writes: %+v", r.Receipt)
			}
			stageTestJSON(t, filepath.Join(f.namespace, "ready.json"), want)
			stageTestJSON(t, filepath.Join(f.namespace, "manifest.json"), f.manifest)
		})
	}
}

func TestReceiveRefusesBeforeEffects(t *testing.T) {
	for _, fault := range []string{"nil-context", "canceled", "nil-input", "confirmation", "quiescent", "relative-root", "root-identity", "destination-policy", "staging-policy", "missing-operation", "missing-workspace", "missing-incarnation", "missing-policy", "missing-manifest", "bad-header", "wrong-operation", "wrong-workspace", "wrong-incarnation", "wrong-policy", "wrong-manifest", "inspect-error", "wrong-root-ref", "root-replaced", "admission-error", "stage-backing"} {
		t.Run(fault, func(t *testing.T) {
			f := newReceiveTestFixture(t, stageTreeTestFile{path: "main.py", data: "synthetic = 1\n"})
			ctx := context.Background()
			want, readBytes, inspections, admissions := error(ErrApproval), 0, 0, 0
			switch fault {
			case "nil-context":
				ctx = nil
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "nil-input":
				want = transfer.ErrProtocol
			case "confirmation":
				f.approval.Confirmed = false
			case "quiescent":
				f.approval.Quiescent = false
			case "relative-root":
				f.approval.Root.Path = "relative"
			case "root-identity":
				f.approval.Root.Identity = "0:01:2"
			case "destination-policy":
				f.approval.DestinationPolicyDigest = strings.Repeat("0", 64)
			case "staging-policy":
				f.approval.StagingPolicyDigest = strings.Repeat("0", 64)
			case "missing-operation", "missing-workspace", "missing-incarnation", "missing-policy", "missing-manifest":
				want = handoff.ErrInvalidManifest
				switch fault {
				case "missing-operation":
					f.approval.Expected.OperationID = ""
				case "missing-workspace":
					f.approval.Expected.WorkspaceID = ""
				case "missing-incarnation":
					f.approval.Expected.Incarnation = ""
				case "missing-policy":
					f.approval.Expected.PolicyDigest = ""
				case "missing-manifest":
					f.approval.Expected.ManifestDigest = ""
					want = handoff.ErrIdentityMismatch
				}
			case "bad-header":
				f.wire[0] ^= 1
				want, readBytes = transfer.ErrProtocol, len(transfer.Magic)
			case "wrong-operation", "wrong-workspace", "wrong-incarnation", "wrong-policy", "wrong-manifest":
				want, readBytes = handoff.ErrIdentityMismatch, f.headerBytes
				other := "44444444-4444-4444-8444-444444444444"
				switch fault {
				case "wrong-operation":
					f.approval.Expected.OperationID = other
				case "wrong-workspace":
					f.approval.Expected.WorkspaceID = other
				case "wrong-incarnation":
					f.approval.Expected.Incarnation = other
				case "wrong-policy":
					f.approval.Expected.PolicyDigest = strings.Repeat("0", 64)
				case "wrong-manifest":
					f.approval.Expected.ManifestDigest = strings.Repeat("0", 64)
				}
			default:
				readBytes, inspections = f.headerBytes, 1
				inspect := f.deps.inspect
				switch fault {
				case "inspect-error":
					want = ErrUnsafe
					f.deps.inspect = func(context.Context, string) (*Inspection, error) { f.inspects++; return nil, ErrUnsafe }
				case "wrong-root-ref":
					want = ErrChanged
					f.approval.Root.Identity += "0"
				case "root-replaced":
					want, admissions = ErrChanged, 1
					f.deps.inspect = func(ctx context.Context, path string) (*Inspection, error) {
						i, err := inspect(ctx, path)
						if err != nil {
							return i, err
						}
						if err := os.Rename(f.root, f.root+"-displaced"); err != nil {
							t.Fatal(err)
						}
						destinationMkdir(t, f.root)
						return i, nil
					}
				case "admission-error":
					want, admissions = ErrBacking, 1
					f.deps.admit = func(ctx context.Context, i *Inspection, m handoff.Export, a Approval) (*Admission, error) {
						f.admits++
						return openApproved(ctx, i, m, a, func(context.Context, *os.File, rootSignature) (storageSample, error) {
							return storageSample{}, ErrBacking
						})
					}
				case "stage-backing":
					want, admissions = ErrBacking, 1
					f.deps.stage.probe = func(context.Context, *os.File, rootSignature) (storageSample, error) {
						return storageSample{}, ErrBacking
					}
				}
			}
			before := destinationState(t, f.root)
			f.deps.stage.checkpoint = func(string) error { t.Fatal("pre-effect refusal reached create checkpoint"); return nil }
			reader := bytes.NewReader(f.wire)
			var input io.Reader = reader
			if fault == "nil-input" {
				input = nil
			}
			r, err := receive(ctx, f.approval, input, f.deps)
			if !errors.Is(err, want) || r.Receipt != nil || r.Disposition != "refused" || r.Creation != "not_attempted" || r.Transfer != "not_attempted" || r.Publication != "not_attempted" || len(f.wire)-reader.Len() != readBytes || f.inspects != inspections || f.admits != admissions {
				t.Fatalf("pre-effect %s: %+v %v read=%d inspect=%d admit=%d; want %v read=%d inspect=%d admit=%d", fault, r, err, len(f.wire)-reader.Len(), f.inspects, f.admits, want, readBytes, inspections, admissions)
			}
			stageTestAbsent(t, f.namespace)
			if fault == "root-replaced" {
				entries, err := os.ReadDir(f.root)
				if err != nil || len(entries) != 0 {
					t.Fatal("replacement root received writes", err)
				}
				stageTestAbsent(t, filepath.Join(f.root+"-displaced", filepath.Base(f.namespace)))
			} else if !reflect.DeepEqual(before, destinationState(t, f.root)) {
				t.Fatal("pre-effect failure changed destination")
			}
		})
	}
}

func TestReceivePartialTransferNeverReturnsReceipt(t *testing.T) {
	for _, fault := range []string{"truncated", "hash", "trailer", "trailing", "cancel"} {
		t.Run(fault, func(t *testing.T) {
			f := newReceiveTestFixture(t, stageTreeTestFile{path: "pkg/main.py", data: "synthetic = 7\n"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := error(transfer.ErrTruncated)
			switch fault {
			case "truncated":
				f.wire = f.wire[:f.headerBytes+2]
			case "hash":
				f.wire[f.headerBytes] ^= 1
				want = handoff.ErrContentMismatch
			case "trailer":
				f.wire = f.wire[:len(f.wire)-len(transfer.End)]
			case "trailing":
				f.wire = append(f.wire, 'x')
				want = transfer.ErrTrailing
			case "cancel":
				want = context.Canceled
				f.deps.stage.checkpoint = func(at string) error {
					if at == "file_written" {
						cancel()
					}
					return nil
				}
			}
			r, err := receive(ctx, f.approval, bytes.NewReader(f.wire), f.deps)
			if !errors.Is(err, want) || r.Receipt != nil || r.Disposition != "partial" || r.Creation != "created" || r.Transfer != "incomplete" || r.Publication != "not_attempted" {
				t.Fatalf("incomplete receive acknowledged: %+v, %v", r, err)
			}
			for _, name := range []string{"intent.json", "manifest.json", "source/pkg/main.py"} {
				if _, err := os.Lstat(filepath.Join(f.namespace, name)); err != nil {
					t.Fatal("partial evidence removed", name, err)
				}
			}
			stageTestAbsent(t, filepath.Join(f.namespace, "ready.json"))
			stageTestAbsent(t, filepath.Join(f.namespace, "verified.json"))
		})
	}
}

func TestReceiveExistingNamespaceNeverAdopts(t *testing.T) {
	for _, kind := range []string{"directory", "file", "symlink", "ready"} {
		t.Run(kind, func(t *testing.T) {
			f := newReceiveTestFixture(t, stageTreeTestFile{path: "main.ts", data: "// inert\n"})
			if kind == "ready" {
				if r, err := receive(context.Background(), f.approval, bytes.NewReader(f.wire), f.deps); err != nil || r.Receipt == nil {
					t.Fatalf("ready setup: %+v %v", r, err)
				}
			} else if kind == "directory" {
				destinationMkdir(t, f.namespace)
				destinationFile(t, filepath.Join(f.namespace, "retained"), "never adopt")
			} else if kind == "file" {
				destinationFile(t, f.namespace, "never overwrite")
			} else if err := os.Symlink("missing", f.namespace); err != nil {
				t.Fatal(err)
			}
			before := destinationState(t, f.root)
			f.deps.stage.checkpoint = func(string) error { t.Fatal("existing namespace reached effects"); return nil }
			reader := bytes.NewReader(f.wire)
			r, err := receive(context.Background(), f.approval, reader, f.deps)
			if !errors.Is(err, ErrNamespace) || r.Receipt != nil || r.Creation != "not_attempted" || r.Transfer != "not_attempted" || r.Publication != "not_attempted" || len(f.wire)-reader.Len() != f.headerBytes || !reflect.DeepEqual(before, destinationState(t, f.root)) {
				t.Fatalf("existing namespace adopted/replayed: %+v %v", r, err)
			}
		})
	}
}

func TestReceivePublicPlatformKeepsNativeDependencies(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "receive_linux.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "receivePlatform" {
			continue
		}
		got := map[string]string{}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			field, ok := node.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, ok := field.Key.(*ast.Ident)
			if !ok {
				return true
			}
			if value, ok := field.Value.(*ast.Ident); ok {
				got[key.Name] = value.Name
			}
			if call, ok := field.Value.(*ast.CallExpr); ok {
				if name, ok := call.Fun.(*ast.Ident); ok && len(call.Args) == 0 {
					got[key.Name] = name.Name + "()"
				}
			}
			return true
		})
		if !reflect.DeepEqual(got, map[string]string{"inspect": "InspectRoot", "admit": "OpenApproved", "probe": "probeLinux", "io": "nativeStageIO()"}) {
			t.Fatalf("public receive allows alternate dependencies: %v", got)
		}
		return
	}
	t.Fatal("native public receive wiring not found")
}
