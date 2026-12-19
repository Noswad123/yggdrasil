package worktree

import (
	"context"
	"reflect"
)

// The proposal is an identity for host observations and a future tombstone, not
// an adopted live lifecycle entry. The source receipt remains pending/unknown.
func selectLeftoverTarget(ctx context.Context, roots Engine, ns Namespace, raw Snapshot, registry RegistryState, records []Receipt, params RemoveParams) (Checkout, Receipt, CheckoutRegistration, error) {
	var zero Checkout
	if params.Mode != "recover_leftover" || !uuidPattern.MatchString(params.OriginOperationID) || !reconciliationHash(params.CheckoutRef) ||
		params.QuiescenceAck == nil || !params.QuiescenceAck.Confirmed || params.QuiescenceAck.CheckoutRef != params.CheckoutRef {
		return zero, Receipt{}, CheckoutRegistration{}, ErrOperationConflict
	}
	var parent Receipt
	for _, r := range records {
		if r.OperationID == params.OriginOperationID {
			parent = r
		}
	}
	if !leftoverOriginEligible(parent) || parent.RegistryID != registry.ID || parent.Intent.DataRoot != roots.DataRoot || parent.Intent.StateRoot != roots.StateRoot ||
		parent.SettledCreate.CheckoutRef != params.CheckoutRef || params.CheckoutID != "" && params.CheckoutID != parent.ProposedCheckoutID || params.Path != "" && params.Path != parent.Plan.Path {
		return zero, Receipt{}, CheckoutRegistration{}, ErrOperationConflict
	}
	checkout, _, root, admin, err := qualifySettledCheckout(ctx, raw.Repository, parent.Plan, params.CheckoutRef)
	if err != nil {
		return zero, Receipt{}, CheckoutRegistration{}, err
	}
	if digest("settled-create-root", root) != parent.SettledCreate.RootIdentityDigest || digest("settled-create-admin", admin) != parent.SettledCreate.AdminIdentityDigest {
		return zero, Receipt{}, CheckoutRegistration{}, ErrPlanChanged
	}
	entry := CheckoutRegistration{ID: parent.ProposedCheckoutID, OperationID: parent.OperationID, Path: parent.Plan.Path, CheckoutRef: params.CheckoutRef, Branch: parent.Plan.Branch, Head: parent.Plan.BaseCommit}
	for _, candidate := range registry.Entries {
		if candidate.ID == entry.ID || candidate.OperationID == entry.OperationID || candidate.CheckoutRef == entry.CheckoutRef {
			if candidate != entry {
				return zero, Receipt{}, CheckoutRegistration{}, ErrOperationConflict
			}
		} else if !candidate.Retired && overlapsPath(candidate.Path, entry.Path) {
			return zero, Receipt{}, CheckoutRegistration{}, ErrOperationConflict
		}
	}
	// Local proposal label only, never published as a live registration.
	id := parent.ProposedCheckoutID
	checkout.CheckoutID = &id
	return checkout, parent, entry, nil
}

type leftoverRemovalReview = protectedRemovalReview

func (e Engine) reviewLeftoverRemoval(ctx context.Context, source, operationID string, params RemoveParams, catalog *hostCatalog) (leftoverRemovalReview, error) {
	if params.Mode != "recover_leftover" {
		return leftoverRemovalReview{}, ErrOperationConflict
	}
	return e.reviewRemoval(ctx, source, operationID, params, catalog)
}

func (e Engine) applyLeftoverRemoval(ctx context.Context, review leftoverRemovalReview, catalog *hostCatalog) (protectedRemovalResult, error) {
	if review.SettledCreateDigest == "" || review.Plan.Mode != "recover_leftover" {
		return protectedRemovalResult{}, ErrOperationConflict
	}
	return e.applyRemoval(ctx, review, catalog)
}

func captureLeftoverRemovalBridge(ctx context.Context, e Engine, ns Namespace, raw Snapshot, registry RegistryState, records []Receipt, params RemoveParams) (removalBridgeCapture, error) {
	checkout, parent, entry, err := selectLeftoverTarget(ctx, e, ns, raw, registry, records, params)
	if err != nil {
		return removalBridgeCapture{}, err
	}
	scope, err := readReconciliationScope(ns, raw.Repository, parent.OperationID)
	if err != nil || !reflect.DeepEqual(scope.record, parent) || !reflect.DeepEqual(scope.registry, registry) {
		return removalBridgeCapture{}, ErrPlanChanged
	}
	bindings, err := retainedHostBindings(records, entry.ID, entry.CheckoutRef)
	if err != nil {
		return removalBridgeCapture{}, err
	}
	root, err := PathIdentity(checkout.Path)
	if err != nil {
		return removalBridgeCapture{}, ErrStateBlocked
	}
	target := hostedOpenTarget{parent: parent, parentFile: scope.file, recordScopeDigest: scope.digest, entry: entry, registry: registry, records: records, ns: ns}
	return removalBridgeCapture{ns: ns, repo: raw.Repository, target: target, revision: raw.Revision, root: root, bindings: bindings}, nil
}
