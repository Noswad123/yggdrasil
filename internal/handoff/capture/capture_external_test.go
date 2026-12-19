//go:build linux

package capture_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

const policyDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func fixtureRoot(t *testing.T) capture.RootRef {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := capture.InspectRoot(path)
	if err != nil {
		t.Fatalf("InspectRoot: %v", err)
	}
	return root
}

func writeFixture(t *testing.T, root, path, text string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
}

func approved(root capture.RootRef, paths, excluded []string) (capture.Selection, capture.Approval) {
	return capture.Selection{Root: root, Paths: paths, Excluded: excluded}, capture.Approval{
		Approved: true, Root: root, PolicyDigest: policyDigest,
		Paths: append([]string{}, paths...), Excluded: append([]string{}, excluded...),
	}
}

func requireFailure(t *testing.T, selected capture.Selection, approval capture.Approval, want error) {
	t.Helper()
	result, err := capture.Capture(context.Background(), selected, approval)
	if !errors.Is(err, want) {
		t.Fatalf("Capture error = %v; want %v", err, want)
	}
	if !reflect.DeepEqual(result, capture.Result{}) {
		t.Fatalf("failure returned partial result: %+v", result)
	}
	// Error chains must not reveal absolute roots or any caller-supplied path.
	values := append([]string{selected.Root.Path, approval.Root.Path}, selected.Paths...)
	values = append(values, selected.Excluded...)
	values = append(values, approval.Paths...)
	values = append(values, approval.Excluded...)
	for current := err; current != nil; current = errors.Unwrap(current) {
		var pathError *os.PathError
		if errors.As(current, &pathError) {
			t.Fatal("capture exposed a filesystem PathError")
		}
		for _, value := range values {
			if value != "" && strings.Contains(current.Error(), value) {
				t.Fatalf("capture error exposed a caller path: %q", current.Error())
			}
		}
	}
}

func TestInspectRootMetadataIdentity(t *testing.T) {
	root := fixtureRoot(t)
	info, err := os.Lstat(root.Path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("missing Linux stat metadata")
	}
	if root.Path != filepath.Clean(root.Path) || !filepath.IsAbs(root.Path) {
		t.Fatal("InspectRoot did not preserve canonical absolute path")
	}
	want := fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
	if root.Identity != want {
		t.Fatalf("identity = %q; want dev:ino %q", root.Identity, want)
	}
	// Inspection is metadata-only even when a child cannot safely be opened.
	if err := syscall.Mkfifo(filepath.Join(root.Path, "unselected.pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	again, err := capture.InspectRoot(root.Path)
	if err != nil || again != root {
		t.Fatalf("inspection with FIFO child = %+v, %v", again, err)
	}
}

func TestCaptureTinySourceLayouts(t *testing.T) {
	root := fixtureRoot(t)
	fixtures := []struct {
		path string
		text string
		mode os.FileMode
		want string
	}{
		{"python/app/__init__.py", "", 0400, handoff.Regular},
		{"python/app/main.py", "def greet():\n    return 'fixture only'\n", 0500, handoff.Executable},
		{"typescript/package.json", "{\"private\":true}\n", 0400, handoff.Regular},
		{"typescript/src/main.ts", "export const greeting: string = 'fixture only';\n", 0400, handoff.Regular},
	}
	paths := make([]string, 0, len(fixtures))
	before := make([]os.FileInfo, len(fixtures))
	for i, f := range fixtures {
		writeFixture(t, root.Path, f.path, f.text, f.mode)
		paths = append(paths, f.path)
		var err error
		before[i], err = os.Lstat(filepath.Join(root.Path, f.path))
		if err != nil {
			t.Fatal(err)
		}
	}
	selected, approval := approved(root, paths, []string{"private"})
	savedSelection, savedApproval := approved(root, append([]string{}, paths...), []string{"private"})
	result, err := capture.Capture(context.Background(), selected, approval)
	if err != nil {
		t.Fatal(err)
	}
	if result.Root != root || result.PolicyDigest != policyDigest {
		t.Fatalf("result binding = %+v", result)
	}
	if result.Files == nil || len(result.Files) != len(fixtures) {
		t.Fatalf("files = %+v", result.Files)
	}
	for i, f := range fixtures {
		file := result.Files[i]
		if file.Path != f.path || file.Mode != f.want || file.Size != int64(len(f.text)) {
			t.Fatalf("file metadata = %+v; fixture = %+v", file, f)
		}
		if err := handoff.VerifyContent(file, []byte(f.text)); err != nil {
			t.Fatalf("VerifyContent(%q): %v", f.path, err)
		}
		full := filepath.Join(root.Path, f.path)
		after, err := os.Lstat(full)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, []byte(f.text)) || !os.SameFile(before[i], after) || before[i].Mode() != after.Mode() || !before[i].ModTime().Equal(after.ModTime()) {
			t.Fatalf("source %q changed", f.path)
		}
	}
	if !reflect.DeepEqual(selected, savedSelection) || !reflect.DeepEqual(approval, savedApproval) {
		t.Fatal("Capture mutated caller-owned inputs")
	}
	if err := handoff.ValidateInventory(result.Files); err != nil {
		t.Fatalf("returned inventory: %v", err)
	}
}

func TestCaptureEmptyAndSelectedOnly(t *testing.T) {
	root := fixtureRoot(t)
	writeFixture(t, root.Path, "public/main.ts", "export {};\n", 0400)
	writeFixture(t, root.Path, "private/secret.py", "secret = 'not selected'\n", 0600)
	private := filepath.Join(root.Path, "private")
	if err := syscall.Mkfifo(filepath.Join(private, "blocked.pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(private, 0700); err != nil {
			t.Errorf("restore private directory: %v", err)
		}
	})
	if err := os.Chmod(private, 0000); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{{}, {"public/main.ts"}} {
		selected, approval := approved(root, paths, []string{})
		result, err := capture.Capture(context.Background(), selected, approval)
		if err != nil {
			t.Fatal(err)
		}
		if result.Root != root || result.PolicyDigest != policyDigest || result.Files == nil || len(result.Files) != len(paths) {
			t.Fatalf("selected-only result = %+v", result)
		}
		if len(paths) != 0 {
			if result.Files[0].Path != paths[0] {
				t.Fatalf("unexpected selected path: %+v", result.Files)
			}
			if err := handoff.VerifyContent(result.Files[0], []byte("export {};\n")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestCaptureContext(t *testing.T) {
	root := fixtureRoot(t)
	selected, approval := approved(root, []string{}, []string{})
	result, err := capture.Capture(nil, selected, approval)
	if !errors.Is(err, capture.ErrSelection) || !reflect.DeepEqual(result, capture.Result{}) {
		t.Fatalf("nil context = %+v, %v", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err = capture.Capture(ctx, selected, approval)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(result, capture.Result{}) {
		t.Fatalf("canceled context = %+v, %v", result, err)
	}
}

func TestCaptureInvalidExplicitListsBeforeSourceAccess(t *testing.T) {
	root := fixtureRoot(t)
	if err := os.Remove(root.Path); err != nil {
		t.Fatal(err)
	}
	tooMany := make([]string, handoff.MaxFiles+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("entry-%05d.ts", i)
	}
	cases := []struct {
		name  string
		paths []string
		want  error
	}{
		{"nil", nil, handoff.ErrInvalidManifest},
		{"count", tooMany, handoff.ErrLimitExceeded},
		{"duplicate", []string{"same.ts", "same.ts"}, handoff.ErrInvalidPath},
		{"unsorted", []string{"z.ts", "a.ts"}, handoff.ErrInvalidPath},
		{"case-collision", []string{"A.ts", "a.ts"}, handoff.ErrInvalidPath},
		{"nfc-collision", []string{"cafe\u0301.py", "caf\u00e9.py"}, handoff.ErrInvalidPath},
		{"overlap", []string{"src", "src/main.ts"}, handoff.ErrInvalidPath},
		{"case-overlap", []string{"SRC", "src/main.ts"}, handoff.ErrInvalidPath},
		{"escape", []string{"../redacted-secret.ts"}, handoff.ErrInvalidPath},
		{"absolute", []string{"/redacted-secret.ts"}, handoff.ErrInvalidPath},
		{"empty", []string{""}, handoff.ErrInvalidPath},
		{"dot", []string{"src/./redacted.ts"}, handoff.ErrInvalidPath},
		{"double-slash", []string{"src//redacted.ts"}, handoff.ErrInvalidPath},
		{"backslash", []string{"src\\redacted.ts"}, handoff.ErrInvalidPath},
		{"control", []string{"redacted\n.ts"}, handoff.ErrInvalidPath},
		{"format-control", []string{"redacted\u200b.ts"}, handoff.ErrInvalidPath},
		{"invalid-utf8", []string{"redacted\xff.ts"}, handoff.ErrInvalidPath},
		{"reserved", []string{"CON.py"}, handoff.ErrInvalidPath},
		{"git", []string{".GIT/config"}, handoff.ErrInvalidPath},
		{"trailing-dot", []string{"redacted."}, handoff.ErrInvalidPath},
		{"trailing-space", []string{"redacted "}, handoff.ErrInvalidPath},
		{"long-component", []string{strings.Repeat("x", handoff.MaxComponentBytes+1)}, handoff.ErrLimitExceeded},
		{"long-path", []string{strings.Repeat("x", handoff.MaxPathBytes+1)}, handoff.ErrLimitExceeded},
		{"deep-path", []string{strings.Repeat("d/", handoff.MaxPathDepth) + "file.ts"}, handoff.ErrLimitExceeded},
	}
	for _, tc := range cases {
		for _, exclusions := range []bool{false, true} {
			name := tc.name + "/selection"
			if exclusions {
				name = tc.name + "/exclusions"
			}
			t.Run(name, func(t *testing.T) {
				selected, approval := approved(root, []string{}, []string{})
				if exclusions {
					selected.Excluded, approval.Excluded = tc.paths, tc.paths
				} else {
					selected.Paths, approval.Paths = tc.paths, tc.paths
				}
				requireFailure(t, selected, approval, tc.want)
			})
		}
	}
}

func TestCaptureApprovalBindingBeforeSourceAccess(t *testing.T) {
	root := fixtureRoot(t)
	if err := os.Remove(root.Path); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		edit func(*capture.Approval)
	}{
		{"revoked", func(a *capture.Approval) { a.Approved = false }},
		{"root-path", func(a *capture.Approval) { a.Root.Path += "-other" }},
		{"root-identity", func(a *capture.Approval) { a.Root.Identity += "0" }},
		{"nil-paths", func(a *capture.Approval) { a.Paths = nil }},
		{"missing-path", func(a *capture.Approval) { a.Paths = []string{} }},
		{"extra-path", func(a *capture.Approval) { a.Paths = []string{"extra.ts", "selected.ts"} }},
		{"case-path", func(a *capture.Approval) { a.Paths = []string{"SELECTED.ts"} }},
		{"unsorted-paths", func(a *capture.Approval) { a.Paths = []string{"selected.ts", "extra.ts"} }},
		{"nil-exclusions", func(a *capture.Approval) { a.Excluded = nil }},
		{"missing-exclusion", func(a *capture.Approval) { a.Excluded = []string{} }},
		{"different-exclusion", func(a *capture.Approval) { a.Excluded = []string{"other-private"} }},
		{"empty-digest", func(a *capture.Approval) { a.PolicyDigest = "" }},
		{"short-digest", func(a *capture.Approval) { a.PolicyDigest = strings.Repeat("a", 63) }},
		{"long-digest", func(a *capture.Approval) { a.PolicyDigest = strings.Repeat("a", 65) }},
		{"uppercase-digest", func(a *capture.Approval) { a.PolicyDigest = strings.Repeat("A", 64) }},
		{"nonhex-digest", func(a *capture.Approval) { a.PolicyDigest = strings.Repeat("g", 64) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selected, approval := approved(root, []string{"selected.ts"}, []string{"private"})
			tc.edit(&approval)
			requireFailure(t, selected, approval, handoff.ErrPolicyRefused)
		})
	}
	t.Run("nil-approval-empty-selection", func(t *testing.T) {
		selected, approval := approved(root, []string{}, []string{})
		approval.Paths = nil
		requireFailure(t, selected, approval, handoff.ErrPolicyRefused)
	})
	t.Run("nil-approval-empty-exclusions", func(t *testing.T) {
		selected, approval := approved(root, []string{}, []string{})
		approval.Excluded = nil
		requireFailure(t, selected, approval, handoff.ErrPolicyRefused)
	})
	t.Run("exact-unicode-spelling", func(t *testing.T) {
		selected, approval := approved(root, []string{"caf\u00e9.py"}, []string{})
		approval.Paths = []string{"cafe\u0301.py"}
		requireFailure(t, selected, approval, handoff.ErrPolicyRefused)
	})
}

func TestCaptureExclusionComponentMatching(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     string
		excluded string
		refused  bool
	}{
		{"exact", "private", "private", true},
		{"child", "private/main.py", "private", true},
		{"case", "PRIVATE/main.py", "private", true},
		{"nfc", "cafe\u0301/main.py", "caf\u00e9", true},
		{"unicode-fold", "Stra\u00dfe/main.py", "STRASSE", true},
		{"boundary", "private-other/main.py", "private", false},
		{"reverse-prefix", "private", "private-other", false},
		{"nested-boundary", "src/private-other/main.py", "src/private", false},
		{"nfc-boundary", "cafe\u0309/main.py", "caf\u00e9", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixtureRoot(t)
			selected, approval := approved(root, []string{tc.path}, []string{tc.excluded})
			if tc.refused {
				// An absent root proves policy refusal precedes source lookup.
				if err := os.Remove(root.Path); err != nil {
					t.Fatal(err)
				}
				requireFailure(t, selected, approval, handoff.ErrPolicyRefused)
				return
			}
			writeFixture(t, root.Path, tc.path, "fixture = True\n", 0400)
			result, err := capture.Capture(context.Background(), selected, approval)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Files) != 1 || result.Files[0].Path != tc.path {
				t.Fatalf("portable spelling not preserved: %+v", result)
			}
			if err := handoff.VerifyContent(result.Files[0], []byte("fixture = True\n")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInspectRootRejectsNoncanonicalPaths(t *testing.T) {
	root := fixtureRoot(t)
	for _, path := range []string{"", ".", "/", "relative-root", root.Path + "/", root.Path + "/.", root.Path + "/../redacted-root", root.Path + "/.git", root.Path + "/.GiT/nested"} {
		got, err := capture.InspectRoot(path)
		if !errors.Is(err, capture.ErrSelection) || got != (capture.RootRef{}) {
			t.Fatalf("noncanonical root accepted: %+v, %v", got, err)
		}
		if path != "" && strings.Contains(err.Error(), path) {
			t.Fatal("InspectRoot exposed a raw path")
		}
	}
}

func TestCaptureInvalidRootReferenceBeforeSourceAccess(t *testing.T) {
	root := fixtureRoot(t)
	if err := os.Remove(root.Path); err != nil {
		t.Fatal(err)
	}
	for _, identity := range []string{"", "not-an-identity", "A:1", "1", "1:2:3", strings.Repeat("a", 17) + ":1"} {
		invalid := root
		invalid.Identity = identity
		selected, approval := approved(invalid, []string{}, []string{})
		requireFailure(t, selected, approval, capture.ErrSelection)
	}
	invalid := root
	invalid.Path += "/."
	selected, approval := approved(invalid, []string{}, []string{})
	requireFailure(t, selected, approval, capture.ErrSelection)
}

func TestInspectRootRejectsNondirectoriesAndMissingPaths(t *testing.T) {
	root := fixtureRoot(t)
	writeFixture(t, root.Path, "regular.py", "value = 1\n", 0400)
	if err := syscall.Mkfifo(filepath.Join(root.Path, "metadata-only.pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"regular.py", "metadata-only.pipe", "redacted-missing-root"} {
		path := filepath.Join(root.Path, name)
		got, err := capture.InspectRoot(path)
		if !errors.Is(err, capture.ErrUnsafe) || got != (capture.RootRef{}) {
			t.Fatalf("InspectRoot nondirectory/missing = %+v, %v", got, err)
		}
		if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), name) {
			t.Fatal("InspectRoot exposed a source path")
		}
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			t.Fatal("InspectRoot exposed a filesystem PathError")
		}
	}
}

func TestCaptureSymlinks(t *testing.T) {
	for _, kind := range []string{"root", "ancestor", "intermediate", "leaf"} {
		t.Run(kind, func(t *testing.T) {
			root := fixtureRoot(t)
			writeFixture(t, root.Path, "physical/main.py", "value = 1\n", 0400)
			path := "physical/main.py"
			var link, target string
			switch kind {
			case "root":
				link, target = filepath.Join(root.Path, "root-link"), filepath.Join(root.Path, "physical")
			case "ancestor":
				if err := os.Mkdir(filepath.Join(root.Path, "physical", "nested"), 0700); err != nil {
					t.Fatal(err)
				}
				link, target = filepath.Join(root.Path, "ancestor-link"), filepath.Join(root.Path, "physical")
			case "intermediate":
				link, target = filepath.Join(root.Path, "linked-dir"), filepath.Join(root.Path, "physical")
				path = "linked-dir/main.py"
			case "leaf":
				link, target = filepath.Join(root.Path, "linked.py"), filepath.Join(root.Path, "physical", "main.py")
				path = "linked.py"
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if kind == "root" || kind == "ancestor" {
				candidate := link
				physical := target
				if kind == "ancestor" {
					candidate = filepath.Join(link, "nested")
					physical = filepath.Join(target, "nested")
				}
				got, err := capture.InspectRoot(candidate)
				if !errors.Is(err, capture.ErrUnsafe) || got != (capture.RootRef{}) {
					t.Fatalf("symlink InspectRoot = %+v, %v", got, err)
				}
				if strings.Contains(err.Error(), candidate) {
					t.Fatal("InspectRoot exposed symlink path")
				}
				physicalRoot, err := capture.InspectRoot(physical)
				if err != nil {
					t.Fatal(err)
				}
				physicalRoot.Path = candidate
				selected, approval := approved(physicalRoot, []string{}, []string{})
				requireFailure(t, selected, approval, capture.ErrUnsafe)
				return
			}
			selected, approval := approved(root, []string{path}, []string{})
			requireFailure(t, selected, approval, capture.ErrUnsafe)
		})
	}
}

func TestCaptureUnsafeFileKindsAndMissingPaths(t *testing.T) {
	for _, kind := range []string{"missing", "missing-intermediate", "directory", "fifo", "hardlink", "socket"} {
		t.Run(kind, func(t *testing.T) {
			root := fixtureRoot(t)
			path := "redacted-selected.py"
			full := filepath.Join(root.Path, path)
			switch kind {
			case "missing":
			case "missing-intermediate":
				path = "redacted-absent/main.py"
			case "directory":
				if err := os.Mkdir(full, 0700); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := syscall.Mkfifo(full, 0600); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				writeFixture(t, root.Path, path, "value = 1\n", 0400)
				if err := os.Link(full, filepath.Join(root.Path, "other-link.py")); err != nil {
					t.Fatal(err)
				}
			case "socket":
				// Bind only: no listener, service, goroutine or external endpoint.
				// Use our held fixture descriptor so long test names do not turn
				// this into a skipped Unix-socket pathname-limit case.
				dir, err := os.Open(root.Path)
				if err != nil {
					t.Fatal(err)
				}
				defer dir.Close()
				fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
				bindErr := syscall.Bind(fd, &syscall.SockaddrUnix{Name: fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), path)})
				closeErr := syscall.Close(fd)
				if bindErr != nil {
					t.Fatal(bindErr)
				}
				if closeErr != nil {
					t.Fatal(closeErr)
				}
			}
			selected, approval := approved(root, []string{path}, []string{})
			requireFailure(t, selected, approval, capture.ErrUnsafe)
		})
	}
}

func TestCaptureUnsafePermissions(t *testing.T) {
	for _, location := range []string{"root", "directory", "file"} {
		for _, mode := range []os.FileMode{0620, 0602, 0600 | os.ModeSetuid, 0600 | os.ModeSetgid, 0600 | os.ModeSticky} {
			// Directory special-bit policy is not part of the file-mode contract.
			if location != "file" && mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
				continue
			}
			t.Run(fmt.Sprintf("%s/%o", location, mode), func(t *testing.T) {
				root := fixtureRoot(t)
				writeFixture(t, root.Path, "src/main.py", "value = 1\n", 0400)
				full := filepath.Join(root.Path, "src", "main.py")
				chmodMode := mode
				if location == "root" {
					full = root.Path
					chmodMode |= 0100
				} else if location == "directory" {
					full = filepath.Dir(full)
					chmodMode |= 0100
				}
				t.Cleanup(func() {
					if err := os.Chmod(full, 0700); err != nil {
						t.Errorf("restore fixture permissions: %v", err)
					}
				})
				if err := os.Chmod(full, chmodMode); err != nil {
					t.Fatal(err)
				}
				info, err := os.Lstat(full)
				if err != nil {
					t.Fatal(err)
				}
				mask := os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky
				if info.Mode()&mask != chmodMode&mask {
					t.Fatalf("filesystem did not retain requested mode: %v", info.Mode())
				}
				selected, approval := approved(root, []string{"src/main.py"}, []string{})
				requireFailure(t, selected, approval, capture.ErrUnsafe)
			})
		}
	}
}

func TestCaptureAnyExecuteBitAndReadOnlyRoot(t *testing.T) {
	for _, mode := range []os.FileMode{0400, 0500, 0410, 0401} {
		t.Run(fmt.Sprintf("%o", mode), func(t *testing.T) {
			root := fixtureRoot(t)
			writeFixture(t, root.Path, "main.py", "value = 1\n", mode)
			t.Cleanup(func() {
				if err := os.Chmod(root.Path, 0700); err != nil {
					t.Errorf("restore read-only root: %v", err)
				}
			})
			if err := os.Chmod(root.Path, 0500); err != nil {
				t.Fatal(err)
			}
			selected, approval := approved(root, []string{"main.py"}, []string{})
			result, err := capture.Capture(context.Background(), selected, approval)
			if err != nil {
				t.Fatal(err)
			}
			want := handoff.Regular
			if mode&0111 != 0 {
				want = handoff.Executable
			}
			if len(result.Files) != 1 || result.Files[0].Mode != want {
				t.Fatalf("mode mapping = %+v; want %s", result.Files, want)
			}
			if err := handoff.VerifyContent(result.Files[0], []byte("value = 1\n")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCaptureRejectsForeignOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing fixture ownership requires euid 0")
	}
	for _, location := range []string{"root", "directory", "file"} {
		t.Run(location, func(t *testing.T) {
			root := fixtureRoot(t)
			writeFixture(t, root.Path, "src/main.py", "value = 1\n", 0400)
			full := filepath.Join(root.Path, "src", "main.py")
			if location == "root" {
				full = root.Path
			} else if location == "directory" {
				full = filepath.Dir(full)
			}
			if err := os.Chown(full, 1, -1); err != nil {
				if errors.Is(err, syscall.EPERM) {
					t.Skip("fixture filesystem disallows ownership changes")
				}
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chown(full, os.Geteuid(), -1); err != nil {
					t.Errorf("restore fixture ownership: %v", err)
				}
			})
			selected, approval := approved(root, []string{"src/main.py"}, []string{})
			requireFailure(t, selected, approval, capture.ErrUnsafe)
		})
	}
}

func TestCaptureStaleRootReference(t *testing.T) {
	root := fixtureRoot(t)
	writeFixture(t, root.Path, "main.py", "value = 1\n", 0400)
	// Keep the original inode alive in the same owned fixture, preventing reuse.
	parent := t.TempDir()
	old := filepath.Join(parent, "original")
	if err := os.Rename(root.Path, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root.Path, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root.Path, "main.py", "value = 1\n", 0400)
	fresh, err := capture.InspectRoot(root.Path)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Identity == root.Identity {
		t.Fatal("replacement fixture unexpectedly retained original identity")
	}
	selected, approval := approved(root, []string{"main.py"}, []string{})
	requireFailure(t, selected, approval, capture.ErrChanged)
}

func TestCaptureSparseOversizedFile(t *testing.T) {
	root := fixtureRoot(t)
	full := filepath.Join(root.Path, "oversized.py")
	f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	truncateErr := f.Truncate(int64(handoff.MaxFileBytes) + 1)
	closeErr := f.Close()
	if truncateErr != nil {
		t.Fatal(truncateErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	selected, approval := approved(root, []string{"oversized.py"}, []string{})
	requireFailure(t, selected, approval, handoff.ErrLimitExceeded)
	info, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(handoff.MaxFileBytes)+1 {
		t.Fatal("capture modified sparse file size")
	}
}
