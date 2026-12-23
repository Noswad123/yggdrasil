package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sync"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/remotecollect"
)

// Session endpoints are borrowed from their owner. Abort must interrupt owned
// pollable handles and join the producer; arbitrary kernel I/O is not forcibly
// interruptible. Never close a copied numeric descriptor to interrupt a read.
func abortRemoteSession(ctx context.Context, raw peer.Session) error {
	if raw == nil {
		return nil
	}
	// Cleanup must still run when the caller's context is canceled.
	err := raw.Abort(context.Background())
	if err != nil {
		return ErrRecovery
	}
	return nil
}

// openRemoteCapture owns raw even on failure. Completion is deliberately inside
// Close so Retain cannot publish ready.json before the producer is known good.
func openRemoteCapture(ctx context.Context, raw peer.Session, intent remotecollect.Intent, expected remotecollect.Expected, base handoff.Export, approval handoff.Approval) (remotecollect.Header, io.ReadCloser, error) {
	fail := func(err error) (remotecollect.Header, io.ReadCloser, error) {
		return remotecollect.Header{}, nil, errors.Join(ErrRecovery, remoteStreamError(err), abortRemoteSession(ctx, raw))
	}
	if ctx == nil || raw == nil {
		return fail(ErrRequest)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	// Validate and correlate all caller metadata before starting the one writer.
	id, err := intent.Digest()
	if err != nil {
		return fail(ErrRequest)
	}
	request, err := intent.Authorize(id, true, true)
	if err != nil {
		return fail(ErrRequest)
	}
	bd, err := base.Digest()
	rd, receiptErr := destination.WorkspaceReceiptDigest(base, intent.Receipt)
	if err != nil || receiptErr != nil || !reflect.DeepEqual(base, request.Baseline) || !reflect.DeepEqual(approval, request.CurrentApproval) || expected != (remotecollect.Expected{
		OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: intent.CaptureID,
		BaselineDigest: bd, WorkspaceReceiptDigest: rd, CurrentPolicyDigest: approval.Digest,
	}) {
		return fail(ErrRequest)
	}
	data, err := json.Marshal(intent)
	if err != nil || len(data) > remotecollect.MaxIntentBytes {
		return fail(ErrBounds)
	}
	in, out := raw.Input(), raw.Output()
	if in == nil || out == nil {
		return fail(ErrRequest)
	}
	s := &remoteCaptureInput{ctx: ctx, raw: raw, output: out, upload: make(chan struct{}), watchDone: make(chan struct{})}
	s.source = &remoteCaptureSource{owner: s, raw: out}
	stopWatch := make(chan struct{})
	s.stopWatch = stopWatch
	go func() {
		defer close(s.watchDone)
		select {
		case <-ctx.Done():
			s.record(ctx.Err())
			_ = abortRemoteSession(ctx, raw)
		case <-stopWatch:
		}
	}()
	go func() {
		defer close(s.upload)
		_, writeErr := io.Copy(in, bytes.NewReader(data))
		closeErr := in.Close()
		if writeErr != nil || closeErr != nil {
			s.record(ErrRecovery)
			_ = abortRemoteSession(ctx, raw)
		}
	}()
	h, stream, err := remotecollect.OpenTransfer(ctx, s.source, expected, base, approval)
	if err != nil {
		s.record(err)
		_ = s.Close()
		return remotecollect.Header{}, nil, errors.Join(ErrRecovery, remoteStreamError(err))
	}
	s.reader = stream
	return h, s, nil
}

// Keep diagnostics generic and bounded: session errors can contain server paths.
func remoteStreamError(err error) error {
	if err == nil {
		return nil
	}
	for _, known := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return errors.Join(ErrRecovery, known)
		}
	}
	return ErrRecovery
}

type remoteCaptureInput struct {
	ctx       context.Context
	raw       peer.Session
	output    io.ReadCloser
	source    *remoteCaptureSource
	reader    io.Reader
	upload    chan struct{}
	stopWatch chan struct{}
	watchDone chan struct{}
	mu        sync.Mutex
	failure   error
	actualEOF bool
	closing   bool
	closeOnce sync.Once
	closeErr  error
}

func (s *remoteCaptureInput) record(err error) {
	s.mu.Lock()
	if s.failure == nil {
		s.failure = remoteStreamError(err)
	}
	s.mu.Unlock()
}

func (s *remoteCaptureInput) Read(p []byte) (int, error) {
	s.mu.Lock()
	closed, failure := s.closing, s.failure
	s.mu.Unlock()
	if closed || failure != nil {
		_ = s.Close()
		return 0, ErrRecovery
	}
	n, err := s.reader.Read(p)
	if err != nil && err != io.EOF {
		s.record(err)
		_ = s.Close()
		return n, remoteStreamError(err)
	}
	return n, err
}

func (s *remoteCaptureInput) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closing = true
		complete := s.actualEOF && s.failure == nil
		s.mu.Unlock()
		contextErr := s.ctx.Err()
		if !complete || contextErr != nil {
			if contextErr != nil {
				s.record(contextErr)
			} else {
				s.record(ErrRecovery)
			}
			_ = abortRemoteSession(s.ctx, s.raw)
		}
		// Do not Wait before draining stdout. The upload may finish after EOF;
		// cancellation's watcher aborts both blocked endpoints before this join.
		<-s.upload
		s.mu.Lock()
		failed := s.failure != nil
		s.mu.Unlock()
		if !failed {
			if err := s.output.Close(); err != nil {
				s.record(err)
				_ = abortRemoteSession(s.ctx, s.raw)
			} else {
				exit, err := s.raw.Wait(s.ctx)
				if err != nil || !exit.Known || exit.Code != 0 {
					s.record(ErrRecovery)
					_ = abortRemoteSession(s.ctx, s.raw)
				}
			}
		}
		// Disable and join the watcher before any successful cleanup can cancel
		// an owner context. A concurrent caller cancellation still fails closed.
		close(s.stopWatch)
		<-s.watchDone
		if err := s.ctx.Err(); err != nil {
			s.record(err)
			_ = abortRemoteSession(s.ctx, s.raw)
		}
		s.mu.Lock()
		s.closeErr = s.failure
		s.mu.Unlock()
	})
	return s.closeErr
}

// Counts physical stdout only, never the metadata replay. Exceeding the budget
// is an error, not a synthetic EOF that could acknowledge a truncated producer.
type remoteCaptureSource struct {
	owner *remoteCaptureInput
	raw   io.Reader
	total int64
}

func (r *remoteCaptureSource) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	const limit = handoff.MaxTotalBytes + remotecollect.MaxHeaderBytes + handoff.MaxManifestBytes + 4096
	remaining := int64(limit) - r.total
	if remaining < 0 {
		return 0, ErrRecovery
	}
	n, err := r.raw.Read(p[:min(int64(len(p)), remaining+1)])
	if n < 0 || n > len(p) {
		r.owner.record(ErrRecovery)
		return 0, ErrRecovery
	}
	r.total += int64(n)
	if r.total > int64(limit) || (err != nil && err != io.EOF) || n == 0 && err == nil {
		r.owner.record(ErrRecovery)
		return 0, ErrRecovery
	}
	if err == io.EOF {
		r.owner.mu.Lock()
		r.owner.actualEOF = true
		r.owner.mu.Unlock()
	}
	return n, err
}
