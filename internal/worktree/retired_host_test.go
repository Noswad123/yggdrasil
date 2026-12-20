//go:build linux || darwin

package worktree

import (
	"path/filepath"
	"reflect"
	"testing"
)

func retiredPresentation() *PresentationParams {
	return &PresentationParams{AdapterID: hostStateDest.AdapterID, EndpointID: hostStateDest.EndpointID, HostInstance: hostStateDest.HostInstance, Mode: "create"}
}

func TestRetiredPresentationNewRequestsRefuseWithoutEffects(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	requests := []Request{
		checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "never-created"), Presentation: retiredPresentation()}),
		checkpointRequest(t, root, "open", OpenParams{Path: root, Presentation: retiredPresentation()}),
		checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "host"}),
		checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "host"}),
	}
	before := removalAdmissionSnapshot(t, root, storage)
	for _, req := range requests {
		req.OperationID = checkpointOperationID
		if req.Action == "operation.retry" || req.Action == "operation.reconcile" {
			req.AttemptID = publicAttemptID
		}
		for _, apply := range []bool{false, true} {
			req.Apply = apply
			got := e.Handle(fixtureContext(t), req)
			if got.Error == nil || got.Error.Code != "action_unavailable" || got.Disposition != "refused" || got.Receipt != nil || got.PresentationReceipt != nil || got.Plan != nil {
				t.Fatalf("retired %s apply=%v admitted effects: %+v", req.Action, apply, got)
			}
		}
	}
	capabilities := e.Handle(fixtureContext(t), checkpointRequest(t, root, "capabilities", struct{}{}))
	if capabilities.Error != nil || capabilities.Capabilities == nil || len(capabilities.Capabilities.PresentationAdapters) != 0 {
		t.Fatal("retired adapters advertised", capabilities)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, storage))
	createAbsent(t, e.StateRoot, e.DataRoot, filepath.Join(root, ".git", ownerPinName), filepath.Join(root, ".git", ownerLockName))
}

func TestRetiredHostStagesCannotAdmitSavedPlans(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	choices := OpenParams{CheckoutID: parent.CheckoutID, Presentation: retiredPresentation()}
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", func(p *hostedOpenParams) {
		p.Public = &publicHostedIntent{Action: "open", Params: choices}
	})
	registration := retiredRegistration(t, l, parent, false)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	review := hostedOpenReview{Intent: r.Intent, Plan: r.Plan, Evidence: *r.HostedOpen}
	open := checkpointRequest(t, root, "open", choices)
	open.OperationID = r.OperationID
	openApply := publicSavedApply(t, publicPlanReply(open, review.Plan, publicPlanEvidence{Open: &choices, Hosted: &review}))
	retry := checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "host"})
	retry.OperationID, retry.AttemptID = parent.OperationID, hostedExecID
	retryApply := publicSavedApply(t, publicPlanReply(retry, review.Plan, publicPlanEvidence{AttemptID: retry.AttemptID, Retry: &RetryParams{Stage: "host"}, Hosted: &review}))
	recovery := retiredRecoveryReview(t, r, hostedExecObservationID)
	reconcile := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "host"})
	reconcile.OperationID, reconcile.AttemptID = r.OperationID, recovery.AttemptID
	reconcileApply := publicSavedApply(t, publicPlanReply(reconcile, r.Plan, publicPlanEvidence{AttemptID: reconcile.AttemptID, Reconcile: &ReconcileParams{Mode: "host"}, HostRecovery: &recovery}))
	p, err := decodeExistingRegistrationParams(registration.Intent)
	if err != nil {
		t.Fatal(err)
	}
	registrationReview := existingRegistrationReview{Intent: registration.Intent, Plan: registration.Plan, Evidence: *registration.ExistingRegistration, NamespaceID: registration.NamespaceID, ScopeDigest: digest("saved-registration-scope")}
	registrationReview.Plan.OperationID = publicRemoveID
	registrationReview.Plan.Digest, err = planDigest(registrationReview.Plan)
	if err != nil {
		t.Fatal(err)
	}
	register := checkpointRequest(t, root, "open", p.OriginalOpen)
	register.OperationID = publicRemoveID
	registerApply := publicSavedApply(t, publicPlanReply(register, registrationReview.Plan, publicPlanEvidence{Open: &p.OriginalOpen, Registration: &registrationReview}))
	createChoices := CreateParams{BranchMode: "new", Path: filepath.Join(filepath.Dir(e.StateRoot), "retired-saved-create"), Presentation: retiredPresentation()}
	create := checkpointRequest(t, root, "create", createChoices)
	create.OperationID = publicRemoveID
	_, hash, err := e.originalIntent(create, createChoices)
	if err != nil {
		t.Fatal(err)
	}
	createPlan := parent.Plan
	createPlan.OperationID, createPlan.Path, createPlan.OriginalIntentDigest = create.OperationID, createChoices.Path, hash
	createPlan.Digest, err = planDigest(createPlan)
	if err != nil {
		t.Fatal(err)
	}
	createApply := publicSavedApply(t, publicPlanReply(create, createPlan, publicPlanEvidence{Create: &createChoices, InternalDigest: createPlan.Digest}))
	before := removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path)
	for _, req := range []Request{openApply, retryApply, reconcileApply, registerApply, createApply} {
		if _, err := validatePublicPlan(req); err != nil {
			t.Fatal("saved historical shape is not independently valid", err)
		}
		got := e.Handle(fixtureContext(t), req)
		if got.Error == nil || got.Error.Code != "action_unavailable" || got.Receipt != nil || got.PresentationReceipt != nil {
			t.Fatalf("saved %s revived retired admission: %+v", req.Action, got)
		}
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path))
	createAbsent(t, createChoices.Path)
}

func TestRetiredHostExactReplayIsHistoricalOnly(t *testing.T) {
	for _, state := range []string{"prepared", "applying", "unknown", "failed", "succeeded"} {
		t.Run(state, func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, false)
			l := reconciliationAcquire(t, root, e)
			choices := OpenParams{CheckoutID: parent.CheckoutID, Presentation: retiredPresentation()}
			r := retiredHostReceipt(t, l, parent, hostedExecID, state, func(p *hostedOpenParams) { p.Public = &publicHostedIntent{Action: "open", Params: choices} })
			retiredHostSave(t, l, r)
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			req := checkpointRequest(t, root, "open", choices)
			req.OperationID = r.OperationID
			before := removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path)
			for _, apply := range []bool{false, true} {
				req.Apply = apply
				got := e.Handle(fixtureContext(t), req)
				if !got.Historical || !reflect.DeepEqual(got.Receipt, &r) || got.Plan != nil {
					t.Fatalf("exact replay resumed or lost %s history: %+v", state, got)
				}
				if state == "succeeded" && got.Error != nil || state == "unknown" && got.Disposition != "unknown" {
					t.Fatalf("history changed known/unknown evidence: %+v", got)
				}
			}
			for _, change := range []OpenParams{{Path: parent.Plan.Path, Presentation: retiredPresentation()}, {CheckoutID: parent.CheckoutID}, {CheckoutID: parent.CheckoutID, Presentation: &PresentationParams{AdapterID: "changed", EndpointID: hostStateDest.EndpointID, HostInstance: hostStateDest.HostInstance, Mode: "create"}}} {
				bad := checkpointRequest(t, root, "open", change)
				bad.OperationID, bad.Apply = r.OperationID, true
				if got := e.Handle(fixtureContext(t), bad); got.Error == nil || got.Historical {
					t.Fatal("changed or omitted original choices replayed", got)
				}
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path))
		})
	}
}

func TestRetiredHistoryStillConsumesReservations(t *testing.T) {
	for _, state := range []string{"prepared", "applying", "unknown", "failed", "succeeded"} {
		root, e, parent := hostedStateFixture(t, false)
		l := reconciliationAcquire(t, root, e)
		r := retiredHostReceipt(t, l, parent, hostedExecID, state, nil)
		retiredHostSave(t, l, r)
		if err := l.owner.withOwner(func() error {
			records, err := l.all()
			if err != nil {
				return err
			}
			l.limits.records = 2
			if err := l.capacity(records); err != ErrCapacityExceeded {
				t.Fatalf("retired %s released its record reservation: %v", state, err)
			}
			l.limits.records = MaxReceiptRecords
			l.limits.active = 1
			if err := l.capacity(records); (err == ErrCapacityExceeded) != (state != "failed" && state != "succeeded") {
				t.Fatalf("retired %s lost its active reservation: %v", state, err)
			}
			l.limits.active = MaxActiveRecords
			overhead := int64(len(l.owner.manifest.Data) + len(l.owner.pin.Data) + len(l.owner.lock.Data) + MaxRegistryBytes + maxPlacementPreferencesBytes + MaxUIPreferencesBytes)
			l.limits.totalBytes = overhead + int64(len(records)+1)*MaxReceiptBytes - 1
			if err := l.capacity(records); err != ErrCapacityExceeded {
				t.Fatalf("retired %s lost its full metadata-byte reservation: %v", state, err)
			}
			l.limits.totalBytes = MaxLifecycleMetadata
			active := 0
			if state != "failed" && state != "succeeded" {
				active = 1
			}
			l.limits.activeBytes = int64(active+1)*MaxReceiptBytes - 1
			if err := l.capacity(records); err != ErrCapacityExceeded {
				t.Fatalf("retired %s lost its active-byte reservation: %v", state, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRetiredHostRetryReplayCannotMasqueradeAsOpen(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	choices := OpenParams{CheckoutID: parent.CheckoutID, Presentation: retiredPresentation()}
	failed := retiredHostReceipt(t, l, parent, hostedExecID, "failed", func(p *hostedOpenParams) { p.Public = &publicHostedIntent{Action: "open", Params: choices} })
	retiredHostSave(t, l, failed)
	hash, err := hostedParentContinuity(failed)
	if err != nil {
		t.Fatal(err)
	}
	retry := retiredHostReceipt(t, l, parent, hostedExecNextID, "succeeded", func(p *hostedOpenParams) { p.RetryOfOperationID, p.RetryOfDigest = failed.OperationID, hash })
	retiredHostSave(t, l, retry)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	req := checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "host"})
	req.OperationID, req.AttemptID = failed.OperationID, retry.OperationID
	review := hostedOpenReview{Intent: retry.Intent, Plan: retry.Plan, Evidence: *retry.HostedOpen}
	review.Evidence.Result, review.Evidence.Reconciliation = nil, nil
	apply := publicSavedApply(t, publicPlanReply(req, review.Plan, publicPlanEvidence{AttemptID: req.AttemptID, Retry: &RetryParams{Stage: "host"}, Hosted: &review}))
	before := removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path)
	for _, request := range []Request{req, apply} {
		got := e.Handle(fixtureContext(t), request)
		if got.Error != nil || !got.Historical || !reflect.DeepEqual(got.Receipt, &retry) {
			t.Fatal("retained host retry did not replay its own attempt", got)
		}
	}
	masquerade := checkpointRequest(t, root, "open", choices)
	masquerade.OperationID, masquerade.Apply = retry.OperationID, true
	if got := e.Handle(fixtureContext(t), masquerade); got.Error == nil || got.Historical {
		t.Fatal("host retry replayed as a normal open", got)
	}
	masquerade = req
	masquerade.OperationID, masquerade.AttemptID, masquerade.Apply = parent.OperationID, failed.OperationID, true
	if got := e.Handle(fixtureContext(t), masquerade); got.Error == nil || got.Historical {
		t.Fatal("normal open replayed as a host retry", got)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path))
}
