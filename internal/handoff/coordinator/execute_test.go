package coordinator

import (
	"bytes"
	"context"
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
	"yggdrasil/internal/handoff/payload"
)

var executeTestFault = errors.New("owned fixture fault")

type executeFixture struct {
	f        planFixture
	source   *payload.Retained
	plan     SendPlan
	approval ExecuteApproval
	peer     *executePeer
	deps     executeDeps
	events   []string
}

func newExecuteFixture(t *testing.T) *executeFixture {
	t.Helper()
	x := &executeFixture{f: newPlanFixture(t)}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	// The preview fixture's journal spelling is deliberately inside its source.
	// Execution instead requires an existing, private, disjoint local root.
	x.f.req.JournalRoot = root
	x.source = x.f.inspect(t)
	x.peer = &executePeer{planPeer: &planPeer{t: t, req: x.f.req}, fixture: x}
	x.plan, err = Preview(context.Background(), x.f.req, x.source, x.peer)
	if err != nil {
		t.Fatal(err)
	}
	x.approval = executeTestApproval(t, x.f, x.plan, x.source)
	x.deps = executeDeps{
		qualification: func(SendPlan) error { return nil },
		journal:       defaultJournalIO(), timeout: 4 * time.Second, cleanupReserve: time.Second,
	}
	ops := x.deps.journal
	x.deps.journal.write = func(f *os.File, b []byte) (int, error) {
		x.events = append(x.events, "write:"+f.Name())
		return ops.write(f, b)
	}
	x.deps.journal.sync = func(f *os.File) error {
		err := ops.sync(f)
		if err == nil {
			x.events = append(x.events, "sync:"+f.Name())
		}
		return err
	}
	x.deps.journal.close = func(f *os.File) error {
		err := ops.close(f)
		if err == nil {
			x.events = append(x.events, "close:"+f.Name())
		}
		return err
	}
	return x
}

func executeTestApproval(t *testing.T, f planFixture, p SendPlan, r *payload.Retained) ExecuteApproval {
	t.Helper()
	grant, err := payload.FreshExportApproval(r, payload.ExportApproval{
		Confirmed: true, Quiescent: true, AcknowledgedLocalStart: true,
		RootRef: r.Ref(), Expected: f.expected,
		Source: handoff.Approval{Approved: true, Digest: f.m.PolicyDigest, Paths: []string{"synthetic"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewFreshExecuteApproval(p, r, ExecuteApproval{
		Confirmed: true, Quiescent: true, PlanDigest: p.Digest, ProfileDigest: p.ProfileDigest, Source: grant,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type executePeer struct {
	*planPeer
	fixture    *executeFixture
	mode       string
	starts     int
	session    *localPipeSession
	startErr   error
	nilSession bool
	onInput    func()
	reply      func([]byte) []byte
}

func (p *executePeer) StartReceive(ctx context.Context, grant destination.ReceiveApproval) (Session, error) {
	p.starts++
	x := p.fixture
	want := destination.ReceiveApproval{Confirmed: true, Quiescent: true, Root: x.plan.Root,
		Expected: x.f.expected, DestinationPolicyDigest: x.plan.Capabilities.DestinationPolicyDigest,
		StagingPolicyDigest: x.plan.Capabilities.StagingPolicyDigest}
	if grant != want {
		p.t.Errorf("inexact typed receive grant: %+v", grant)
	}
	if err := x.source.ValidateExport(x.approval.Source); err != nil {
		p.t.Error("source consumed before StartReceive", err)
	}
	for _, name := range []string{"intent.json", "receive-started.json"} {
		record := x.record(p.t, name)
		phase := strings.TrimSuffix(name, ".json")
		if record != newJournalRecord(x.plan, phase) {
			p.t.Error("incomplete pre-start record", name, record)
		}
		wantEvents := []string{"write:" + name, "sync:" + name, "close:" + name, "sync:journal-fence", "sync:operation-root"}
		at := 0
		for _, event := range x.events {
			if at < len(wantEvents) && event == wantEvents[at] {
				at++
			}
		}
		if at != len(wantEvents) {
			p.t.Error("record not fully synced and closed before start", name, x.events)
		}
	}
	if p.nilSession {
		return nil, p.startErr
	}
	data := executeReply(p.t, x.plan)
	if p.reply != nil {
		data = p.reply(data)
	}
	p.session = newLocalPipeSession(p.t, ctx, x.f.expected, data, p.mode, p.onInput)
	return p.session, p.startErr
}

func TestExecuteRejectsReplyBeyondNegotiatedCap(t *testing.T) {
	x := newExecuteFixture(t)
	x.peer.caps = func(c map[string]any) { c["max_response_bytes"] = 2048 }
	plan, err := Preview(context.Background(), x.f.req, x.source, x.peer)
	if err != nil {
		t.Fatal(err)
	}
	x.plan = plan
	x.approval = executeTestApproval(t, x.f, plan, x.source)
	x.peer.reply = func(data []byte) []byte { return append(data, bytes.Repeat([]byte(" "), 4096)...) }
	result, err := execute(context.Background(), x.plan, x.approval, x.source, x.peer, x.deps)
	if !errors.Is(err, ErrUnknown) || !errors.Is(err, ErrNegotiation) || result.Receipt != nil || result.Disposition != "unknown" || x.peer.starts != 1 {
		t.Fatalf("oversized negotiated reply acknowledged: %+v %v", result, err)
	}
}

func executeReply(t *testing.T, p SendPlan) []byte {
	t.Helper()
	r := &destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: p.OperationID, WorkspaceID: p.WorkspaceID, Incarnation: p.Incarnation,
		PolicyDigest: p.PolicyDigest, ManifestDigest: p.ManifestDigest,
		DestinationPolicyDigest: p.Capabilities.DestinationPolicyDigest, StagingPolicyDigest: p.Capabilities.StagingPolicyDigest,
		Files: p.Files, Bytes: p.Bytes}
	return planTestJSON(t, helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1, Disposition: "receiver_ready",
		Staging: &helper.StageWire{Contract: "ygg.handoff.destination-stage.v1", Disposition: "receiver_ready",
			Namespace: "workspace-" + p.WorkspaceID, Creation: "created", Transfer: "verified", Publication: "acknowledged", Receipt: r}})
}

func (x *executeFixture) record(t *testing.T, name string) journalRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(x.plan.JournalRoot, "operation-"+x.plan.OperationID, name))
	if err != nil {
		t.Fatal(err)
	}
	var r journalRecord
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal("incomplete journal JSON", err)
	}
	for _, private := range []string{x.f.root, x.plan.JournalRoot, x.plan.Root.Path, "synthetic retained bytes", "receive-helper", "destination-stage"} {
		if bytes.Contains(data, []byte(private)) {
			t.Error("private path, payload or raw reply persisted", private)
		}
	}
	return r
}

func (x *executeFixture) run(t *testing.T, ctx context.Context) (Result, error) {
	t.Helper()
	// The outer bound is only a safety cushion. Stalled protocol cases use the
	// private 100ms work budget, not scheduler-sensitive normal-path deadlines.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := execute(ctx, x.plan, x.approval, x.source, x.peer, x.deps)
	if !errors.Is(x.source.ValidateExport(x.approval.Source), payload.ErrExportState) {
		t.Error("execute did not consume source")
	}
	if closeErr := x.source.Close(); closeErr != nil {
		t.Error("source close not idempotent", closeErr)
	}
	if x.peer.session != nil {
		x.peer.session.assertJoined(t)
	}
	return r, err
}

func (x *executeFixture) noEffects(t *testing.T, controls int) {
	t.Helper()
	if x.peer.starts != 0 || len(x.peer.controls) != controls {
		t.Error("refusal reached transport", x.peer.starts, x.peer.controls)
	}
	entries, err := os.ReadDir(x.plan.JournalRoot)
	if err != nil || len(entries) != 0 {
		t.Error("refusal created journal", entries, err)
	}
}

func TestExecutePublicQualificationAlwaysClosed(t *testing.T) {
	for _, p := range []SendPlan{{}, {ExecutionQualification: "qualified"}, {Capabilities: helper.Capabilities{DestinationReceive: true, ReceiveQualification: "qualified"}}} {
		if !errors.Is(fixedQualification(p), ErrQualification) {
			t.Fatal("public qualification opened for metadata")
		}
	}
	x := newExecuteFixture(t)
	before := planSnapshot(t, x.f.root)
	controls := len(x.peer.controls)
	r, err := Execute(context.Background(), x.plan, x.approval, x.source, x.peer)
	if !errors.Is(err, ErrQualification) || r.Disposition != "qualification_blocked" || r.Receipt != nil {
		t.Fatal(r, err)
	}
	x.noEffects(t, controls)
	if x.peer.identities != 2 {
		t.Error("closed gate renegotiated identity")
	}
	if !errors.Is(x.source.ValidateExport(x.approval.Source), payload.ErrExportState) {
		t.Error("closed public gate retained authority")
	}
	if err := x.source.Close(); err != nil {
		t.Error(err)
	}
	if !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
		t.Error("closed public gate changed retained fixture")
	}
}

func TestExecuteUnboundApprovalRefusesBeforeEffects(t *testing.T) {
	x := newExecuteFixture(t)
	x.approval.inspection = nil
	r, err := x.run(t, context.Background())
	if !errors.Is(err, ErrApproval) || r.Receipt != nil || r.Disposition != "refused" {
		t.Fatal(r, err)
	}
	x.noEffects(t, 2)
}

func TestExecuteOwnedRetainedPayloadAcknowledged(t *testing.T) {
	x := newExecuteFixture(t)
	before := planSnapshot(t, x.f.root)
	r, err := x.run(t, context.Background())
	if err != nil || r.Disposition != "acknowledged" || r.Receive != "acknowledged" || r.Sender != "succeeded" || r.HalfClose != "succeeded" || r.Reply != "verified" || r.Receipt == nil || r.Process != (helper.ProcessExit{Known: true}) {
		t.Fatal(r, err)
	}
	s := x.peer.session
	if x.peer.starts != 1 || s.aborts.Load() != 0 || !s.inputEOF.Load() || !s.ackAfterEOF.Load() || s.written.Load() == 0 || s.peerErr != nil {
		t.Fatal("not an EOF-verified one-shot export", s.peerErr)
	}
	wantControls := []ControlRequest{{Kind: "capabilities"}, {Kind: "inspect-root", Root: x.plan.Root.Path}, {Kind: "capabilities"}, {Kind: "inspect-root", Root: x.plan.Root.Path}}
	if !reflect.DeepEqual(x.peer.controls, wantControls) {
		t.Error("control ordering", x.peer.controls)
	}
	entries, err := os.ReadDir(filepath.Join(x.plan.JournalRoot, "operation-"+x.plan.OperationID))
	if err != nil || len(entries) != 3 {
		t.Fatal("expected exactly three records", entries, err)
	}
	x.record(t, "intent.json")
	x.record(t, "receive-started.json")
	final := x.record(t, "result.json")
	if final.Disposition != "acknowledged" || final.Sender != r.Sender || final.HalfClose != r.HalfClose || final.Reply != r.Reply || final.Process != r.Process || final.Receipt == nil || *final.Receipt != *r.Receipt {
		t.Error("final evidence mismatch", final)
	}
	if !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
		t.Error("export changed retained records")
	}
}

func TestExecuteOwnedSessionFailuresAreUnknown(t *testing.T) {
	for _, mode := range []string{"early-failure", "no-eof", "eof-no-completion", "completion-no-eof", "malformed", "oversize", "truncated", "exit-unknown", "exit-nonzero", "half-close-error", "output-close-error", "write-error", "wrong-receipt", "source-changed"} {
		t.Run(mode, func(t *testing.T) {
			x := newExecuteFixture(t)
			x.peer.mode = mode
			if mode == "no-eof" || mode == "eof-no-completion" || mode == "completion-no-eof" {
				// This budget includes real journal fsyncs before the session starts.
				// A 100ms work window tested cache latency, not missing peer EOF/Wait.
				x.deps.timeout, x.deps.cleanupReserve = 4*time.Second, time.Second
			}
			if mode == "source-changed" {
				x.deps.checkpoint = func(phase string) error {
					if phase == "before_start" {
						return os.WriteFile(filepath.Join(x.f.ack.Directory, "files", "000000.bin"), []byte("changed owned bytes\n"), 0600)
					}
					return nil
				}
			}
			r, err := x.run(t, context.Background())
			if !errors.Is(err, ErrUnknown) || r.Disposition != "unknown" || r.Receipt != nil || x.peer.starts != 1 {
				t.Fatal(r, err)
			}
			if mode != "wrong-receipt" && x.peer.session.aborts.Load() != 1 {
				t.Error("failure did not abort exactly once")
			}
			if mode == "early-failure" && (x.peer.session.inputEOF.Load() || x.peer.session.written.Load() != 0 || !x.peer.session.inputAttempted.Load()) {
				t.Error("early failure did not exercise blocked actual export")
			}
			if mode == "exit-unknown" && r.Process != (helper.ProcessExit{}) {
				t.Error("unknown exit retained untrusted code", r.Process)
			}
			if mode == "exit-nonzero" && r.Process != (helper.ProcessExit{Known: true, Code: 7}) {
				t.Error("nonzero completion lost", r.Process)
			}
			if mode == "write-error" || mode == "source-changed" {
				if r.Sender != "failed" {
					t.Error("actual Retained.Export failure not classified", r)
				}
			}
			if mode == "half-close-error" && r.HalfClose != "failed" {
				t.Error("half-close failure hidden", r)
			}
			if mode == "no-eof" || mode == "eof-no-completion" || mode == "completion-no-eof" {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Error("missing private work timeout", err)
				}
			}
			final := x.record(t, "result.json")
			if final.Disposition != "unknown" || final.Receipt != nil {
				t.Error("failure journal conveyed receipt", final)
			}
		})
	}
}

func TestExecuteStartFailureDoesNotExport(t *testing.T) {
	for _, tc := range []struct {
		name       string
		nilSession bool
		err        error
	}{
		{"nil-session", true, nil}, {"nil-session-error", true, executeTestFault}, {"session-and-error", false, executeTestFault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newExecuteFixture(t)
			x.peer.nilSession, x.peer.startErr, x.peer.mode = tc.nilSession, tc.err, "wait-abort"
			r, err := x.run(t, context.Background())
			if !errors.Is(err, ErrUnknown) || r.Disposition != "unknown" || r.Receipt != nil || r.Sender != "not_attempted" || x.peer.starts != 1 {
				t.Fatal(r, err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Error("start cause lost", err)
			}
			if s := x.peer.session; s != nil && (s.written.Load() != 0 || s.aborts.Load() != 1) {
				t.Error("start error exported or lost owned session")
			}
		})
	}
}

func TestExecuteConsumedSourceRefusesBeforeStart(t *testing.T) {
	for _, phase := range []string{"closed", "exported", "during-refresh"} {
		t.Run(phase, func(t *testing.T) {
			x := newExecuteFixture(t)
			switch phase {
			case "closed":
				if err := x.source.Close(); err != nil {
					t.Fatal(err)
				}
			case "exported":
				if err := x.source.Export(context.Background(), io.Discard, x.approval.Source); err != nil {
					t.Fatal(err)
				}
			case "during-refresh":
				x.peer.hook = func(_ context.Context, req ControlRequest) {
					if req.Kind == "inspect-root" {
						if err := x.source.Close(); err != nil {
							t.Error(err)
						}
					}
				}
			}
			r, err := x.run(t, context.Background())
			if !errors.Is(err, ErrApproval) || r.Receipt != nil {
				t.Fatal(r, err)
			}
			controls := 2
			if phase == "during-refresh" {
				controls = 4
			}
			x.noEffects(t, controls)
		})
	}
}

func TestExecutePerCallCheckpointsAndCancellation(t *testing.T) {
	for _, phase := range []string{"before_fence", "before_receive_started", "before_start", "before_result"} {
		for _, cancellation := range []bool{false, true} {
			name := phase + "/fault"
			if cancellation {
				name = phase + "/cancel"
			}
			t.Run(name, func(t *testing.T) {
				x := newExecuteFixture(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				x.deps.checkpoint = func(at string) error {
					if at != phase {
						return nil
					}
					if cancellation {
						cancel()
						return nil
					}
					return executeTestFault
				}
				r, err := x.run(t, ctx)
				cause := executeTestFault
				if cancellation {
					cause = context.Canceled
				}
				if !errors.Is(err, cause) || r.Receipt != nil {
					t.Fatal(r, err)
				}
				started := phase == "before_start" || phase == "before_result"
				if errors.Is(err, ErrUnknown) != started {
					t.Error("wrong conservative boundary", r, err)
				}
				wantStarts := 0
				if phase == "before_result" {
					wantStarts = 1
				}
				if x.peer.starts != wantStarts {
					t.Error("unexpected start", x.peer.starts)
				}
				if phase == "before_fence" {
					x.noEffects(t, 4)
				}
				if phase == "before_result" && (r.Reply != "verified" || r.Receive != "acknowledged" || r.Disposition != "unknown") {
					t.Error("final callback promoted visible ACK", r)
				}
			})
		}
	}
	for _, phase := range []string{"before", "during"} {
		t.Run(phase, func(t *testing.T) {
			x := newExecuteFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if phase == "before" {
				cancel()
			} else {
				x.peer.onInput = cancel
				x.peer.mode = "cancel-during"
			}
			r, err := x.run(t, ctx)
			if !errors.Is(err, context.Canceled) || r.Receipt != nil {
				t.Fatal(r, err)
			}
			if phase == "before" {
				x.noEffects(t, 2)
			} else if !errors.Is(err, ErrUnknown) || x.peer.session.aborts.Load() != 1 {
				t.Error("during cancellation not cleaned up", r, err)
			}
			if phase == "during" && !x.peer.session.inputAttempted.Load() {
				t.Error("cancellation did not reach an actual export write")
			}
		})
	}
}

func TestExecuteFinalJournalFaultNeverReturnsReceipt(t *testing.T) {
	for _, fault := range []string{"write", "sync", "close", "journal-close"} {
		t.Run(fault, func(t *testing.T) {
			x := newExecuteFixture(t)
			ops := x.deps.journal
			finalVisible := false
			x.deps.journal.write = func(f *os.File, b []byte) (int, error) {
				n, err := ops.write(f, b)
				if f.Name() == "result.json" {
					finalVisible = n == len(b)
					if fault == "write" {
						return n, errors.Join(err, executeTestFault)
					}
				}
				return n, err
			}
			x.deps.journal.sync = func(f *os.File) error {
				err := ops.sync(f)
				if fault == "sync" && f.Name() == "result.json" {
					return errors.Join(err, executeTestFault)
				}
				return err
			}
			x.deps.journal.close = func(f *os.File) error {
				err := ops.close(f) // A fault never retains the descriptor.
				if fault == "close" && f.Name() == "result.json" || fault == "journal-close" && finalVisible && f.Name() == "journal-fence" {
					return errors.Join(err, executeTestFault)
				}
				return err
			}
			r, err := x.run(t, context.Background())
			if !errors.Is(err, ErrUnknown) || !errors.Is(err, ErrJournal) || !errors.Is(err, executeTestFault) || r.Receipt != nil || r.Disposition != "unknown" || !finalVisible {
				t.Fatal(r, err, finalVisible)
			}
			if r.Reply != "verified" || r.Receive != "acknowledged" {
				t.Error("fixture did not reach final accounting", r)
			}
			if x.record(t, "result.json").Receipt == nil {
				t.Error("fixture did not expose result before failed durability")
			}
		})
	}
}

func TestExecuteExistingOperationFenceNeverReplays(t *testing.T) {
	x := newExecuteFixture(t)
	if _, err := x.run(t, context.Background()); err != nil {
		t.Fatal(err)
	}
	before := planSnapshot(t, x.plan.JournalRoot)
	for _, changedWorkspace := range []bool{false, true} {
		y := newExecuteFixture(t)
		y.f.req.JournalRoot = x.plan.JournalRoot
		y.f.req.AttemptID = "55555555-5555-4555-8555-555555555555"
		if changedWorkspace {
			if err := y.source.Close(); err != nil {
				t.Fatal(err)
			}
			y.f.m.WorkspaceID = "66666666-6666-4666-8666-666666666666"
			digest, err := y.f.m.Digest()
			if err != nil {
				t.Fatal(err)
			}
			y.f.expected.WorkspaceID, y.f.expected.ManifestDigest = y.f.m.WorkspaceID, digest
			y.f.ack.ManifestDigest = digest
			for name, value := range map[string]any{
				filepath.Join(y.f.ack.Directory, "manifest.json"): y.f.m,
				filepath.Join(y.f.ack.Directory, "ready.json"):    y.f.ack,
				filepath.Join(y.f.root, y.f.m.OperationID, "payload-result.json"): struct {
					Receipt   payload.Receipt `json:"receipt"`
					Succeeded bool            `json:"succeeded"`
				}{y.f.ack, true},
			} {
				if err := os.WriteFile(name, planTestJSON(t, value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			y.source = y.f.inspect(t)
		}
		y.peer.req = y.f.req
		var err error
		y.plan, err = Preview(context.Background(), y.f.req, y.source, y.peer)
		if err != nil {
			t.Fatal(err)
		}
		y.approval = executeTestApproval(t, y.f, y.plan, y.source)
		r, err := y.run(t, context.Background())
		if !errors.Is(err, ErrExisting) || r.Receipt != nil || y.peer.starts != 0 {
			t.Fatal("existing operation replayed", r, err)
		}
		if !reflect.DeepEqual(before, planSnapshot(t, x.plan.JournalRoot)) {
			t.Error("existing evidence adopted, repaired or removed")
		}
	}
}
