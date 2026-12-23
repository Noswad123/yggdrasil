package coordinator

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/transfer"
)

// Every worker belongs to this session. Abort closes both ends of both pipes
// before joining the peer, so backpressure never requires a full source EOF.
type localPipeSession struct {
	inR            *io.PipeReader
	inW            *io.PipeWriter
	outR           *io.PipeReader
	outW           *io.PipeWriter
	input          io.WriteCloser
	output         io.ReadCloser
	abort          chan struct{}
	done           chan struct{}
	completed      chan struct{}
	inputStarted   chan struct{}
	abortOnce      sync.Once
	completeOnce   sync.Once
	inputOnce      sync.Once
	aborts         atomic.Int32
	written        atomic.Int64
	inputAttempted atomic.Bool
	activeWrites   atomic.Int32
	activeReads    atomic.Int32
	activeWaits    atomic.Int32
	inputEOF       atomic.Bool
	ackAfterEOF    atomic.Bool
	exit           helper.ProcessExit
	peerErr        error // Read only after done is joined.
}

type pipeInput struct {
	s    *localPipeSession
	mode string
}

func (w pipeInput) Write(b []byte) (int, error) {
	w.s.activeWrites.Add(1)
	defer w.s.activeWrites.Add(-1)
	w.s.inputAttempted.Store(true)
	w.s.inputOnce.Do(func() { close(w.s.inputStarted) })
	if w.mode == "write-error" {
		return 0, executeTestFault
	}
	n, err := w.s.inW.Write(b)
	w.s.written.Add(int64(n))
	return n, err
}

func (w pipeInput) Close() error {
	err := w.s.inW.Close()
	if w.mode == "half-close-error" {
		return errors.Join(err, executeTestFault)
	}
	return err
}

type pipeOutput struct {
	*io.PipeReader
	s    *localPipeSession
	fail bool
}

func (r pipeOutput) Read(b []byte) (int, error) {
	r.s.activeReads.Add(1)
	defer r.s.activeReads.Add(-1)
	return r.PipeReader.Read(b)
}

func (r pipeOutput) Close() error {
	err := r.PipeReader.Close()
	if r.fail {
		return errors.Join(err, executeTestFault)
	}
	return err
}

type eofObserver struct {
	io.Reader
	eof *atomic.Bool
}

func (r eofObserver) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if err == io.EOF {
		r.eof.Store(true)
	}
	return n, err
}

func newLocalPipeSession(t *testing.T, ctx context.Context, expected transfer.Expected, reply []byte, mode string, onInput func()) *localPipeSession {
	t.Helper()
	s := &localPipeSession{abort: make(chan struct{}), done: make(chan struct{}), completed: make(chan struct{}), inputStarted: make(chan struct{}), exit: helper.ProcessExit{Known: true}}
	s.inR, s.inW = io.Pipe()
	s.outR, s.outW = io.Pipe()
	s.input = pipeInput{s, mode}
	s.output = pipeOutput{s.outR, s, mode == "output-close-error"}
	if mode == "exit-unknown" {
		s.exit = helper.ProcessExit{Code: 17}
	}
	if mode == "exit-nonzero" {
		s.exit.Code = 7
	}
	t.Cleanup(func() {
		// Cleanup is registered after fixture cleanup and therefore runs first.
		select {
		case <-s.done:
			s.closePipes()
		default:
			_ = s.Abort(context.Background())
		}
	})
	go func() {
		defer close(s.done)
		if mode == "wait-abort" || mode == "write-error" {
			<-s.abort
			return
		}
		if mode == "early-failure" || mode == "cancel-during" {
			select {
			case <-s.inputStarted:
			case <-s.abort:
				return
			}
			if mode == "cancel-during" {
				onInput()
				<-s.abort
				return
			}
			_, s.peerErr = s.outW.Write([]byte(`{"contract":"ygg.handoff.receive-helper.v1","version":1,"disposition":"failed","inspection":null,"staging":null,"error":null}`))
			_ = s.outW.Close()
			<-s.abort
			return
		}
		_, s.peerErr = transfer.Verify(ctx, eofObserver{s.inR, &s.inputEOF}, expected)
		if s.peerErr != nil {
			// Export failure does not half-close. Abort, not a successful full
			// source read, is the only prerequisite for releasing this worker.
			<-s.abort
			return
		}
		s.ackAfterEOF.Store(s.inputEOF.Load())
		switch mode {
		case "malformed":
			reply = []byte("not JSON")
		case "oversize":
			reply = bytes.Repeat([]byte(" "), helper.MaxResponseBytes+1)
		case "truncated":
			reply = reply[:len(reply)/2]
		case "wrong-receipt":
			reply = bytes.Replace(reply, []byte(expected.ManifestDigest), bytes.Repeat([]byte("f"), 64), 1)
		}
		_, s.peerErr = s.outW.Write(reply)
		if mode == "no-eof" || mode == "completion-no-eof" {
			if mode == "completion-no-eof" {
				s.complete()
			}
			<-s.abort
			return
		}
		_ = s.outW.Close()
		if mode == "eof-no-completion" {
			<-s.abort
			return
		}
		s.complete()
	}()
	return s
}

func (s *localPipeSession) complete()             { s.completeOnce.Do(func() { close(s.completed) }) }
func (s *localPipeSession) Input() io.WriteCloser { return s.input }
func (s *localPipeSession) Output() io.ReadCloser { return s.output }

func (s *localPipeSession) Wait(ctx context.Context) (helper.ProcessExit, error) {
	s.activeWaits.Add(1)
	defer s.activeWaits.Add(-1)
	select {
	case <-s.completed:
		return s.exit, nil
	case <-s.abort:
		return helper.ProcessExit{}, context.Canceled
	case <-ctx.Done():
		return helper.ProcessExit{}, ctx.Err()
	}
}

func (s *localPipeSession) closePipes() {
	_ = s.inR.CloseWithError(executeTestFault)
	_ = s.inW.CloseWithError(executeTestFault)
	_ = s.outR.CloseWithError(executeTestFault)
	_ = s.outW.CloseWithError(executeTestFault)
}

func (s *localPipeSession) Abort(context.Context) error {
	s.abortOnce.Do(func() {
		s.aborts.Add(1)
		close(s.abort)
		s.closePipes()
	})
	<-s.done
	return nil
}

func (s *localPipeSession) assertJoined(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		_ = s.Abort(context.Background())
		t.Fatal("exchange returned before owned peer joined")
	}
	if s.activeWrites.Load() != 0 || s.activeReads.Load() != 0 || s.activeWaits.Load() != 0 {
		t.Error("exchange left active sender, reader or waiter")
	}
}

type replyReadFunc func([]byte) (int, error)

func (f replyReadFunc) Read(b []byte) (int, error) { return f(b) }

func TestReadReplyBoundsAndReaderFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reader func() io.Reader
		want   []byte
		eof    bool
		err    error
	}{
		{"empty-eof", func() io.Reader { return bytes.NewReader(nil) }, []byte{}, true, nil},
		{"exact-limit", func() io.Reader { return bytes.NewReader(bytes.Repeat([]byte("x"), helper.MaxResponseBytes)) }, bytes.Repeat([]byte("x"), helper.MaxResponseBytes), true, nil},
		{"over-limit", func() io.Reader { return bytes.NewReader(bytes.Repeat([]byte("x"), helper.MaxResponseBytes+1)) }, nil, false, ErrUnknown},
		{"stalls", func() io.Reader {
			calls := 0
			return replyReadFunc(func([]byte) (int, error) {
				calls++
				if calls > 100 {
					return 0, executeTestFault
				}
				return 0, nil
			})
		}, nil, false, ErrUnknown},
		{"negative-n", func() io.Reader { return replyReadFunc(func([]byte) (int, error) { return -1, nil }) }, nil, false, ErrUnknown},
		{"excess-n", func() io.Reader { return replyReadFunc(func(b []byte) (int, error) { return len(b) + 1, nil }) }, nil, false, ErrUnknown},
		{"read-error", func() io.Reader { return replyReadFunc(func([]byte) (int, error) { return 0, executeTestFault }) }, nil, false, executeTestFault},
		{"nonempty-eof", func() io.Reader {
			return replyReadFunc(func(b []byte) (int, error) { return copy(b, "reply"), io.EOF })
		}, []byte("reply"), true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readReply(context.Background(), tc.reader())
			if !errors.Is(r.err, tc.err) || r.eof != tc.eof || !bytes.Equal(r.data, tc.want) {
				t.Fatalf("readReply: bytes=%d eof=%v err=%v", len(r.data), r.eof, r.err)
			}
		})
	}
}

func TestReadReplyStallsResetOnProgress(t *testing.T) {
	calls := 0
	r := readReply(context.Background(), replyReadFunc(func(b []byte) (int, error) {
		calls++
		if calls == 100 {
			b[0] = 'a'
			return 1, nil
		}
		if calls == 200 {
			b[0] = 'b'
			return 1, io.EOF
		}
		return 0, nil
	}))
	if r.err != nil || !r.eof || string(r.data) != "ab" || calls != 200 {
		t.Fatal(r, calls)
	}
}

func TestReadReplyCancellationBeforeAndDuringRead(t *testing.T) {
	for _, during := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		if !during {
			cancel()
		}
		r := readReply(ctx, replyReadFunc(func(b []byte) (int, error) {
			calls++
			cancel()
			return copy(b, "must not escape"), io.EOF
		}))
		cancel()
		wantCalls := 0
		if during {
			wantCalls = 1
		}
		if !errors.Is(r.err, context.Canceled) || r.eof || len(r.data) != 0 || calls != wantCalls {
			t.Fatal(r, calls)
		}
	}
}

func TestExchangeNilSessionDoesNotConsumeSource(t *testing.T) {
	x := newExecuteFixture(t)
	for _, startErr := range []error{nil, executeTestFault} {
		r, err := exchangeSession(context.Background(), context.Background(), nil, startErr, x.source, x.approval.Source)
		if !errors.Is(err, ErrUnknown) || r.sender != "not_attempted" || r.halfClose != "not_attempted" || r.reply != "not_attempted" {
			t.Fatal(r, err)
		}
		if startErr != nil && !errors.Is(err, startErr) {
			t.Error("start error lost", err)
		}
		if err := x.source.ValidateExport(x.approval.Source); err != nil {
			t.Fatal("nil session exported source", err)
		}
	}
}
