//go:build linux || darwin

package payload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

// Parent validation must supply disk-backed TMPDIR. Fixtures are tiny, owned by
// t.TempDir teardown, and never change umask, execute capture, or consult profiles.
type exportFixture struct {
	root, op, payload, files string
	m                        handoff.Export
	ack                      Receipt // Synthetic caller-observed local_ready + nil-error result.
	expected                 transfer.Expected
	bodies                   [][]byte
}

func exportTestWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
}

func exportTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newExportFixture(t *testing.T, empty bool) exportFixture {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	physical, err := filepath.EvalSymlinks(tmp)
	if tmp == "" || err != nil || !filepath.IsAbs(tmp) || physical == "/tmp" || strings.HasPrefix(physical, "/tmp/") || physical == "/dev/shm" || strings.HasPrefix(physical, "/dev/shm/") {
		t.Skip("parent must configure a verified disk-backed TMPDIR outside /tmp and /dev/shm")
	}
	f := exportFixture{root: t.TempDir()}
	f.root, err = filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.m = handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID:  "11111111-1111-4111-8111-111111111111",
		WorkspaceID:  "22222222-2222-4222-8222-222222222222",
		Incarnation:  "33333333-3333-4333-8333-333333333333",
		PolicyDigest: strings.Repeat("a", 64), Files: []handoff.File{}}
	f.op = filepath.Join(f.root, f.m.OperationID)
	f.payload = filepath.Join(f.op, "payload")
	f.files = filepath.Join(f.payload, "files")
	for _, dir := range []string{f.root, f.op, f.payload, f.files} {
		if dir != f.root {
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if !empty {
		paths := []string{"bin/run", "empty", "src/main.py", "src/main.ts"}
		f.bodies = [][]byte{[]byte("#!/bin/sh\nexit 0\n"), {}, []byte("print('synthetic')\n"), []byte("export const synthetic = true;\n")}
		for i, path := range paths {
			sum := sha256.Sum256(f.bodies[i])
			mode := handoff.Regular
			if i == 0 {
				mode = handoff.Executable
			}
			f.m.Files = append(f.m.Files, handoff.File{Path: path, Size: int64(len(f.bodies[i])), SHA256: hex.EncodeToString(sum[:]), Mode: mode})
			exportTestWrite(t, filepath.Join(f.files, fmt.Sprintf("%06d.bin", i)), f.bodies[i])
		}
	}
	digest, err := f.m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.expected = transfer.Expected{OperationID: f.m.OperationID, WorkspaceID: f.m.WorkspaceID, Incarnation: f.m.Incarnation, PolicyDigest: f.m.PolicyDigest, ManifestDigest: digest}
	var total int64
	for _, file := range f.m.Files {
		total += file.Size
	}
	f.ack = Receipt{Contract: "ygg.handoff.payload.v1", OperationID: f.m.OperationID, Directory: f.payload, ManifestDigest: digest, Files: len(f.m.Files), Bytes: total}
	exportTestWrite(t, filepath.Join(f.payload, "manifest.json"), exportTestJSON(t, f.m))
	exportTestWrite(t, filepath.Join(f.payload, "ready.json"), exportTestJSON(t, f.ack))
	// Mimic Start's create-only record AFTER a successful Build. The independent
	// f.ack value models what a trusted caller observed, not record discovery.
	exportTestWrite(t, filepath.Join(f.op, "payload-result.json"), exportTestJSON(t, struct {
		Receipt   Receipt `json:"receipt"`
		Succeeded bool    `json:"succeeded"`
	}{f.ack, true}))
	// Normal Start evidence and unrelated operations are permitted outside payload.
	exportTestWrite(t, filepath.Join(f.op, "intent.json"), []byte(`{"synthetic":true}`))
	if err := os.Mkdir(filepath.Join(f.root, "unrelated-operation"), 0700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f exportFixture) inspect(t *testing.T) *Retained {
	t.Helper()
	r, err := InspectRetained(context.Background(), f.root, f.ack, f.expected)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	if len(r.state.owned) != 4 {
		t.Fatal("inspection retained non-directory handles")
	}
	return r
}

func (f exportFixture) approval(t *testing.T, r *Retained) ExportApproval {
	t.Helper()
	paths := make([]string, len(f.m.Files))
	for i, file := range f.m.Files {
		paths[i] = file.Path
	}
	a, err := FreshExportApproval(r, ExportApproval{Confirmed: true, Quiescent: true, AcknowledgedLocalStart: true, RootRef: r.Ref(), Expected: f.expected, Source: handoff.Approval{Approved: true, Digest: f.m.PolicyDigest, Paths: paths}})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestRetainedExportRoundTrip(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprint(empty), func(t *testing.T) {
			f := newExportFixture(t, empty)
			r := f.inspect(t)
			m := r.Manifest()
			if len(m.Files) != 0 {
				m.Files[0].Path = "changed"
				if r.Manifest().Files[0].Path != f.m.Files[0].Path {
					t.Fatal("manifest aliases caller")
				}
			}
			a := f.approval(t, r)
			var out bytes.Buffer
			if err := r.Export(context.Background(), &out, a); err != nil {
				t.Fatal(err)
			}
			if len(r.state.owned) != 0 {
				t.Fatal("success retained descriptors")
			}
			verified, err := transfer.Verify(context.Background(), bytes.NewReader(out.Bytes()), f.expected)
			if err != nil || verified.Bytes != f.ack.Bytes || verified.Files != f.ack.Files {
				t.Fatalf("verify: %+v %v", verified, err)
			}
			if err := r.Export(context.Background(), io.Discard, a); !errors.Is(err, ErrExportState) {
				t.Fatal(err)
			}
		})
	}
}

func TestRetainedApprovalCannotCrossInspectionHandles(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprint(replace), func(t *testing.T) {
			f := newExportFixture(t, false)
			first := f.inspect(t)
			approval := f.approval(t, first)
			oldRef := first.Ref()
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			if replace {
				if err := os.Rename(f.files, filepath.Join(f.op, "retired-files")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.files, 0700); err != nil {
					t.Fatal(err)
				}
				for index, data := range f.bodies {
					exportTestWrite(t, filepath.Join(f.files, fmt.Sprintf("%06d.bin", index)), data)
				}
			}
			second := f.inspect(t)
			if replace && second.Ref() == oldRef {
				t.Fatal("replacement child chain inherited reviewed reference")
			}
			if _, err := FreshExportApproval(second, approval); !errors.Is(err, ErrExportApproval) {
				t.Fatal("old grant rebound to another inspection", err)
			}
			var out bytes.Buffer
			if err := second.Export(context.Background(), &out, approval); !errors.Is(err, ErrExportApproval) || out.Len() != 0 || len(second.state.owned) != 0 {
				t.Fatalf("cross-handle consent emitted data: %v %d", err, out.Len())
			}
		})
	}
}

func TestRetainedGrantRefusalsConsumeBeforeOutput(t *testing.T) {
	for _, name := range []string{"confirmed", "quiescent", "acknowledged", "root-path", "root-identity", "operation", "workspace", "incarnation", "policy", "manifest", "source-approved", "source-digest", "paths", "nil-paths", "nil-output", "nil-context", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			a := f.approval(t, r)
			ctx := context.Background()
			var out bytes.Buffer
			var writer io.Writer = &out
			switch name {
			case "confirmed":
				a.Confirmed = false
			case "quiescent":
				a.Quiescent = false
			case "acknowledged":
				a.AcknowledgedLocalStart = false
			case "root-path":
				a.RootRef.Path += "-other"
			case "root-identity":
				a.RootRef.Identity = "1:1"
			case "operation":
				a.Expected.OperationID = "44444444-4444-4444-8444-444444444444"
			case "workspace":
				a.Expected.WorkspaceID = "44444444-4444-4444-8444-444444444444"
			case "incarnation":
				a.Expected.Incarnation = "44444444-4444-4444-8444-444444444444"
			case "policy":
				a.Expected.PolicyDigest = strings.Repeat("b", 64)
			case "manifest":
				a.Expected.ManifestDigest = strings.Repeat("b", 64)
			case "source-approved":
				a.Source.Approved = false
			case "source-digest":
				a.Source.Digest = strings.Repeat("b", 64)
			case "paths":
				a.Source.Paths[0] = "another"
			case "nil-paths":
				a.Source.Paths = nil
			case "nil-output":
				writer = nil
			case "nil-context":
				ctx = nil
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if err := r.Export(ctx, writer, a); err == nil {
				t.Fatal("grant accepted")
			}
			if out.Len() != 0 || len(r.state.owned) != 0 {
				t.Fatal("denial emitted bytes or leaked descriptors")
			}
			if err := r.Export(context.Background(), &out, f.approval(t, r)); !errors.Is(err, ErrExportState) {
				t.Fatal(err)
			}
		})
	}
}

func TestFreshExportApprovalClonesPaths(t *testing.T) {
	f := newExportFixture(t, false)
	r := f.inspect(t)
	paths := []string{"bin/run", "empty", "src/main.py", "src/main.ts"}
	a, err := FreshExportApproval(r, ExportApproval{Confirmed: true, Quiescent: true, AcknowledgedLocalStart: true, RootRef: r.Ref(), Expected: f.expected, Source: handoff.Approval{Approved: true, Digest: f.m.PolicyDigest, Paths: paths}})
	if err != nil {
		t.Fatal(err)
	}
	paths[0] = "mutated"
	if err := r.Export(context.Background(), io.Discard, a); err != nil {
		t.Fatal(err)
	}
}

func TestRetainedAcknowledgmentAndRecords(t *testing.T) {
	for _, name := range []string{"ack-missing", "ack-contract", "ack-directory", "ack-files", "ack-bytes", "ack-digest", "missing-result", "false", "truncated", "mismatch", "unknown", "duplicate", "missing-receipt-field", "missing-succeeded", "marker-only", "noncanonical-ready", "manifest-unknown", "manifest-missing", "result-oversize", "ready-oversize", "manifest-oversize", "expected-first"} {
		t.Run(name, func(t *testing.T) {
			f := newExportFixture(t, false)
			resultPath := filepath.Join(f.op, "payload-result.json")
			switch name {
			case "ack-missing":
				f.ack = Receipt{}
			case "ack-contract":
				f.ack.Contract = "other"
			case "ack-directory":
				f.ack.Directory = f.payload + "/."
			case "ack-files":
				f.ack.Files++
			case "ack-bytes":
				f.ack.Bytes++
			case "ack-digest":
				f.ack.ManifestDigest = strings.Repeat("b", 64)
			case "missing-result", "marker-only":
				if err := os.Remove(resultPath); err != nil {
					t.Fatal(err)
				}
			case "false":
				exportTestWrite(t, resultPath, []byte(`{"receipt":`+string(exportTestJSON(t, f.ack))+`,"succeeded":false}`))
			case "truncated":
				exportTestWrite(t, resultPath, []byte(`{"receipt":`))
			case "mismatch":
				ack := f.ack
				ack.Bytes++
				exportTestWrite(t, resultPath, []byte(`{"receipt":`+string(exportTestJSON(t, ack))+`,"succeeded":true}`))
			case "unknown":
				exportTestWrite(t, resultPath, []byte(`{"receipt":`+string(exportTestJSON(t, f.ack))+`,"succeeded":true,"extra":1}`))
			case "duplicate":
				exportTestWrite(t, resultPath, []byte(`{"receipt":`+string(exportTestJSON(t, f.ack))+`,"succeeded":true,"succeeded":true}`))
			case "missing-receipt-field":
				var fields map[string]any
				if err := json.Unmarshal(exportTestJSON(t, f.ack), &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "bytes")
				exportTestWrite(t, resultPath, exportTestJSON(t, map[string]any{"receipt": fields, "succeeded": true}))
			case "missing-succeeded":
				exportTestWrite(t, resultPath, []byte(`{"receipt":`+string(exportTestJSON(t, f.ack))+`}`))
			case "noncanonical-ready":
				exportTestWrite(t, filepath.Join(f.payload, "ready.json"), append(exportTestJSON(t, f.ack), '\n'))
			case "manifest-unknown":
				exportTestWrite(t, filepath.Join(f.payload, "manifest.json"), []byte(`{"extra":1}`))
			case "manifest-missing":
				if err := os.Remove(filepath.Join(f.payload, "manifest.json")); err != nil {
					t.Fatal(err)
				}
			case "result-oversize":
				exportTestWrite(t, resultPath, bytes.Repeat([]byte{' '}, (64<<10)+1))
			case "ready-oversize":
				exportTestWrite(t, filepath.Join(f.payload, "ready.json"), bytes.Repeat([]byte{' '}, (64<<10)+1))
			case "manifest-oversize":
				file, err := os.OpenFile(filepath.Join(f.payload, "manifest.json"), os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				truncateErr := file.Truncate(handoff.MaxManifestBytes + 1)
				closeErr := file.Close()
				if truncateErr != nil || closeErr != nil {
					t.Fatal(truncateErr, closeErr)
				}
			case "expected-first":
				f.expected.ManifestDigest = "invalid"
				f.root = filepath.Join(f.root, "does-not-exist")
			}
			r, err := InspectRetained(context.Background(), f.root, f.ack, f.expected)
			if r != nil {
				_ = r.Close()
				t.Fatal("unexpected retained handle")
			}
			if err == nil {
				t.Fatal("invalid acknowledgment/record accepted")
			}
			if name == "expected-first" && !errors.Is(err, handoff.ErrIdentityMismatch) {
				t.Fatal("expected validation did not precede filesystem", err)
			}
		})
	}
}

func exportTestMutate(t *testing.T, f exportFixture, name string) {
	t.Helper()
	blob := filepath.Join(f.files, "000000.bin")
	switch name {
	case "extra-blob":
		exportTestWrite(t, filepath.Join(f.files, "000004.bin"), nil)
	case "missing-blob":
		if err := os.Remove(blob); err != nil {
			t.Fatal(err)
		}
	case "unknown-payload":
		exportTestWrite(t, filepath.Join(f.payload, "unknown"), nil)
	case "staging":
		exportTestWrite(t, filepath.Join(f.payload, ".ready-staging.json"), nil)
	case "mode":
		if err := os.Chmod(blob, 0700); err != nil {
			t.Fatal(err)
		}
	case "size":
		exportTestWrite(t, blob, []byte("wrong size"))
	case "symlink", "fifo", "directory", "replace":
		if err := os.Rename(blob, filepath.Join(f.op, "old-blob")); err != nil {
			t.Fatal(err)
		}
		switch name {
		case "symlink":
			if err := os.Symlink(filepath.Join(f.op, "old-blob"), blob); err != nil {
				t.Fatal(err)
			}
		case "fifo":
			if err := unix.Mkfifo(blob, 0600); err != nil {
				t.Fatal(err)
			}
		case "directory":
			if err := os.Mkdir(blob, 0700); err != nil {
				t.Fatal(err)
			}
		case "replace":
			exportTestWrite(t, blob, f.bodies[0])
		}
	case "hardlink":
		if err := os.Link(blob, filepath.Join(f.op, "blob-link")); err != nil {
			t.Fatal(err)
		}
	case "record-tamper":
		exportTestWrite(t, filepath.Join(f.op, "payload-result.json"), []byte(`{"succeeded":false}`))
	case "ready-tamper":
		exportTestWrite(t, filepath.Join(f.payload, "ready.json"), []byte(`{}`))
	case "manifest-tamper":
		exportTestWrite(t, filepath.Join(f.payload, "manifest.json"), []byte(`{}`))
	case "same-size-drift":
		before, err := os.Stat(blob)
		if err != nil {
			t.Fatal(err)
		}
		body := bytes.Repeat([]byte{'x'}, len(f.bodies[0]))
		exportTestWrite(t, blob, body)
		// Make metadata drift deterministic even on coarse-timestamp filesystems.
		changed := before.ModTime().Add(time.Second)
		if err := os.Chtimes(blob, changed, changed); err != nil {
			t.Fatal(err)
		}
	case "root-replace", "operation-replace", "payload-replace", "files-replace":
		path := f.root
		if name == "operation-replace" {
			path = f.op
		}
		if name == "payload-replace" {
			path = f.payload
		}
		if name == "files-replace" {
			path = f.files
		}
		if err := os.Rename(path, path+"-held"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if name == "root-replace" {
			t.Cleanup(func() {
				if err := os.RemoveAll(path + "-held"); err != nil {
					t.Error(err)
				}
			})
		}
	default:
		t.Fatal("unknown mutation", name)
	}
}

func TestRetainedRejectsUnsafeStaticEntries(t *testing.T) {
	for _, name := range []string{"extra-blob", "missing-blob", "unknown-payload", "staging", "mode", "size", "symlink", "fifo", "directory", "hardlink"} {
		t.Run(name, func(t *testing.T) {
			f := newExportFixture(t, false)
			exportTestMutate(t, f, name)
			r, err := InspectRetained(context.Background(), f.root, f.ack, f.expected)
			if r != nil {
				_ = r.Close()
				t.Fatal("unsafe entry accepted")
			}
			if err == nil {
				t.Fatal("unsafe entry not refused")
			}
		})
	}
}

func TestRetainedControlsRejectUnsafeLeaves(t *testing.T) {
	for _, control := range []string{"payload-result.json", "ready.json", "manifest.json"} {
		for _, mutation := range []string{"symlink", "hardlink", "fifo", "mode", "directory"} {
			t.Run(control+"/"+mutation, func(t *testing.T) {
				f := newExportFixture(t, false)
				path := filepath.Join(f.payload, control)
				if control == "payload-result.json" {
					path = filepath.Join(f.op, control)
				}
				saved := filepath.Join(f.op, "saved-control")
				switch mutation {
				case "hardlink":
					if err := os.Link(path, saved); err != nil {
						t.Fatal(err)
					}
				case "mode":
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.Rename(path, saved); err != nil {
						t.Fatal(err)
					}
					if mutation == "symlink" {
						if err := os.Symlink(saved, path); err != nil {
							t.Fatal(err)
						}
					}
					if mutation == "fifo" {
						if err := unix.Mkfifo(path, 0600); err != nil {
							t.Fatal(err)
						}
					}
					if mutation == "directory" {
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					}
				}
				r, err := InspectRetained(context.Background(), f.root, f.ack, f.expected)
				if r != nil {
					_ = r.Close()
					t.Fatal("unsafe control accepted")
				}
				if err == nil {
					t.Fatal("unsafe control not refused")
				}
			})
		}
	}
}

func TestRetainedRequiresPrivatePhysicalDirectories(t *testing.T) {
	for _, component := range []string{"root", "operation", "payload", "files"} {
		for _, mutation := range []string{"symlink", "mode"} {
			t.Run(component+"/"+mutation, func(t *testing.T) {
				f := newExportFixture(t, false)
				path := f.root
				if component == "operation" {
					path = f.op
				}
				if component == "payload" {
					path = f.payload
				}
				if component == "files" {
					path = f.files
				}
				if mutation == "mode" {
					if err := os.Chmod(path, 0755); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Rename(path, path+"-physical"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(path+"-physical", path); err != nil {
						t.Fatal(err)
					}
					if component == "root" {
						t.Cleanup(func() {
							if err := os.RemoveAll(path + "-physical"); err != nil {
								t.Error(err)
							}
						})
					}
				}
				r, err := InspectRetained(context.Background(), f.root, f.ack, f.expected)
				if r != nil {
					_ = r.Close()
					t.Fatal("unsafe directory accepted")
				}
				if err == nil {
					t.Fatal("unsafe directory not refused")
				}
			})
		}
	}
}

func TestRetainedStaleBeforeOutputAndFinalTrailer(t *testing.T) {
	for _, phase := range []string{"before", "final"} {
		for _, name := range []string{"extra-blob", "missing-blob", "unknown-payload", "staging", "mode", "size", "symlink", "fifo", "hardlink", "replace", "same-size-drift", "record-tamper", "ready-tamper", "manifest-tamper", "root-replace", "operation-replace", "payload-replace", "files-replace"} {
			t.Run(phase+"/"+name, func(t *testing.T) {
				f := newExportFixture(t, false)
				r := f.inspect(t)
				a := f.approval(t, r)
				if phase == "before" {
					exportTestMutate(t, f, name)
				} else {
					r.state.checkpoint = func(point string) error {
						if point == "final" {
							exportTestMutate(t, f, name)
						}
						return nil
					}
				}
				var out bytes.Buffer
				if err := r.Export(context.Background(), &out, a); err == nil {
					t.Fatal("stale source accepted")
				}
				if phase == "before" && out.Len() != 0 {
					t.Fatal("stale grant emitted header")
				}
				if bytes.HasSuffix(out.Bytes(), []byte(transfer.End)) {
					t.Fatal("failure emitted successful trailer")
				}
				if len(r.state.owned) != 0 {
					t.Fatal("failure leaked owned descriptors")
				}
			})
		}
	}
}

func TestRetainedInspectionDoesNotReadBlobPayload(t *testing.T) {
	f := newExportFixture(t, false)
	// All metadata/receipts still declare the original hash. Inspection must not
	// detect different same-size bytes: the fresh-grant stream owns hash checking.
	exportTestMutate(t, f, "same-size-drift")
	r := f.inspect(t)
	var out bytes.Buffer
	if err := r.Export(context.Background(), &out, f.approval(t, r)); err == nil {
		t.Fatal("hash mismatch accepted")
	}
	if out.Len() == 0 || bytes.HasSuffix(out.Bytes(), []byte(transfer.End)) {
		t.Fatal("incorrect partial-stream behavior")
	}
}

type exportBodyMutationWriter struct {
	out    bytes.Buffer
	writes int
	mutate func()
}

func (w *exportBodyMutationWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	w.writes++
	// EncodeChecked writes magic, length, manifest, then the first blob body.
	if w.writes == 4 {
		w.mutate()
	}
	return n, err
}

func TestRetainedBlobCloseDetectsChangesBeforeFinalCallback(t *testing.T) {
	for _, mutation := range []string{"same-size-drift", "replace", "symlink", "hardlink", "mode"} {
		t.Run(mutation, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			finalCalled := false
			r.state.checkpoint = func(point string) error {
				if point == "final" {
					finalCalled = true
				}
				return nil
			}
			writer := &exportBodyMutationWriter{mutate: func() { exportTestMutate(t, f, mutation) }}
			if err := r.Export(context.Background(), writer, f.approval(t, r)); err == nil {
				t.Fatal("changed open source accepted")
			}
			if finalCalled || bytes.HasSuffix(writer.out.Bytes(), []byte(transfer.End)) {
				t.Fatal("blob close did not stop stream")
			}
			if len(r.state.owned) != 0 {
				t.Fatal("blob close failure leaked descriptors")
			}
		})
	}
}

func TestRetainedMetadataDeviceAndOwnershipChecks(t *testing.T) {
	s := exportState{dev: 7, ino: 1, links: 1, size: 0, mode: unix.S_IFREG | 0600, uid: uint32(os.Geteuid())}
	if !s.private(false, 7) || s.private(false, 8) {
		t.Fatal("device check")
	}
	s.uid++
	if s.private(false, 7) {
		t.Fatal("ownership check")
	}
	s.uid = uint32(os.Geteuid())
	s.links = 2
	if s.private(false, 7) {
		t.Fatal("link check")
	}
	s.links = 1
	s.mode = unix.S_IFREG | unix.S_ISUID | 0600
	if s.private(false, 7) {
		t.Fatal("special mode check")
	}
}

func TestRetainedFreshMetadataMustMatchEveryRecordedField(t *testing.T) {
	for _, field := range []string{"device", "inode", "uid", "gid", "mode", "links", "size", "mtime-seconds", "mtime-nanoseconds", "ctime-seconds", "ctime-nanoseconds"} {
		t.Run(field, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			state := &r.state.blobs[0].initial
			switch field {
			case "device":
				state.dev++
			case "inode":
				state.ino++
			case "uid":
				state.uid++
			case "gid":
				state.gid++
			case "mode":
				state.mode ^= 0100
			case "links":
				state.links++
			case "size":
				state.size++
			case "mtime-seconds":
				state.mtime.Sec++
			case "mtime-nanoseconds":
				state.mtime.Nsec++
			case "ctime-seconds":
				state.ctime.Sec++
			case "ctime-nanoseconds":
				state.ctime.Nsec++
			}
			var out bytes.Buffer
			if err := r.Export(context.Background(), &out, f.approval(t, r)); err == nil {
				t.Fatal("fresh metadata ignored recorded field", field)
			}
			if out.Len() != 0 || len(r.state.owned) != 0 {
				t.Fatal("metadata mismatch emitted output or leaked descriptors")
			}
		})
	}
}

func TestRetainedOwnedCloseAndCancellationWithholdTrailer(t *testing.T) {
	for _, failure := range []string{"blob-close", "directory-close", "final-cancel", "close-cancel", "checkpoint", "output"} {
		t.Run(failure, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injected := errors.New("synthetic owned close/checkpoint failure")
			observed := false
			r.state.close = func(file *os.File) error {
				state, statErr := exportStat(file)
				closeErr := file.Close()
				if failure == "blob-close" && statErr == nil && state.ino == r.state.blobs[0].initial.ino && file.Name() == "retained-data" {
					observed = true
					return errors.Join(closeErr, injected)
				}
				if file == r.state.dirs[0].file {
					if failure == "directory-close" {
						observed = true
						return errors.Join(closeErr, injected)
					}
					if failure == "close-cancel" {
						observed = true
						cancel()
					}
				}
				return closeErr
			}
			r.state.checkpoint = func(point string) error {
				if point == "final" {
					if failure == "final-cancel" {
						observed = true
						cancel()
					}
					if failure == "checkpoint" {
						observed = true
						return injected
					}
				}
				return nil
			}
			var out bytes.Buffer
			var writer io.Writer = &out
			if failure == "output" {
				writer = exportFailWriter{&out}
				observed = true
			}
			err := r.Export(ctx, writer, f.approval(t, r))
			if err == nil {
				t.Fatal("fault accepted")
			}
			if (failure == "blob-close" || failure == "directory-close") && !errors.Is(err, injected) {
				t.Fatal("owned close cause lost", err)
			}
			if !observed {
				t.Fatal("fault seam was not reached")
			}
			if bytes.HasSuffix(out.Bytes(), []byte(transfer.End)) || len(r.state.owned) != 0 {
				t.Fatal("fault emitted trailer or leaked handles")
			}
		})
	}
}

type exportFailWriter struct{ out *bytes.Buffer }

func (w exportFailWriter) Write(p []byte) (int, error) {
	n, _ := w.out.Write(p[:1])
	return n, errors.New("synthetic output failure")
}

func TestRetainedCloseConsumes(t *testing.T) {
	f := newExportFixture(t, false)
	r := f.inspect(t)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Export(context.Background(), io.Discard, f.approval(t, r)); !errors.Is(err, ErrExportState) {
		t.Fatal(err)
	}
}

func TestRetainedInspectionOwnedCloseFaults(t *testing.T) {
	for _, failure := range []string{"control-close", "members-close", "cleanup-close"} {
		t.Run(failure, func(t *testing.T) {
			f := newExportFixture(t, false)
			if failure == "cleanup-close" {
				exportTestWrite(t, filepath.Join(f.op, "payload-result.json"), []byte(`{}`))
			}
			injected := errors.New("synthetic inspection close failure")
			opened := map[*os.File]bool{}
			observed := false
			r, err := inspectRetainedIO(context.Background(), f.root, f.ack, f.expected, exportIO{close: func(file *os.File) error {
				opened[file] = true
				closeErr := file.Close()
				if failure == "control-close" && file.Name() == "retained-data" || failure == "members-close" && file.Name() == "retained-members" || failure == "cleanup-close" && file.Name() == "operation-root" {
					observed = true
					return errors.Join(closeErr, injected)
				}
				return closeErr
			}})
			if r != nil {
				_ = r.Close()
				t.Fatal("inspection close failure returned handle")
			}
			if err == nil || !observed || !errors.Is(err, injected) {
				t.Fatal("inspection close failure lost", err)
			}
			for file := range opened {
				if _, statErr := file.Stat(); !errors.Is(statErr, os.ErrClosed) {
					t.Fatal("close seam did not close owned file", statErr)
				}
			}
		})
	}
}
