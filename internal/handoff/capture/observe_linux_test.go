//go:build linux

package capture

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

func TestObserveAffectedUnrelatedBytesNeverOpened(t *testing.T) {
	selected, approval := selectedFixture(t, []string{"src/selected"})
	private := filepath.Join(selected.Root.Path, "private")
	observeMust(t, os.WriteFile(private, []byte("unselected bytes"), 0600))
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	observeMust(t, err)
	t.Cleanup(func() { observeMust(t, unix.Close(fd)) })
	_, err = unix.InotifyAddWatch(fd, private, unix.IN_OPEN|unix.IN_ACCESS)
	observeMust(t, err)
	got, err := ObserveAffected(context.Background(), selected, approval)
	observeMust(t, err)
	if len(got) != 1 || got[0].State != handoff.Present {
		t.Fatalf("selected observation: %+v", got)
	}
	var events [4096]byte
	if n, readErr := unix.Read(fd, events[:]); n > 0 || readErr != unix.EAGAIN {
		t.Fatalf("unrelated file open/access: bytes=%d err=%v", n, readErr)
	}
	// Positive control: verify the watch actually detects an ordinary byte read.
	_, err = os.ReadFile(private)
	observeMust(t, err)
	if n, readErr := unix.Read(fd, events[:]); n <= 0 || readErr != nil {
		t.Fatalf("open/access positive control: bytes=%d err=%v", n, readErr)
	}
}

func TestObserveAffectedActualByteBudget(t *testing.T) {
	selected, _ := selectedFixture(t, []string{"file"})
	root, err := observeOpenRoot(context.Background(), selected.Root.Path)
	observeMust(t, err)
	t.Cleanup(func() { observeMust(t, root.file.Close()) })
	// The same rooted reader enforces the observed 2*totalBytes cap, independent
	// of the per-pass declared-size counters used by nativeObserveAffected.
	actual, declared := int64(12), int64(0)
	_, err = root.read(context.Background(), "file", 1, make([]byte, 64), &actual, &declared,
		captureSettings{fileBytes: 6, totalBytes: 6})
	if err != handoff.ErrLimitExceeded {
		t.Fatalf("observed-byte limit: %v", err)
	}
}
