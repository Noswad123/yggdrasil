//go:build linux && (amd64 || arm64)

package capture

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
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"yggdrasil/internal/handoff"
)

func heldMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func heldWantError(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("error = %v, want %v", got, want)
	}
}

func heldFixture(t *testing.T, paths []string) (Selection, Approval, *os.File) {
	t.Helper()
	// The parent runner chooses disk-backed TMPDIR. Resolve only this owned base;
	// every rename/chmod below stays inside it, and TempDir owns teardown.
	base, err := filepath.EvalSymlinks(t.TempDir())
	heldMust(t, err)
	heldMust(t, os.Chmod(base, 0700))
	root := filepath.Join(base, "owner", "source")
	heldMust(t, os.MkdirAll(root, 0700))
	ref, err := InspectRoot(root)
	heldMust(t, err)
	selected := Selection{Root: ref, Paths: append([]string{}, paths...), Excluded: []string{"private"}}
	approval := Approval{Approved: true, Root: ref, Paths: append([]string{}, paths...),
		Excluded: []string{"private"}, PolicyDigest: strings.Repeat("a", 64)}
	source, err := os.Open(root)
	heldMust(t, err)
	t.Cleanup(func() {
		if err := source.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	return selected, approval, source
}

func heldWrite(t *testing.T, root, name, text string, mode os.FileMode) handoff.File {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(name))
	heldMust(t, os.MkdirAll(filepath.Dir(full), 0700))
	heldMust(t, os.WriteFile(full, []byte(text), 0600))
	heldMust(t, os.Chmod(full, mode))
	sum := sha256.Sum256([]byte(text))
	intent := handoff.Regular
	if mode&0111 != 0 {
		intent = handoff.Executable
	}
	return handoff.File{Path: name, Size: int64(len(text)), SHA256: hex.EncodeToString(sum[:]), Mode: intent}
}

func heldOpen(t *testing.T, source *os.File, ref RootRef) *HeldRoot {
	t.Helper()
	h, err := OpenHeldRoot(context.Background(), source, ref)
	heldMust(t, err)
	t.Cleanup(func() { heldMust(t, h.Close()) })
	return h
}

func TestHeldRootBorrowedLifetimeAndCLOEXEC(t *testing.T) {
	selected, approval, source := heldFixture(t, []string{"src/file"})
	expected := heldWrite(t, selected.Root.Path, "src/file", "original bytes\n", 0400)
	h := heldOpen(t, source, selected.Root)
	if h.Ref() != selected.Root || h.root.file.Fd() == source.Fd() {
		t.Fatal("held root did not retain an independent descriptor/reference")
	}
	flags, err := unix.FcntlInt(h.root.file.Fd(), unix.F_GETFD, 0)
	heldMust(t, err)
	if flags&unix.FD_CLOEXEC == 0 {
		t.Fatal("duplicate is not CLOEXEC")
	}
	_, err = source.Stat()
	heldMust(t, err)
	heldMust(t, source.Close())
	got, err := h.ObserveAffected(context.Background(), selected, approval)
	heldMust(t, err)
	if len(got) != 1 || got[0].State != handoff.Present || got[0].File == nil || *got[0].File != expected {
		t.Fatalf("observation after caller close: %+v", got)
	}
	var out bytes.Buffer
	heldMust(t, h.StreamFile(context.Background(), selected, approval, expected, &out))
	if out.String() != "original bytes\n" {
		t.Fatalf("stream after caller close: %q", out.String())
	}
}

func TestHeldRootOpenRefusesMismatchesWithoutConsumingSource(t *testing.T) {
	for _, kind := range []string{"other-directory", "regular-file", "wrong-identity", "stale-root", "symlink-alias", "nonphysical-path", "unsafe-owner-mode", "nil-context", "canceled", "nil-source", "closed-source"} {
		t.Run(kind, func(t *testing.T) {
			selected, _, source := heldFixture(t, []string{})
			expected := selected.Root
			ctx := context.Background()
			argument := source
			want := ErrChanged
			switch kind {
			case "other-directory":
				other := filepath.Join(filepath.Dir(expected.Path), "other")
				heldMust(t, os.Mkdir(other, 0700))
				var err error
				expected, err = InspectRoot(other)
				heldMust(t, err)
			case "regular-file":
				path := filepath.Join(expected.Path, "file")
				heldMust(t, os.WriteFile(path, []byte("not a directory"), 0600))
				var err error
				argument, err = os.Open(path)
				heldMust(t, err)
				t.Cleanup(func() { heldMust(t, argument.Close()) })
				want = ErrUnsafe
			case "wrong-identity":
				expected.Identity = "0:0"
			case "stale-root":
				heldMust(t, os.Rename(expected.Path, expected.Path+"-old"))
				heldMust(t, os.Mkdir(expected.Path, 0700))
			case "symlink-alias":
				alias := expected.Path + "-alias"
				heldMust(t, os.Symlink(expected.Path, alias))
				expected.Path, want = alias, ErrUnsafe
			case "nonphysical-path":
				expected.Path += "/../source"
				want = ErrSelection
			case "unsafe-owner-mode":
				heldMust(t, os.Chmod(expected.Path, 0720))
				want = ErrUnsafe
			case "nil-context":
				ctx, want = nil, ErrSelection
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "nil-source":
				argument, want = nil, ErrSelection
			case "closed-source":
				heldMust(t, source.Close())
				want = ErrIO
			}
			h, err := OpenHeldRoot(ctx, argument, expected)
			if h != nil {
				heldMust(t, h.Close())
				t.Fatal("failed open returned a held root")
			}
			heldWantError(t, err, want)
			if kind != "closed-source" {
				_, err = source.Stat()
				heldMust(t, err)
			}
			if kind == "regular-file" {
				_, err = argument.Stat()
				heldMust(t, err)
			}
		})
	}
}

func TestHeldRootLifecycleAndCloseFailure(t *testing.T) {
	for _, failedClose := range []bool{false, true} {
		name := "normal"
		if failedClose {
			name = "failed-close"
		}
		t.Run(name, func(t *testing.T) {
			selected, approval, source := heldFixture(t, []string{"file"})
			expected := heldWrite(t, selected.Root.Path, "file", "bytes", 0600)
			h, err := OpenHeldRoot(context.Background(), source, selected.Root)
			heldMust(t, err)
			var want error
			if failedClose {
				// Close through os.File, not a raw fd, so reuse cannot close an
				// unrelated descriptor or leave a live finalizer owning its number.
				heldMust(t, h.root.file.Close())
				want = ErrIO
				got, observeErr := h.ObserveAffected(context.Background(), selected, approval)
				heldWantError(t, observeErr, ErrIO)
				if got != nil {
					t.Fatal("invalid held descriptor returned observations")
				}
				var out bytes.Buffer
				streamErr := h.StreamFile(context.Background(), selected, approval, expected, &out)
				if streamErr == nil || out.Len() != 0 {
					t.Fatalf("invalid anchor fell back to live path: bytes=%d err=%v", out.Len(), streamErr)
				}
			}
			t.Cleanup(func() { heldWantError(t, h.Close(), want) })
			heldWantError(t, h.Close(), want)
			sentinel, err := os.Open(selected.Root.Path)
			heldMust(t, err)
			t.Cleanup(func() { heldMust(t, sentinel.Close()) })
			for i := 0; i < 3; i++ {
				heldWantError(t, h.Close(), want)
				_, err = sentinel.Stat()
				heldMust(t, err)
				_, err = source.Stat()
				heldMust(t, err)
			}
			got, err := h.ObserveAffected(context.Background(), selected, approval)
			heldWantError(t, err, ErrState)
			if got != nil || h.Ref() != selected.Root {
				t.Fatalf("closed view: observations=%+v ref=%+v", got, h.Ref())
			}
			var out bytes.Buffer
			heldWantError(t, h.StreamFile(context.Background(), selected, approval, expected, &out), ErrState)
			if out.Len() != 0 {
				t.Fatal("closed handle emitted data")
			}
		})
	}
	for _, h := range []*HeldRoot{nil, {}} {
		if h.Ref() != (RootRef{}) {
			t.Fatal("nil/zero handle has a reference")
		}
		heldWantError(t, h.Close(), ErrState)
		got, err := h.ObserveAffected(nil, Selection{}, Approval{})
		heldWantError(t, err, ErrState)
		if got != nil {
			t.Fatal("nil/zero handle returned observations")
		}
		heldWantError(t, h.StreamFile(nil, Selection{}, Approval{}, handoff.File{}, io.Discard), ErrState)
	}
}

func TestHeldRootObservePresentAbsentUnknown(t *testing.T) {
	paths := []string{"a-empty", "b-readonly", "c-script", "d-dir/missing", "e-missing/deeper", "f-symlink", "g-notdir/leaf", "h-writable"}
	selected, approval, source := heldFixture(t, paths)
	wantFiles := []handoff.File{
		heldWrite(t, selected.Root.Path, paths[0], "", 0400),
		heldWrite(t, selected.Root.Path, paths[1], "readonly", 0400),
		heldWrite(t, selected.Root.Path, paths[2], "script", 0500),
	}
	heldMust(t, os.Mkdir(filepath.Join(selected.Root.Path, "d-dir"), 0700))
	heldMust(t, os.Symlink("nonexistent", filepath.Join(selected.Root.Path, "f-symlink")))
	heldWrite(t, selected.Root.Path, "g-notdir", "not a directory", 0600)
	heldWrite(t, selected.Root.Path, "h-writable", "unsafe", 0620)
	h := heldOpen(t, source, selected.Root)
	got, err := h.ObserveAffected(context.Background(), selected, approval)
	heldMust(t, err)
	if len(got) != len(paths) {
		t.Fatalf("observation count: %+v", got)
	}
	for i, observation := range got {
		if observation.Path != paths[i] {
			t.Fatalf("selection order: %+v", got)
		}
		switch {
		case i < 3:
			if observation.State != handoff.Present || observation.File == nil || *observation.File != wantFiles[i] {
				t.Fatalf("present: %+v", observation)
			}
		case i < 5:
			if observation.State != handoff.Absent || observation.File != nil {
				t.Fatalf("positive ENOENT: %+v", observation)
			}
		default:
			if observation.State != handoff.Unknown || observation.File != nil {
				t.Fatalf("unsafe must not be absence: %+v", observation)
			}
		}
	}
	// Approval of all current paths may include absence and Unknown; streaming
	// a known exact member must not try to capture those other paths.
	var out bytes.Buffer
	heldMust(t, h.StreamFile(context.Background(), selected, approval, wantFiles[1], &out))
	if out.String() != "readonly" {
		t.Fatalf("stream with absent siblings: %q", out.String())
	}
}

func TestHeldRootEmptySelection(t *testing.T) {
	selected, approval, source := heldFixture(t, []string{})
	h := heldOpen(t, source, selected.Root)
	got, err := h.ObserveAffected(context.Background(), selected, approval)
	heldMust(t, err)
	if got == nil || len(got) != 0 {
		t.Fatalf("empty selection: %+v", got)
	}
}

func TestHeldRootAuthorityBeforeData(t *testing.T) {
	for _, kind := range []string{"nil-context", "canceled", "revoked", "policy-digest", "approval-root", "approval-paths", "approval-exclusions", "excluded", "invalid-path", "nil-paths", "different-held-ref"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval, source := heldFixture(t, []string{"src/file"})
			expected := heldWrite(t, selected.Root.Path, "src/file", "bytes", 0600)
			h := heldOpen(t, source, selected.Root)
			ctx := context.Background()
			want := handoff.ErrPolicyRefused
			switch kind {
			case "nil-context":
				ctx, want = nil, ErrSelection
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "revoked":
				approval.Approved = false
			case "policy-digest":
				approval.PolicyDigest = "stale"
			case "approval-root":
				approval.Root.Identity = "0:0"
			case "approval-paths":
				approval.Paths = []string{"src/other"}
			case "approval-exclusions":
				approval.Excluded = []string{}
			case "excluded":
				selected.Excluded, approval.Excluded = []string{"src"}, []string{"src"}
			case "invalid-path":
				selected.Paths, approval.Paths = []string{"../file"}, []string{"../file"}
				want = handoff.ErrInvalidPath
			case "nil-paths":
				selected.Paths, approval.Paths = nil, nil
				want = handoff.ErrInvalidManifest
			case "different-held-ref":
				selected.Root.Identity = "0:0"
				approval.Root = selected.Root
				want = ErrChanged
			}
			// Removing the root after opening proves validation wins over even
			// root revalidation, not just over eventual writer publication.
			heldMust(t, os.Rename(h.Ref().Path, h.Ref().Path+"-old"))
			got, err := h.ObserveAffected(ctx, selected, approval)
			heldWantError(t, err, want)
			if got != nil {
				t.Fatalf("invalid authority returned observations: %+v", got)
			}
			var out bytes.Buffer
			heldWantError(t, h.StreamFile(ctx, selected, approval, expected, &out), want)
			if out.Len() != 0 {
				t.Fatal("invalid authority emitted data")
			}
		})
	}
}

type heldShortWriter struct {
	bytes.Buffer
	err error
}

func (w *heldShortWriter) Write(p []byte) (int, error) {
	n, _ := w.Buffer.Write(p[:len(p)/2])
	return n, w.err
}

type heldCancelWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *heldCancelWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	w.cancel()
	return n, err
}

func TestHeldRootStreamExactContentsModeAndNoWrites(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		mode       os.FileMode
	}{
		{"regular", "regular data\n", 0600},
		{"readonly", "readonly data\n", 0400},
		{"executable", "script data\n", 0500},
		{"empty", "", 0400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, approval, source := heldFixture(t, []string{"src/file"})
			expected := heldWrite(t, selected.Root.Path, "src/file", tc.text, tc.mode)
			h := heldOpen(t, source, selected.Root)
			full := filepath.Join(selected.Root.Path, "src/file")
			before, err := os.Stat(full)
			heldMust(t, err)
			savedSelection, savedApproval, savedExpected := selected, approval, expected
			savedSelection.Paths = append([]string{}, selected.Paths...)
			savedSelection.Excluded = append([]string{}, selected.Excluded...)
			savedApproval.Paths = append([]string{}, approval.Paths...)
			savedApproval.Excluded = append([]string{}, approval.Excluded...)
			var out bytes.Buffer
			heldMust(t, h.StreamFile(context.Background(), selected, approval, expected, &out))
			if out.String() != tc.text {
				t.Fatalf("stream contents: %q", out.String())
			}
			after, err := os.Stat(full)
			heldMust(t, err)
			contents, err := os.ReadFile(full)
			heldMust(t, err)
			if string(contents) != tc.text || !os.SameFile(before, after) || before.Mode() != after.Mode() || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("stream modified source")
			}
			if !reflect.DeepEqual(selected, savedSelection) || !reflect.DeepEqual(approval, savedApproval) || expected != savedExpected {
				t.Fatal("stream modified caller metadata")
			}
		})
	}
}

func TestHeldRootStreamRejectsExpectedAndWriterFailures(t *testing.T) {
	for _, kind := range []string{"unselected", "case-alias", "invalid-digest", "invalid-mode", "oversized", "wrong-hash", "wrong-size", "wrong-mode", "nil-writer", "short-writer", "error-writer", "cancel-in-writer", "changed-file"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval, source := heldFixture(t, []string{"src/file"})
			text := strings.Repeat("bounded source bytes\n", 8192)
			expected := heldWrite(t, selected.Root.Path, "src/file", text, 0600)
			h := heldOpen(t, source, selected.Root)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var out bytes.Buffer
			var writer io.Writer = &out
			want, beforeBytes := ErrChanged, false
			switch kind {
			case "unselected":
				expected.Path, want, beforeBytes = "private/file", handoff.ErrPolicyRefused, true
			case "case-alias":
				expected.Path, want, beforeBytes = "src/File", handoff.ErrPolicyRefused, true
			case "invalid-digest":
				expected.SHA256, want, beforeBytes = "bad", handoff.ErrInvalidManifest, true
			case "invalid-mode":
				expected.Mode, want, beforeBytes = "symlink", handoff.ErrInvalidManifest, true
			case "oversized":
				expected.Size, want, beforeBytes = handoff.MaxFileBytes+1, handoff.ErrLimitExceeded, true
			case "wrong-hash":
				expected.SHA256 = strings.Repeat("0", 64)
			case "wrong-size":
				expected.Size++
			case "wrong-mode":
				expected.Mode = handoff.Executable
			case "nil-writer":
				writer, want, beforeBytes = nil, ErrSelection, true
			case "short-writer", "error-writer":
				short := &heldShortWriter{}
				if kind == "error-writer" {
					short.err = errors.New("owned sink failed")
				}
				writer, want = short, ErrIO
			case "cancel-in-writer":
				writer, want = &heldCancelWriter{cancel: cancel}, context.Canceled
			case "changed-file":
				heldWrite(t, selected.Root.Path, "src/file", strings.Repeat("x", len(text)), 0600)
			}
			heldWantError(t, h.StreamFile(ctx, selected, approval, expected, writer), want)
			if beforeBytes && out.Len() != 0 {
				t.Fatal("invalid request emitted bytes")
			}
			if short, ok := writer.(*heldShortWriter); ok {
				if short.Len() == 0 || short.Len() >= len(text) || !strings.HasPrefix(text, short.String()) {
					t.Fatal("short/error writer did not retain only a source prefix")
				}
			}
			if canceled, ok := writer.(*heldCancelWriter); ok {
				if canceled.Len() == 0 || canceled.Len() >= len(text) || !strings.HasPrefix(text, canceled.String()) {
					t.Fatal("canceled writer did not retain only a bounded source prefix")
				}
			}
		})
	}
}
