package start

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/worktree"
)

// Every owned fixture is t.TempDir-managed and disk-backed under /home, never
// /tmp. Validation of the existing cache prefix is read-only; no settings change.
func rootFixture(t *testing.T) (Profile, worktree.Repository, string) {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "agent-test-runs")
	physical, err := filepath.EvalSymlinks(cache)
	if err != nil || physical != cache || !strings.HasPrefix(cache, "/home/") {
		t.Skip("requires existing physical disk-backed /home cache/agent-test-runs")
	}
	var fs unix.Statfs_t
	if err = unix.Statfs(cache, &fs); err != nil || uint64(fs.Type) == 0x01021994 {
		t.Skip("fixture prefix is unavailable or RAM-backed")
	}
	t.Setenv("TMPDIR", cache)
	base := t.TempDir()
	if err = os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"source", "worktrees", "state", "data", "git", "common", "anchor"} {
		if err = os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	p := Profile{SourceDir: filepath.Join(base, "source"), WorktreeParent: filepath.Join(base, "worktrees"), LifecycleStateRoot: filepath.Join(base, "state"), LifecycleDataRoot: filepath.Join(base, "data"), OperationRoot: filepath.Join(base, "anchor", "parent", "operations")}
	repo := worktree.Repository{GitDir: filepath.Join(base, "git"), CommonDir: filepath.Join(base, "common")}
	return p, repo, base
}

func rootObserved(t *testing.T, p Profile, repo worktree.Repository) *RootCreationEffect {
	t.Helper()
	e, err := observeOperationRoot(context.Background(), p, repo)
	if err != nil {
		t.Fatalf("observe: %v issues=%+v", err, ReadinessIssues(err))
	}
	return e
}

func TestOperationRootMissingParentsReadOnlyAndPrepare(t *testing.T) {
	p, repo, base := rootFixture(t)
	anchor := filepath.Join(base, "anchor")
	if err := os.Chmod(anchor, 0755); err != nil {
		t.Fatal(err)
	}
	e := rootObserved(t, p, repo)
	if e.Disposition != "will_create" || len(e.Create) != 2 || e.Create[0] != (RootDirectoryCreation{Path: filepath.Dir(p.OperationRoot), Mode: 0700}) || e.Create[1].Path != p.OperationRoot || e.Ancestors[len(e.Ancestors)-1].Path != anchor {
		t.Fatalf("effect: %+v", e)
	}
	if _, err := os.Lstat(filepath.Dir(p.OperationRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("observation wrote: %v", err)
	}
	r, err := holdOperationRoot(context.Background(), p, repo, e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if r.ProofPath() != anchor || r.File() == nil || r.Check() != nil {
		t.Fatal("anchor proof unavailable")
	}
	result, err := r.Prepare(context.Background())
	if err != nil {
		t.Fatalf("prepare: %+v %v", result, err)
	}
	if result.Validate(e, true) != nil || result.Disposition != "created" || len(result.Created) != 2 || r.ProofPath() != p.OperationRoot {
		t.Fatalf("result: %+v", result)
	}
	for _, path := range result.Created {
		var s unix.Stat_t
		if unix.Lstat(path, &s) != nil || uint32(s.Mode) != rootDirectoryMode|0700 || s.Uid != uint32(os.Geteuid()) {
			t.Fatalf("unsafe created directory: %s %+v", path, s)
		}
	}
	if _, err = r.Prepare(context.Background()); err == nil {
		t.Fatal("replayed preparation")
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if r.Check() == nil || r.File() != nil || r.ProofPath() != "" {
		t.Fatal("closed proof is live")
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOperationRootExistingPrivateAndUnsafe(t *testing.T) {
	for _, mode := range []os.FileMode{0700, 0755} {
		t.Run(mode.String(), func(t *testing.T) {
			p, repo, base := rootFixture(t)
			p.OperationRoot = filepath.Join(base, "anchor")
			if err := os.Chmod(p.OperationRoot, mode); err != nil {
				t.Fatal(err)
			}
			e, err := observeOperationRoot(context.Background(), p, repo)
			if mode == 0755 {
				if !errors.Is(err, ErrStorage) || len(ReadinessIssues(err)) != 1 {
					t.Fatalf("unsafe root accepted: %v", err)
				}
				return
			}
			if err != nil || e.Disposition != "existing_private" || e.Create == nil || len(e.Create) != 0 {
				t.Fatalf("effect: %+v %v", e, err)
			}
			r, err := holdOperationRoot(context.Background(), p, repo, e)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			r.ops.mkdir = func(int, string, uint32) error { t.Fatal("existing root wrote"); return unix.EIO }
			r.ops.sync = func(*os.File) error { t.Fatal("existing root synced"); return unix.EIO }
			v, err := r.Prepare(context.Background())
			if err != nil || v.Validate(e, true) != nil || v.Disposition != "existing_private" {
				t.Fatalf("%+v %v", v, err)
			}
		})
	}
}

func TestOperationRootUnsafeWalk(t *testing.T) {
	for _, kind := range []string{"symlink", "dangling", "non_directory", "unwritable", "shared", "protected_parent", "default_acl"} {
		t.Run(kind, func(t *testing.T) {
			p, repo, base := rootFixture(t)
			anchor := filepath.Join(base, "anchor")
			switch kind {
			case "symlink", "dangling":
				target := filepath.Join(base, "source")
				if kind == "dangling" {
					target = filepath.Join(base, "absent")
				}
				if err := os.Symlink(target, filepath.Join(anchor, "parent")); err != nil {
					t.Fatal(err)
				}
			case "non_directory":
				if err := os.WriteFile(filepath.Join(anchor, "parent"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "unwritable":
				if err := os.Chmod(anchor, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(anchor, 0700) })
			case "shared":
				if err := os.Chmod(anchor, 0770); err != nil {
					t.Fatal(err)
				}
			case "protected_parent":
				p.SourceDir = filepath.Join(anchor, "parent", "source")
			case "default_acl":
				// Linux POSIX ACL v2: owner rwx, named user rwx, group ---,
				// mask rwx, other ---. Presence alone must be refused.
				acl := []byte{2, 0, 0, 0, 1, 0, 7, 0, 255, 255, 255, 255, 2, 0, 7, 0, 254, 255, 0, 0, 4, 0, 0, 0, 255, 255, 255, 255, 16, 0, 7, 0, 255, 255, 255, 255, 32, 0, 0, 0, 255, 255, 255, 255}
				if err := unix.Setxattr(anchor, "system.posix_acl_default", acl, 0); err != nil {
					t.Skipf("default ACL fixture unsupported: %v", err)
				}
			}
			_, err := observeOperationRoot(context.Background(), p, repo)
			if err == nil || len(ReadinessIssues(err)) == 0 {
				t.Fatalf("unsafe %s accepted: %v", kind, err)
			}
			if _, err = os.Lstat(p.OperationRoot); err == nil {
				t.Fatal("refusal created root")
			}
		})
	}
}

func TestOperationRootStalePlan(t *testing.T) {
	for _, kind := range []string{"mode", "replacement", "appeared"} {
		t.Run(kind, func(t *testing.T) {
			p, repo, base := rootFixture(t)
			e := rootObserved(t, p, repo)
			anchor := filepath.Join(base, "anchor")
			switch kind {
			case "mode":
				if err := os.Chmod(anchor, 0755); err != nil {
					t.Fatal(err)
				}
			case "replacement":
				if err := os.Rename(anchor, anchor+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(anchor, 0700); err != nil {
					t.Fatal(err)
				}
			case "appeared":
				if err := os.Mkdir(filepath.Dir(p.OperationRoot), 0700); err != nil {
					t.Fatal(err)
				}
			}
			r, err := holdOperationRoot(context.Background(), p, repo, e)
			if r != nil {
				r.Close()
			}
			if !errors.Is(err, ErrStale) {
				t.Fatalf("stale plan accepted: %v", err)
			}
		})
	}
}

func TestOperationRootFaultReports(t *testing.T) {
	for _, kind := range []string{"mkdir_second", "collision_second", "open_first", "sync_child", "sync_parent", "mkdir_uncertain", "close", "binding_after_mkdir"} {
		t.Run(kind, func(t *testing.T) {
			p, repo, _ := rootFixture(t)
			e := rootObserved(t, p, repo)
			r, err := holdOperationRoot(context.Background(), p, repo, e)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			mkdir, open, sync, close := r.ops.mkdir, r.ops.open, r.ops.sync, r.ops.close
			mkdirs, opens, syncs := 0, 0, 0
			r.ops.mkdir = func(fd int, name string, mode uint32) error {
				mkdirs++
				if kind == "mkdir_second" && mkdirs == 2 {
					return unix.EACCES
				}
				if kind == "collision_second" && mkdirs == 2 {
					if err := mkdir(fd, name, mode); err != nil {
						t.Fatal(err)
					}
					return unix.EEXIST
				}
				if kind == "mkdir_uncertain" {
					return unix.EIO
				}
				return mkdir(fd, name, mode)
			}
			r.ops.open = func(fd int, name string) (int, error) {
				opens++
				if kind == "open_first" {
					return -1, unix.EIO
				}
				if kind == "binding_after_mkdir" {
					if err := unix.Renameat(fd, name, fd, name+"-moved"); err != nil {
						t.Fatal(err)
					}
					if err := mkdir(fd, name, 0700); err != nil {
						t.Fatal(err)
					}
				}
				return open(fd, name)
			}
			r.ops.sync = func(f *os.File) error {
				syncs++
				if kind == "sync_child" && syncs == 1 || kind == "sync_parent" && syncs == 2 {
					return unix.EIO
				}
				return sync(f)
			}
			v, err := r.Prepare(context.Background())
			if kind == "close" {
				if err != nil {
					t.Fatal(err)
				}
				closed := 0
				r.ops.close = func(f *os.File) error {
					closed++
					err := close(f)
					if closed == 1 {
						return unix.EIO
					}
					return err
				}
				err = r.Close()
				v = r.Result()
				if closed != len(r.dirs) {
					t.Fatal("close stopped early")
				}
			}
			known := kind == "mkdir_second" || kind == "collision_second"
			want := ErrLocalUnknown
			if known {
				want = ErrStorage
			}
			if !errors.Is(err, want) || v.Validate(e, false) != nil {
				t.Fatalf("report %+v err=%v want=%v", v, err, want)
			}
			if known && (v.Disposition != "partial" || len(v.Created) != 1 || mkdirs != 2) {
				t.Fatalf("partial: %+v calls %d", v, mkdirs)
			}
			if !known && v.Disposition != "unknown" {
				t.Fatalf("uncertainty reported as %+v", v)
			}
			if kind != "close" && !known && mkdirs != 1 {
				t.Fatalf("creation continued after failure: %d", mkdirs)
			}
			before := []int{mkdirs, opens, syncs}
			_, _ = r.Prepare(context.Background())
			if !reflect.DeepEqual(before, []int{mkdirs, opens, syncs}) {
				t.Fatal("failure replayed writes")
			}
		})
	}
}
