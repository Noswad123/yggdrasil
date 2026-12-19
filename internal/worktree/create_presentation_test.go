//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func combinedPresentationAdapter(t *testing.T, e *Engine, root string) (*hostedExecAdapter, *PresentationParams, *int) {
	t.Helper()
	d := hostDestination{"synthetic", "combined", "instance-v1"}
	a := &hostedExecAdapter{}
	presents := new(int)
	unlocked := func() {
		t.Helper()
		createAbsent(t, filepath.Join(root, ".git", "yggdrasil-worktree.lock"), filepath.Join(root, ".git", managedHookLockName))
	}
	a.caps = func(_ context.Context, destination hostDestination) (hostCapabilities, error) {
		unlocked()
		return hostCapabilities{Version: 1, Destination: destination, Platforms: []string{runtime.GOOS}, Modes: []string{"create"}, References: hostReferenceProfile{Workspace: true, RuntimeGeneration: true}}, nil
	}
	a.binding = func(_ context.Context, r hostBindingRequest) (hostBindingObservation, error) {
		unlocked()
		return hostBindingObservation{Version: 1, Call: r.Call, State: "absent", TopologyRevision: "topology-v1"}, nil
	}
	a.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		unlocked()
		*presents++
		pending, err := InspectOperation(ctx, *e, root, r.Call.OperationID)
		if err != nil || pending.PendingPhase != "presentation" || pending.Status != "applying" || pending.Phases.Presentation.State != "unknown" {
			t.Fatal("presentation preceded durable pending", err)
		}
		p, err := decodeHostedOpenParams(pending.Intent)
		if err != nil || p.CreateOrigin == nil {
			t.Fatal("combined child lost typed origin", err)
		}
		parent, err := InspectOperation(ctx, *e, root, p.ParentOperationID)
		if err != nil || !hostedOpenParentReady(parent) || parent.Phases.Presentation.State != "not_attempted" {
			t.Fatal("presentation ran before healthy create completion", err)
		}
		createAbsent(t, filepath.Join(e.DataRoot, parent.RepoID, "lock"))
		return hostedExecSuccess(r), nil
	}
	a.presentation = func(context.Context, hostPresentationRequest) (hostPresentationObservation, error) {
		t.Fatal("automatic host inspection")
		return hostPresentationObservation{}, ErrStateBlocked
	}
	a.removal = func(context.Context, hostRemovalRequest) (hostRemovalObservation, error) {
		t.Fatal("unexpected removal call")
		return hostRemovalObservation{}, ErrStateBlocked
	}
	var err error
	e.hosts, err = newHostCatalog([]hostEndpoint{{Destination: d, Adapter: a}})
	if err != nil {
		t.Fatal(err)
	}
	return a, &PresentationParams{AdapterID: d.AdapterID, EndpointID: d.EndpointID, HostInstance: d.HostInstance, Mode: "create"}, presents
}

func combinedInternalApply(t *testing.T, req Request) Request {
	t.Helper()
	v, err := validatePublicPlan(req)
	if err != nil {
		t.Fatal(err)
	}
	plan := *req.Plan
	plan.Evidence, plan.Digest = nil, v.InternalDigest
	req.Plan = &plan
	req.Expected = &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}
	return req
}

func TestCreatePresentationSavedPlanReplayAndInspect(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	_, presentation, presents := combinedPresentationAdapter(t, &e, root)
	p := CreateParams{BranchMode: "new", Path: filepath.Join(storage, "combined"), Presentation: presentation}
	req := checkpointRequest(t, root, "create", p)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	preview := e.Handle(fixtureContext(t), req)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	apply := publicSavedApply(t, preview)
	if !bytes.Equal(apply.Params, req.Params) {
		t.Fatal("saved plan changed original presentation choices")
	}
	r := e.Handle(fixtureContext(t), apply)
	if r.Error != nil || r.Disposition != "succeeded" || r.Receipt == nil || r.PresentationReceipt == nil || r.Phases.Git.State != "succeeded" || r.Phases.Presentation.State != "succeeded" || *presents != 1 {
		t.Fatalf("combined create failed: %+v", r)
	}
	if r.Receipt.Phases.Presentation.State != "not_attempted" || r.PresentationReceipt.Phases.Git.State != "not_attempted" || r.PresentationReceipt.OperationID != createPresentationID(req.OperationID) {
		t.Fatal("stage evidence was collapsed into the create receipt")
	}
	var retained CreateParams
	if strictJSON(r.Receipt.Intent.Params, &retained) != nil || !reflect.DeepEqual(retained, p) {
		t.Fatal("create did not retain complete original intent")
	}
	encoded, err := json.Marshal(r)
	if err != nil || len(encoded) >= MaxResponseBytes {
		t.Fatal("composed result exceeded response budget", err)
	}
	e.hosts = nil
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance")
	apply.Plan, apply.Expected = nil, nil
	replay := e.Handle(fixtureContext(t), apply)
	if !replay.Historical || replay.Error != nil || !reflect.DeepEqual(replay.Receipt, r.Receipt) || !reflect.DeepEqual(replay.PresentationReceipt, r.PresentationReceipt) || *presents != 1 {
		t.Fatal("historical create consulted unavailable adapter or resumed", replay.Error)
	}
	previewReplay := e.Handle(fixtureContext(t), req)
	if !previewReplay.Historical || previewReplay.Error != nil || !reflect.DeepEqual(previewReplay.PresentationReceipt, r.PresentationReceipt) {
		t.Fatal("known combined preview called unavailable adapter", previewReplay.Error)
	}
	inspect := checkpointRequest(t, root, "operation.inspect", InspectParams{OperationID: req.OperationID})
	inspect.OperationID = ""
	observed := e.Handle(fixtureContext(t), inspect)
	if !observed.Historical || observed.Error != nil || !reflect.DeepEqual(observed.PresentationReceipt, r.PresentationReceipt) || observed.Phases.Presentation.State != "succeeded" {
		t.Fatal("inspect did not compose retained stage evidence", observed.Error)
	}
	p.Presentation = &PresentationParams{AdapterID: "changed", EndpointID: "combined", HostInstance: "instance-v1", Mode: "create"}
	apply.Params, _ = json.Marshal(p)
	checkpointError(t, e.Handle(fixtureContext(t), apply), "operation_conflict")
}

func TestCreatePresentationPreflightRefusesBeforeGit(t *testing.T) {
	for _, mode := range []string{"unavailable", "unsupported", "reuse", "changed-after-preview"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			a, presentation, presents := combinedPresentationAdapter(t, &e, root)
			req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "refused"), Presentation: presentation})
			if mode == "changed-after-preview" {
				req = publicSavedApply(t, e.Handle(fixtureContext(t), req))
			}
			switch mode {
			case "unavailable", "changed-after-preview":
				a.caps = func(context.Context, hostDestination) (hostCapabilities, error) {
					return hostCapabilities{}, ErrStateBlocked
				}
			case "unsupported":
				caps := a.caps
				a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
					c, err := caps(ctx, d)
					c.Modes = []string{"reuse"}
					return c, err
				}
			case "reuse":
				presentation.Mode = "reuse"
				req.Params, _ = json.Marshal(CreateParams{BranchMode: "new", Presentation: presentation})
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			r := e.Handle(fixtureContext(t), req)
			if r.Error == nil || r.Disposition != "refused" || r.Receipt != nil || *presents != 0 {
				t.Fatal("unsupported create admitted effects", r.Error)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestCreatePresentationAbsentChildRequiresReviewedNewAttempt(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	_, presentation, presents := combinedPresentationAdapter(t, &e, root)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "interrupted"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	// Simulate the boundary after all create defers returned, before host admission.
	parent := e.createReviewed(fixtureContext(t), combinedInternalApply(t, apply))
	if parent.Error != nil || parent.Receipt == nil {
		t.Fatal("create boundary failed", parent.Error)
	}
	r := e.Handle(fixtureContext(t), apply)
	if !r.Historical || r.Disposition != "partial" || r.Phases.Presentation.State != "not_attempted" || r.PresentationReceipt != nil || *presents != 0 {
		t.Fatal("absent child was resumed or invented", r.Error)
	}
	retry := checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "host"})
	retry.OperationID, retry.AttemptID = req.OperationID, publicAttemptID
	retryApply := publicSavedApply(t, e.Handle(fixtureContext(t), retry))
	result := e.Handle(fixtureContext(t), retryApply)
	if result.Error != nil || result.Disposition != "succeeded" || result.PresentationReceipt == nil || result.PresentationReceipt.OperationID != retry.AttemptID || result.AttemptID == nil || *result.AttemptID != retry.AttemptID || *presents != 1 {
		t.Fatal("explicit absent-child retry failed", result.Error)
	}
	if !reflect.DeepEqual(result.Receipt, parent.Receipt) {
		t.Fatal("host retry rewrote prior create evidence")
	}
	e.hosts = nil
	replay := e.Handle(fixtureContext(t), retryApply)
	if !replay.Historical || replay.Error != nil || !reflect.DeepEqual(replay.PresentationReceipt, result.PresentationReceipt) || replay.AttemptID == nil || *replay.AttemptID != retry.AttemptID || *presents != 1 {
		t.Fatal("retry replay consulted adapter or presented again", replay.Error)
	}
	retainedPreview := e.Handle(fixtureContext(t), retry)
	if retainedPreview.Error != nil || retainedPreview.Plan == nil || retainedPreview.AttemptID == nil || *retainedPreview.AttemptID != retry.AttemptID {
		t.Fatal("successful absent-child retry preview did not retain review", retainedPreview.Error)
	}
	v, err := decodePublicEvidence(*retainedPreview.Plan)
	if err != nil || v.Hosted == nil || !reflect.DeepEqual(v.Hosted.Intent, result.PresentationReceipt.Intent) || !reflect.DeepEqual(v.Hosted.Evidence, *result.PresentationReceipt.HostedOpen) {
		t.Fatal("retry preview reconstructed a new review instead of retained evidence", err)
	}
	again := e.Handle(fixtureContext(t), apply)
	if again.Error != nil || !again.Historical || again.Phases.Presentation.State != "succeeded" || *presents != 1 {
		t.Fatal("original create did not find the explicit stage attempt", again.Error)
	}
}

func TestCreatePresentationUnknownChildBlocksDuplicateAndRoutesRecovery(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	a, presentation, presents := combinedPresentationAdapter(t, &e, root)
	present := a.present
	a.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		_, _ = present(ctx, r)
		return hostPresentationReply{}, ErrStateBlocked
	}
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "unknown"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	r := e.Handle(fixtureContext(t), apply)
	if r.Disposition != "unknown" || r.PresentationReceipt == nil || r.Phases.Presentation.State != "unknown" || *presents != 1 {
		t.Fatal("lost host ACK was not unknown", r.Error)
	}
	eWithoutHost := e
	eWithoutHost.hosts = nil
	replay := eWithoutHost.Handle(fixtureContext(t), apply)
	if !replay.Historical || replay.Disposition != "unknown" || !reflect.DeepEqual(replay.PresentationReceipt, r.PresentationReceipt) {
		t.Fatal("unknown replay did not retain evidence", replay.Error)
	}
	retry := checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "host"})
	retry.OperationID, retry.AttemptID = req.OperationID, publicAttemptID
	blocked := e.Handle(fixtureContext(t), retry)
	if blocked.Error == nil || *presents != 1 {
		t.Fatal("unresolved host call allowed another presentation")
	}
	a.presentation = func(_ context.Context, request hostPresentationRequest) (hostPresentationObservation, error) {
		if request.Call.OperationID != r.PresentationReceipt.OperationID {
			t.Fatal("reconciliation did not resolve original create to child")
		}
		reply := hostPresentationReply{Version: 1, Call: request.Call, Outcome: "failed", Settled: true, Effect: "none"}
		return hostPresentationObservation{Version: 1, Call: request.Call, State: "fresh", Reply: &reply}, nil
	}
	reconcile := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "host"})
	reconcile.OperationID, reconcile.AttemptID = req.OperationID, hostedExecObservationID
	reconcileApply := publicSavedApply(t, e.Handle(fixtureContext(t), reconcile))
	recovered := e.Handle(fixtureContext(t), reconcileApply)
	if recovered.PresentationReceipt == nil || recovered.PresentationReceipt.HostedOpen.Reconciliation == nil || recovered.Phases.Presentation.State != "failed" || recovered.AttemptID == nil || *recovered.AttemptID != reconcile.AttemptID || *presents != 1 {
		t.Fatal("explicit host reconciliation lost child evidence", recovered.Error)
	}
	replayedRecovery := eWithoutHost.Handle(fixtureContext(t), reconcileApply)
	if !replayedRecovery.Historical || !reflect.DeepEqual(replayedRecovery.PresentationReceipt, recovered.PresentationReceipt) || replayedRecovery.AttemptID == nil || *replayedRecovery.AttemptID != reconcile.AttemptID {
		t.Fatal("reconciliation replay required an adapter", replayedRecovery.Error)
	}
	a.present = present
	retryApply := publicSavedApply(t, e.Handle(fixtureContext(t), retry))
	retried := e.Handle(fixtureContext(t), retryApply)
	if retried.Error != nil || retried.PresentationReceipt == nil || retried.AttemptID == nil || *retried.AttemptID != retry.AttemptID || *presents != 2 {
		t.Fatal("settled host failure did not allow explicit stage retry", retried.Error)
	}
	// R belongs to the original child A, not the now-successful retry leaf B.
	lateReplay := eWithoutHost.Handle(fixtureContext(t), reconcileApply)
	if !lateReplay.Historical || lateReplay.Disposition != recovered.Disposition || lateReplay.Phases == nil || lateReplay.Phases.Presentation.State != "failed" || !reflect.DeepEqual(lateReplay.PresentationReceipt, recovered.PresentationReceipt) || lateReplay.AttemptID == nil || *lateReplay.AttemptID != reconcile.AttemptID || *presents != 2 {
		t.Fatal("later retry redirected retained reconciliation replay to current leaf", lateReplay.Error)
	}
	retainedPreview := eWithoutHost.Handle(fixtureContext(t), retry)
	if retainedPreview.Error != nil || retainedPreview.Plan == nil || retainedPreview.AttemptID == nil || *retainedPreview.AttemptID != retry.AttemptID {
		t.Fatal("successful host retry preview tried to retry its current leaf", retainedPreview.Error)
	}
	v, err := decodePublicEvidence(*retainedPreview.Plan)
	if err != nil || v.Hosted == nil || !reflect.DeepEqual(v.Hosted.Plan, retried.PresentationReceipt.Plan) || !reflect.DeepEqual(v.Hosted.Intent, retried.PresentationReceipt.Intent) || !reflect.DeepEqual(v.Hosted.Evidence, *retried.PresentationReceipt.HostedOpen) {
		t.Fatal("successful retry preview did not return retained review", err)
	}
	retainedReplay := eWithoutHost.Handle(fixtureContext(t), publicSavedApply(t, retainedPreview))
	if retainedReplay.Error != nil || !retainedReplay.Historical || retainedReplay.AttemptID == nil || *retainedReplay.AttemptID != retry.AttemptID || !reflect.DeepEqual(retainedReplay.PresentationReceipt, retried.PresentationReceipt) || *presents != 2 {
		t.Fatal("retained retry preview did not replay its own attempt", retainedReplay.Error)
	}
}

func TestCreatePresentationPublicOpenAndReuseOnCombinedParent(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	a, presentation, presents := combinedPresentationAdapter(t, &e, root)
	create := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "public-open-parent"), Presentation: presentation})
	created := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), create)))
	if created.Error != nil || created.Receipt == nil || created.PresentationReceipt == nil || *presents != 1 {
		t.Fatal("combined parent fixture failed", created.Error)
	}
	destination := hostDestination{presentation.AdapterID, "independent-public-open", presentation.HostInstance}
	var err error
	e.hosts, err = newHostCatalog([]hostEndpoint{
		{Destination: hostDestination{presentation.AdapterID, presentation.EndpointID, presentation.HostInstance}, Adapter: a},
		{Destination: destination, Adapter: a},
	})
	if err != nil {
		t.Fatal(err)
	}
	caps := a.caps
	a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		c, err := caps(ctx, d)
		c.Modes = []string{"create", "reuse"}
		return c, err
	}
	var binding *hostBinding
	a.binding = func(_ context.Context, r hostBindingRequest) (hostBindingObservation, error) {
		if binding == nil {
			return hostBindingObservation{Version: 1, Call: r.Call, State: "absent", TopologyRevision: "topology-v1"}, nil
		}
		return hostBindingObservation{Version: 1, Call: r.Call, State: "fresh", TopologyRevision: "topology-v1", Binding: binding}, nil
	}
	a.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		*presents++
		pending, err := InspectOperation(ctx, e, root, r.Call.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		p, err := decodeHostedOpenParams(pending.Intent)
		if err != nil || p.Public == nil || p.CreateOrigin != nil || p.Public.Action != "open" || p.ParentOperationID != create.OperationID || p.Public.Params.Presentation.Mode != r.Mode {
			t.Fatal("public provenance was not retained through capture and admission", err)
		}
		reply := hostedExecSuccess(r)
		if r.Mode == "reuse" {
			reply.Effect, reply.Binding = "reused", binding
		}
		return reply, nil
	}
	// Public provenance must not become a blanket exemption for internal calls.
	_, err = e.reviewHostedOpen(fixtureContext(t), root, publicRemoveID, created.Receipt.CheckoutID, destination, e.hosts)
	if err == nil || *presents != 1 {
		t.Fatal("originless internal open bypassed combined-parent admission")
	}
	params := OpenParams{CheckoutID: created.Receipt.CheckoutID, Presentation: &PresentationParams{AdapterID: destination.AdapterID, EndpointID: destination.EndpointID, HostInstance: destination.HostInstance, Mode: "create"}}
	open := checkpointRequest(t, root, "open", params)
	open.OperationID = publicRemoveID
	openApply := publicSavedApply(t, e.Handle(fixtureContext(t), open))
	opened := e.Handle(fixtureContext(t), openApply)
	if opened.Error != nil || opened.Receipt == nil || opened.Phases.Presentation.State != "succeeded" || *presents != 2 {
		t.Fatal("public open on combined parent was refused before public binding", opened.Error)
	}
	binding = opened.Receipt.HostedOpen.Result.Binding
	params.Presentation.Mode, params.Presentation.ReuseSourceOperationID = "reuse", open.OperationID
	reuse := checkpointRequest(t, root, "open", params)
	reuse.OperationID = hostedExecNextID
	reuseApply := publicSavedApply(t, e.Handle(fixtureContext(t), reuse))
	reused := e.Handle(fixtureContext(t), reuseApply)
	if reused.Error != nil || reused.Receipt == nil || reused.Receipt.HostedOpen.Result.Effect != "reused" || *presents != 3 {
		t.Fatal("public reuse on combined parent lost provenance during recapture", reused.Error)
	}
	e.hosts = nil
	for _, apply := range []Request{openApply, reuseApply} {
		r := e.Handle(fixtureContext(t), apply)
		if r.Error != nil || !r.Historical || *presents != 3 {
			t.Fatal("public open/reuse replay called unavailable adapter", r.Error)
		}
	}
}

func TestCreatePresentationPublicProvenanceCannotClaimChildIdentity(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	_, presentation, presents := combinedPresentationAdapter(t, &e, root)
	create := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "reserved-child"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), create))
	parent := e.createReviewed(fixtureContext(t), combinedInternalApply(t, apply))
	if parent.Error != nil || parent.Receipt == nil {
		t.Fatal("combined parent boundary failed", parent.Error)
	}
	params := OpenParams{CheckoutID: parent.Receipt.CheckoutID, Presentation: presentation}
	open := checkpointRequest(t, root, "open", params)
	open.OperationID = createPresentationID(create.OperationID)
	r := e.Handle(fixtureContext(t), open)
	if r.Error == nil || r.Disposition != "refused" || *presents != 0 {
		t.Fatal("public provenance claimed the reserved combined child identity", r.Error)
	}
	d := hostDestination{presentation.AdapterID, presentation.EndpointID, presentation.HostInstance}
	_, err := e.reviewHostedOpen(fixtureContext(t), root, publicRemoveID, parent.Receipt.CheckoutID, d, e.hosts)
	if err == nil || *presents != 0 {
		t.Fatal("originless internal request was admitted as a public open")
	}
	invalid := params
	invalid.CheckoutID, invalid.Branch = "", "not-the-selected-checkout"
	_, err = e.reviewHostedSelectionWithPublic(fixtureContext(t), root, publicRemoveID, parent.Receipt.CheckoutID, d, e.hosts, hostedOpenSelection{Mode: "create"}, &publicHostedIntent{Action: "open", Params: invalid})
	if err == nil || *presents != 0 {
		t.Fatal("unvalidated public choices bypassed origin qualification")
	}
	_, child, err := e.readCreatePresentation(fixtureContext(t), root, create.OperationID)
	if err != nil || child != nil {
		t.Fatal("refused public/internal requests admitted a combined child", err)
	}
}

func TestCreatePresentationAttachmentFailureBlocksHost(t *testing.T) {
	root, e, storage, _ := attachmentFixture(t)
	_, presentation, presents := combinedPresentationAdapter(t, &e, root)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "attachment-conflict"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	internal := combinedInternalApply(t, apply)
	r := e.createReviewedWithHooks(fixtureContext(t), internal, createHooks{beforeAttachment: func() {
		createWrite(t, filepath.Join(internal.Plan.Path, ".env.arc47"), "unrelated", 0600)
	}})
	combined := e.continueCreatePresentation(fixtureContext(t), internal, r)
	if combined.Disposition != "partial" || combined.Receipt == nil || combined.Phases.Git.State != "succeeded" || combined.Phases.Attachment.State != "failed" || combined.Phases.Presentation.State != "not_attempted" || combined.PresentationReceipt != nil || *presents != 0 {
		t.Fatal("attachment failure admitted presentation", combined.Error)
	}
}

func TestCreatePresentationOriginCollisionAndTampering(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	_, presentation, _ := combinedPresentationAdapter(t, &e, root)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "origin"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	r := e.Handle(fixtureContext(t), apply)
	if r.Error != nil || r.PresentationReceipt == nil {
		t.Fatal("origin fixture failed", r.Error)
	}
	p, err := decodeHostedOpenParams(r.PresentationReceipt.Intent)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*hostedOpenParams){
		"stripped":    func(p *hostedOpenParams) { p.CreateOrigin = nil },
		"parent":      func(p *hostedOpenParams) { p.CreateOrigin.CreateOperationID = publicRemoveID },
		"domain":      func(p *hostedOpenParams) { p.CreateOrigin.Version++ },
		"stage":       func(p *hostedOpenParams) { p.CreateOrigin.StageOperationID = publicRemoveID },
		"admission":   func(p *hostedOpenParams) { p.CreateOrigin.AdmissionOperationID = publicRemoveID },
		"destination": func(p *hostedOpenParams) { p.Destination.EndpointID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := p
			origin := *p.CreateOrigin
			changed.CreateOrigin = &origin
			edit(&changed)
			if qualifyCreatePresentationOrigin(r.PresentationReceipt.OperationID, changed, *r.Receipt, []Receipt{*r.Receipt, *r.PresentationReceipt}) == nil {
				t.Fatal("changed origin was accepted")
			}
		})
	}
	if !uuidPattern.MatchString(createPresentationID(req.OperationID)) || createPresentationID(req.OperationID) == createPresentationID(publicRemoveID) {
		t.Fatal("stage ID is not canonical and parent-specific")
	}
	collision := *r.Receipt
	collision.OperationID = createPresentationID(req.OperationID)
	if validateCreatePresentationRelations([]Receipt{*r.Receipt, collision}) == nil {
		t.Fatal("unrelated operation at child identity was adopted")
	}
}

func TestCreatePresentationRunsAfterInitializedStoreRelease(t *testing.T) {
	root, e, storage, m := attachmentFixture(t)
	_, presentation, presents := combinedPresentationAdapter(t, &e, root)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "attached-combined"), Presentation: presentation})
	r := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), req)))
	if r.Error != nil || r.Disposition != "succeeded" || r.Phases.Attachment.State != "succeeded" || r.PresentationReceipt == nil || *presents != 1 {
		t.Fatal("healthy attachment did not precede presentation", r.Error)
	}
	attachmentLinks(t, r.Receipt.Plan.Path, m)
}

func TestCreatePresentationStaleAbsentRetryCannotBypassAdmittedChild(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	a, presentation, presents := combinedPresentationAdapter(t, &e, root)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "stale-absence"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	internal := combinedInternalApply(t, apply)
	parent := e.createReviewed(fixtureContext(t), internal)
	if parent.Error != nil || parent.Receipt == nil {
		t.Fatal("create boundary failed", parent.Error)
	}
	capacity := e.combinedCreateReply(fixtureContext(t), internal, *parent.Receipt, false, "capacity_exceeded")
	if capacity.Disposition != "partial" || capacity.Error == nil || capacity.Error.Code != "capacity_exceeded" || capacity.PresentationReceipt != nil || capacity.Phases.Presentation.State != "not_attempted" {
		t.Fatal("post-Git capacity failure was a refusal or fabricated child", capacity.Error)
	}
	retry := checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "host"})
	retry.OperationID, retry.AttemptID = req.OperationID, publicAttemptID
	stale := publicSavedApply(t, e.Handle(fixtureContext(t), retry))
	present := a.present
	a.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		_, _ = present(ctx, r)
		return hostPresentationReply{}, ErrStateBlocked
	}
	unknown := e.continueCreatePresentation(fixtureContext(t), internal, parent)
	if unknown.Disposition != "unknown" || *presents != 1 {
		t.Fatal("initial child did not retain unknown", unknown.Error)
	}
	blocked := e.Handle(fixtureContext(t), stale)
	if blocked.Error == nil || *presents != 1 {
		t.Fatal("stale absence review bypassed a now-admitted child")
	}
	_, child, err := e.readCreatePresentation(fixtureContext(t), root, req.OperationID)
	if err != nil || child == nil || child.OperationID != createPresentationID(req.OperationID) || child.Phases.Presentation.State != "unknown" {
		t.Fatal("refused stale retry changed retained child", err)
	}
}

func TestCreatePresentationPostGitQualificationFailureIsPartial(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	a, presentation, presents := combinedPresentationAdapter(t, &e, root)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "post-git"), Presentation: presentation})
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	caps, calls := a.caps, 0
	a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		calls++
		if calls > 1 { // Apply preflight is healthy; actual child qualification fails.
			return hostCapabilities{}, ErrStateBlocked
		}
		return caps(ctx, d)
	}
	r := e.Handle(fixtureContext(t), apply)
	if r.Disposition != "partial" || r.Error == nil || r.Receipt == nil || r.Phases.Git.State != "succeeded" || r.Phases.Presentation.State != "not_attempted" || r.PresentationReceipt != nil || *presents != 0 {
		t.Fatal("post-Git host failure erased Git or fabricated child evidence", r.Error)
	}
	e.hosts = nil
	replay := e.Handle(fixtureContext(t), apply)
	if !replay.Historical || replay.Disposition != "partial" || replay.PresentationReceipt != nil || replay.Phases.Presentation.State != "not_attempted" {
		t.Fatal("unadmitted stage replay was automatically resumed", replay.Error)
	}
}
