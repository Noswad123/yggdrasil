//go:build linux || darwin

package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReviewedAttachCommentedExcludeFenceBudget(t *testing.T) {
	baselineInitial, baselinePostInitial := 0, 0
	for _, tc := range []struct {
		name    string
		multi   bool
		history int
	}{
		{name: "4000-comments"},
		{name: "three-mappings-1000-comments", multi: true},
		{name: "three-mappings-retained-history", multi: true, history: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, base := attachmentGuardFixture(t)
			paths := []string{"local/settings"}
			comments := 4000
			if tc.multi {
				paths = append(paths, "other/settings", "nested/private")
				comments = 1000
			}
			for _, path := range paths {
				leaf := path
				if path == "nested/private" {
					leaf += "/value"
				}
				writeTest(t, m.source(leaf), "private")
				requireTrack(t, m, path)
			}
			for i := 0; i < tc.history; i++ {
				writeTest(t, m.central(paths[0]), fmt.Sprintf("retained private revision %d", i))
				if _, err := m.Snapshot("retained history"); err != nil {
					t.Fatal(err)
				}
			}
			target := attachmentGuardTarget(t, m, base)
			exclude := filepath.Join(m.common, "info", "exclude")
			body := strings.Repeat("#\n", comments)
			for _, path := range paths {
				body += "/" + path + "\n"
			}
			writeTest(t, exclude, body)
			before, err := os.Lstat(exclude)
			if err != nil {
				t.Fatal(err)
			}
			p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			if p.Summary().ExcludeChanged {
				t.Fatal("unexpected exclude edit")
			}
			if err := ValidateReviewedAttach(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			if tc.multi {
				reviewedAttachFenceCharges(t, p)
			}
			s, execution, err := newReviewedAttachExecution(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			initialNodes, fences := 0, 0
			s.beforeMutation = func(effect string) {
				if fences == 0 {
					initialNodes = s.budget.nodes
				}
				fences++
				t.Logf("fence=%s start nodes=%d", effect, s.budget.nodes)
			}
			r, err := s.attach(execution.e.target, execution.e.dataRoot, execution.e.consent, execution)
			t.Logf("history=%d initial nodes=%d post-initial nodes=%d fences=%d total nodes=%d cap=%d", tc.history, initialNodes, s.budget.nodes-initialNodes, fences, s.budget.nodes, s.budget.nodeLimit)
			if err != nil || r.Outcome != "succeeded" || r.LinksCreated != len(paths) || !r.ReleaseHealthy {
				t.Fatalf("apply: %+v %v", r, err)
			}
			if tc.multi && tc.history == 0 {
				baselineInitial, baselinePostInitial = initialNodes, s.budget.nodes-initialNodes
			}
			if tc.history > 0 && (initialNodes <= baselineInitial || s.budget.nodes-initialNodes != baselinePostInitial) {
				t.Fatal("retained history must add initial deep work, not repeated fence walks")
			}
			after, err := os.Lstat(exclude)
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || readTest(t, exclude) != body {
				t.Fatal("unchanged exclude was rewritten")
			}
			for _, path := range paths {
				link, err := os.Readlink(filepath.Join(target, path))
				if err != nil || link != m.central(path) {
					t.Fatalf("link %s: %v", path, err)
				}
			}
		})
	}
}

func TestReviewedAttachNodeLimits(t *testing.T) {
	t.Run("legacy-default", func(t *testing.T) {
		g := guardBudget{ctx: context.Background()}
		if err := g.spend(guardNodes); err != nil {
			t.Fatal(err)
		}
		if err := g.spend(0); err != nil {
			t.Fatal(err)
		}
		if err := g.spend(1); !errors.Is(err, ErrAttachmentLimit) {
			t.Fatal(err)
		}
		if g.nodes != guardNodes || g.nodeLimit != 0 {
			t.Fatal("legacy limit changed")
		}
		if err := g.spend(0); !errors.Is(err, ErrAttachmentLimit) {
			t.Fatal("exhaustion not sticky")
		}
	})
	t.Run("reviewed-finite", func(t *testing.T) {
		_, _, p := reviewedFixture(t)
		s, _, err := newReviewedAttachExecution(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if !p.consumed || s.budget.nodes != 0 || s.budget.nodeLimit != 65536 {
			t.Fatal("execution contract not selected before work")
		}
		if err := s.budget.spend(reviewedAttachApplyNodes); err != nil {
			t.Fatal(err)
		}
		if err := s.budget.spend(0); err != nil {
			t.Fatal(err)
		}
		if err := s.budget.spend(1); !errors.Is(err, ErrAttachmentLimit) {
			t.Fatal("unbounded reviewed execution")
		}
		if s.budget.nodes != reviewedAttachApplyNodes {
			t.Fatal("counter changed on refusal")
		}
		if _, _, err := newReviewedAttachExecution(context.Background(), p); err == nil {
			t.Fatal("plan reallocated/reused")
		}
	})
	for _, limit := range []int{-1, reviewedAttachApplyNodes + 1, int(^uint(0) >> 1)} {
		t.Run(fmt.Sprintf("invalid-%d", limit), func(t *testing.T) {
			g := guardBudget{ctx: context.Background(), nodeLimit: limit}
			if err := g.spend(0); !errors.Is(err, ErrAttachmentLimit) {
				t.Fatalf("invalid limit admitted: %v", err)
			}
			if g.nodes != 0 {
				t.Fatal("invalid limit charged work")
			}
			g.nodeLimit = 0
			if err := g.spend(0); !errors.Is(err, ErrAttachmentLimit) {
				t.Fatal("invalid limit refusal not sticky")
			}
		})
	}
	for _, nodes := range []int{-1, guardNodes + 1} {
		g := guardBudget{ctx: context.Background(), nodes: nodes}
		if err := g.spend(0); !errors.Is(err, ErrAttachmentLimit) {
			t.Fatal("invalid counter admitted")
		}
	}
}

func TestReviewedAttachExecutionBudgetContinuity(t *testing.T) {
	_, _, p := reviewedFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, x, err := newReviewedAttachExecution(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wantDeadline, _ := ctx.Deadline()
	gotDeadline, ok := s.budget.ctx.Deadline()
	if !ok || !gotDeadline.Equal(wantDeadline) {
		t.Fatal("parent deadline extended")
	}
	budget := &s.budget
	last, lastFence, fences, releases := 0, 0, 0, 0
	s.beforeMutation = func(string) {
		if &s.budget != budget || s.budget.nodeLimit != reviewedAttachApplyNodes || s.budget.nodes < last || s.budget.nodes <= lastFence {
			t.Fatal("budget replaced/reset at fence")
		}
		last = s.budget.nodes
		lastFence = last
		fences++
	}
	s.beforeRelease = func(string) {
		if &s.budget != budget || s.budget.nodes < last {
			t.Fatal("budget replaced/reset at lease release")
		}
		last = s.budget.nodes
		releases++
	}
	r, err := s.attach(x.e.target, x.e.dataRoot, x.e.consent, x)
	if err != nil || r.Outcome != "succeeded" || fences < 4 || releases < 4 || s.budget.nodes < last {
		t.Fatalf("continuity: %+v %v fences=%d releases=%d", r, err, fences, releases)
	}
	cancel()
	before := s.budget.nodes
	if err := s.budget.spend(1); !errors.Is(err, context.Canceled) || s.budget.nodes != before {
		t.Fatal("context/counter reset after execution")
	}
}

func TestReviewedAttachLegacySessionLimitsUnchanged(t *testing.T) {
	m, target, p := reviewedFixture(t)
	for _, operation := range []string{"capture", "validate", "attach"} {
		t.Run(operation, func(t *testing.T) {
			s := NewAttachmentSession(context.Background())
			defer s.Close()
			var err error
			switch operation {
			case "capture":
				_, err = s.Capture(target, m.dataRoot)
			case "validate":
				err = s.Validate(target, m.dataRoot, p.evidence.consent)
			case "attach":
				_, err = s.Attach(target, m.dataRoot, p.evidence.consent)
			}
			if err != nil {
				t.Fatal(err)
			}
			if s.budget.nodeLimit != 0 || s.budget.nodes <= 0 {
				t.Fatal("legacy resource contract changed")
			}
			if err := s.budget.spend(guardNodes - s.budget.nodes); err != nil {
				t.Fatal(err)
			}
			if err := s.budget.spend(1); !errors.Is(err, ErrAttachmentLimit) {
				t.Fatal("legacy cap increased")
			}
		})
	}
}

func TestReviewedAttachAllocatesWithoutPromotingSharedSession(t *testing.T) {
	_, _, p := reviewedFixture(t)
	shared := NewAttachmentSession(context.Background())
	defer shared.Close()
	if err := shared.budget.spend(7); err != nil {
		t.Fatal(err)
	}
	before := shared.budget
	r, err := shared.applyReviewedAttach(p)
	if err != nil || r.Outcome != "succeeded" {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if shared.budget != before || shared.budget.nodeLimit != 0 {
		t.Fatal("shared budget changed/promoted")
	}
	if err := shared.budget.spend(guardNodes - 7); err != nil {
		t.Fatal(err)
	}
	if err := shared.budget.spend(1); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("shared legacy cap lost")
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, _, p = reviewedFixture(t)
	cancel()
	s, _, err := newReviewedAttachExecution(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.budget.spend(1); !errors.Is(err, context.Canceled) || s.budget.nodes != 0 {
		t.Fatal("fresh guard lost cancellation")
	}
	_, _, p = reviewedFixture(t)
	s, _, err = newReviewedAttachExecution(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	deadline, ok := s.budget.ctx.Deadline()
	if !ok || time.Until(deadline) > 120*time.Second {
		t.Fatal("execution wall-clock cap lost")
	}
}

// Diagnose actual charged read-only components without spending the apply
// session's budget or acquiring a lease. The locked checks have identical read
// costs when run here without a lease; lease identity is measured separately.
func reviewedAttachFenceCharges(t *testing.T, p *ReviewedAttachPlan) {
	t.Helper()
	s := NewAttachmentSession(context.Background())
	defer s.Close()
	e := p.evidence
	x := &reviewedAttachExecution{e: e, nodes: e.nodes, exclude: e.exclude}
	var m *Manager
	charge := func(name string, fn func() error) {
		t.Helper()
		before := s.budget.nodes
		if err := fn(); err != nil {
			t.Fatalf("measure %s: %v", name, err)
		}
		t.Logf("fence component %s: %d nodes", name, s.budget.nodes-before)
	}
	charge("manager", func() (err error) { m, err = s.budget.manager(e.target, e.dataRoot); return err })
	charge("shallow consent and private pairs", func() error { return x.validateFence(&s.budget, m) })
	charge("target/canonical attachPlan", func() error { _, err := m.attachPlan(configurationFromReviewed(e)); return err })
	charge("exclude qualification", func() error { return x.qualifyExclude(m) })
	charge("expected nodes and exclude CAS", func() error { return x.check(&s.budget, m) })
	charge("lease store identity", func() error { _, err := s.budget.identity(m.root, true); return err })
	charge("locked shallow scope", func() error { _, _, err := s.budget.inspectScope(m, false, false); return err })
	charge("source identity", func() error { _, err := s.budget.sourceIdentity(m); return err })
	charge("config reread", func() error {
		_, _, err := s.budget.read(filepath.Join(m.root, "config.json"), guardConfigBytes, true)
		return err
	})
	charge("locked expected nodes and exclude CAS", func() error { return x.check(&s.budget, m) })
	t.Logf("read-only fence components total: %d nodes", s.budget.nodes)
}

func configurationFromReviewed(e *reviewedAttachEvidence) configuration {
	c := configuration{Version: 2}
	for _, p := range e.summary.Paths {
		c.Paths = append(c.Paths, p.Path)
		c.Mappings = append(c.Mappings, mapping{Path: p.Path, Kind: p.Kind})
	}
	return c
}

func TestReviewedAttachFenceRefusesPrivateSiblingHardlinkAlias(t *testing.T) {
	for _, effect := range []string{"verified-exclude", "link"} {
		t.Run(effect, func(t *testing.T) {
			m, base := attachmentGuardFixture(t)
			for _, path := range []string{"local/a", "local/b"} {
				writeTest(t, m.source(path), "private")
				requireTrack(t, m, path)
			}
			target := attachmentGuardTarget(t, m, base)
			p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			s := NewAttachmentSession(context.Background())
			defer s.Close()
			injected := false
			s.beforeMutation = func(got string) {
				if got != effect || injected {
					return
				}
				injected = true
				if err := os.Remove(m.central("local/b")); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(m.central("local/a"), m.central("local/b")); err != nil {
					t.Fatal(err)
				}
			}
			r, err := s.applyReviewedAttach(p)
			changed := effect == "link"
			if !injected || !errors.Is(err, ErrAttachmentBlocked) || r.Changed != changed || r.LinksCreated != 0 || !r.ReleaseHealthy {
				t.Fatalf("alias drift: %+v %v injected=%t", r, err, injected)
			}
			if changed && r.Outcome != "unknown" || !changed && r.Outcome != "failed" {
				t.Fatalf("outcome: %+v", r)
			}
			left, err := os.Stat(m.central("local/a"))
			if err != nil {
				t.Fatal(err)
			}
			right, err := os.Stat(m.central("local/b"))
			if err != nil || !left.Mode().IsRegular() || !right.Mode().IsRegular() || !os.SameFile(left, right) {
				t.Fatal("expected two regular canonical aliases")
			}
			// Controls/config are unchanged. Each canonical tree is still valid
			// and target relations remain disjoint: only the private pair check
			// catches this drift. This guards against replacing it with attachPlan.
			probe := NewAttachmentSession(context.Background())
			defer probe.Close()
			fresh, err := probe.budget.manager(target, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			actual, c, err := probe.budget.inspectScope(fresh, true, false)
			if err != nil || actual != p.evidence.consent {
				t.Fatalf("control drift: %v", err)
			}
			if _, err = fresh.attachPlan(c); err != nil {
				t.Fatalf("unexpected target/canonical rejection: %v", err)
			}
		})
	}
}

func reviewedFixture(t *testing.T) (*Manager, string, *ReviewedAttachPlan) {
	t.Helper()
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("local/settings"), "private")
	requireTrack(t, m, "local/settings")
	target := attachmentGuardTarget(t, m, base)
	p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	return m, target, p
}

func TestReviewedAttachReadOnlyLifetimeAndSummary(t *testing.T) {
	m, target, _ := reviewedFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	p, err := PrepareReviewedAttach(ctx, target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	s := p.Summary()
	if !reflect.DeepEqual(s.Paths, []ReviewedAttachPath{{"local/settings", "file", "missing"}}) || !reflect.DeepEqual(s.Parents, []string{"local"}) || s.ExcludeScope != "common" {
		t.Fatalf("summary: %+v", s)
	}
	s.Paths[0].Path = "changed"
	s.Parents[0] = "changed"
	if p.Summary().Paths[0].Path != "local/settings" || p.Summary().Parents[0] != "local" {
		t.Fatal("aliased summary")
	}
	if err = ValidateReviewedAttach(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
		t.Fatal("preview lock effect")
	}
	if _, err = os.Lstat(filepath.Join(target, "local")); !os.IsNotExist(err) {
		t.Fatal("preview parent effect")
	}
	r, err := ApplyReviewedAttach(context.Background(), p)
	if err != nil || r.Outcome != "succeeded" || !r.Changed || r.LinksCreated != 1 || !r.ReleaseHealthy {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if r, err = ApplyReviewedAttach(context.Background(), p); err == nil || r.Changed {
		t.Fatal("plan reused")
	}
	p, err = PrepareReviewedAttach(context.Background(), target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	r, err = ApplyReviewedAttach(context.Background(), p)
	if err != nil || !r.AlreadyAttached || r.Changed {
		t.Fatalf("already: %+v %v", r, err)
	}
}

func TestReviewedAttachExcludeParentsAndDirectory(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("nested/private/value"), "secret")
	requireTrack(t, m, "nested/private")
	target := attachmentGuardTarget(t, m, base)
	if err := os.Remove(filepath.Join(m.common, "info", "exclude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(m.common, "info")); err != nil {
		t.Fatal(err)
	}
	p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if s := p.Summary(); !s.ExcludeChanged || !s.ExcludeParent || s.Paths[0].Kind != "directory" {
		t.Fatalf("summary: %+v", s)
	}
	session := NewAttachmentSession(context.Background())
	defer session.Close()
	var effects []string
	session.afterMutation = func(effect string) { effects = append(effects, effect) }
	r, err := session.applyReviewedAttach(p)
	if err != nil || r.LinksCreated != 1 || !r.Changed {
		t.Fatalf("apply: %+v %v (%v)", r, err, effects)
	}
	if !reflect.DeepEqual(effects, []string{"parent", "exclude", "parent", "link"}) {
		t.Fatalf("effects %v", effects)
	}
}

func TestReviewedAttachPreApplyDrift(t *testing.T) {
	for _, change := range []string{"config", "exclude", "parent", "target", "filled", "relative-link", "tracked", "marker"} {
		t.Run(change, func(t *testing.T) {
			m, target, p := reviewedFixture(t)
			switch change {
			case "config":
				writeTest(t, filepath.Join(m.root, "config.json"), readTest(t, filepath.Join(m.root, "config.json"))+" ")
			case "exclude":
				writeTest(t, filepath.Join(m.common, "info", "exclude"), "# changed\n")
			case "parent":
				if err := os.Mkdir(filepath.Join(target, "local"), 0700); err != nil {
					t.Fatal(err)
				}
			case "target":
				if err := os.Rename(target, target+"-moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
			case "filled", "relative-link":
				if err := os.Mkdir(filepath.Join(target, "local"), 0700); err != nil {
					t.Fatal(err)
				}
				link := m.central("local/settings")
				if change == "relative-link" {
					link, _ = filepath.Rel(filepath.Join(target, "local"), link)
				}
				if err := os.Symlink(link, filepath.Join(target, "local/settings")); err != nil {
					t.Fatal(err)
				}
			case "tracked":
				writeTest(t, filepath.Join(target, "local/settings"), "tracked")
				gitTest(t, target, "add", "-f", "local/settings")
			case "marker":
				writeTest(t, filepath.Join(m.common, "hooks", ".ygg-post-checkout.json"), "managed")
			}
			if err := ValidateReviewedAttach(context.Background(), p); err == nil {
				t.Fatal("validated drift")
			}
			r, err := ApplyReviewedAttach(context.Background(), p)
			if err == nil || r.Changed || r.Outcome != "failed" || !r.ReleaseHealthy {
				t.Fatalf("drift: %+v %v", r, err)
			}
			if _, err = os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
				t.Fatal("left lock")
			}
		})
	}
}

func TestReviewedAttachLinkedRemovalAndRelativeRefusal(t *testing.T) {
	m, target, p := reviewedFixture(t)
	if _, err := ApplyReviewedAttach(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(target, "local/settings")
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r, err := ApplyReviewedAttach(context.Background(), p)
	if err == nil || r.Changed {
		t.Fatalf("removed: %+v %v", r, err)
	}
	rel, _ := filepath.Rel(filepath.Dir(path), m.central("local/settings"))
	if err = os.Symlink(rel, path); err != nil {
		t.Fatal(err)
	}
	if _, err = PrepareReviewedAttach(context.Background(), target, m.dataRoot); err == nil {
		t.Fatal("relative equivalent accepted")
	}
}

func TestReviewedAttachMidEffectDriftAndCancellation(t *testing.T) {
	for _, effect := range []string{"parent", "link", "exclude", "cancel", "release", "before"} {
		t.Run(effect, func(t *testing.T) {
			m, target, p := reviewedFixture(t)
			if effect == "exclude" {
				writeTest(t, filepath.Join(m.common, "info", "exclude"), "")
				var err error
				p, err = PrepareReviewedAttach(context.Background(), target, m.dataRoot)
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := NewAttachmentSession(ctx)
			defer s.Close()
			s.afterMutation = func(got string) {
				if effect == "cancel" {
					cancel()
					return
				}
				if got == effect {
					writeTest(t, filepath.Join(m.common, "info", "exclude"), "# foreign\n")
				}
			}
			if effect == "before" {
				s.beforeMutation = func(string) { writeTest(t, filepath.Join(m.common, "info", "exclude"), "# foreign\n") }
			}
			if effect == "release" {
				s.beforeRelease = func(path string) { writeTest(t, path, "foreign") }
			}
			r, err := s.applyReviewedAttach(p)
			if err == nil {
				t.Fatal("accepted drift/cancellation")
			}
			if effect == "before" {
				if r.Changed || r.Outcome != "failed" {
					t.Fatalf("before: %+v", r)
				}
			} else if effect == "release" {
				if r.ReleaseHealthy || r.Outcome != "unknown" {
					t.Fatalf("release: %+v", r)
				}
			} else if !r.Changed || r.Outcome != "unknown" {
				t.Fatalf("partial: %+v %v", r, err)
			}
			if effect == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if effect != "release" {
				if _, err = os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
					t.Fatal("left lock")
				}
			}
		})
	}
}

func TestReviewedAttachInvalidAndUnconfigured(t *testing.T) {
	for _, p := range []*ReviewedAttachPlan{nil, {}} {
		if p.Summary().Paths != nil {
			t.Fatal("nonzero summary")
		}
		if err := ValidateReviewedAttach(context.Background(), p); err == nil {
			t.Fatal("validated zero")
		}
		if r, err := ApplyReviewedAttach(context.Background(), p); err == nil || r.Changed {
			t.Fatal("applied zero")
		}
	}
	m, _ := setup(t)
	if _, err := PrepareReviewedAttach(context.Background(), m.worktree, m.dataRoot); err == nil {
		t.Fatal("uninitialized accepted")
	}
	requireInit(t, m)
	p, err := PrepareReviewedAttach(context.Background(), m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Summary().Paths) != 0 {
		t.Fatal("unexpected paths")
	}
	r, err := ApplyReviewedAttach(context.Background(), p)
	if err != nil || r.Changed || !r.AlreadyAttached {
		t.Fatalf("empty: %+v %v", r, err)
	}
	foreign := &ReviewedAttachPlan{evidence: p.evidence}
	if err := ValidateReviewedAttach(context.Background(), foreign); err == nil {
		t.Fatal("validated foreign plan")
	}
	if r, err := ApplyReviewedAttach(context.Background(), foreign); err == nil || r.Changed {
		t.Fatal("applied foreign plan")
	}
}

func TestReviewedAttachStagedExcludeCancellation(t *testing.T) {
	m, target, _ := reviewedFixture(t)
	writeTest(t, filepath.Join(m.common, "info", "exclude"), "")
	p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewAttachmentSession(ctx)
	defer s.Close()
	s.beforeMutation = func(effect string) {
		if effect == "exclude-replace" {
			cancel()
		}
	}
	r, err := s.applyReviewedAttach(p)
	if !errors.Is(err, context.Canceled) || !r.Changed || r.Outcome != "unknown" || !r.ReleaseHealthy {
		t.Fatalf("staged: %+v %v", r, err)
	}
	if readTest(t, filepath.Join(m.common, "info", "exclude")) != "" {
		t.Fatal("replaced exclude")
	}
	matches, err := filepath.Glob(filepath.Join(m.common, "info", ".ygg-write-*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("temporary cleanup: %v %v", matches, err)
	}
}

func TestReviewedAttachDoesNotAbsorbForeignSibling(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	for _, path := range []string{"local/a", "local/b"} {
		writeTest(t, m.source(path), "private")
		requireTrack(t, m, path)
	}
	target := attachmentGuardTarget(t, m, base)
	if err := os.Mkdir(filepath.Join(target, "local"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, midEffect := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "after-own-link"}[midEffect], func(t *testing.T) {
			p, err := PrepareReviewedAttach(context.Background(), target, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			s := NewAttachmentSession(context.Background())
			defer s.Close()
			fill := func() {
				if err := os.Symlink(m.central("local/b"), filepath.Join(target, "local/b")); err != nil {
					t.Fatal(err)
				}
			}
			if midEffect {
				s.afterMutation = func(effect string) {
					if effect == "link" {
						fill()
					}
				}
			} else {
				fill()
			}
			r, err := s.applyReviewedAttach(p)
			if err == nil || r.Changed != midEffect {
				t.Fatalf("foreign sibling: %+v %v", r, err)
			}
			if midEffect && r.Outcome != "unknown" {
				t.Fatalf("partial: %+v", r)
			}
			for _, path := range []string{"local/a", "local/b"} {
				if err := os.Remove(filepath.Join(target, path)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestReviewedAttachDoesNotFreezePrivateBodies(t *testing.T) {
	m, _, p := reviewedFixture(t)
	writeTest(t, m.central("local/settings"), "changed private body with a different size")
	if err := ValidateReviewedAttach(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if r, err := ApplyReviewedAttach(context.Background(), p); err != nil || r.LinksCreated != 1 {
		t.Fatalf("live body: %+v %v", r, err)
	}
}
