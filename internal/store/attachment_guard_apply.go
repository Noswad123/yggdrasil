package store

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

type attachmentLock struct {
	path, identity string
	token          []byte
}

func guardSyncDir(p string) error {
	f, err := guardOpen(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (g *guardBudget) acquire(m *Manager, expected AttachmentConsent) (*attachmentLock, error) {
	id, err := g.identity(m.root, true)
	if err != nil {
		return nil, err
	}
	if id != expected.StoreIdentity {
		return nil, ErrAttachmentConsentChanged
	}
	if err = g.spend(0); err != nil {
		return nil, err
	}
	l := &attachmentLock{path: filepath.Join(m.root, "lock"), token: make([]byte, 32)}
	if _, err = rand.Read(l.token); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		return nil, ErrAttachmentBusy
	}
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil {
		l.identity, err = guardIdentity(st)
	}
	if err == nil {
		err = guardOwned(st, 0600, true)
	}
	if err == nil {
		_, err = f.Write(l.token)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	// Return ownership even on an initialization failure. Cleanup must decide
	// whether the exact bytes and identity still belong to this attempt.
	return l, err
}

func (l *attachmentLock) check() error {
	if err := checkPath(l.path, false, false); err != nil {
		return err
	}
	f, err := guardOpen(l.path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return ErrAttachmentBlocked
	}
	if err = guardOwned(st, 0600, true); err != nil {
		return err
	}
	id, err := guardIdentity(st)
	if err != nil || id != l.identity {
		return ErrAttachmentBlocked
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(len(l.token))+1))
	if err != nil || !bytes.Equal(b, l.token) {
		return ErrAttachmentBlocked
	}
	path, err := os.Lstat(l.path)
	if err != nil || !os.SameFile(st, path) {
		return ErrAttachmentBlocked
	}
	return nil
}

// Cleanup deliberately ignores cancellation/exhaustion: it is fixed-size work
// on our one lock. Never use the legacy unlock closure, which unlinks blindly.
func (l *attachmentLock) release() error {
	if err := l.check(); err != nil {
		return err
	}
	if err := os.Remove(l.path); err != nil {
		return err
	}
	return guardSyncDir(filepath.Dir(l.path))
}

func (s *AttachmentSession) Attach(target, dataRoot string, expected AttachmentConsent) (result AttachmentResult, resultErr error) {
	return s.attach(target, dataRoot, expected, nil)
}

func (s *AttachmentSession) attach(target, dataRoot string, expected AttachmentConsent, reviewed *reviewedAttachExecution) (result AttachmentResult, resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result.Outcome, result.ReleaseHealthy = "failed", true
	defer func() {
		resultErr = attachmentError(resultErr)
		if resultErr != nil && result.Changed {
			result.Outcome = "unknown"
		}
	}()
	m, err := s.budget.manager(target, dataRoot)
	if err != nil {
		return result, err
	}
	c, err := s.validate(m, expected)
	if err != nil {
		return result, err
	}
	if !expected.Initialized {
		return result, ErrAttachmentBlocked
	}
	if reviewed != nil {
		if err = reviewed.check(&s.budget, m); err != nil {
			return result, err
		}
	}
	var l *attachmentLock
	release := func() error {
		if l == nil {
			return nil
		}
		owned := l
		l = nil
		if s.beforeRelease != nil {
			s.beforeRelease(owned.path)
		}
		if e := owned.release(); e != nil {
			result.ReleaseHealthy, result.Outcome = false, "unknown"
			return ErrAttachmentBlocked
		}
		return nil
	}
	defer func() {
		if e := release(); e != nil && resultErr == nil {
			resultErr = e
		}
	}()
	plan, err := m.attachPlan(c)
	if err != nil {
		return result, err
	}
	var exclude attachmentExclude
	if reviewed != nil {
		// Consent and exact old bytes were checked above. Requalify only the
		// Git-dependent inputs; do not reconstruct the frozen proposal.
		if err = reviewed.qualifyExclude(m); err != nil {
			return result, err
		}
		exclude = reviewed.e.exclude
		plan = nil
		for _, p := range reviewed.e.summary.Paths {
			plan = append(plan, FileStatus{Path: p.Path, State: p.State})
		}
	} else {
		exclude, err = s.budget.excludePlan(m, c.Paths)
		if err != nil {
			return result, err
		}
	}
	// Every effect, including the first parent or exclude, passes this fence.
	// Git is refreshed outside the private lock. Each short lease uses the same
	// legacy lock path and rechecks exact consent and physical source metadata
	// without a subprocess. No lease is held across Git, including read probes.
	fence := func(effect string) error {
		if e := release(); e != nil {
			return e
		}
		if s.beforeMutation != nil {
			s.beforeMutation(effect)
		}
		if e := s.budget.spend(0); e != nil {
			return e
		}
		fresh, e := s.budget.manager(target, dataRoot)
		if e != nil {
			return e
		}
		if fresh.worktree != m.worktree || fresh.common != m.common || fresh.guardAdmin != m.guardAdmin || fresh.guardSourceIdentity != m.guardSourceIdentity {
			return ErrAttachmentConsentChanged
		}
		if reviewed != nil {
			if e = reviewed.validateFence(&s.budget, fresh); e != nil {
				return e
			}
		} else {
			if _, e = s.validate(fresh, expected); e != nil {
				return e
			}
		}
		// Recheck target ownership and conflicts after the fence hook and after
		// rediscovery, not just against the original all-roots plan.
		if _, e = fresh.attachPlan(c); e != nil {
			return e
		}
		if reviewed != nil {
			if e = reviewed.qualifyExclude(fresh); e != nil {
				return e
			}
			if e = reviewed.check(&s.budget, fresh); e != nil {
				return e
			}
		}
		l, e = s.budget.acquire(fresh, expected)
		if e != nil {
			return e
		}
		actual, lockedConfig, e := s.budget.inspectScope(fresh, false, false)
		if e != nil {
			return e
		}
		if actual != expected {
			return ErrAttachmentConsentChanged
		}
		seal, e := s.budget.sourceIdentity(fresh)
		if e != nil {
			return e
		}
		if seal != m.guardSourceIdentity {
			return ErrAttachmentConsentChanged
		}
		if e = l.check(); e != nil {
			return e
		}
		b, id, e := s.budget.read(filepath.Join(fresh.root, "config.json"), guardConfigBytes, true)
		if e != nil {
			return e
		}
		if id != expected.ConfigIdentity || guardDigest(string(b)) != expected.ConfigDigest {
			return ErrAttachmentConsentChanged
		}
		if reviewed != nil {
			if e = reviewed.check(&s.budget, fresh); e != nil {
				return e
			}
		}
		c = lockedConfig
		return s.budget.spend(0)
	}
	after := func(effect string) error {
		if s.afterMutation != nil {
			s.afterMutation(effect)
		}
		return s.budget.spend(0)
	}
	createdParent := func(path string) error {
		if reviewed != nil {
			return reviewed.created(&s.budget, path, "", true)
		}
		return nil
	}
	if !bytes.Equal(exclude.old, exclude.next) {
		if err = s.makeParents(filepath.Dir(exclude.path), fence, after, &result, createdParent); err != nil {
			return result, err
		}
		if exclude.parentIdentity == "" {
			exclude.parentIdentity, err = s.budget.identity(filepath.Dir(exclude.path), false)
			if err != nil {
				return result, err
			}
		}
		if err = fence("exclude"); err != nil {
			return result, err
		}
		if err = s.budget.excludeUnchanged(exclude); err != nil {
			return result, err
		}
		// A temporary file is also an effect, even if a later CAS refuses rename.
		f, e := os.CreateTemp(filepath.Dir(exclude.path), ".ygg-write-")
		if e != nil {
			return result, e
		}
		result.Changed = true
		tmp := f.Name()
		tempInfo, tempStatErr := f.Stat()
		defer func() {
			if e := guardCleanupTemp(tmp, tempInfo); e != nil {
				result.Outcome = "unknown"
				if resultErr == nil {
					resultErr = e
				}
			}
		}()
		if tempStatErr != nil {
			_ = f.Close()
			return result, tempStatErr
		}
		e = s.budget.spend(0)
		if e == nil {
			_, e = f.Write(exclude.next)
		}
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e == nil {
			e = closeErr
		}
		if e != nil {
			return result, e
		}
		if err = fence("exclude-replace"); err != nil {
			return result, err
		}
		if err = s.budget.excludeUnchanged(exclude); err != nil {
			return result, err
		}
		staged, stagedID, e := s.budget.read(tmp, guardExcludeBytes, true)
		originalID, identityErr := guardIdentity(tempInfo)
		if e != nil || identityErr != nil || stagedID != originalID || !bytes.Equal(staged, exclude.next) {
			return result, ErrAttachmentConsentChanged
		}
		if err = s.budget.spend(0); err != nil {
			return result, err
		}
		if err = os.Rename(tmp, exclude.path); err != nil {
			return result, err
		}
		if reviewed != nil {
			if err = reviewed.replacedExclude(tempInfo); err != nil {
				return result, err
			}
		}
		if err = guardSyncDir(filepath.Dir(exclude.path)); err != nil {
			return result, err
		}
		if err = after("exclude"); err != nil {
			return result, err
		}
	}
	if err = release(); err != nil {
		return result, err
	}
	for _, p := range c.Paths {
		if _, err = m.sourceGit("check-ignore", "-q", "--no-index", "--", p); err != nil {
			return result, err
		}
	}
	if err = fence("verified-exclude"); err != nil {
		return result, err
	}
	allLinked := true
	for _, entry := range plan {
		if entry.State != "linked" {
			allLinked = false
		}
	}
	for _, p := range c.Paths {
		if m.linked(p) {
			continue
		}
		if err = s.makeParents(filepath.Dir(m.source(p)), fence, after, &result, createdParent); err != nil {
			return result, err
		}
		if err = fence("link"); err != nil {
			return result, err
		}
		if err = s.budget.checkPath(m.source(p), true, true); err != nil {
			return result, err
		}
		if err = m.validatedNode(m.central(p), c.kind(p)); err != nil {
			return result, err
		}
		if err = s.budget.spend(0); err != nil {
			return result, err
		}
		if err = os.Symlink(m.central(p), m.source(p)); err != nil {
			return result, err
		}
		result.Changed = true
		result.LinksCreated++
		if reviewed != nil {
			if err = reviewed.created(&s.budget, m.source(p), m.central(p), false); err != nil {
				return result, err
			}
		}
		if err = guardSyncDir(filepath.Dir(m.source(p))); err != nil {
			return result, err
		}
		if err = after("link"); err != nil {
			return result, err
		}
	}
	if err = fence("complete"); err != nil {
		return result, err
	}
	result.Outcome = "succeeded"
	if allLinked && !result.Changed {
		result.AlreadyAttached, result.Outcome = true, "already_attached"
	}
	return result, nil
}

// Fixed-size cleanup does not spend an exhausted operation budget. It may remove
// only the exact temporary object created here, never a replacement at its name.
func guardCleanupTemp(path string, expected os.FileInfo) error {
	if err := checkPath(path, true, false); err != nil {
		return ErrAttachmentBlocked
	}
	actual, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || expected == nil || !os.SameFile(expected, actual) || !actual.Mode().IsRegular() || guardOwned(actual, 0600, true) != nil {
		return ErrAttachmentBlocked
	}
	if err := os.Remove(path); err != nil {
		return ErrAttachmentBlocked
	}
	return guardSyncDir(filepath.Dir(path))
}

func (s *AttachmentSession) makeParents(p string, fence, after func(string) error, result *AttachmentResult, created ...func(string) error) error {
	if err := s.budget.checkPath(p, true, false); err != nil {
		return err
	}
	var missing []string
	for q := p; ; q = filepath.Dir(q) {
		st, err := s.budget.lstat(q)
		if err == nil {
			if !st.IsDir() {
				return ErrAttachmentBlocked
			}
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		missing = append(missing, q)
		if filepath.Dir(q) == q {
			return ErrAttachmentBlocked
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := fence("parent"); err != nil {
			return err
		}
		if err := s.budget.checkPath(missing[i], true, false); err != nil {
			return err
		}
		if err := os.Mkdir(missing[i], 0700); err != nil {
			return err
		}
		result.Changed = true
		for _, record := range created {
			if err := record(missing[i]); err != nil {
				return err
			}
		}
		if err := guardSyncDir(missing[i]); err != nil {
			return err
		}
		if err := guardSyncDir(filepath.Dir(missing[i])); err != nil {
			return err
		}
		if err := after("parent"); err != nil {
			return err
		}
	}
	return nil
}

type attachmentExclude struct {
	path, identity, parentIdentity string
	old, next                      []byte
	exists                         bool
	precompose                     bool
}

// attachmentExcludePath qualifies Git's actual location without constructing a
// proposal. Callers must run this outside any private-store lease.
func attachmentExcludePath(m *Manager) (string, error) {
	b, err := m.sourceGit("rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(string(b), "\n")
	if path != filepath.Join(m.common, "info", "exclude") && path != filepath.Join(m.guardAdmin, "info", "exclude") {
		return "", ErrAttachmentBlocked
	}
	return path, nil
}

func (g *guardBudget) excludePlan(m *Manager, paths []string) (attachmentExclude, error) {
	var plan attachmentExclude
	var err error
	plan.path, err = attachmentExcludePath(m)
	if err != nil {
		return plan, err
	}
	if err = g.checkPath(plan.path, true, false); err != nil {
		return plan, err
	}
	if _, err = g.lstat(plan.path); err == nil {
		plan.old, plan.identity, err = g.read(plan.path, guardExcludeBytes, false)
		if err != nil {
			return plan, err
		}
		plan.exists = true
	} else if !os.IsNotExist(err) {
		return plan, err
	}
	if _, err = g.lstat(filepath.Dir(plan.path)); err == nil {
		plan.parentIdentity, err = g.identity(filepath.Dir(plan.path), false)
		if err != nil {
			return plan, err
		}
	} else if !os.IsNotExist(err) {
		return plan, err
	}
	precompose, err := m.sourcePrecomposes()
	if err != nil {
		return plan, err
	}
	plan.precompose = precompose
	plan.next = append([]byte(nil), plan.old...)
	for _, p := range paths {
		if err = g.spend(1); err != nil {
			return plan, err
		}
		if precompose {
			p = norm.NFC.String(p)
		}
		var line strings.Builder
		line.WriteByte('/')
		for _, r := range p {
			if strings.ContainsRune("\\*?[]!# ", r) {
				line.WriteByte('\\')
			}
			line.WriteRune(r)
		}
		found := false
		// At most 1 MiB is scanned, with a context check per line.
		for rest := plan.next; len(rest) > 0; {
			if err = g.spend(1); err != nil {
				return plan, err
			}
			l, tail, ok := bytes.Cut(rest, []byte{'\n'})
			if string(l) == line.String() {
				found = true
				break
			}
			if !ok {
				break
			}
			rest = tail
		}
		if !found {
			if len(plan.next)+line.Len()+2 > guardExcludeBytes {
				return plan, ErrAttachmentLimit
			}
			if len(plan.next) > 0 && plan.next[len(plan.next)-1] != '\n' {
				plan.next = append(plan.next, '\n')
			}
			plan.next = append(plan.next, line.String()...)
			plan.next = append(plan.next, '\n')
		}
	}
	return plan, nil
}

func (g *guardBudget) excludeUnchanged(p attachmentExclude) error {
	if err := g.checkPath(p.path, true, false); err != nil {
		return err
	}
	if p.parentIdentity != "" {
		id, err := g.identity(filepath.Dir(p.path), false)
		if err != nil {
			return err
		}
		if id != p.parentIdentity {
			return ErrAttachmentConsentChanged
		}
	}
	if !p.exists {
		if _, err := g.lstat(p.path); os.IsNotExist(err) {
			return nil
		}
		return ErrAttachmentConsentChanged
	}
	b, id, err := g.read(p.path, guardExcludeBytes, false)
	if err != nil {
		return err
	}
	if id != p.identity || !bytes.Equal(b, p.old) {
		return ErrAttachmentConsentChanged
	}
	return nil
}
