package worktree

import (
	"context"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"time"
	"yggdrasil/internal/store"
)

type hostedOpenResult struct {
	Receipt      *Receipt // Last confirmed durable publication.
	Historical   bool
	ObservedHost *hostPresentationReply // Independent of publication success.
}

type hostedOpenHooks struct {
	afterPrepared func(*Owner)
	beforeRelease func(*Owner)
	beforePresent func()
	afterPresent  func()
	beforeACK     func(*Owner)
}

func canonicalHostProfile(profile hostCapabilities) hostCapabilities {
	profile.Platforms = append([]string(nil), profile.Platforms...)
	profile.Modes = append([]string(nil), profile.Modes...)
	sort.Strings(profile.Platforms)
	sort.Strings(profile.Modes)
	return profile
}

// Metadata and Git observations only. No adapter is called here, so the same
// directed admission facts can be checked while lifecycle ownership is held.
func captureHostedOpenReview(ctx context.Context, e Engine, ns Namespace, repo Repository, operationID, checkoutID string, destination hostDestination, selections ...hostedOpenSelection) (hostedOpenReview, hostedOpenTarget, error) {
	var zero hostedOpenReview
	selection := hostedOpenSelection{Mode: "create"}
	if len(selections) > 1 {
		return zero, hostedOpenTarget{}, ErrOperationConflict
	}
	if len(selections) == 1 {
		selection = selections[0]
	}
	registry, _, records, _, err := readRegistryScope(ns)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	for _, r := range records {
		if r.OperationID == operationID {
			return zero, hostedOpenTarget{}, ErrOperationConflict
		}
	}
	raw, err := Discover(ctx, repo.SourceDir)
	if err != nil || raw.Repository != repo || ctx.Err() != nil {
		return zero, hostedOpenTarget{}, ErrStateBlocked
	}
	view := projectRegistry(raw, registry)
	checkout, code := selectCheckout(view, checkoutID, "", "")
	if code != "" || checkout.CheckoutID == nil || checkout.Bare || checkout.Prunable || !checkout.Available {
		return zero, hostedOpenTarget{}, ErrOperationConflict
	}
	var creationID string
	for _, entry := range registry.Entries {
		if entry.ID == checkoutID && entry.Path == checkout.Path && entry.CheckoutRef == checkout.CheckoutRef && !entry.Retired {
			creationID = checkoutOriginOperationID(entry)
		}
	}
	if creationID == "" || creationID == operationID {
		return zero, hostedOpenTarget{}, ErrOperationConflict
	}
	target, err := readHostedOpenTarget(ns, repo, creationID)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	p := hostedOpenParams{Version: 1, ParentOperationID: creationID, ParentIntentDigest: target.parent.IntentDigest, ParentPlanDigest: target.parent.Plan.Digest, RegistryID: registry.ID, CheckoutID: checkoutID, CheckoutRef: checkout.CheckoutRef, Destination: destination, Mode: selection.Mode, SourceHostedOperationID: selection.SourceHostedOperationID, RetryOfOperationID: selection.RetryOfOperationID, ReadyRetryOperationID: selection.ReadyRetryOperationID}
	if target.parent.Intent.Action == registerExistingAction {
		p.ParentKind = registerExistingAction
		registration := target.parent.ExistingRegistration
		root, rootErr := PathIdentity(checkout.Path)
		absence, absenceErr := store.ObserveUnconfigured(ctx, checkout.Path, e.DataRoot)
		if registration == nil || rootErr != nil || root != registration.RootIdentity || checkout.Main != registration.Main || absenceErr != nil || absence != registration.Unconfigured {
			return zero, hostedOpenTarget{}, ErrPlanChanged
		}
	} else if checkout.Main {
		return zero, hostedOpenTarget{}, ErrOperationConflict
	}
	p.CreateOrigin = selection.CreateOrigin
	p.RegistrationOrigin = selection.RegistrationOrigin
	if err := qualifyHostedSelection(&p, target.records); err != nil {
		return zero, hostedOpenTarget{}, err
	}
	if !reflect.DeepEqual(target.registry, registry) || target.entry.Retired || !hostedParentReadyWithRetry(target.parent, p, target.records) || target.parent.Intent.DataRoot != e.DataRoot || target.parent.Intent.StateRoot != e.StateRoot {
		return zero, hostedOpenTarget{}, ErrOperationConflict
	}
	if err := hostedOpenHistoryMode(target.records, checkoutID, destination, p.Mode, p.ExpectedBinding); err != nil {
		return zero, hostedOpenTarget{}, err
	}
	for _, other := range target.records {
		if !leftoverRecovered(other) && (other.PendingPhase == "git" || other.Status != "complete" && (overlapsPath(checkout.Path, other.Plan.Path) || checkout.Branch != "" && checkout.Branch == other.Plan.Branch)) {
			return zero, hostedOpenTarget{}, ErrOperationBusy
		}
	}
	root, err := PathIdentity(checkout.Path)
	if err != nil {
		return zero, hostedOpenTarget{}, ErrStateBlocked
	}
	continuity, err := hostedParentContinuity(target.parent)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	consent, err := marshalState(target.parent.AttachmentConsent)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	p.ConsentDigest = digest(string(consent))
	params, err := marshalState(p)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	intent, hash, err := canonicalIntent(OriginalIntent{Action: hostedOpenAction, SourceDir: repo.SourceDir, DataRoot: e.DataRoot, StateRoot: e.StateRoot, Params: params})
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	parentPath := filepath.Dir(checkout.Path)
	parentIdentity, err := PathIdentity(parentPath)
	if err != nil {
		return zero, hostedOpenTarget{}, ErrStateBlocked
	}
	plan := Plan{Version: Version, Action: hostedOpenAction, OperationID: operationID, OriginalIntentDigest: hash, RepoID: ns.RepoID, SourceDir: repo.SourceDir, InventoryRevision: view.Revision, Path: checkout.Path, CheckoutRef: checkout.CheckoutRef, Branch: checkout.Branch, BaseCommit: checkout.Head, ParentPath: parentPath, ParentIdentity: parentIdentity, Warnings: []string{"Explicit host presentation; no implicit provider or runtime stop authority", "A lost host reply may still complete; no automatic re-presentation"}}
	plan.Digest, err = planDigest(plan)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	evidence := hostedOpenEvidence{Version: 1, ParentRevision: target.parent.Revision, ParentIdentityDigest: digest("hosted-open-parent", target.parentFile.Identity), ParentReceiptDigest: digest(string(target.parentFile.Data)), ParentContinuityDigest: continuity, ReviewScopeDigest: target.recordScopeDigest, RootIdentityDigest: digest("hosted-open-root", root)}
	// Bind and validate original public choices before origin admission, including
	// every apply recapture. An internal originless request remains distinguishable.
	review, err := bindPublicHostedIntent(hostedOpenReview{Intent: intent, Plan: plan, Evidence: evidence}, selection.Public)
	if err != nil {
		return zero, hostedOpenTarget{}, err
	}
	p, err = decodeHostedOpenParams(review.Intent)
	if err != nil || qualifyCreatePresentationOrigin(operationID, p, target.parent, target.records) != nil || qualifyRegistrationPresentation(operationID, p, target.parent, target.records) != nil {
		return zero, hostedOpenTarget{}, ErrOperationConflict
	}
	return review, target, nil
}

func hostQualification(ctx context.Context, catalog *hostCatalog, review hostedOpenReview, ns Namespace) (hostAdapter, hostedOpenEvidence, error) {
	p, err := decodeHostedOpenParams(review.Intent)
	if err != nil {
		return nil, hostedOpenEvidence{}, err
	}
	adapter, err := catalog.resolve(p.Destination)
	if err != nil {
		return nil, hostedOpenEvidence{}, err
	}
	profile, err := adapter.Capabilities(ctx, p.Destination)
	if err != nil || ctx.Err() != nil || validateHostCapabilities(profile, p.Destination) != nil {
		return nil, hostedOpenEvidence{}, ErrStateBlocked
	}
	profile = canonicalHostProfile(profile)
	if !hostModeSupported(profile, p.Mode) || p.ExpectedBinding != nil && validateHostBinding(*p.ExpectedBinding, p.Destination, profile.References) != nil {
		return nil, hostedOpenEvidence{}, ErrStateBlocked
	}
	platform := false
	for _, supported := range profile.Platforms {
		platform = platform || supported == runtime.GOOS
	}
	if !platform {
		return nil, hostedOpenEvidence{}, ErrStateBlocked
	}
	evidence := review.Evidence
	evidence.Profile = profile
	r := Receipt{NamespaceID: ns.ID, RepoID: ns.RepoID, OperationID: review.Plan.OperationID, Intent: review.Intent, IntentDigest: review.Plan.OriginalIntentDigest, HostedOpen: &evidence}
	call, err := hostedOpenCall(r)
	if err != nil || !hostPresentationResultFits(call, profile.References) {
		return nil, hostedOpenEvidence{}, ErrCapacityExceeded
	}
	observation, err := adapter.InspectBinding(ctx, hostBindingRequest{Call: call})
	if err != nil || ctx.Err() != nil || validateHostBindingObservation(observation, call, profile.References) != nil {
		return nil, hostedOpenEvidence{}, ErrOperationBusy
	}
	if p.Mode == "create" && observation.State != "absent" || p.Mode == "reuse" && (observation.State != "fresh" || observation.Binding == nil || p.ExpectedBinding == nil || *observation.Binding != *p.ExpectedBinding) {
		return nil, hostedOpenEvidence{}, ErrOperationBusy
	}
	encoded, err := marshalState(observation)
	if err != nil {
		return nil, hostedOpenEvidence{}, err
	}
	evidence.TopologyRevision, evidence.BindingObservationDigest = observation.TopologyRevision, digest("hosted-open-binding", string(encoded))
	return adapter, evidence, nil
}

// Unexported preview: no lifecycle lock or metadata writes, no implicit catalog.
// All provider calls occur outside lifecycle/private-store ownership.
func (e Engine) reviewHostedOpen(ctx context.Context, source, operationID, checkoutID string, destination hostDestination, catalog *hostCatalog) (hostedOpenReview, error) {
	return e.reviewHostedSelection(ctx, source, operationID, checkoutID, destination, catalog, hostedOpenSelection{Mode: "create"})
}

func (e Engine) reviewHostedReuse(ctx context.Context, source, operationID, checkoutID string, destination hostDestination, catalog *hostCatalog, sourceOpID string) (hostedOpenReview, error) {
	return e.reviewHostedSelection(ctx, source, operationID, checkoutID, destination, catalog, hostedOpenSelection{Mode: "reuse", SourceHostedOperationID: sourceOpID})
}

func (e Engine) reviewHostedSelection(ctx context.Context, source, operationID, checkoutID string, destination hostDestination, catalog *hostCatalog, selection hostedOpenSelection) (hostedOpenReview, error) {
	return e.reviewHostedSelectionWithPublic(ctx, source, operationID, checkoutID, destination, catalog, selection, nil)
}

func (e Engine) reviewHostedSelectionWithPublic(ctx context.Context, source, operationID, checkoutID string, destination hostDestination, catalog *hostCatalog, selection hostedOpenSelection, original *publicHostedIntent) (hostedOpenReview, error) {
	if !uuidPattern.MatchString(operationID) || !uuidPattern.MatchString(checkoutID) || !validHostDestination(destination) {
		return hostedOpenReview{}, ErrOperationConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	e, err := e.normalizedRoots()
	if err != nil {
		return hostedOpenReview{}, err
	}
	ns, err := ObserveNamespace(ctx, e, source)
	if err != nil {
		return hostedOpenReview{}, err
	}
	raw, err := Discover(ctx, source)
	if err != nil {
		return hostedOpenReview{}, ErrStateBlocked
	}
	selection.Public = original
	review, _, err := captureHostedOpenReview(ctx, e, ns, raw.Repository, operationID, checkoutID, destination, selection)
	if err != nil {
		return hostedOpenReview{}, err
	}
	_, evidence, err := hostQualification(ctx, catalog, review, ns)
	if err != nil {
		return hostedOpenReview{}, err
	}
	again, err := ObserveNamespace(ctx, e, source)
	if err != nil || again != ns {
		return hostedOpenReview{}, ErrStateBlocked
	}
	current, _, err := captureHostedOpenReview(ctx, e, ns, raw.Repository, operationID, checkoutID, destination, selection)
	if err != nil || !reflect.DeepEqual(current, review) {
		return hostedOpenReview{}, ErrPlanChanged
	}
	review.Evidence = evidence
	return review, nil
}

func (e Engine) applyHostedOpen(ctx context.Context, review hostedOpenReview, catalog *hostCatalog) (hostedOpenResult, error) {
	return e.applyHostedOpenWithHooks(ctx, review, catalog, hostedOpenHooks{})
}

func (e Engine) applyHostedOpenWithHooks(ctx context.Context, review hostedOpenReview, catalog *hostCatalog, hooks hostedOpenHooks) (result hostedOpenResult, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	canonical, hash, err := canonicalIntent(review.Intent)
	if err != nil || canonical.Action != hostedOpenAction || !uuidPattern.MatchString(review.Plan.OperationID) {
		return result, ErrOperationConflict
	}
	review.Intent = canonical
	p, err := decodeHostedOpenParams(canonical)
	if err != nil {
		return result, err
	}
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
		if err := release(); err != nil {
			resultErr = ErrStateBlocked
		}
	}()
	owner, err = AcquireOwner(ctx, e, canonical.SourceDir, false)
	if err != nil {
		return result, err
	}
	var ns Namespace
	err = owner.withOwner(func() error {
		r, _, lookupErr := NewLedger(owner).load(review.Plan.OperationID)
		if lookupErr == nil {
			if r.Intent.Action != hostedOpenAction || r.IntentDigest != hash {
				return ErrOperationConflict
			}
			if _, _, _, _, err := readRegistryScope(owner.ns); err != nil {
				return err
			}
			result.Receipt, result.Historical = &r, true
			return nil
		}
		if lookupErr != ErrOperationNotFound {
			return lookupErr
		}
		ns = owner.ns
		current, _, err := captureHostedOpenReview(ctx, e, ns, owner.repo, review.Plan.OperationID, p.CheckoutID, p.Destination, hostedSelectionFromParams(p))
		if err != nil {
			return err
		}
		current.Evidence.Profile = review.Evidence.Profile
		current.Evidence.TopologyRevision = review.Evidence.TopologyRevision
		current.Evidence.BindingObservationDigest = review.Evidence.BindingObservationDigest
		if !reflect.DeepEqual(current, review) || review.Evidence.Result != nil {
			return ErrPlanChanged
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	if err := release(); err != nil {
		return result, ErrStateBlocked
	}
	if result.Historical {
		return result, nil
	}
	// Capability and binding IPC also run outside the common owner lease.
	adapter, evidence, err := hostQualification(ctx, catalog, review, ns)
	if err != nil {
		return result, err
	}
	if !reflect.DeepEqual(evidence, review.Evidence) {
		return result, ErrPlanChanged
	}
	owner, err = AcquireOwner(ctx, e, canonical.SourceDir, false)
	if err != nil {
		return result, err
	}
	var ticket hostedOpenTicket
	var request hostPresentRequest
	var invocationRepo Repository
	err = owner.withOwner(func() error {
		if owner.ns != ns {
			return ErrStateBlocked
		}
		current, target, err := captureHostedOpenReview(ctx, e, ns, owner.repo, review.Plan.OperationID, p.CheckoutID, p.Destination, hostedSelectionFromParams(p))
		if err != nil {
			return err
		}
		current.Evidence = evidence
		if !reflect.DeepEqual(current, review) {
			return ErrPlanChanged
		}
		ledger := NewLedger(owner)
		prepared, file, err := ledger.prepareHostedOpenLocked(review, target.parent)
		if err != nil {
			return err
		}
		result.Receipt = &prepared
		if hooks.afterPrepared != nil {
			hooks.afterPrepared(owner)
		}
		pendingTicket, pending, err := ledger.beginHostedOpenLocked(prepared, file)
		if err != nil {
			return err
		}
		ticket, result.Receipt = pendingTicket, &pending
		call, err := hostedOpenCall(pending)
		if err != nil {
			return err
		}
		request = hostPresentRequest{Call: call, Path: pending.Plan.Path, Mode: p.Mode, ExpectedTopologyRevision: pending.HostedOpen.TopologyRevision, ExpectedBinding: p.ExpectedBinding}
		if p.ExpectedBinding != nil {
			binding := *p.ExpectedBinding
			request.ExpectedBinding = &binding
		}
		invocationRepo = owner.repo
		return validateHostPresentRequest(request)
	})
	if err != nil {
		return result, err
	}
	if hooks.beforeRelease != nil {
		hooks.beforeRelease(owner)
	}
	if err := release(); err != nil {
		return result, ErrStateBlocked // Pending is durable, but Present was not invoked.
	}
	if hooks.beforePresent != nil {
		hooks.beforePresent()
	}
	if ctx.Err() != nil {
		return result, ErrStateBlocked
	}
	if err := qualifyHostedInvocation(ctx, invocationRepo, ticket, request); err != nil {
		return result, err // No Present; the durable pending fence is retained.
	}
	observed, callErr := adapter.Present(ctx, request)
	code := ""
	if ctx.Err() != nil {
		code = "host_call_canceled"
	} else if callErr != nil {
		code = "host_call_failed"
	} else if validateHostedReply(observed, request.Call, evidence.Profile.References, p) != nil {
		code = "host_reply_invalid"
	}
	if code != "" {
		observed = hostPresentationReply{Version: 1, Call: request.Call, Outcome: "unknown", Effect: "unknown"}
	} else if observed.Outcome == "failed" {
		code = "host_failed"
	} else if observed.Outcome == "unknown" {
		code = "host_unknown"
	}
	// Copy the validated bounded reply before retaining producer-owned pointers.
	data, err := marshalState(observed)
	var frozen hostPresentationReply
	if err != nil || strictJSON(data, &frozen) != nil {
		return result, ErrStateBlocked
	}
	observed = frozen
	result.ObservedHost = &observed
	if hooks.afterPresent != nil {
		hooks.afterPresent()
	}
	if ctx.Err() != nil {
		return result, ErrStateBlocked // No detached ACK worker or fresh deadline.
	}
	owner, err = AcquireOwner(ctx, e, canonical.SourceDir, false)
	if err != nil {
		return result, err
	}
	if hooks.beforeACK != nil {
		hooks.beforeACK(owner)
	}
	err = owner.withOwner(func() error {
		// Directed continuation, not a freshly blessed whole-ledger hash. Valid
		// parent observations and unrelated checkout progress may coexist.
		fresh, err := Discover(ctx, owner.repo.SourceDir)
		if err != nil || ctx.Err() != nil {
			return ErrStateBlocked
		}
		found := false
		for _, c := range fresh.Checkouts {
			if c.Path == request.Path && c.CheckoutRef == request.Call.CheckoutRef && c.Available && (!c.Main || ticket.Entry.OriginKind == registerExistingAction) && !c.Bare && !c.Prunable {
				root, err := PathIdentity(c.Path)
				if err == nil && digest("hosted-open-root", root) == request.Call.RootIdentityDigest {
					found = true
				}
			}
		}
		if !found {
			return ErrPlanChanged
		}
		final, err := NewLedger(owner).finishHostedOpenLocked(ticket, observed, code)
		if err == nil {
			result.Receipt = &final
		}
		return err
	})
	if err != nil {
		return result, err
	}
	if err := release(); err != nil {
		return result, ErrStateBlocked
	}
	return result, nil
}

// Final lease-free directed fence. This refuses observable target or pending
// changes before the external effect, without claiming exclusion after it.
func qualifyHostedInvocation(ctx context.Context, repo Repository, ticket hostedOpenTicket, request hostPresentRequest) error {
	ns, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(ticket.Namespace.Root)}, repo)
	if err != nil || ns != ticket.Namespace || !sameStateFile(manifest, ticket.Manifest) || !sameStateFile(pin, ticket.Pin) {
		return ErrStateBlocked
	}
	file, err := readNamespaceReceipt(ns, ticket.Worker.OperationID)
	if err != nil || !sameStateFile(file, ticket.PendingFile) {
		return ErrStaleReceipt
	}
	r, err := decodeReceipt(ns, ticket.Worker.OperationID, file)
	if err != nil || r.Revision != ticket.Worker.Revision || r.WorkerEpoch != ticket.Worker.OriginEpoch || r.Status != "applying" || r.PendingPhase != "presentation" || file.Identity != ticket.Worker.ReceiptIdentity || digest(string(file.Data)) != ticket.Worker.ReceiptDigest {
		return ErrStaleReceipt
	}
	reg, _, _, _, err := readRegistryScope(ns)
	if err != nil {
		return err
	}
	found := false
	for _, entry := range reg.Entries {
		if entry == ticket.Entry && !entry.Retired {
			found = true
		}
	}
	if !found {
		return ErrPlanChanged
	}
	fresh, err := Discover(ctx, repo.SourceDir)
	if err != nil || fresh.Repository != repo || ctx.Err() != nil {
		return ErrStateBlocked
	}
	found = false
	for _, c := range fresh.Checkouts {
		if c.Path == request.Path && c.CheckoutRef == request.Call.CheckoutRef && c.Available && (!c.Main || ticket.Entry.OriginKind == registerExistingAction) && !c.Bare && !c.Prunable {
			root, err := PathIdentity(c.Path)
			if err == nil && digest("hosted-open-root", root) == request.Call.RootIdentityDigest {
				found = true
			}
		}
	}
	again, err := readNamespaceReceipt(ns, ticket.Worker.OperationID)
	if !found || err != nil || !sameStateFile(file, again) {
		return ErrPlanChanged
	}
	return nil
}
