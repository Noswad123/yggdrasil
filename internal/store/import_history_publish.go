package store

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
)

func historyPublicationCheck(g *guardBudget, m *Manager, lease *attachmentLock, cap *privateHistoryCap, s *stagedImport, own *historyProgress) error {
	if own == nil || cap == nil || s == nil || s.cap != cap || filepath.Dir(s.root) != m.root || !s.ready || !historyOID(s.new) {
		return ErrAttachmentBlocked
	}
	if err := historyStageIdentity(s); err != nil {
		return err
	}
	if err := historyLease(g, m, lease); err != nil {
		return err
	}
	if err := recheckPrivateHistory(g, m, cap, own); err != nil {
		return err
	}
	own.cap = cap
	return nil
}

func publishImportObjects(g *guardBudget, m *Manager, lease *attachmentLock, cap *privateHistoryCap, s *stagedImport, own *historyProgress) error {
	if err := historyPublicationCheck(g, m, lease, cap, s, own); err != nil {
		return err
	}
	paths := make([]string, 0, len(s.objects))
	for p := range s.objects {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		if err := historyPublicationCheck(g, m, lease, cap, s, own); err != nil {
			return err
		}
		src, dst := filepath.Join(s.repo, filepath.FromSlash(rel)), filepath.Join(cap.git, filepath.FromSlash(rel))
		if err := g.checkPath(src, false, false); err != nil {
			return err
		}
		st, err := g.lstat(src)
		if err != nil {
			return err
		}
		_, alreadyPublished := own.objects[rel]
		if !historySame(s.objects[rel], historyEvidence{info: st}, alreadyPublished) || guardOwned(st, 0600, false) != nil {
			return ErrAttachmentConsentChanged
		}
		if approved, ok := cap.controls[rel]; ok {
			now, err := g.lstat(dst)
			if err != nil {
				return err
			}
			if !historySame(approved, historyEvidence{info: now}, false) {
				return ErrAttachmentConsentChanged
			}
			continue
		}
		if published, ok := own.objects[rel]; ok {
			now, err := g.lstat(dst)
			if err != nil {
				return err
			}
			if !historySame(published, historyEvidence{info: now}, true) {
				return ErrAttachmentConsentChanged
			}
			continue
		}
		dir := filepath.Dir(dst)
		dirRel := filepath.ToSlash(filepath.Dir(rel))
		if _, original := cap.controls[dirRel]; !original {
			if _, published := own.dirs[dirRel]; !published {
				if err := g.spend(1); err != nil {
					return err
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					return err
				}
				st, err := os.Lstat(dir)
				if err != nil {
					return err
				}
				own.dirs[dirRel] = historyEvidence{info: st}
				if err := guardSyncDir(filepath.Dir(dir)); err != nil {
					return err
				}
			}
		}
		if err := historyLease(g, m, lease); err != nil {
			return err
		}
		// Link is exclusive: even a foreign same-OID file is never adopted.
		if err := os.Link(src, dst); err != nil {
			return err
		}
		now, err := os.Lstat(dst)
		if err != nil {
			return err
		}
		if !os.SameFile(st, now) || !historyLinksOK(now, true) {
			return ErrAttachmentConsentChanged
		}
		own.objects[rel] = historyEvidence{info: now}
		f, err := guardOpen(dst)
		if err != nil {
			return err
		}
		err = f.Sync()
		err = errors.Join(err, f.Close())
		if err != nil {
			return err
		}
		if err = guardSyncDir(dir); err != nil {
			return err
		}
	}
	return historyPublicationCheck(g, m, lease, cap, s, own)
}

func publishImportRef(g *guardBudget, m *Manager, lease *attachmentLock, cap *privateHistoryCap, s *stagedImport, own *historyProgress) (effect checkpointEffect, resultErr error) {
	effect.State = "not_attempted"
	if cap != nil {
		effect.OldOID = cap.old
	}
	if s != nil {
		effect.NewOID = s.new
	}
	if err := historyPublicationCheck(g, m, lease, cap, s, own); err != nil {
		return effect, err
	}
	if own.ref != nil {
		return effect, ErrAttachmentBlocked
	}
	// All recorded new objects must have been published before a ref can point
	// to them. Absence is never repaired implicitly by this operation.
	for p := range s.objects {
		if _, ok := cap.controls[p]; !ok {
			if _, ok := own.objects[p]; !ok {
				return effect, ErrAttachmentBlocked
			}
		}
	}
	ref := filepath.Join(cap.git, "refs", "heads", "main")
	lock := ref + ".lock"
	if err := g.spend(1); err != nil {
		return effect, err
	}
	f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return effect, err
	}
	// From entry to the write phase onward uncertainty must remain visible.
	effect.State = "unconfirmed"
	st, err := f.Stat()
	if err != nil {
		return effect, errors.Join(err, f.Close())
	}
	lockEvidence := historyEvidence{info: st}
	var lockData []byte
	defer func() {
		if f != nil {
			resultErr = errors.Join(resultErr, f.Close())
		}
		if lockEvidence.info != nil {
			now, err := os.Lstat(lock)
			if err != nil {
				resultErr = errors.Join(resultErr, err)
				return
			}
			if !os.SameFile(now, lockEvidence.info) {
				resultErr = errors.Join(resultErr, ErrAttachmentConsentChanged)
				return
			}
			lf, err := guardOpen(lock)
			if err != nil {
				resultErr = errors.Join(resultErr, err)
				return
			}
			b, readErr := io.ReadAll(io.LimitReader(lf, 42))
			readErr = errors.Join(readErr, lf.Close())
			if readErr != nil || guardOwned(now, 0600, true) != nil || !bytes.Equal(b, lockData) {
				resultErr = errors.Join(resultErr, readErr, ErrAttachmentConsentChanged)
				return
			}
			resultErr = errors.Join(resultErr, os.Remove(lock), guardSyncDir(filepath.Dir(lock)))
		}
	}()
	n, err := f.WriteString(s.new + "\n")
	lockData = []byte((s.new + "\n")[:n])
	if err != nil {
		return effect, err
	}
	if err := f.Sync(); err != nil {
		return effect, err
	}
	st, err = f.Stat()
	if err != nil {
		return effect, err
	}
	lockEvidence = historyEvidence{info: st, data: s.new + "\n"}
	if err := f.Close(); err != nil {
		f = nil
		return effect, err
	}
	f = nil
	withLock := *own
	withLock.refLock = &lockEvidence
	if err := historyLease(g, m, lease); err != nil {
		return effect, err
	}
	if err := recheckPrivateHistory(g, m, cap, &withLock); err != nil {
		return effect, err
	}
	// Expected-old CAS is cooperative with store writers using the same lease;
	// this does not claim serialization against arbitrary external Git writers.
	if err := os.Rename(lock, ref); err != nil {
		return effect, err
	}
	lockEvidence.info = nil // The lock pathname is no longer ours to remove.
	withRef := *own
	withRef.ref = &historyEvidence{info: st, data: s.new + "\n"}
	if err := guardSyncDir(filepath.Dir(ref)); err != nil {
		return effect, err
	}
	if err := historyLease(g, m, lease); err != nil {
		return effect, err
	}
	if err := recheckPrivateHistory(g, m, cap, &withRef); err != nil {
		return effect, err
	}
	own.ref = withRef.ref
	effect.State = "confirmed"
	return effect, nil
}

// Cleanup is cancellation- and budget-independent, but bounded. Preflight
// records exact nodes and identities; deletion is bottom-up and never follows
// symlinks. No live objects, backups or other store trees are cleanup targets.
func cleanupStagedImport(s *stagedImport) error {
	if s == nil {
		return nil
	}
	if err := historyStageIdentity(s); err != nil {
		return err
	}
	type ownedNode struct {
		path string
		info os.FileInfo
	}
	var nodes []ownedNode
	var walk func(string) error
	walk = func(p string) error {
		if len(nodes) >= guardNodes {
			return ErrAttachmentLimit
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !st.IsDir() && !st.Mode().IsRegular() {
			return ErrAttachmentBlocked
		}
		nodes = append(nodes, ownedNode{p, st})
		if st.IsDir() {
			f, err := guardOpen(p)
			if err != nil {
				return err
			}
			defer f.Close()
			opened, err := f.Stat()
			if err != nil {
				return err
			}
			if !os.SameFile(st, opened) {
				return ErrAttachmentConsentChanged
			}
			for {
				batch, err := f.ReadDir(64)
				if len(batch) > guardNodes-len(nodes) {
					return ErrAttachmentLimit
				}
				for _, entry := range batch {
					if err := walk(filepath.Join(p, entry.Name())); err != nil {
						return err
					}
				}
				if err == io.EOF {
					break
				}
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(s.root); err != nil {
		return err
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		n := nodes[i]
		if err := historyStageIdentity(s); err != nil {
			return err
		}
		if err := checkPath(n.path, false, false); err != nil {
			return err
		}
		now, err := os.Lstat(n.path)
		if err != nil {
			return err
		}
		if !os.SameFile(now, n.info) {
			return ErrAttachmentConsentChanged
		}
		if err := os.Remove(n.path); err != nil {
			return err
		}
	}
	s.identity = nil
	return nil
}
