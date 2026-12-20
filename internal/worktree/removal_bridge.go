package worktree

import (
	"context"
	"reflect"
	"time"

	"yggdrasil/internal/store"
)

// Only collection outside lifecycle/private leases produces this local proof.
// It is deliberately neither a wire permission nor a synthetic host witness.
type frozenRemovalAuthority struct {
	request         removalHostRequest
	namespaceID     string
	fullScopeDigest string
	aggregateDigest string
}

func (*frozenRemovalAuthority) CheckRemoval(context.Context, removalHostRequest) (removalHostWitness, error) {
	return removalHostWitness{}, ErrStateBlocked
}

func (f *frozenRemovalAuthority) check(ctx context.Context, req removalHostRequest) (string, error) {
	if f == nil || ctx.Err() != nil || f.request != req || !uuidPattern.MatchString(f.namespaceID) || !reconciliationHash(f.fullScopeDigest) || !reconciliationHash(f.aggregateDigest) {
		return "", ErrStateBlocked
	}
	return f.aggregateDigest, nil
}

func removalAuthorityCovers(records []Receipt, checkoutID, checkoutRef string, _ removalHostChecker) bool {
	if hostedOpenRemovalBlocked(records, checkoutID) {
		return false
	}
	bindings, err := retainedHostBindings(records, checkoutID, checkoutRef)
	return err == nil && len(bindings) == 0
}

type removalBridgeCapture struct {
	ns       Namespace
	repo     Repository
	target   hostedOpenTarget
	revision string
	root     string
	bindings []hostRetainedBinding
}

// Capture uses existing validated registry/parent relations and physical read
// fences. It neither creates a namespace nor adopts an unregistered checkout.
func captureRemovalBridge(ctx context.Context, e Engine, source, operationID string, params RemoveParams) (removalBridgeCapture, error) {
	var zero removalBridgeCapture
	if ctx.Err() != nil || !uuidPattern.MatchString(operationID) || (params.Mode != "operator_quiescent" && params.Mode != "recover_leftover") || params.QuiescenceAck == nil || !params.QuiescenceAck.Confirmed || params.QuiescenceAck.CheckoutRef != params.CheckoutRef {
		return zero, ErrOperationConflict
	}
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return zero, err
	}
	raw, err := Discover(ctx, source)
	if err != nil || raw.Repository.ID != ns.RepoID || raw.Repository.CommonDir != ns.CommonDir {
		return zero, ErrStateBlocked
	}
	registry, _, records, _, err := readRegistryScope(ns)
	if err != nil {
		return zero, err
	}
	for _, record := range records {
		if record.OperationID == operationID {
			return zero, ErrOperationConflict
		}
	}
	if params.Mode == "recover_leftover" {
		return captureLeftoverRemovalBridge(ctx, e, ns, raw, registry, records, params)
	}
	checkout, code := selectCheckout(projectRegistry(raw, registry), params.CheckoutID, params.Path, "")
	if code != "" || checkout.CheckoutID == nil || checkout.CheckoutRef != params.CheckoutRef || checkout.Main || checkout.Bare || checkout.Prunable || checkout.Locked || !checkout.Available {
		return zero, ErrOperationConflict
	}
	var parentID string
	for _, entry := range registry.Entries {
		if entry.ID == *checkout.CheckoutID && entry.Path == checkout.Path && entry.CheckoutRef == checkout.CheckoutRef && !entry.Retired {
			parentID = entry.OperationID
		}
	}
	if parentID == "" {
		return zero, ErrOperationConflict
	}
	target, err := readHostedOpenTarget(ns, raw.Repository, parentID)
	if err != nil {
		return zero, err
	}
	if !reflect.DeepEqual(target.registry, registry) || !reflect.DeepEqual(target.records, records) || !removalParentEligible(target.parent) || target.parent.Intent.DataRoot != e.DataRoot || target.parent.Intent.StateRoot != e.StateRoot {
		return zero, ErrPlanChanged
	}
	bindings, err := retainedHostBindings(records, *checkout.CheckoutID, checkout.CheckoutRef)
	if err != nil {
		return zero, err
	}
	root, err := PathIdentity(checkout.Path)
	if err != nil {
		return zero, ErrStateBlocked
	}
	return removalBridgeCapture{ns, raw.Repository, target, raw.Revision, root, bindings}, nil
}

// Operator policy is local and exact-parameter-bound, not a host observation.
// A retained success or unresolved call cannot be cleared by acknowledgement.
func collectRemovalAuthority(ctx context.Context, e Engine, capture removalBridgeCapture, operationID string, params RemoveParams) (*frozenRemovalAuthority, error) {
	if ctx.Err() != nil || !removalAuthorityCovers(capture.target.records, capture.target.entry.ID, capture.target.entry.CheckoutRef, nil) || len(capture.bindings) != 0 {
		return nil, ErrStateBlocked
	}
	entry := capture.target.entry
	req := removalHostRequest{operationID, capture.ns.RepoID, entry.ID, entry.CheckoutRef}
	encoded, err := marshalState(params)
	if err != nil {
		return nil, err
	}
	_, intentHash, err := canonicalIntent(OriginalIntent{Action: "remove", SourceDir: capture.repo.SourceDir, DataRoot: e.DataRoot, StateRoot: e.StateRoot, Params: encoded})
	if err != nil {
		return nil, err
	}
	namespace, err := marshalState(capture.ns)
	if err != nil {
		return nil, err
	}
	fullScope := capture.target.recordScopeDigest
	if !reconciliationHash(fullScope) {
		return nil, ErrStateBlocked
	}
	parts := []string{"ygg.removal.operator-quiescent.v1", digest(string(namespace)), operationID, capture.ns.RepoID, entry.ID, entry.CheckoutRef, intentHash, digest("removal-root", capture.root), fullScope, capture.revision}
	if ctx.Err() != nil {
		return nil, ErrStateBlocked
	}
	return &frozenRemovalAuthority{request: req, namespaceID: capture.ns.ID, fullScopeDigest: fullScope, aggregateDigest: digest(parts...)}, nil
}

func (e Engine) reviewRemoval(ctx context.Context, source, operationID string, params RemoveParams) (protectedRemovalReview, error) {
	review, _, err := e.reviewRemovalAuthority(ctx, source, operationID, params)
	return review, err
}

func (e Engine) reviewRemovalAuthority(ctx context.Context, source, operationID string, params RemoveParams) (protectedRemovalReview, *frozenRemovalAuthority, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var zero protectedRemovalReview
	e, err := e.normalizedRoots()
	if err != nil {
		return zero, nil, err
	}
	before, err := captureRemovalBridge(ctx, e, source, operationID, params)
	if err != nil {
		return zero, nil, err
	}
	frozen, err := collectRemovalAuthority(ctx, e, before, operationID, params)
	if err != nil {
		return zero, nil, err
	}
	after, err := captureRemovalBridge(ctx, e, source, operationID, params)
	if err != nil || !reflect.DeepEqual(before, after) {
		return zero, nil, ErrPlanChanged
	}
	session := store.NewAttachmentSession(ctx)
	defer session.Close()
	review, err := collectProtectedRemoval(ctx, e, before.ns, before.repo, operationID, params, frozen, session, false)
	if err != nil {
		return zero, nil, err
	}
	after, err = captureRemovalBridge(ctx, e, source, operationID, params)
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(before, after) || review.TargetRootIdentity != before.root {
		return zero, nil, ErrPlanChanged
	}
	return review, frozen, nil
}

func (e Engine) applyRemoval(ctx context.Context, review protectedRemovalReview) (result protectedRemovalResult, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	canonical, hash, err := canonicalIntent(review.Intent)
	if err != nil || canonical.Action != "remove" || !uuidPattern.MatchString(review.Plan.OperationID) {
		return result, ErrOperationConflict
	}
	review.Intent = canonical
	e, err = e.normalizedRoots()
	if err != nil {
		return result, err
	}
	var owner *Owner
	release := func() error {
		if owner == nil {
			return nil
		}
		err := owner.Close()
		owner = nil
		return err
	}
	defer func() {
		if release() != nil {
			resultErr = ErrStateBlocked
		}
	}()
	owner, err = AcquireOwner(ctx, e, canonical.SourceDir, false)
	if err != nil {
		return result, err
	}
	historical := false
	err = owner.withOwner(func() error {
		r, _, err := NewLedger(owner).load(review.Plan.OperationID)
		if err == ErrOperationNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if r.Intent.Action != "remove" || r.Removal == nil || r.IntentDigest != hash {
			return ErrOperationConflict
		}
		historical = true
		return nil
	})
	if err != nil {
		return result, err
	}
	if historical {
		return NewLedger(owner).applyProtectedRemoval(ctx, review, nil)
	}
	if release() != nil {
		return result, ErrStateBlocked
	}
	var params RemoveParams
	if strictJSON(canonical.Params, &params) != nil {
		return result, ErrOperationConflict
	}
	fresh, frozen, err := e.reviewRemovalAuthority(ctx, canonical.SourceDir, review.Plan.OperationID, params)
	if err != nil {
		return result, err
	}
	if !reflect.DeepEqual(fresh, review) {
		return result, ErrPlanChanged
	}
	owner, err = AcquireOwner(ctx, e, canonical.SourceDir, false)
	if err != nil {
		return result, err
	}
	return NewLedger(owner).applyProtectedRemoval(ctx, review, frozen)
}
