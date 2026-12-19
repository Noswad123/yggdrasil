package store

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// RemovalProtection is an advisory metadata snapshot, not a reservation. Callers
// must compare Digest again immediately before removal, then carry that check's
// CanonicalDigest into survivor validation after removal.
type RemovalProtection struct {
	digest          string
	canonicalDigest string
	links           map[string]bool
}

func (p RemovalProtection) Digest() string { return p.digest }

// CanonicalDigest carries the pre-removal canonical metadata baseline across
// selection of a different surviving source worktree.
func (p RemovalProtection) CanonicalDigest() string { return p.canonicalDigest }

// IsApprovedLink accepts only the exact repository-relative symlink spelling.
// In particular, directory records ending in a slash must be handled by callers.
func (p RemovalProtection) IsApprovedLink(relativePath string) bool {
	return p.links[relativePath]
}

// CheckProtectedRemoval never attaches, acquires a private lease, or writes.
// Both observations share the session's cancellation and cumulative budget.
func (s *AttachmentSession) CheckProtectedRemoval(target, dataRoot string, expected AttachmentConsent) (RemovalProtection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	first, err := s.removalSnapshot(target, dataRoot, expected, true)
	if err != nil {
		return RemovalProtection{}, attachmentError(err)
	}
	last, err := s.removalSnapshot(target, dataRoot, expected, true)
	if err == nil && first.digest != last.digest {
		err = ErrAttachmentConsentChanged
	}
	if err != nil {
		return RemovalProtection{}, attachmentError(err)
	}
	return last, nil
}

// CheckRemovalSurvivors checks the still-live source and canonical store after a
// target is gone. Detached source copies are irrelevant to canonical survival.
// expectedCanonicalDigest must come from the final pre-removal protection check.
func (s *AttachmentSession) CheckRemovalSurvivors(source, dataRoot string, expected AttachmentConsent, expectedCanonicalDigest string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(expectedCanonicalDigest) != 64 {
		return ErrAttachmentConsentChanged
	}
	if _, err := hex.DecodeString(expectedCanonicalDigest); err != nil {
		return ErrAttachmentConsentChanged
	}
	first, err := s.removalSnapshot(source, dataRoot, expected, false)
	if err != nil {
		return attachmentError(err)
	}
	last, err := s.removalSnapshot(source, dataRoot, expected, false)
	if err == nil && (first.digest != last.digest || last.canonicalDigest != expectedCanonicalDigest) {
		err = ErrAttachmentConsentChanged
	}
	return attachmentError(err)
}

func (s *AttachmentSession) removalSnapshot(source, dataRoot string, expected AttachmentConsent, target bool) (RemovalProtection, error) {
	var result RemovalProtection
	// Removal has no managed-hook authorization path, even on a reused session.
	if s.budget.allowManaged != nil {
		return result, ErrAttachmentBlocked
	}
	m, err := s.budget.manager(source, dataRoot)
	if err != nil {
		return result, err
	}
	selected, err := s.budget.canonical(source)
	if err != nil {
		return result, err
	}
	if selected != m.worktree {
		return result, ErrAttachmentConsentChanged
	}
	c, err := s.validate(m, expected)
	if err != nil {
		return result, err
	}
	consent, err := json.Marshal(expected)
	if err != nil {
		return result, err
	}
	parts := []string{"removal-v1", string(consent), m.worktree, m.guardSourceIdentity}
	canonicalParts := []string{"removal-canonical-v1", string(consent)}
	result.links = make(map[string]bool)
	// An absent consent cannot be adopted into an initialized store, and has no
	// configuration to pass to attachPlan (which would otherwise imply approval).
	if expected.Initialized {
		if target {
			if _, err = m.attachPlan(c); err != nil {
				return RemovalProtection{}, err
			}
		}
		canonicalRoots := make(map[string]bool, len(c.Paths))
		for _, p := range c.Paths {
			st, err := s.budget.lstat(m.central(p))
			if err != nil {
				return RemovalProtection{}, err
			}
			id, err := guardIdentity(st)
			if err != nil {
				return RemovalProtection{}, err
			}
			if canonicalRoots[id] {
				return RemovalProtection{}, ErrAttachmentBlocked
			}
			canonicalRoots[id] = true
			canonical, err := s.budget.removalNodeWitness(m.central(p))
			if err != nil {
				return RemovalProtection{}, err
			}
			canonicalParts = append(canonicalParts, p, c.kind(p), canonical)
			if !target {
				continue
			}
			parts = append(parts, p, c.kind(p))
			if err = s.budget.checkPath(m.source(p), true, true); err != nil {
				return RemovalProtection{}, err
			}
			st, err = s.budget.lstat(m.source(p))
			if os.IsNotExist(err) {
				parts = append(parts, "missing")
				continue
			}
			if err != nil {
				return RemovalProtection{}, err
			}
			if st.Mode()&os.ModeSymlink == 0 {
				return RemovalProtection{}, ErrAttachmentBlocked
			}
			id, err = removalStatWitness(st)
			if err != nil {
				return RemovalProtection{}, err
			}
			if err = s.budget.spend(1); err != nil {
				return RemovalProtection{}, err
			}
			link, err := os.Readlink(m.source(p))
			if err != nil {
				return RemovalProtection{}, err
			}
			if len(link) > guardPathBytes {
				return RemovalProtection{}, ErrAttachmentLimit
			}
			if link != m.central(p) {
				return RemovalProtection{}, ErrAttachmentBlocked
			}
			parts = append(parts, "linked", id, link)
			result.links[p] = true
		}
	}
	// Recheck controls and the physical selected tree after the mapping probes.
	actual, _, err := s.budget.inspectScope(m, true, false)
	if err != nil {
		return RemovalProtection{}, err
	}
	if actual != expected {
		return RemovalProtection{}, ErrAttachmentConsentChanged
	}
	seal, err := s.budget.sourceIdentity(m)
	if err != nil {
		return RemovalProtection{}, err
	}
	if seal != m.guardSourceIdentity {
		return RemovalProtection{}, ErrAttachmentConsentChanged
	}
	if err = s.budget.spend(0); err != nil {
		return RemovalProtection{}, err
	}
	result.canonicalDigest = guardDigest(canonicalParts...)
	result.digest = guardDigest(append(parts, result.canonicalDigest)...)
	return result, nil
}

func removalStatWitness(st os.FileInfo) (string, error) {
	id, err := guardIdentity(st)
	if err != nil {
		return "", err
	}
	return guardDigest(id, strconv.FormatUint(uint64(st.Mode()), 10), strconv.FormatInt(st.Size(), 10), st.ModTime().UTC().Format("2006-01-02T15:04:05.000000000Z")), nil
}

// Witnesses contain metadata only, including directory descendants. Sorting is
// necessary because filesystem directory enumeration order is not a seal.
func (g *guardBudget) removalNodeWitness(path string) (string, error) {
	if err := g.checkPath(path, false, false); err != nil {
		return "", err
	}
	st, err := g.lstat(path)
	if err != nil {
		return "", err
	}
	if !st.IsDir() && !st.Mode().IsRegular() {
		return "", ErrAttachmentBlocked
	}
	id, err := removalStatWitness(st)
	if err != nil || !st.IsDir() {
		return id, err
	}
	entries, err := g.entries(path)
	if err != nil {
		return "", err
	}
	var sortErr error
	sort.Slice(entries, func(i, j int) bool {
		if sortErr == nil {
			sortErr = g.spend(1)
		}
		return entries[i].Name() < entries[j].Name()
	})
	if sortErr != nil {
		return "", sortErr
	}
	parts := []string{id}
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		witness, err := g.removalNodeWitness(child)
		if err != nil {
			return "", err
		}
		parts = append(parts, entry.Name(), witness)
	}
	return guardDigest(parts...), nil
}
