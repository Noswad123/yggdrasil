package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

func TestEncodeCheckedFinalBoundary(t *testing.T) {
	for _, mode := range []string{"success", "failed", "cancel-returned", "cancel-nil", "empty"} {
		t.Run(mode, func(t *testing.T) {
			bodies := []string{"alpha", "", "omega"}
			m := fixture([]string{"a.py", "b.ts", "c.py"}, bodies)
			if mode == "empty" {
				m, bodies = fixture(nil, nil), nil
			}
			golden := wire(marshal(t, m), bodies...)
			prefix := golden[:len(golden)-len(wireEnd)]
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var out bytes.Buffer
			var sources []*source
			calls := 0
			failure := errors.New("aggregate validation failed")
			err := transfer.EncodeChecked(ctx, &out, m, func(f handoff.File) (io.ReadCloser, error) {
				i := len(sources)
				if i >= len(m.Files) || f != m.Files[i] {
					t.Fatal("unexpected source order")
				}
				s := &source{Reader: strings.NewReader(bodies[i])}
				sources = append(sources, s)
				return s, nil
			}, func() error {
				calls++
				if len(sources) != len(m.Files) || !bytes.Equal(out.Bytes(), prefix) {
					t.Fatal("final check ran before all payloads or after End")
				}
				for _, s := range sources {
					if s.closes != 1 {
						t.Fatal("final check ran before every source closed exactly once")
					}
				}
				switch mode {
				case "failed":
					return failure
				case "cancel-returned":
					cancel()
					return ctx.Err()
				case "cancel-nil":
					cancel()
				}
				return nil
			})
			want := error(nil)
			if mode == "failed" {
				want = failure
			} else if strings.HasPrefix(mode, "cancel") {
				want = context.Canceled
			}
			if !errors.Is(err, want) || calls != 1 {
				t.Fatalf("final check: err=%v calls=%d; want %v once", err, calls, want)
			}
			if want != nil {
				if !bytes.Equal(out.Bytes(), prefix) {
					t.Fatal("failed/canceled final check emitted terminal bytes")
				}
			} else {
				if !bytes.Equal(out.Bytes(), golden) {
					t.Fatal("checked encoding changed golden framing")
				}
				var ordinary bytes.Buffer
				next := 0
				if err := transfer.Encode(context.Background(), &ordinary, m, func(handoff.File) (io.ReadCloser, error) {
					s := io.NopCloser(strings.NewReader(bodies[next]))
					next++
					return s, nil
				}); err != nil || !bytes.Equal(ordinary.Bytes(), golden) {
					t.Fatalf("ordinary Encode golden changed: %v", err)
				}
			}
		})
	}
}

func TestEncodeCheckedFooterOutputFailureDoesNotRepeatCheck(t *testing.T) {
	for _, mode := range []string{"short", "error", "partial-error"} {
		t.Run(mode, func(t *testing.T) {
			m := fixture([]string{"a.ts"}, []string{"bytes"})
			golden := wire(marshal(t, m), "bytes")
			var retained bytes.Buffer
			checks, footers := 0, 0
			s := &source{Reader: strings.NewReader("bytes")}
			err := transfer.EncodeChecked(context.Background(), writerFunc(func(p []byte) (int, error) {
				if string(p) != wireEnd {
					return retained.Write(p)
				}
				footers++
				if checks != 1 || s.closes != 1 {
					t.Fatal("footer preceded final check/source close")
				}
				n := len(p) - 1
				var err error
				if mode != "short" {
					err = io.ErrClosedPipe
					if mode == "error" {
						n = 0
					} else {
						n = len(p) / 2
					}
				}
				_, _ = retained.Write(p[:n])
				return n, err
			}), m, func(handoff.File) (io.ReadCloser, error) { return s, nil }, func() error { checks++; return nil })
			if !errors.Is(err, transfer.ErrIO) || checks != 1 || footers != 1 || s.closes != 1 {
				t.Fatalf("footer failure lost or retried: %v checks=%d footers=%d closes=%d", err, checks, footers, s.closes)
			}
			if retained.Len() >= len(golden) || !bytes.Equal(retained.Bytes(), golden[:retained.Len()]) {
				t.Fatal("partial output was discarded, replaced, or completed")
			}
		})
	}
}

func TestEncodeCheckedSourceFailureSkipsFinalCheck(t *testing.T) {
	for _, mode := range []string{"read", "close", "open"} {
		t.Run(mode, func(t *testing.T) {
			m := fixture([]string{"a.py"}, []string{"bytes"})
			s := &source{Reader: strings.NewReader("bytes")}
			if mode == "read" {
				s.Reader = strings.NewReader("bad")
			}
			if mode == "close" {
				s.closeErr = io.ErrClosedPipe
			}
			var out bytes.Buffer
			checks := 0
			err := transfer.EncodeChecked(context.Background(), &out, m, func(handoff.File) (io.ReadCloser, error) {
				if mode == "open" {
					return s, io.ErrClosedPipe
				}
				return s, nil
			}, func() error { checks++; return nil })
			if err == nil || checks != 0 || s.closes != 1 || bytes.HasSuffix(out.Bytes(), []byte(wireEnd)) {
				t.Fatalf("source failure reached final boundary: %v checks=%d closes=%d", err, checks, s.closes)
			}
		})
	}
}
