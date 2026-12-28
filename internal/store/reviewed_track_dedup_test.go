package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// public.txt occurs in all four inventories. Each other name occurs in exactly
// one, so neither repository nor either inventory kind can stand in for another.
func trackOwnershipUnionFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	m, base := setup(t)
	requireInit(t, m)
	target := filepath.Join(base, "selected")
	gitTest(t, m.worktree, "worktree", "add", "-b", "selected", target)
	for _, repo := range []struct{ dir, prefix string }{{m.worktree, "main"}, {target, "selected"}} {
		head := "only-" + repo.prefix + "-HEAD.txt"
		index := "only-" + repo.prefix + "-index.txt"
		writeTest(t, filepath.Join(repo.dir, head), "public HEAD fixture")
		gitTest(t, repo.dir, "add", "--", head)
		gitTest(t, repo.dir, "commit", "-m", "Independent source inventory")
		gitTest(t, repo.dir, "rm", "--cached", "--", head)
		writeTest(t, filepath.Join(repo.dir, index), "public index fixture")
		gitTest(t, repo.dir, "add", "--", index)
	}
	return m, target
}

func TestReviewedTrackOwnershipDedupCompleteUnion(t *testing.T) {
	m, target := trackOwnershipUnionFixture(t)
	writeTest(t, filepath.Join(target, "new.env"), "approved")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	g := &guardBudget{ctx: ctx}
	guarded, err := g.manager(target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	calls := make(map[string]int)
	meter := reviewedTrackMeter(func(phase string, used, total int) { calls[phase]++ })
	p, err := captureTrackOwnership(g, guarded, "new.env", meter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls["ownership.inventory"] != 4 || calls["ownership.alias_compare"] != 5 {
		t.Fatalf("must fetch all four inventories and compare their exact union once: %v", calls)
	}
	for _, name := range []string{"public.txt", "only-main-HEAD.txt", "only-main-index.txt", "only-selected-HEAD.txt", "only-selected-index.txt"} {
		if _, ok := p.nodes[filepath.Join(target, name)]; !ok {
			t.Fatalf("missing alias witness for union member %q", name)
		}
	}
	if err = p.check(g); err != nil {
		t.Fatal(err)
	}
	// A late change to a name seen ONLY in the main inventory still invalidates
	// the proof, despite that name being absent from the selected checkout.
	writeTest(t, filepath.Join(target, "only-main-index.txt"), "foreign late alias input")
	if err = p.check(g); !errors.Is(err, ErrAttachmentConsentChanged) {
		t.Fatal("late union alias drift accepted", err)
	}
}

func TestReviewedTrackOwnershipDedupNeverDropsOwnedUnionMember(t *testing.T) {
	for _, name := range []string{"public.txt", "only-main-HEAD.txt", "only-main-index.txt", "only-selected-HEAD.txt", "only-selected-index.txt"} {
		t.Run(name, func(t *testing.T) {
			m, target := trackOwnershipUnionFixture(t)
			path := filepath.Join(target, name)
			writeTest(t, path, "selected original")
			original, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = PrepareReviewedTrack(context.Background(), target, m.dataRoot, name); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatal("owned union member accepted", err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(original, after) || readTest(t, path) != "selected original" {
				t.Fatal("owned source changed", err)
			}
			if _, err = os.Lstat(m.central(name)); !os.IsNotExist(err) {
				t.Fatal("owned source published", err)
			}
			trackReviewedNoScratch(t, m)
		})
	}
}

func TestReviewedTrackOwnershipDedupIsExactNotCaseOrUnicodeFolded(t *testing.T) {
	m, _ := setup(t)
	requireInit(t, m)
	gitTest(t, m.worktree, "config", "core.ignorecase", "false")
	gitTest(t, m.worktree, "config", "core.precomposeunicode", "false")
	// Put distinct raw names in the index without requiring the host filesystem
	// to support their simultaneous physical spellings (e.g. case-folding APFS).
	oid := gitTest(t, m.worktree, "rev-parse", "HEAD:public.txt")
	names := []string{"Case.txt", "case.txt", "e\u0301.txt", "\u00e9.txt"}
	for _, name := range names {
		gitTest(t, m.worktree, "update-index", "--add", "--cacheinfo", "100644,"+oid+","+name)
	}
	writeTest(t, m.source("new.env"), "approved")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	g := &guardBudget{ctx: ctx}
	guarded, err := g.manager(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	calls := make(map[string]int)
	p, err := captureTrackOwnership(g, guarded, "new.env", func(phase string, used, total int) { calls[phase]++ }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls["ownership.inventory"] != 2 || calls["ownership.alias_compare"] != 5 {
		t.Fatalf("distinct exact names dropped or duplicate admin reprobed: %v", calls)
	}
	for _, name := range names {
		if _, ok := p.nodes[m.source(name)]; !ok {
			t.Fatalf("missing distinct spelling %q", name)
		}
	}
	for _, candidate := range []string{"case.txt", "\u00e9.txt"} {
		writeTest(t, m.source(candidate), "owned original")
		if _, err = PrepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, candidate); !errors.Is(err, ErrAttachmentBlocked) {
			t.Fatal("distinct owned spelling accepted", candidate, err)
		}
	}
}

// Exploration has no completion guarantee at 1,000 entries, but never permits
// raising/resetting a cap or treating a late published partial as a passing case.
func TestReviewedTrack1000FlatFilesExploratoryResourceBudget(t *testing.T) {
	m, _ := setup(t)
	for i := 0; i < 999; i++ {
		writeTest(t, m.source(fmt.Sprintf("tracked-%04d.txt", i)), "public\n")
	}
	gitTest(t, m.worktree, "add", ".")
	gitTest(t, m.worktree, "commit", "-m", "Exploratory source inventory")
	requireInit(t, m)
	writeTest(t, m.source("new.env"), "approved")
	original, err := os.Lstat(m.source("new.env"))
	if err != nil {
		t.Fatal(err)
	}
	config := readTest(t, filepath.Join(m.root, "config.json"))
	counts, calls := make(map[string]int), make(map[string]int)
	meter := reviewedTrackMeter(func(phase string, used, total int) { counts[phase] += used; calls[phase]++ })
	p, err := prepareReviewedTrack(context.Background(), m.worktree, m.dataRoot, "new.env", meter)
	defer func() {
		t.Logf("preview=%d apply=%d inventories=%d comparisons=%d full_scans=%d", counts["preview.total"], counts["apply.total"], calls["ownership.inventory"], calls["ownership.alias_compare"], calls["ownership.full_scan"])
	}()
	if err != nil {
		if !errors.Is(err, ErrAttachmentLimit) {
			t.Fatal("unexpected exploratory preview error", err)
		}
		t.Log("bounded preview refusal before source acquisition or live publication")
	} else {
		r, applyErr := applyReviewedTrack(context.Background(), p, func(x *reviewedTrackExecution) { x.meter = meter })
		if applyErr == nil {
			if r.Outcome != "succeeded" || !r.ReleaseHealthy || !r.CleanupHealthy {
				t.Fatalf("unhealthy exploration: %+v", r)
			}
			trackReviewedNoScratch(t, m)
			return
		}
		if !errors.Is(applyErr, ErrAttachmentLimit) || !r.ReleaseHealthy || !r.CleanupHealthy {
			t.Fatalf("unexpected exploration: %+v %v", r, applyErr)
		}
		for _, state := range []string{r.Effects.Central, r.Effects.Objects, r.Effects.Checkpoint, r.Effects.Exclude, r.Effects.Backup, r.Effects.SourceMoved, r.Effects.SourceLink, r.Effects.Config} {
			if state != "not_attempted" {
				t.Fatalf("late published partial is not an acceptable exploratory refusal: %+v %v", r, applyErr)
			}
		}
	}
	after, err := os.Lstat(m.source("new.env"))
	if err != nil || !os.SameFile(original, after) || !after.Mode().IsRegular() || readTest(t, m.source("new.env")) != "approved" {
		t.Fatal("exploratory refusal changed source", err)
	}
	if readTest(t, filepath.Join(m.root, "config.json")) != config {
		t.Fatal("exploratory refusal changed config")
	}
	for _, path := range []string{m.central("new.env"), filepath.Join(m.root, "imports"), filepath.Join(m.private(), ".git", "refs", "heads", "main")} {
		if _, err = os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("exploratory refusal published live data", path, err)
		}
	}
	trackReviewedNoScratch(t, m)
}
