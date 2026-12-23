//go:build linux && (amd64 || arm64)

package localpeer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestInspectPinnedBadContextBeforeArtifactIO(t *testing.T) {
	c := artifactTestConfig(t)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, path := range []string{c.HelperPath, c.WorkDir} {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
			t.Fatal(err)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		ctx  context.Context
		want error
	}{{nil, ErrRequest}, {canceled, context.Canceled}, {expired, context.DeadlineExceeded}} {
		if err := InspectPinned(tc.ctx, c); !errors.Is(err, tc.want) {
			t.Fatalf("inspect: %v, want %v", err, tc.want)
		}
		var events [4096]byte
		if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
			t.Fatalf("bad context touched artifacts: bytes=%d err=%v", n, err)
		}
	}
}

func TestInspectPinnedLeaseAndNoChild(t *testing.T) {
	c := processTestConfig(t, "exit7")
	for range 2 {
		if err := InspectPinned(processTestContext(t), c); err != nil {
			t.Fatal(err)
		}
		v := artifactTestVerify(t, c)
		if err := InspectPinned(processTestContext(t), c); !errors.Is(err, ErrBusy) {
			t.Fatalf("held lease: %v", err)
		}
		if err := v.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(c.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspection launched fixture: %v", err)
	}
	// Inspection accepts verifier-valid images without attempting exec.
	if err := InspectPinned(processTestContext(t), artifactTestConfig(t)); err != nil {
		t.Fatal(err)
	}
}
