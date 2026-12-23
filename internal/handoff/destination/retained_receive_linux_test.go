//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	retainedpayload "yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/transfer"
)

// This is an owned synthetic Start acknowledgement, not a native Git/SSH run.
// It exercises actual retained bytes -> framed sender -> guarded receiver staging.
func TestOwnedRetainedSenderToReceiveWorkspace(t *testing.T) {
	for _, file := range []stageTreeTestFile{{path: "app/main.ts", data: "export const value = 1;\n"}, {path: "pkg/main.py", data: "print('fixture')\n", executable: true}} {
		t.Run(file.path, func(t *testing.T) {
			ctx := context.Background()
			destinationFixture := newStageTestFixture(t, file)
			base := destinationTemp(t)
			source := filepath.Join(base, "source")
			opsRoot := filepath.Join(base, "operations")
			destinationMkdir(t, source)
			destinationMkdir(t, opsRoot)
			full := filepath.Join(source, file.path)
			if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0600)
			if file.executable {
				mode = 0700
			}
			if err := os.WriteFile(full, []byte(file.data), mode); err != nil {
				t.Fatal(err)
			}
			ref, err := capture.InspectRoot(source)
			if err != nil {
				t.Fatal(err)
			}
			selection := capture.Selection{Root: ref, Paths: []string{file.path}, Excluded: []string{}}
			readApproval := capture.Approval{Approved: true, Root: ref, PolicyDigest: destinationFixture.manifest.PolicyDigest, Paths: []string{file.path}, Excluded: []string{}}
			op, err := retainedpayload.Begin(opsRoot, destinationFixture.manifest.OperationID, struct {
				Fixture bool `json:"fixture"`
			}{true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = op.Close() })
			ack, err := op.Build(ctx, selection, readApproval, destinationFixture.manifest.WorkspaceID, destinationFixture.manifest.Incarnation)
			if err != nil {
				t.Fatal(err)
			}
			if err := op.Record("payload-result.json", struct {
				Receipt   retainedpayload.Receipt `json:"receipt"`
				Succeeded bool                    `json:"succeeded"`
			}{ack, true}); err != nil {
				t.Fatal(err)
			}
			if err := op.Close(); err != nil {
				t.Fatal(err)
			}
			// Sender must not revisit original source paths after retention.
			if err := os.Rename(source, source+"-not-used"); err != nil {
				t.Fatal(err)
			}
			m := destinationFixture.manifest
			digest, err := m.Digest()
			if err != nil {
				t.Fatal(err)
			}
			expected := transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest}
			r, err := retainedpayload.InspectRetained(ctx, opsRoot, ack, expected)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.Close() })
			grant, err := retainedpayload.FreshExportApproval(r, retainedpayload.ExportApproval{Confirmed: true, Quiescent: true, AcknowledgedLocalStart: true, RootRef: r.Ref(), Expected: expected, Source: handoff.Approval{Approved: true, Digest: m.PolicyDigest, Paths: []string{file.path}}})
			if err != nil {
				t.Fatal(err)
			}
			var stream bytes.Buffer
			if err := r.Export(ctx, &stream, grant); err != nil {
				t.Fatal(err)
			}
			approval := ReceiveApproval{Confirmed: true, Quiescent: true, Root: destinationFixture.approval.Root, Expected: expected, DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest()}
			probe := destinationFixture.deps.probe
			result, err := receive(ctx, approval, bytes.NewReader(stream.Bytes()), receiveDeps{inspect: InspectRoot, admit: func(ctx context.Context, i *Inspection, m handoff.Export, a Approval) (*Admission, error) {
				return openApproved(ctx, i, m, a, probe)
			}, stage: destinationFixture.deps})
			if err != nil || result.Disposition != "receiver_ready" || result.Receipt == nil || result.Receipt.ManifestDigest != digest || result.Receipt.Files != 1 || result.Receipt.Bytes != int64(len(file.data)) {
				t.Fatalf("retained-to-receiver: %+v %v", result, err)
			}
			stageTestBytes(t, filepath.Join(destinationFixture.namespace, "source", file.path), []byte(file.data))
		})
	}
}
