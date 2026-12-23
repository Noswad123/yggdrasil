//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/transfer"
)

type remoteStreamFixture struct {
	spec     RecoverySpec
	intent   remotecollect.Intent
	expected remotecollect.Expected
	wire     []byte
	plain    []byte
}

func newRemoteStreamFixture(t *testing.T, data string) remoteStreamFixture {
	t.Helper()
	s := recoveryTestSpec(t)
	s.Baseline.Files = []handoff.File{recoveryTestFile("a", "old", handoff.Regular)}
	bd, err := s.Baseline.Digest()
	if err != nil {
		t.Fatal(err)
	}
	s.Collection.BaselineDigest = bd
	s.Collection.Files = []handoff.File{recoveryTestFile("a", data, handoff.Regular)}
	s.Collection.Changes = []handoff.Change{{Path: "a", Action: handoff.Modify}}
	s.Approval.Paths = []string{"a"}
	m, err := ReturnExport(s)
	if err != nil {
		t.Fatal(err)
	}
	md, _ := m.Digest()
	receipt := destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: s.Baseline.OperationID, WorkspaceID: s.Baseline.WorkspaceID, Incarnation: s.Baseline.Incarnation,
		PolicyDigest: s.Baseline.PolicyDigest, ManifestDigest: bd, DestinationPolicyDigest: destination.PolicyDigest(),
		StagingPolicyDigest: destination.StagingPolicyDigest(), Files: 1, Bytes: 3}
	rd, err := destination.WorkspaceReceiptDigest(s.Baseline, receipt)
	if err != nil {
		t.Fatal(err)
	}
	i := remotecollect.Intent{Contract: remotecollect.IntentContract, Version: 1, RootPath: "/owned/fixture", RootIdentity: "1:2:3",
		Receipt: receipt, Baseline: s.Baseline, CaptureID: s.Collection.CaptureID, PolicyDigest: s.Approval.Digest, Paths: s.Approval.Paths, Excluded: []string{}}
	if _, err := i.Digest(); err != nil {
		t.Fatal(err)
	}
	h := remotecollect.Header{Contract: remotecollect.Contract, Version: 1, BaselineDigest: bd, WorkspaceReceiptDigest: rd,
		CurrentPolicyDigest: s.Approval.Digest, CaptureID: s.Collection.CaptureID, CollectionDigest: collectDigest(s.Collection), ReturnManifestDigest: md, Collection: s.Collection}
	hb, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	if err := transfer.Encode(context.Background(), &plain, m, func(handoff.File) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(data)), nil
	}); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	wire.WriteString(remotecollect.Magic)
	if err := binary.Write(&wire, binary.BigEndian, uint32(len(hb))); err != nil {
		t.Fatal(err)
	}
	wire.Write(hb)
	wire.Write(plain.Bytes())
	return remoteStreamFixture{spec: s, intent: i, expected: remotecollect.Expected{
		OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, CaptureID: s.Collection.CaptureID,
		BaselineDigest: bd, WorkspaceReceiptDigest: rd, CurrentPolicyDigest: s.Approval.Digest,
	}, wire: wire.Bytes(), plain: plain.Bytes()}
}

type remotePipeInput struct {
	*io.PipeWriter
	closeErr error
	closes   atomic.Int32
	started  chan struct{}
	once     sync.Once
}

func (p *remotePipeInput) Write(b []byte) (int, error) {
	p.once.Do(func() { close(p.started) })
	return p.PipeWriter.Write(b)
}

func (p *remotePipeInput) Close() error {
	p.closes.Add(1)
	return errors.Join(p.PipeWriter.Close(), p.closeErr)
}

type remotePipeOutput struct {
	*io.PipeReader
	closeErr error
	closes   atomic.Int32
	eof      atomic.Bool
	started  chan struct{}
	once     sync.Once
}

func (p *remotePipeOutput) Read(b []byte) (int, error) {
	p.once.Do(func() { close(p.started) })
	n, err := p.PipeReader.Read(b)
	if err == io.EOF {
		p.eof.Store(true)
	}
	return n, err
}

func (p *remotePipeOutput) Close() error {
	p.closes.Add(1)
	return errors.Join(p.PipeReader.Close(), p.closeErr)
}

// All four pipe endpoints belong to this fake session. Abort interrupts them
// independently of wrapper locks, then joins the producer like a real owner.
type remotePipeSession struct {
	in         *remotePipeInput
	out        *remotePipeOutput
	serverIn   *io.PipeReader
	serverOut  *io.PipeWriter
	done       chan struct{}
	aborted    chan struct{}
	abortOnce  sync.Once
	exit       helper.ProcessExit
	waitErr    error
	waits      atomic.Int32
	inputBytes atomic.Int64
	nilInput   bool
	nilOutput  bool
}

func (s *remotePipeSession) Input() io.WriteCloser {
	if s.nilInput {
		return nil
	}
	return s.in
}

func (s *remotePipeSession) Output() io.ReadCloser {
	if s.nilOutput {
		return nil
	}
	return s.out
}

func (s *remotePipeSession) Wait(ctx context.Context) (helper.ProcessExit, error) {
	s.waits.Add(1)
	if !s.out.eof.Load() {
		return helper.ProcessExit{}, errors.New("Wait before stdout EOF")
	}
	select {
	case <-s.done:
	case <-ctx.Done():
		return helper.ProcessExit{}, ctx.Err()
	}
	select {
	case <-s.aborted:
		return helper.ProcessExit{}, ErrRecovery
	default:
		return s.exit, s.waitErr
	}
}

func (s *remotePipeSession) Abort(context.Context) error {
	s.abortOnce.Do(func() {
		close(s.aborted)
		_ = s.in.PipeWriter.CloseWithError(ErrRecovery)
		_ = s.out.PipeReader.CloseWithError(ErrRecovery)
		_ = s.serverIn.CloseWithError(ErrRecovery)
		_ = s.serverOut.CloseWithError(ErrRecovery)
	})
	<-s.done
	return nil
}

func newRemotePipeSession(t *testing.T, wire []byte, mode string, configure func(*remotePipeSession)) *remotePipeSession {
	t.Helper()
	ir, iw := io.Pipe()
	or, ow := io.Pipe()
	s := &remotePipeSession{in: &remotePipeInput{PipeWriter: iw, started: make(chan struct{})}, out: &remotePipeOutput{PipeReader: or, started: make(chan struct{})}, serverIn: ir, serverOut: ow,
		done: make(chan struct{}), aborted: make(chan struct{}), exit: helper.ProcessExit{Known: true}}
	if configure != nil {
		configure(s)
	}
	go func() {
		defer close(s.done)
		defer s.serverIn.Close()
		defer s.serverOut.Close()
		if mode == "blocked-output" {
			<-s.aborted
			return
		}
		// Deliberately send before reading intent. A synchronous input writer
		// would deadlock even on the first output header with these pipes.
		if _, err := s.serverOut.Write(wire); err != nil {
			return
		}
		if mode == "hold-output" {
			<-s.aborted
			return
		}
		_ = s.serverOut.Close()
		if mode == "blocked-upload" {
			<-s.aborted
			return
		}
		n, _ := io.Copy(io.Discard, s.serverIn)
		s.inputBytes.Store(n)
	}()
	t.Cleanup(func() { _ = s.Abort(context.Background()) })
	return s
}

func remoteTestContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx, cancel
}

func openRemoteFixture(ctx context.Context, s peer.Session, f remoteStreamFixture) (remotecollect.Header, io.ReadCloser, error) {
	return openRemoteCapture(ctx, s, f.intent, f.expected, f.spec.Baseline, f.spec.Approval)
}

func requireRemoteJoined(t *testing.T, s *remotePipeSession, input io.ReadCloser) {
	t.Helper()
	select {
	case <-s.done:
	default:
		t.Fatal("producer not joined")
	}
	if input != nil {
		owned := input.(*remoteCaptureInput)
		for _, done := range []chan struct{}{owned.upload, owned.watchDone} {
			select {
			case <-done:
			default:
				t.Fatal("owned writer/watcher not joined")
			}
		}
	}
}

func TestRemoteStreamDuplexLargeAndCloseBarrier(t *testing.T) {
	f := newRemoteStreamFixture(t, strings.Repeat("returned", 32<<10))
	ctx, _ := remoteTestContext(t)
	s := newRemotePipeSession(t, f.wire, "", nil)
	h, input, err := openRemoteFixture(ctx, s, f)
	if err != nil {
		t.Fatal(err)
	}
	if h.CaptureID != f.spec.Collection.CaptureID || s.out.eof.Load() || s.inputBytes.Load() != 0 {
		t.Fatal("Open read the body or serialized upload ahead of stdout")
	}
	got, err := io.ReadAll(input)
	if err != nil || !bytes.Equal(got, f.plain) {
		t.Fatal("plain transfer changed", err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil || s.waits.Load() != 1 || s.out.closes.Load() != 1 || s.in.closes.Load() != 1 || s.inputBytes.Load() == 0 {
		t.Fatal("close was not successful and idempotent", err)
	}
	requireRemoteJoined(t, s, input)
}

func TestRemoteStreamProducerFailuresAfterValidBytes(t *testing.T) {
	f := newRemoteStreamFixture(t, "new")
	for _, kind := range []string{"255", "124", "1", "unknown", "stderr", "input-close", "output-close", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := remoteTestContext(t)
			s := newRemotePipeSession(t, f.wire, "", func(s *remotePipeSession) {
				switch kind {
				case "255":
					s.exit.Code = 255
				case "124":
					s.exit.Code = 124
				case "1":
					s.exit.Code = 1
				case "unknown":
					s.exit.Known = false
				case "stderr":
					s.waitErr = errors.New("/private/server/stderr diagnostic")
				case "input-close":
					s.in.closeErr = errors.New("/private/server/stdin close")
				case "output-close":
					s.out.closeErr = errors.New("/private/server/stdout close")
				}
			})
			_, input, err := openRemoteFixture(ctx, s, f)
			if err != nil {
				t.Fatal(err)
			}
			_, readErr := io.ReadAll(input)
			if readErr != nil && kind != "input-close" {
				t.Fatal(readErr)
			}
			if kind == "cancel" {
				cancel()
			}
			err = input.Close()
			if err == nil || strings.Contains(err.Error(), "/private") || input.Close() != err {
				t.Fatal("process failure acknowledged or diagnostic escaped", err)
			}
			requireRemoteJoined(t, s, input)
		})
	}
}

func TestRemoteStreamEarlyCloseAndHeaderErrorsJoin(t *testing.T) {
	f := newRemoteStreamFixture(t, strings.Repeat("x", 96<<10))
	for _, kind := range []string{"early-close", "invalid-header", "header-only", "nil-input", "nil-output", "bad-intent", "bad-expected", "bad-approval", "nil-context"} {
		t.Run(kind, func(t *testing.T) {
			ctx, _ := remoteTestContext(t)
			wire := f.wire
			if kind == "invalid-header" {
				wire = []byte(strings.Repeat("x", len(remotecollect.Magic)))
			}
			if kind == "header-only" {
				wire = wire[:len(wire)-len(f.plain)]
			}
			s := newRemotePipeSession(t, wire, "", func(s *remotePipeSession) {
				s.nilInput, s.nilOutput = kind == "nil-input", kind == "nil-output"
			})
			local := f
			switch kind {
			case "bad-intent":
				local.intent.Contract = "invalid"
			case "bad-expected":
				local.expected.CaptureID = local.expected.OperationID
			case "bad-approval":
				local.spec.Approval.Approved = false
			case "nil-context":
				ctx = nil
			}
			_, input, err := openRemoteFixture(ctx, s, local)
			if kind == "early-close" {
				if err != nil {
					t.Fatal(err)
				}
				if s.out.eof.Load() || input.Close() == nil {
					t.Fatal("metadata replay EOF granted producer completion")
				}
			} else if err == nil || input != nil {
				t.Fatal("bad open succeeded", err)
			}
			if (kind == "invalid-header" || kind == "header-only") && s.in.closes.Load() != 1 {
				t.Fatal("header rejection returned before intent writer joined")
			}
			if strings.HasPrefix(kind, "bad-") || strings.HasPrefix(kind, "nil-") {
				select {
				case <-s.in.started:
					t.Fatal("invalid caller metadata/handles started an intent writer")
				default:
				}
			}
			requireRemoteJoined(t, s, input)
		})
	}
	if err := abortRemoteSession(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := remoteTestContext(t)
	s := newRemotePipeSession(t, f.wire, "blocked-output", nil)
	cancel()
	if err := abortRemoteSession(ctx, s); err != nil {
		t.Fatal(err)
	}
	requireRemoteJoined(t, s, nil)
}

func TestRemoteStreamCancellationInterruptsBothDirections(t *testing.T) {
	f := newRemoteStreamFixture(t, strings.Repeat("x", 96<<10))
	for _, mode := range []string{"blocked-output", "blocked-upload", "blocked-read"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := remoteTestContext(t)
			wire, sessionMode := f.wire, mode
			if mode == "blocked-read" {
				// Open receives complete headers, then Read blocks on a live pipe.
				prefix := len(f.wire) - len(f.plain) + len(transfer.Magic) + 4
				n := int(binary.BigEndian.Uint32(f.wire[prefix-4:]))
				wire = f.wire[:prefix+n]
				sessionMode = "hold-output"
			}
			s := newRemotePipeSession(t, wire, sessionMode, nil)
			finished := make(chan error, 1)
			started := make(chan struct{})
			go func() {
				_, input, err := openRemoteFixture(ctx, s, f)
				if mode == "blocked-output" {
					finished <- err
					return
				}
				if err != nil {
					finished <- err
					return
				}
				if mode == "blocked-upload" {
					_, _ = io.Copy(io.Discard, input)
					close(started)
				} else {
					close(started)
					_, _ = io.Copy(io.Discard, input)
				}
				finished <- input.Close()
			}()
			if mode == "blocked-output" {
				for _, ready := range []chan struct{}{s.in.started, s.out.started} {
					select {
					case <-ready:
					case <-ctx.Done():
						t.Fatal("did not enter blocked Read and Write")
					}
				}
			} else {
				select {
				case <-started:
				case err := <-finished:
					t.Fatal("open failed", err)
				case <-ctx.Done():
					t.Fatal("open blocked")
				}
			}
			if mode == "blocked-upload" && !s.out.eof.Load() {
				t.Fatal("did not exercise raw EOF before upload completion")
			}
			cancel()
			select {
			case err := <-finished:
				if err == nil {
					t.Fatal("canceled stream acknowledged")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("cancellation did not interrupt/join owned I/O")
			}
			requireRemoteJoined(t, s, nil)
		})
	}
}

func TestRemoteStreamBoundIsErrorNotEOF(t *testing.T) {
	s := &remoteCaptureInput{}
	r := &remoteCaptureSource{owner: s, raw: strings.NewReader("x"), total: handoff.MaxTotalBytes + remotecollect.MaxHeaderBytes + handoff.MaxManifestBytes + 4096}
	var b [1]byte
	if _, err := r.Read(b[:]); err == nil || err == io.EOF || s.actualEOF || s.failure == nil {
		t.Fatal("wire limit synthesized actual EOF", err)
	}
}

func TestRemoteStreamCloseAbortConcurrency(t *testing.T) {
	f := newRemoteStreamFixture(t, strings.Repeat("x", 96<<10))
	for i := 0; i < 50; i++ {
		ctx, _ := remoteTestContext(t)
		s := newRemotePipeSession(t, f.wire, "", nil)
		_, input, err := openRemoteFixture(ctx, s, f)
		if err != nil {
			t.Fatal(err)
		}
		drained := i%2 == 0
		if drained {
			if _, err := io.Copy(io.Discard, input); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		results := make(chan error, 4)
		for n := 0; n < 4; n++ {
			wg.Add(1)
			go func() { defer wg.Done(); results <- input.Close() }()
		}
		wg.Add(1)
		go func() { defer wg.Done(); _ = abortRemoteSession(ctx, s) }()
		wg.Wait()
		close(results)
		first := input.Close()
		for err := range results {
			if (!drained && err == nil) || err != first {
				t.Fatal("concurrent close did not preserve first result", err)
			}
		}
		requireRemoteJoined(t, s, input)
	}
}

func TestRemoteStreamRetainProcessBarrier(t *testing.T) {
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(os.Getenv("TMPDIR"))
	if err != nil {
		t.Skip("parent must supply verified disk-backed cache TMPDIR")
	}
	cacheRoot, err := filepath.EvalSymlinks(filepath.Join(cache, "agent-test-runs"))
	if err != nil {
		t.Skip("parent must supply verified disk-backed cache TMPDIR")
	}
	rel, err := filepath.Rel(cacheRoot, tmp)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Skip("TMPDIR must be under the disk-backed agent-test-runs cache")
	}
	f := newRemoteStreamFixture(t, strings.Repeat("returned", 12<<10))
	for _, kind := range []string{"success", "nonzero", "unknown", "stderr", "input-close", "output-close", "existing"} {
		t.Run(kind, func(t *testing.T) {
			root := collectFixtureRoot(t) // Parent supplies verified disk-backed TMPDIR.
			ctx, _ := remoteTestContext(t)
			s := newRemotePipeSession(t, f.wire, "", func(s *remotePipeSession) {
				switch kind {
				case "nonzero":
					s.exit.Code = 255
				case "unknown":
					s.exit.Known = false
				case "stderr":
					s.waitErr = errors.New("/private/server/diagnostic")
				case "input-close":
					s.in.closeErr = errors.New("private input error")
				case "output-close":
					s.out.closeErr = errors.New("private output error")
				}
			})
			dir := filepath.Join(root, "collect-"+f.spec.Collection.CaptureID)
			if kind == "existing" {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			h, input, err := openRemoteFixture(ctx, s, f)
			if err != nil {
				t.Fatal(err)
			}
			spec := f.spec
			spec.Collection = h.Collection
			r, err := Retain(ctx, root, spec, input)
			_, readyErr := os.Lstat(filepath.Join(dir, "ready.json"))
			requireRemoteJoined(t, s, input)
			if errors.Is(err, ErrRecoveryPrivacy) {
				t.Skip("fixture cannot establish private recovery ACL authority")
			}
			if kind == "success" {
				if err != nil || r.Disposition != "verified" || readyErr != nil || s.waits.Load() != 1 {
					t.Fatal("successful producer not retained", r, err, readyErr)
				}
			} else if err == nil || r.Disposition == "verified" || !errors.Is(readyErr, os.ErrNotExist) {
				t.Fatal("bad producer published ready.json", r, err, readyErr)
			}
			if kind == "nonzero" {
				data, readErr := os.ReadFile(filepath.Join(dir, "files", "000000.bin"))
				if readErr != nil || int64(len(data)) != spec.Collection.Files[0].Size || s.waits.Load() != 1 {
					t.Fatal("did not exercise verified bytes before process rejection", readErr)
				}
			}
			requireRemoteJoined(t, s, input)
		})
	}
}
