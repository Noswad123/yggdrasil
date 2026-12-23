//go:build !linux || (!amd64 && !arm64)

package destination

import (
	"context"
	"errors"
	"os"
	"testing"

	"yggdrasil/internal/handoff"
)

func TestPublishedUnsupportedConsumesInspection(t *testing.T) {
	for _, ctx := range []context.Context{nil, context.Background()} {
		file, err := os.Open(".")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		i := &Inspection{file: file}
		w, err := OpenPublished(ctx, i, handoff.Export{}, WorkspaceReceipt{})
		if w != nil || !errors.Is(err, ErrUnsupported) || i.file != nil {
			t.Fatalf("unsupported open retained inspection: %v", err)
		}
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatal("inspection descriptor leaked")
		}
	}
	var w *PublishedWorkspace
	if !errors.Is(w.Verify(context.Background()), ErrUnsupported) {
		t.Fatal("unsupported Verify succeeded")
	}
	if held, err := w.OpenCapture(context.Background()); held != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatal("unsupported capture succeeded")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}
