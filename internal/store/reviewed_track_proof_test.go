package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewedTrack300FlatFilesResourceBudget(t *testing.T) {
	m, _ := setup(t)
	for i := 0; i < 299; i++ {
		writeTest(t, m.source(fmt.Sprintf("tracked-%03d.txt", i)), "public\n")
	}
	gitTest(t, m.worktree, "add", ".")
	gitTest(t, m.worktree, "commit", "-m", "Flat source inventory")
	requireInit(t, m)
	writeTest(t, m.source("new.env"), "approved")
	counts, calls := make(map[string]int), make(map[string]int)
	meter := reviewedTrackMeter(func(label string, used, total int) { counts[label] += used; calls[label]++ })
	p, err := prepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env", meter)
	if err != nil {
		t.Fatalf("preview: %v, charges=%v scans=%d", err, counts, calls["ownership.full_scan"])
	}
	scans := calls["ownership.full_scan"]
	t.Logf("preview inventories=%d unique alias comparisons=%d full_scan_work=%d", calls["ownership.inventory"], calls["ownership.alias_compare"], counts["ownership.full_scan"])
	if calls["ownership.inventory"] != 4 || calls["ownership.alias_compare"] != 600 {
		t.Fatal("duplicate admin/name comparison work", calls)
	}
	r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) { x.meter = meter })
	t.Logf("preview=%d apply=%d preview_full_scans=%d apply_full_scans=%d ownership_metadata=%d history_metadata=%d fences=%d", counts["preview.total"], counts["apply.total"], scans, calls["ownership.full_scan"]-scans, counts["apply.ownership"], counts["apply.history"], calls["apply.fence.staging"]+calls["apply.fence.parent"]+calls["apply.fence.central"]+calls["apply.fence.objects"]+calls["apply.fence.checkpoint"]+calls["apply.fence.exclude-temp"]+calls["apply.fence.exclude"]+calls["apply.fence.backup"]+calls["apply.fence.link"]+calls["apply.fence.config-temp"]+calls["apply.fence.config"]+calls["apply.fence.complete"])
	if err != nil || r.Outcome != "succeeded" {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if counts["preview.total"] > guardNodes || counts["apply.total"] > 4*guardNodes || scans != 2 || calls["ownership.full_scan"] != scans {
		t.Fatal("resource contract or caching changed", counts, calls)
	}
	trackReviewedNoScratch(t, m)
}

func TestReviewedTrackSourceControlVersionDrift(t *testing.T) {
	for _, kind := range []string{"add-candidate", "index-replace", "HEAD-replace", "index-restored-mtime", "HEAD-restored-mtime", "config-restored-mtime", "packed-refs-restored-mtime", "branch-ref-replace", "filesystem-alias"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := setup(t)
			requireInit(t, m)
			if strings.HasPrefix(kind, "packed-refs") {
				gitTest(t, m.worktree, "pack-refs", "--all")
			}
			writeTest(t, m.source("new.env"), "approved")
			p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(m.common, "index")
			switch kind {
			case "add-candidate":
				gitTest(t, m.worktree, "add", "--", "new.env")
			case "filesystem-alias":
				if err = os.Remove(m.source("public.txt")); err != nil {
					t.Fatal(err)
				}
				if err = os.Link(m.source("new.env"), m.source("public.txt")); err != nil {
					t.Fatal(err)
				}
			default:
				if strings.HasPrefix(kind, "HEAD") {
					path = filepath.Join(m.common, "HEAD")
				}
				if strings.HasPrefix(kind, "config") {
					path = filepath.Join(m.common, "config")
				}
				if strings.HasPrefix(kind, "packed-refs") {
					path = filepath.Join(m.common, "packed-refs")
				}
				if strings.HasPrefix(kind, "branch-ref") {
					path = filepath.Join(m.common, "refs", "heads", "main")
				}
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				st, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(kind, "replace") {
					writeTest(t, path+"-replacement", string(body))
					if err = os.Rename(path+"-replacement", path); err != nil {
						t.Fatal(err)
					}
				} else {
					time.Sleep(time.Millisecond)
					writeTest(t, path, string(body))
					if err = os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err = ValidateReviewedTrack(context.Background(), p); err == nil {
				t.Fatal("stale source proof validated")
			}
			r, err := ApplyReviewedTrack(context.Background(), p)
			if err == nil || r.Outcome != "failed" || r.BytesAcquired != 0 || r.Effects.Central != "not_attempted" {
				t.Fatalf("stale proof applied: %+v %v", r, err)
			}
			trackReviewedNoScratch(t, m)
		})
	}
}

func TestReviewedTrackSourceControlRecheckUnderLease(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("new.env"), "approved body\n")
	p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env")
	if err != nil {
		t.Fatal(err)
	}
	called := false
	r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
		x.beforeLease = func(effect string) {
			if effect != "central" {
				return
			}
			called = true
			// Git runs before the store lease, after outside eligibility/proof
			// qualification. Only the locked metadata comparison can catch this.
			gitTest(t, m.worktree, "add", "--", p.Summary().Path)
		}
	})
	if !called || err == nil || r.Outcome != "failed" || r.Effects.Central != "not_attempted" || !r.ReleaseHealthy || !r.CleanupHealthy {
		t.Fatalf("locked proof drift: %+v %v called=%v", r, err, called)
	}
	if readTest(t, m.source(p.Summary().Path)) != "approved body\n" {
		t.Fatal("source changed")
	}
	trackReviewedNoScratch(t, m)
}

func TestReviewedTrackMainAndSelectedSourceControls(t *testing.T) {
	for _, kind := range []string{"main-index", "selected-index", "main-HEAD", "selected-HEAD"} {
		t.Run(kind, func(t *testing.T) {
			m, base := setup(t)
			requireInit(t, m)
			target := filepath.Join(base, "selected")
			gitTest(t, m.worktree, "worktree", "add", "-b", "selected", target)
			writeTest(t, filepath.Join(target, "new.env"), "approved selected body")
			p, err := PrepareReviewedTrack(context.Background(), target, m.dataRoot, "new.env")
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "main-index":
				writeTest(t, m.source("new.env"), "main body")
				gitTest(t, m.worktree, "add", "--", "new.env")
			case "selected-index":
				gitTest(t, target, "add", "--", "new.env")
			case "main-HEAD", "selected-HEAD":
				root := m.common
				if kind == "selected-HEAD" {
					root = filepath.Dir(gitTest(t, target, "rev-parse", "--path-format=absolute", "--git-path", "HEAD"))
				}
				path := filepath.Join(root, "HEAD")
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				writeTest(t, path+"-replacement", string(b))
				if err = os.Rename(path+"-replacement", path); err != nil {
					t.Fatal(err)
				}
			}
			r, err := ApplyReviewedTrack(context.Background(), p)
			if err == nil || r.Outcome != "failed" || r.BytesAcquired != 0 || r.Effects.Staging != "not_attempted" {
				t.Fatalf("source control drift: %+v %v", r, err)
			}
			if readTest(t, filepath.Join(target, "new.env")) != "approved selected body" {
				t.Fatal("selected original changed")
			}
		})
	}
}

func TestReviewedTrackInitialUnstableSourceProofRefused(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source("new.env"), "approved")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	g := &guardBudget{ctx: ctx}
	guarded, err := g.manager(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	_, err = captureTrackOwnership(g, guarded, "new.env", nil, func() {
		path := filepath.Join(m.common, "index")
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		writeTest(t, path, string(body))
		if err = os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(err, ErrAttachmentConsentChanged) {
		t.Fatal("unstable proof accepted", err)
	}
}

func TestReviewedTrackUnsupportedSourceProofFormats(t *testing.T) {
	for _, kind := range []string{"split-index", "index-v4", "include", "external-excludes", "ref-chain", "index-lock"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := setup(t)
			requireInit(t, m)
			writeTest(t, m.source("new.env"), "approved")
			switch kind {
			case "split-index":
				gitTest(t, m.worktree, "update-index", "--split-index")
			case "index-v4":
				gitTest(t, m.worktree, "update-index", "--index-version=4")
			case "include":
				writeTest(t, m.source("included-config"), "[user]\n\tname = Fixture\n")
				gitTest(t, m.worktree, "config", "include.path", m.source("included-config"))
			case "external-excludes":
				gitTest(t, m.worktree, "config", "core.excludesFile", m.source("external-ignore"))
			case "ref-chain":
				writeTest(t, filepath.Join(m.common, "refs", "heads", "alias"), "ref: refs/heads/main\n")
				writeTest(t, filepath.Join(m.common, "HEAD"), "ref: refs/heads/alias\n")
			case "index-lock":
				writeTest(t, filepath.Join(m.common, "index.lock"), "foreign")
			}
			if _, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env"); err == nil {
				t.Fatal("unsupported source proof accepted")
			}
		})
	}
}

func TestReviewedTrackIgnoreNegationsRefusedBeforeEffects(t *testing.T) {
	for _, kind := range []string{"root-negation", "exclude-positive-then-negation", "nested-negation"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := setup(t)
			requireInit(t, m)
			path := "new.env"
			ignore := m.source(".gitignore")
			rule := "!new.env\n"
			if kind == "exclude-positive-then-negation" {
				ignore = filepath.Join(m.common, "info", "exclude")
				rule = "/new.env\n!/new.env\n"
			}
			if kind == "nested-negation" {
				path = "local/new.env"
				ignore = m.source("local/.gitignore")
				rule = "!new.env\n"
			}
			writeTest(t, ignore, rule)
			writeTest(t, m.source(path), "approved unread body")
			if err := os.Chmod(m.source(path), 0000); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(m.source(path), 0600)
			original, err := os.Lstat(m.source(path))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, path); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatal("negation accepted", err)
			}
			after, err := os.Lstat(m.source(path))
			if err != nil || !os.SameFile(original, after) || after.Mode() != original.Mode() {
				t.Fatal("source changed", err)
			}
			for _, destination := range []string{m.central(path), filepath.Join(m.root, "imports"), filepath.Join(m.private(), ".git", "refs", "heads", "main")} {
				if _, err = os.Lstat(destination); !os.IsNotExist(err) {
					t.Fatal("preview durable effect", destination, err)
				}
			}
			if readTest(t, ignore) != rule {
				t.Fatal("live ignore modified")
			}
			trackReviewedNoScratch(t, m)
		})
	}
}

func TestReviewedTrackIgnoreDriftBeforeBodyAndEffects(t *testing.T) {
	for _, phase := range []string{"before-apply", "central", "backup"} {
		t.Run(phase, func(t *testing.T) {
			m, p := trackReviewedFixture(t)
			change := func() { writeTest(t, m.source(".gitignore"), "!local/new.env\n") }
			if phase == "before-apply" {
				change()
			}
			r, err := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) {
				x.before = func(effect string) {
					if effect == phase {
						change()
					}
				}
			})
			if err == nil || r.Outcome == "succeeded" || r.Effects.Backup != "not_attempted" && r.Effects.Backup != "unconfirmed" || r.Effects.SourceLink != "not_attempted" {
				t.Fatalf("ignore drift: %+v %v", r, err)
			}
			if phase == "before-apply" && r.BytesAcquired != 0 {
				t.Fatal("acquired body before eligibility")
			}
			if readTest(t, m.source(p.Summary().Path)) != "approved body\n" {
				t.Fatal("source changed")
			}
			trackReviewedNoScratch(t, m)
		})
	}
}

func TestReviewedTrackExistingPositiveIgnoreEligible(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	writeTest(t, m.source(".gitignore"), "/new.env\n")
	writeTest(t, m.source("new.env"), "approved")
	p, err := PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env")
	if err != nil {
		t.Fatal(err)
	}
	r, err := ApplyReviewedTrack(context.Background(), p)
	if err != nil || r.Outcome != "succeeded" {
		t.Fatalf("positive ignore: %+v %v", r, err)
	}
	if readTest(t, m.source(".gitignore")) != "/new.env\n" {
		t.Fatal("source ignore changed")
	}
}

func TestReviewedTrackIgnoreProtocolStrict(t *testing.T) {
	for _, tc := range []struct {
		out   string
		exit  int
		valid bool
	}{
		{"\x00\x00\x00new.env\x00", 1, true},
		{".git/info/exclude\x001\x00/new.env\x00new.env\x00", 0, true},
		{".gitignore\x001\x00!new.env\x00new.env\x00", 0, false},
		{".gitignore\x001\x00!new.env\x00new.env\x00", 1, false},
		{"\x00\x00\x00new.env\x00", 0, false},
		{"\x00\x00\x00foreign\x00", 1, false},
		{"missing fields", 0, false},
		{".gitignore\x00NaN\x00/new.env\x00new.env\x00", 0, false},
		{"\x00\x00\x00new.env\x00\x00\x00\x00new.env\x00", 1, false},
	} {
		if err := trackIgnoreRecord([]byte(tc.out), "new.env", tc.exit); (err == nil) != tc.valid {
			t.Fatalf("protocol validity=%v expected=%v", err == nil, tc.valid)
		}
	}
}

func TestReviewedTrackCancelImmediatelyAfterOriginalRename(t *testing.T) {
	m, p := trackReviewedFixture(t)
	original, err := os.Lstat(m.source(p.Summary().Path))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := applyReviewedTrack(ctx, p, func(x *reviewedTrackExecution) {
		x.after = func(effect string) {
			if effect == "original-renamed" {
				cancel()
			}
		}
	})
	if !errors.Is(err, context.Canceled) || r.Outcome != "unknown" || r.Effects.Backup != "unconfirmed" || r.Effects.SourceMoved != "unconfirmed" || r.Effects.SourceLink != "not_attempted" || r.Effects.Config != "not_attempted" || !r.ReleaseHealthy || !r.CleanupHealthy {
		t.Fatalf("rename cancellation: %+v %v", r, err)
	}
	backup, err := os.Lstat(filepath.Join(m.root, p.Summary().BackupRef))
	if err != nil || !os.SameFile(original, backup) {
		t.Fatal("original inode not retained", err)
	}
	if _, err = os.Lstat(m.source(p.Summary().Path)); !os.IsNotExist(err) {
		t.Fatal("source was linked/recreated", err)
	}
	if readTest(t, m.central(p.Summary().Path)) != "approved body\n" || readTest(t, filepath.Join(m.root, p.Summary().BackupRef)) != "approved body\n" {
		t.Fatal("retained data changed")
	}
	if readTest(t, filepath.Join(m.root, "config.json")) != string(p.e.oldConfig) {
		t.Fatal("config published after rename cancellation")
	}
	trackReviewedNoScratch(t, m)
}
