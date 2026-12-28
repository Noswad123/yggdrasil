package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"
)

// ReviewedInitializeSummary describes explicit absent-only initialization.
// Parents contains only missing DataRoot components, in creation order.
type ReviewedInitializeSummary struct {
	DataRoot, StoreRoot, CommonDir string
	Parents                        []string
}

type ReviewedInitializeEffects struct {
	Parents, Staging, Publication, Durability string
}

type ReviewedInitializeResult struct {
	Outcome                        string
	Effects                        ReviewedInitializeEffects
	ParentsCreated                 int
	ReleaseHealthy, CleanupHealthy bool
}

// ReviewedInitializePlan retains immutable evidence, never a context or lease.
// Copies are invalid; consumption is the only mutable plan state.
type ReviewedInitializePlan struct {
	mu       sync.Mutex
	owner    *ReviewedInitializePlan
	consumed bool
	e        *reviewedInitializeEvidence
}

type reviewedInitializeEvidence struct {
	source, dataRoot, worktree, common, admin, sourceIdentity string
	summary                                                   ReviewedInitializeSummary
	nodes                                                     map[string]reviewedAttachNode
	files                                                     map[string]string
}

func (p *ReviewedInitializePlan) Summary() ReviewedInitializeSummary {
	if p == nil || p.owner != p || p.e == nil {
		return ReviewedInitializeSummary{}
	}
	s := p.e.summary
	s.Parents = append([]string(nil), s.Parents...)
	return s
}

// This finite ordinary Git layout has no checkpoint, objects, index, hooks,
// templates, logs, includes, or main ref. Git is not run against it during apply.
func reviewedInitializeDirs() []string {
	return []string{"", "private", "private/files", "private/.git", "private/.git/objects", "private/.git/objects/info", "private/.git/objects/pack", "private/.git/refs", "private/.git/refs/heads", "private/.git/refs/tags"}
}

func reviewedInitializeFiles(common string) (map[string]string, error) {
	wire := struct {
		Version   int       `json:"version"`
		CommonDir string    `json:"source_common_dir"`
		Mappings  []mapping `json:"mappings"`
	}{2, common, []mapping{}}
	b, err := json.MarshalIndent(wire, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(b)+1 > guardConfigBytes {
		return nil, ErrAttachmentLimit
	}
	return map[string]string{
		"config.json":         string(b) + "\n",
		"private/.git/HEAD":   "ref: refs/heads/main\n",
		"private/.git/config": "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n\tlogallrefupdates = false\n",
	}, nil
}

func captureReviewedInitialize(g *guardBudget, source, dataRoot string) (*reviewedInitializeEvidence, error) {
	m, err := g.manager(source, dataRoot)
	if err != nil {
		return nil, err
	}
	selected, err := g.canonical(source)
	if err != nil || selected != m.worktree {
		return nil, ErrAttachmentBlocked
	}
	if err = g.markers(m); err != nil {
		return nil, err
	}
	e := &reviewedInitializeEvidence{source: source, dataRoot: dataRoot, worktree: m.worktree, common: m.common, admin: m.guardAdmin, sourceIdentity: m.guardSourceIdentity, nodes: make(map[string]reviewedAttachNode)}
	e.summary = ReviewedInitializeSummary{DataRoot: m.dataRoot, StoreRoot: m.root, CommonDir: m.common}
	// Freeze physical source/admin/common and canonical storage ancestors. No
	// private tree traversal or source body/object read is authorized here.
	for _, path := range []string{m.worktree, m.common, m.guardAdmin, m.dataRoot} {
		if err = g.checkPath(path, path == m.dataRoot, false); err != nil {
			return nil, err
		}
		for q := path; ; q = filepath.Dir(q) {
			if _, ok := e.nodes[q]; !ok {
				n, err := reviewedNode(g, q)
				if err != nil {
					return nil, err
				}
				if n.identity != "" && !n.mode.IsDir() {
					return nil, ErrAttachmentBlocked
				}
				e.nodes[q] = n
			}
			if filepath.Dir(q) == q {
				break
			}
		}
	}
	for q := m.dataRoot; e.nodes[q].identity == ""; q = filepath.Dir(q) {
		e.summary.Parents = append([]string{q}, e.summary.Parents...)
	}
	metadata := []string{filepath.Join(m.worktree, ".git")}
	if m.guardAdmin != m.common {
		metadata = append(metadata, filepath.Join(m.guardAdmin, "commondir"), filepath.Join(m.guardAdmin, "gitdir"))
	}
	for _, path := range metadata {
		n, err := reviewedNode(g, path)
		if err != nil {
			return nil, err
		}
		e.nodes[path] = n
	}
	if err = g.checkPath(m.root, true, false); err != nil {
		return nil, err
	}
	if _, err = g.lstat(m.root); !os.IsNotExist(err) {
		return nil, ErrAttachmentBlocked
	}
	e.files, err = reviewedInitializeFiles(m.common)
	if err != nil {
		return nil, err
	}
	// Approval includes the complete permanent layout, not just a root path
	// which might leave insufficient room for its fixed metadata descendants.
	for _, rel := range reviewedInitializeDirs() {
		if len(filepath.Join(m.root, rel)) > guardPathBytes {
			return nil, ErrAttachmentLimit
		}
	}
	for rel := range e.files {
		if len(filepath.Join(m.root, rel)) > guardPathBytes {
			return nil, ErrAttachmentLimit
		}
	}
	return e, err
}

// PrepareReviewedInitialize is read-only and acquires no legacy store mutex or
// filesystem lock. Absence observation alone never authorizes initialization.
func PrepareReviewedInitialize(ctx context.Context, source, dataRoot string) (*ReviewedInitializePlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	g := &guardBudget{ctx: ctx}
	e, err := captureReviewedInitialize(g, source, dataRoot)
	if err == nil {
		var again *reviewedInitializeEvidence
		again, err = captureReviewedInitialize(g, source, dataRoot)
		if err == nil && !reflect.DeepEqual(e, again) {
			err = ErrAttachmentConsentChanged
		}
	}
	if err != nil {
		return nil, attachmentError(err)
	}
	p := &ReviewedInitializePlan{e: e}
	p.owner = p
	return p, nil
}

// check compares only metadata and bounded Git administrative marker bytes.
// It never probes Git, adopts new evidence, or reads private objects/bodies.
func (e *reviewedInitializeEvidence) check(g *guardBudget, nodes map[string]reviewedAttachNode, absent bool) error {
	for _, pair := range [][2]string{{e.source, e.worktree}, {e.dataRoot, e.summary.DataRoot}} {
		got, err := g.canonical(pair[0])
		if err != nil {
			return err
		}
		if got != pair[1] {
			return ErrAttachmentConsentChanged
		}
	}
	for path, want := range nodes {
		got, err := reviewedNode(g, path)
		if err != nil {
			return err
		}
		if got != want {
			return ErrAttachmentConsentChanged
		}
	}
	m := &Manager{worktree: e.worktree, common: e.common, guardAdmin: e.admin, guard: g}
	id, err := g.sourceIdentity(m)
	if err != nil {
		return err
	}
	if id != e.sourceIdentity {
		return ErrAttachmentConsentChanged
	}
	if err = g.markers(m); err != nil {
		return err
	}
	if absent {
		if err = g.checkPath(e.summary.StoreRoot, true, false); err != nil {
			return err
		}
		if _, err = g.lstat(e.summary.StoreRoot); !os.IsNotExist(err) {
			return ErrAttachmentConsentChanged
		}
	}
	return g.spend(0)
}

func ValidateReviewedInitialize(ctx context.Context, p *ReviewedInitializePlan) error {
	if p == nil || p.owner != p || p.e == nil {
		return ErrAttachmentBlocked
	}
	p.mu.Lock()
	consumed := p.consumed
	p.mu.Unlock()
	if consumed {
		return ErrAttachmentBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return attachmentError(p.e.check(&guardBudget{ctx: ctx}, p.e.nodes, true))
}
