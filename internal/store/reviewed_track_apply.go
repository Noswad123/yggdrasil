package store

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"time"
)

type reviewedTrackExecution struct {
	e           *reviewedTrackEvidence
	nodes       map[string]reviewedAttachNode
	versions    map[string]trackSourceVersion
	consent     AttachmentConsent
	exclude     attachmentExclude
	configBytes []byte
	progress    *historyProgress
	ownership   *trackOwnershipProof
	// Private, per-attempt seams. No existing Track/Attach hooks are reused.
	before, after  func(string)
	beforeRelease  func(string)
	renameOriginal func(string, string) error
	meter          reviewedTrackMeter
	beforeLease    func(string)
}

func newReviewedTrackExecution(e *reviewedTrackEvidence) *reviewedTrackExecution {
	x := &reviewedTrackExecution{e: e, nodes: make(map[string]reviewedAttachNode), versions: make(map[string]trackSourceVersion), consent: e.consent, exclude: e.exclude, configBytes: e.oldConfig, progress: newHistoryProgress(), renameOriginal: reviewedTrackRenameOriginal}
	for path, node := range e.nodes {
		x.nodes[path] = node
	}
	x.versions[filepath.Join(e.worktree, filepath.FromSlash(e.summary.Path))] = e.source
	x.ownership = &trackOwnershipProof{nodes: make(map[string]reviewedAttachNode), versions: e.ownership.versions, oids: e.ownership.oids}
	for path, node := range e.ownership.nodes {
		x.ownership.nodes[path] = node
	}
	return x
}

// qualify is always outside the lease: manager, Git ownership, and proposal
// inputs cannot run while the legacy store lock is held.
func (x *reviewedTrackExecution) qualify(g *guardBudget, m *Manager) error {
	if m.worktree != x.e.worktree || m.common != x.e.common || m.guardAdmin != x.e.admin || m.guardSourceIdentity != x.e.sourceIdentity {
		return ErrAttachmentConsentChanged
	}
	if err := trackMappingRelations(m, x.e.config, x.e.summary.Path); err != nil {
		return err
	}
	err := x.meter.measure(g, "apply.ownership", func() error {
		return x.ownership.check(g)
	})
	if err != nil {
		return err
	}
	if err = m.nestedBoundary(x.e.summary.Path); err != nil {
		return err
	}
	if err = trackIgnoreEligible(g, m, x.e.summary.Path); err != nil {
		return err
	}
	p, err := attachmentExcludePath(m)
	if err != nil {
		return err
	}
	if p != x.exclude.path {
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

// check compares original authority plus exact recorded own progress. It never
// executes Git or reads mapped bodies (including unrelated live canonical files).
func (x *reviewedTrackExecution) check(g *guardBudget, m *Manager, unlocked bool) error {
	if err := x.meter.measure(g, "apply.ownership", func() error { return x.ownership.check(g) }); err != nil {
		return err
	}
	a, _, err := g.inspectScope(m, unlocked, false)
	if err != nil {
		return err
	}
	if a != x.consent {
		return ErrAttachmentConsentChanged
	}
	seal, err := g.sourceIdentity(m)
	if err != nil {
		return err
	}
	if seal != x.e.sourceIdentity {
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
	for path, want := range x.versions {
		st, err := g.lstat(path)
		if err != nil {
			return err
		}
		got, err := reviewedTrackVersion(st)
		if err != nil {
			return err
		}
		if got != want {
			return ErrAttachmentConsentChanged
		}
	}
	b, id, err := g.read(filepath.Join(m.root, "config.json"), guardConfigBytes, true)
	if err != nil {
		return err
	}
	if id != x.consent.ConfigIdentity || !bytes.Equal(b, x.configBytes) {
		return ErrAttachmentConsentChanged
	}
	if err = g.excludeUnchanged(x.exclude); err != nil {
		return err
	}
	return x.meter.measure(g, "apply.history", func() error {
		return recheckPrivateHistory(g, m, x.e.history, x.progress)
	})
}

// recordNew requires originally absent (or explicitly moved-away) authority.
// The expected inode comes from our open descriptor, not a fresh tree capture.
func (x *reviewedTrackExecution) recordNew(g *guardBudget, path string, st os.FileInfo, link string) error {
	want, ok := x.nodes[path]
	if !ok || want.identity != "" || st == nil {
		return ErrAttachmentConsentChanged
	}
	id, err := guardIdentity(st)
	if err != nil {
		return err
	}
	n := reviewedAttachNode{identity: id, mode: st.Mode(), link: link}
	got, err := reviewedNode(g, path)
	if err != nil {
		return err
	}
	if got != n {
		return ErrAttachmentConsentChanged
	}
	x.nodes[path] = n
	if path == filepath.Dir(x.exclude.path) {
		x.exclude.parentIdentity = id
		if prior, ok := x.ownership.nodes[path]; ok {
			if prior.identity != "" {
				return ErrAttachmentConsentChanged
			}
			x.ownership.nodes[path] = n
		}
	}
	return nil
}

// trackAcquire is the only source-body acquisition. Its caller has already
// consumed the plan and released its short staging lease. The same version is
// checked on both descriptor and pathname before and after the bounded read.
func trackAcquire(g *guardBudget, path string, want trackSourceVersion) (acquired []byte, resultErr error) {
	if err := g.checkPath(path, false, false); err != nil {
		return nil, err
	}
	st, err := g.lstat(path)
	if err != nil {
		return nil, err
	}
	v, err := reviewedTrackVersion(st)
	if err != nil {
		return nil, err
	}
	if v != want {
		return nil, ErrAttachmentConsentChanged
	}
	f, err := guardOpen(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	verify := func() error {
		if err := g.spend(1); err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil {
			return err
		}
		v, err := reviewedTrackVersion(st)
		if err != nil {
			return err
		}
		if v != want {
			return ErrAttachmentConsentChanged
		}
		st, err = g.lstat(path)
		if err != nil {
			return err
		}
		v, err = reviewedTrackVersion(st)
		if err != nil {
			return err
		}
		if v != want {
			return ErrAttachmentConsentChanged
		}
		return nil
	}
	if err = verify(); err != nil {
		return nil, err
	}
	// Context is checked between fixed-size reads; at most 8 MiB is acquired,
	// with one extra byte solely to detect an overlong source.
	var body bytes.Buffer
	// Preserve the acquisition count on cancellation/drift after a partial read;
	// callers must not use these bytes when resultErr is non-nil.
	defer func() { acquired = body.Bytes() }()
	buf := make([]byte, 32<<10)
	for {
		if err = g.spend(0); err != nil {
			return nil, err
		}
		remaining := privateHistoryMaxImportBytes + 1 - body.Len()
		if remaining < len(buf) {
			buf = buf[:remaining]
		}
		n, e := f.Read(buf)
		body.Write(buf[:n])
		if body.Len() > privateHistoryMaxImportBytes {
			return nil, ErrAttachmentLimit
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
	}
	if int64(body.Len()) != want.size {
		return nil, ErrAttachmentConsentChanged
	}
	if err = verify(); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

func ApplyReviewedTrack(ctx context.Context, p *ReviewedTrackPlan) (ReviewedTrackResult, error) {
	return applyReviewedTrack(ctx, p, nil)
}

// Tests install seams only in the new attempt, never in a shared session.
func applyReviewedTrack(ctx context.Context, p *ReviewedTrackPlan, seams func(*reviewedTrackExecution)) (result ReviewedTrackResult, resultErr error) {
	result = ReviewedTrackResult{Outcome: "failed", ReleaseHealthy: true, CleanupHealthy: true, Effects: TrackEffects{
		Staging: "not_attempted", Central: "not_attempted", Objects: "not_attempted", Checkpoint: "not_attempted", Exclude: "not_attempted", Backup: "not_attempted", SourceMoved: "not_attempted", SourceLink: "not_attempted", Config: "not_attempted",
	}}
	if p == nil || p.owner != p {
		return result, ErrAttachmentBlocked
	}
	p.mu.Lock()
	if p.consumed || p.e == nil {
		p.mu.Unlock()
		return result, ErrAttachmentBlocked
	}
	p.consumed = true
	e := p.e
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	// One monotonic 65,536 metadata-operation budget, allocated only now.
	g := &guardBudget{ctx: ctx, nodeLimit: 4 * guardNodes}
	x := newReviewedTrackExecution(e)
	if seams != nil {
		seams(x)
	}
	defer func() {
		if x.meter != nil {
			x.meter("apply.total", g.nodes, g.nodes)
		}
	}()
	result.OldCheckpoint, result.BackupRef = e.summary.PriorCheckpoint, e.summary.BackupRef
	var staged *stagedImport
	var lease *attachmentLock
	type tempFile struct {
		path string
		st   os.FileInfo
	}
	var temps []tempFile // at most exclude + config temporary files
	release := func() error {
		if lease == nil {
			return nil
		}
		l := lease
		lease = nil
		if x.beforeRelease != nil {
			x.beforeRelease(l.path)
		}
		if err := l.release(); err != nil {
			result.ReleaseHealthy = false
			return ErrAttachmentBlocked
		}
		return nil
	}
	defer func() {
		if err := release(); err != nil && resultErr == nil {
			resultErr = err
		}
		if staged != nil {
			if err := cleanupStagedImport(staged); err != nil {
				result.CleanupHealthy = false
				if resultErr == nil {
					resultErr = err
				}
			}
		}
		for _, tmp := range temps {
			if err := guardCleanupTemp(tmp.path, tmp.st); err != nil {
				result.CleanupHealthy = false
				if resultErr == nil {
					resultErr = err
				}
			}
		}
		confirmed, uncertain := false, false
		for _, state := range []string{result.Effects.Central, result.Effects.Objects, result.Effects.Checkpoint, result.Effects.Exclude, result.Effects.Backup, result.Effects.SourceMoved, result.Effects.SourceLink, result.Effects.Config} {
			confirmed = confirmed || state == "confirmed"
			uncertain = uncertain || state == "unconfirmed"
		}
		if !result.ReleaseHealthy || !result.CleanupHealthy || uncertain {
			result.Outcome = "unknown"
		} else if resultErr != nil {
			result.Outcome = "failed"
			if confirmed {
				result.Outcome = "partial"
			}
		}
		resultErr = attachmentError(resultErr)
	}()
	m, err := g.manager(e.target, e.dataRoot)
	if err != nil {
		return result, err
	}
	if err = x.qualify(g, m); err != nil {
		return result, err
	}
	if err = x.check(g, m, true); err != nil {
		return result, err
	}
	fence := func(effect string) error {
		before := g.nodes
		defer func() {
			if x.meter != nil {
				x.meter("apply.fence."+effect, g.nodes-before, g.nodes)
			}
		}()
		if err := release(); err != nil {
			return err
		}
		if x.before != nil {
			x.before(effect)
		}
		if err := g.spend(0); err != nil {
			return err
		}
		fresh, err := g.manager(e.target, e.dataRoot)
		if err != nil {
			return err
		}
		if err = x.qualify(g, fresh); err != nil {
			return err
		}
		if err = x.check(g, fresh, true); err != nil {
			return err
		}
		if x.beforeLease != nil {
			x.beforeLease(effect)
		}
		lease, err = g.acquire(fresh, x.consent)
		if err != nil {
			return err
		}
		if err = lease.check(); err != nil {
			return err
		}
		return x.check(g, fresh, false)
	}
	after := func(effect string) error {
		if x.after != nil {
			x.after(effect)
		}
		return g.spend(0)
	}
	if err = fence("staging"); err != nil {
		return result, err
	}
	result.Effects.Staging = "unconfirmed"
	staged, err = createStagedImport(g, m, lease, e.history)
	if err != nil {
		return result, err
	}
	if err = release(); err != nil {
		return result, err
	}
	if err = after("staging-created"); err != nil {
		return result, err
	}
	body, err := trackAcquire(g, m.source(e.summary.Path), e.source)
	result.BytesAcquired = int64(len(body))
	if err != nil {
		return result, err
	}
	if err = stageImportCheckpoint(g, m, e.history, staged, e.summary.Path, body); err != nil {
		return result, err
	}
	result.Effects.Staging = "confirmed"
	if err = after("staging"); err != nil {
		return result, err
	}
	// Parents are individually fenced and never silently adopted or rolled back.
	parents := func(path string, state *string) error {
		var missing []string
		for q := path; x.nodes[q].identity == ""; q = filepath.Dir(q) {
			if _, ok := x.nodes[q]; !ok {
				return ErrAttachmentConsentChanged
			}
			missing = append(missing, q)
		}
		for i := len(missing) - 1; i >= 0; i-- {
			if err := fence("parent"); err != nil {
				return err
			}
			*state = "unconfirmed"
			if err := os.Mkdir(missing[i], 0700); err != nil {
				return err
			}
			st, err := g.lstat(missing[i])
			if err != nil {
				return err
			}
			if !st.IsDir() || guardOwned(st, 0700, false) != nil {
				return ErrAttachmentBlocked
			}
			if err = x.recordNew(g, missing[i], st, ""); err != nil {
				return err
			}
			if err = guardSyncDir(filepath.Dir(missing[i])); err != nil {
				return err
			}
			if err = after("parent"); err != nil {
				return err
			}
		}
		return nil
	}
	central := m.central(e.summary.Path)
	if err = parents(filepath.Dir(central), &result.Effects.Central); err != nil {
		return result, err
	}
	if err = fence("central"); err != nil {
		return result, err
	}
	result.Effects.Central = "unconfirmed"
	f, err := os.OpenFile(central, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return result, err
	}
	err = func() error {
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if err = guardOwned(st, 0600, true); err != nil {
			return err
		}
		if err = x.recordNew(g, central, st, ""); err != nil {
			return err
		}
		n, err := f.Write(body)
		if err != nil {
			return err
		}
		if n != len(body) {
			return io.ErrShortWrite
		}
		if err = f.Sync(); err != nil {
			return err
		}
		after, err := f.Stat()
		if err != nil {
			return err
		}
		v, err := reviewedTrackVersion(after)
		if err != nil {
			return err
		}
		if v.identity != x.nodes[central].identity || v.size != int64(len(body)) || v.mode.Perm() != 0600 {
			return ErrAttachmentConsentChanged
		}
		x.versions[central] = v
		return nil
	}()
	if err != nil {
		return result, err
	}
	if err = guardSyncDir(filepath.Dir(central)); err != nil {
		return result, err
	}
	result.Effects.Central = "confirmed"
	if err = after("central"); err != nil {
		return result, err
	}
	if err = fence("objects"); err != nil {
		return result, err
	}
	result.Effects.Objects = "unconfirmed"
	if err = publishImportObjects(g, m, lease, e.history, staged, x.progress); err != nil {
		return result, err
	}
	result.Effects.Objects = "confirmed"
	if err = after("objects"); err != nil {
		return result, err
	}
	if err = fence("checkpoint"); err != nil {
		return result, err
	}
	result.Effects.Checkpoint = "unconfirmed"
	ce, err := publishImportRef(g, m, lease, e.history, staged, x.progress)
	// Unknown/partial publication must never be presented as complete.
	switch ce.State {
	case "not_attempted", "confirmed", "unconfirmed":
		result.Effects.Checkpoint = ce.State
	}
	result.NewCheckpoint = ce.NewOID
	if err != nil {
		return result, err
	}
	if ce.State != "confirmed" || ce.OldOID != e.history.OldOID() || ce.NewOID != staged.NewOID() {
		return result, ErrAttachmentBlocked
	}
	if err = after("checkpoint"); err != nil {
		return result, err
	}
	// Replacement temp writes and the final CAS each have their own fence.
	replace := func(path string, body []byte, state *string, effect string, check func() error, record func(os.FileInfo) error) error {
		if err := fence(effect + "-temp"); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(path), ".ygg-write-")
		if err != nil {
			return err
		}
		st, err := f.Stat()
		temps = append(temps, tempFile{f.Name(), st})
		if err != nil {
			f.Close()
			return err
		}
		n, err := f.Write(body)
		if err == nil && n != len(body) {
			err = io.ErrShortWrite
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if err = after(effect + "-temp"); err != nil {
			return err
		}
		if err = fence(effect); err != nil {
			return err
		}
		if err = check(); err != nil {
			return err
		}
		got, id, err := g.read(f.Name(), guardExcludeBytes, true)
		if err != nil {
			return err
		}
		wantID, err := guardIdentity(st)
		if err != nil {
			return err
		}
		if id != wantID || !bytes.Equal(got, body) {
			return ErrAttachmentConsentChanged
		}
		*state = "unconfirmed"
		if err = os.Rename(f.Name(), path); err != nil {
			return err
		}
		if err = record(st); err != nil {
			return err
		}
		if err = guardSyncDir(filepath.Dir(path)); err != nil {
			return err
		}
		*state = "confirmed"
		return after(effect)
	}
	if !bytes.Equal(x.exclude.old, x.exclude.next) {
		if err = parents(filepath.Dir(x.exclude.path), &result.Effects.Exclude); err != nil {
			return result, err
		}
		err = replace(x.exclude.path, x.exclude.next, &result.Effects.Exclude, "exclude", func() error { return g.excludeUnchanged(x.exclude) }, func(st os.FileInfo) error {
			id, err := guardIdentity(st)
			if err != nil {
				return err
			}
			x.nodes[x.exclude.path] = reviewedAttachNode{identity: id, mode: st.Mode()}
			x.exclude.identity, x.exclude.exists, x.exclude.old = id, true, x.exclude.next
			return nil
		})
		if err != nil {
			return result, err
		}
	} else {
		result.Effects.Exclude = "confirmed"
	}
	if err = release(); err != nil {
		return result, err
	}
	if _, err = m.sourceGit("-c", reviewedTrackExcludesConfig, "check-ignore", "-q", "--no-index", "--", e.summary.Path); err != nil {
		return result, err
	}
	backup := filepath.Join(m.root, e.summary.BackupRef)
	if err = parents(filepath.Dir(backup), &result.Effects.Backup); err != nil {
		return result, err
	}
	if err = fence("backup"); err != nil {
		return result, err
	}
	// Final no-Git source witness and device check occur under the short lease;
	// Git ownership was freshly qualified immediately before taking that lease.
	parent, err := g.lstat(filepath.Dir(backup))
	if err != nil {
		return result, err
	}
	dev, err := reviewedTrackDevice(parent)
	if err != nil {
		return result, err
	}
	if dev != e.source.device {
		return result, ErrAttachmentBlocked
	}
	source := m.source(e.summary.Path)
	if err = g.checkPath(source, false, false); err != nil {
		return result, err
	}
	last, err := g.lstat(source)
	if err != nil {
		return result, err
	}
	lastVersion, err := reviewedTrackVersion(last)
	if err != nil {
		return result, err
	}
	if lastVersion != e.source {
		return result, ErrAttachmentConsentChanged
	}
	result.Effects.Backup, result.Effects.SourceMoved = "unconfirmed", "unconfirmed"
	if err = x.renameOriginal(source, backup); err != nil {
		return result, err
	}
	if err = after("original-renamed"); err != nil {
		return result, err
	}
	// Only this exact inode may be accepted at the backup. Rename legitimately
	// changes ctime; all other approved metadata must still match, and a single
	// bounded readback verifies the approved acquired bytes (total <=16 MiB).
	st, err := g.lstat(backup)
	if err != nil {
		return result, err
	}
	v, err := reviewedTrackVersion(st)
	if err != nil {
		return result, err
	}
	beforeRename := v
	beforeRename.ctimeSec, beforeRename.ctimeNS = e.source.ctimeSec, e.source.ctimeNS
	if beforeRename != e.source {
		return result, ErrAttachmentConsentChanged
	}
	if _, err = g.lstat(source); !os.IsNotExist(err) {
		return result, ErrAttachmentConsentChanged
	}
	backupBody, err := trackAcquire(g, backup, v)
	if err != nil {
		return result, err
	}
	if !bytes.Equal(backupBody, body) {
		return result, ErrAttachmentConsentChanged
	}
	bf, err := guardOpen(backup)
	if err != nil {
		return result, err
	}
	err = func() error {
		defer bf.Close()
		st, err := bf.Stat()
		if err != nil {
			return err
		}
		got, err := reviewedTrackVersion(st)
		if err != nil {
			return err
		}
		if got != v {
			return ErrAttachmentConsentChanged
		}
		if err = bf.Chmod(0600); err != nil {
			return err
		}
		if err = bf.Sync(); err != nil {
			return err
		}
		st, err = bf.Stat()
		if err != nil {
			return err
		}
		privateVersion, err := reviewedTrackVersion(st)
		if err != nil {
			return err
		}
		check := privateVersion
		check.mode, check.ctimeSec, check.ctimeNS = v.mode, v.ctimeSec, v.ctimeNS
		if check != v {
			return ErrAttachmentConsentChanged
		}
		if err = x.recordNew(g, backup, st, ""); err != nil {
			return err
		}
		x.versions[backup] = privateVersion
		return nil
	}()
	if err != nil {
		return result, err
	}
	x.nodes[source] = reviewedAttachNode{}
	delete(x.versions, source)
	if err = guardSyncDir(filepath.Dir(backup)); err != nil {
		return result, err
	}
	if err = guardSyncDir(filepath.Dir(source)); err != nil {
		return result, err
	}
	result.Effects.Backup, result.Effects.SourceMoved = "confirmed", "confirmed"
	if err = after("backup"); err != nil {
		return result, err
	}
	if err = fence("link"); err != nil {
		return result, err
	}
	result.Effects.SourceLink = "unconfirmed"
	if err = os.Symlink(central, source); err != nil {
		return result, err
	}
	st, err = g.lstat(source)
	if err != nil {
		return result, err
	}
	if err = x.recordNew(g, source, st, central); err != nil {
		return result, err
	}
	if err = guardSyncDir(filepath.Dir(source)); err != nil {
		return result, err
	}
	result.Effects.SourceLink = "confirmed"
	if err = after("link"); err != nil {
		return result, err
	}
	err = replace(filepath.Join(m.root, "config.json"), e.nextConfig, &result.Effects.Config, "config", func() error {
		b, id, err := g.read(filepath.Join(m.root, "config.json"), guardConfigBytes, true)
		if err != nil {
			return err
		}
		if id != e.consent.ConfigIdentity || !bytes.Equal(b, e.oldConfig) {
			return ErrAttachmentConsentChanged
		}
		return nil
	}, func(st os.FileInfo) error {
		id, err := guardIdentity(st)
		if err != nil {
			return err
		}
		x.nodes[filepath.Join(m.root, "config.json")] = reviewedAttachNode{identity: id, mode: st.Mode()}
		x.configBytes = e.nextConfig
		x.consent.ConfigIdentity, x.consent.ConfigDigest = id, guardDigest(string(e.nextConfig))
		x.consent.MappingCount++
		return nil
	})
	if err != nil {
		return result, err
	}
	if err = fence("complete"); err != nil {
		return result, err
	}
	result.Outcome = "succeeded"
	return result, nil
}
