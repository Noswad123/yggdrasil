//go:build linux

package capture_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

func streamMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func streamFixture(t *testing.T, data []byte, mode os.FileMode) (capture.Selection, capture.Approval, handoff.File) {
	t.Helper()
	// Canonicalize the owned fixture base only, before constructing test paths.
	base, err := filepath.EvalSymlinks(t.TempDir())
	streamMust(t, err)
	streamMust(t, os.Chmod(base, 0700))
	root := filepath.Join(base, "source")
	streamMust(t, os.MkdirAll(filepath.Join(root, "src"), 0700))
	full := filepath.Join(root, "src", "main.py")
	streamMust(t, os.WriteFile(full, data, 0600))
	streamMust(t, os.Chmod(full, mode))
	ref, err := capture.InspectRoot(root)
	streamMust(t, err)
	selected := capture.Selection{Root: ref, Paths: []string{"src/main.py"}, Excluded: []string{"private"}}
	approval := capture.Approval{Approved: true, Root: ref, PolicyDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Paths: []string{"src/main.py"}, Excluded: []string{"private"}}
	sum := sha256.Sum256(data)
	intent := handoff.Regular
	if mode&0111 != 0 {
		intent = handoff.Executable
	}
	return selected, approval, handoff.File{Path: "src/main.py", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Mode: intent}
}

func TestStreamFileApprovedExactBytesAndMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		mode os.FileMode
	}{
		{"python", "def greet():\n    return 'fixture only'\n", 0600},
		{"typescript", "export const value: string = 'fixture only';\n", 0600},
		{"empty", "", 0600},
		{"executable-intent", "print('fixture only')\n", 0700},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.text)
			original := append([]byte{}, data...)
			selected, approval, expected := streamFixture(t, data, tc.mode)
			savedSelection := capture.Selection{Root: selected.Root, Paths: append([]string{}, selected.Paths...), Excluded: append([]string{}, selected.Excluded...)}
			savedApproval := approval
			savedApproval.Paths = append([]string{}, approval.Paths...)
			savedApproval.Excluded = append([]string{}, approval.Excluded...)
			savedExpected := expected
			path := filepath.Join(selected.Root.Path, filepath.FromSlash(expected.Path))
			before, err := os.Lstat(path)
			streamMust(t, err)
			var sink bytes.Buffer
			streamMust(t, capture.StreamFile(context.Background(), selected, approval, expected, &sink))
			if !bytes.Equal(sink.Bytes(), data) || !bytes.Equal(data, original) {
				t.Fatal("stream differs from fixture or mutated caller bytes")
			}
			result, err := capture.Capture(context.Background(), selected, approval)
			streamMust(t, err)
			if len(result.Files) != 1 || result.Files[0] != expected {
				t.Fatalf("Capture/StreamFile metadata disagree: %+v, %+v", result, expected)
			}
			if !reflect.DeepEqual(selected, savedSelection) || !reflect.DeepEqual(approval, savedApproval) || expected != savedExpected {
				t.Fatal("stream mutated caller-owned metadata")
			}
			after, err := os.Lstat(path)
			streamMust(t, err)
			contents, err := os.ReadFile(path)
			streamMust(t, err)
			if !bytes.Equal(contents, data) || !os.SameFile(before, after) || before.Mode() != after.Mode() || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("stream mutated source")
			}
		})
	}
}

func TestStreamFileRejectsInvalidAuthorityAndExpected(t *testing.T) {
	for _, kind := range []string{"revoked", "stale-approval", "not-selected", "nil-context", "canceled", "nil-sink", "unsupported-mode", "invalid-digest", "oversized", "digest-mismatch", "size-mismatch", "mode-mismatch"} {
		t.Run(kind, func(t *testing.T) {
			data := []byte("fixture = True\n")
			selected, approval, expected := streamFixture(t, data, 0600)
			ctx := context.Background()
			var sink bytes.Buffer
			var writer io.Writer = &sink
			want := handoff.ErrPolicyRefused
			beforeWrite := true
			switch kind {
			case "revoked":
				approval.Approved = false
			case "stale-approval":
				approval.Root.Identity = "0:0"
			case "not-selected":
				expected.Path = "src/other.py"
			case "nil-context":
				ctx, want = nil, capture.ErrSelection
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "nil-sink":
				writer, want = nil, capture.ErrSelection
			case "unsupported-mode":
				expected.Mode, want = "symlink", handoff.ErrInvalidManifest
			case "invalid-digest":
				expected.SHA256, want = "not-a-digest", handoff.ErrInvalidManifest
			case "oversized":
				expected.Size, want = handoff.MaxFileBytes+1, handoff.ErrLimitExceeded
			case "digest-mismatch":
				sum := sha256.Sum256([]byte("different fixture"))
				expected.SHA256 = hex.EncodeToString(sum[:])
				want, beforeWrite = capture.ErrChanged, false
			case "size-mismatch":
				expected.Size++
				want, beforeWrite = capture.ErrChanged, false
			case "mode-mismatch":
				expected.Mode = handoff.Executable
				want, beforeWrite = capture.ErrChanged, false
			}
			if err := capture.StreamFile(ctx, selected, approval, expected, writer); !errors.Is(err, want) {
				t.Fatalf("StreamFile = %v; want %v", err, want)
			}
			if beforeWrite && sink.Len() != 0 {
				t.Fatal("invalid request wrote sink bytes")
			}
			// Late comparison failures can leave bytes, but must never return success.
			if !beforeWrite && !bytes.HasPrefix(data, sink.Bytes()) {
				t.Fatal("failed stream emitted non-source bytes")
			}
			contents, err := os.ReadFile(filepath.Join(selected.Root.Path, "src", "main.py"))
			streamMust(t, err)
			if !bytes.Equal(contents, data) {
				t.Fatal("rejected stream changed source")
			}
		})
	}
}

type streamFailWriter struct {
	bytes.Buffer
	err   error
	calls int
}

func (w *streamFailWriter) Write(p []byte) (int, error) {
	w.calls++
	n := len(p) / 2
	_, _ = w.Buffer.Write(p[:n])
	return n, w.err
}

func TestStreamFileSinkFailureAllowsOnlyUnpublishedPartialBytes(t *testing.T) {
	for _, kind := range []string{"short-write", "error-write"} {
		t.Run(kind, func(t *testing.T) {
			data := []byte("fixture = 'owned unpublished staging only'\n")
			original := append([]byte{}, data...)
			selected, approval, expected := streamFixture(t, data, 0600)
			sink := &streamFailWriter{}
			if kind == "error-write" {
				sink.err = errors.New("fixture sink failure")
			}
			err := capture.StreamFile(context.Background(), selected, approval, expected, sink)
			if !errors.Is(err, capture.ErrIO) || sink.calls != 1 {
				t.Fatalf("failed sink = %v, calls=%d", err, sink.calls)
			}
			// The API permits partial bytes; an error is not a publish receipt.
			if sink.Len() == 0 || sink.Len() >= len(data) || !bytes.HasPrefix(data, sink.Bytes()) || !bytes.Equal(data, original) {
				t.Fatal("unexpected partial bytes or caller byte mutation")
			}
			contents, err := os.ReadFile(filepath.Join(selected.Root.Path, "src", "main.py"))
			streamMust(t, err)
			if !bytes.Equal(contents, original) {
				t.Fatal("sink failure changed source")
			}
		})
	}
}

func TestStreamFileStaticUnsafeSourcesWriteNothing(t *testing.T) {
	for _, kind := range []string{"leaf-symlink", "directory-symlink", "root-symlink", "hardlink", "fifo", "directory", "file-permissions", "directory-permissions", "root-permissions", "replaced-root"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval, expected := streamFixture(t, []byte("fixture = True\n"), 0600)
			full := filepath.Join(selected.Root.Path, "src", "main.py")
			want := capture.ErrUnsafe
			switch kind {
			case "leaf-symlink":
				streamMust(t, os.Rename(full, full+".original"))
				streamMust(t, os.Symlink(full+".original", full))
			case "directory-symlink":
				dir := filepath.Dir(full)
				streamMust(t, os.Rename(dir, dir+"-original"))
				streamMust(t, os.Symlink(dir+"-original", dir))
			case "root-symlink":
				streamMust(t, os.Rename(selected.Root.Path, selected.Root.Path+"-original"))
				streamMust(t, os.Symlink(selected.Root.Path+"-original", selected.Root.Path))
			case "hardlink":
				streamMust(t, os.Link(full, full+".alias"))
			case "fifo", "directory":
				streamMust(t, os.Remove(full))
				if kind == "fifo" {
					streamMust(t, syscall.Mkfifo(full, 0600))
				} else {
					streamMust(t, os.Mkdir(full, 0700))
				}
			case "file-permissions":
				streamMust(t, os.Chmod(full, 0620))
			case "directory-permissions":
				streamMust(t, os.Chmod(filepath.Dir(full), 0720))
			case "root-permissions":
				streamMust(t, os.Chmod(selected.Root.Path, 0720))
			case "replaced-root":
				streamMust(t, os.Rename(selected.Root.Path, selected.Root.Path+"-original"))
				streamMust(t, os.MkdirAll(filepath.Join(selected.Root.Path, "src"), 0700))
				streamMust(t, os.WriteFile(full, []byte("replacement"), 0600))
				want = capture.ErrChanged
			}
			var sink bytes.Buffer
			if err := capture.StreamFile(context.Background(), selected, approval, expected, &sink); !errors.Is(err, want) {
				t.Fatalf("unsafe source = %v; want %v", err, want)
			}
			if sink.Len() != 0 {
				t.Fatal("static unsafe source wrote sink bytes")
			}
		})
	}
}

func TestStreamFileFailureClosesDescriptors(t *testing.T) {
	selected, approval, expected := streamFixture(t, []byte("fixture = True\n"), 0600)
	streamMust(t, capture.StreamFile(context.Background(), selected, approval, expected, io.Discard))
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		streamMust(t, err)
		return len(entries)
	}
	before := count()
	for i := 0; i < 32; i++ {
		sink := &streamFailWriter{err: errors.New("fixture sink failure")}
		if err := capture.StreamFile(context.Background(), selected, approval, expected, sink); !errors.Is(err, capture.ErrIO) {
			t.Fatalf("iteration %d: %v", i, err)
		}
		wrong := expected
		wrong.Mode = handoff.Executable
		if err := capture.StreamFile(context.Background(), selected, approval, wrong, io.Discard); !errors.Is(err, capture.ErrChanged) {
			t.Fatalf("late mismatch iteration %d: %v", i, err)
		}
	}
	if after := count(); after != before {
		t.Fatalf("own-process FD count changed: %d -> %d", before, after)
	}
}

func TestStreamFileForeignOwnershipWritesNothing(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("foreign-UID fixtures require existing euid 0; no privilege acquisition")
	}
	for _, kind := range []string{"root", "directory", "file"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval, expected := streamFixture(t, []byte("fixture = True\n"), 0600)
			path := selected.Root.Path
			if kind == "directory" {
				path = filepath.Join(path, "src")
			} else if kind == "file" {
				path = filepath.Join(path, "src", "main.py")
			}
			if err := os.Chown(path, 1, -1); err != nil {
				if errors.Is(err, syscall.EPERM) {
					t.Skip("fixture filesystem refuses ownership changes")
				}
				t.Fatal(err)
			}
			t.Cleanup(func() { streamMust(t, os.Chown(path, os.Geteuid(), -1)) })
			var sink bytes.Buffer
			if err := capture.StreamFile(context.Background(), selected, approval, expected, &sink); !errors.Is(err, capture.ErrUnsafe) {
				t.Fatalf("foreign owner = %v", err)
			}
			if sink.Len() != 0 {
				t.Fatal("foreign-owned fixture wrote sink bytes")
			}
		})
	}
}
