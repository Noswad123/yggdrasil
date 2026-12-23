//go:build linux && (amd64 || arm64)

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/transfer"
)

func requestTestManifest() handoff.Export {
	sum := sha256.Sum256([]byte("exact fixture bytes\x00\n"))
	return handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-9222-222222222222",
		Incarnation: "33333333-3333-4333-a333-333333333333", PolicyDigest: strings.Repeat("a", 64),
		Files: []handoff.File{{Path: "fixture.bin", Mode: handoff.Regular, Size: int64(len("exact fixture bytes\x00\n")), SHA256: hex.EncodeToString(sum[:])}}}
}

func requestTestApproval(root string) destination.ReceiveApproval {
	m := requestTestManifest()
	digest, _ := m.Digest()
	return destination.ReceiveApproval{Confirmed: true, Quiescent: true,
		Root:                    destination.RootRef{Path: root, Identity: "0:1:1"},
		Expected:                transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest},
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
}

// Synthetic inspect/receive never call destination admission, device discovery,
// or staging. Matching receipts here establish transport correlation only.
func requestFixtureResponse() int {
	switch os.Args[1] {
	case "capabilities":
		if len(os.Args) != 2 {
			return 110
		}
		return helper.Run(context.Background(), []string{"capabilities"}, nil, os.Stdout)
	case "inspect-root":
		cwd, err := os.Getwd()
		if err != nil || !reflect.DeepEqual(os.Args[1:], []string{"inspect-root", "--root", cwd}) {
			return 111
		}
		r := helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1, Disposition: "root_inspected",
			Inspection: &helper.RootInspection{Identity: "0:1:1", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}}
		if json.NewEncoder(os.Stdout).Encode(r) != nil {
			return 112
		}
		return 0
	case "receive":
		cwd, err := os.Getwd()
		if err != nil {
			return 113
		}
		a := requestTestApproval(cwd)
		// Spell out the wire independently of receiveArgs; unexpected grants fail.
		e := a.Expected
		want := []string{"receive", "--root", cwd, "--confirm-root", "0:1:1", "--expect-operation", e.OperationID,
			"--expect-workspace", e.WorkspaceID, "--expect-incarnation", e.Incarnation, "--expect-policy", e.PolicyDigest,
			"--expect-manifest", e.ManifestDigest, "--confirm-destination-policy", a.DestinationPolicyDigest,
			"--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}
		if !reflect.DeepEqual(os.Args[1:], want) {
			return 114
		}
		d, err := transfer.Open(context.Background(), os.Stdin, e)
		if err != nil {
			return 115
		}
		var payload bytes.Buffer
		if len(d.Manifest().Files) != 1 || d.ReadFile(&payload) != nil || payload.String() != "exact fixture bytes\x00\n" {
			return 115
		}
		if !fixtureWrite("awaiting-eof", []byte("payload matched")) {
			return 116
		}
		v, err := d.Finish()
		if err != nil {
			return 115
		}
		if !fixtureWrite("verified-eof", []byte("verified")) {
			return 116
		}
		r := helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1, Disposition: "receiver_ready",
			Staging: &helper.StageWire{Contract: "ygg.handoff.destination-stage.v1", Disposition: "receiver_ready",
				Namespace: "workspace-" + e.WorkspaceID, Creation: "created", Transfer: "verified", Publication: "acknowledged",
				Receipt: &destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
					OperationID: e.OperationID, WorkspaceID: e.WorkspaceID, Incarnation: e.Incarnation, PolicyDigest: e.PolicyDigest,
					ManifestDigest: e.ManifestDigest, DestinationPolicyDigest: a.DestinationPolicyDigest, StagingPolicyDigest: a.StagingPolicyDigest, Files: v.Files, Bytes: v.Bytes}}}
		if json.NewEncoder(os.Stdout).Encode(r) != nil {
			return 117
		}
		return 0
	}
	return 118
}

func TestRequestFixedArgumentVectors(t *testing.T) {
	for _, tc := range []struct {
		request peer.ControlRequest
		want    []string
	}{
		{peer.ControlRequest{Kind: "capabilities"}, []string{"capabilities"}},
		{peer.ControlRequest{Kind: "inspect-root", Root: "/owned/root"}, []string{"inspect-root", "--root", "/owned/root"}},
	} {
		got, err := controlArgs(tc.request)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("control args=%q err=%v", got, err)
		}
	}
	a := requestTestApproval("/owned/root")
	e := a.Expected
	want := []string{"receive", "--root", a.Root.Path, "--confirm-root", a.Root.Identity,
		"--expect-operation", e.OperationID, "--expect-workspace", e.WorkspaceID, "--expect-incarnation", e.Incarnation,
		"--expect-policy", e.PolicyDigest, "--expect-manifest", e.ManifestDigest,
		"--confirm-destination-policy", a.DestinationPolicyDigest, "--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}
	got, err := receiveArgs(a)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("receive args=%q err=%v", got, err)
	}
}

func TestControlNativeCapabilitiesAndSyntheticInspection(t *testing.T) {
	c := processTestConfig(t, "success")
	ctx := processTestContext(t)
	p, err := New(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := p.Identity(ctx)
	if err != nil || identity != c.Identity {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}
	if _, err := os.Stat(filepath.Join(c.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("New/Identity launched process: %v", err)
	}
	result, err := p.Control(ctx, peer.ControlRequest{Kind: "capabilities"})
	if err != nil || !result.EOF || !result.Exit.Known || result.Exit.Code != 0 {
		t.Fatalf("control=%+v err=%v", result, err)
	}
	var want bytes.Buffer
	if code := helper.Run(ctx, []string{"capabilities"}, nil, &want); code != 0 {
		t.Fatalf("capabilities code=%d", code)
	}
	if !bytes.Equal(result.Output, want.Bytes()) {
		t.Fatal("capabilities differs from actual helper.Run")
	}
	result, err = p.Control(ctx, peer.ControlRequest{Kind: "inspect-root", Root: c.WorkDir})
	if err != nil || !result.EOF || !result.Exit.Known || result.Exit.Code != 0 {
		t.Fatalf("inspect=%+v err=%v", result, err)
	}
	r, err := helper.DecodeReceiveResponse(bytes.NewReader(result.Output))
	if err != nil || r.Inspection == nil || r.Inspection.Identity != "0:1:1" || r.Inspection.BackingQualified {
		t.Fatalf("synthetic inspection=%+v err=%v", r, err)
	}
}

func TestRequestRejectsBeforeLaunchOrWorkLease(t *testing.T) {
	c := processTestConfig(t, "success")
	ctx := processTestContext(t)
	p := &Peer{config: c}
	// Keeping the lease busy distinguishes argument validation from process work.
	v := artifactTestVerify(t, c)
	for _, r := range []peer.ControlRequest{{}, {Kind: "verify-stream"}, {Kind: "capabilities", Root: c.WorkDir}, {Kind: "inspect-root", Root: "/"}, {Kind: "inspect-root", Root: "relative"}, {Kind: "receive"}, {Kind: "capabilities;exit"}} {
		if _, err := p.Control(ctx, r); !errors.Is(err, ErrRequest) {
			t.Fatalf("bad control reached artifact work: %+v %v", r, err)
		}
	}
	for _, change := range []func(*destination.ReceiveApproval){
		func(a *destination.ReceiveApproval) { a.Confirmed = false },
		func(a *destination.ReceiveApproval) { a.Quiescent = false },
		func(a *destination.ReceiveApproval) { a.Root.Identity = "0:0:1" },
		func(a *destination.ReceiveApproval) { a.Root.Path = "/" },
		func(a *destination.ReceiveApproval) { a.Expected.ManifestDigest = "bad" },
		func(a *destination.ReceiveApproval) { a.Expected.OperationID = a.Expected.WorkspaceID },
		func(a *destination.ReceiveApproval) { a.DestinationPolicyDigest = strings.Repeat("0", 64) },
		func(a *destination.ReceiveApproval) { a.StagingPolicyDigest = strings.Repeat("0", 64) },
	} {
		a := requestTestApproval(c.WorkDir)
		change(&a)
		s, err := p.StartReceive(ctx, a)
		if s != nil {
			_ = s.Abort(ctx)
			t.Fatal("invalid grant launched child")
		}
		if !errors.Is(err, ErrRequest) {
			t.Fatalf("bad grant reached artifact work: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(c.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bad request touched marker: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStartReceiveNativeExactStreamAndHalfClose(t *testing.T) {
	for _, tail := range []string{"", "trailing"} {
		t.Run("tail-"+tail, func(t *testing.T) {
			c := processTestConfig(t, "success")
			ctx := processTestContext(t)
			p, err := New(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			a := requestTestApproval(c.WorkDir)
			session, err := p.StartReceive(ctx, a)
			if session != nil {
				defer func() { processTestCleanup(session.(*processSession)) }()
			}
			if err != nil {
				t.Fatal(err)
			}
			m := requestTestManifest()
			if err := transfer.Encode(ctx, session.Input(), m, func(handoff.File) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("exact fixture bytes\x00\n")), nil
			}); err != nil {
				t.Fatal(err)
			}
			if tail != "" {
				if _, err := io.WriteString(session.Input(), tail); err != nil {
					t.Fatal(err)
				}
			}
			// Before half-close, a valid terminal frame is not actual EOF.
			if tail == "" {
				processTestMarker(t, c, "awaiting-eof")
				if _, err := os.Stat(filepath.Join(c.WorkDir, "verified-eof")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("accepted before actual EOF: %v", err)
				}
			}
			if err := session.Input().Close(); err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(session.Output())
			if err != nil {
				t.Fatal(err)
			}
			_ = session.Output().Close()
			exit, err := session.Wait(ctx)
			if err != nil || !exit.Known {
				t.Fatalf("exit=%+v err=%v", exit, err)
			}
			if tail != "" {
				if exit.Code == 0 || len(data) != 0 {
					t.Fatalf("trailing bytes accepted: %+v %s", exit, data)
				}
				return
			}
			if exit.Code != 0 {
				t.Fatalf("receive exit=%+v", exit)
			}
			receipt, err := helper.AcceptReceive(bytes.NewReader(data), m, helper.ReceiptExpectation{Transfer: a.Expected, DestinationPolicyDigest: a.DestinationPolicyDigest, StagingPolicyDigest: a.StagingPolicyDigest}, exit)
			if err != nil || receipt.Bytes != m.Files[0].Size || receipt.Files != 1 {
				t.Fatalf("matching receipt=%+v err=%v", receipt, err)
			}
			entries, err := os.ReadDir(c.WorkDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() == "fixture-coverage" && entry.IsDir() {
					continue
				}
				if entry.IsDir() || (entry.Name() != fixtureModeFile && entry.Name() != "started" && entry.Name() != "awaiting-eof" && entry.Name() != "verified-eof") {
					t.Fatalf("fixture wrote destination state: %s", entry.Name())
				}
			}
		})
	}
}

func TestControlRequiresBoundedOutputAndActualEOF(t *testing.T) {
	for _, mode := range []string{"stdout-large", "json-hold", "blocked-stdout", "blocked-stdin"} {
		t.Run(mode, func(t *testing.T) {
			c := processTestConfig(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			result, err := (&Peer{config: c}).Control(ctx, peer.ControlRequest{Kind: "capabilities"})
			if err == nil {
				t.Fatalf("unbounded/no-EOF control succeeded: %+v", result)
			}
			if time.Since(start) >= 5*time.Second {
				t.Fatal("caller deadline not clipped below safety bound")
			}
			if result.EOF || len(result.Output) != 0 {
				t.Fatalf("partial control promoted: %+v", result)
			}
			checkCtx := processTestContext(t)
			v, err := verifyHelper(checkCtx, c)
			if err != nil {
				t.Fatalf("control cleanup did not release lease: %v", err)
			}
			if err := v.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRequestNilAndEarlyCanceledContexts(t *testing.T) {
	c := processTestConfig(t, "success")
	p := &Peer{config: c}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{nil, canceled} {
		want := ErrRequest
		if ctx != nil {
			want = context.Canceled
		}
		if _, err := New(ctx, c); !errors.Is(err, want) {
			t.Fatalf("New: %v", err)
		}
		if _, err := p.Identity(ctx); !errors.Is(err, want) {
			t.Fatalf("Identity: %v", err)
		}
		if _, err := p.Control(ctx, peer.ControlRequest{Kind: "capabilities"}); !errors.Is(err, want) {
			t.Fatalf("Control: %v", err)
		}
		s, err := p.StartReceive(ctx, requestTestApproval(c.WorkDir))
		if s != nil {
			_ = s.Abort(context.Background())
			t.Fatal("early cancellation launched a session")
		}
		if !errors.Is(err, want) {
			t.Fatalf("StartReceive: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(c.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("early cancellation launched fixture: %v", err)
	}
}

func TestStartReceivePostSpawnCancellationAndDeadline(t *testing.T) {
	c := processTestConfig(t, "success")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	session, err := (&Peer{config: c}).StartReceive(ctx, requestTestApproval(c.WorkDir))
	if session != nil {
		defer func() { processTestCleanup(session.(*processSession)) }()
	}
	if err != nil {
		t.Fatal(err)
	}
	s := session.(*processSession)
	callerDeadline, _ := ctx.Deadline()
	actualDeadline, ok := s.ctx.Deadline()
	if !ok || actualDeadline.After(callerDeadline) {
		t.Fatal("receive attempt enlarged caller deadline")
	}
	processTestMarker(t, c, "started")
	cancel() // Fixture is blocked waiting for its transfer header, after exec.
	exit, err := session.Wait(processTestContext(t))
	if !errors.Is(err, context.Canceled) || !exit.Known || exit.Code == 0 {
		t.Fatalf("post-spawn cancellation exit=%+v err=%v", exit, err)
	}
	if _, err := session.Input().Write([]byte("late")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("input survived cancellation: %v", err)
	}
	if _, err := session.Output().Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("output survived cancellation: %v", err)
	}
	v, err := verifyHelper(processTestContext(t), c)
	if err != nil {
		t.Fatalf("canceled receive retained work lease: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
}
