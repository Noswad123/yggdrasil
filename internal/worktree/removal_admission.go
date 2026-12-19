package worktree

import (
	"context"
	"path/filepath"
	"reflect"
	"time"

	"yggdrasil/internal/store"
)

// A review is not a deletion ticket: the internal executor must revalidate its
// guards and publish a pending receipt before admitting the one-shot Git effect.
type protectedRemovalReview struct {
	Intent OriginalIntent
	Plan   Plan

	RegistryID, CheckoutID, CreationOperationID string
	CreationIntentDigest, CreationPlanDigest    string
	ParentRevision                              uint64
	ParentIdentityDigest, ParentReceiptDigest   string
	ScopeDigest, ProtectionDigest, HostDigest   string
	TargetRootIdentity                          string
	Loss                                        removalLossObservation
	SettledCreateDigest                         string
}

type removalGuardSession interface {
	CheckProtectedRemoval(string, string, store.AttachmentConsent) (store.RemovalProtection, error)
	CheckRemovalSurvivors(string, string, store.AttachmentConsent, string) error
	Close()
}

func removalParentEligible(parent Receipt) bool {
	if parent.Intent.Action != "create" || parent.Status != "complete" || parent.PendingPhase != "" || parent.Phases.Git.State != "succeeded" || parent.AttachmentConsent == nil || parent.ManagedHookDigest != "" || !uuidPattern.MatchString(parent.CheckoutID) || !uuidPattern.MatchString(parent.RegistryID) {
		return false
	}
	if e := parent.AttachmentEffects; e != nil && (!e.ReleaseHealthy || parent.Phases.Attachment.State == "failed" && e.Changed) {
		return false
	}
	return true
}

// Review requires already-held healthy ownership but itself performs no metadata
// or product writes. Omitted or unavailable runtime authority refuses; operator
// confirmation and force cannot turn unknown runtime state into quiescence.
func (l *Ledger) reviewProtectedRemoval(ctx context.Context, operationID string, params RemoveParams, host removalHostChecker) (protectedRemovalReview, error) {
	var result protectedRemovalReview
	if l == nil || l.owner == nil || !uuidPattern.MatchString(operationID) {
		return result, ErrOperationConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	session := store.NewAttachmentSession(ctx)
	defer session.Close()
	err := l.owner.withOwner(func() error {
		var err error
		result, err = l.collectProtectedRemovalLocked(ctx, operationID, params, host, session, false)
		return err
	})
	if err != nil {
		return protectedRemovalReview{}, err
	}
	return result, nil
}

// The executor may exclude only its own already-verified pending operation from
// conflicts. The external metadata witness is separately kept unchanged.
func (l *Ledger) collectProtectedRemovalLocked(ctx context.Context, operationID string, params RemoveParams, host removalHostChecker, session removalGuardSession, ignoreOwn bool) (protectedRemovalReview, error) {
	return collectProtectedRemoval(ctx, l.owner.roots, l.owner.ns, l.owner.repo, operationID, params, host, session, ignoreOwn)
}

// The read-only Engine preview uses the same domain guards, qualified around
// namespace observations rather than an acquired writer lock.
func collectProtectedRemoval(ctx context.Context, roots Engine, ns Namespace, repo Repository, operationID string, params RemoveParams, host removalHostChecker, session removalGuardSession, ignoreOwn bool) (protectedRemovalReview, error) {
	var result protectedRemovalReview
	if session == nil {
		return result, ErrStateBlocked
	}
	err := func() error {
		registry, _, records, _, err := readRegistryScope(ns)
		if err != nil {
			return err
		}
		for _, r := range records {
			if r.OperationID == operationID && !ignoreOwn {
				return ErrOperationConflict
			}
		}
		raw, err := Discover(ctx, repo.SourceDir)
		if err != nil || raw.Repository != repo {
			return ErrStateBlocked
		}
		view := projectRegistry(raw, registry)
		target, code := selectCheckout(view, params.CheckoutID, params.Path, "")
		var leftoverParent Receipt
		var leftoverEntry CheckoutRegistration
		if params.Mode == "recover_leftover" {
			var err error
			target, leftoverParent, leftoverEntry, err = selectLeftoverTarget(ctx, roots, ns, raw, registry, records, params)
			if err != nil {
				return err
			}
			code = ""
		}
		if code != "" || target.CheckoutID == nil || target.Main || target.Bare || target.Prunable || target.Locked || !target.Available || target.CheckoutRef != params.CheckoutRef {
			return ErrOperationConflict
		}
		if (params.Mode != "operator_quiescent" && params.Mode != "recover_leftover") || params.Mode == "operator_quiescent" && params.OriginOperationID != "" || params.QuiescenceAck == nil || !params.QuiescenceAck.Confirmed || params.QuiescenceAck.CheckoutRef != target.CheckoutRef {
			return ErrOperationConflict
		}
		for _, root := range []string{repo.SourceDir, repo.CommonDir, roots.StateRoot, roots.DataRoot} {
			if overlapsPath(target.Path, root) {
				return ErrOperationConflict
			}
		}
		for _, other := range raw.Checkouts {
			if other.Path != target.Path && overlapsPath(target.Path, other.Path) {
				return ErrOperationConflict
			}
		}
		var entry CheckoutRegistration
		if params.Mode == "recover_leftover" {
			entry = leftoverEntry
		}
		for _, candidate := range registry.Entries {
			if candidate.ID == *target.CheckoutID && candidate.Path == target.Path && candidate.CheckoutRef == target.CheckoutRef && !candidate.Retired {
				entry = candidate
				break
			}
		}
		if entry.ID == "" {
			return ErrOperationConflict
		}
		if !removalAuthorityCovers(records, entry.ID, entry.CheckoutRef, host) {
			return ErrOperationBusy
		}
		var parent Receipt
		for _, r := range records {
			if ignoreOwn && r.OperationID == operationID {
				continue
			}
			if r.OperationID == entry.OperationID {
				parent = r
				if params.Mode == "recover_leftover" && reflect.DeepEqual(r, leftoverParent) {
					continue
				}
			}
			if !leftoverRecovered(r) && (r.PendingPhase == "git" || r.Status != "complete" && (overlapsPath(target.Path, r.Plan.Path) || target.Branch != "" && target.Branch == r.Plan.Branch)) {
				return ErrOperationBusy
			}
		}
		if params.Mode != "recover_leftover" && (!removalParentEligible(parent) || parent.CheckoutID != entry.ID || parent.CheckoutRef != entry.CheckoutRef || parent.RegistryID != registry.ID || parent.Intent.DataRoot != roots.DataRoot || parent.Intent.StateRoot != roots.StateRoot) {
			return ErrOperationConflict
		}
		scope, err := readReconciliationScope(ns, repo, parent.OperationID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(scope.record, parent) || !reflect.DeepEqual(scope.registry, registry) {
			return ErrPlanChanged
		}
		if err := checkGitHookAvailability(repo); err != nil {
			return err
		}
		hostRequest := removalHostRequest{OperationID: operationID, RepoID: ns.RepoID, CheckoutID: entry.ID, CheckoutRef: entry.CheckoutRef}
		hostDigest, err := checkRemovalHost(ctx, host, hostRequest)
		if err != nil {
			return err
		}
		targetSnapshot, err := Discover(ctx, target.Path)
		if err != nil || targetSnapshot.Repository.SourceDir != target.Path || targetSnapshot.Repository.CommonDir != ns.CommonDir || targetSnapshot.Repository.ID != ns.RepoID {
			return ErrStateBlocked
		}
		rootIdentity, err := PathIdentity(target.Path)
		if err != nil {
			return ErrStateBlocked
		}
		consent := *parent.AttachmentConsent
		protection, err := session.CheckProtectedRemoval(target.Path, parent.Intent.DataRoot, consent)
		if err != nil {
			return attachmentStateError(err)
		}
		loss, err := observeRemovalLoss(ctx, targetSnapshot.Repository, protection)
		if err != nil {
			return err
		}
		if loss.Dirty && !params.Force {
			return ErrOperationConflict
		}
		currentProtection, err := session.CheckProtectedRemoval(target.Path, parent.Intent.DataRoot, consent)
		if err != nil {
			return attachmentStateError(err)
		}
		if currentProtection.Digest() != protection.Digest() {
			return ErrPlanChanged
		}
		currentLoss, err := observeRemovalLoss(ctx, targetSnapshot.Repository, currentProtection)
		if err != nil {
			return err
		}
		currentHost, err := checkRemovalHost(ctx, host, hostRequest)
		if err != nil {
			return err
		}
		current, err := readReconciliationScope(ns, repo, parent.OperationID)
		if err != nil {
			return err
		}
		fresh, err := Discover(ctx, repo.SourceDir)
		if err != nil || fresh.Repository != raw.Repository || fresh.Revision != raw.Revision || ctx.Err() != nil {
			return ErrPlanChanged
		}
		freshRoot, err := PathIdentity(target.Path)
		if err != nil || freshRoot != rootIdentity || current.digest != scope.digest || !sameStateFile(current.file, scope.file) || currentLoss != loss || currentHost != hostDigest {
			return ErrPlanChanged
		}
		paramsData, err := marshalState(params)
		if err != nil {
			return err
		}
		intent, intentHash, err := canonicalIntent(OriginalIntent{Action: "remove", SourceDir: repo.SourceDir, Params: paramsData, DataRoot: roots.DataRoot, StateRoot: roots.StateRoot})
		if err != nil {
			return err
		}
		parentPath := filepath.Dir(target.Path)
		parentIdentity, err := PathIdentity(parentPath)
		if err != nil {
			return ErrStateBlocked
		}
		plan := Plan{Version: Version, Action: "remove", OperationID: operationID, OriginalIntentDigest: intentHash, RepoID: ns.RepoID, SourceDir: repo.SourceDir, InventoryRevision: view.Revision, Path: target.Path, CheckoutRef: target.CheckoutRef, Branch: target.Branch, BaseCommit: target.Head, ParentPath: parentPath, ParentIdentity: parentIdentity, Force: params.Force, Mode: params.Mode, QuiescenceAck: &QuiescenceAck{CheckoutRef: target.CheckoutRef, Confirmed: true}, Warnings: []string{"Reviewed protected removal", "Force discloses ordinary dirty loss, not private-data or runtime bypass", "Operator/runtime observations do not exclude external writers"}}
		plan.Digest, err = planDigest(plan)
		if err != nil {
			return err
		}
		result = protectedRemovalReview{Intent: intent, Plan: plan, RegistryID: registry.ID, CheckoutID: entry.ID, CreationOperationID: parent.OperationID, CreationIntentDigest: parent.IntentDigest, CreationPlanDigest: parent.Plan.Digest, ParentRevision: parent.Revision, ParentIdentityDigest: digest("removal-parent", scope.file.Identity), ParentReceiptDigest: digest(string(scope.file.Data)), ScopeDigest: scope.digest, ProtectionDigest: protection.Digest(), HostDigest: hostDigest, TargetRootIdentity: rootIdentity, Loss: loss}
		if params.Mode == "recover_leftover" {
			result.SettledCreateDigest = settledCreateDigest(parent)
		}
		return nil
	}()
	if err != nil {
		return protectedRemovalReview{}, err
	}
	return result, nil
}
