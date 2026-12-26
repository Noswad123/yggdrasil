package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"time"
)

// Reviewed execution pays for frozen proof rechecks and short leases at every
// effect fence. Four legacy node budgets provide engineering headroom, not a
// completion guarantee. One monotonic counter covers the entire attempt. This
// does not change the inherited 120s deadline or byte/entry/config/mapping caps,
// and fixed-size cleanup remains budget-independent. Only a fresh guard after
// successful opaque-plan consumption may select this unexported finite cap.
const reviewedAttachApplyNodes = 4 * guardNodes

// ReviewedAttachPath describes only a configured target-relative mapping.
type ReviewedAttachPath struct{ Path, Kind, State string }

// ReviewedAttachSummary contains only public relative paths and effect classes.
// Parents excludes Git metadata parents, which are represented by ExcludeParent.
type ReviewedAttachSummary struct {
	Paths          []ReviewedAttachPath
	Parents        []string
	ExcludeChanged bool
	ExcludeScope   string
	ExcludeParent  bool
}

// ReviewedAttachPlan owns evidence, not a live session or preview context. Only
// consumption is mutable; execution progress belongs to a single apply attempt.
type ReviewedAttachPlan struct {
	mu       sync.Mutex
	consumed bool
	owner    *ReviewedAttachPlan
	evidence *reviewedAttachEvidence
}

type reviewedAttachNode struct {
	identity string
	mode     os.FileMode
	link     string
}

type reviewedAttachEvidence struct {
	target, dataRoot                        string
	worktree, common, admin, sourceIdentity string
	consent                                 AttachmentConsent
	summary                                 ReviewedAttachSummary
	nodes                                   map[string]reviewedAttachNode
	exclude                                 attachmentExclude
}

func (p *ReviewedAttachPlan) Summary() ReviewedAttachSummary {
	if p == nil || p.evidence == nil {
		return ReviewedAttachSummary{}
	}
	s := p.evidence.summary
	s.Paths = append([]ReviewedAttachPath(nil), s.Paths...)
	s.Parents = append([]string(nil), s.Parents...)
	return s
}

func reviewedNode(g *guardBudget, path string) (reviewedAttachNode, error) {
	st, err := g.lstat(path)
	if os.IsNotExist(err) {
		return reviewedAttachNode{}, nil
	}
	if err != nil {
		return reviewedAttachNode{}, err
	}
	id, err := guardIdentity(st)
	if err != nil {
		return reviewedAttachNode{}, err
	}
	n := reviewedAttachNode{identity: id, mode: st.Mode()}
	if st.Mode()&os.ModeSymlink != 0 {
		n.link, err = os.Readlink(path)
		if len(n.link) > guardPathBytes {
			return n, ErrAttachmentLimit
		}
	}
	return n, err
}

func captureReviewedAttach(s *AttachmentSession, target, dataRoot string) (*reviewedAttachEvidence, error) {
	g := &s.budget
	m, err := g.manager(target, dataRoot)
	if err != nil {
		return nil, err
	}
	a, c, err := g.inspect(m)
	if err != nil {
		return nil, err
	}
	if !a.Initialized {
		return nil, ErrAttachmentBlocked
	}
	paths, err := m.attachPlan(c)
	if err != nil {
		return nil, err
	}
	ex, err := g.excludePlan(m, c.Paths)
	if err != nil {
		return nil, err
	}
	e := &reviewedAttachEvidence{target: target, dataRoot: dataRoot, worktree: m.worktree, common: m.common, admin: m.guardAdmin, sourceIdentity: m.guardSourceIdentity, consent: a, nodes: make(map[string]reviewedAttachNode), exclude: ex}
	e.summary.ExcludeChanged = !bytes.Equal(ex.old, ex.next)
	e.summary.ExcludeScope = "common"
	if filepath.Dir(filepath.Dir(ex.path)) != m.common {
		e.summary.ExcludeScope = "checkout"
	}
	e.summary.ExcludeParent = e.summary.ExcludeChanged && ex.parentIdentity == ""
	// Freeze leaves and all ancestors, including absent tails. Directory mtimes
	// are intentionally excluded: our own children change them, not identity.
	add := func(path string) error {
		for q := path; ; q = filepath.Dir(q) {
			if _, ok := e.nodes[q]; !ok {
				n, err := reviewedNode(g, q)
				if err != nil {
					return err
				}
				e.nodes[q] = n
			}
			if filepath.Dir(q) == q {
				break
			}
		}
		return nil
	}
	parents := make(map[string]bool)
	for _, p := range paths {
		if len(p.Path) > 4096 {
			return nil, ErrAttachmentLimit
		}
		if err = add(m.source(p.Path)); err != nil {
			return nil, err
		}
		n := e.nodes[m.source(p.Path)]
		// Attach authority requires the exact absolute raw link, not Status's
		// more permissive notion of equivalent links.
		if p.State == "linked" && n.link != m.central(p.Path) {
			return nil, ErrAttachmentBlocked
		}
		e.summary.Paths = append(e.summary.Paths, ReviewedAttachPath{p.Path, c.kind(p.Path), p.State})
		for q := filepath.Dir(m.source(p.Path)); q != m.worktree; q = filepath.Dir(q) {
			if e.nodes[q].identity == "" {
				rel, _ := filepath.Rel(m.worktree, q)
				parents[rel] = true
			}
		}
	}
	if err = add(ex.path); err != nil {
		return nil, err
	}
	for p := range parents {
		e.summary.Parents = append(e.summary.Parents, p)
	}
	sort.Strings(e.summary.Parents)
	return e, nil
}

// PrepareReviewedAttach captures bounded, read-only evidence for an initialized
// store. It neither initializes storage nor acquires a store lease.
func PrepareReviewedAttach(ctx context.Context, target, dataRoot string) (*ReviewedAttachPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s := NewAttachmentSession(ctx)
	defer s.Close()
	e, err := captureReviewedAttach(s, target, dataRoot)
	if err == nil {
		// A second bounded observation detects unstable multi-object capture;
		// neither observation creates locks or refreshes approved authority.
		var again *reviewedAttachEvidence
		again, err = captureReviewedAttach(s, target, dataRoot)
		if err == nil && !reflect.DeepEqual(e, again) {
			err = ErrAttachmentConsentChanged
		}
	}
	if err != nil {
		return nil, attachmentError(err)
	}
	p := &ReviewedAttachPlan{evidence: e}
	p.owner = p
	return p, nil
}

// ValidateReviewedAttach compares current evidence without refreshing authority
// or consuming the plan. The caller supplies a new context after human review.
func ValidateReviewedAttach(ctx context.Context, p *ReviewedAttachPlan) error {
	if p == nil || p.owner != p || p.evidence == nil {
		return ErrAttachmentBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s := NewAttachmentSession(ctx)
	defer s.Close()
	e, err := captureReviewedAttach(s, p.evidence.target, p.evidence.dataRoot)
	if err == nil && !reflect.DeepEqual(e, p.evidence) {
		err = ErrAttachmentConsentChanged
	}
	return attachmentError(err)
}

// ApplyReviewedAttach consumes p once, even on refusal, using a new apply-scoped
// session. Only original edits and explicitly recorded own progress are allowed.
func ApplyReviewedAttach(ctx context.Context, p *ReviewedAttachPlan) (AttachmentResult, error) {
	s, x, err := newReviewedAttachExecution(ctx, p)
	if err != nil {
		return AttachmentResult{Outcome: "failed", ReleaseHealthy: true}, err
	}
	defer s.Close()
	return s.attach(x.e.target, x.e.dataRoot, x.e.consent, x)
}

// Private test entry point copies only fault seams and the parent context into
// the fresh execution session. A supplied/shared session's budget is untouched.
func (s *AttachmentSession) applyReviewedAttach(p *ReviewedAttachPlan) (AttachmentResult, error) {
	fresh, x, err := newReviewedAttachExecution(s.budget.ctx, p)
	if err != nil {
		return AttachmentResult{Outcome: "failed", ReleaseHealthy: true}, err
	}
	defer fresh.Close()
	fresh.beforeMutation, fresh.afterMutation, fresh.beforeRelease = s.beforeMutation, s.afterMutation, s.beforeRelease
	return fresh.attach(x.e.target, x.e.dataRoot, x.e.consent, x)
}

func newReviewedAttachExecution(ctx context.Context, p *ReviewedAttachPlan) (*AttachmentSession, *reviewedAttachExecution, error) {
	if p == nil {
		return nil, nil, ErrAttachmentBlocked
	}
	p.mu.Lock()
	if p.owner != p || p.consumed || p.evidence == nil {
		p.mu.Unlock()
		return nil, nil, ErrAttachmentBlocked
	}
	p.consumed = true
	e := p.evidence
	p.mu.Unlock()
	// Allocate and select the execution-specific resource contract once, after
	// consumption and before any charged work. Never reset it between leases.
	s := NewAttachmentSession(ctx)
	s.budget.nodeLimit = reviewedAttachApplyNodes
	x := &reviewedAttachExecution{e: e, nodes: make(map[string]reviewedAttachNode), exclude: e.exclude}
	for path, n := range e.nodes {
		x.nodes[path] = n
	}
	return s, x, nil
}

type reviewedAttachExecution struct {
	e       *reviewedAttachEvidence
	nodes   map[string]reviewedAttachNode
	exclude attachmentExclude
}

// validateFence preserves exact consent and private-filesystem mapping relation
// checks without walking private Git history again. Initial capture/apply still
// inspect deeply; Attach never executes or modifies that history. attachPlan
// below checks current canonical trees, but its relation checks use the target
// filesystem, so they cannot replace these private-filesystem checks.
func (x *reviewedAttachExecution) validateFence(g *guardBudget, m *Manager) error {
	actual, c, err := g.inspectScope(m, true, false)
	if err != nil {
		return err
	}
	if actual != x.e.consent {
		return ErrAttachmentConsentChanged
	}
	for i, p := range c.Paths {
		for _, q := range c.Paths[:i] {
			related, err := m.relatedPaths(filepath.Join(m.private(), "files"), p, q)
			if err != nil {
				return err
			}
			if related {
				return ErrAttachmentBlocked
			}
		}
	}
	return nil
}

// qualifyExclude rechecks the Git-dependent proposal inputs outside the lease.
// Config/mappings and exact old bytes are already pinned by the fences, so
// rescanning every exclude line to derive identical proposed bytes would charge
// pure computation repeatedly against the shared node budget. Only the original
// proposal, plus verified own replacement progress, remains authoritative.
func (x *reviewedAttachExecution) qualifyExclude(m *Manager) error {
	path, err := attachmentExcludePath(m)
	if err != nil {
		return err
	}
	if path != x.exclude.path {
		return ErrAttachmentConsentChanged
	}
	precompose, err := m.sourcePrecomposes()
	if err != nil {
		return err
	}
	if precompose != x.exclude.precompose {
		return ErrAttachmentConsentChanged
	}
	return nil
}

// check is read-only and subprocess-free, including under the short lease.
func (x *reviewedAttachExecution) check(g *guardBudget, m *Manager) error {
	if m.worktree != x.e.worktree || m.common != x.e.common || m.guardAdmin != x.e.admin || m.guardSourceIdentity != x.e.sourceIdentity {
		return ErrAttachmentConsentChanged
	}
	for path, want := range x.nodes {
		got, err := reviewedNode(g, path)
		if err != nil {
			return err
		}
		if got != want {
			return ErrAttachmentConsentChanged
		}
	}
	return g.excludeUnchanged(x.exclude)
}

// Record exactly one just-created object before any callback. Never absorb a
// fresh tree snapshot after a callback, which could authorize foreign effects.
func (x *reviewedAttachExecution) created(g *guardBudget, path, link string, directory bool) error {
	want, ok := x.nodes[path]
	if !ok || want.identity != "" {
		return ErrAttachmentConsentChanged
	}
	n, err := reviewedNode(g, path)
	if err != nil {
		return err
	}
	if n.identity == "" || directory && !n.mode.IsDir() || !directory && (n.mode&os.ModeSymlink == 0 || n.link != link) {
		return ErrAttachmentConsentChanged
	}
	x.nodes[path] = n
	if path == filepath.Dir(x.exclude.path) {
		x.exclude.parentIdentity = n.identity
	}
	return nil
}

func (x *reviewedAttachExecution) replacedExclude(st os.FileInfo) error {
	id, err := guardIdentity(st)
	if err != nil {
		return err
	}
	x.nodes[x.exclude.path] = reviewedAttachNode{identity: id, mode: st.Mode()}
	x.exclude.identity, x.exclude.exists = id, true
	x.exclude.old = x.exclude.next
	return nil
}
