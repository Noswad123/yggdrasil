//go:build linux && (amd64 || arm64)

package remotecollect

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

type successfulCancelOutput struct {
	bytes.Buffer
	cancel                  context.CancelFunc
	writes                  int
	cancelledAfterFullWrite bool
}

func (w *successfulCancelOutput) Write(b []byte) (int, error) {
	w.writes++
	n, err := w.Buffer.Write(b)
	if w.writes == 7 { // Both three-part headers precede this single payload write.
		w.cancelledAfterFullWrite = n == len(b) && err == nil
		w.cancel()
	}
	return n, err
}

func TestProducerCancellationAfterSuccessfulOutputWriteClosesOwnedViews(t *testing.T) {
	const data = "complete payload before cancellation"
	f := newProducerFixture(t, map[string]string{"a": data}, []string{"a"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &successfulCancelOutput{cancel: cancel}
	deps := testNativeDeps()
	open := deps.open
	heldClosed, publishedClosed := false, false
	deps.open = func(ctx context.Context, i *destination.Inspection, base handoff.Export, receipt destination.WorkspaceReceipt) (publishedView, error) {
		w, err := open(ctx, i, base, receipt)
		if err != nil {
			return nil, err
		}
		return faultPublished{w, "", &heldClosed, &publishedClosed}, nil
	}

	err := produce(ctx, f.r, out, deps)
	if !out.cancelledAfterFullWrite || out.writes != 7 || ctx.Err() != context.Canceled {
		t.Fatalf("successful-write cancellation not exercised: full=%v writes=%d context=%v", out.cancelledAfterFullWrite, out.writes, ctx.Err())
	}
	if !errors.Is(err, ErrIO) || !heldClosed || !publishedClosed {
		t.Fatalf("cancellation cleanup: error=%v held=%v published=%v", err, heldClosed, publishedClosed)
	}
	assertUnverified(t, f, out.Bytes())

	// All expected bytes are independently readable, but no terminal frame exists.
	d, err := Open(context.Background(), bytes.NewReader(out.Bytes()), testExpected(f.r), f.r.Baseline, f.r.CurrentApproval)
	must(t, err)
	var payload bytes.Buffer
	must(t, d.ReadFile(&payload))
	if payload.String() != data {
		t.Fatalf("payload was not fully delivered: %q", payload.String())
	}
	if _, err := d.Finish(); err == nil {
		t.Fatal("cancelled producer output verified")
	}
}

type postByteReadCloser struct {
	io.ReadCloser
	remaining       int
	awaitingEOF     chan struct{}
	eofReadReturned chan struct{}
	closed          chan struct{}
	eofReadStarted  bool
}

func (r *postByteReadCloser) Read(b []byte) (int, error) {
	if r.remaining == 0 && !r.eofReadStarted {
		r.eofReadStarted = true
		close(r.awaitingEOF)
		defer close(r.eofReadReturned)
	}
	n, err := r.ReadCloser.Read(b)
	r.remaining -= n
	return n, err
}

func (r *postByteReadCloser) Close() error {
	err := r.ReadCloser.Close()
	close(r.closed)
	return err
}

func TestStreamReaderCancellationWhileAwaitingPostByteCompletionJoinsWorker(t *testing.T) {
	const data = "all expected bytes"
	ctx, cancel := context.WithCancel(context.Background())
	delivered := make(chan struct{})
	cancellationObserved := make(chan struct{})
	release := make(chan struct{})
	exited := make(chan struct{})
	var releaseOnce sync.Once
	stream := newStreamReader(ctx, func(child context.Context, out io.Writer) error {
		defer close(exited)
		if _, err := io.WriteString(out, data); err != nil {
			return err
		}
		close(delivered)
		// Model StreamFile's cooperative post-byte state/close checks. Byte count
		// alone must not publish EOF while this completion is still outstanding.
		<-child.Done()
		close(cancellationObserved)
		<-release
		return child.Err()
	})
	reader := &postByteReadCloser{ReadCloser: stream, remaining: len(data), awaitingEOF: make(chan struct{}), eofReadReturned: make(chan struct{}), closed: make(chan struct{})}
	manifest := testRequest().Baseline
	manifest.Files = []handoff.File{testFile("a", data)}
	var out bytes.Buffer
	result := make(chan error, 1)
	encoderDone := make(chan struct{})
	closeDone := make(chan struct{})
	closeResult := make(chan error, 1)
	closeStarted := false
	t.Cleanup(func() {
		cancel()
		releaseOnce.Do(func() { close(release) })
		_ = stream.Close()
		if closeStarted {
			<-closeDone
		}
		<-encoderDone
	})
	go func() {
		defer close(encoderDone)
		result <- transfer.EncodeChecked(ctx, &out, manifest, func(handoff.File) (io.ReadCloser, error) {
			return reader, nil
		}, nil)
	}()
	wait := func(ch <-chan struct{}, phase string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", phase)
		}
	}
	wait(delivered, "all expected source bytes")
	wait(reader.awaitingEOF, "encoder EOF read")
	if ctx.Err() != nil {
		t.Fatal("context cancelled before post-byte EOF wait")
	}
	select {
	case err := <-result:
		t.Fatalf("encoder finished before post-byte completion: %v", err)
	default:
	}

	cancel()
	wait(cancellationObserved, "worker observing cancellation")
	// Close must unblock the outstanding EOF read immediately, but must not
	// return or let the encoder return until the post-byte worker actually exits.
	closeStarted = true
	go func() {
		defer close(closeDone)
		closeResult <- stream.Close()
	}()
	wait(reader.eofReadReturned, "Close unblocking the EOF read")
	select {
	case <-closeDone:
		t.Fatal("Close detached unfinished post-byte worker")
	default:
	}
	select {
	case err := <-result:
		t.Fatalf("encoder detached unfinished post-byte worker: %v", err)
	default:
	}
	releaseOnce.Do(func() { close(release) })
	wait(closeDone, "stream reader joining worker")
	if err := <-closeResult; err == nil {
		t.Fatal("Close lost cancelled worker failure")
	}
	wait(encoderDone, "encoder close and worker join")
	if err := <-result; err == nil {
		t.Fatal("cancellation while awaiting EOF succeeded")
	}
	select {
	case <-reader.closed:
	default:
		t.Fatal("encoder did not close its stream reader")
	}
	select {
	case <-exited:
	default:
		t.Fatal("stream reader close left its worker running")
	}
	if len(stream.done) != 0 || stream.Close() == nil {
		t.Fatal("stream reader did not join and retain worker failure")
	}
	if bytes.Contains(out.Bytes(), []byte(transfer.End)) {
		t.Fatal("post-byte cancellation emitted End frame")
	}
	expected := transfer.Expected{OperationID: manifest.OperationID, WorkspaceID: manifest.WorkspaceID, Incarnation: manifest.Incarnation,
		PolicyDigest: manifest.PolicyDigest}
	expected.ManifestDigest, _ = manifest.Digest()
	d, err := transfer.Open(context.Background(), bytes.NewReader(out.Bytes()), expected)
	must(t, err)
	var payload bytes.Buffer
	must(t, d.ReadFile(&payload))
	if payload.String() != data {
		t.Fatalf("expected bytes were not delivered before EOF wait: %q", payload.String())
	}
	if _, err := d.Finish(); err == nil {
		t.Fatal("post-byte cancelled stream verified")
	}
}
