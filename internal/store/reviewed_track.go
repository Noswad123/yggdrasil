package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"time"
	"unicode/utf8"
)

// ReviewedTrackSummary discloses effects, not source contents. Source approval
// uses cooperative inode/mode/link-count/size/mtime/ctime witnesses; it does not
// promise that preview observed any particular bytes. Executables are refused.
// BackupRef is relative to the store root; CentralParents are relative to
// private/files. The retained original is made private (0600) after its rename.
type ReviewedTrackSummary struct {
	Path            string
	SizeBytes       int64
	BackupRef       string
	CentralParents  []string
	ExcludeChanged  bool
	ExcludeScope    string
	ExcludeParent   bool
	PriorCheckpoint string
}

type TrackEffects struct {
	Staging, Central, Objects, Checkpoint, Exclude, Backup, SourceMoved, SourceLink, Config string
}

type ReviewedTrackResult struct {
	Outcome                        string
	Effects                        TrackEffects
	OldCheckpoint, NewCheckpoint   string
	BytesAcquired                  int64
	BackupRef                      string
	ReleaseHealthy, CleanupHealthy bool
}

// Plans retain original authority, not a session/context. A copied plan cannot
// validate or execute; consumption precedes allocation of the execution budget.
type ReviewedTrackPlan struct {
	mu       sync.Mutex
	owner    *ReviewedTrackPlan
	consumed bool
	e        *reviewedTrackEvidence
}

type trackSourceVersion struct {
	identity                       string
	mode                           os.FileMode
	size, mtime, ctimeSec, ctimeNS int64
	device                         uint64
}

type reviewedTrackEvidence struct {
	target, dataRoot, worktree, common, admin, sourceIdentity string
	summary                                                   ReviewedTrackSummary
	consent                                                   AttachmentConsent
	config                                                    configuration
	oldConfig, nextConfig                                     []byte
	exclude                                                   attachmentExclude
	nodes                                                     map[string]reviewedAttachNode
	source                                                    trackSourceVersion
	history                                                   *privateHistoryCap
	ownership                                                 *trackOwnershipProof
}

// Private, per-call accounting seam. Observers receive counters only and never
// replace, reset, or extend a budget. Nested labels are not additive totals.
type reviewedTrackMeter func(phase string, used, total int)

func (meter reviewedTrackMeter) measure(g *guardBudget, phase string, work func() error) error {
	before := g.nodes
	err := work()
	if meter != nil {
		meter(phase, g.nodes-before, g.nodes)
	}
	return err
}

func (p *ReviewedTrackPlan) Summary() ReviewedTrackSummary {
	if p == nil || p.owner != p || p.e == nil {
		return ReviewedTrackSummary{}
	}
	s := p.e.summary
	s.CentralParents = append([]string(nil), s.CentralParents...)
	return s
}

func trackMappingRelations(m *Manager, c configuration, candidate string) error {
	if len(c.Paths) >= 128 {
		return ErrAttachmentLimit
	}
	// Shallow qualification permits unrelated live body changes, not redirected
	// canonical roots. Inspect only roots/ancestors, never those bodies or trees.
	for _, p := range c.Paths {
		if err := m.guard.checkPath(m.central(p), false, false); err != nil {
			return err
		}
		st, err := m.guard.lstat(m.central(p))
		if err != nil {
			return err
		}
		if c.kind(p) == "file" && !st.Mode().IsRegular() || c.kind(p) == "directory" && !st.IsDir() {
			return ErrAttachmentBlocked
		}
	}
	all := append(append([]string(nil), c.Paths...), candidate)
	for i, p := range all {
		for _, q := range all[:i] {
			for _, base := range []string{m.worktree, filepath.Join(m.private(), "files")} {
				related, err := m.relatedPaths(base, p, q)
				if err != nil {
					return err
				}
				if related {
					return ErrAttachmentBlocked
				}
			}
		}
	}
	return nil
}

func captureReviewedTrack(g *guardBudget, target, dataRoot, path, backup string, meter reviewedTrackMeter, originalHistory *privateHistoryCap) (*reviewedTrackEvidence, error) {
	if !utf8.ValidString(path) || len(path) > guardPathBytes || validPath(path) != nil {
		return nil, ErrAttachmentBlocked
	}
	m, err := g.manager(target, dataRoot)
	if err != nil {
		return nil, err
	}
	selected, err := g.canonical(target)
	if err != nil {
		return nil, err
	}
	if selected != m.worktree {
		return nil, ErrAttachmentBlocked
	}
	a, c, err := g.inspectScope(m, true, false)
	if err != nil {
		return nil, err
	}
	if !a.Initialized || c.Version != 2 {
		return nil, ErrAttachmentBlocked
	}
	if err = trackMappingRelations(m, c, path); err != nil {
		return nil, err
	}
	if err = g.checkPath(m.source(path), false, false); err != nil {
		return nil, err
	}
	var ownership *trackOwnershipProof
	err = meter.measure(g, "preview.ownership", func() error {
		var err error
		ownership, err = captureTrackOwnership(g, m, path, meter, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err = trackIgnoreEligible(g, m, path); err != nil {
		return nil, err
	}
	if err = ownership.check(g); err != nil {
		return nil, err
	}
	st, err := g.lstat(m.source(path))
	if err != nil {
		return nil, err
	}
	v, err := reviewedTrackVersion(st)
	if err != nil {
		return nil, err
	}
	if v.size < 0 || v.size > privateHistoryMaxImportBytes {
		return nil, ErrAttachmentLimit
	}
	e := &reviewedTrackEvidence{target: target, dataRoot: dataRoot, worktree: m.worktree, common: m.common, admin: m.guardAdmin, sourceIdentity: m.guardSourceIdentity, consent: a, config: c, source: v, nodes: make(map[string]reviewedAttachNode)}
	e.ownership = ownership
	e.summary = ReviewedTrackSummary{Path: path, SizeBytes: v.size, BackupRef: backup}
	e.oldConfig, _, err = g.read(filepath.Join(m.root, "config.json"), guardConfigBytes, true)
	if err != nil {
		return nil, err
	}
	if guardDigest(string(e.oldConfig)) != a.ConfigDigest {
		return nil, ErrAttachmentConsentChanged
	}
	wire := struct {
		Version   int       `json:"version"`
		CommonDir string    `json:"source_common_dir"`
		Mappings  []mapping `json:"mappings"`
	}{2, c.CommonDir, append(append([]mapping(nil), c.Mappings...), mapping{Path: path, Kind: "file"})}
	e.nextConfig, err = json.MarshalIndent(wire, "", "  ")
	if err != nil {
		return nil, err
	}
	e.nextConfig = append(e.nextConfig, '\n')
	if len(e.nextConfig) > guardConfigBytes {
		return nil, ErrAttachmentLimit
	}
	// A reviewed one-file import may propose only its candidate's rule. Repairing
	// unrelated mappings would exceed the scope disclosed by this summary.
	e.exclude, err = g.excludePlan(m, []string{path})
	if err != nil {
		return nil, err
	}
	e.summary.ExcludeChanged = !bytes.Equal(e.exclude.old, e.exclude.next)
	e.summary.ExcludeScope = "common"
	if filepath.Dir(filepath.Dir(e.exclude.path)) != m.common {
		e.summary.ExcludeScope = "checkout"
	}
	e.summary.ExcludeParent = e.summary.ExcludeChanged && e.exclude.parentIdentity == ""
	add := func(p string) error {
		if err := g.checkPath(p, true, false); err != nil {
			return err
		}
		for q := p; ; q = filepath.Dir(q) {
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
	for _, p := range []string{m.source(path), m.central(path), filepath.Join(m.root, backup), e.exclude.path, filepath.Join(m.root, "config.json")} {
		if err = add(p); err != nil {
			return nil, err
		}
	}
	// Keep the original absence of nested repository markers in the no-Git
	// locked fences too, not only in the outside-lease ownership qualification.
	for q := filepath.Dir(m.source(path)); q != m.worktree; q = filepath.Dir(q) {
		marker := filepath.Join(q, ".git")
		if err = add(marker); err != nil {
			return nil, err
		}
		if e.nodes[marker].identity != "" {
			return nil, ErrAttachmentBlocked
		}
	}
	if e.nodes[m.central(path)].identity != "" || e.nodes[filepath.Join(m.root, backup)].identity != "" || e.nodes[filepath.Dir(filepath.Join(m.root, backup))].identity != "" {
		return nil, ErrAttachmentBlocked
	}
	for q := filepath.Dir(m.central(path)); q != filepath.Join(m.private(), "files"); q = filepath.Dir(q) {
		if e.nodes[q].identity == "" {
			r, _ := filepath.Rel(filepath.Join(m.private(), "files"), q)
			e.summary.CentralParents = append(e.summary.CentralParents, filepath.ToSlash(r))
		}
	}
	sort.Strings(e.summary.CentralParents)
	// Existing private file/backup directories must already satisfy privacy.
	for _, leaf := range []string{m.central(path), filepath.Join(m.root, backup)} {
		for q := filepath.Dir(leaf); within(q, m.root); q = filepath.Dir(q) {
			if e.nodes[q].identity != "" {
				st, err := g.lstat(q)
				if err != nil {
					return nil, err
				}
				if err = guardOwned(st, 0700, false); err != nil {
					return nil, err
				}
				dev, err := reviewedTrackDevice(st)
				if err != nil {
					return nil, err
				}
				if leaf == filepath.Join(m.root, backup) && dev != v.device {
					return nil, ErrAttachmentBlocked
				}
			}
			if q == m.root {
				break
			}
		}
	}
	err = meter.measure(g, "preview.history", func() error {
		if originalHistory != nil {
			e.history = originalHistory
			return recheckPrivateHistory(g, m, originalHistory, nil)
		}
		var err error
		e.history, err = qualifyPrivateHistory(g, m, c)
		return err
	})
	if err != nil {
		return nil, err
	}
	e.summary.PriorCheckpoint = e.history.OldOID()
	return e, nil
}

func PrepareReviewedTrack(ctx context.Context, target, dataRoot, path string) (*ReviewedTrackPlan, error) {
	return prepareReviewedTrack(ctx, target, dataRoot, path, nil)
}

func prepareReviewedTrack(ctx context.Context, target, dataRoot, path string, meter reviewedTrackMeter) (*ReviewedTrackPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	g := &guardBudget{ctx: ctx}
	defer func() {
		if meter != nil {
			meter("preview.total", g.nodes, g.nodes)
		}
	}()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, ErrAttachmentBlocked
	}
	backup := "imports/track-" + hex.EncodeToString(nonce[:]) + "/original"
	e, err := captureReviewedTrack(g, target, dataRoot, path, backup, meter, nil)
	if err == nil {
		var again *reviewedTrackEvidence
		again, err = captureReviewedTrack(g, target, dataRoot, path, backup, meter, e.history)
		if err == nil {
			// The second capture rechecks the ORIGINAL history cap without Git or
			// renewed authority; all other independently captured evidence compares.
			left, right := *e, *again
			left.history, right.history = nil, nil
			if !reflect.DeepEqual(left, right) {
				err = ErrAttachmentConsentChanged
			}
		}
	}
	if err != nil {
		return nil, attachmentError(err)
	}
	p := &ReviewedTrackPlan{e: e}
	p.owner = p
	return p, nil
}

// Validation is read-only/content-free and never renews original authority.
func ValidateReviewedTrack(ctx context.Context, p *ReviewedTrackPlan) error {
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
	g := &guardBudget{ctx: ctx}
	x := newReviewedTrackExecution(p.e)
	m, err := g.manager(p.e.target, p.e.dataRoot)
	if err == nil {
		err = x.qualify(g, m)
	}
	if err == nil {
		err = x.check(g, m, true)
	}
	return attachmentError(err)
}
