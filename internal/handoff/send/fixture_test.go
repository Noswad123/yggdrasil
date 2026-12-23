//go:build linux || darwin

package send

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/transfer"
)

const (
	testOperation   = "11111111-1111-4111-8111-111111111111"
	testWorkspace   = "22222222-2222-4222-8222-222222222222"
	testIncarnation = "33333333-3333-4333-8333-333333333333"
	testAttempt     = "44444444-4444-4444-8444-444444444444"
	testOther       = "55555555-5555-4555-8555-555555555555"
)

func testJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testSHA(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// Independent digest oracle: top-level digest is absent, not an empty string.
func testReviewHash(t *testing.T, value any) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(testJSON(t, value), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "digest")
	return testSHA(testJSON(t, fields))
}

func testInputs(base string) Inputs {
	p := start.Profile{Contract: start.ProfileContract, Version: 1, ID: "synthetic", Revision: 1,
		SourceDir: filepath.Join(base, "source"), WorktreeParent: filepath.Join(base, "worktrees"),
		OperationRoot: filepath.Join(base, "operations"), LifecycleStateRoot: filepath.Join(base, "state"), LifecycleDataRoot: filepath.Join(base, "data"),
		Remote: start.Remote{SSHHost: "synthetic-host", AddressFamily: "auto", Root: "/synthetic/remote"},
		Policy: start.Policy{Paths: []string{"synthetic.txt"}, Excluded: []string{}}}
	c := Config{Contract: ConfigContract, Version: 1, Machine: p.Remote.SSHHost,
		SSHPath: filepath.Join(base, "artifacts", "ssh-must-not-run"), SSHDigest: strings.Repeat("a", 64),
		RemoteHelperPath: "/synthetic/helper", RemoteHelperDigest: strings.Repeat("b", 64),
		WorkDir: filepath.Join(base, "work"), HomeDir: base, AuthSocket: "", JournalRoot: filepath.Join(base, "journal")}
	in := Inputs{Profile: p, OperationID: testOperation, AttemptID: testAttempt, Transport: c}
	in.LocalReady = testReady(p, testOperation)
	return in
}

func testReady(p start.Profile, operation string) start.LocalResult {
	op := filepath.Join(p.OperationRoot, operation)
	return start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: operation,
		OperationPath: op, WorktreePath: filepath.Join(p.WorktreeParent, "handoff-"+operation), Git: "succeeded", Payload: "succeeded",
		LifecycleDisposition: "succeeded", PayloadReceipt: &payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: operation,
			Directory: filepath.Join(op, "payload"), ManifestDigest: strings.Repeat("e", 64), Files: len(p.Policy.Paths)}}
}

func testReadyEnvelope(t *testing.T, r start.LocalResult) []byte {
	t.Helper()
	return testJSON(t, map[string]any{"contract": "ygg.handoff.cli.v1", "version": 1, "disposition": "local_ready",
		"warning": "synthetic caller-observed local_ready with nil error", "plan": nil, "local_start": r, "error": nil})
}

func testCapabilities() helper.Capabilities {
	// Same current contracts/limits as coordinator's capability fixture, but
	// explicitly synthetic Linux metadata even when these tests run on Darwin.
	return helper.Capabilities{Commands: []string{"capabilities", "verify-stream", "inspect-root", "receive"},
		TransferVersion: transfer.Version, ManifestContract: handoff.Contract, VerificationContract: transfer.VerificationContract,
		ActualEOFRequired: true, DestinationReceive: true, SourceApply: false, MaxManifestBytes: handoff.MaxManifestBytes,
		MaxFiles: handoff.MaxFiles, MaxFileBytes: handoff.MaxFileBytes, MaxTotalBytes: handoff.MaxTotalBytes,
		MaxResponseBytes: helper.MaxResponseBytes, AttemptSeconds: 900, OS: "linux", Arch: "amd64", ReceiveContract: helper.ReceiveContract,
		ReceiveQualification: "synthetic_only_native_pending", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
}

func testInspection() helper.RootInspection {
	return helper.RootInspection{Identity: "0:1:2", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), BackingQualified: false}
}

func testReview(t *testing.T, in Inputs) Review {
	t.Helper()
	v, err := Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	p := coordinator.SendPlan{Contract: coordinator.PlanContract, Version: 1, Disposition: "review_only", AttemptID: in.AttemptID,
		ProfileDigest: v.ProfileDigest, Peer: peer.Identity{ID: "synthetic-peer", HelperDigest: in.Transport.RemoteHelperDigest},
		Root: destination.RootRef{Path: in.Profile.Remote.Root, Identity: "0:1:2"}, JournalRoot: in.Transport.JournalRoot, LocalRoots: localRoots(in),
		Source: payload.RootRef{Path: in.Profile.OperationRoot, Identity: strings.Repeat("c", 64)}, OperationID: in.OperationID,
		WorkspaceID: testWorkspace, Incarnation: testIncarnation, ManifestDigest: in.LocalReady.PayloadReceipt.ManifestDigest,
		PolicyDigest: v.PolicyDigest, Files: v.Files, Bytes: v.Bytes, Capabilities: testCapabilities(), Inspection: testInspection(),
		ExecutionQualification: "blocked_native_qualification"}
	p.Digest, err = coordinator.PlanDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	r := Review{Contract: ReviewContract, Version: 1, Disposition: "review_only", Preview: v, Plan: p}
	r.Digest = testReviewHash(t, r)
	if err := ValidateReview(r); err != nil {
		t.Fatal("invalid synthetic review", err)
	}
	return r
}

func testCLIEnvelope(t *testing.T, r Review) []byte {
	t.Helper()
	return testJSON(t, map[string]any{"contract": "ygg.handoff.send-cli.v1", "version": 1, "disposition": "review_only",
		"warning": "review only; execution qualification blocked", "preview": nil, "review": r, "result": nil, "error": nil})
}

func testTempDir(t *testing.T) string {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	physical, err := filepath.EvalSymlinks(tmp)
	if tmp == "" || err != nil || !filepath.IsAbs(tmp) {
		t.Skip("parent must supply verified disk-backed TMPDIR")
	}
	for _, blocked := range []string{"/tmp", "/dev/shm"} {
		spelling := filepath.Clean(tmp)
		resolved, _ := filepath.EvalSymlinks(blocked)
		if spelling == blocked || strings.HasPrefix(spelling, blocked+"/") || physical == blocked || strings.HasPrefix(physical, blocked+"/") ||
			resolved != "" && (physical == resolved || strings.HasPrefix(physical, resolved+"/")) {
			t.Skip("parent must supply disk-backed TMPDIR outside /tmp and /dev/shm")
		}
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(physical, &fs); err != nil {
		t.Fatal(err)
	}
	// Linux tmpfs and ramfs. Darwin has a different filesystem type namespace.
	if int64(fs.Type) == 0x01021994 || int64(fs.Type) == 0x858458f6 {
		t.Skip("RAM-backed TMPDIR is not permitted")
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < 8<<20 {
		t.Skip("TMPDIR has less than 8 MiB available")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func testWrite(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
}

type retainedFixture struct {
	in           Inputs
	base, blob   string
	expected     transfer.Expected
	opened       []*payload.Retained
	opens, peers int
}

func newRetainedFixture(t *testing.T) *retainedFixture {
	t.Helper()
	f := &retainedFixture{base: testTempDir(t)}
	f.in = testInputs(f.base)
	for _, dir := range []string{f.in.Profile.OperationRoot, f.in.LocalReady.OperationPath, f.in.LocalReady.PayloadReceipt.Directory,
		filepath.Join(f.in.LocalReady.PayloadReceipt.Directory, "files"), f.in.LocalReady.WorktreePath} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	body := []byte("tiny owned synthetic bytes\n")
	policy, err := f.in.Profile.PolicyDigest()
	if err != nil {
		t.Fatal(err)
	}
	m := handoff.Export{Contract: handoff.Contract, Version: 1, OperationID: testOperation, WorkspaceID: testWorkspace, Incarnation: testIncarnation,
		PolicyDigest: policy, Files: []handoff.File{{Path: "synthetic.txt", Size: int64(len(body)), SHA256: testSHA(body), Mode: handoff.Regular}}}
	digest, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.in.LocalReady.PayloadReceipt.ManifestDigest = digest
	f.in.LocalReady.PayloadReceipt.Bytes = int64(len(body))
	f.expected = transfer.Expected{OperationID: testOperation, WorkspaceID: testWorkspace, Incarnation: testIncarnation, PolicyDigest: policy, ManifestDigest: digest}
	f.blob = filepath.Join(f.in.LocalReady.PayloadReceipt.Directory, "files", "000000.bin")
	// Construct only the owned protocol records, as coordinator's fixtures do.
	// No Git, native capture, source checkout or operator private bytes are used.
	testWrite(t, f.blob, body)
	testWrite(t, filepath.Join(f.in.LocalReady.PayloadReceipt.Directory, "manifest.json"), testJSON(t, m))
	testWrite(t, filepath.Join(f.in.LocalReady.PayloadReceipt.Directory, "ready.json"), testJSON(t, f.in.LocalReady.PayloadReceipt))
	testWrite(t, filepath.Join(f.in.LocalReady.OperationPath, "payload-result.json"), testJSON(t, map[string]any{"receipt": f.in.LocalReady.PayloadReceipt, "succeeded": true}))
	testWrite(t, filepath.Join(f.in.LocalReady.WorktreePath, "owned-checkout.txt"), []byte("owned synthetic checkout remains intact\n"))
	return f
}

func (f *retainedFixture) deps(t *testing.T, p *testPeer) dependencies {
	t.Helper()
	return dependencies{
		openReady: func(ctx context.Context, profile start.Profile, op string, ready start.LocalResult, ack bool) (*start.ReadyInspection, error) {
			f.opens++
			if !ack || op != f.in.OperationID || !reflect.DeepEqual(profile, f.in.Profile) || !reflect.DeepEqual(ready, f.in.LocalReady) {
				t.Fatal("opener received changed selections or inferred acknowledgment")
			}
			r, err := payload.InspectRetained(ctx, profile.OperationRoot, *ready.PayloadReceipt, f.expected)
			if err != nil {
				return nil, err
			}
			f.opened = append(f.opened, r)
			t.Cleanup(func() {
				if err := r.Close(); err != nil {
					t.Error(err)
				}
			})
			return &start.ReadyInspection{Expected: f.expected, Retained: r}, nil
		},
		newPeer: func(_ context.Context, profile start.Profile, config sshpeer.Config) (peer.Transport, error) {
			f.peers++
			if !reflect.DeepEqual(profile, f.in.Profile) || config != f.in.Transport.SSHConfig() {
				t.Fatal("peer received changed transport or profile")
			}
			return p, nil
		},
	}
}

func (f *retainedFixture) assertClosed(t *testing.T) {
	t.Helper()
	for _, r := range f.opened {
		if !errors.Is(r.ValidateExport(payload.ExportApproval{}), payload.ErrExportState) {
			t.Error("orchestration did not close retained handle")
		}
	}
}

func (f *retainedFixture) review(t *testing.T) Review {
	t.Helper()
	v, err := Preview(f.in)
	if err != nil {
		t.Fatal(err)
	}
	p := newTestPeer(t, f.in)
	r, err := probe(context.Background(), f.in, v.Digest, true, f.deps(t, p))
	if err != nil {
		t.Fatal("fixture probe", err)
	}
	f.assertClosed(t)
	return r
}

type testPeer struct {
	t                  *testing.T
	in                 Inputs
	identities, starts int
	controls           []peer.ControlRequest
	identity           func(int, peer.Identity) (peer.Identity, error)
	control            func(context.Context, int, peer.ControlRequest, *peer.ControlResult) error
}

func newTestPeer(t *testing.T, in Inputs) *testPeer { return &testPeer{t: t, in: SnapshotInputs(in)} }

func (p *testPeer) Identity(ctx context.Context) (peer.Identity, error) {
	p.identities++
	id := peer.Identity{ID: "synthetic-peer", HelperDigest: p.in.Transport.RemoteHelperDigest}
	if p.identity != nil {
		return p.identity(p.identities, id)
	}
	return id, ctx.Err()
}

func (p *testPeer) Control(ctx context.Context, req peer.ControlRequest) (peer.ControlResult, error) {
	p.controls = append(p.controls, req)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > coordinator.ControlTimeout {
		p.t.Fatal("control is not bounded to 30 seconds")
	}
	r := peer.ControlResult{EOF: true, Exit: helper.ProcessExit{Known: true, Code: 0}}
	switch req.Kind {
	case "inspect-root":
		if req.Root != p.in.Profile.Remote.Root {
			p.t.Fatal("inspected unselected remote root", req)
		}
		i := testInspection()
		r.Output = testJSON(p.t, helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1, Disposition: "root_inspected", Inspection: &i})
	case "capabilities":
		if req.Root != "" {
			p.t.Fatal("capabilities disclosed a private root")
		}
		c := testCapabilities()
		r.Output = testJSON(p.t, helper.Response{Contract: helper.Contract, Version: 1, Disposition: "capabilities", Capabilities: &c})
	default:
		p.t.Fatal("unexpected control", req)
	}
	if p.control != nil {
		if err := p.control(ctx, len(p.controls), req, &r); err != nil {
			return r, err
		}
	}
	return r, nil
}

func (p *testPeer) StartReceive(context.Context, destination.ReceiveApproval) (peer.Session, error) {
	p.starts++
	p.t.Error("closed qualification gate reached StartReceive")
	return nil, coordinator.ErrQualification
}

func testSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := fmt.Sprint(info.Mode(), info.ModTime().UnixNano())
		if !entry.IsDir() {
			b, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			value += string(b)
		}
		state[name] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func noIODeps(t *testing.T) dependencies {
	t.Helper()
	return dependencies{
		openReady: func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error) {
			t.Error("refusal opened retained metadata")
			return nil, ErrLocalReady
		},
		newPeer: func(context.Context, start.Profile, sshpeer.Config) (peer.Transport, error) {
			t.Error("refusal constructed peer")
			return nil, ErrPeer
		},
	}
}
