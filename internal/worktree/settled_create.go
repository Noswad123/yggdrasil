package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
)

const maxSettledCreateBytes = 1024
const maxLeftoverRecoveryBytes = 1024

// A settled invocation is historical evidence, not a completed create or a
// permission to retry. The original pending Git phase remains unknown.
type settledCreateEvidence struct {
	Version             int    `json:"version"`
	WorkerEpoch         string `json:"worker_epoch"`
	ReceiptScopeDigest  string `json:"receipt_scope_digest"`
	CheckoutRef         string `json:"checkout_ref"`
	RootIdentityDigest  string `json:"root_identity_digest"`
	AdminIdentityDigest string `json:"admin_identity_digest"`
	Started             bool   `json:"started"`
	ExitedOK            bool   `json:"exited_ok"`
	CleanupKnown        bool   `json:"cleanup_known"`
}

func settledCreateScope(r Receipt) string {
	// Publication revision/owner and later reconciliation are observation history;
	// only the invocation's worker and immutable creation scope belong here.
	b, err := marshalState(struct {
		NamespaceID, RepoID, OperationID, WorkerEpoch string
		Intent                                        OriginalIntent
		Plan                                          Plan
		RegistryID, ProposedCheckoutID                string
		Consent                                       any
		ManagedHookDigest                             string
	}{r.NamespaceID, r.RepoID, r.OperationID, r.WorkerEpoch, r.Intent, r.Plan,
		r.RegistryID, r.ProposedCheckoutID, r.AttachmentConsent, r.ManagedHookDigest})
	if err != nil {
		return ""
	}
	return digest("ygg.settled-create.scope.v1", string(b))
}

func validateSettledCreateEvidence(r Receipt) error {
	w := r.SettledCreate
	if w == nil {
		return nil
	}
	b, err := marshalState(w)
	if err != nil || len(b) > maxSettledCreateBytes || w.Version != 1 || !w.Started || !w.ExitedOK || !w.CleanupKnown ||
		r.Intent.Action != "create" || r.Removal != nil || r.PreparedAbandonment != nil || r.HostedOpen != nil ||
		!uuidPattern.MatchString(r.RegistryID) || !uuidPattern.MatchString(r.ProposedCheckoutID) ||
		!uuidPattern.MatchString(w.WorkerEpoch) || w.WorkerEpoch != r.WorkerEpoch || w.ReceiptScopeDigest != settledCreateScope(r) ||
		!reconciliationHash(w.CheckoutRef) || !reconciliationHash(w.RootIdentityDigest) || !reconciliationHash(w.AdminIdentityDigest) ||
		r.CheckoutRef != "" && r.CheckoutRef != w.CheckoutRef || r.Phases.Git.State != "unknown" && r.Phases.Git.State != "succeeded" {
		return ErrStateBlocked
	}
	return nil
}

// The target must still be a Git-registered linked checkout. Neither path
// appearance nor a remembered proposal is sufficient.
func qualifySettledCheckout(ctx context.Context, repo Repository, plan Plan, ref string) (Checkout, Repository, string, string, error) {
	s, err := Discover(ctx, repo.SourceDir)
	if err != nil || s.Repository != repo {
		return Checkout{}, Repository{}, "", "", ErrPlanChanged
	}
	var found Checkout
	for _, c := range s.Checkouts {
		if c.Path == plan.Path && c.Branch == plan.Branch && c.Head == plan.BaseCommit && c.Available && !c.Main && !c.Bare && !c.Prunable && !c.Locked && (ref == "" || c.CheckoutRef == ref) {
			found = c
		}
	}
	if found.Path == "" || !reconciliationHash(found.CheckoutRef) {
		return Checkout{}, Repository{}, "", "", ErrPlanChanged
	}
	target, err := Discover(ctx, plan.Path)
	if err != nil || target.Repository.SourceDir != plan.Path || target.Repository.CommonDir != repo.CommonDir || target.Repository.ID != repo.ID {
		return Checkout{}, Repository{}, "", "", ErrPlanChanged
	}
	root, err := PathIdentity(plan.Path)
	if err != nil {
		return Checkout{}, Repository{}, "", "", ErrStateBlocked
	}
	admin, err := PathIdentity(target.Repository.GitDir)
	if err != nil {
		return Checkout{}, Repository{}, "", "", ErrStateBlocked
	}
	again, err := Discover(ctx, repo.SourceDir)
	if err != nil || again.Revision != s.Revision || ctx.Err() != nil {
		return Checkout{}, Repository{}, "", "", ErrPlanChanged
	}
	return found, target.Repository, root, admin, nil
}

func (l *Ledger) recordSettledCreate(ctx context.Context, fence createFence, result gitCreateResult, observed Checkout) (WorkerTicket, Receipt, error) {
	var ticket WorkerTicket
	var saved Receipt
	err := l.owner.withOwner(func() error {
		if fence.ticket.OriginEpoch != l.owner.epoch {
			return ErrStaleReceipt
		}
		if _, err := fence.checkLocked(l.owner); err != nil {
			return err
		}
		r, file, err := l.load(fence.ticket.OperationID)
		if err != nil {
			return err
		}
		if !result.Started || !result.ExitedOK || !result.directCleanupKnown() || result.ScopeUncertain || result.GroupUncertain || r.SettledCreate != nil || r.Revision == math.MaxUint64 {
			return ErrOperationConflict
		}
		c, _, root, admin, err := qualifySettledCheckout(ctx, l.owner.repo, r.Plan, observed.CheckoutRef)
		if err != nil || c.CheckoutRef != observed.CheckoutRef {
			return ErrPlanChanged
		}
		if _, err := fence.checkLocked(l.owner); err != nil {
			return err
		}
		r.SettledCreate = &settledCreateEvidence{Version: 1, WorkerEpoch: r.WorkerEpoch, ReceiptScopeDigest: settledCreateScope(r), CheckoutRef: c.CheckoutRef,
			RootIdentityDigest: digest("settled-create-root", root), AdminIdentityDigest: digest("settled-create-admin", admin), Started: true, ExitedOK: true, CleanupKnown: true}
		r.Revision++
		if err := validateSettledCreateEvidence(r); err != nil {
			return err
		}
		if err := l.save(r, &file); err != nil {
			return err
		}
		published := l.owner.lastPublication
		current, err := l.owner.readReceiptFile(r.OperationID)
		if err != nil || !sameStateFile(current, published) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		ticket = fence.ticket
		ticket.Revision, ticket.ReceiptIdentity, ticket.ReceiptDigest = r.Revision, published.Identity, digest(string(published.Data))
		saved = r
		return nil
	})
	return ticket, saved, err
}

// Required scalar presence is separate from Go zero-value validation. null is
// never evidence of false/zero; strictJSON supplies duplicate/unknown rejection.
func validateCreateRecoveryEncoding(data []byte) error {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return ErrStateBlocked
	}
	for name, fields := range map[string][]string{
		"settled_create":    {"version", "worker_epoch", "receipt_scope_digest", "checkout_ref", "root_identity_digest", "admin_identity_digest", "started", "exited_ok", "cleanup_known"},
		"leftover_recovery": {"version", "operation_id", "intent_digest", "plan_digest", "settled_digest", "checkout_ref", "root_absent", "admin_absent", "git_absent", "branch_preserved", "canonical_preserved"},
	} {
		raw, ok := envelope[name]
		if !ok {
			continue
		}
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil || len(values) != len(fields) {
			return ErrStateBlocked
		}
		for _, key := range fields {
			value, ok := values[key]
			if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return ErrStateBlocked
			}
		}
		if name == "settled_create" {
			var w settledCreateEvidence
			if strictJSON(raw, &w) != nil {
				return ErrStateBlocked
			}
		} else {
			var w leftoverRecoveryProof
			if strictJSON(raw, &w) != nil {
				return ErrStateBlocked
			}
		}
	}
	return nil
}

// Shared admission should strip these reserved growth fields before measuring
// the immutable 56 KiB shape, and reserve both maxima in lifecycle growth.
func withoutCreateRecoveryGrowth(r Receipt) Receipt {
	r.SettledCreate, r.LeftoverRecovery = nil, nil
	return r
}

// The create-specific branch of receiptLifecycleGrowthBound should AND its
// existing legacy bound with this bound (both must hold). Proof-qualified refs are exactly 64 hex
// bytes, not the legacy 256-byte HTML-escaped token worst case. Reconciliation
// coexists with both proofs; prepared abandonment cannot coexist with either.
func createRecoveryGrowthBound(r Receipt) bool {
	if r.Intent.Action != "create" {
		return true
	}
	base := withoutCreateRecoveryGrowth(r)
	base.Revision, base.Status, base.WorkerEpoch, base.PendingPhase = 1, "prepared", "", ""
	base.Phases = emptyPhases()
	base.CheckoutID, base.CheckoutRef, base.ErrorCode = "", "", ""
	base.AttachmentEffects, base.LatestReconciliation, base.PreparedAbandonment = nil, nil, nil
	before, err := marshalState(base)
	if err != nil {
		return false
	}
	base.Revision, base.Status, base.WorkerEpoch, base.PendingPhase = math.MaxUint64, "uncertain", "ffffffff-ffff-4fff-bfff-ffffffffffff", "attachment"
	hash := digest("maximum create proof field")
	base.CheckoutID, base.CheckoutRef = base.WorkerEpoch, hash
	// Existing errors have a bounded HTML-escaped token envelope.
	for i := 0; i < 128; i++ {
		base.ErrorCode += "&"
	}
	base.Phases.Git.State, base.Phases.Attachment.State = "succeeded", "already_attached"
	base.AttachmentEffects = &AttachmentEffects{Changed: true, LinksCreated: 128, ReleaseHealthy: false}
	base.SettledCreate = &settledCreateEvidence{Version: 1, WorkerEpoch: base.WorkerEpoch, ReceiptScopeDigest: hash, CheckoutRef: hash, RootIdentityDigest: hash, AdminIdentityDigest: hash, Started: true, ExitedOK: true, CleanupKnown: true}
	base.LeftoverRecovery = &leftoverRecoveryProof{Version: 1, OperationID: base.WorkerEpoch, IntentDigest: hash, PlanDigest: hash, SettledDigest: hash, CheckoutRef: hash, RootAbsent: true, AdminAbsent: true, GitAbsent: true, BranchPreserved: true, CanonicalPreserved: true}
	after, err := marshalState(base)
	return err == nil && len(after)-len(before)+64+maxReconciliationBytes <= receiptRecoveryHeadroom
}
