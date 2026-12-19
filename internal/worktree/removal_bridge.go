package worktree

import (
	"context"
	"reflect"
	"runtime"
	"sort"
	"time"

	"yggdrasil/internal/store"
)

// Only collection outside lifecycle/private leases produces this local proof.
// It is deliberately neither a wire permission nor a synthetic host witness.
type frozenRemovalAuthority struct {
	request                  removalHostRequest
	namespaceID              string
	requiredBindingSetDigest string
	aggregateDigest          string
}

func (*frozenRemovalAuthority) CheckRemoval(context.Context, removalHostRequest) (removalHostWitness, error) {
	return removalHostWitness{}, ErrStateBlocked
}

func (f *frozenRemovalAuthority) check(ctx context.Context, req removalHostRequest) (string, error) {
	if f == nil || ctx.Err() != nil || f.request != req || !uuidPattern.MatchString(f.namespaceID) || !reconciliationHash(f.requiredBindingSetDigest) || !reconciliationHash(f.aggregateDigest) {
		return "", ErrStateBlocked
	}
	return f.aggregateDigest, nil
}

func removalBindingSetDigest(bindings []hostRetainedBinding) (string, error) {
	parts := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		encoded, err := marshalState(binding)
		if err != nil {
			return "", err
		}
		parts = append(parts, string(encoded))
	}
	sort.Strings(parts)
	return digest(append([]string{"ygg.removal.required-bindings.v1"}, parts...)...), nil
}

func removalAuthorityCovers(records []Receipt, checkoutID, checkoutRef string, host removalHostChecker) bool {
	if !hostedOpenRemovalBlocked(records, checkoutID) {
		return true // The separate host guard still requires a positive observation.
	}
	frozen, ok := host.(*frozenRemovalAuthority)
	if !ok || frozen == nil || frozen.request.CheckoutID != checkoutID || frozen.request.CheckoutRef != checkoutRef {
		return false
	}
	bindings, err := retainedHostBindings(records, checkoutID, checkoutRef)
	if err != nil || len(bindings) == 0 {
		return false
	}
	for _, binding := range bindings {
		if binding.Call.RepoID != frozen.request.RepoID || binding.Call.NamespaceID != frozen.namespaceID {
			return false
		}
	}
	hash, err := removalBindingSetDigest(bindings)
	return err == nil && hash == frozen.requiredBindingSetDigest && reconciliationHash(frozen.aggregateDigest)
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

// All adapter calls are synchronous and occur before a store session or owner
// exists. Each endpoint must attest its entire target topology at one revision.
func collectRemovalAuthority(ctx context.Context, e Engine, capture removalBridgeCapture, operationID string, params RemoveParams, catalog *hostCatalog) (*frozenRemovalAuthority, error) {
	if ctx.Err() != nil || catalog != nil && len(catalog.entries) > 128 {
		return nil, ErrStateBlocked
	}
	entry := capture.target.entry
	req := removalHostRequest{operationID, capture.ns.RepoID, entry.ID, entry.CheckoutRef}
	knownHash, err := removalBindingSetDigest(capture.bindings)
	if err != nil {
		return nil, err
	}
	for _, retained := range capture.bindings {
		if retained.Call.RootIdentityDigest != digest("hosted-open-root", capture.root) {
			return nil, ErrPlanChanged
		}
		if _, err := catalog.resolve(retained.Call.Destination); err != nil {
			return nil, err
		}
	}
	encoded, err := marshalState(params)
	if err != nil {
		return nil, err
	}
	_, intentHash, err := canonicalIntent(OriginalIntent{Action: "remove", SourceDir: capture.repo.SourceDir, DataRoot: e.DataRoot, StateRoot: e.StateRoot, Params: encoded})
	if err != nil {
		return nil, err
	}
	profiles, err := catalog.capabilities(ctx)
	if err != nil {
		return nil, ErrStateBlocked
	}
	namespace, err := marshalState(capture.ns)
	if err != nil {
		return nil, err
	}
	parts := []string{"ygg.removal.authority.v1", digest(string(namespace)), operationID, capture.ns.RepoID, entry.ID, entry.CheckoutRef, intentHash, digest("removal-root", capture.root), knownHash}
	for _, profile := range profiles {
		platform := false
		for _, supported := range profile.Platforms {
			platform = platform || supported == runtime.GOOS
		}
		if !platform {
			return nil, ErrStateBlocked
		}
		adapter, err := catalog.resolve(profile.Destination)
		if err != nil {
			return nil, err
		}
		var required []hostRetainedBinding
		for _, binding := range capture.bindings {
			if binding.Call.Destination == profile.Destination {
				if binding.Profile != profile.References {
					return nil, ErrPlanChanged
				}
				required = append(required, binding)
			}
		}
		if len(required) == 0 {
			required = []hostRetainedBinding{{Call: hostCall{Version: 1, NamespaceID: capture.ns.ID, RepoID: req.RepoID, OperationID: operationID, CheckoutID: req.CheckoutID, CheckoutRef: req.CheckoutRef, Destination: profile.Destination, IntentDigest: intentHash, RootIdentityDigest: digest("removal-root", capture.root)}, Profile: profile.References}}
		}
		endpointParts := make([]string, 0, len(required))
		revision := ""
		for _, retained := range required {
			unbound := retained.Binding == (hostBinding{})
			if ctx.Err() != nil || validateHostCall(retained.Call) != nil || retained.Call.NamespaceID != capture.ns.ID || retained.Call.RepoID != req.RepoID || retained.Call.CheckoutID != req.CheckoutID || retained.Call.CheckoutRef != req.CheckoutRef {
				return nil, ErrStateBlocked
			}
			binding, err := adapter.InspectBinding(ctx, hostBindingRequest{Call: retained.Call})
			if err != nil || ctx.Err() != nil || validateHostBindingObservation(binding, retained.Call, profile.References) != nil {
				return nil, ErrStateBlocked
			}
			if unbound && binding.State != "absent" || !unbound && (binding.State != "fresh" || binding.Binding == nil || *binding.Binding != retained.Binding) {
				return nil, ErrOperationBusy
			}
			if revision != "" && revision != binding.TopologyRevision {
				return nil, ErrPlanChanged
			}
			revision = binding.TopologyRevision
			request := hostRemovalRequest{Call: retained.Call, Binding: retained.Binding}
			observation, err := adapter.CheckRemoval(ctx, request)
			if err != nil || ctx.Err() != nil || validateHostRemovalObservation(observation, request, profile.References) != nil {
				return nil, ErrStateBlocked
			}
			count := len(required)
			state := "closed"
			if unbound {
				count, state = 0, "unbound"
			}
			if observation.State != state || observation.TopologyRevision != revision || observation.BindingCount != count || observation.ExtraTargets {
				return nil, ErrOperationBusy
			}
			proof, err := marshalState(struct {
				Expected hostRetainedBinding
				Binding  hostBindingObservation
				Removal  hostRemovalObservation
			}{retained, binding, observation})
			if err != nil {
				return nil, err
			}
			endpointParts = append(endpointParts, string(proof))
		}
		sort.Strings(endpointParts)
		profileData, err := marshalState(canonicalHostProfile(profile))
		if err != nil {
			return nil, err
		}
		parts = append(parts, string(profileData), digest(endpointParts...))
	}
	if ctx.Err() != nil {
		return nil, ErrStateBlocked
	}
	return &frozenRemovalAuthority{request: req, namespaceID: capture.ns.ID, requiredBindingSetDigest: knownHash, aggregateDigest: digest(parts...)}, nil
}

func (e Engine) reviewRemoval(ctx context.Context, source, operationID string, params RemoveParams, catalog *hostCatalog) (protectedRemovalReview, error) {
	review, _, err := e.reviewRemovalAuthority(ctx, source, operationID, params, catalog)
	return review, err
}

func (e Engine) reviewRemovalAuthority(ctx context.Context, source, operationID string, params RemoveParams, catalog *hostCatalog) (protectedRemovalReview, *frozenRemovalAuthority, error) {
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
	frozen, err := collectRemovalAuthority(ctx, e, before, operationID, params, catalog)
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

func (e Engine) applyRemoval(ctx context.Context, review protectedRemovalReview, catalog *hostCatalog) (result protectedRemovalResult, resultErr error) {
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
	fresh, frozen, err := e.reviewRemovalAuthority(ctx, canonical.SourceDir, review.Plan.OperationID, params, catalog)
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
