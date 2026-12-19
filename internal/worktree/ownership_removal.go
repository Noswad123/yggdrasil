package worktree

import (
	"os"
	"path/filepath"
	"strings"
)

// An absence permit is process-local validation evidence, never deletion
// authority. Only the owned Git executor may decide to commit or revoke it.
type removalAbsencePermit struct {
	path, identity, operationID, workerEpoch, checkoutRef string
}

// All removal ownership methods require the caller to hold o.mu.
func (o *Owner) installRemovalAbsenceLocked(ticket WorkerTicket, path, rootIdentity string) error {
	if o.validate() != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	if o.removalPermit != nil || rootIdentity == "" || o.ancestors[path] != rootIdentity || !validPathInput(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrStateBlocked
	}
	canonical, err := CanonicalPath(path)
	if err != nil || canonical != path {
		return ErrStateBlocked
	}
	for _, protected := range []string{o.repo.SourceDir, o.repo.CommonDir, o.ns.Root, o.roots.StateRoot, o.roots.DataRoot} {
		if overlapsPath(path, protected) {
			return ErrStateBlocked
		}
	}
	for captured := range o.ancestors {
		if strings.HasPrefix(captured, path+string(filepath.Separator)) {
			return ErrStateBlocked
		}
	}
	r, file, err := o.pendingRemovalReceipt(ticket.OperationID)
	if err != nil || r.Status != "applying" || ticket.Phase != "git" || ticket.NamespaceID != o.ns.ID || ticket.OriginEpoch != o.epoch ||
		r.WorkerEpoch != ticket.OriginEpoch || r.Revision != ticket.Revision || file.Identity != ticket.ReceiptIdentity || digest(string(file.Data)) != ticket.ReceiptDigest ||
		r.Plan.Path != path || r.Removal.TargetRootIdentity != rootIdentity {
		return ErrStateBlocked
	}
	// Recheck strict ancestors after reading the receipt, before relaxing exactly
	// one captured entry. In particular, the original target must still exist.
	if validateAncestors(o.ancestors) != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	o.removalPermit = &removalAbsencePermit{path: path, identity: rootIdentity, operationID: ticket.OperationID, workerEpoch: ticket.OriginEpoch, checkoutRef: r.Plan.CheckoutRef}
	return nil
}

// Do not use readReceiptFile here: its owner validation calls back into this
// path. Keep decoding and typed removal-evidence validation read-only.
func (o *Owner) pendingRemovalReceipt(id string) (Receipt, StateFile, error) {
	if namespaceScope(o.ns) != nil {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	file, err := readNamespaceReceipt(o.ns, id)
	if err != nil {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	r, err := decodeReceipt(o.ns, id, file)
	if err != nil || validateRemovalReceipt(r) != nil || r.PendingPhase != "git" || r.Phases.Git.State != "unknown" ||
		(r.Status != "applying" && r.Status != "uncertain") {
		return Receipt{}, StateFile{}, ErrStateBlocked
	}
	if r.Removal.SettledCreateDigest != "" {
		parentFile, err := readNamespaceReceipt(o.ns, r.Removal.CreationOperationID)
		if err != nil {
			return Receipt{}, StateFile{}, ErrStateBlocked
		}
		parent, err := decodeReceipt(o.ns, r.Removal.CreationOperationID, parentFile)
		if err != nil || !leftoverParentMatches(r, parent) || parent.LeftoverRecovery != nil || digest("settled-create-root", r.Removal.TargetRootIdentity) != parent.SettledCreate.RootIdentityDigest {
			return Receipt{}, StateFile{}, ErrStateBlocked
		}
	}
	return r, file, nil
}

func (o *Owner) validateOwnedAncestors() error {
	p := o.removalPermit
	if p == nil {
		return validateAncestors(o.ancestors)
	}
	if p.identity == "" || o.ancestors[p.path] != p.identity {
		return ErrStateBlocked
	}
	r, _, err := o.pendingRemovalReceipt(p.operationID)
	if err != nil || r.WorkerEpoch != p.workerEpoch || r.Plan.Path != p.path || r.Plan.CheckoutRef != p.checkoutRef || r.Removal.TargetRootIdentity != p.identity {
		return ErrStateBlocked
	}
	for path, identity := range o.ancestors {
		st, err := os.Lstat(path)
		if path == p.path && identity == p.identity && os.IsNotExist(err) {
			continue
		}
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return ErrStateBlocked
		}
		actual, err := secureIdentity(st)
		if err != nil || actual != identity {
			return ErrStateBlocked
		}
	}
	return nil
}

// Revocation is only for a proven failed Start. It never makes another attempt
// safe when the original captured target has disappeared or been replaced.
func (o *Owner) revokeRemovalAbsenceLocked(ticket WorkerTicket) error {
	p := o.removalPermit
	if p == nil || ticket.NamespaceID != o.ns.ID || ticket.Phase != "git" || p.operationID != ticket.OperationID || p.workerEpoch != ticket.OriginEpoch ||
		o.validate() != nil || validateAncestors(o.ancestors) != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	o.removalPermit = nil
	return nil
}

// The caller must already have proved owned Git success, reaping, cleanup and
// absence of surviving Git registration. This method performs no such effects.
func (o *Owner) commitRemovalAbsenceLocked(ticket WorkerTicket) error {
	p := o.removalPermit
	if p == nil || ticket.NamespaceID != o.ns.ID || ticket.Phase != "git" || p.operationID != ticket.OperationID || p.workerEpoch != ticket.OriginEpoch ||
		p.identity == "" || o.ancestors[p.path] != p.identity || o.validate() != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	if _, err := os.Lstat(p.path); !os.IsNotExist(err) {
		o.poisoned = true
		return ErrStateBlocked
	}
	delete(o.ancestors, p.path)
	o.removalPermit = nil
	if o.validate() != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	return nil
}
