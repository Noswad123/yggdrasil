//go:build linux && (amd64 || arm64)

package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/transfer"
)

// Dispatch before testing parses flags. The only executable used by these tests
// is this native test binary, through the production digest-pinned adapter.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "capabilities", "inspect-root", "receive":
			os.Exit(coordinatorLocalHelper(os.Args[1:]))
		}
	}
	os.Exit(m.Run())
}

const coordinatorLocalMode = "fixture-mode"
const coordinatorLocalCalls = "fixture-invocations"

// Root inspection and readiness below are synthetic wire fixtures, NOT native
// qualification. No destination path is opened, staged, or queried for metadata.
func coordinatorLocalHelper(args []string) int {
	mode, err := os.ReadFile(coordinatorLocalMode)
	if err != nil || len(mode) > 32 {
		return 90
	}
	switch string(mode) {
	case "success", "early-refusal", "partial", "truncated-ack", "nonzero", "lost-ack":
	default:
		return 90
	}
	marker, err := os.OpenFile(coordinatorLocalCalls, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 91
	}
	_, writeErr := marker.WriteString(args[0] + "\n")
	if errors.Join(writeErr, marker.Close()) != nil {
		return 91
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if args[0] == "capabilities" {
		if len(args) != 1 {
			return 92
		}
		return helper.Run(ctx, args, nil, os.Stdout)
	}
	f := flag.NewFlagSet("coordinator-local-fixture", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	a := destination.ReceiveApproval{}
	f.StringVar(&a.Root.Path, "root", "", "")
	response := helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1}
	emit := func(code int) int {
		if json.NewEncoder(os.Stdout).Encode(response) != nil {
			return 93
		}
		return code
	}
	if args[0] == "inspect-root" {
		if f.Parse(args[1:]) != nil || f.NArg() != 0 || !reflect.DeepEqual(args, []string{"inspect-root", "--root", a.Root.Path}) {
			return 92
		}
		a.Root.Identity = "0:1:2"
		if !destination.ValidRootRef(a.Root) {
			return 92
		}
		response.Disposition = "root_inspected"
		response.Inspection = &helper.RootInspection{Identity: a.Root.Identity,
			DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), BackingQualified: false}
		return emit(0)
	}
	f.StringVar(&a.Root.Identity, "confirm-root", "", "")
	f.StringVar(&a.Expected.OperationID, "expect-operation", "", "")
	f.StringVar(&a.Expected.WorkspaceID, "expect-workspace", "", "")
	f.StringVar(&a.Expected.Incarnation, "expect-incarnation", "", "")
	f.StringVar(&a.Expected.PolicyDigest, "expect-policy", "", "")
	f.StringVar(&a.Expected.ManifestDigest, "expect-manifest", "", "")
	f.StringVar(&a.DestinationPolicyDigest, "confirm-destination-policy", "", "")
	f.StringVar(&a.StagingPolicyDigest, "confirm-staging-policy", "", "")
	f.BoolVar(&a.Confirmed, "confirm-create", false, "")
	f.BoolVar(&a.Quiescent, "quiescent", false, "")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || a.Validate() != nil {
		return 92
	}
	want := []string{"receive", "--root", a.Root.Path, "--confirm-root", a.Root.Identity,
		"--expect-operation", a.Expected.OperationID, "--expect-workspace", a.Expected.WorkspaceID,
		"--expect-incarnation", a.Expected.Incarnation, "--expect-policy", a.Expected.PolicyDigest,
		"--expect-manifest", a.Expected.ManifestDigest, "--confirm-destination-policy", a.DestinationPolicyDigest,
		"--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}
	if !reflect.DeepEqual(args, want) || a.Root.Identity != "0:1:2" {
		return 92
	}
	if string(mode) == "early-refusal" {
		response.Disposition = "refused"
		return emit(0)
	}
	// Verify consumes the real retained export through actual stdin EOF. Payload
	// bytes go only to the verifier's discard sink, never to a program or workspace.
	v, err := transfer.Verify(ctx, os.Stdin, a.Expected)
	if err != nil {
		return 94
	}
	verified, err := json.Marshal(v)
	if err != nil || os.WriteFile("fixture-verified", verified, 0600) != nil {
		return 95
	}
	if string(mode) == "lost-ack" {
		return 0
	}
	r := &destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: v.OperationID, WorkspaceID: v.WorkspaceID, Incarnation: v.Incarnation,
		PolicyDigest: v.PolicyDigest, ManifestDigest: v.ManifestDigest, Files: v.Files, Bytes: v.Bytes,
		DestinationPolicyDigest: a.DestinationPolicyDigest, StagingPolicyDigest: a.StagingPolicyDigest}
	response.Disposition = "receiver_ready"
	response.Staging = &helper.StageWire{Contract: "ygg.handoff.destination-stage.v1", Disposition: "receiver_ready",
		Namespace: "workspace-" + v.WorkspaceID, Creation: "created", Transfer: "verified", Publication: "acknowledged", Receipt: r}
	switch string(mode) {
	case "partial":
		response.Disposition, response.Staging.Disposition = "partial", "partial"
		response.Staging.Publication, response.Staging.Receipt = "not_attempted", nil
	case "truncated-ack":
		data, err := json.Marshal(response)
		if err != nil {
			return 93
		}
		if _, err := os.Stdout.Write(data[:len(data)/2]); err != nil {
			return 93
		}
		return 0
	case "nonzero":
		return emit(7)
	}
	return emit(0)
}

type coordinatorLocalFixture struct {
	f        planFixture
	source   *payload.Retained
	plan     SendPlan
	approval ExecuteApproval
	child    *localpeer.Peer
	work     string
	deps     executeDeps
}

func newCoordinatorLocalFixture(t *testing.T, mode string) *coordinatorLocalFixture {
	t.Helper()
	x := &coordinatorLocalFixture{f: newPlanFixture(t)}
	private := func() string {
		name, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, 0700); err != nil {
			t.Fatal(err)
		}
		return name
	}
	x.work, x.f.req.JournalRoot = private(), private()
	if err := os.WriteFile(filepath.Join(x.work, coordinatorLocalMode), []byte(mode), 0600); err != nil {
		t.Fatal(err)
	}
	name, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name, err = filepath.EvalSymlinks(name)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, hashErr := io.Copy(h, io.LimitReader(binary, localpeer.MaxArtifactBytes+1))
	if err := errors.Join(hashErr, binary.Close()); err != nil {
		t.Fatal(err)
	}
	if n > localpeer.MaxArtifactBytes {
		t.Fatal("own test binary exceeds localpeer artifact bound")
	}
	id := peer.Identity{ID: "coordinator-fixture", HelperDigest: hex.EncodeToString(h.Sum(nil))}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	x.child, err = localpeer.New(ctx, localpeer.Config{Identity: id, HelperPath: name, WorkDir: x.work})
	if err != nil {
		// Do not chmod, copy, or weaken policy for the parent's executable or its
		// ancestors. The parent must provide an artifact-policy-compatible path.
		t.Fatalf("own test binary %q rejected by localpeer (including native ELF, physical path and mode checks): %v", name, err)
	}
	x.f.req.Peer = id
	x.f.req.Root = destination.RootRef{Path: "/synthetic/remote", Identity: "0:1:2"}
	x.source = x.f.inspect(t)
	x.plan, err = Preview(ctx, x.f.req, x.source, x.child)
	if err != nil {
		t.Fatal(err)
	}
	x.approval = executeTestApproval(t, x.f, x.plan, x.source)
	x.deps = executeDeps{qualification: func(SendPlan) error { return nil }, journal: defaultJournalIO(),
		timeout: 20 * time.Second, cleanupReserve: 5 * time.Second}
	t.Cleanup(func() { x.released(t) })
	x.calls(t, []string{"capabilities", "inspect-root"})
	return x
}

func (x *coordinatorLocalFixture) calls(t *testing.T, want []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(x.work, coordinatorLocalCalls))
	if err != nil || !reflect.DeepEqual(strings.Fields(string(data)), want) {
		t.Fatalf("helper process sequence: %q, want %v: %v", data, want, err)
	}
}

func (x *coordinatorLocalFixture) released(t *testing.T) {
	t.Helper()
	// Identity launches nothing and reacquires the adapter's exclusive work lease.
	// That lease is released only after its process/streams/reaper have joined.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if id, err := x.child.Identity(ctx); err != nil || id != x.f.req.Peer {
		t.Errorf("local child ownership not released before TempDir cleanup: %+v %v", id, err)
	}
}

func (x *coordinatorLocalFixture) run(t *testing.T) (Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	r, err := execute(ctx, x.plan, x.approval, x.source, x.child, x.deps)
	x.released(t)
	if !errors.Is(x.source.ValidateExport(x.approval.Source), payload.ErrExportState) {
		t.Error("execution did not consume source authority")
	}
	return r, err
}

func (x *coordinatorLocalFixture) record(t *testing.T, name string) journalRecord {
	t.Helper()
	// Reuse the existing journal privacy and complete-JSON assertions.
	return (&executeFixture{f: x.f, plan: x.plan}).record(t, name)
}

func TestCoordinatorLocalPeerRetainedExportAcknowledged(t *testing.T) {
	x := newCoordinatorLocalFixture(t, "success")
	before := planSnapshot(t, x.f.root)
	r, err := x.run(t)
	if err != nil || r.Disposition != "acknowledged" || r.Receive != "acknowledged" || r.Sender != "succeeded" || r.HalfClose != "succeeded" || r.Reply != "verified" || r.Process != (helper.ProcessExit{Known: true}) || r.Receipt == nil {
		t.Fatal(r, err)
	}
	x.calls(t, []string{"capabilities", "inspect-root", "capabilities", "inspect-root", "receive"})
	want := destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: x.plan.OperationID, WorkspaceID: x.plan.WorkspaceID, Incarnation: x.plan.Incarnation,
		PolicyDigest: x.plan.PolicyDigest, ManifestDigest: x.plan.ManifestDigest, Files: x.plan.Files, Bytes: x.plan.Bytes,
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	if *r.Receipt != want {
		t.Fatal("inexact verified receipt", r.Receipt)
	}
	if names := journalNames(t, journalPath(x.plan)); !reflect.DeepEqual(names, []string{"intent.json", "receive-started.json", "result.json"}) {
		t.Fatal("unexpected journal records", names)
	}
	for _, phase := range []string{"intent", "receive-started"} {
		if got := x.record(t, phase+".json"); got != newJournalRecord(x.plan, phase) {
			t.Fatal("inexact pre-start evidence", got)
		}
	}
	final := x.record(t, "result.json")
	if final.Disposition != r.Disposition || final.Sender != r.Sender || final.HalfClose != r.HalfClose || final.Reply != r.Reply || final.Process != r.Process || final.Receipt == nil || *final.Receipt != want {
		t.Fatal("final evidence disagrees with observed ACK", final)
	}
	if !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
		t.Fatal("export changed retained fixture")
	}
	x.refuseReplay(t)
}

func (x *coordinatorLocalFixture) refuseReplay(t *testing.T) {
	t.Helper()
	before := planSnapshot(t, x.plan.JournalRoot)
	x.source = x.f.inspect(t)
	x.approval = executeTestApproval(t, x.f, x.plan, x.source)
	r, err := x.run(t)
	if !errors.Is(err, ErrExisting) || errors.Is(err, ErrUnknown) || r.Receipt != nil || r.Sender != "not_attempted" {
		t.Fatal("existing operation replayed", r, err)
	}
	x.calls(t, []string{"capabilities", "inspect-root", "capabilities", "inspect-root", "receive", "capabilities", "inspect-root"})
	if !reflect.DeepEqual(before, planSnapshot(t, x.plan.JournalRoot)) {
		t.Fatal("replay changed existing evidence")
	}
}

func TestCoordinatorLocalPeerFailuresRemainUnknown(t *testing.T) {
	for _, mode := range []string{"early-refusal", "partial", "truncated-ack", "nonzero", "lost-ack"} {
		t.Run(mode, func(t *testing.T) {
			x := newCoordinatorLocalFixture(t, mode)
			r, err := x.run(t)
			if !errors.Is(err, ErrUnknown) || r.Disposition != "unknown" || r.Receive == "acknowledged" || r.Receipt != nil {
				t.Fatal("failure promoted to ACK", r, err)
			}
			x.calls(t, []string{"capabilities", "inspect-root", "capabilities", "inspect-root", "receive"})
			data, verifyErr := os.ReadFile(filepath.Join(x.work, "fixture-verified"))
			if mode == "early-refusal" {
				if !errors.Is(verifyErr, os.ErrNotExist) {
					t.Fatal("early reply unexpectedly consumed transfer", verifyErr)
				}
			} else {
				var v transfer.Verified
				if verifyErr != nil || json.Unmarshal(data, &v) != nil || v.Disposition != "stream_verified" || v.OperationID != x.plan.OperationID || v.WorkspaceID != x.plan.WorkspaceID || v.Incarnation != x.plan.Incarnation || v.PolicyDigest != x.plan.PolicyDigest || v.ManifestDigest != x.plan.ManifestDigest || v.Files != x.plan.Files || v.Bytes != x.plan.Bytes {
					t.Fatal("failure did not reach actual transfer EOF verification", string(data), verifyErr)
				}
			}
			if mode == "nonzero" && r.Process != (helper.ProcessExit{Known: true, Code: 7}) {
				t.Fatal("nonzero completion lost", r)
			}
			final := x.record(t, "result.json")
			if final.Disposition != "unknown" || final.Receipt != nil {
				t.Fatal("failure journal conveyed receipt", final)
			}
			x.refuseReplay(t)
		})
	}
}

func TestCoordinatorLocalPeerPublicExecuteStillBlocked(t *testing.T) {
	x := newCoordinatorLocalFixture(t, "success")
	before := planSnapshot(t, x.f.root)
	// Observe only our owned payload blob, after preview/approval and snapshots.
	// IN_ACCESS catches byte reads without depending on filesystem atime policy.
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	}()
	if _, err := unix.InotifyAddWatch(fd, filepath.Join(x.f.ack.Directory, "files", "000000.bin"), unix.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, err := Execute(ctx, x.plan, x.approval, x.source, x.child)
	if !errors.Is(err, ErrQualification) || r.Disposition != "qualification_blocked" || r.Receipt != nil || r.Sender != "not_attempted" {
		t.Fatal(r, err)
	}
	var events [4096]byte
	if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatal("public gate read payload bytes", n, err)
	}
	x.calls(t, []string{"capabilities", "inspect-root"})
	if names := journalNames(t, x.plan.JournalRoot); len(names) != 0 {
		t.Fatal("public gate created evidence", names)
	}
	if !errors.Is(x.source.ValidateExport(x.approval.Source), payload.ErrExportState) {
		t.Fatal("public gate retained source authority")
	}
	x.released(t)
	if !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
		t.Fatal("public gate changed retained fixture")
	}
}
