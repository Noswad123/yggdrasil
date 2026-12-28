package worktree

import (
	"context"
	"math"
	"os"
	"reflect"
)

// Permanent proof references an independently validated, successful recovery
// child. It never changes the origin's unknown Git outcome.
type leftoverRecoveryProof struct {
	Version            int    `json:"version"`
	OperationID        string `json:"operation_id"`
	IntentDigest       string `json:"intent_digest"`
	PlanDigest         string `json:"plan_digest"`
	SettledDigest      string `json:"settled_digest"`
	CheckoutRef        string `json:"checkout_ref"`
	RootAbsent         bool   `json:"root_absent"`
	AdminAbsent        bool   `json:"admin_absent"`
	GitAbsent          bool   `json:"git_absent"`
	BranchPreserved    bool   `json:"branch_preserved"`
	CanonicalPreserved bool   `json:"canonical_preserved"`
}

func settledCreateDigest(r Receipt) string {
	if r.SettledCreate == nil || validateSettledCreateEvidence(r) != nil {
		return ""
	}
	b, err := marshalState(r.SettledCreate)
	if err != nil {
		return ""
	}
	return digest("ygg.settled-create.v1", string(b))
}

func leftoverOriginEligible(r Receipt) bool {
	return r.Intent.Action == "create" && r.SettledCreate != nil && validateSettledCreateEvidence(r) == nil &&
		r.LeftoverRecovery == nil && r.PendingPhase == "git" && r.Phases.Git.State == "unknown" &&
		(r.Status == "applying" || r.Status == "uncertain") && r.Phases.Attachment.State == "not_attempted" &&
		r.AttachmentConsent != nil && r.AttachmentEffects == nil && r.CheckoutID == "" && r.CheckoutRef == ""
}

func validateLeftoverRecoveryProof(r Receipt) error {
	p := r.LeftoverRecovery
	if p == nil {
		return nil
	}
	base := r
	base.LeftoverRecovery = nil
	b, err := marshalState(p)
	if err != nil || len(b) > maxLeftoverRecoveryBytes || !leftoverOriginEligible(base) || p.Version != 1 ||
		!uuidPattern.MatchString(p.OperationID) || p.OperationID == r.OperationID || !reconciliationHash(p.IntentDigest) || !reconciliationHash(p.PlanDigest) ||
		p.SettledDigest != settledCreateDigest(r) || p.CheckoutRef != r.SettledCreate.CheckoutRef ||
		!p.RootAbsent || !p.AdminAbsent || !p.GitAbsent || !p.BranchPreserved || !p.CanonicalPreserved {
		return ErrStateBlocked
	}
	return nil
}

// Use only after readRegistryScope has validated joined relations. A flag alone
// cannot release a fence: validateRemovalRelations also joins the child and tombstone.
func leftoverRecovered(r Receipt) bool {
	return r.LeftoverRecovery != nil && validateLeftoverRecoveryProof(r) == nil
}

func leftoverParentMatches(child, parent Receipt) bool {
	e := child.Removal
	base := parent
	base.LeftoverRecovery = nil
	return e != nil && e.SettledCreateDigest != "" && leftoverOriginEligible(base) &&
		e.SettledCreateDigest == settledCreateDigest(parent) && e.CreationOperationID == parent.OperationID &&
		e.CreationIntentDigest == parent.IntentDigest && e.CreationPlanDigest == parent.Plan.Digest && e.ParentRevision <= parent.Revision &&
		e.RegistryID == parent.RegistryID && e.CheckoutID == parent.ProposedCheckoutID && child.Plan.Path == parent.Plan.Path &&
		child.Plan.CheckoutRef == parent.SettledCreate.CheckoutRef && child.Plan.Branch == parent.Plan.Branch && child.Plan.BaseCommit == parent.Plan.BaseCommit &&
		child.AttachmentConsent != nil && parent.AttachmentConsent != nil && *child.AttachmentConsent == *parent.AttachmentConsent &&
		child.Intent.DataRoot == parent.Intent.DataRoot && child.Intent.StateRoot == parent.Intent.StateRoot
}

func validateLeftoverRecoveryRelations(reg RegistryState, records []Receipt) error {
	return validateLeftoverRecoveryRelationsContext(context.Background(), reg, records)
}

func validateLeftoverRecoveryRelationsContext(ctx context.Context, reg RegistryState, records []Receipt) error {
	byID := make(map[string]Receipt, len(records))
	for _, r := range records {
		byID[r.OperationID] = r
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	for _, parent := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if parent.LeftoverRecovery == nil {
			continue
		}
		p := parent.LeftoverRecovery
		child, ok := byID[p.OperationID]
		if !ok || validateLeftoverRecoveryProof(parent) != nil || validateRemovalReceipt(child) != nil || !leftoverParentMatches(child, parent) ||
			child.IntentDigest != p.IntentDigest || child.Plan.Digest != p.PlanDigest || child.Status != "complete" || child.PendingPhase != "" || child.Phases.Git.State != "succeeded" {
			return ErrStateBlocked
		}
		found := false
		for _, entry := range reg.Entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if removalEntryMatches(child, parent, reg, entry) && entry.Retired {
				found = true
			}
		}
		if !found {
			return ErrStateBlocked
		}
	}
	return nil
}

func (l *Ledger) finishLeftoverOriginLocked(child Receipt, childFile StateFile) (Receipt, error) {
	if child.Removal == nil || child.Removal.SettledCreateDigest == "" || child.Status != "complete" || child.Phases.Git.State != "succeeded" {
		return Receipt{}, ErrOperationConflict
	}
	currentChild, currentFile, err := l.load(child.OperationID)
	if err != nil || !sameStateFile(currentFile, childFile) || !reflect.DeepEqual(currentChild, child) {
		return Receipt{}, ErrStaleReceipt
	}
	r, file, err := l.load(child.Removal.CreationOperationID)
	if err != nil {
		return Receipt{}, err
	}
	if !leftoverOriginEligible(r) || !leftoverParentMatches(child, r) || r.Revision == math.MaxUint64 {
		return Receipt{}, ErrStaleReceipt
	}
	if r.Revision != child.Removal.ParentRevision || digest("removal-parent", file.Identity) != child.Removal.ParentIdentityDigest || digest(string(file.Data)) != child.Removal.ParentReceiptDigest {
		return Receipt{}, ErrStaleReceipt
	}
	reg, _, records, _, err := readRegistryScope(l.owner.ns)
	if err != nil {
		return Receipt{}, err
	}
	r.LeftoverRecovery = &leftoverRecoveryProof{Version: 1, OperationID: child.OperationID, IntentDigest: child.IntentDigest, PlanDigest: child.Plan.Digest,
		SettledDigest: settledCreateDigest(r), CheckoutRef: child.Plan.CheckoutRef, RootAbsent: true, AdminAbsent: true, GitAbsent: true, BranchPreserved: true, CanonicalPreserved: true}
	r.Revision++
	r.OwnerEpoch = l.owner.epoch
	for i := range records {
		if records[i].OperationID == r.OperationID {
			records[i] = r
		}
	}
	if validateLeftoverRecoveryRelations(reg, records) != nil {
		return Receipt{}, ErrStateBlocked
	}
	if _, err := os.Lstat(child.Plan.Path); !os.IsNotExist(err) {
		return Receipt{}, ErrStateBlocked
	}
	if err := l.save(r, &file); err != nil {
		return Receipt{}, err
	}
	return r, nil
}

// Publication can either retire an existing pre-ACK entry or append the original
// reserved proposal directly as a tombstone. It never temporarily adopts a root.
func (l *Ledger) retireLeftoverRegistryLocked(r Receipt, reg RegistryState, file StateFile, records []Receipt) (RegistryState, StateFile, error) {
	if r.Removal == nil || r.Removal.SettledCreateDigest == "" || reg.Revision == math.MaxUint64 {
		return RegistryState{}, StateFile{}, ErrOperationConflict
	}
	parent, _, err := l.load(r.Removal.CreationOperationID)
	if err != nil || !leftoverParentMatches(r, parent) {
		return RegistryState{}, StateFile{}, ErrOperationConflict
	}
	entry := CheckoutRegistration{ID: r.Removal.CheckoutID, OperationID: parent.OperationID, Path: r.Plan.Path, CheckoutRef: r.Plan.CheckoutRef, Branch: parent.Plan.Branch, Head: parent.Plan.BaseCommit, Retired: true}
	index := -1
	for i, old := range reg.Entries {
		if old.ID == entry.ID || old.OperationID == entry.OperationID || old.CheckoutRef == entry.CheckoutRef {
			expected := entry
			expected.Retired = old.Retired
			if !reflect.DeepEqual(old, expected) || old.Retired {
				return RegistryState{}, StateFile{}, ErrOperationConflict
			}
			index = i
		} else if !old.Retired && overlapsPath(old.Path, entry.Path) {
			return RegistryState{}, StateFile{}, ErrOperationConflict
		}
	}
	if _, err := os.Lstat(r.Plan.Path); !os.IsNotExist(err) {
		return RegistryState{}, StateFile{}, ErrStateBlocked
	}
	registry := NewRegistry(l.owner)
	if err := registry.reserve(reg, records, entry.ID); err != nil {
		return RegistryState{}, StateFile{}, err
	}
	reg.Entries = append([]CheckoutRegistration(nil), reg.Entries...)
	if index < 0 {
		reg.Entries = append(reg.Entries, entry)
	} else {
		reg.Entries[index] = entry
	}
	reg.Revision++
	if err := registry.save(reg, &file); err != nil {
		return RegistryState{}, StateFile{}, err
	}
	published := l.owner.lastPublication
	current, err := readNamespaceRegistry(l.owner.ns)
	if err != nil || !sameStateFile(current, published) {
		l.owner.poisoned = true
		return RegistryState{}, StateFile{}, ErrStateBlocked
	}
	return reg, published, nil
}
