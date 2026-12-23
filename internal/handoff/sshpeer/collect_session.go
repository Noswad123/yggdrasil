package sshpeer

import (
	"context"
	"errors"
	"io"
	"sync"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
)

type collectSession struct {
	raw     peer.Session
	cancel  context.CancelFunc
	input   collectInput
	output  collectOutput
	mu      sync.Mutex
	idle    *sync.Cond
	active  int
	failure error
}

func newCollectSession(raw peer.Session, cancel context.CancelFunc, limit int64) *collectSession {
	s := &collectSession{raw: raw, cancel: cancel}
	s.idle = sync.NewCond(&s.mu)
	s.input = collectInput{s: s, raw: raw.Input()}
	s.output = collectOutput{s: s, raw: raw.Output(), limit: limit}
	return s
}

func (s *collectSession) Input() io.WriteCloser { return &s.input }
func (s *collectSession) Output() io.ReadCloser { return &s.output }

func (s *collectSession) Wait(ctx context.Context) (helper.ProcessExit, error) {
	if s == nil || s.raw == nil || ctx == nil {
		return helper.ProcessExit{}, ErrRequest
	}
	exit, err := s.raw.Wait(ctx) // Never consumes or discards stdout.
	s.mu.Lock()
	defer s.mu.Unlock()
	// Raw I/O accounting finishes just before its wrappers record errors. Join
	// those final wrapper operations too, rather than racing a clean Wait result.
	for s.active != 0 {
		s.idle.Wait()
	}
	s.cancel()
	return exit, errors.Join(boundedError(err), s.failure)
}

func (s *collectSession) Abort(ctx context.Context) error {
	if s == nil || s.raw == nil || ctx == nil {
		return ErrRequest
	}
	err := s.raw.Abort(ctx)
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.active != 0 {
		s.idle.Wait()
	}
	return errors.Join(boundedError(err), s.failure)
}

func (s *collectSession) beginIO() {
	s.mu.Lock()
	s.active++
	s.mu.Unlock()
}

func (s *collectSession) endIO() {
	s.mu.Lock()
	s.active--
	s.idle.Broadcast()
	s.mu.Unlock()
}

func (s *collectSession) fail(err error) error {
	cause := errors.Join(ErrProcess, boundedError(err))
	s.mu.Lock()
	if s.failure == nil {
		s.failure = cause
	}
	s.mu.Unlock()
	// Raw I/O has returned before this join, so the launcher's active worker
	// accounting can finish. Abort interrupts concurrent reads/writes as well.
	stopErr := abort(s.raw)
	s.cancel()
	return errors.Join(cause, stopErr)
}

type collectInput struct {
	s   *collectSession
	raw io.WriteCloser
}

func (in *collectInput) Write(b []byte) (int, error) {
	in.s.beginIO()
	defer in.s.endIO()
	n, err := in.raw.Write(b)
	if err != nil || n != len(b) {
		return n, in.s.fail(err)
	}
	return n, nil
}

func (in *collectInput) Close() error {
	in.s.beginIO()
	defer in.s.endIO()
	if err := in.raw.Close(); err != nil {
		return in.s.fail(err)
	}
	return nil
}

type collectOutput struct {
	s       *collectSession
	raw     io.ReadCloser
	readMu  sync.Mutex
	limit   int64
	total   int64
	failure error
}

func (out *collectOutput) Read(b []byte) (int, error) {
	out.s.beginIO()
	defer out.s.endIO()
	out.readMu.Lock()
	defer out.readMu.Unlock()
	if out.failure != nil {
		return 0, out.failure
	}
	if len(b) == 0 {
		return 0, nil
	}
	remaining := out.limit - out.total
	n, err := out.raw.Read(b[:min(int64(len(b)), remaining+1)])
	out.total += int64(n)
	if out.total > out.limit || (err != nil && err != io.EOF) || (n == 0 && err == nil) {
		out.failure = out.s.fail(err)
		// Do not expose the probe byte, and never turn overflow into EOF.
		return min(n, int(remaining)), out.failure
	}
	return n, err
}

func (out *collectOutput) Close() error {
	out.s.beginIO()
	defer out.s.endIO()
	if err := out.raw.Close(); err != nil {
		return out.s.fail(err)
	}
	return nil
}
