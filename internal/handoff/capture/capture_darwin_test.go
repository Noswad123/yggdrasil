//go:build darwin

package capture

import (
	"context"
	"errors"
	"fmt"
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

func darwinApproved(root RootRef, paths, excluded []string) (Selection, Approval) {
	return Selection{Root: root, Paths: paths, Excluded: excluded}, Approval{
		Approved: true, Root: root, PolicyDigest: strings.Repeat("a", 64),
		Paths: append([]string{}, paths...), Excluded: append([]string{}, excluded...),
	}
}

// Test-only instrumentation of the same engine used by the qualified public API.
// The callback/reduced limits never come from a production request or profile.
func darwinCandidate(ctx context.Context, selected Selection, approval Approval, settings captureSettings) (Result, error) {
	if ctx == nil {
		return Result{}, ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := validateSelection(selected, approval); err != nil {
		return Result{}, err
	}
	return captureNative(ctx, selected, approval, settings)
}

func darwinLimits() captureSettings {
	return captureSettings{fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes}
}

func darwinRequireNative(t *testing.T) {
	t.Helper()
	if os.Getenv("YGG_CAPTURE_NATIVE_TEST") != "1" {
		t.Skip("native owned-fixture candidate tests require YGG_CAPTURE_NATIVE_TEST=1 and operator-verified disk-backed TMPDIR")
	}
}

func darwinMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func darwinNoPartial(t *testing.T, result Result, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("result=%+v error=%v; want zero Result and %v", result, err, want)
	}
	var pathError *os.PathError
	if errors.As(err, &pathError) || err.Error() != want.Error() {
		t.Fatalf("expected generic error, got %v", err)
	}
}

func darwinFixture(t *testing.T, paths []string) (Selection, Approval) {
	t.Helper()
	darwinRequireNative(t)
	base, err := os.MkdirTemp(os.TempDir(), "cap-")
	darwinMust(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Errorf("remove exact owned fixture: %v", err)
		}
	})
	// Only fixture setup resolves /var -> /private/var; never production input.
	physical, err := filepath.EvalSymlinks(base)
	darwinMust(t, err)
	rootPath := filepath.Join(physical, "o", "r")
	darwinMust(t, os.MkdirAll(rootPath, 0700))
	for _, path := range paths {
		darwinWrite(t, rootPath, path, "first\n", 0600)
	}
	root, err := inspectRoot(rootPath)
	darwinMust(t, err)
	return darwinApproved(root, paths, []string{})
}

func darwinWrite(t *testing.T, root, path, text string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	darwinMust(t, os.MkdirAll(filepath.Dir(full), 0700))
	darwinMust(t, os.WriteFile(full, []byte(text), 0600))
	darwinMust(t, os.Chmod(full, mode))
}

func darwinLstat(t *testing.T, path string) nativeState {
	t.Helper()
	var state unix.Stat_t
	darwinMust(t, unix.Lstat(path, &state))
	return darwinState(state)
}

func TestDarwinPublicArchitectureGate(t *testing.T) {
	if platformQualified != (runtime.GOARCH == "arm64") {
		t.Fatal("only natively reviewed Darwin arm64 may enter the public API")
	}
	if platformQualified {
		// Pure rejection paths: no fixture/private root is touched without opt-in.
		if root, err := InspectRoot("relative-source"); root != (RootRef{}) || !errors.Is(err, ErrSelection) {
			t.Fatalf("root validation: %+v %v", root, err)
		}
		result, err := Capture(nil, Selection{}, Approval{})
		darwinNoPartial(t, result, err, ErrSelection)
		return
	}
	// Unqualified architectures must refuse even otherwise valid synthetic input.
	root := RootRef{Path: "/explicit/physical/source", Identity: "1:2"}
	if got, err := InspectRoot(root.Path); got != (RootRef{}) || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("InspectRoot=%+v, %v; want zero root and ErrUnsupported", got, err)
	}
	selected, approval := darwinApproved(root, []string{}, []string{})
	result, err := Capture(context.Background(), selected, approval)
	darwinNoPartial(t, result, err, ErrUnsupported)
}

func TestDarwinCandidateReadOnlySourceAndBinding(t *testing.T) {
	paths := []string{"python/empty.py", "python/main.py", "typescript/main.ts"}
	selected, approval := darwinFixture(t, paths)
	texts := []string{"", "def greet():\n    return 'fixture only'\n", "export const fixture: string = 'only';\n"}
	modes := []os.FileMode{0400, 0500, 0400}
	before := make([]nativeState, len(paths))
	for i, path := range paths {
		darwinWrite(t, selected.Root.Path, path, texts[i], modes[i])
		before[i] = darwinLstat(t, filepath.Join(selected.Root.Path, path))
	}
	t.Cleanup(func() { darwinMust(t, os.Chmod(selected.Root.Path, 0700)) })
	darwinMust(t, os.Chmod(selected.Root.Path, 0500))
	savedSelection, savedApproval := darwinApproved(selected.Root, append([]string{}, paths...), []string{})
	result, err := darwinCandidate(context.Background(), selected, approval, darwinLimits())
	darwinMust(t, err)
	if platformQualified {
		publicRoot, err := InspectRoot(selected.Root.Path)
		darwinMust(t, err)
		if publicRoot != selected.Root {
			t.Fatal("public/private inspected root differ")
		}
		publicResult, err := Capture(context.Background(), selected, approval)
		darwinMust(t, err)
		if !reflect.DeepEqual(publicResult, result) {
			t.Fatal("public capture differs from the reviewed private engine")
		}
	}
	if result.Root != selected.Root || result.PolicyDigest != approval.PolicyDigest || result.Files == nil || len(result.Files) != len(paths) {
		t.Fatalf("result binding/inventory=%+v", result)
	}
	darwinMust(t, handoff.ValidateInventory(result.Files))
	for i, file := range result.Files {
		wantMode := handoff.Regular
		if modes[i]&0111 != 0 {
			wantMode = handoff.Executable
		}
		if file.Path != paths[i] || file.Size != int64(len(texts[i])) || file.Mode != wantMode {
			t.Fatalf("file=%+v; want path=%s mode=%s", file, paths[i], wantMode)
		}
		darwinMust(t, handoff.VerifyContent(file, []byte(texts[i])))
		full := filepath.Join(selected.Root.Path, paths[i])
		if after := darwinLstat(t, full); after != before[i] {
			t.Fatalf("source metadata changed: before=%+v after=%+v", before[i], after)
		}
		data, err := os.ReadFile(full)
		darwinMust(t, err)
		if string(data) != texts[i] {
			t.Fatal("capture modified fixture bytes")
		}
	}
	if !reflect.DeepEqual(selected, savedSelection) || !reflect.DeepEqual(approval, savedApproval) {
		t.Fatal("capture mutated caller-owned inputs")
	}
	selected.Paths[0], approval.Paths[1] = "changed.py", "changed-too.py"
	if result.Files[0].Path != savedSelection.Paths[0] || result.Files[1].Path != savedApproval.Paths[1] {
		t.Fatal("result aliases caller-owned path list")
	}
}

func TestDarwinCandidateEmptyAndSelectedOnly(t *testing.T) {
	selected, _ := darwinFixture(t, []string{"public/main.ts"})
	darwinWrite(t, selected.Root.Path, "private/secret.py", "secret = 'fixture only'\n", 0600)
	private := filepath.Join(selected.Root.Path, "private")
	darwinMust(t, unix.Mkfifo(filepath.Join(private, "blocked.pipe"), 0600))
	t.Cleanup(func() { darwinMust(t, os.Chmod(private, 0700)) })
	darwinMust(t, os.Chmod(private, 0000))
	for _, paths := range [][]string{{}, {"public/main.ts"}} {
		selected, approval := darwinApproved(selected.Root, paths, []string{})
		settings := darwinLimits()
		settings.checkpoint = func(stage string, pass int, path string) {
			if path != "" && path != "public/main.ts" {
				t.Fatalf("unselected path reached checkpoint: %s %s", stage, path)
			}
		}
		result, err := darwinCandidate(context.Background(), selected, approval, settings)
		darwinMust(t, err)
		if result.Root != selected.Root || result.PolicyDigest != approval.PolicyDigest || result.Files == nil || len(result.Files) != len(paths) {
			t.Fatalf("empty/selected-only result=%+v", result)
		}
		if len(paths) != 0 {
			if result.Files[0].Path != paths[0] {
				t.Fatal("unexpected selected file")
			}
			darwinMust(t, handoff.VerifyContent(result.Files[0], []byte("first\n")))
		}
	}
}

func TestDarwinPublicApprovalBeforeIO(t *testing.T) {
	if !platformQualified {
		t.Skip("public API remains unsupported on this unqualified Darwin architecture")
	}
	selected, approved := darwinFixture(t, []string{})
	darwinMust(t, os.Remove(selected.Root.Path))
	for _, kind := range []string{"revoked", "root-binding", "nil-approval-paths", "exclusions"} {
		t.Run(kind, func(t *testing.T) {
			approval := approved
			switch kind {
			case "revoked":
				approval.Approved = false
			case "root-binding":
				approval.Root.Identity += "0"
			case "nil-approval-paths":
				approval.Paths = nil
			case "exclusions":
				approval.Excluded = []string{"private"}
			}
			result, err := Capture(context.Background(), selected, approval)
			darwinNoPartial(t, result, err, handoff.ErrPolicyRefused)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := Capture(ctx, selected, approved)
	darwinNoPartial(t, result, err, context.Canceled)
	result, err = Capture(context.Background(), selected, approved)
	darwinNoPartial(t, result, err, ErrUnsafe)
}

func TestDarwinCandidateApprovalAndExclusionsBeforeIO(t *testing.T) {
	selected, _ := darwinFixture(t, []string{})
	// Removing only our own root makes an incorrect engine call observable.
	darwinMust(t, os.Remove(selected.Root.Path))
	for _, tc := range []struct {
		name string
		edit func(*Selection, *Approval)
		want error
	}{
		{"revoked", func(s *Selection, a *Approval) { a.Approved = false }, handoff.ErrPolicyRefused},
		{"root-path", func(s *Selection, a *Approval) { a.Root.Path += "-other" }, handoff.ErrPolicyRefused},
		{"root-identity", func(s *Selection, a *Approval) { a.Root.Identity = "" }, handoff.ErrPolicyRefused},
		{"paths", func(s *Selection, a *Approval) { a.Paths = []string{"other.ts"} }, handoff.ErrPolicyRefused},
		{"case-spelling", func(s *Selection, a *Approval) { a.Paths = []string{"SELECTED.ts"} }, handoff.ErrPolicyRefused},
		{"nil-approval-paths", func(s *Selection, a *Approval) { a.Paths = nil }, handoff.ErrPolicyRefused},
		{"exclusions", func(s *Selection, a *Approval) { a.Excluded = []string{"different"} }, handoff.ErrPolicyRefused},
		{"nil-approval-exclusions", func(s *Selection, a *Approval) { a.Excluded = nil }, handoff.ErrPolicyRefused},
		{"digest", func(s *Selection, a *Approval) { a.PolicyDigest = strings.Repeat("A", 64) }, handoff.ErrPolicyRefused},
		{"excluded-exact", func(s *Selection, a *Approval) {
			s.Excluded = []string{"selected.ts"}
			a.Excluded = []string{"selected.ts"}
		}, handoff.ErrPolicyRefused},
		{"excluded-child", func(s *Selection, a *Approval) {
			s.Paths = []string{"PRIVATE/main.py"}
			a.Paths = []string{"PRIVATE/main.py"}
		}, handoff.ErrPolicyRefused},
		{"nil-selection", func(s *Selection, a *Approval) { s.Paths = nil }, handoff.ErrInvalidManifest},
		{"nil-exclusions", func(s *Selection, a *Approval) { s.Excluded = nil }, handoff.ErrInvalidManifest},
		{"escape", func(s *Selection, a *Approval) { s.Paths = []string{"../escape.py"}; a.Paths = s.Paths }, handoff.ErrInvalidPath},
		{"bad-identity", func(s *Selection, a *Approval) { s.Root.Identity = "invalid"; a.Root = s.Root }, ErrSelection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, a := darwinApproved(selected.Root, []string{"selected.ts"}, []string{"private"})
			tc.edit(&s, &a)
			checkpoints := 0
			settings := darwinLimits()
			settings.checkpoint = func(string, int, string) { checkpoints++ }
			result, err := darwinCandidate(context.Background(), s, a, settings)
			darwinNoPartial(t, result, err, tc.want)
			if checkpoints != 0 {
				t.Fatal("invalid approval or selection reached engine checkpoints")
			}
		})
	}
}

func TestDarwinCandidateStaticRefusalBeforeDataOpen(t *testing.T) {
	for _, kind := range []string{"missing", "symlink", "directory-symlink", "hardlink", "directory", "fifo", "socket"} {
		t.Run(kind, func(t *testing.T) {
			selected, _ := darwinFixture(t, []string{})
			path := "x.py"
			full := filepath.Join(selected.Root.Path, path)
			switch kind {
			case "symlink":
				darwinWrite(t, selected.Root.Path, "target.py", "first\n", 0600)
				darwinMust(t, os.Symlink("target.py", full))
			case "directory-symlink":
				darwinWrite(t, selected.Root.Path, "physical/main.py", "first\n", 0600)
				darwinMust(t, os.Symlink("physical", filepath.Join(selected.Root.Path, "linked")))
				path = "linked/main.py"
			case "hardlink":
				darwinWrite(t, selected.Root.Path, path, "first\n", 0600)
				darwinMust(t, os.Link(full, full+".link"))
			case "directory":
				darwinMust(t, os.Mkdir(full, 0700))
			case "fifo":
				darwinMust(t, unix.Mkfifo(full, 0600))
			case "socket":
				if len(full) >= 104 {
					t.Skip("owned TMPDIR socket fixture cannot fit Darwin's <104-byte bind path; no chdir or alternate temporary storage")
				}
				fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
				darwinMust(t, err)
				// Bind only: no listener, peer, goroutine, or service.
				bindErr := unix.Bind(fd, &unix.SockaddrUnix{Name: full})
				closeErr := unix.Close(fd)
				darwinMust(t, bindErr)
				darwinMust(t, closeErr)
			}
			selected, approval := darwinApproved(selected.Root, []string{path}, []string{})
			opens, chunks := 0, 0
			settings := darwinLimits()
			settings.checkpoint = func(stage string, pass int, path string) {
				if stage == "before-data-open" {
					opens++
				}
				if stage == "read-chunk" {
					chunks++
				}
			}
			result, err := darwinCandidate(context.Background(), selected, approval, settings)
			darwinNoPartial(t, result, err, ErrUnsafe)
			if opens != 0 || chunks != 0 {
				t.Fatalf("static unsafe leaf reached data-open/read: %d/%d", opens, chunks)
			}
		})
	}
}

func TestDarwinCandidateUnsafePermissionsBeforeDataOpen(t *testing.T) {
	for _, location := range []string{"root", "directory", "file"} {
		for _, mode := range []os.FileMode{0620, 0602, 0600 | os.ModeSetuid, 0600 | os.ModeSetgid, 0600 | os.ModeSticky} {
			t.Run(fmt.Sprintf("%s/%o", location, mode), func(t *testing.T) {
				selected, approval := darwinFixture(t, []string{"src/main.py"})
				full := filepath.Join(selected.Root.Path, "src", "main.py")
				if location == "root" {
					full = selected.Root.Path
				} else if location == "directory" {
					full = filepath.Dir(full)
				}
				if location != "file" {
					mode |= 0100
				}
				t.Cleanup(func() { darwinMust(t, os.Chmod(full, 0700)) })
				darwinMust(t, os.Chmod(full, mode))
				info, err := os.Lstat(full)
				darwinMust(t, err)
				mask := os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky
				if info.Mode()&mask != mode&mask {
					t.Skipf("fixture filesystem did not retain requested special/permission bits: got %v want %v", info.Mode(), mode)
				}
				opens := 0
				settings := darwinLimits()
				settings.checkpoint = func(stage string, pass int, path string) {
					if stage == "before-data-open" {
						opens++
					}
				}
				result, err := darwinCandidate(context.Background(), selected, approval, settings)
				darwinNoPartial(t, result, err, ErrUnsafe)
				if opens != 0 {
					t.Fatal("unsafe permissions reached data-open checkpoint")
				}
			})
		}
	}
}

func TestDarwinCandidateSparseStatLimit(t *testing.T) {
	selected, approval := darwinFixture(t, []string{"large.py"})
	full := filepath.Join(selected.Root.Path, "large.py")
	size := int64(handoff.MaxFileBytes) + 1
	if size <= 64<<20 {
		t.Fatal("test requires a sparse file larger than 64 MiB")
	}
	// Truncate creates a sparse fixture without a size-proportional data buffer.
	darwinMust(t, os.Truncate(full, size))
	checkpoints := map[string]int{}
	settings := darwinLimits()
	settings.checkpoint = func(stage string, pass int, path string) { checkpoints[stage]++ }
	result, err := darwinCandidate(context.Background(), selected, approval, settings)
	darwinNoPartial(t, result, err, handoff.ErrLimitExceeded)
	if checkpoints["root-open"] != 1 || checkpoints["before-read"] != 0 || checkpoints["before-data-open"] != 0 || checkpoints["read-chunk"] != 0 {
		t.Fatalf("oversize refusal did not precede read/data-open: %v", checkpoints)
	}
	if state := darwinLstat(t, full); state.size != size {
		t.Fatal("capture changed sparse fixture size")
	}
}

func TestDarwinCandidateOpenedRegularReplacementBeforeBytes(t *testing.T) {
	selected, approval := darwinFixture(t, []string{"src/main.py"})
	opens, validated, chunks := 0, 0, 0
	settings := darwinLimits()
	settings.checkpoint = func(stage string, pass int, path string) {
		switch stage {
		case "before-data-open":
			opens++
			if pass != 1 || opens != 1 {
				t.Fatal("unexpected second data-open")
			}
			full := filepath.Join(selected.Root.Path, path)
			before := darwinLstat(t, full)
			darwinMust(t, os.Rename(full, full+".old"))
			darwinWrite(t, selected.Root.Path, path, "first\n", 0600)
			mtime := time.Unix(before.mtime.sec, before.mtime.nsec)
			darwinMust(t, os.Chtimes(full, mtime, mtime))
			if after := darwinLstat(t, full); after.ino == before.ino {
				t.Fatal("replacement did not change leaf identity")
			}
		case "data-validated":
			validated++
		case "read-chunk":
			chunks++
		}
	}
	result, err := darwinCandidate(context.Background(), selected, approval, settings)
	darwinNoPartial(t, result, err, ErrChanged)
	if opens != 1 || validated != 0 || chunks != 0 {
		t.Fatalf("opened-fd mismatch must precede all reads: opens=%d validated=%d chunks=%d", opens, validated, chunks)
	}
}

func TestDarwinCandidateDeterministicDrift(t *testing.T) {
	for _, kind := range []string{"same-size", "growth", "truncate", "mode", "hardlink", "leaf-replace", "directory-replace", "directory-symlink", "root-replace", "ancestor-replace", "second-pass", "earlier-file", "final-sweep"} {
		t.Run(kind, func(t *testing.T) {
			selected, approval := darwinFixture(t, []string{"src/a.py", "src/b.ts"})
			changed := false
			settings := darwinLimits()
			settings.checkpoint = func(stage string, pass int, path string) {
				if changed {
					return
				}
				trigger := stage == "after-read" && pass == 1 && path == "src/a.py"
				switch kind {
				case "root-replace", "ancestor-replace":
					trigger = stage == "root-open"
				case "leaf-replace", "directory-replace", "directory-symlink":
					trigger = stage == "before-read" && pass == 1
				case "second-pass":
					trigger = stage == "before-read" && pass == 2
				case "earlier-file":
					trigger = stage == "before-read" && pass == 1 && path == "src/b.ts"
				case "final-sweep":
					trigger = stage == "after-pass" && pass == 2
				}
				if !trigger {
					return
				}
				changed = true
				full := filepath.Join(selected.Root.Path, "src", "a.py")
				switch kind {
				case "same-size", "second-pass", "earlier-file", "final-sweep":
					before := darwinLstat(t, full)
					darwinMust(t, os.WriteFile(full, []byte("other\n"), 0600))
					// Explicit time drift avoids dependence on filesystem clock granularity.
					mtime := time.Unix(before.mtime.sec+1, before.mtime.nsec)
					darwinMust(t, os.Chtimes(full, mtime, mtime))
				case "growth":
					darwinMust(t, os.WriteFile(full, []byte("more data\n"), 0600))
				case "truncate":
					darwinMust(t, os.Truncate(full, 1))
				case "mode":
					darwinMust(t, os.Chmod(full, 0700))
				case "hardlink":
					darwinMust(t, os.Link(full, full+".link"))
				case "leaf-replace":
					darwinMust(t, os.Rename(full, full+".old"))
					darwinWrite(t, selected.Root.Path, "src/a.py", "first\n", 0600)
				case "directory-replace":
					dir := filepath.Dir(full)
					before := darwinLstat(t, full)
					darwinMust(t, os.Rename(dir, dir+"-old"))
					darwinMust(t, os.Mkdir(dir, 0700))
					darwinMust(t, os.Rename(filepath.Join(dir+"-old", "a.py"), full))
					if after := darwinLstat(t, full); after.dev != before.dev || after.ino != before.ino {
						t.Fatal("directory replacement must preserve original leaf node")
					}
				case "directory-symlink":
					dir := filepath.Dir(full)
					darwinMust(t, os.Rename(dir, dir+"-old"))
					darwinMust(t, os.Symlink(dir+"-old", dir))
				case "root-replace":
					darwinMust(t, os.Rename(selected.Root.Path, selected.Root.Path+"-old"))
					darwinMust(t, os.Mkdir(selected.Root.Path, 0700))
					darwinMust(t, os.Rename(filepath.Join(selected.Root.Path+"-old", "src"), filepath.Join(selected.Root.Path, "src")))
				case "ancestor-replace":
					parent := filepath.Dir(selected.Root.Path)
					darwinMust(t, os.Rename(parent, parent+"-old"))
					darwinMust(t, os.Mkdir(parent, 0700))
					darwinMust(t, os.Rename(filepath.Join(parent+"-old", "r"), selected.Root.Path))
					fresh, err := inspectRoot(selected.Root.Path)
					darwinMust(t, err)
					if fresh != selected.Root {
						t.Fatal("ancestor replacement must preserve original root identity")
					}
				}
			}
			result, err := darwinCandidate(context.Background(), selected, approval, settings)
			if !changed {
				t.Fatal("mutation checkpoint not reached")
			}
			darwinNoPartial(t, result, err, ErrChanged)
		})
	}
}

func TestDarwinCandidateReadsHeldDescriptor(t *testing.T) {
	selected, approval := darwinFixture(t, []string{"main.py"})
	chunks, completed := 0, 0
	replaced := false
	settings := darwinLimits()
	settings.checkpoint = func(stage string, pass int, path string) {
		if stage == "data-validated" && !replaced {
			replaced = true
			full := filepath.Join(selected.Root.Path, path)
			darwinMust(t, os.Rename(full, full+".old"))
			// A pathname reopen would read zero chunks, not the original six bytes.
			darwinWrite(t, selected.Root.Path, path, "", 0600)
		}
		if stage == "read-chunk" {
			chunks++
		}
		if stage == "after-read" {
			completed++
		}
	}
	result, err := darwinCandidate(context.Background(), selected, approval, settings)
	darwinNoPartial(t, result, err, ErrChanged)
	if !replaced || chunks != 1 || completed != 1 {
		t.Fatalf("read did not use held original descriptor: replaced=%v chunks=%d completed=%d", replaced, chunks, completed)
	}
}

func TestDarwinCandidateTwoFullPassesAndBounds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		file, total int64
		want        error
	}{
		{"exact", 6, 12, nil},
		{"file-plus-one", 5, 12, handoff.ErrLimitExceeded},
		{"total-plus-one", 6, 11, handoff.ErrLimitExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, approval := darwinFixture(t, []string{"a.py", "b.ts"})
			reads, chunks := map[int]map[string]int{1: {}, 2: {}}, map[int]map[string]int{1: {}, 2: {}}
			passes := map[int]int{}
			settings := captureSettings{fileBytes: tc.file, totalBytes: tc.total, checkpoint: func(stage string, pass int, path string) {
				if stage == "after-read" {
					reads[pass][path]++
				}
				if stage == "read-chunk" {
					chunks[pass][path]++
				}
				if stage == "after-pass" {
					passes[pass]++
				}
			}}
			result, err := darwinCandidate(context.Background(), selected, approval, settings)
			if tc.want != nil {
				darwinNoPartial(t, result, err, tc.want)
				return
			}
			darwinMust(t, err)
			if len(result.Files) != 2 {
				t.Fatalf("inventory=%+v", result)
			}
			for pass := 1; pass <= 2; pass++ {
				if passes[pass] != 1 {
					t.Fatalf("pass checkpoints=%v", passes)
				}
				for _, path := range selected.Paths {
					if reads[pass][path] != 1 || chunks[pass][path] != 1 {
						t.Fatalf("not two full tiny-file passes: reads=%v chunks=%v", reads, chunks)
					}
				}
			}
			for _, file := range result.Files {
				darwinMust(t, handoff.VerifyContent(file, []byte("first\n")))
			}
		})
	}
}

func TestDarwinCandidateCancellation(t *testing.T) {
	for _, stage := range []string{"pre-canceled", "root-open", "before-read", "before-data-open", "data-validated", "read-chunk", "after-read", "after-pass"} {
		t.Run(stage, func(t *testing.T) {
			selected, approval := darwinFixture(t, []string{"src/main.py"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			triggered := stage == "pre-canceled"
			if triggered {
				cancel()
			}
			settings := darwinLimits()
			settings.checkpoint = func(current string, pass int, path string) {
				if current == stage {
					triggered = true
					cancel()
				}
			}
			result, err := darwinCandidate(ctx, selected, approval, settings)
			darwinNoPartial(t, result, err, context.Canceled)
			if !triggered {
				t.Fatal("cancellation checkpoint not reached")
			}
		})
	}
}

func TestDarwinCandidateDescriptorCleanup(t *testing.T) {
	selected, approval := darwinFixture(t, []string{"src/main.py"})
	settings := darwinLimits()
	// Warm up the engine and descriptor enumeration before measuring this process.
	_, err := darwinCandidate(context.Background(), selected, approval, settings)
	darwinMust(t, err)
	count := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skipf("own-process /dev/fd unavailable; descriptor cleanup not measured: %v", err)
		}
		return len(entries)
	}
	_ = count()
	before := count()
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		settings.checkpoint = func(stage string, pass int, path string) {
			if stage == "read-chunk" {
				cancel()
			}
		}
		result, err := darwinCandidate(ctx, selected, approval, settings)
		cancel()
		darwinNoPartial(t, result, err, context.Canceled)
	}
	if after := count(); after != before {
		t.Fatalf("own-process descriptor count changed: %d -> %d", before, after)
	}
}

func TestDarwinFileStateIncludesAllNativeMetadata(t *testing.T) {
	// Pure metadata coverage is not a claim of dynamic UID/GID mutation coverage.
	base := nativeState{dev: 1, ino: 2, links: 1, size: 6,
		mode: unix.S_IFREG | 0600, uid: uint32(os.Geteuid()), gid: uint32(os.Getegid()),
		mtime: timestamp{sec: 10, nsec: 20}, ctime: timestamp{sec: 30, nsec: 40}}
	want := fileState{dev: base.dev, ino: base.ino, links: base.links, size: base.size,
		mode: base.mode, uid: base.uid, gid: base.gid, mtime: base.mtime, ctime: base.ctime}
	got, err := leafState(base, base.dev)
	if err != nil || got != want {
		t.Fatalf("leafState=%+v, %v; want %+v", got, err, want)
	}
	for _, tc := range []struct {
		name   string
		edit   func(*nativeState)
		unsafe bool
	}{
		{"device", func(s *nativeState) { s.dev++ }, true},
		{"inode", func(s *nativeState) { s.ino++ }, false},
		{"links", func(s *nativeState) { s.links++ }, true},
		{"size", func(s *nativeState) { s.size++ }, false},
		{"mode", func(s *nativeState) { s.mode |= 0100 }, false},
		{"type", func(s *nativeState) { s.mode = unix.S_IFIFO | 0600 }, true},
		{"uid", func(s *nativeState) { s.uid++ }, true},
		{"gid", func(s *nativeState) { s.gid++ }, false},
		{"mtime-sec", func(s *nativeState) { s.mtime.sec++ }, false},
		{"mtime-nsec", func(s *nativeState) { s.mtime.nsec++ }, false},
		{"ctime-sec", func(s *nativeState) { s.ctime.sec++ }, false},
		{"ctime-nsec", func(s *nativeState) { s.ctime.nsec++ }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.edit(&changed)
			current, err := leafState(changed, base.dev)
			if tc.unsafe {
				if !errors.Is(err, ErrUnsafe) || current != (fileState{}) {
					t.Fatalf("unsafe state=%+v err=%v", current, err)
				}
			} else if err != nil || current == want {
				t.Fatalf("metadata change omitted from fileState equality: %+v %v", current, err)
			}
		})
	}
}

func TestDarwinCandidateClosedDescriptorIOIsGeneric(t *testing.T) {
	selected, _ := darwinFixture(t, []string{"main.py"})
	file, err := os.Open(filepath.Join(selected.Root.Path, "main.py"))
	darwinMust(t, err)
	darwinMust(t, file.Close())
	state, err := stat(file)
	if state != (nativeState{}) || !errors.Is(err, ErrIO) || err.Error() != ErrIO.Error() {
		t.Fatalf("closed descriptor stat=%+v %v; want zero metadata and generic ErrIO", state, err)
	}
}
