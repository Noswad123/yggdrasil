package sshpeer

import (
	"context"
	"errors"
	"io"
	"sync"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
)

type session struct {
	raw     peer.Session
	cancel  context.CancelFunc
	input   *sessionInput
	output  *replyOutput
	mu      sync.Mutex
	failure error
}

func (s *session) Input() io.WriteCloser { return s.input }
func (s *session) Output() io.ReadCloser { return s.output }

func (s *session) Wait(ctx context.Context) (helper.ProcessExit, error) {
	exit, err := s.raw.Wait(ctx) // Never drains or discards unread stdout.
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	return exit, errors.Join(boundedError(err), s.failure)
}

// Abort joins the owned local process group. It cannot prove remote death or
// rollback; loss of the SSH channel leaves remote publication potentially unknown.
func (s *session) Abort(ctx context.Context) error {
	err := s.raw.Abort(ctx)
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil {
		err = errors.Join(err, ErrRequest)
	}
	return errors.Join(boundedError(err), s.failure)
}

type sessionInput struct{ raw io.WriteCloser }

func (in *sessionInput) Write(b []byte) (int, error) {
	n, err := in.raw.Write(b)
	return n, boundedError(err)
}

// Close half-closes stdin only; the receiver can still finish and return a reply.
func (in *sessionInput) Close() error { return boundedError(in.raw.Close()) }

type replyOutput struct {
	s       *session
	raw     io.ReadCloser
	readMu  sync.Mutex
	total   int
	failure error
}

func (out *replyOutput) Read(b []byte) (int, error) {
	out.readMu.Lock()
	defer out.readMu.Unlock()
	if out.failure != nil {
		return 0, out.failure
	}
	if len(b) == 0 {
		return 0, nil
	}
	remaining := helper.MaxResponseBytes - out.total
	n, err := out.raw.Read(b[:min(len(b), remaining+1)])
	out.total += n
	if out.total > helper.MaxResponseBytes || (err != nil && err != io.EOF) || (n == 0 && err == nil) {
		out.s.mu.Lock()
		out.s.failure = ErrProcess
		out.s.mu.Unlock()
		out.failure = errors.Join(ErrProcess, abort(out.s.raw))
		out.s.cancel()
		// The probe byte is never exposed, and overflow is never artificial EOF.
		return min(n, remaining), out.failure
	}
	return n, err
}

func (out *replyOutput) Close() error { return boundedError(out.raw.Close()) }
