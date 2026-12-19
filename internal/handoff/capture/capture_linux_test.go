//go:build linux

package capture

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func selectedFixture(t *testing.T, paths []string) (Selection, Approval) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "owner", "source")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range paths {
		full := filepath.Join(path, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("first\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := InspectRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	selected := Selection{Root: root, Paths: paths, Excluded: []string{}}
	approval := Approval{Approved: true, Root: root, Paths: append([]string{}, paths...),
		Excluded: []string{}, PolicyDigest: strings.Repeat("a", 64)}
	return selected, approval
}

func requireNoPartial(t *testing.T, result Result, err, expected error) {
	t.Helper()
	if !errors.Is(err, expected) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("result=%+v error=%v, want empty result and %v", result, err, expected)
	}
}

func TestCaptureDeterministicDrift(t *testing.T) {
	for _, kind := range []string{"same-size", "growth", "truncate", "mode", "hardlink", "leaf-replace", "directory-replace", "directory-symlink", "root-replace", "ancestor-replace", "second-pass", "earlier-file", "final-sweep"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := selectedFixture(t, []string{"src/a.go", "src/b.go"})
			changed := false
			settings := captureSettings{fileBytes: 32, totalBytes: 64}
			settings.checkpoint = func(stage string, pass int, name string) {
				if changed {
					return
				}
				trigger := stage == "after-read" && pass == 1 && name == "src/a.go"
				switch kind {
				case "root-replace", "ancestor-replace":
					trigger = stage == "root-open"
				case "leaf-replace", "directory-replace", "directory-symlink":
					trigger = stage == "before-read" && pass == 1
				case "second-pass":
					trigger = stage == "before-read" && pass == 2
				case "earlier-file":
					trigger = stage == "before-read" && pass == 1 && name == "src/b.go"
				case "final-sweep":
					trigger = stage == "after-pass" && pass == 2
				}
				if !trigger {
					return
				}
				changed = true
				full := filepath.Join(selected.Root.Path, "src", "a.go")
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				switch kind {
				case "same-size", "second-pass", "earlier-file", "final-sweep":
					must(os.WriteFile(full, []byte("other\n"), 0600))
				case "growth":
					must(os.WriteFile(full, []byte("more data\n"), 0600))
				case "truncate":
					must(os.Truncate(full, 1))
				case "mode":
					must(os.Chmod(full, 0700))
				case "hardlink":
					must(os.Link(full, full+".link"))
				case "leaf-replace":
					must(os.Rename(full, full+".old"))
					must(os.WriteFile(full, []byte("first\n"), 0600))
				case "directory-replace":
					dir := filepath.Dir(full)
					before, err := os.Stat(full)
					must(err)
					must(os.Rename(dir, dir+"-old"))
					must(os.Mkdir(dir, 0700))
					must(os.Rename(filepath.Join(dir+"-old", "a.go"), full))
					after, err := os.Stat(full)
					must(err)
					if !os.SameFile(before, after) {
						t.Fatal("fixture must preserve leaf identity")
					}
				case "directory-symlink":
					dir := filepath.Dir(full)
					must(os.Rename(dir, dir+"-old"))
					must(os.Symlink(dir+"-old", dir))
				case "root-replace":
					must(os.Rename(selected.Root.Path, selected.Root.Path+"-old"))
					must(os.Mkdir(selected.Root.Path, 0700))
				case "ancestor-replace":
					parent := filepath.Dir(selected.Root.Path)
					must(os.Rename(parent, parent+"-old"))
					must(os.Mkdir(parent, 0700))
					must(os.Rename(filepath.Join(parent+"-old", "source"), selected.Root.Path))
					fresh, err := InspectRoot(selected.Root.Path)
					must(err)
					if fresh != selected.Root {
						t.Fatal("fixture must preserve root identity while changing ancestor")
					}
				}
			}
			result, err := captureLinux(context.Background(), selected, approval, settings)
			if !changed {
				t.Fatal("mutation checkpoint not reached")
			}
			requireNoPartial(t, result, err, ErrChanged)
		})
	}
}

func TestCapturePerformsTwoFullReadPasses(t *testing.T) {
	selected, approval := selectedFixture(t, []string{"src/a.go", "src/b.go"})
	reads := map[int]int{}
	settings := captureSettings{fileBytes: 6, totalBytes: 12, checkpoint: func(stage string, pass int, path string) {
		if stage == "after-read" {
			reads[pass]++
		}
	}}
	result, err := captureLinux(context.Background(), selected, approval, settings)
	if err != nil || len(result.Files) != 2 || reads[1] != 2 || reads[2] != 2 {
		t.Fatalf("full passes: reads=%v, result=%+v, err=%v", reads, result, err)
	}
	for _, file := range result.Files {
		if err := handoff.VerifyContent(file, []byte("first\n")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCaptureStreamingAndAggregateBounds(t *testing.T) {
	for _, test := range []struct {
		name        string
		file, total int64
		want        error
	}{
		{"exact", 6, 12, nil}, {"file-plus-one", 5, 12, handoff.ErrLimitExceeded},
		{"total-plus-one", 6, 11, handoff.ErrLimitExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			selected, approval := selectedFixture(t, []string{"src/a.go", "src/b.go"})
			result, err := captureLinux(context.Background(), selected, approval, captureSettings{fileBytes: test.file, totalBytes: test.total})
			if test.want != nil {
				requireNoPartial(t, result, err, test.want)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("growth-during-read", func(t *testing.T) {
		selected, approval := selectedFixture(t, []string{"src/a.go"})
		changed := false
		settings := captureSettings{fileBytes: 6, totalBytes: 6, checkpoint: func(stage string, pass int, path string) {
			if stage != "read-chunk" || changed {
				return
			}
			changed = true
			file, err := os.OpenFile(filepath.Join(selected.Root.Path, path), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := file.WriteString("x")
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				t.Fatalf("fixture append: %v %v", writeErr, closeErr)
			}
		}}
		result, err := captureLinux(context.Background(), selected, approval, settings)
		requireNoPartial(t, result, err, handoff.ErrLimitExceeded)
	})
	t.Run("actual-byte-budget", func(t *testing.T) {
		selected, _ := selectedFixture(t, []string{"src/a.go"})
		root, err := openRoot(context.Background(), selected.Root.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer root.file.Close()
		actual, declared := int64(12), int64(0)
		record, err := root.read(context.Background(), "src/a.go", 1, make([]byte, 64), &actual, &declared, captureSettings{fileBytes: 6, totalBytes: 6})
		if !errors.Is(err, handoff.ErrLimitExceeded) || record != (observed{}) {
			t.Fatalf("budget: %+v %v", record, err)
		}
	})
}

func TestCaptureCancellationClosesDescriptors(t *testing.T) {
	selected, approval := selectedFixture(t, []string{"src/a.go"})
	if _, err := Capture(context.Background(), selected, approval); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := count()
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		settings := captureSettings{fileBytes: 6, totalBytes: 6, checkpoint: func(stage string, pass int, path string) {
			if stage == "after-read" {
				cancel()
			}
		}}
		result, err := captureLinux(ctx, selected, approval, settings)
		cancel()
		requireNoPartial(t, result, err, context.Canceled)
	}
	if after := count(); before != after {
		t.Fatalf("descriptor count changed: %d -> %d", before, after)
	}
}

func TestCaptureCancellationAtDataOpenBoundary(t *testing.T) {
	selected, approval := selectedFixture(t, []string{"src/a.go"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	validated, chunks := 0, 0
	settings := captureSettings{fileBytes: 6, totalBytes: 6, checkpoint: func(stage string, pass int, path string) {
		if stage == "before-data-open" {
			cancel()
		}
		if stage == "data-validated" {
			validated++
		}
		if stage == "read-chunk" {
			chunks++
		}
	}}
	result, err := captureLinux(ctx, selected, approval, settings)
	requireNoPartial(t, result, err, context.Canceled)
	if validated != 0 || chunks != 0 {
		t.Fatal("canceled boundary proceeded into data validation/read")
	}
}
