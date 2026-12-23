//go:build linux && (amd64 || arm64)

package capture

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"yggdrasil/internal/handoff"
)

func heldRetarget(t *testing.T, selected Selection, kind string) {
	t.Helper()
	root := selected.Root.Path
	full := filepath.Join(root, "src/file")
	switch kind {
	case "leaf":
		heldMust(t, os.Rename(full, full+"-old"))
		heldWrite(t, root, "src/file", "replacement", 0600)
	case "relative-parent":
		parent := filepath.Dir(full)
		heldMust(t, os.Rename(parent, parent+"-old"))
		heldMust(t, os.Mkdir(parent, 0700))
		// Keep the original leaf: changing just its relative ancestor must fail.
		heldMust(t, os.Rename(filepath.Join(parent+"-old", "file"), full))
	case "root":
		heldMust(t, os.Rename(root, root+"-old"))
		heldMust(t, os.Mkdir(root, 0700))
		heldWrite(t, root, "src/file", "replacement", 0600)
	case "root-symlink":
		heldMust(t, os.Rename(root, root+"-old"))
		heldMust(t, os.Symlink(root+"-old", root))
	case "ancestor":
		parent := filepath.Dir(root)
		heldMust(t, os.Rename(parent, parent+"-old"))
		heldMust(t, os.Mkdir(parent, 0700))
		heldMust(t, os.Rename(filepath.Join(parent+"-old", "source"), root))
		fresh, err := InspectRoot(root)
		heldMust(t, err)
		if fresh != selected.Root {
			t.Fatal("ancestor fixture must preserve the exact root reference")
		}
	default:
		t.Fatalf("unknown retarget fixture %q", kind)
	}
}

func TestHeldRootDuplicateAnchorsRelativeWalks(t *testing.T) {
	selected, approval, source := heldFixture(t, []string{"src/file"})
	expected := heldWrite(t, selected.Root.Path, "src/file", "original", 0600)
	h := heldOpen(t, source, selected.Root)
	heldMust(t, source.Close())
	heldRetarget(t, selected, "root")
	// The private walker must still resolve against the duplicate, not the new
	// pathname. Public byte production must nevertheless refuse that retarget.
	leaf, _, err := h.root.openLeaf(context.Background(), expected.Path)
	heldMust(t, err)
	t.Cleanup(func() { heldMust(t, leaf.Close()) })
	data, err := openLeafData(leaf)
	heldMust(t, err)
	t.Cleanup(func() { heldMust(t, data.Close()) })
	contents, err := io.ReadAll(data)
	heldMust(t, err)
	if string(contents) != "original" {
		t.Fatalf("relative walker used replacement pathname: %q", contents)
	}
	var out bytes.Buffer
	heldWantError(t, h.StreamFile(context.Background(), selected, approval, expected, &out), ErrChanged)
	if out.Len() != 0 {
		t.Fatal("retargeted source emitted data")
	}
	got, err := h.ObserveAffected(context.Background(), selected, approval)
	heldWantError(t, err, ErrChanged)
	if got != nil {
		t.Fatalf("retargeted root produced observations: %+v", got)
	}
}

func TestHeldRootRootAndAncestorRetargetBeforePublicIO(t *testing.T) {
	for _, kind := range []string{"root", "root-symlink", "ancestor"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval, source := heldFixture(t, []string{"src/file"})
			expected := heldWrite(t, selected.Root.Path, "src/file", "original", 0600)
			h := heldOpen(t, source, selected.Root)
			heldRetarget(t, selected, kind)
			got, err := h.ObserveAffected(context.Background(), selected, approval)
			heldWantError(t, err, ErrChanged)
			if got != nil {
				t.Fatalf("retarget produced a report: %+v", got)
			}
			var out bytes.Buffer
			heldWantError(t, h.StreamFile(context.Background(), selected, approval, expected, &out), ErrChanged)
			if out.Len() != 0 {
				t.Fatal("retarget emitted bytes")
			}
		})
	}
}

func TestHeldRootReadBoundaryRetargetWritesNothing(t *testing.T) {
	for _, stage := range []string{"before-read", "before-data-open", "data-validated"} {
		for _, kind := range []string{"leaf", "relative-parent", "root", "ancestor"} {
			t.Run(stage+"/"+kind, func(t *testing.T) {
				selected, _, source := heldFixture(t, []string{"src/file"})
				heldWrite(t, selected.Root.Path, "src/file", "original", 0600)
				h := heldOpen(t, source, selected.Root)
				changed := false
				settings := captureSettings{fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes}
				settings.checkpoint = func(at string, pass int, path string) {
					if !changed && at == stage {
						changed = true
						heldRetarget(t, selected, kind)
					}
				}
				var out bytes.Buffer
				actual, declared := int64(0), int64(0)
				record, err := h.root.readTo(context.Background(), "src/file", 1, make([]byte, 64), &actual, &declared, settings, &out)
				heldWantError(t, err, ErrChanged)
				if !changed || out.Len() != 0 || actual != 0 || record != (observed{}) {
					t.Fatalf("boundary refusal: changed=%v output=%q actual=%d record=%+v", changed, out.String(), actual, record)
				}
			})
		}
	}
}

func TestHeldRootObservationUsesTwoPassProofs(t *testing.T) {
	for _, kind := range []string{"stable", "present-changed", "absent-appears", "absent-blink", "root-retarget", "ancestor-retarget"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval, source := heldFixture(t, []string{"a-missing", "src/file"})
			expected := heldWrite(t, selected.Root.Path, "src/file", "original", 0600)
			h := heldOpen(t, source, selected.Root)
			reads := map[int]int{}
			changed := false
			settings := captureSettings{fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes}
			settings.checkpoint = func(stage string, pass int, path string) {
				if stage == "after-read" {
					reads[pass]++
				}
				if kind == "stable" || changed || stage != "after-pass" || pass != 1 {
					return
				}
				changed = true
				switch kind {
				case "present-changed":
					heldWrite(t, selected.Root.Path, "src/file", "modified", 0600)
				case "absent-appears", "absent-blink":
					// Separate successive timestamp samples on native Linux fixtures.
					time.Sleep(10 * time.Millisecond)
					heldWrite(t, selected.Root.Path, "a-missing", "transient", 0600)
					if kind == "absent-blink" {
						heldMust(t, os.Remove(filepath.Join(selected.Root.Path, "a-missing")))
					}
				case "root-retarget":
					heldRetarget(t, selected, "root")
				case "ancestor-retarget":
					heldRetarget(t, selected, "ancestor")
				}
			}
			got, err := observeUsingRoot(context.Background(), selected, approval, settings, h.root)
			if kind == "root-retarget" || kind == "ancestor-retarget" {
				heldWantError(t, err, ErrChanged)
				if got != nil {
					t.Fatal("root instability returned a report")
				}
				return
			}
			heldMust(t, err)
			if len(got) != 2 {
				t.Fatalf("observations: %+v", got)
			}
			if kind == "stable" {
				if reads[1] != 1 || reads[2] != 1 || got[0].State != handoff.Absent || got[1].State != handoff.Present || got[1].File == nil || *got[1].File != expected {
					t.Fatalf("two-pass stable observation: %+v reads=%v", got, reads)
				}
			} else {
				index := 0
				if kind == "present-changed" {
					index = 1
				}
				if !changed || got[index].State != handoff.Unknown || got[index].File != nil {
					t.Fatalf("drift must remain Unknown: %+v", got)
				}
			}
		})
	}
}

func TestHeldRootSelectedOnlyInotify(t *testing.T) {
	selected, approval, source := heldFixture(t, []string{"src/file"})
	expected := heldWrite(t, selected.Root.Path, "src/file", "selected bytes", 0400)
	heldWrite(t, selected.Root.Path, "private/secret", "unselected private bytes", 0600)
	heldWrite(t, selected.Root.Path, "unselected/secret", "unselected bytes", 0600)
	h := heldOpen(t, source, selected.Root)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Skipf("inotify unavailable: %v", err)
	}
	t.Cleanup(func() { heldMust(t, unix.Close(fd)) })
	for _, name := range []string{"private", "private/secret", "unselected", "unselected/secret"} {
		_, err = unix.InotifyAddWatch(fd, filepath.Join(selected.Root.Path, name), unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY|unix.IN_ATTRIB)
		if err != nil {
			t.Skipf("inotify watch unavailable: %v", err)
		}
	}
	_, err = unix.InotifyAddWatch(fd, filepath.Join(selected.Root.Path, "src/file"), unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF)
	heldMust(t, err)
	got, err := h.ObserveAffected(context.Background(), selected, approval)
	heldMust(t, err)
	if len(got) != 1 || got[0].State != handoff.Present {
		t.Fatalf("selected observation: %+v", got)
	}
	var out bytes.Buffer
	heldMust(t, h.StreamFile(context.Background(), selected, approval, expected, &out))
	if out.String() != "selected bytes" {
		t.Fatal("selected contents differ")
	}
	var events [4096]byte
	if n, readErr := unix.Read(fd, events[:]); n > 0 || readErr != unix.EAGAIN {
		t.Fatalf("unselected access or source write: bytes=%d err=%v", n, readErr)
	}
	// Positive control prevents an inert watcher from satisfying the assertion.
	_, err = os.ReadFile(filepath.Join(selected.Root.Path, "private/secret"))
	heldMust(t, err)
	if n, readErr := unix.Read(fd, events[:]); n <= 0 || readErr != nil {
		t.Fatalf("inotify positive control: bytes=%d err=%v", n, readErr)
	}
}

func TestHeldRootPathAPIsStillOwnOnlyTheirRoots(t *testing.T) {
	selected, approval, source := heldFixture(t, []string{"src/file"})
	expected := heldWrite(t, selected.Root.Path, "src/file", "unchanged", 0600)
	h := heldOpen(t, source, selected.Root)
	baseline, err := Capture(context.Background(), selected, approval)
	heldMust(t, err)
	baselineObservation, err := ObserveAffected(context.Background(), selected, approval)
	heldMust(t, err)
	countFDs := func() int {
		t.Helper()
		entries, err := os.ReadDir("/proc/self/fd")
		heldMust(t, err)
		return len(entries)
	}
	before := countFDs()
	for i := 0; i < 8; i++ {
		result, err := Capture(context.Background(), selected, approval)
		heldMust(t, err)
		observation, err := ObserveAffected(context.Background(), selected, approval)
		heldMust(t, err)
		if !reflect.DeepEqual(result, baseline) || !reflect.DeepEqual(observation, baselineObservation) {
			t.Fatal("path API results changed while a held root exists")
		}
		heldMust(t, StreamFile(context.Background(), selected, approval, expected, io.Discard))
		heldWantError(t, StreamFile(context.Background(), selected, approval, expected, &heldShortWriter{}), ErrIO)
		denied := approval
		denied.Approved = false
		failed, err := Capture(context.Background(), selected, denied)
		heldWantError(t, err, handoff.ErrPolicyRefused)
		if !reflect.DeepEqual(failed, Result{}) {
			t.Fatal("failed Capture returned partial result")
		}
		unknown, err := ObserveAffected(context.Background(), selected, denied)
		heldWantError(t, err, handoff.ErrPolicyRefused)
		if unknown != nil {
			t.Fatal("failed ObserveAffected returned partial result")
		}
		_, err = source.Stat()
		heldMust(t, err)
		_, err = stat(h.root.file)
		heldMust(t, err)
	}
	if after := countFDs(); after != before {
		t.Fatalf("path API root/leaf descriptor leak: before=%d after=%d", before, after)
	}
	heldMust(t, h.Close())
	_, err = source.Stat()
	heldMust(t, err)
	result, err := Capture(context.Background(), selected, approval)
	heldMust(t, err)
	if !reflect.DeepEqual(result, baseline) {
		t.Fatal("closing held root changed path Capture")
	}
	heldMust(t, StreamFile(context.Background(), selected, approval, expected, io.Discard))
	observation, err := ObserveAffected(context.Background(), selected, approval)
	heldMust(t, err)
	if !reflect.DeepEqual(observation, baselineObservation) {
		t.Fatal("closing held root changed path ObserveAffected")
	}
}
