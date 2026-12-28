package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

func trackReviewedFixture(t *testing.T) (*Manager, *ReviewedTrackPlan) {
	t.Helper()
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("local/new.env"), "approved body\n")
	p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "local/new.env")
	if err != nil {
		t.Fatal(err)
	}
	return m, p
}

func TestReviewedTrackInitialAndOneShot(t *testing.T) {
	m, p := trackReviewedFixture(t)
	s := p.Summary()
	if s.Path != "local/new.env" || s.SizeBytes != 14 || !strings.HasPrefix(s.BackupRef, "imports/track-") || filepath.IsAbs(s.BackupRef) || s.PriorCheckpoint != "" || !reflect.DeepEqual(s.CentralParents, []string{"local"}) {
		t.Fatalf("summary: %+v", s)
	}
	s.CentralParents[0] = "foreign"
	if p.Summary().CentralParents[0] != "local" {
		t.Fatal("summary aliases authority")
	}
	if err := ValidateReviewedTrack(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
		t.Fatal("preview lock")
	}
	if _, err := os.Lstat(m.central(s.Path)); !os.IsNotExist(err) {
		t.Fatal("preview copy")
	}
	copyPlan := *p
	if err := ValidateReviewedTrack(context.Background(), &copyPlan); err == nil {
		t.Fatal("copied plan validated")
	}
	if _, err := ApplyReviewedTrack(context.Background(), &copyPlan); err == nil {
		t.Fatal("copied plan applied")
	}
	r, err := ApplyReviewedTrack(context.Background(), p)
	if err != nil || r.Outcome != "succeeded" || !r.ReleaseHealthy || !r.CleanupHealthy || r.BytesAcquired != 14 || r.NewCheckpoint == "" {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if r.Effects != (TrackEffects{"confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed", "confirmed"}) {
		t.Fatalf("effects: %+v", r.Effects)
	}
	if !m.linked(s.Path) || readTest(t, m.central(s.Path)) != "approved body\n" || readTest(t, filepath.Join(m.root, s.BackupRef)) != "approved body\n" {
		t.Fatal("missing retained data")
	}
	st, err := os.Lstat(filepath.Join(m.root, s.BackupRef))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("backup privacy", err)
	}
	if got := gitTest(t, m.private(), "show", "HEAD:files/local/new.env"); got != "approved body" {
		t.Fatal("checkpoint body")
	}
	if _, err = ApplyReviewedTrack(context.Background(), p); err == nil {
		t.Fatal("reused plan")
	}
	if err = ValidateReviewedTrack(context.Background(), p); err == nil {
		t.Fatal("consumed validation")
	}
	trackReviewedNoScratch(t, m)
}

func trackReviewedNoScratch(t *testing.T, m *Manager) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
		t.Fatal("lock retained")
	}
	for _, dir := range []string{m.root, filepath.Dir(filepath.Join(m.common, "info", "exclude"))} {
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".ygg-write-") {
				t.Fatal("temporary retained")
			}
		}
	}
}

func TestReviewedTrackImportOnlyPreservesCommittedVersions(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("old.env"), "committed")
	requireTrack(t, m, "old.env")
	old := gitTest(t, m.private(), "rev-parse", "HEAD")
	writeTest(t, m.central("old.env"), "UNSNAPSHOTTED")
	writeTest(t, m.source("new.env"), "new")
	if err := os.Chmod(m.central("old.env"), 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(m.central("old.env"), 0600)
	p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env")
	if err != nil {
		t.Fatal(err)
	}
	// Unrelated live canonical bodies are neither frozen nor snapshotted.
	if err = os.Chmod(m.central("old.env"), 0600); err != nil {
		t.Fatal(err)
	}
	writeTest(t, m.central("old.env"), "UNSNAPSHOTTED AGAIN")
	if err = os.Chmod(m.central("old.env"), 0000); err != nil {
		t.Fatal(err)
	}
	r, err := ApplyReviewedTrack(context.Background(), p)
	if err != nil || r.Outcome != "succeeded" || r.OldCheckpoint != old {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if gitTest(t, m.private(), "show", "HEAD:files/old.env") != "committed" {
		t.Fatal("snapshotted unrelated live body")
	}
	if err = os.Chmod(m.central("old.env"), 0600); err != nil {
		t.Fatal(err)
	}
	if readTest(t, m.central("old.env")) != "UNSNAPSHOTTED AGAIN" {
		t.Fatal("modified live body")
	}
}

func TestReviewedTrackPreviewContentFree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-rejecting permissions require non-root")
	}
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("no-read.env"), "private sentinel never previewed")
	if err := os.Chmod(m.source("no-read.env"), 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(m.source("no-read.env"), 0600)
	if f, err := os.Open(m.source("no-read.env")); err == nil {
		f.Close()
		t.Fatal("fixture permits body read")
	}
	ctx, cancel := context.WithCancel(context.Background())
	p, err := PrepareReviewedTrack(ctx, m.worktree, m.dataRoot, "no-read.env")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateReviewedTrack(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

func TestReviewedTrackLiteralAndInitialRefusals(t *testing.T) {
	for _, path := range []string{"", "a/", "a/../b", "./a", ".git/config", "a//b", ".gitignore", "/absolute"} {
		t.Run(path, func(t *testing.T) {
			m, _ := setup(t)
			requireInit(t, m)
			if _, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, path); err == nil {
				t.Fatal("accepted invalid literal")
			}
		})
	}
	for _, path := range []string{"~literal", "$literal", "a*b", " leading and trailing "} {
		t.Run(path, func(t *testing.T) {
			m, _ := setup(t)
			requireInit(t, m)
			writeTest(t, m.source(path), "literal")
			p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, path)
			if err != nil || p.Summary().Path != path {
				t.Fatal("normalized literal", err)
			}
		})
	}
	for _, kind := range []string{"uninitialized", "v1", "directory", "symlink", "hardlink", "executable", "tracked", "central-leftover", "source-parent-link", "nested-repo", "managed", "subdirectory", "oversize", "history-extra", "mapping-alias"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := setup(t)
			if kind != "uninitialized" {
				requireInit(t, m)
			}
			path, target := "local/value", m.worktree
			writeTest(t, m.source(path), "original")
			switch kind {
			case "v1":
				writeTest(t, filepath.Join(m.root, "config.json"), `{"version":1,"source_common_dir":`+quotedTrackString(t, m.common)+`,"managed_paths":[]}`)
			case "directory":
				path = "local"
			case "symlink":
				os.Remove(m.source(path))
				if err := os.Symlink("../public.txt", m.source(path)); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(m.source(path), m.source("second")); err != nil {
					t.Fatal(err)
				}
			case "executable":
				if err := os.Chmod(m.source(path), 0700); err != nil {
					t.Fatal(err)
				}
			case "tracked":
				path = "public.txt"
			case "central-leftover":
				writeTest(t, m.central(path), "foreign")
			case "source-parent-link":
				if err := os.Rename(m.source("local"), m.source("real")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("real", m.source("local")); err != nil {
					t.Fatal(err)
				}
			case "nested-repo":
				writeTest(t, m.source("local/.git"), "refuse without reading")
			case "managed":
				writeTest(t, filepath.Join(m.common, "hooks", ".ygg-post-checkout.json"), "{}")
			case "subdirectory":
				target = m.source("local")
			case "oversize":
				f, err := os.OpenFile(m.source(path), os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				err = f.Truncate((8 << 20) + 1)
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
			case "history-extra":
				writeTest(t, filepath.Join(m.private(), ".git", "packed-refs"), "foreign")
			case "mapping-alias":
				requireTrack(t, m, path)
			}
			if _, err := PrepareReviewedTrack(context.Background(), target, m.dataRoot, path); err == nil {
				t.Fatal("unsafe preview accepted")
			}
		})
	}
}

func quotedTrackString(t *testing.T, s string) string {
	t.Helper()
	// Fixture paths contain no quote, slash escapes, or control characters.
	return `"` + s + `"`
}

func TestReviewedTrackOriginalWitnessDrift(t *testing.T) {
	for _, kind := range []string{"source", "restored-mtime", "config", "exclude", "source-parent", "central-parent", "backup-leftover", "history"} {
		t.Run(kind, func(t *testing.T) {
			m, p := trackReviewedFixture(t)
			s := p.Summary()
			switch kind {
			case "source":
				writeTest(t, m.source(s.Path), "different size")
			case "restored-mtime":
				st, err := os.Stat(m.source(s.Path))
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)
				writeTest(t, m.source(s.Path), "approved body\n")
				if err = os.Chtimes(m.source(s.Path), st.ModTime(), st.ModTime()); err != nil {
					t.Fatal(err)
				}
			case "config":
				writeTest(t, filepath.Join(m.root, "config.json"), string(p.e.oldConfig)+" ")
			case "exclude":
				writeTest(t, p.e.exclude.path, "# changed\n")
			case "source-parent":
				if err := os.Rename(m.source("local"), m.source("retained")); err != nil {
					t.Fatal(err)
				}
				writeTest(t, m.source(s.Path), "approved body\n")
			case "central-parent":
				if err := os.Mkdir(filepath.Dir(m.central(s.Path)), 0700); err != nil {
					t.Fatal(err)
				}
			case "backup-leftover":
				writeTest(t, filepath.Join(m.root, s.BackupRef), "foreign")
			case "history":
				writeTest(t, filepath.Join(m.private(), ".git", "HEAD"), "ref: refs/heads/other\n")
			}
			if err := ValidateReviewedTrack(context.Background(), p); err == nil {
				t.Fatal("drift validation accepted")
			}
			r, err := ApplyReviewedTrack(context.Background(), p)
			if err == nil || r.Outcome != "failed" || r.BytesAcquired != 0 || r.Effects.Central != "not_attempted" {
				t.Fatalf("drift applied: %+v %v", r, err)
			}
		})
	}
}

func TestReviewedTrackCancellationAfterEffectsRetainsData(t *testing.T) {
	for _, effect := range []string{"staging-created", "staging", "parent", "central", "objects", "checkpoint", "exclude-temp", "exclude", "backup", "link", "config-temp", "config"} {
		t.Run(effect, func(t *testing.T) {
			m, p := trackReviewedFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			seen := false
			r, err := applyReviewedTrack(ctx, p, func(x *reviewedTrackExecution) {
				x.after = func(at string) {
					if at == effect {
						seen = true
						cancel()
					}
				}
			})
			if !seen || !errors.Is(err, context.Canceled) || r.Outcome == "succeeded" || !r.ReleaseHealthy || !r.CleanupHealthy {
				t.Fatalf("cancel %s: %+v %v seen=%v", effect, r, err, seen)
			}
			if r.Effects.Central == "confirmed" && readTest(t, m.central(p.Summary().Path)) != "approved body\n" {
				t.Fatal("central lost")
			}
			if r.Effects.Backup == "confirmed" {
				if readTest(t, filepath.Join(m.root, p.Summary().BackupRef)) != "approved body\n" {
					t.Fatal("original lost")
				}
			} else if readTest(t, m.source(p.Summary().Path)) != "approved body\n" {
				t.Fatal("source lost")
			}
			trackReviewedNoScratch(t, m)
		})
	}
}

func TestReviewedTrackDoesNotAdoptForeignEffects(t *testing.T) {
	for _, effect := range []string{"central", "backup", "link", "config"} {
		t.Run(effect, func(t *testing.T) {
			m, p := trackReviewedFixture(t)
			r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
				x.before = func(at string) {
					if at != effect {
						return
					}
					switch effect {
					case "central":
						writeTest(t, m.central(p.Summary().Path), "foreign")
					case "backup":
						writeTest(t, filepath.Join(m.root, p.Summary().BackupRef), "foreign")
					case "link":
						writeTest(t, m.source(p.Summary().Path), "foreign")
					case "config":
						writeTest(t, filepath.Join(m.root, "config.json"), string(p.e.oldConfig)+" ")
					}
				}
			})
			if err == nil || r.Outcome == "succeeded" {
				t.Fatalf("foreign accepted: %+v %v", r, err)
			}
			if effect == "central" && readTest(t, m.central(p.Summary().Path)) != "foreign" {
				t.Fatal("overwrote central")
			}
			if effect == "backup" && readTest(t, filepath.Join(m.root, p.Summary().BackupRef)) != "foreign" {
				t.Fatal("overwrote backup")
			}
			if effect == "link" && readTest(t, m.source(p.Summary().Path)) != "foreign" {
				t.Fatal("overwrote source")
			}
			if effect == "link" || effect == "config" {
				if readTest(t, filepath.Join(m.root, p.Summary().BackupRef)) != "approved body\n" {
					t.Fatal("backup pruned")
				}
			}
		})
	}
}

func TestReviewedTrackBadReleaseIsUnknown(t *testing.T) {
	m, p := trackReviewedFixture(t)
	r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
		x.beforeRelease = func(path string) { writeTest(t, path, "foreign lock") }
	})
	if err == nil || r.ReleaseHealthy || r.Outcome != "unknown" {
		t.Fatalf("bad release: %+v %v", r, err)
	}
	if readTest(t, filepath.Join(m.root, "lock")) != "foreign lock" {
		t.Fatal("deleted foreign lock")
	}
}

func TestReviewedTrackEXDEVNeverCopiesOrDeletesOriginal(t *testing.T) {
	m, p := trackReviewedFixture(t)
	original, err := os.Lstat(m.source(p.Summary().Path))
	if err != nil {
		t.Fatal(err)
	}
	r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
		x.renameOriginal = func(string, string) error { return syscall.EXDEV }
	})
	if err == nil || r.Outcome == "succeeded" || r.Effects.SourceLink != "not_attempted" || r.Effects.Config != "not_attempted" || r.Effects.Central != "confirmed" {
		t.Fatalf("EXDEV: %+v %v", r, err)
	}
	retained, err := os.Lstat(m.source(p.Summary().Path))
	if err != nil || !os.SameFile(original, retained) {
		t.Fatal("source replaced/deleted", err)
	}
	if readTest(t, m.source(p.Summary().Path)) != "approved body\n" {
		t.Fatal("source changed")
	}
	if _, err = os.Lstat(filepath.Join(m.root, p.Summary().BackupRef)); !os.IsNotExist(err) {
		t.Fatal("copy/delete fallback")
	}
	trackReviewedNoScratch(t, m)
}

func TestReviewedTrackBackupPrivacyTransition(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("private.env"), "body")
	if err := os.Chmod(m.source("private.env"), 0644); err != nil {
		t.Fatal(err)
	}
	original, err := os.Lstat(m.source("private.env"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "private.env")
	if err != nil {
		t.Fatal(err)
	}
	r, err := ApplyReviewedTrack(context.Background(), p)
	if err != nil || r.Outcome != "succeeded" {
		t.Fatalf("privacy: %+v %v", r, err)
	}
	backup, err := os.Lstat(filepath.Join(m.root, p.Summary().BackupRef))
	if err != nil || !os.SameFile(original, backup) || backup.Mode().Perm() != 0600 {
		t.Fatal("backup not original private inode", err)
	}
}

func TestReviewedTrackNoGitUnderLeaseAndNoStderrLeak(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "lease", true: "stderr"}[fail], func(t *testing.T) {
			m, p := trackReviewedFixture(t)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(t.TempDir(), "bin")
			script := "#!/bin/sh\nif [ -e \"$TRACK_TEST_LOCK\" ]; then exit 91; fi\nexec \"$TRACK_TEST_GIT\" \"$@\"\n"
			if fail {
				script = "#!/bin/sh\nprintf '%s' 'PRIVATE_STDERR_SENTINEL' >&2\nexit 92\n"
			}
			writeTest(t, filepath.Join(bin, "git"), script)
			if err = os.Chmod(filepath.Join(bin, "git"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TRACK_TEST_LOCK", filepath.Join(m.root, "lock"))
			t.Setenv("TRACK_TEST_GIT", git)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			r, err := ApplyReviewedTrack(context.Background(), p)
			if !fail && (err != nil || r.Outcome != "succeeded") {
				t.Fatalf("Git under lease or failure: %+v %v", r, err)
			}
			if fail && (!errors.Is(err, ErrAttachmentBlocked) || strings.Contains(err.Error(), "SENTINEL") || r.BytesAcquired != 0) {
				t.Fatalf("unsafe error: %+v %v", r, err)
			}
		})
	}
}

func TestReviewedTrackForeignTemporaryIsNotCleaned(t *testing.T) {
	m, p := trackReviewedFixture(t)
	var foreign string
	r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
		x.after = func(effect string) {
			if effect != "exclude-temp" {
				return
			}
			paths, err := filepath.Glob(filepath.Join(filepath.Dir(p.e.exclude.path), ".ygg-write-*"))
			if err != nil || len(paths) != 1 {
				t.Fatal("temporary fixture", err)
			}
			foreign = paths[0]
			if err = os.Rename(foreign, foreign+"-retained"); err != nil {
				t.Fatal(err)
			}
			writeTest(t, foreign, "foreign temp")
		}
	})
	if err == nil || r.Outcome != "unknown" || r.CleanupHealthy || !r.ReleaseHealthy {
		t.Fatalf("cleanup: %+v %v", r, err)
	}
	if foreign == "" || readTest(t, foreign) != "foreign temp" {
		t.Fatal("removed foreign temporary")
	}
	if readTest(t, m.source(p.Summary().Path)) != "approved body\n" {
		t.Fatal("source changed")
	}
}

func TestReviewedTrackExcludeProposalOnlyAddsCandidate(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("old.env"), "previously imported")
	requireTrack(t, m, "old.env")
	exclude := filepath.Join(m.common, "info", "exclude")
	// Simulate a caller removing the old mapping's rule. Reviewing a different
	// one-file import does not consent to repairing that unrelated mapping.
	const previous = "# caller intentionally removed the old mapping rule\n"
	writeTest(t, exclude, previous)
	writeTest(t, m.source("new.env"), "new import")
	p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(p.e.exclude.next); got != previous+"/new.env\n" {
		t.Fatalf("proposal exceeds candidate scope: %q", got)
	}
	if got := readTest(t, exclude); got != previous {
		t.Fatal("preview changed exclude")
	}
	r, err := ApplyReviewedTrack(context.Background(), p)
	if err != nil || r.Outcome != "succeeded" {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if got := readTest(t, exclude); got != previous+"/new.env\n" {
		t.Fatalf("published unrelated rule: %q", got)
	}
	if _, err = m.sourceGit("check-ignore", "-q", "--no-index", "--", "new.env"); err != nil {
		t.Fatal("candidate is not ignored", err)
	}
	_, err = m.sourceGit("check-ignore", "-q", "--no-index", "--", "old.env")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("old mapping's missing rule was repaired or check failed", err)
	}
	trackReviewedNoScratch(t, m)
}

// This is deliberately a success regression, not an expected-limit test. Keep
// it failing if an ordinary checkout exhausts the fixed resource contract; no
// retry, budget reset, larger cap, or ownership-proof optimization belongs here.
func TestReviewedTrackRealisticResourceBudget(t *testing.T) {
	m, _ := setup(t) // includes one tracked public.txt entry
	for i := 0; i < 206; i++ {
		writeTest(t, m.source(fmt.Sprintf("src/component-%03d.go", i)), "package fixture\n")
	}
	gitTest(t, m.worktree, "add", "--", "src")
	gitTest(t, m.worktree, "commit", "-m", "Realistic source inventory")
	if got := len(strings.Split(strings.TrimSuffix(gitTest(t, m.worktree, "ls-files", "-z"), "\x00"), "\x00")); got != 207 {
		t.Fatalf("tracked fixture entries: %d, want 207", got)
	}
	requireInit(t, m)
	committed := map[string]string{
		".env.local":              "committed root settings",
		"local/settings.env":      "committed nested settings",
		"local/scripts/tool.conf": "committed directory child",
	}
	for path, body := range committed {
		writeTest(t, m.source(path), body)
	}
	for _, path := range []string{".env.local", "local/settings.env", "local/scripts"} {
		requireTrack(t, m, path)
	}
	oldOID := gitTest(t, m.private(), "rev-parse", "HEAD")
	for path := range committed {
		writeTest(t, m.central(path), "unsnapshotted live change")
	}
	writeTest(t, m.central("local/scripts/live-only.conf"), "unsnapshotted new child")
	const candidate = "local/new.env"
	const candidateBody = "approved new regular file"
	writeTest(t, m.source(candidate), candidateBody)

	costs := make(map[string]int)
	calls := make(map[string]int)
	lastFence, lastCompleted := "none", "none"
	meter := reviewedTrackMeter(func(phase string, used, total int) {
		costs[phase] += used
		calls[phase]++
		if strings.HasPrefix(phase, "apply.fence.") || phase == "preview.ownership" || phase == "preview.history" {
			t.Logf("%s: charged=%d cumulative=%d", phase, used, total)
		}
	})
	defer func() {
		var phases []string
		for phase := range costs {
			phases = append(phases, phase)
		}
		sort.Strings(phases)
		for _, phase := range phases {
			t.Logf("%s: charged=%d calls=%d", phase, costs[phase], calls[phase])
		}
		for _, scope := range []string{"preview", "apply"} {
			t.Logf("%s breakdown: total=%d ownership=%d history=%d other=%d", scope, costs[scope+".total"], costs[scope+".ownership"], costs[scope+".history"], costs[scope+".total"]-costs[scope+".ownership"]-costs[scope+".history"])
		}
		t.Logf("boundary: last fence=%s last completed effect=%s", lastFence, lastCompleted)
	}()
	// This is the identical prepare implementation used by the public API,
	// with only a private counter observer and the unchanged 16,384-node cap.
	p, err := prepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, candidate, meter)
	if err != nil {
		t.Log("boundary: preview capture failed; apply not attempted without a valid plan")
		if st, statErr := os.Lstat(m.source(candidate)); statErr != nil || !st.Mode().IsRegular() {
			t.Fatal("preview changed the original source", statErr)
		}
		if _, statErr := os.Lstat(m.central(candidate)); !os.IsNotExist(statErr) {
			t.Fatal("preview published central data", statErr)
		}
		if gitTest(t, m.private(), "rev-parse", "HEAD") != oldOID {
			t.Fatal("preview changed the checkpoint")
		}
		trackReviewedNoScratch(t, m)
		t.Fatal("ordinary fixture preview failed", err)
	}
	r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
		x.meter = meter
		x.before = func(effect string) { lastFence = effect }
		x.after = func(effect string) { lastCompleted = effect }
	})
	t.Logf("apply: outcome=%s effects=%+v bytes=%d release=%v cleanup=%v error=%v", r.Outcome, r.Effects, r.BytesAcquired, r.ReleaseHealthy, r.CleanupHealthy, err)
	if calls["ownership.full_scan"] != 2 || costs["preview.total"] > guardNodes || costs["apply.total"] > 4*guardNodes {
		t.Error("scan caching or unchanged resource contract violated", costs, calls)
	}
	if calls["ownership.inventory"] != 4 || calls["ownership.alias_compare"] != 414 {
		t.Error("duplicate admin/name comparison work", calls)
	}
	if err != nil || r.Outcome != "succeeded" {
		t.Errorf("ordinary fixture import must complete within the unchanged 65,536-node cap: %v", err)
	}
	if !r.ReleaseHealthy || !r.CleanupHealthy {
		t.Error("unhealthy release/cleanup")
	}
	if r.Effects.Central == "confirmed" && readTest(t, m.central(candidate)) != candidateBody {
		t.Error("published central data lost")
	}
	if r.Effects.Backup == "confirmed" {
		if readTest(t, filepath.Join(m.root, p.Summary().BackupRef)) != candidateBody {
			t.Error("retained original backup lost")
		}
	} else if readTest(t, m.source(candidate)) != candidateBody {
		t.Error("source original lost before backup")
	}
	if r.Effects.SourceLink == "confirmed" && !m.linked(candidate) {
		t.Error("published source link lost")
	}
	for path, body := range committed {
		if gitTest(t, m.private(), "show", "HEAD:files/"+path) != body {
			t.Error("import checkpoint replaced an existing committed version")
		}
		if readTest(t, m.central(path)) != "unsnapshotted live change" {
			t.Error("unrelated live canonical body changed")
		}
	}
	if strings.Contains(gitTest(t, m.private(), "ls-tree", "-r", "--name-only", "HEAD"), "live-only.conf") {
		t.Error("import checkpoint snapshotted a new unrelated live child")
	}
	if readTest(t, m.central("local/scripts/live-only.conf")) != "unsnapshotted new child" {
		t.Error("unrelated live child changed")
	}
	if r.Effects.Checkpoint == "confirmed" && r.OldCheckpoint != oldOID {
		t.Error("wrong expected-old checkpoint")
	}
	if r.Effects.Config != "confirmed" && readTest(t, filepath.Join(m.root, "config.json")) != string(p.e.oldConfig) {
		t.Error("config changed before final publication")
	}
	trackReviewedNoScratch(t, m)
}
