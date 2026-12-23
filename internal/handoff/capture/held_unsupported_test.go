//go:build !linux || (!amd64 && !arm64)

package capture

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"yggdrasil/internal/handoff"
)

func TestHeldRootUnsupportedHasNoEffects(t *testing.T) {
	// No InspectRoot or platform qualification is required, including on Darwin.
	path := filepath.Join(t.TempDir(), "borrowed-file")
	if err := os.WriteFile(path, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, request := range []struct {
		ctx    context.Context
		source *os.File
	}{
		{context.Background(), source}, {nil, nil}, {ctx, source},
	} {
		h, err := OpenHeldRoot(request.ctx, request.source, RootRef{})
		if h != nil || !errors.Is(err, ErrUnsupported) {
			t.Fatalf("unsupported open: root=%v err=%v", h, err)
		}
	}
	for _, h := range []*HeldRoot{nil, {}} {
		if h.Ref() != (RootRef{}) {
			t.Fatal("unsupported Ref returned authority")
		}
		for _, ctx := range []context.Context{nil, context.Background(), ctx} {
			got, err := h.ObserveAffected(ctx, Selection{}, Approval{})
			if got != nil || !errors.Is(err, ErrUnsupported) {
				t.Fatalf("unsupported observation: %+v %v", got, err)
			}
			var out bytes.Buffer
			if err := h.StreamFile(ctx, Selection{}, Approval{}, handoff.File{}, &out); !errors.Is(err, ErrUnsupported) || out.Len() != 0 {
				t.Fatalf("unsupported stream: bytes=%d err=%v", out.Len(), err)
			}
		}
		for i := 0; i < 2; i++ {
			if err := h.Close(); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("unsupported close: %v", err)
			}
		}
	}
	if _, err := source.Stat(); err != nil {
		t.Fatalf("unsupported open consumed borrowed file: %v", err)
	}
	var data [9]byte
	if n, err := source.Read(data[:]); err != nil || n != len(data) || string(data[:]) != "untouched" {
		t.Fatalf("unsupported calls read or changed source: bytes=%d data=%q err=%v", n, data, err)
	}
}
