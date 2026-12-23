package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

// The source is always a real owned directory. The private recovery fixture
// implements only the verified streaming interface, never a source-byte reader
// or writable recovery FD. RecoveryInspection's native proof has separate tests.
type applyFSFixtureRecovery struct {
	ref                    RecoveryRef
	manifest               handoff.Export
	files                  map[string]string
	verifyErr, copyErr     error
	verifyCalls, copyCalls int
	copy                   func(context.Context, handoff.File, io.Writer) error
}

func (r *applyFSFixtureRecovery) Ref() RecoveryRef         { return r.ref }
func (r *applyFSFixtureRecovery) Manifest() handoff.Export { return r.manifest }
func (r *applyFSFixtureRecovery) Verify(ctx context.Context) error {
	r.verifyCalls++
	return errors.Join(ctx.Err(), r.verifyErr)
}
func (r *applyFSFixtureRecovery) CopyFile(ctx context.Context, expected handoff.File, out io.Writer) error {
	r.copyCalls++
	if r.copy != nil {
		return r.copy(ctx, expected, out)
	}
	if r.copyErr != nil {
		return r.copyErr
	}
	data, ok := r.files[expected.Path]
	if !ok || applyFSFixtureFile(expected.Path, data, expected.Mode) != expected {
		return ErrRecovery
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := io.WriteString(out, data)
	if n != len(data) && err == nil {
		return io.ErrShortWrite
	}
	return err
}

func applyFSFixtureFile(p, data, mode string) handoff.File {
	h := sha256.Sum256([]byte(data))
	return handoff.File{Path: p, Size: int64(len(data)), SHA256: hex.EncodeToString(h[:]), Mode: mode}
}

func applyFSFixtureRoot(t *testing.T) string {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	if tmp == "" {
		t.Skip("requires runner-owned disk-backed cache TMPDIR")
	}
	cache := os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		cache = filepath.Join(home, ".cache")
	}
	physical, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	cache, err = filepath.EvalSymlinks(cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(physical, filepath.Join(cache, "agent-test-runs")+string(os.PathSeparator)) {
		t.Skip("TMPDIR must be inside a unique cache/agent-test-runs directory")
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(physical, &fs); err != nil {
		t.Fatal(err)
	}
	if uint32(fs.Type) == uint32(unix.TMPFS_MAGIC) || uint32(fs.Type) == uint32(unix.RAMFS_MAGIC) {
		t.Fatal("fixture storage is RAM-backed")
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < 16<<20 {
		t.Skip("insufficient fixture space")
	}
	root := t.TempDir() // Framework teardown owns only this exact directory.
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func applyFSFixtureWrite(t *testing.T, root, p, data string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
}

func applyFSFixtureRef(t *testing.T, root string) capture.RootRef {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(root, &st); err != nil {
		t.Fatal(err)
	}
	return capture.RootRef{Path: root, Identity: fmt.Sprintf("%x:%x", uint64(st.Dev), uint64(st.Ino))}
}

func applyFSFixturePlan(t *testing.T, root string, steps []ApplyStep) (ApplyPlan, *applyFSFixtureRecovery) {
	t.Helper()
	p := ApplyPlan{OperationID: "11111111-1111-4111-8111-111111111111", Source: applyFSFixtureRef(t, root), Steps: steps,
		Recovery: RecoveryRef{Path: "/fixture-read-only-recovery", Identity: strings.Repeat("a", 64)}}
	var err error
	p.Bindings, p.Directories, err = applyFSPreflight(context.Background(), p.Source, steps)
	if err != nil {
		t.Fatal(err)
	}
	r := &applyFSFixtureRecovery{ref: p.Recovery, files: map[string]string{}}
	r.manifest.Files = []handoff.File{}
	for _, step := range steps {
		if step.After != nil {
			r.manifest.Files = append(r.manifest.Files, *step.After)
		}
	}
	return p, r
}

func applyFSFixtureStep(p, action, old, next string, oldMode, newMode string) ApplyStep {
	s := ApplyStep{Path: p, Action: action}
	if action != handoff.Add {
		f := applyFSFixtureFile(p, old, oldMode)
		s.Before = &f
	}
	if action != handoff.Delete {
		f := applyFSFixtureFile(p, next, newMode)
		s.After = &f
	}
	return s
}

func applyFSFixtureRecord(events *[]ApplyEvent) func(ApplyEvent) error {
	return func(e ApplyEvent) error { *events = append(*events, e); return nil }
}

func applyFSFixtureRead(t *testing.T, root, p, want string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(p))
	b, err := os.ReadFile(full)
	if err != nil || string(b) != want {
		t.Fatalf("%s: data %q error %v", p, b, err)
	}
	st, err := os.Lstat(full)
	if err != nil || st.Mode().Perm() != mode {
		t.Fatalf("%s: mode %v error %v", p, st, err)
	}
}

func applyFSFixtureSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode().IsRegular() {
			b, e := os.ReadFile(p)
			if e != nil {
				return e
			}
			value += ":" + string(b)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, e := os.Readlink(p)
			if e != nil {
				return e
			}
			value += ":" + target
		}
		snapshot[rel] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestApplyFSOwnedLayouts(t *testing.T) {
	for _, layout := range []string{"flat", "project/pkg"} {
		t.Run(layout, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			prefix := ""
			if layout != "flat" {
				prefix = layout + "/"
			}
			steps := []ApplyStep{
				applyFSFixtureStep(prefix+"a-add", handoff.Add, "", "add", "", handoff.Regular),
				applyFSFixtureStep(prefix+"b-edit", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular),
				applyFSFixtureStep(prefix+"c-delete", handoff.Delete, "gone", "", handoff.Regular, ""),
				applyFSFixtureStep(prefix+"d-mode", handoff.Modify, "run", "run", handoff.Regular, handoff.Executable),
				applyFSFixtureStep(prefix+"e-public", handoff.Modify, "old", "new", handoff.Executable, handoff.Regular),
				applyFSFixtureStep(prefix+"new/parents/run", handoff.Add, "", "run", "", handoff.Executable),
			}
			applyFSFixtureWrite(t, root, prefix+"b-edit", "old", 0600)
			applyFSFixtureWrite(t, root, prefix+"c-delete", "gone", 0644)
			applyFSFixtureWrite(t, root, prefix+"d-mode", "run", 0644)
			applyFSFixtureWrite(t, root, prefix+"e-public", "old", 0755)
			applyFSFixtureWrite(t, root, "unrelated", "opaque untouched", 0600)
			applyFSFixtureWrite(t, root, ".git/index", "opaque index, not a Git fixture", 0600)
			var beforeIndex, beforeOther unix.Stat_t
			if err := unix.Lstat(filepath.Join(root, ".git/index"), &beforeIndex); err != nil {
				t.Fatal(err)
			}
			if err := unix.Lstat(filepath.Join(root, "unrelated"), &beforeOther); err != nil {
				t.Fatal(err)
			}
			plan, recovery := applyFSFixturePlan(t, root, steps)
			for _, s := range steps {
				if s.After != nil {
					data := "new"
					switch filepath.Base(s.Path) {
					case "a-add":
						data = "add"
					case "d-mode", "run":
						data = "run"
					}
					recovery.files[s.Path] = data
				}
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), plan, recovery, applyFSFixtureRecord(&events), applyFSDefaultIO())
			if err != nil || !got.Effects {
				t.Fatalf("result %+v error %v", got, err)
			}
			for _, row := range append(append([]ApplyPathResult{}, got.Paths...), got.Directories...) {
				if row.State != "applied" {
					t.Fatalf("row %+v", row)
				}
			}
			applyFSFixtureRead(t, root, prefix+"a-add", "add", 0600)
			applyFSFixtureRead(t, root, prefix+"b-edit", "new", 0600)
			applyFSFixtureRead(t, root, prefix+"d-mode", "run", 0755)
			applyFSFixtureRead(t, root, prefix+"e-public", "new", 0644)
			applyFSFixtureRead(t, root, prefix+"new/parents/run", "run", 0700)
			if _, err := os.Lstat(filepath.Join(root, prefix+"c-delete")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("delete: %v", err)
			}
			for _, p := range plan.Directories {
				st, err := os.Lstat(filepath.Join(root, p))
				if err != nil || st.Mode().Perm() != 0700 {
					t.Fatalf("directory %s: %v %v", p, st, err)
				}
			}
			for i, s := range steps {
				if s.After != nil {
					if _, err := os.Lstat(filepath.Join(root, applyFSStage(plan, i))); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("stage survived success: %v", err)
					}
				}
			}
			var afterIndex, afterOther unix.Stat_t
			if err := unix.Lstat(filepath.Join(root, ".git/index"), &afterIndex); err != nil {
				t.Fatal(err)
			}
			if err := unix.Lstat(filepath.Join(root, "unrelated"), &afterOther); err != nil {
				t.Fatal(err)
			}
			if beforeIndex != afterIndex || beforeOther != afterOther {
				t.Fatal("unrelated file or index metadata changed")
			}
			applyFSFixtureRead(t, root, ".git/index", "opaque index, not a Git fixture", 0600)
			if len(events) == 0 || recovery.copyCalls != 5 {
				t.Fatalf("events %d copies %d", len(events), recovery.copyCalls)
			}
		})
	}
}

func TestApplyFSEmptyAndAllDeleted(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprint(deleted), func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			steps := []ApplyStep{}
			if deleted {
				applyFSFixtureWrite(t, root, "keep-parent/file", "old", 0700)
				steps = append(steps, applyFSFixtureStep("keep-parent/file", handoff.Delete, "old", "", handoff.Executable, ""))
			}
			p, r := applyFSFixturePlan(t, root, steps)
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
			if err != nil || got.Effects != deleted || r.copyCalls != 0 {
				t.Fatalf("%+v %v copies %d", got, err, r.copyCalls)
			}
			if !deleted && len(events) != 0 {
				t.Fatal("unchanged apply recorded effects")
			}
			if deleted {
				if st, err := os.Lstat(filepath.Join(root, "keep-parent")); err != nil || !st.IsDir() {
					t.Fatal("parent was pruned")
				}
			}
		})
	}
}

func TestApplyFSGlobalConflictNoCallbacks(t *testing.T) {
	for _, drift := range []string{"content", "mode", "missing", "hardlink", "symlink", "fifo", "xattr", "unsafe-mode", "parent", "root", "ancestor", "root-replaced", "parent-replaced", "leaf-replaced", "stage", "case-alias", "parent-case", "permission", "saved-binding", "saved-directories"} {
		t.Run(drift, func(t *testing.T) {
			base := applyFSFixtureRoot(t)
			root := filepath.Join(base, "source")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			applyFSFixtureWrite(t, root, "sub/z", "old", 0600)
			steps := []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("sub/z", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)}
			p, r := applyFSFixturePlan(t, root, steps)
			r.files["a"], r.files["sub/z"] = "add", "new"
			leaf := filepath.Join(root, "sub/z")
			var err error
			switch drift {
			case "content":
				err = os.WriteFile(leaf, []byte("bad"), 0600)
			case "mode":
				err = os.Chmod(leaf, 0700)
			case "permission":
				t.Cleanup(func() {
					if err := os.Chmod(leaf, 0600); err != nil {
						t.Errorf("restore fixture permissions: %v", err)
					}
				})
			case "missing":
				err = os.Remove(leaf)
			case "hardlink":
				err = os.Link(leaf, filepath.Join(root, "other"))
			case "symlink":
				if err = os.Remove(leaf); err == nil {
					err = os.Symlink("../other", leaf)
				}
			case "fifo":
				if err = os.Remove(leaf); err == nil {
					err = unix.Mkfifo(leaf, 0600)
				}
			case "xattr":
				err = unix.Setxattr(leaf, "user.apply-fixture", []byte("x"), 0)
				if errors.Is(err, unix.ENOTSUP) {
					t.Skip("fixture fs has no xattrs")
				}
			case "unsafe-mode":
				err = os.Chmod(leaf, 0664)
			case "parent":
				err = os.Chmod(filepath.Dir(leaf), 0770)
			case "root":
				err = os.Chmod(root, 0770)
			case "ancestor":
				err = os.Chmod(base, 0770)
			case "root-replaced":
				if err = os.Rename(root, root+"-old"); err == nil {
					err = os.Mkdir(root, 0700)
				}
			case "parent-replaced":
				if err = os.Rename(filepath.Dir(leaf), filepath.Join(root, "old-sub")); err == nil {
					applyFSFixtureWrite(t, root, "sub/z", "old", 0600)
				}
			case "leaf-replaced":
				if err = os.Rename(leaf, leaf+"-old"); err == nil {
					err = os.WriteFile(leaf, []byte("old"), 0600)
				}
			case "stage":
				applyFSFixtureWrite(t, root, applyFSStage(p, 0), "evidence", 0600)
			case "case-alias":
				applyFSFixtureWrite(t, root, "A", "do not overwrite", 0600)
			case "parent-case":
				err = os.Mkdir(filepath.Join(root, "Sub"), 0700)
			case "saved-binding":
				p.Bindings[len(p.Bindings)-1].Identity = strings.Repeat("b", 64)
			case "saved-directories":
				p.Directories = []string{"unapproved"}
			}
			if err != nil {
				t.Fatal(err)
			}
			before := applyFSFixtureSnapshot(t, root)
			if drift == "permission" {
				if err := os.Chmod(leaf, 0000); err != nil {
					t.Fatal(err)
				}
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), applyFSDefaultIO())
			if err == nil || got.Effects || len(events) != 0 || r.copyCalls != 0 {
				t.Fatalf("refusal: %+v %v events %d copies %d", got, err, len(events), r.copyCalls)
			}
			if drift == "permission" {
				st, err := os.Lstat(leaf)
				if err != nil || st.Mode().Perm() != 0000 {
					t.Fatalf("refusal changed fixture permissions: %v %v", st, err)
				}
				if err := os.Chmod(leaf, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(before, applyFSFixtureSnapshot(t, root)) {
				t.Fatal("global refusal changed source")
			}
			for _, row := range got.Paths {
				if row.State != "not_attempted" {
					t.Fatalf("%+v", row)
				}
			}
		})
	}
}

func TestApplyFSBoundedShape(t *testing.T) {
	f := applyFSFixtureFile("a", "x", handoff.Regular)
	for name, steps := range map[string][]ApplyStep{
		"nil":               nil,
		"unknown-action":    {{Path: "a", Action: "mode", Before: &f, After: &f}},
		"no-op":             {{Path: "a", Action: handoff.Modify, Before: &f, After: &f}},
		"bad-pointer":       {{Path: "a", Action: handoff.Add, Before: &f, After: &f}},
		"wrong-path":        {{Path: "b", Action: handoff.Add, After: &f}},
		"traversal":         {applyFSFixtureStep("../a", handoff.Add, "", "x", "", handoff.Regular)},
		"collision":         {applyFSFixtureStep("A", handoff.Add, "", "x", "", handoff.Regular), applyFSFixtureStep("a", handoff.Add, "", "x", "", handoff.Regular)},
		"unicode-collision": {applyFSFixtureStep("e\u0301/a", handoff.Add, "", "x", "", handoff.Regular), applyFSFixtureStep("\u00e9/b", handoff.Add, "", "x", "", handoff.Regular)},
		"file-parent":       {applyFSFixtureStep("a", handoff.Add, "", "x", "", handoff.Regular), applyFSFixtureStep("a/b", handoff.Add, "", "x", "", handoff.Regular)},
		"unsorted":          {applyFSFixtureStep("b", handoff.Add, "", "x", "", handoff.Regular), applyFSFixtureStep("a", handoff.Add, "", "x", "", handoff.Regular)},
		"overcount":         make([]ApplyStep, handoff.MaxFiles+1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := applyFSPreflight(context.Background(), capture.RootRef{}, steps); err == nil {
				t.Fatal("invalid shape accepted")
			}
		})
	}
}

func TestApplyFSLateCollisionsAndPartial(t *testing.T) {
	for _, fault := range []string{"add-target", "modify-target", "stage-target", "source-root", "parent", "stage-inode", "delete-target"} {
		t.Run(fault, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			first := applyFSFixtureStep("sub/a", handoff.Add, "", "add", "", handoff.Regular)
			if fault == "modify-target" {
				first = applyFSFixtureStep("sub/a", handoff.Modify, "old", "new", handoff.Regular, handoff.Regular)
				applyFSFixtureWrite(t, root, "sub/a", "old", 0600)
			}
			if fault == "delete-target" {
				first = applyFSFixtureStep("sub/a", handoff.Delete, "old", "", handoff.Regular, "")
				applyFSFixtureWrite(t, root, "sub/a", "old", 0600)
			}
			applyFSFixtureWrite(t, root, "sub/untouched", "unrelated", 0600)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{first, applyFSFixtureStep("z", handoff.Add, "", "last", "", handoff.Regular)})
			r.files["sub/a"], r.files["z"] = "add", "last"
			if fault == "modify-target" {
				r.files["sub/a"] = "new"
			}
			ops := applyFSDefaultIO()
			fired := false
			ops.checkpoint = func(phase, pth string) error {
				want := "before-publish"
				if fault == "stage-target" {
					want = "before-stage"
				}
				if fault == "delete-target" {
					want = "before-delete"
				}
				if fired || phase != want || pth != "sub/a" {
					return nil
				}
				fired = true
				switch fault {
				case "add-target", "modify-target", "delete-target":
					return os.WriteFile(filepath.Join(root, "sub/a"), []byte("late"), 0600)
				case "stage-target":
					return os.WriteFile(filepath.Join(root, applyFSStage(p, 0)), []byte("foreign evidence"), 0600)
				case "source-root":
					return os.Chmod(root, 0770)
				case "parent":
					return os.Rename(filepath.Join(root, "sub"), filepath.Join(root, "moved-sub"))
				case "stage-inode":
					stage := filepath.Join(root, applyFSStage(p, 0))
					if err := os.Rename(stage, stage+"-preserved"); err != nil {
						return err
					}
					return os.WriteFile(stage, []byte("add"), 0600)
				}
				return nil
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
			if err == nil || !fired || got.Paths[1].State != "not_attempted" {
				t.Fatalf("%+v %v fired %v", got, err, fired)
			}
			if _, err := os.Lstat(filepath.Join(root, "z")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("future target: %v", err)
			}
			if fault == "add-target" || fault == "modify-target" || fault == "delete-target" {
				applyFSFixtureRead(t, root, "sub/a", "late", 0600)
			}
			if fault == "add-target" || fault == "modify-target" {
				applyFSFixtureRead(t, root, applyFSStage(p, 0), r.files["sub/a"], 0600)
				if !got.Effects || !errors.Is(err, ErrApplyUnknown) {
					t.Fatalf("missing partial effect: %+v %v", got, err)
				}
			}
		})
	}
}

func TestApplyFSCreateOnlyLinkRace(t *testing.T) {
	root := applyFSFixtureRoot(t)
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular)})
	r.files["a"] = "add"
	ops := applyFSDefaultIO()
	calls := 0
	ops.link = func(a int, b string, c int, d string, e int) error {
		calls++
		if err := os.WriteFile(filepath.Join(root, "a"), []byte("racing owner"), 0600); err != nil {
			return err
		}
		return unix.Linkat(a, b, c, d, e)
	}
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
	if calls != 1 || !errors.Is(err, unix.EEXIST) || !errors.Is(err, ErrApplyUnknown) || !got.Effects {
		t.Fatalf("%+v %v calls %d", got, err, calls)
	}
	applyFSFixtureRead(t, root, "a", "racing owner", 0600)
	applyFSFixtureRead(t, root, applyFSStage(p, 0), "add", 0600)
}

func TestApplyFSJournalBoundaries(t *testing.T) {
	for _, fail := range []string{"intent", "staged", "published", "applied"} {
		t.Run(fail, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("b", handoff.Add, "", "next", "", handoff.Regular)})
			r.files["a"], r.files["b"] = "add", "next"
			failed, callsAfter := false, 0
			got, err := applyFSMutateIO(context.Background(), p, r, func(e ApplyEvent) error {
				if failed {
					callsAfter++
				}
				if e.Kind == fail {
					failed = true
					return io.ErrClosedPipe
				}
				return nil
			}, applyFSDefaultIO())
			if !errors.Is(err, ErrApplyJournal) || callsAfter != 0 || got.Paths[1].State != "not_attempted" {
				t.Fatalf("%+v %v callbacks-after-failure %d", got, err, callsAfter)
			}
			if got.Effects != (fail != "intent") {
				t.Fatalf("effects %+v", got)
			}
			if fail == "intent" {
				if len(applyFSFixtureSnapshot(t, root)) != 1 {
					t.Fatal("intent failure mutated source")
				}
			} else if !errors.Is(err, ErrApplyUnknown) || got.Paths[0].State != "unknown" {
				t.Fatalf("%+v %v", got, err)
			}
			if fail == "published" {
				a, err := os.Lstat(filepath.Join(root, "a"))
				if err != nil {
					t.Fatal(err)
				}
				b, err := os.Lstat(filepath.Join(root, applyFSStage(p, 0)))
				if err != nil || !os.SameFile(a, b) {
					t.Fatalf("publication aliases lost: %v", err)
				}
			}
		})
	}
}

func TestApplyFSFaultsPreserveEvidence(t *testing.T) {
	for _, fault := range []string{"write", "short-write", "copy", "copy-overrun", "sync-stage", "sync-parent", "close-stage", "read-stage", "unlink-stage", "rename", "close-final"} {
		t.Run(fault, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			step := applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular)
			if fault == "rename" {
				applyFSFixtureWrite(t, root, "a", "old", 0600)
				step = applyFSFixtureStep("a", handoff.Modify, "old", "add", handoff.Regular, handoff.Regular)
			}
			p, r := applyFSFixturePlan(t, root, []ApplyStep{step, applyFSFixtureStep("b", handoff.Add, "", "next", "", handoff.Regular)})
			r.files["a"], r.files["b"] = "add", "next"
			ops := applyFSDefaultIO()
			fired := false
			closed := map[*os.File]bool{}
			if fault == "write" {
				ops.write = func(*os.File, []byte) (int, error) { fired = true; return 0, io.ErrClosedPipe }
			}
			if fault == "short-write" {
				ops.write = func(f *os.File, b []byte) (int, error) { fired = true; return f.Write(b[:1]) }
			}
			if fault == "copy" {
				r.copyErr = io.ErrUnexpectedEOF
				fired = true
			}
			if fault == "copy-overrun" {
				r.copy = func(_ context.Context, _ handoff.File, w io.Writer) error {
					fired = true
					_, err := w.Write([]byte("too many bytes"))
					return err
				}
			}
			if fault == "sync-stage" || fault == "sync-parent" {
				ops.sync = func(f *os.File) error {
					st, err := f.Stat()
					if err != nil {
						return err
					}
					if st.IsDir() == (fault == "sync-parent") {
						fired = true
						return io.ErrClosedPipe
					}
					return f.Sync()
				}
			}
			ops.close = func(f *os.File) error {
				if closed[f] {
					t.Error("descriptor close retried")
				}
				closed[f] = true
				err := f.Close()
				if !fired && (fault == "close-stage" && f.Name() == "apply-stage-write" || fault == "close-final" && f.Name() == "apply-root-ancestor") {
					fired = true
					return errors.Join(err, io.ErrClosedPipe)
				}
				return err
			}
			if fault == "read-stage" {
				ops.read = func(f *os.File, b []byte) (int, error) { fired = true; return 0, io.ErrUnexpectedEOF }
			}
			if fault == "unlink-stage" {
				ops.unlink = func(int, string, int) error { fired = true; return io.ErrClosedPipe }
			}
			if fault == "rename" {
				ops.rename = func(int, string, int, string) error { fired = true; return io.ErrClosedPipe }
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
			if err == nil || !fired || !got.Effects || !errors.Is(err, ErrApplyUnknown) {
				t.Fatalf("%+v %v fired %v", got, err, fired)
			}
			if fault != "close-final" && got.Paths[1].State != "not_attempted" {
				t.Fatalf("future path %+v", got.Paths[1])
			}
			if fault != "sync-parent" && fault != "close-final" {
				if _, e := os.Lstat(filepath.Join(root, applyFSStage(p, 0))); e != nil {
					t.Fatalf("stage evidence removed: %v", e)
				}
			}
			if fault == "rename" {
				applyFSFixtureRead(t, root, "a", "old", 0600)
			}
			if fault == "unlink-stage" {
				applyFSFixtureRead(t, root, "a", "add", 0600)
				applyFSFixtureRead(t, root, applyFSStage(p, 0), "add", 0600)
			}
		})
	}
}

func TestApplyFSCancelPhases(t *testing.T) {
	for _, phase := range []string{"preflight-complete", "before-mkdir", "before-stage", "stage-closed", "before-publish"} {
		t.Run(phase, func(t *testing.T) {
			root := applyFSFixtureRoot(t)
			p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("new/a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("z", handoff.Add, "", "next", "", handoff.Regular)})
			r.files["new/a"], r.files["z"] = "add", "next"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := applyFSDefaultIO()
			ops.checkpoint = func(at, _ string) error {
				if at == phase {
					cancel()
				}
				return ctx.Err()
			}
			var events []ApplyEvent
			got, err := applyFSMutateIO(ctx, p, r, applyFSFixtureRecord(&events), ops)
			if !errors.Is(err, context.Canceled) || got.Paths[1].State != "not_attempted" {
				t.Fatalf("%+v %v", got, err)
			}
			if phase == "preflight-complete" || phase == "before-mkdir" {
				if got.Effects {
					t.Fatal("cancel before effect marked effects")
				}
			} else if !got.Effects || !errors.Is(err, ErrApplyUnknown) {
				t.Fatalf("partial %+v %v", got, err)
			}
			if phase == "stage-closed" || phase == "before-publish" {
				applyFSFixtureRead(t, root, applyFSStage(p, 0), "add", 0600)
			}
		})
	}
}

func TestApplyFSEarlierAppliedPathSurvivesLaterFailure(t *testing.T) {
	root := applyFSFixtureRoot(t)
	p, r := applyFSFixturePlan(t, root, []ApplyStep{applyFSFixtureStep("a", handoff.Add, "", "add", "", handoff.Regular), applyFSFixtureStep("b", handoff.Add, "", "next", "", handoff.Regular)})
	r.files["a"], r.files["b"] = "add", "next"
	ops := applyFSDefaultIO()
	ops.checkpoint = func(phase, p string) error {
		if phase == "before-stage" && p == "b" {
			return io.ErrClosedPipe
		}
		return nil
	}
	var events []ApplyEvent
	got, err := applyFSMutateIO(context.Background(), p, r, applyFSFixtureRecord(&events), ops)
	if !errors.Is(err, ErrApplyUnknown) || got.Paths[0].State != "applied" || got.Paths[1].State != "not_attempted" {
		t.Fatalf("%+v %v", got, err)
	}
	applyFSFixtureRead(t, root, "a", "add", 0600)
}
