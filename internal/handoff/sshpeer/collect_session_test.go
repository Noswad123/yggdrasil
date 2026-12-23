package sshpeer

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/helper"
)

type collectBrokenIO struct {
	readErr, writeErr, closeErr error
	short, zeroRead             bool
}

func (b *collectBrokenIO) Read(p []byte) (int, error) {
	if b.zeroRead {
		return 0, nil
	}
	if b.readErr != nil {
		copy(p, "partial")
		return min(len(p), len("partial")), b.readErr
	}
	return 0, io.EOF
}

func (b *collectBrokenIO) Write(p []byte) (int, error) {
	if b.writeErr != nil {
		return 0, b.writeErr
	}
	if b.short {
		return len(p) - 1, nil
	}
	return len(p), nil
}

func (b *collectBrokenIO) Close() error { return b.closeErr }

type collectRawStub struct {
	in, out io.ReadWriteCloser
	aborted bool
	waited  bool
}

func (s *collectRawStub) Input() io.WriteCloser { return s.in }
func (s *collectRawStub) Output() io.ReadCloser { return s.out }
func (s *collectRawStub) Wait(context.Context) (helper.ProcessExit, error) {
	s.waited = true
	return helper.ProcessExit{Known: true}, nil
}
func (s *collectRawStub) Abort(context.Context) error { s.aborted = true; return nil }

func TestCollectStreamIOFailuresAreNotEOFOrCleanWait(t *testing.T) {
	secret := errors.New("raw /private/config diagnostic must not escape")
	for _, mode := range []string{"read", "zero-read", "write", "short-write", "input-close", "output-close"} {
		t.Run(mode, func(t *testing.T) {
			in, out := &collectBrokenIO{}, &collectBrokenIO{}
			switch mode {
			case "read":
				out.readErr = secret
			case "zero-read":
				out.zeroRead = true
			case "write":
				in.writeErr = secret
			case "short-write":
				in.short = true
			case "input-close":
				in.closeErr = secret
			case "output-close":
				out.closeErr = secret
			}
			raw := &collectRawStub{in: in, out: out}
			s := newCollectSession(raw, func() {}, 16)
			var err error
			switch mode {
			case "read", "zero-read":
				_, err = io.ReadAll(s.Output())
			case "write", "short-write":
				_, err = s.Input().Write([]byte("input"))
			case "input-close":
				err = s.Input().Close()
			case "output-close":
				err = s.Output().Close()
			}
			if !errors.Is(err, ErrProcess) || errors.Is(err, io.EOF) || strings.Contains(err.Error(), "/private/") || !raw.aborted {
				t.Fatalf("failure not bounded/aborted: %v", err)
			}
			if _, err := s.Wait(context.Background()); !errors.Is(err, ErrProcess) || !raw.waited {
				t.Fatalf("I/O failure lost by Wait: %v", err)
			}
		})
	}
}

func TestCollectSessionNilContextHasNoEffects(t *testing.T) {
	raw := &collectRawStub{in: &collectBrokenIO{}, out: &collectBrokenIO{}}
	canceled := false
	s := newCollectSession(raw, func() { canceled = true }, 16)
	if _, err := s.Wait(nil); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	if err := s.Abort(nil); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	if raw.aborted || raw.waited || canceled {
		t.Fatal("nil context affected session ownership")
	}
	for _, s := range []*collectSession{nil, {}} {
		if _, err := s.Wait(context.Background()); !errors.Is(err, ErrRequest) {
			t.Fatal("zero session Wait accepted")
		}
		if err := s.Abort(context.Background()); !errors.Is(err, ErrRequest) {
			t.Fatal("zero session Abort accepted")
		}
	}
}
