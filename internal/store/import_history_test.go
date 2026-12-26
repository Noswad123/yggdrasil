package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func historyFixture(t *testing.T, populated bool) (*Manager, *guardBudget, configuration, *privateHistoryCap) {
	t.Helper()
	m, _ := setup(t)
	requireInit(t, m)
	if populated {
		writeTest(t, m.source("other"), "committed file")
		requireTrack(t, m, "other")
		writeTest(t, m.source("dir/nested/file"), "committed directory")
		if err := os.MkdirAll(m.source("dir/empty"), 0700); err != nil {
			t.Fatal(err)
		}
		requireTrack(t, m, "dir")
	}
	c, err := m.load()
	if err != nil {
		t.Fatal(err)
	}
	g := &guardBudget{ctx: context.Background()}
	cap, err := qualifyPrivateHistory(g, m, c)
	if err != nil {
		t.Fatalf("qualify (nodes=%d): %v", g.nodes, err)
	}
	return m, g, c, cap
}

func historyTestLease(t *testing.T, g *guardBudget, m *Manager) *attachmentLock {
	t.Helper()
	id, err := g.identity(m.root, true)
	if err != nil {
		t.Fatal(err)
	}
	l, err := g.acquire(m, AttachmentConsent{StoreIdentity: id})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func historyTestStage(t *testing.T, g *guardBudget, m *Manager, cap *privateHistoryCap) *stagedImport {
	t.Helper()
	l := historyTestLease(t, g, m)
	s, err := createStagedImport(g, m, l, cap)
	if releaseErr := l.release(); releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s.identity != nil {
			if err := cleanupStagedImport(s); err != nil {
				t.Error(err)
			}
		}
	})
	if err = stageImportCheckpoint(g, m, cap, s, "new/sub/file", []byte("approved new body")); err != nil {
		t.Fatalf("stage (nodes=%d): %v", g.nodes, err)
	}
	return s
}

func TestImportHistoryCheckpointPreservesCommittedMappings(t *testing.T) {
	for _, populated := range []bool{false, true} {
		t.Run(map[bool]string{false: "unborn", true: "existing-file-and-directory"}[populated], func(t *testing.T) {
			m, g, _, cap := historyFixture(t, populated)
			if populated {
				writeTest(t, m.central("other"), "unsnapshotted other body")
				writeTest(t, m.central("dir/nested/file"), "unsnapshotted directory body")
				writeTest(t, m.central("dir/new-live-only"), "must not enter checkpoint")
			}
			s := historyTestStage(t, g, m, cap)
			if cap.OldOID() != "" {
				for _, p := range []string{"files/other", "files/dir"} {
					old := gitTest(t, m.private(), "ls-tree", cap.OldOID(), "--", p)
					next := gitTest(t, s.root, "--git-dir="+s.repo, "ls-tree", s.NewOID(), "--", p)
					if old != next {
						t.Fatalf("unaffected mapping changed: %s != %s", old, next)
					}
				}
				parent := gitTest(t, s.root, "--git-dir="+s.repo, "rev-parse", s.NewOID()+"^@")
				if parent != cap.OldOID() {
					t.Fatalf("not exactly the approved solo parent: %s", parent)
				}
			}
			if got := gitTest(t, s.root, "--git-dir="+s.repo, "show", s.NewOID()+":files/new/sub/file"); got != "approved new body" {
				t.Fatal(got)
			}
			own := newHistoryProgress()
			l := historyTestLease(t, g, m)
			defer func() {
				if err := l.release(); err != nil {
					t.Error(err)
				}
			}()
			if err := publishImportObjects(g, m, l, cap, s, own); err != nil {
				t.Fatalf("publish objects (nodes=%d): %v", g.nodes, err)
			}
			// Repeated object publication must not clobber or adopt anything.
			if err := publishImportObjects(g, m, l, cap, s, own); err != nil {
				t.Fatal(err)
			}
			effect, err := publishImportRef(g, m, l, cap, s, own)
			if err != nil || effect.State != "confirmed" || effect.OldOID != cap.OldOID() || effect.NewOID != s.NewOID() {
				t.Fatalf("ref: %+v %v (nodes=%d)", effect, err, g.nodes)
			}
			if err := recheckPrivateHistory(g, m, cap, nil); err == nil {
				t.Fatal("original consent accepted changed history")
			}
			if err := cleanupStagedImport(s); err != nil {
				t.Fatal(err)
			}
			if err := recheckPrivateHistory(g, m, cap, own); err != nil {
				t.Fatalf("post-cleanup fence: %v", err)
			}
			if got := gitTest(t, m.private(), "show", "HEAD:files/new/sub/file"); got != "approved new body" {
				t.Fatal(got)
			}
			if populated && readTest(t, m.central("other")) != "unsnapshotted other body" {
				t.Fatal("live mapping was touched")
			}
			t.Logf("total shared-budget nodes=%d bytes=%d", g.nodes, g.output)
		})
	}
}

func TestImportHistoryQualificationRefusesUnsupportedState(t *testing.T) {
	tests := map[string]func(*testing.T, *Manager, *configuration){
		"include": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/config"), "[core]\nrepositoryformatversion = 0\nfilemode = true\nbare = false\n[include]\npath = /not-read\n")
		},
		"duplicate": func(t *testing.T, m *Manager, _ *configuration) {
			p := filepath.Join(m.private(), ".git/config")
			writeTest(t, p, readTest(t, p)+"\tbare = false\n")
		},
		"unknown-option": func(t *testing.T, m *Manager, _ *configuration) {
			p := filepath.Join(m.private(), ".git/config")
			writeTest(t, p, readTest(t, p)+"\tworktree = /not-read\n")
		},
		"packed-refs": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/packed-refs"), "")
		},
		"packed-objects": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/objects/pack/pack-x.pack"), "fixture")
		},
		"alternate": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/objects/info/alternates"), "/not-read\n")
		},
		"detached": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/HEAD"), strings.Repeat("a", 40)+"\n")
		},
		"other-ref": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/refs/tags/other"), strings.Repeat("a", 40)+"\n")
		},
		"existing-lock": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/HEAD.lock"), "")
		},
		"unborn-object": func(t *testing.T, m *Manager, _ *configuration) {
			writeTest(t, filepath.Join(m.private(), ".git/objects/aa/"+strings.Repeat("b", 38)), "fixture")
		},
		"v1": func(_ *testing.T, _ *Manager, c *configuration) { c.Version = 1 },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			m, _, c, _ := historyFixture(t, false)
			mutate(t, m, &c)
			// A fake Git fails visibly if qualification tries to execute it. These
			// cases must all be rejected by non-Git control/metadata checks first.
			bin := t.TempDir()
			marker := filepath.Join(bin, "executed")
			writeTest(t, filepath.Join(bin, "git"), "#!/bin/sh\ntouch '"+marker+"'\nexit 99\n")
			if err := os.Chmod(filepath.Join(bin, "git"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if _, err := qualifyPrivateHistory(&guardBudget{ctx: context.Background()}, m, c); err == nil {
				t.Fatal("unsupported state accepted")
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("Git executed on unsupported state")
			}
		})
	}
}

func TestImportHistoryStageNeverRunsGitUnderLease(t *testing.T) {
	m, g, _, cap := historyFixture(t, false)
	l := historyTestLease(t, g, m)
	s, err := createStagedImport(g, m, l, cap)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanupStagedImport(s); err != nil {
			t.Error(err)
		}
		if err := l.release(); err != nil {
			t.Error(err)
		}
	}()
	if err := stageImportCheckpoint(g, m, cap, s, "new", []byte("fixture")); !errors.Is(err, ErrAttachmentBusy) {
		t.Fatalf("Git under lease not refused: %v", err)
	}
	if _, err := os.Stat(s.repo); !os.IsNotExist(err) {
		t.Fatal("stage Git initialized under lease")
	}
}

func TestImportHistoryPreGitLockProbePreservesBudgetErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{name: "cancelled", want: context.Canceled},
		{name: "deadline", want: context.DeadlineExceeded},
		{name: "nodes-exhausted", want: ErrAttachmentLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, g, _, cap := historyFixture(t, false)
			l := historyTestLease(t, g, m)
			s, err := createStagedImport(g, m, l, cap)
			if releaseErr := l.release(); releaseErr != nil {
				t.Fatal(releaseErr)
			}
			if s != nil {
				t.Cleanup(func() {
					if s.identity != nil {
						if err := cleanupStagedImport(s); err != nil {
							t.Error(err)
						}
					}
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if cap.OldOID() != "" {
				t.Fatal("fixture must have unborn history")
			}
			if _, err := os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
				t.Fatal("lease was not released", err)
			}

			bin := t.TempDir()
			marker := filepath.Join(bin, "git-executed")
			writeTest(t, filepath.Join(bin, "git"), "#!/bin/sh\ntouch '"+marker+"'\nexit 99\n")
			if err := os.Chmod(filepath.Join(bin, "git"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			switch tc.name {
			case "cancelled":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				g.ctx = ctx
			case "deadline":
				ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
				defer cancel()
				g.ctx = ctx
			case "nodes-exhausted":
				g.nodeLimit = g.nodes // The lock lookup's next node exhausts this same budget.
			}
			if err := stageImportCheckpoint(g, m, cap, s, "new", []byte("approved body")); err != tc.want {
				t.Fatalf("pre-Git lock probe changed original error: got %v, want %v", err, tc.want)
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatal("Git executed after budget/context failure", err)
			}
			if _, err := os.Lstat(s.repo); !os.IsNotExist(err) {
				t.Fatal("staging repository created after budget/context failure", err)
			}
			if err := cleanupStagedImport(s); err != nil {
				t.Fatal("owned cleanup failed with exhausted/cancelled budget", err)
			}
			if _, err := os.Lstat(s.root); !os.IsNotExist(err) {
				t.Fatal("owned scratch retained", err)
			}
			if _, err := os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
				t.Fatal("released lease reappeared", err)
			}
		})
	}
}

func TestImportHistoryRefusesForeignPublicationAndCAS(t *testing.T) {
	for _, fault := range []string{"same-oid-foreign-object", "foreign-ref", "foreign-lock", "cancelled"} {
		t.Run(fault, func(t *testing.T) {
			m, g, _, cap := historyFixture(t, false)
			s := historyTestStage(t, g, m, cap)
			own := newHistoryProgress()
			l := historyTestLease(t, g, m)
			defer func() {
				if err := l.release(); err != nil {
					t.Error(err)
				}
			}()
			if fault == "same-oid-foreign-object" {
				for p := range s.objects {
					writeTest(t, filepath.Join(cap.git, filepath.FromSlash(p)), "foreign same OID")
					break
				}
				if err := publishImportObjects(g, m, l, cap, s, own); err == nil {
					t.Fatal("foreign object adopted")
				}
				if len(own.objects) != 0 {
					t.Fatal("published after foreign inventory appeared")
				}
				return
			}
			if err := publishImportObjects(g, m, l, cap, s, own); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "foreign-ref":
				writeTest(t, filepath.Join(cap.git, "refs/heads/main"), strings.Repeat("b", 40)+"\n")
			case "foreign-lock":
				writeTest(t, filepath.Join(cap.git, "refs/heads/main.lock"), "foreign")
			case "cancelled":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				g.ctx = ctx
			}
			effect, err := publishImportRef(g, m, l, cap, s, own)
			if err == nil || effect.State != "not_attempted" {
				t.Fatalf("foreign state accepted: %+v %v", effect, err)
			}
			if fault == "foreign-lock" && readTest(t, filepath.Join(cap.git, "refs/heads/main.lock")) != "foreign" {
				t.Fatal("foreign lock removed")
			}
			// Owned scratch cleanup is independent of cancellation, and never
			// removes published hardlinks even though their link count changes.
			if err := cleanupStagedImport(s); err != nil {
				t.Fatal(err)
			}
			for p := range own.objects {
				if _, err := os.Stat(filepath.Join(cap.git, filepath.FromSlash(p))); err != nil {
					t.Fatal("published object removed", err)
				}
			}
		})
	}
}

func TestImportHistoryPreviewCleansScratchAndLeavesLiveMetadata(t *testing.T) {
	m, _, c, cap := historyFixture(t, true)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	g := &guardBudget{ctx: context.Background()}
	if _, err := qualifyPrivateHistory(g, m, c); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 0 {
		t.Fatal("preview retained scratch", err)
	}
	if err := recheckPrivateHistory(g, m, cap, nil); err != nil {
		t.Fatal("preview touched live metadata", err)
	}
}

func TestImportHistoryPreviewWithSymlinkTempParent(t *testing.T) {
	m, _, c, cap := historyFixture(t, true)
	base := t.TempDir()
	realParent := filepath.Join(base, "real")
	if err := os.Mkdir(realParent, 0750); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(realParent)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(realParent, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", alias)
	g := &guardBudget{ctx: context.Background()}
	if _, err := qualifyPrivateHistory(g, m, c); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(realParent)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preview scratch retained: %v %v", entries, err)
	}
	after, err := os.Stat(realParent)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Fatal("shared temporary parent changed")
	}
	if err := recheckPrivateHistory(g, m, cap, nil); err != nil {
		t.Fatal("preview changed live history", err)
	}

	// The scratch capability keeps only the canonical parent path and identity,
	// so subsequent alias retargeting cannot redirect Git or owned cleanup.
	s, err := historyScratch(alias)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s.identity != nil {
			if err := cleanupStagedImport(s); err != nil {
				t.Error(err)
			}
		}
	})
	canonicalParent, err := filepath.EvalSymlinks(realParent)
	if err != nil {
		t.Fatal(err)
	}
	if s.parent != canonicalParent || filepath.Dir(s.root) != canonicalParent {
		t.Fatal("scratch retained noncanonical parent")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "missing"), alias); err != nil {
		t.Fatal(err)
	}
	if err := cleanupStagedImport(s); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(realParent)
	if err != nil || len(entries) != 0 {
		t.Fatal("retargeted alias left owned scratch", err)
	}
}

func TestImportHistoryRejectsUnicodeConfigWhitespaceBeforeGit(t *testing.T) {
	for name, field := range map[string]string{
		"before-key":     "\u00a0filemode = true",
		"after-key":      "filemode\u00a0 = true",
		"before-value":   "filemode = \u00a0true",
		"trailing-value": "filemode = true\u00a0",
	} {
		t.Run(name, func(t *testing.T) {
			m, _, c, _ := historyFixture(t, true)
			writeTest(t, filepath.Join(m.private(), ".git/config"), "[core]\nrepositoryformatversion = 0\nbare = false\n"+field+"\n")
			bin := t.TempDir()
			marker := filepath.Join(bin, "executed")
			writeTest(t, filepath.Join(bin, "git"), "#!/bin/sh\ntouch '"+marker+"'\nexit 99\n")
			if err := os.Chmod(filepath.Join(bin, "git"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if _, err := qualifyPrivateHistory(&guardBudget{ctx: context.Background()}, m, c); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatalf("Unicode whitespace not refused by parser: %v", err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("Git executed before config refusal")
			}
		})
	}
}

// A synchronous fixture context injects cancellation at the first budget fence
// after the new ref becomes observable. No production mutation hooks or racing
// goroutines are needed to exercise the post-rename uncertainty boundary.
type importHistoryFenceContext struct {
	context.Context
	errAtFence func() error
}

func (c importHistoryFenceContext) Err() error { return c.errAtFence() }

func TestImportHistoryFailureAfterRefRenamePreservesPublishedState(t *testing.T) {
	m, g, _, cap := historyFixture(t, false)
	s := historyTestStage(t, g, m, cap)
	own := newHistoryProgress()
	l := historyTestLease(t, g, m)
	defer func() {
		if err := l.release(); err != nil {
			t.Error(err)
		}
	}()
	if err := publishImportObjects(g, m, l, cap, s, own); err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(cap.git, "refs/heads/main")
	fired := false
	g.ctx = importHistoryFenceContext{Context: context.Background(), errAtFence: func() error {
		if fired {
			return context.Canceled
		}
		b, err := os.ReadFile(ref)
		if err == nil && string(b) == s.NewOID()+"\n" {
			fired = true
			f, err := os.OpenFile(ref+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString("foreign lock after rename")
			if closeErr := f.Close(); err != nil || closeErr != nil {
				t.Fatalf("fixture lock: %v %v", err, closeErr)
			}
			return context.Canceled
		}
		return nil
	}}
	effect, err := publishImportRef(g, m, l, cap, s, own)
	if !fired || !errors.Is(err, context.Canceled) || effect.State != "unconfirmed" || effect.NewOID != s.NewOID() {
		t.Fatalf("post-rename uncertainty lost: %+v %v fired=%v", effect, err, fired)
	}
	if own.ref != nil {
		t.Fatal("unconfirmed ref recorded as verified progress")
	}
	if readTest(t, ref) != s.NewOID()+"\n" {
		t.Fatal("published ref rewound")
	}
	if readTest(t, ref+".lock") != "foreign lock after rename" {
		t.Fatal("foreign lock removed")
	}
	if err := cleanupStagedImport(s); err != nil {
		t.Fatal(err)
	}
	for p := range own.objects {
		st, err := os.Lstat(filepath.Join(cap.git, filepath.FromSlash(p)))
		if err != nil || guardOwned(st, 0600, true) != nil {
			t.Fatal("published object missing or unsafe after cleanup", err)
		}
	}
	if readTest(t, ref) != s.NewOID()+"\n" || readTest(t, ref+".lock") != "foreign lock after rename" {
		t.Fatal("scratch cleanup changed published/foreign state")
	}
}

func TestImportHistoryPreservesExecutableAndSharedSyntheticAncestor(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	// Construct fixture-only standard Git history with an executable mapping.
	// The legacy snapshot helper intentionally emits 100644, so use plumbing
	// here to cover the broader approved historical mode contract directly.
	gitOID := func(input []byte, args ...string) string {
		t.Helper()
		b, err := m.git(input, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	executable := gitOID([]byte("committed executable"), "hash-object", "-w", "--stdin")
	keep := gitOID([]byte("committed keep"), "hash-object", "-w", "--stdin")
	shared := gitOID([]byte(fmt.Sprintf("100755 blob %s\texecutable\x00100644 blob %s\tkeep\x00", executable, keep)), "mktree", "-z")
	files := gitOID([]byte("040000 tree "+shared+"\tshared\x00"), "mktree", "-z")
	root := gitOID([]byte("040000 tree "+files+"\tfiles\x00"), "mktree", "-z")
	old := gitOID([]byte("fixture checkpoint\n"), "commit-tree", root)
	gitOID(nil, "update-ref", "HEAD", old)
	if err := filepath.WalkDir(filepath.Join(m.private(), ".git"), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if d.IsDir() {
			mode = 0700
		}
		return os.Chmod(p, mode)
	}); err != nil {
		t.Fatal(err)
	}
	c := configuration{Version: 2, CommonDir: m.common, Paths: []string{"shared/executable", "shared/keep"}, Mappings: []mapping{{Path: "shared/executable", Kind: "file"}, {Path: "shared/keep", Kind: "file"}}}
	if err := m.save(c); err != nil {
		t.Fatal(err)
	}
	g := &guardBudget{ctx: context.Background()}
	cap, err := qualifyPrivateHistory(g, m, c)
	if err != nil {
		t.Fatal(err)
	}
	l := historyTestLease(t, g, m)
	s, err := createStagedImport(g, m, l, cap)
	if releaseErr := l.release(); releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanupStagedImport(s); err != nil {
			t.Error(err)
		}
	}()
	if err := stageImportCheckpoint(g, m, cap, s, "shared/new", []byte("approved new body")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"files/shared/executable", "files/shared/keep"} {
		before := gitTest(t, m.private(), "ls-tree", old, "--", p)
		after := gitTest(t, s.root, "--git-dir="+s.repo, "ls-tree", s.NewOID(), "--", p)
		if before != after {
			t.Fatalf("unaffected metadata changed for %s: %s != %s", p, before, after)
		}
		if strings.HasSuffix(p, "/executable") && !strings.HasPrefix(after, "100755 blob "+executable+"\t") {
			t.Fatal("executable mode/OID lost", after)
		}
	}
	if entry := gitTest(t, s.root, "--git-dir="+s.repo, "ls-tree", s.NewOID(), "--", "files/shared/new"); !strings.HasPrefix(entry, "100644 blob ") {
		t.Fatal("new mapping not inserted under shared ancestor", entry)
	}
	if after := gitTest(t, s.root, "--git-dir="+s.repo, "rev-parse", s.NewOID()+":files/shared"); after == shared {
		t.Fatal("shared synthetic ancestor was not rebuilt")
	}
}

func TestImportHistoryCleanupRejectsReplacedRoot(t *testing.T) {
	s, err := historyScratch(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	original := s.root + "-original"
	if err := os.Rename(s.root, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.root, 0700); err != nil {
		t.Fatal(err)
	}
	writeTest(t, filepath.Join(s.root, "foreign"), "retain")
	if err := cleanupStagedImport(s); err == nil {
		t.Fatal("replaced root removed")
	}
	if readTest(t, filepath.Join(s.root, "foreign")) != "retain" {
		t.Fatal("foreign data removed")
	}
	if err := os.Remove(filepath.Join(s.root, "foreign")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, s.root); err != nil {
		t.Fatal(err)
	}
	if err := cleanupStagedImport(s); err != nil {
		t.Fatal(err)
	}
}

func TestImportHistoryGitUsesOnlyOwnedStagingAndMetadata(t *testing.T) {
	m, _, c, _ := historyFixture(t, true)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "git-arguments")
	writeTest(t, filepath.Join(bin, "git"), "#!/bin/sh\nfor arg do\n case \"$arg\" in '--git-dir="+filepath.Join(m.private(), ".git")+"') exit 97;; esac\ndone\ncase \"$*\" in *'cat-file blob'*|*'cat-file -p'*|*' show '*) exit 98;; esac\nprintf '%s\\n' \"$*\" >> '"+log+"'\nexec '"+realGit+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(bin, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Poison inherited controls: neither setup nor object access may use them.
	t.Setenv("GIT_DIR", "/not-used")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", "/not-used")
	g := &guardBudget{ctx: context.Background()}
	cap, err := qualifyPrivateHistory(g, m, c)
	if err != nil {
		t.Fatal(err)
	}
	s := historyTestStage(t, g, m, cap)
	if err := cleanupStagedImport(s); err != nil {
		t.Fatal(err)
	}
	commands := readTest(t, log)
	if !strings.Contains(commands, "cat-file -t") || !strings.Contains(commands, "ls-tree -z") || !strings.Contains(commands, "hash-object -w --stdin --no-filters") {
		t.Fatal("missing plumbing probes")
	}
	if strings.Contains(commands, "cat-file blob") || strings.Contains(commands, "cat-file -p") {
		t.Fatal("existing body read")
	}
}

func TestImportHistoryPartialObjectPublicationRemainsVisible(t *testing.T) {
	m, g, _, cap := historyFixture(t, false)
	s := historyTestStage(t, g, m, cap)
	own := newHistoryProgress()
	l := historyTestLease(t, g, m)
	defer func() {
		if err := l.release(); err != nil {
			t.Error(err)
		}
	}()
	// Exhaust the same sticky session budget between publication iterations.
	start := g.nodes
	if err := recheckPrivateHistory(g, m, cap, nil); err != nil {
		t.Fatal(err)
	}
	cost := g.nodes - start
	g.nodeLimit = g.nodes + 3*cost + 50
	err := publishImportObjects(g, m, l, cap, s, own)
	if !errors.Is(err, ErrAttachmentLimit) || len(own.objects) == 0 || len(own.objects) >= len(s.objects) {
		t.Fatalf("wanted visible partial publication: err=%v published=%d/%d nodes=%d cost=%d", err, len(own.objects), len(s.objects), g.nodes, cost)
	}
	if _, err := os.Stat(filepath.Join(cap.git, "refs/heads/main")); !os.IsNotExist(err) {
		t.Fatal("ref published after object failure")
	}
	if err := cleanupStagedImport(s); err != nil {
		t.Fatal(err)
	}
	for p := range own.objects {
		if _, err := os.Stat(filepath.Join(cap.git, filepath.FromSlash(p))); err != nil {
			t.Fatal("cleanup removed published object", err)
		}
	}
}

func TestImportHistoryRefWriteUncertaintyIsReportedAndOwnedLockCleaned(t *testing.T) {
	m, g, _, cap := historyFixture(t, false)
	s := historyTestStage(t, g, m, cap)
	own := newHistoryProgress()
	l := historyTestLease(t, g, m)
	defer func() {
		if err := l.release(); err != nil {
			t.Error(err)
		}
	}()
	if err := publishImportObjects(g, m, l, cap, s, own); err != nil {
		t.Fatal(err)
	}
	start := g.nodes
	if err := recheckPrivateHistory(g, m, cap, own); err != nil {
		t.Fatal(err)
	}
	cost := g.nodes - start
	g.nodeLimit = g.nodes + cost + 3
	effect, err := publishImportRef(g, m, l, cap, s, own)
	if !errors.Is(err, ErrAttachmentLimit) || effect.State != "unconfirmed" {
		t.Fatalf("uncertainty lost: %+v %v", effect, err)
	}
	if _, err := os.Stat(filepath.Join(cap.git, "refs/heads/main.lock")); !os.IsNotExist(err) {
		t.Fatal("owned lock retained", err)
	}
	if _, err := os.Stat(filepath.Join(cap.git, "refs/heads/main")); !os.IsNotExist(err) {
		t.Fatal("ref changed despite pre-rename failure", err)
	}
}

func TestImportHistoryRejectsDanglingAndCorruptRefs(t *testing.T) {
	for _, value := range []string{"not-an-oid\n", strings.Repeat("a", 40) + "\n"} {
		t.Run(strings.TrimSpace(value), func(t *testing.T) {
			m, _, c, _ := historyFixture(t, false)
			writeTest(t, filepath.Join(m.private(), ".git/refs/heads/main"), value)
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			if _, err := qualifyPrivateHistory(&guardBudget{ctx: context.Background()}, m, c); err == nil {
				t.Fatal("corrupt ref treated as unborn")
			}
			entries, err := os.ReadDir(tmp)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed qualification retained scratch", err)
			}
		})
	}
}

func TestImportHistoryTreeMustExplainAllConfiguredRoots(t *testing.T) {
	for _, fault := range []string{"unexplained", "missing", "wrong-kind", "overlap", "alias", "already-present"} {
		t.Run(fault, func(t *testing.T) {
			m, _, c, _ := historyFixture(t, true)
			switch fault {
			case "unexplained":
				c.Paths = []string{"other"}
				c.Mappings = []mapping{{Path: "other", Kind: "file"}}
			case "missing":
				c.Paths = append(c.Paths, "absent")
				c.Mappings = append(c.Mappings, mapping{Path: "absent", Kind: "file"})
			case "wrong-kind":
				for i := range c.Mappings {
					if c.Mappings[i].Path == "other" {
						c.Mappings[i].Kind = "directory"
					}
				}
			case "overlap":
				c.Paths = append(c.Paths, "dir/nested")
				c.Mappings = append(c.Mappings, mapping{Path: "dir/nested", Kind: "directory"})
			case "alias":
				c.Paths = append(c.Paths, "OTHER")
				c.Mappings = append(c.Mappings, mapping{Path: "OTHER", Kind: "file"})
			}
			g := &guardBudget{ctx: context.Background()}
			cap, err := qualifyPrivateHistory(g, m, c)
			if fault != "already-present" {
				if err == nil {
					t.Fatal("unexplained shape accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			l := historyTestLease(t, g, m)
			s, err := createStagedImport(g, m, l, cap)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.release(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := cleanupStagedImport(s); err != nil {
					t.Error(err)
				}
			}()
			if err := stageImportCheckpoint(g, m, cap, s, "other", []byte("do not adopt")); err == nil {
				t.Fatal("existing candidate adopted")
			}
		})
	}
}
