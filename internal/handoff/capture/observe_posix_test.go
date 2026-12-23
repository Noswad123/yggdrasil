//go:build linux || darwin

package capture

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

func observeMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func observeFixture(t *testing.T, paths []string) (Selection, Approval) {
	t.Helper()
	if !platformQualified {
		t.Skip("public observation platform is unsupported")
	}
	if runtime.GOOS == "darwin" && os.Getenv("YGG_CAPTURE_NATIVE_TEST") != "1" {
		t.Skip("native observation fixtures require YGG_CAPTURE_NATIVE_TEST=1 and disk-backed TMPDIR")
	}
	// Resolve only the test-owned base, never production selections.
	base, err := filepath.EvalSymlinks(t.TempDir())
	observeMust(t, err)
	rootPath := filepath.Join(base, "source")
	observeMust(t, os.Mkdir(rootPath, 0700))
	root, err := InspectRoot(rootPath)
	observeMust(t, err)
	return Selection{Root: root, Paths: paths, Excluded: []string{}}, Approval{
		Approved: true, Root: root, Paths: append([]string{}, paths...),
		Excluded: []string{}, PolicyDigest: strings.Repeat("a", 64),
	}
}

func observeWrite(t *testing.T, root, name, data string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, name)
	observeMust(t, os.MkdirAll(filepath.Dir(full), 0700))
	observeMust(t, os.WriteFile(full, []byte(data), 0600))
	observeMust(t, os.Chmod(full, mode))
}

func observeLimits() captureSettings {
	return captureSettings{fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes}
}

func TestObserveAffectedPresentAbsentAndOrder(t *testing.T) {
	paths := []string{"a-script", "b-empty", "c-src/regular", "d-src/missing", "missing/deeper/file"}
	selected, approval := observeFixture(t, paths)
	observeWrite(t, selected.Root.Path, paths[0], "run\n", 0700)
	observeWrite(t, selected.Root.Path, paths[1], "", 0600)
	observeWrite(t, selected.Root.Path, paths[2], "regular\n", 0600)
	observeMust(t, os.Mkdir(filepath.Join(selected.Root.Path, "d-src"), 0700))
	saved := append([]string{}, selected.Paths...)
	reads := map[int]int{}
	settings := observeLimits()
	settings.checkpoint = func(stage string, pass int, path string) {
		if stage == "after-read" {
			reads[pass]++
		}
	}
	got, err := nativeObserveAffected(context.Background(), selected, approval, settings)
	observeMust(t, err)
	public, err := ObserveAffected(context.Background(), selected, approval)
	observeMust(t, err)
	if !reflect.DeepEqual(got, public) || !reflect.DeepEqual(saved, selected.Paths) || reads[1] != 3 || reads[2] != 3 || len(got) != len(paths) {
		t.Fatalf("observations=%+v public=%+v reads=%v", got, public, reads)
	}
	for i, observation := range got {
		if observation.Path != paths[i] {
			t.Fatalf("wrong order: %+v", got)
		}
		if i >= 3 {
			if observation.State != handoff.Absent || observation.File != nil {
				t.Fatalf("positive absence: %+v", observation)
			}
			continue
		}
		if observation.State != handoff.Present || observation.File == nil {
			t.Fatalf("present: %+v", observation)
		}
		texts := []string{"run\n", "", "regular\n"}
		observeMust(t, handoff.VerifyContent(*observation.File, []byte(texts[i])))
		wantMode := handoff.Regular
		if i == 0 {
			wantMode = handoff.Executable
		}
		if observation.File.Mode != wantMode {
			t.Fatalf("mode: %+v", observation)
		}
	}
}

// There is deliberately no baseline or proposed-operation input: an existing add
// target remains Present (conflict), and a missing baseline remains Absent.
func TestObserveAffectedDoesNotInferOperationState(t *testing.T) {
	selected, approval := observeFixture(t, []string{"add-target", "baseline-missing"})
	observeWrite(t, selected.Root.Path, "add-target", "local", 0600)
	got, err := ObserveAffected(context.Background(), selected, approval)
	observeMust(t, err)
	if len(got) != 2 || got[0].State != handoff.Present || got[1].State != handoff.Absent {
		t.Fatalf("physical state: %+v", got)
	}
}

func TestObserveAffectedEmptyAndFreshRoot(t *testing.T) {
	for _, kind := range []string{"empty", "replaced", "missing", "unsafe"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := observeFixture(t, []string{})
			var want error
			switch kind {
			case "replaced":
				observeMust(t, os.Rename(selected.Root.Path, selected.Root.Path+"-old"))
				observeMust(t, os.Mkdir(selected.Root.Path, 0700))
				want = ErrChanged
			case "missing":
				observeMust(t, os.Remove(selected.Root.Path))
				want = ErrUnsafe
			case "unsafe":
				observeMust(t, os.Chmod(selected.Root.Path, 0720))
				want = ErrUnsafe
			}
			got, err := ObserveAffected(context.Background(), selected, approval)
			if want == nil {
				if err != nil || got == nil || len(got) != 0 {
					t.Fatalf("empty selection: %+v %v", got, err)
				}
			} else if got != nil || err != want {
				t.Fatalf("root failure must be generic with no observations: %+v %v", got, err)
			}
		})
	}
}

func TestObserveAffectedUnsafePathsStayUnknown(t *testing.T) {
	for _, kind := range []string{"fifo", "leaf-symlink", "parent-symlink", "hardlink", "directory", "not-directory", "leaf-writable", "parent-writable", "parent-special-mode", "leaf-owner", "parent-owner"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := observeFixture(t, []string{"bad/leaf", "good", "missing"})
			observeWrite(t, selected.Root.Path, "bad/leaf", "unsafe", 0600)
			observeWrite(t, selected.Root.Path, "good", "safe", 0600)
			full := filepath.Join(selected.Root.Path, "bad/leaf")
			parent := filepath.Dir(full)
			switch kind {
			case "fifo", "leaf-symlink", "directory":
				observeMust(t, os.Remove(full))
				switch kind {
				case "fifo":
					observeMust(t, unix.Mkfifo(full, 0600))
				case "leaf-symlink":
					observeMust(t, os.Symlink("does-not-exist", full))
				case "directory":
					observeMust(t, os.Mkdir(full, 0700))
				}
			case "parent-symlink":
				observeMust(t, os.Rename(parent, parent+"-old"))
				observeMust(t, os.Symlink(parent+"-old", parent))
			case "hardlink":
				observeMust(t, os.Link(full, full+"-link"))
			case "not-directory":
				observeMust(t, os.Remove(full))
				observeMust(t, os.Remove(parent))
				observeMust(t, os.WriteFile(parent, []byte("not a directory"), 0600))
			case "leaf-writable":
				observeMust(t, os.Chmod(full, 0620))
			case "parent-writable":
				observeMust(t, os.Chmod(parent, 0720))
			case "parent-special-mode":
				observeMust(t, os.Chmod(parent, 0700|os.ModeSticky))
			case "leaf-owner", "parent-owner":
				if os.Geteuid() != 0 {
					t.Skip("foreign ownership fixture requires chown privilege")
				}
				target := full
				if kind == "parent-owner" {
					target = parent
				}
				observeMust(t, os.Chown(target, 1, -1))
				t.Cleanup(func() { observeMust(t, os.Chown(target, 0, -1)) })
			}
			got, err := ObserveAffected(context.Background(), selected, approval)
			observeMust(t, err)
			if len(got) != 3 || got[0].State != handoff.Unknown || got[0].File != nil || got[1].State != handoff.Present || got[2].State != handoff.Absent {
				t.Fatalf("unsafe path must not suppress safe siblings: %+v", got)
			}
		})
	}
}

func TestObserveAffectedDrift(t *testing.T) {
	for _, kind := range []string{"absent-appears", "absent-blink", "missing-parent-appears", "parent-ctime", "present-disappears", "same-size", "leaf-replace", "parent-replace", "parent-symlink", "root-replace", "final-sweep"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := observeFixture(t, []string{"dir/file", "good"})
			observeWrite(t, selected.Root.Path, "good", "safe", 0600)
			full := filepath.Join(selected.Root.Path, "dir/file")
			parent := filepath.Dir(full)
			if kind != "missing-parent-appears" {
				observeMust(t, os.Mkdir(parent, 0700))
			}
			if kind != "absent-appears" && kind != "absent-blink" && kind != "missing-parent-appears" && kind != "parent-ctime" {
				observeWrite(t, selected.Root.Path, "dir/file", "first", 0600)
			}
			changed := false
			settings := observeLimits()
			settings.checkpoint = func(stage string, pass int, path string) {
				trigger := stage == "after-pass" && pass == 1
				if kind == "final-sweep" {
					trigger = stage == "after-pass" && pass == 2
				}
				if kind == "leaf-replace" || kind == "parent-replace" || kind == "parent-symlink" {
					trigger = stage == "before-data-open" && pass == 1 && path == "dir/file"
				}
				if !trigger || changed {
					return
				}
				changed = true
				switch kind {
				case "absent-appears", "same-size", "final-sweep":
					observeMust(t, os.WriteFile(full, []byte("other"), 0600))
				case "absent-blink":
					observeMust(t, os.WriteFile(full, []byte("transient"), 0600))
					observeMust(t, os.Remove(full))
				case "missing-parent-appears":
					observeMust(t, os.Mkdir(parent, 0700))
				case "parent-ctime":
					// Restore mode and mtime; ctime must still invalidate the proof.
					before, err := os.Stat(parent)
					observeMust(t, err)
					time.Sleep(time.Millisecond)
					observeMust(t, os.Chmod(parent, 0500))
					observeMust(t, os.Chmod(parent, 0700))
					observeMust(t, os.Chtimes(parent, before.ModTime(), before.ModTime()))
				case "present-disappears":
					observeMust(t, os.Remove(full))
				case "leaf-replace":
					observeMust(t, os.Rename(full, full+"-old"))
					observeMust(t, os.WriteFile(full, []byte("first"), 0600))
				case "parent-replace", "parent-symlink":
					observeMust(t, os.Rename(parent, parent+"-old"))
					if kind == "parent-symlink" {
						observeMust(t, os.Symlink(parent+"-old", parent))
					} else {
						observeMust(t, os.Mkdir(parent, 0700))
						observeMust(t, os.Rename(filepath.Join(parent+"-old", "file"), full))
					}
				case "root-replace":
					observeMust(t, os.Rename(selected.Root.Path, selected.Root.Path+"-old"))
					observeMust(t, os.Mkdir(selected.Root.Path, 0700))
				}
			}
			got, err := nativeObserveAffected(context.Background(), selected, approval, settings)
			if !changed {
				t.Fatal("checkpoint not reached")
			}
			if kind == "root-replace" {
				if !errors.Is(err, ErrChanged) || got != nil {
					t.Fatalf("root failure: %+v %v", got, err)
				}
				return
			}
			observeMust(t, err)
			if len(got) != 2 || got[0].State != handoff.Unknown || got[0].File != nil {
				t.Fatalf("changed path: %+v", got)
			}
		})
	}
}

func TestObserveAffectedLimitsAndGrowth(t *testing.T) {
	for _, kind := range []string{"exact", "file", "total", "growth"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := observeFixture(t, []string{"a", "b"})
			observeWrite(t, selected.Root.Path, "a", "123456", 0600)
			observeWrite(t, selected.Root.Path, "b", "123456", 0600)
			settings := captureSettings{fileBytes: 6, totalBytes: 12}
			switch kind {
			case "file":
				settings.fileBytes = 5
			case "total":
				settings.totalBytes = 11
			case "growth":
				changed := false
				settings.checkpoint = func(stage string, pass int, path string) {
					if stage == "read-chunk" && !changed {
						changed = true
						observeMust(t, os.WriteFile(filepath.Join(selected.Root.Path, path), []byte("1234567"), 0600))
					}
				}
			}
			got, err := nativeObserveAffected(context.Background(), selected, approval, settings)
			if kind == "exact" {
				observeMust(t, err)
			} else if got != nil || !errors.Is(err, handoff.ErrLimitExceeded) {
				t.Fatalf("limit: %+v %v", got, err)
			}
		})
	}
}

func TestObserveAffectedUnreadableNeverAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses ordinary permission denial")
	}
	for _, kind := range []string{"leaf", "parent"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := observeFixture(t, []string{"dir/file"})
			observeWrite(t, selected.Root.Path, "dir/file", "private", 0600)
			target := filepath.Join(selected.Root.Path, "dir/file")
			if kind == "parent" {
				target = filepath.Dir(target)
			}
			observeMust(t, os.Chmod(target, 0000))
			t.Cleanup(func() { observeMust(t, os.Chmod(target, 0700)) })
			got, err := ObserveAffected(context.Background(), selected, approval)
			if err != nil {
				if got != nil || err != ErrIO {
					t.Fatalf("unreadable failure: %+v %v", got, err)
				}
				return
			}
			if len(got) != 1 || got[0].State != handoff.Unknown || got[0].File != nil {
				t.Fatalf("unreadable is not absence: %+v", got)
			}
		})
	}
}

func TestObserveAffectedAuthorityBeforeIO(t *testing.T) {
	for _, kind := range []string{"nil", "canceled", "deadline", "revoked", "digest", "root", "paths", "exclusions", "excluded", "limit", "unsafe-path"} {
		t.Run(kind, func(t *testing.T) {
			selected := Selection{Root: RootRef{Path: "/nonexistent-observe-fixture", Identity: "1:2"}, Paths: []string{"file"}, Excluded: []string{}}
			approval := Approval{Approved: true, Root: selected.Root, PolicyDigest: strings.Repeat("a", 64), Paths: []string{"file"}, Excluded: []string{}}
			ctx := context.Background()
			want := handoff.ErrPolicyRefused
			switch kind {
			case "nil":
				ctx, want = nil, ErrSelection
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "deadline":
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
				want = context.DeadlineExceeded
			case "revoked":
				approval.Approved = false
			case "digest":
				approval.PolicyDigest = "stale"
			case "root":
				approval.Root.Identity = "3:4"
			case "paths":
				approval.Paths = []string{"other"}
			case "exclusions":
				approval.Excluded = []string{"private"}
			case "excluded":
				selected.Excluded, approval.Excluded = []string{"file"}, []string{"file"}
			case "limit":
				selected.Paths = make([]string, handoff.MaxFiles+1)
				want = handoff.ErrLimitExceeded
			case "unsafe-path":
				selected.Paths, approval.Paths = []string{"../file"}, []string{"../file"}
				want = handoff.ErrInvalidPath
			}
			got, err := ObserveAffected(ctx, selected, approval)
			if got != nil || !errors.Is(err, want) {
				t.Fatalf("pre-I/O rejection: %+v %v, want %v", got, err, want)
			}
		})
	}
}

func TestObserveAffectedCanceledDuringPass(t *testing.T) {
	selected, approval := observeFixture(t, []string{"file", "missing"})
	observeWrite(t, selected.Root.Path, "file", "bytes", 0600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	settings := observeLimits()
	settings.checkpoint = func(stage string, pass int, path string) {
		if stage == "after-pass" {
			cancel()
		}
	}
	got, err := nativeObserveAffected(ctx, selected, approval, settings)
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation returned partial report: %+v %v", got, err)
	}
}
