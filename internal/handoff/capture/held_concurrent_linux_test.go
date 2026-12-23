//go:build linux && (amd64 || arm64)

package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type heldBlockingWriter struct {
	bytes.Buffer
	entered chan struct{}
	release chan struct{}
}

func (w *heldBlockingWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.Buffer.Write(p)
}

func TestHeldRootConcurrentMethodsAndCloseAreSerialized(t *testing.T) {
	selected, approval, source := heldFixture(t, []string{"src/file"})
	expected := heldWrite(t, selected.Root.Path, "src/file", "one small write", 0600)
	h := heldOpen(t, source, selected.Root)
	w := &heldBlockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	unblock := func() { release.Do(func() { close(w.release) }) }
	var workers sync.WaitGroup
	// Unblock and join children before fixture/descriptor cleanup, even on failure.
	t.Cleanup(func() {
		unblock()
		workers.Wait()
	})
	streamDone := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		streamDone <- h.StreamFile(context.Background(), selected, approval, expected, w)
	}()
	select {
	case <-w.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("stream did not reach owned writer")
	}
	closeStarted, closeDone := make(chan struct{}), make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		close(closeStarted)
		closeDone <- h.Close()
	}()
	<-closeStarted
	select {
	case err := <-closeDone:
		t.Fatalf("Close completed during active writer: %v", err)
	default:
	}
	// These immutable inputs are shared intentionally. No fixture mutates source
	// or the private root while public methods contend with Close.
	results := make(chan error, 16)
	for i := 0; i < cap(results); i++ {
		workers.Add(1)
		go func(kind int) {
			defer workers.Done()
			var err error
			switch kind % 4 {
			case 0:
				_, err = h.ObserveAffected(context.Background(), selected, approval)
			case 1:
				err = h.StreamFile(context.Background(), selected, approval, expected, io.Discard)
			case 2:
				if h.Ref() != selected.Root {
					err = errors.New("concurrent Ref changed")
				}
			case 3:
				err = h.Close()
			}
			results <- err
		}(i)
	}
	unblock()
	select {
	case err := <-streamDone:
		heldMust(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("stream did not finish after writer release")
	}
	select {
	case err := <-closeDone:
		heldMust(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not finish after stream")
	}
	for i := 0; i < cap(results); i++ {
		select {
		case err := <-results:
			if err != nil && !errors.Is(err, ErrState) {
				t.Fatalf("concurrent method result: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent method did not finish")
		}
	}
	workers.Wait()
	if w.String() != "one small write" {
		t.Fatalf("serialized stream output: %q", w.String())
	}
	heldWantError(t, h.StreamFile(context.Background(), selected, approval, expected, io.Discard), ErrState)
	_, err := source.Stat()
	heldMust(t, err)
}
