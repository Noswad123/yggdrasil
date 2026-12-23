//go:build linux

package coordinator

import (
	"context"
	"errors"
	"io"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
)

func TestExecuteRenegotiationDriftBeforeFence(t *testing.T) {
	for _, kind := range []string{"identity-before", "identity-after", "command-order", "compatible-limit"} {
		t.Run(kind, func(t *testing.T) {
			x := newExecuteFixture(t)
			before := planSnapshot(t, x.f.root)
			controls := 4
			switch kind {
			case "identity-before":
				x.peer.driftAt = 3
				controls = 2
			case "identity-after":
				x.peer.driftAt = 4
			case "command-order":
				x.peer.caps = func(c map[string]any) {
					commands := c["commands"].([]any)
					commands[0], commands[1] = commands[1], commands[0]
				}
			case "compatible-limit":
				x.peer.caps = func(c map[string]any) { c["max_files"] = 1 }
			}
			r, err := x.run(t, context.Background())
			if !errors.Is(err, ErrStale) || r.Disposition != "refused" || r.Receipt != nil {
				t.Fatal(r, err)
			}
			x.noEffects(t, controls)
			if len(x.events) != 0 || !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
				t.Error("renegotiation drift wrote a fence or changed source")
			}
		})
	}
}

type additionalInput struct {
	io.WriteCloser
	closed atomic.Int32
}

func (w *additionalInput) Close() error {
	w.closed.Add(1)
	return w.WriteCloser.Close()
}

type additionalOutput struct {
	io.ReadCloser
	closed atomic.Int32
}

func (r *additionalOutput) Close() error {
	r.closed.Add(1)
	return r.ReadCloser.Close()
}

type additionalPeer struct {
	*executePeer
	missingInput, missingOutput bool
	expire                      bool
	session                     *additionalSession
}

func (p *additionalPeer) StartReceive(ctx context.Context, grant destination.ReceiveApproval) (Session, error) {
	_, err := p.executePeer.StartReceive(ctx, grant)
	s := &additionalSession{localPipeSession: p.executePeer.session, t: p.t, work: ctx,
		missingInput: p.missingInput, missingOutput: p.missingOutput, expire: p.expire,
		waitDone: make(chan struct{}), abortDone: make(chan struct{})}
	s.input = &additionalInput{WriteCloser: s.localPipeSession.Input()}
	s.output = &additionalOutput{ReadCloser: s.localPipeSession.Output()}
	p.session = s
	return s, err
}

type additionalSession struct {
	*localPipeSession
	t                           *testing.T
	work                        context.Context
	missingInput, missingOutput bool
	expire                      bool
	input                       *additionalInput
	output                      *additionalOutput
	waitDone, abortDone         chan struct{}
	abortCalls                  int
}

func (s *additionalSession) Input() io.WriteCloser {
	if s.missingInput {
		return nil
	}
	return s.input
}

func (s *additionalSession) Output() io.ReadCloser {
	if s.missingOutput {
		return nil
	}
	return s.output
}

func (s *additionalSession) Wait(ctx context.Context) (helper.ProcessExit, error) {
	defer close(s.waitDone)
	return s.localPipeSession.Wait(ctx)
}

func (s *additionalSession) Abort(ctx context.Context) error {
	s.abortCalls++
	defer close(s.abortDone)
	deadline, bounded := ctx.Deadline()
	if ctx.Err() != nil || !bounded || time.Until(deadline) > 10*time.Second {
		s.t.Error("Abort did not receive a live bounded cleanup context", ctx.Err())
	}
	if !s.missingInput && !s.missingOutput && s.work.Err() == nil {
		s.t.Error("fixture did not cancel caller/work before Abort")
	}
	if s.expire {
		// Deliberately cross the cooperative budget, then release every owned
		// pipe and join the peer. No arbitrary hung transport is introduced.
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			s.t.Error("cleanup context did not expire")
		}
	}
	_ = s.localPipeSession.Abort(ctx)
	<-s.waitDone
	return executeTestFault
}

func TestExecuteMissingSessionHandles(t *testing.T) {
	for _, missing := range []string{"input", "output", "both"} {
		t.Run(missing, func(t *testing.T) {
			x := newExecuteFixture(t)
			x.peer.mode = "wait-abort"
			p := &additionalPeer{executePeer: x.peer, missingInput: missing != "output", missingOutput: missing != "input"}
			before := planSnapshot(t, x.f.root)
			r, err := execute(context.Background(), x.plan, x.approval, x.source, p, x.deps)
			if !errors.Is(err, ErrUnknown) || !errors.Is(err, executeTestFault) || r.Disposition != "unknown" || r.Receipt != nil || r.Sender != "not_attempted" {
				t.Fatal(r, err)
			}
			s := p.session
			s.assertJoined(t)
			if !errors.Is(x.source.ValidateExport(x.approval.Source), payload.ErrExportState) {
				t.Error("execute retained source authority after missing handles")
			}
			if s.abortCalls != 1 || s.aborts.Load() != 1 || s.inputAttempted.Load() || s.written.Load() != 0 {
				t.Error("missing handle exported or failed to abort exactly once")
			}
			if !s.missingInput && s.input.closed.Load() != 1 || !s.missingOutput && s.output.closed.Load() != 1 {
				t.Error("available session handles not closed exactly once")
			}
			select {
			case <-s.waitDone:
			default:
				t.Error("Wait not joined")
			}
			if !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
				t.Error("missing handles changed source")
			}
			if final := x.record(t, "result.json"); final.Disposition != "unknown" || final.Receipt != nil {
				t.Error("missing handles persisted receipt", final)
			}
		})
	}
}

func TestExecuteAbortCleanupContextAndCooperativeOverrun(t *testing.T) {
	for _, kind := range []string{"caller-cancel", "work-deadline", "cleanup-expiration"} {
		t.Run(kind, func(t *testing.T) {
			x := newExecuteFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			x.deps.timeout, x.deps.cleanupReserve = 4*time.Second, 2*time.Second
			x.peer.mode = "wait-abort"
			if kind != "work-deadline" {
				x.peer.mode, x.peer.onInput = "cancel-during", cancel
			}
			p := &additionalPeer{executePeer: x.peer, expire: kind == "cleanup-expiration"}
			before := planSnapshot(t, x.f.root)
			r, err := execute(ctx, x.plan, x.approval, x.source, p, x.deps)
			if !errors.Is(err, ErrUnknown) || !errors.Is(err, executeTestFault) || r.Disposition != "unknown" || r.Receipt != nil {
				t.Fatal(r, err)
			}
			cause := context.Canceled
			if kind == "work-deadline" {
				cause = context.DeadlineExceeded
			}
			if !errors.Is(err, cause) || kind == "cleanup-expiration" && !errors.Is(err, context.DeadlineExceeded) {
				t.Error("cancellation/cleanup expiration cause lost", err)
			}
			s := p.session
			s.assertJoined(t)
			if !errors.Is(x.source.ValidateExport(x.approval.Source), payload.ErrExportState) || !reflect.DeepEqual(before, planSnapshot(t, x.f.root)) {
				t.Error("cleanup retained source authority or changed source records")
			}
			if s.abortCalls != 1 || s.aborts.Load() != 1 || !s.inputAttempted.Load() || s.input.closed.Load() != 1 || s.output.closed.Load() != 1 {
				t.Error("cleanup did not own, unblock and close the actual exchange")
			}
			select {
			case <-s.abortDone:
			default:
				t.Error("Abort not joined")
			}
			if kind != "cleanup-expiration" {
				if final := x.record(t, "result.json"); final.Disposition != "unknown" || final.Receipt != nil {
					t.Error("cleanup failure persisted receipt", final)
				}
			}
		})
	}
}
