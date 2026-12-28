package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewedTrackSelectedPackedHEADOnlyOwnedRefused(t *testing.T) {
	m, base := setup(t)
	requireInit(t, m)
	target := filepath.Join(base, "selected")
	gitTest(t, m.worktree, "worktree", "add", "-b", "selected", target)
	path := filepath.Join(target, "owned.env")
	writeTest(t, path, "HEAD-owned original")
	gitTest(t, target, "add", "--", "owned.env")
	gitTest(t, target, "commit", "-m", "Selected HEAD-only mapping")
	gitTest(t, target, "rm", "--cached", "--", "owned.env")
	gitTest(t, m.worktree, "pack-refs", "--all")
	if _, err := os.Lstat(filepath.Join(m.common, "refs", "heads", "selected")); !os.IsNotExist(err) {
		t.Fatal("selected loose ref must be absent", err)
	}
	if strings.Contains(gitTest(t, target, "ls-files", "-z"), "owned.env\x00") {
		t.Fatal("candidate must not be in selected index")
	}
	if !strings.Contains(gitTest(t, target, "ls-tree", "-r", "--name-only", "-z", "HEAD"), "owned.env\x00") {
		t.Fatal("candidate must be in selected packed HEAD")
	}
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0600)
	original, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	version, err := reviewedTrackVersion(original)
	if err != nil {
		t.Fatal(err)
	}
	config := readTest(t, filepath.Join(m.root, "config.json"))
	// An unrelated eligible candidate must still inventory this selected HEAD,
	// not merely fail a later bogus-unborn check for the owned candidate.
	writeTest(t, filepath.Join(target, "unowned.env"), "unrelated original")
	calls := make(map[string]int)
	unowned, err := prepareReviewedTrack(context.Background(), target, m.dataRoot, "unowned.env", func(phase string, used, total int) { calls[phase]++ })
	if err != nil {
		t.Fatal("eligible candidate in packed linked worktree refused", err)
	}
	selectedOID := gitTest(t, target, "rev-parse", "--verify", "HEAD")
	if unowned.e.ownership.oids[unowned.e.admin] != selectedOID || calls["ownership.inventory"] != 8 {
		t.Fatal("selected packed HEAD was not resolved and inventoried in both captures", calls)
	}
	if _, err = PrepareReviewedTrack(context.Background(), target, m.dataRoot, "owned.env"); !errors.Is(err, ErrAttachmentBlocked) {
		t.Fatal("packed selected HEAD-owned candidate accepted", err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	afterVersion, err := reviewedTrackVersion(after)
	if err != nil || afterVersion != version {
		t.Fatal("preview changed original source", err)
	}
	if readTest(t, filepath.Join(m.root, "config.json")) != config {
		t.Fatal("preview changed configuration")
	}
	for _, destination := range []string{m.central("owned.env"), filepath.Join(m.root, "imports"), filepath.Join(m.private(), ".git", "refs", "heads", "main")} {
		if _, err = os.Lstat(destination); !os.IsNotExist(err) {
			t.Fatal("preview published durable effect", destination, err)
		}
	}
	trackReviewedNoScratch(t, m)
}

func TestReviewedTrackGenuineUnbornSourceHEAD(t *testing.T) {
	for _, kind := range []string{"main-no-index", "main-orphan-index", "selected-orphan-packed-common"} {
		t.Run(kind, func(t *testing.T) {
			var m *Manager
			var target string
			if kind == "main-no-index" {
				base := t.TempDir()
				target = filepath.Join(base, "source")
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				gitTest(t, target, "init", "--template=", "--initial-branch=main")
				var err error
				m, err = New(target, filepath.Join(base, "data"))
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var base string
				m, base = setup(t)
				target = m.worktree
				if kind == "selected-orphan-packed-common" {
					target = filepath.Join(base, "selected")
					gitTest(t, m.worktree, "worktree", "add", "-b", "selected", target)
					gitTest(t, m.worktree, "pack-refs", "--all")
				}
				gitTest(t, target, "checkout", "--orphan", "unborn")
			}
			requireInit(t, m)
			writeTest(t, filepath.Join(target, "new.env"), "approved unborn source")
			counts, calls := make(map[string]int), make(map[string]int)
			p, err := prepareReviewedTrack(context.Background(), target, m.dataRoot, "new.env", func(phase string, used, total int) { counts[phase] += used; calls[phase]++ })
			if err != nil {
				t.Fatal("genuine unborn refused", err)
			}
			selectedAdmin := p.e.admin
			if oid, ok := p.e.ownership.oids[selectedAdmin]; !ok || oid != "" {
				t.Fatal("missing explicit verified unborn result", oid, ok)
			}
			wantInventories := 2 // two captures, each containing only the unborn index
			if kind == "selected-orphan-packed-common" {
				wantInventories = 6
			} // main index+HEAD, selected index, twice
			if calls["ownership.inventory"] != wantInventories {
				t.Fatal("incorrect unborn inventory coverage", calls)
			}
			r, err := ApplyReviewedTrack(context.Background(), p)
			if err != nil || r.Outcome != "succeeded" || !r.ReleaseHealthy || !r.CleanupHealthy {
				t.Fatalf("unborn import: %+v %v", r, err)
			}
			if readTest(t, filepath.Join(target, "new.env")) != "approved unborn source" {
				t.Fatal("unborn import lost bytes")
			}
			trackReviewedNoScratch(t, m)
		})
	}
}

// Prove that Git really would consult the default file with global config
// disabled. This fixture query intentionally lacks the production override.
func trackAssertDefaultIgnoreActive(t *testing.T, m *Manager, file, pattern string) {
	t.Helper()
	cmd := exec.Command("git", "--git-dir="+m.common, "--work-tree="+m.worktree,
		"check-ignore", "-v", "-z", "--non-matching", "--no-index", "--stdin")
	cmd.Dir, cmd.Env = m.worktree, gitEnvironment()
	cmd.Stdin = strings.NewReader("new.env\x00")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatal("default-ignore fixture query failed", err)
		}
	}
	fields := bytes.Split(out, []byte{0})
	if len(fields) != 5 || string(fields[0]) != file || string(fields[2]) != pattern || string(fields[3]) != "new.env" || len(fields[4]) != 0 {
		t.Fatal("fixture did not activate the intended default global ignore input")
	}
}

func TestReviewedTrackDefaultGlobalIgnoreNoninterference(t *testing.T) {
	for _, layout := range []string{"xdg", "home-fallback"} {
		for _, variant := range []string{"initial-positive", "initial-negative", "positive-to-negative-under-lease", "negative-to-positive-under-lease"} {
			t.Run(layout+"/"+variant, func(t *testing.T) {
				m, _ := setup(t)
				requireInit(t, m)
				home := t.TempDir()
				t.Setenv("HOME", home)
				configRoot := filepath.Join(home, ".config")
				t.Setenv("XDG_CONFIG_HOME", "")
				if layout == "xdg" {
					configRoot = filepath.Join(home, "xdg")
					t.Setenv("XDG_CONFIG_HOME", configRoot)
				}
				file := filepath.Join(configRoot, "git", "ignore")
				pattern := "/new.env"
				if variant == "initial-negative" || variant == "negative-to-positive-under-lease" {
					pattern = "!/new.env"
				}
				writeTest(t, file, pattern+"\n")
				globalOriginal, err := os.Lstat(file)
				if err != nil {
					t.Fatal(err)
				}
				writeTest(t, m.source("new.env"), "approved")
				trackAssertDefaultIgnoreActive(t, m, file, pattern)
				p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env")
				if err != nil {
					t.Fatal("unreviewed global input affected preview eligibility", err)
				}
				if err = ValidateReviewedTrack(context.Background(), p); err != nil {
					t.Fatal(err)
				}
				expected := pattern + "\n"
				changed := false
				r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
					x.beforeLease = func(effect string) {
						if effect != "central" || !strings.HasSuffix(variant, "under-lease") {
							return
						}
						// This runs AFTER outside probes but BEFORE the locked fence.
						// An unpinned default ignore file must not become a dependency.
						expected = "!/new.env\n"
						if variant == "negative-to-positive-under-lease" {
							expected = "/new.env\n"
						}
						writeTest(t, file, expected)
						changed = true
					}
				})
				if err != nil || r.Outcome != "succeeded" || !r.ReleaseHealthy || !r.CleanupHealthy {
					t.Fatalf("default global input affected effects: %+v %v", r, err)
				}
				if changed != strings.HasSuffix(variant, "under-lease") {
					t.Fatal("drift injection did not run")
				}
				globalAfter, err := os.Lstat(file)
				if err != nil || !os.SameFile(globalOriginal, globalAfter) || globalAfter.Mode() != globalOriginal.Mode() || readTest(t, file) != expected {
					t.Fatal("import modified the global ignore file", err)
				}
				if !m.linked("new.env") || readTest(t, m.central("new.env")) != "approved" {
					t.Fatal("candidate did not publish")
				}
				if _, err = m.sourceGit("-c", reviewedTrackExcludesConfig, "check-ignore", "-q", "--no-index", "--", "new.env"); err != nil {
					t.Fatal("reviewed exclude not effective", err)
				}
				trackReviewedNoScratch(t, m)
			})
		}
	}
}
