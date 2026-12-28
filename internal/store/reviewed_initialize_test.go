package store

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func prepareInitializeTest(t *testing.T, m *Manager) *ReviewedInitializePlan {
	t.Helper()
	p, err := PrepareReviewedInitialize(context.Background(), m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func assertInitializeNoScratch(t *testing.T, data string) {
	t.Helper()
	entries, err := os.ReadDir(data)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".ygg-initialize-") {
			t.Fatalf("scratch left: %s", e.Name())
		}
	}
}

func TestReviewedInitializeLayoutAndCompatibility(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "existing"}[existing], func(t *testing.T) {
			m, base := setup(t)
			m.dataRoot = filepath.Join(base, "missing", "nested", "data")
			// Manager root derivation, not a test-invented hash.
			var err error
			m, err = New(m.worktree, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			if existing {
				if err = os.MkdirAll(m.dataRoot, 0750); err != nil {
					t.Fatal(err)
				}
			}
			index := readTest(t, filepath.Join(m.worktree, ".git", "index"))
			p := prepareInitializeTest(t, m)
			s := p.Summary()
			wantParents := []string{filepath.Join(base, "missing"), filepath.Join(base, "missing/nested"), m.dataRoot}
			if existing {
				wantParents = nil
			}
			if s.DataRoot != m.dataRoot || s.StoreRoot != m.root || s.CommonDir != m.common || !reflect.DeepEqual(s.Parents, wantParents) {
				t.Fatalf("summary %+v want %v", s, wantParents)
			}
			if len(s.Parents) > 0 {
				s.Parents[0] = "tampered"
				if p.Summary().Parents[0] == "tampered" {
					t.Fatal("summary aliased")
				}
			}
			if err = ValidateReviewedInitialize(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Lstat(m.root); !os.IsNotExist(err) {
				t.Fatal("preview wrote store", err)
			}
			r, err := ApplyReviewedInitialize(context.Background(), p)
			if err != nil || r.Outcome != "succeeded" || !r.ReleaseHealthy || !r.CleanupHealthy || r.ParentsCreated != len(wantParents) || r.Effects != (ReviewedInitializeEffects{"confirmed", "confirmed", "confirmed", "confirmed"}) {
				t.Fatalf("apply %+v %v", r, err)
			}
			files, _ := reviewedInitializeFiles(m.common)
			count := 0
			err = filepath.WalkDir(m.root, func(path string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				count++
				rel, _ := filepath.Rel(m.root, path)
				st, err := os.Lstat(path)
				if err != nil {
					return err
				}
				if d.IsDir() {
					if st.Mode().Perm() != 0700 {
						t.Errorf("directory permissions %s: %v", rel, st.Mode())
					}
				} else if st.Mode().Perm() != 0600 || readTest(t, path) != files[filepath.ToSlash(rel)] {
					t.Errorf("unexpected file %s", rel)
				}
				return nil
			})
			if err != nil || count != len(reviewedInitializeDirs())+len(files) {
				t.Fatalf("layout count %d %v", count, err)
			}
			if readTest(t, filepath.Join(m.worktree, ".git", "index")) != index {
				t.Fatal("source index changed")
			}
			if _, err = m.Status(); err != nil {
				t.Fatal("legacy status", err)
			}
			if h, err := m.History(); err != nil || len(h) != 0 {
				t.Fatal("legacy history", h, err)
			}
			writeTest(t, m.source("secret"), "first import\n")
			track, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "secret")
			if err != nil {
				t.Fatal("native first track prepare", err)
			}
			tr, err := ApplyReviewedTrack(context.Background(), track)
			if err != nil || tr.Outcome != "succeeded" {
				t.Fatalf("native first import %+v %v", tr, err)
			}
			assertInitializeNoScratch(t, m.dataRoot)
		})
	}
}

func TestReviewedInitializeRefusesEveryExistingRoot(t *testing.T) {
	for _, kind := range []string{"valid", "empty", "partial", "malformed", "file", "symlink", "dangling", "inaccessible"} {
		t.Run(kind, func(t *testing.T) {
			m, base := setup(t)
			if err := os.MkdirAll(m.dataRoot, 0700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "valid":
				requireInit(t, m)
			case "empty", "partial", "malformed", "inaccessible":
				if err := os.Mkdir(m.root, 0700); err != nil {
					t.Fatal(err)
				}
				if kind == "partial" || kind == "malformed" {
					writeTest(t, filepath.Join(m.root, "config.json"), "not valid\n")
				}
				if kind == "inaccessible" {
					if err := os.Chmod(m.root, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(m.root, 0700) })
				}
			case "file":
				writeTest(t, m.root, "sentinel")
			case "symlink", "dangling":
				target := filepath.Join(base, "foreign")
				if kind == "symlink" {
					if err := os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, m.root); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.Lstat(m.root)
			if p, err := PrepareReviewedInitialize(context.Background(), m.worktree, m.dataRoot); err == nil || p != nil {
				t.Fatal("accepted existing root")
			}
			after, _ := os.Lstat(m.root)
			if !os.SameFile(before, after) || before.Mode() != after.Mode() || before.ModTime() != after.ModTime() {
				t.Fatal("existing root changed")
			}
			assertInitializeNoScratch(t, m.dataRoot)
		})
	}
}

func TestReviewedInitializePlansAndStaleEvidence(t *testing.T) {
	for _, change := range []string{"copy", "foreign", "ancestor", "source", "admin", "parent", "root", "marker", "subdirectory", "context"} {
		t.Run(change, func(t *testing.T) {
			m, _ := setup(t)
			p := prepareInitializeTest(t, m)
			switch change {
			case "copy":
				// Deliberately forge a copy without copying a mutex.
				p = &ReviewedInitializePlan{owner: p, e: p.e}
			case "foreign":
				p = &ReviewedInitializePlan{e: p.e}
			case "ancestor":
				if err := os.Chmod(filepath.Dir(m.dataRoot), 0750); err != nil {
					t.Fatal(err)
				}
			case "source", "admin":
				path := m.worktree
				if change == "admin" {
					path = filepath.Join(m.worktree, ".git")
				}
				if err := os.Rename(path, path+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "parent", "root":
				path := m.dataRoot
				if change == "root" {
					path = m.root
				}
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "marker":
				writeTest(t, filepath.Join(m.common, "hooks", ".ygg-post-checkout.json"), "managed")
			case "subdirectory":
				path := filepath.Join(m.worktree, "nested")
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if _, err := PrepareReviewedInitialize(context.Background(), path, m.dataRoot); err == nil {
					t.Fatal("manager fallback accepted subdirectory")
				}
				return
			case "context":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := ApplyReviewedInitialize(ctx, p); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				if _, err := ApplyReviewedInitialize(context.Background(), p); err == nil {
					t.Fatal("canceled attempt not consumed")
				}
				return
			}
			if err := ValidateReviewedInitialize(context.Background(), p); err == nil {
				t.Fatal("validated stale/foreign plan")
			}
			r, err := ApplyReviewedInitialize(context.Background(), p)
			if err == nil || r.Outcome != "failed" || r.ParentsCreated != 0 {
				t.Fatalf("stale apply %+v %v", r, err)
			}
		})
	}
}

func TestReviewedInitializeOneShotAndIndependentContext(t *testing.T) {
	m, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	p, err := PrepareReviewedInitialize(ctx, m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err = ValidateReviewedInitialize(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if r, err := ApplyReviewedInitialize(context.Background(), p); err != nil || r.Outcome != "succeeded" {
		t.Fatal(r, err)
	}
	if _, err = ApplyReviewedInitialize(context.Background(), p); err == nil {
		t.Fatal("reused plan")
	}
	if err = ValidateReviewedInitialize(context.Background(), p); err == nil {
		t.Fatal("consumed plan validated")
	}
}

func TestReviewedInitializeConcurrentConsumption(t *testing.T) {
	m, _ := setup(t)
	p := prepareInitializeTest(t, m)
	type attempt struct {
		r   ReviewedInitializeResult
		err error
	}
	results := make(chan attempt, 2)
	for i := 0; i < 2; i++ {
		go func() {
			r, err := ApplyReviewedInitialize(context.Background(), p)
			results <- attempt{r, err}
		}()
	}
	successes := 0
	for i := 0; i < 2; i++ {
		a := <-results
		if a.err == nil && a.r.Outcome == "succeeded" {
			successes++
		} else if a.err == nil || a.r.Outcome != "failed" || a.r.Effects.Publication != "not_attempted" {
			t.Fatalf("unexpected concurrent refusal %+v %v", a.r, a.err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful consumers: %d", successes)
	}
}

func TestReviewedInitializePublishedLeaseBlocksLegacyMutators(t *testing.T) {
	m, _ := setup(t)
	writeTest(t, m.source("secret"), "untouched")
	p := prepareInitializeTest(t, m)
	checked := false
	r, err := applyReviewedInitialize(context.Background(), p, reviewedInitializeFaults{before: func(event, path string) error {
		if event == "verify" {
			checked = true
			if err := m.Init(); err == nil {
				t.Error("legacy Init entered the published staged lease")
			}
			if err := m.Track("secret"); err == nil {
				t.Error("legacy Track entered the published staged lease")
			}
			if readTest(t, m.source("secret")) != "untouched" {
				t.Error("legacy attempt changed source")
			}
		}
		return nil
	}})
	if err != nil || r.Outcome != "succeeded" || !checked {
		t.Fatal(r, err, checked)
	}
}

func TestReviewedInitializeSuccessfulRenameInterruptedBeforeBookkeeping(t *testing.T) {
	for _, interrupt := range []string{"cancel-inside-rename", "exhaust-meter", "replacement-lock", "replacement-root"} {
		t.Run(interrupt, func(t *testing.T) {
			m, _ := setup(t)
			p := prepareInitializeTest(t, m)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var staged os.FileInfo
			var meter *guardBudget
			var spent int
			f := reviewedInitializeFaults{rename: func(src, dst string) error {
				var err error
				staged, err = os.Lstat(src)
				if err != nil {
					return err
				}
				if err = reviewedTrackRenameOriginal(src, dst); err != nil {
					return err
				}
				if interrupt == "replacement-root" {
					if err = os.Rename(dst, dst+".owned"); err != nil {
						return err
					}
					if err = os.Mkdir(dst, 0700); err != nil {
						return err
					}
				}
				if interrupt == "replacement-lock" {
					if err = os.Rename(filepath.Join(dst, "lock"), filepath.Join(dst, "original-lock")); err != nil {
						return err
					}
				}
				if interrupt == "replacement-root" || interrupt == "replacement-lock" {
					if err = os.WriteFile(filepath.Join(dst, "lock"), []byte("foreign-token"), 0600); err != nil {
						return err
					}
				}
				if interrupt != "exhaust-meter" {
					// Reproduces the P1: cancellation happens INSIDE the actual
					// successful rename seam, not the later after-publish seam.
					cancel()
				}
				return nil
			}}
			if interrupt == "exhaust-meter" {
				f.afterRename = func(g *guardBudget) {
					meter, spent = g, g.nodes
					if err := g.spend(reviewedAttachApplyNodes); !errors.Is(err, ErrAttachmentLimit) {
						t.Errorf("meter did not exhaust: %v", err)
					}
				}
			}
			r, err := applyReviewedInitialize(ctx, p, f)
			if err == nil || r.Outcome != "unknown" || r.Effects.Durability != "unconfirmed" || !r.CleanupHealthy {
				t.Fatalf("interrupted publication: %+v %v", r, err)
			}
			if interrupt == "replacement-root" {
				if r.Effects.Publication != "unconfirmed" || r.ReleaseHealthy {
					t.Fatal("replacement root treated as owned", r)
				}
				if readTest(t, filepath.Join(m.root, "lock")) != "foreign-token" {
					t.Fatal("replacement root lock removed")
				}
				if _, err := os.Stat(filepath.Join(m.root+".owned", "lock")); err != nil {
					t.Fatal("moved published store modified", err)
				}
				return
			}
			published, statErr := os.Lstat(m.root)
			if statErr != nil || !os.SameFile(staged, published) || r.Effects.Publication != "confirmed" {
				t.Fatalf("lost known publication: %+v %v", r, statErr)
			}
			files, _ := reviewedInitializeFiles(m.common)
			for rel, body := range files {
				if readTest(t, filepath.Join(m.root, rel)) != body {
					t.Fatalf("published file changed: %s", rel)
				}
			}
			if interrupt == "replacement-lock" {
				if r.ReleaseHealthy || readTest(t, filepath.Join(m.root, "lock")) != "foreign-token" {
					t.Fatal("replacement lock released", r)
				}
				return
			}
			if !r.ReleaseHealthy {
				t.Fatal("owned published lock was not released", r)
			}
			if _, err := os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
				t.Fatal("published lock left behind", err)
			}
			if interrupt == "exhaust-meter" {
				if !errors.Is(err, ErrAttachmentLimit) || meter == nil || meter.err != ErrAttachmentLimit || meter.nodes != spent {
					t.Fatal("execution meter reset or exhaustion hidden", err, meter)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation hidden", err)
			}
			assertInitializeNoScratch(t, m.dataRoot)
		})
	}
}

func TestReviewedInitializeShortLockTokenWrite(t *testing.T) {
	m, _ := setup(t)
	p := prepareInitializeTest(t, m)
	var lockPath, partialToken string
	r, err := applyReviewedInitialize(context.Background(), p, reviewedInitializeFaults{write: func(f *os.File, body []byte) (int, error) {
		if filepath.Base(f.Name()) == "lock" {
			lockPath, partialToken = f.Name(), string(body[:len(body)-1])
			return f.Write([]byte(partialToken))
		}
		return f.Write(body)
	}})
	if err == nil || r.Outcome != "unknown" || r.ReleaseHealthy || r.CleanupHealthy || r.Effects.Publication != "not_attempted" {
		t.Fatalf("incomplete lock token: %+v %v", r, err)
	}
	if lockPath == "" || readTest(t, lockPath) != partialToken {
		t.Fatal("unverified lock was removed or changed")
	}
	if _, err := os.Lstat(m.root); !os.IsNotExist(err) {
		t.Fatal("incomplete lock was published", err)
	}
}

func TestReviewedInitializeLegacyInitWinsPublication(t *testing.T) {
	m, _ := setup(t)
	p := prepareInitializeTest(t, m)
	var winner os.FileInfo
	var config string
	r, err := applyReviewedInitialize(context.Background(), p, reviewedInitializeFaults{rename: func(src, dst string) error {
		// A real cooperating legacy initializer creates and initializes the
		// final root while the reviewed operation owns only its sibling stage.
		if err := m.Init(); err != nil {
			return err
		}
		var err error
		winner, err = os.Lstat(dst)
		if err != nil {
			return err
		}
		config = readTest(t, filepath.Join(dst, "config.json"))
		writeTest(t, filepath.Join(dst, "winner-sentinel"), "legacy-winner")
		return reviewedTrackRenameOriginal(src, dst)
	}})
	if err == nil || r.Outcome != "partial" || r.ParentsCreated != len(p.Summary().Parents) || r.Effects.Publication != "not_published" || !r.ReleaseHealthy || !r.CleanupHealthy {
		t.Fatalf("legacy winner adopted or publication misreported: %+v %v", r, err)
	}
	after, statErr := os.Lstat(m.root)
	if statErr != nil || winner == nil || !os.SameFile(winner, after) || winner.Mode() != after.Mode() {
		t.Fatal("legacy winner replaced", statErr)
	}
	if readTest(t, filepath.Join(m.root, "config.json")) != config || readTest(t, filepath.Join(m.root, "winner-sentinel")) != "legacy-winner" {
		t.Fatal("legacy winner modified")
	}
	if _, err := m.Status(); err != nil {
		t.Fatal("legacy winner no longer readable", err)
	}
	assertInitializeNoScratch(t, m.dataRoot)
}

func TestReviewedInitializeFaults(t *testing.T) {
	for _, fault := range []string{"foreign-parent", "foreign-root", "EXDEV", "unsupported", "shortwrite", "filesync", "parent-sync", "publish-cancel", "publish-unknown", "verify", "durability", "foreign-lock", "release-sync", "cleanup"} {
		t.Run(fault, func(t *testing.T) {
			m, _ := setup(t)
			if fault != "foreign-parent" && fault != "parent-sync" {
				if err := os.Mkdir(m.dataRoot, 0700); err != nil {
					t.Fatal(err)
				}
			}
			p := prepareInitializeTest(t, m)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := reviewedInitializeFaults{}
			injected := errors.New("injected")
			f.before = func(event, path string) error {
				switch fault {
				case "foreign-parent":
					if event == "parent" {
						return os.Mkdir(path, 0700)
					}
				case "parent-sync":
					if event == "sync" {
						return injected
					}
				case "verify":
					if event == "verify" {
						return injected
					}
				case "durability":
					if event == "sync" && path == m.dataRoot {
						return injected
					}
				case "foreign-lock":
					if event == "release" {
						// Keep the original inode alive so replacement is unambiguous.
						if err := os.Rename(path, path+".foreign-backup"); err != nil {
							return err
						}
						return os.WriteFile(path, []byte("foreign"), 0600)
					}
				case "cleanup":
					if event == "stagefile" && filepath.Base(path) == "config.json" || event == "cleanup" {
						return injected
					}
				}
				return nil
			}
			f.after = func(event, path string) error {
				if fault == "publish-cancel" && event == "publish" {
					cancel()
				}
				return nil
			}
			switch fault {
			case "foreign-root":
				f.rename = func(src, dst string) error {
					if err := os.Mkdir(dst, 0700); err != nil {
						return err
					}
					writeTest(t, filepath.Join(dst, "winner"), "foreign")
					return reviewedTrackRenameOriginal(src, dst)
				}
			case "EXDEV":
				f.rename = func(string, string) error { return syscall.EXDEV }
			case "unsupported":
				f.rename = func(string, string) error { return syscall.EOPNOTSUPP }
			case "publish-unknown":
				f.rename = func(src, dst string) error {
					if err := reviewedTrackRenameOriginal(src, dst); err != nil {
						return err
					}
					return syscall.EIO
				}
			case "release-sync":
				f.sync = func(f *os.File) error {
					if f.Name() == m.root {
						return syscall.EIO
					}
					return f.Sync()
				}
			case "shortwrite":
				f.write = func(f *os.File, b []byte) (int, error) {
					if filepath.Base(f.Name()) == "config.json" {
						return f.Write(b[:len(b)-1])
					}
					return f.Write(b)
				}
			case "filesync":
				f.sync = func(f *os.File) error {
					if filepath.Base(f.Name()) == "config.json" {
						return io.ErrUnexpectedEOF
					}
					return f.Sync()
				}
			}
			r, err := applyReviewedInitialize(ctx, p, f)
			if err == nil {
				t.Fatalf("fault accepted %+v", r)
			}
			switch fault {
			case "publish-unknown":
				if r.Outcome != "unknown" || r.Effects.Publication != "unconfirmed" {
					t.Fatalf("uncertain rename %+v %v", r, err)
				}
				if _, e := os.Stat(filepath.Join(m.root, "config.json")); e != nil {
					t.Fatal("possibly published root removed", e)
				}
			case "publish-cancel", "verify", "durability", "foreign-lock", "release-sync":
				if r.Outcome != "unknown" || r.Effects.Publication != "confirmed" {
					t.Fatalf("lost publication %+v %v", r, err)
				}
				if _, e := os.Stat(filepath.Join(m.root, "config.json")); e != nil {
					t.Fatal("published root removed", e)
				}
				if fault == "foreign-lock" {
					if r.ReleaseHealthy || readTest(t, filepath.Join(m.root, "lock")) != "foreign" || r.Effects.Durability != "confirmed" {
						t.Fatal("foreign lock or confirmed effects lost", r)
					}
				}
			case "EXDEV", "unsupported", "foreign-root":
				if r.Outcome != "failed" || r.Effects.Publication != "not_published" || !r.CleanupHealthy || !r.ReleaseHealthy {
					t.Fatalf("nonpublication %+v %v", r, err)
				}
				if fault == "foreign-root" && readTest(t, filepath.Join(m.root, "winner")) != "foreign" {
					t.Fatal("foreign winner changed")
				}
			case "parent-sync":
				if r.Outcome != "unknown" || r.ParentsCreated != 1 {
					t.Fatalf("parent uncertainty %+v", r)
				}
			case "cleanup":
				if r.Outcome != "unknown" || r.CleanupHealthy {
					t.Fatal(r)
				}
			default:
				if r.Outcome != "failed" || !r.CleanupHealthy || !r.ReleaseHealthy {
					t.Fatalf("scratch failure %+v %v", r, err)
				}
			}
			if fault != "cleanup" {
				assertInitializeNoScratch(t, m.dataRoot)
			}
		})
	}
}

func TestReviewedInitializeValidateMetadataOnly(t *testing.T) {
	m, base := setup(t)
	p := prepareInitializeTest(t, m)
	// Validation is not a second source-Git probe, even on an unborn private repo.
	t.Setenv("PATH", base)
	if err := ValidateReviewedInitialize(context.Background(), p); err != nil {
		t.Fatal("metadata validation required Git", err)
	}
	if _, err := os.Lstat(m.dataRoot); !os.IsNotExist(err) {
		t.Fatal("validation created DataRoot", err)
	}
}

func TestReviewedInitializeManagedMarkers(t *testing.T) {
	for _, marker := range []string{".ygg-post-checkout.json", "post-checkout.ygg-original"} {
		t.Run(marker, func(t *testing.T) {
			m, _ := setup(t)
			writeTest(t, filepath.Join(m.common, "hooks", marker), "sentinel")
			if _, err := PrepareReviewedInitialize(context.Background(), m.worktree, m.dataRoot); err == nil {
				t.Fatal("managed marker accepted")
			}
			if _, err := os.Lstat(m.dataRoot); !os.IsNotExist(err) {
				t.Fatal("refusal wrote DataRoot", err)
			}
		})
	}
}

func TestReviewedInitializeLinkedScopeDrift(t *testing.T) {
	for _, change := range []string{"common", "backlink", "commondir", "stable"} {
		t.Run(change, func(t *testing.T) {
			m, base := setup(t)
			linked := filepath.Join(base, "linked")
			gitTest(t, m.worktree, "worktree", "add", "--detach", linked, "HEAD")
			p, err := PrepareReviewedInitialize(context.Background(), linked, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "common":
				if err = os.Chmod(m.common, 0750); err != nil {
					t.Fatal(err)
				}
			case "backlink":
				writeTest(t, filepath.Join(p.e.admin, "gitdir"), m.worktree+"/.git\n")
			case "commondir":
				writeTest(t, filepath.Join(p.e.admin, "commondir"), "../../missing\n")
			}
			err = ValidateReviewedInitialize(context.Background(), p)
			if change != "stable" {
				if err == nil {
					t.Fatal("linked scope drift accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r, err := ApplyReviewedInitialize(context.Background(), p); err != nil || r.Outcome != "succeeded" {
				t.Fatal(r, err)
			}
			// Existing legacy mutators recognize the deterministic empty layout.
			requireInit(t, m)
			writeTest(t, m.source("legacy-secret"), "legacy\n")
			requireTrack(t, m, "legacy-secret")
		})
	}
}

func TestReviewedInitializePartialParentsAndStageReplacement(t *testing.T) {
	t.Run("partial-parents", func(t *testing.T) {
		m, base := setup(t)
		p, err := PrepareReviewedInitialize(context.Background(), m.worktree, filepath.Join(base, "one/two/data"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := applyReviewedInitialize(context.Background(), p, reviewedInitializeFaults{before: func(event, path string) error {
			if event == "parent" && path == filepath.Join(base, "one/two") {
				return io.ErrUnexpectedEOF
			}
			return nil
		}})
		if err == nil || r.Outcome != "partial" || r.ParentsCreated != 1 || r.Effects.Parents != "confirmed" || !r.CleanupHealthy {
			t.Fatal(r, err)
		}
	})
	t.Run("foreign-stage", func(t *testing.T) {
		m, _ := setup(t)
		p := prepareInitializeTest(t, m)
		var stage string
		r, err := applyReviewedInitialize(context.Background(), p, reviewedInitializeFaults{after: func(event, path string) error {
			if event == "stage" {
				stage = path
				if err := os.Rename(path, path+".retained"); err != nil {
					return err
				}
				if err := os.Mkdir(path, 0700); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(path, "foreign"), []byte("sentinel"), 0600)
			}
			return nil
		}})
		if err == nil || r.Outcome != "unknown" || r.ReleaseHealthy || r.CleanupHealthy || stage == "" {
			t.Fatal(r, err)
		}
		if readTest(t, filepath.Join(stage, "foreign")) != "sentinel" {
			t.Fatal("foreign stage changed")
		}
		if _, err := os.Stat(filepath.Join(stage+".retained", "lock")); err != nil {
			t.Fatal("moved stage modified", err)
		}
	})
}
