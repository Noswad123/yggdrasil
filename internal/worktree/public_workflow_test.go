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
	"strings"
	"testing"
)

const publicAttemptID = "89898989-8989-4989-8989-898989898989"
const publicRemoveID = "78787878-7878-4787-8787-787878787878"

func publicSavedApply(t *testing.T, preview Response) Request {
	t.Helper()
	data, err := json.MarshalIndent(preview, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := DecodeSavedPlan(bytes.NewReader(data))
	if err != nil {
		t.Fatal("saved preview did not decode", err)
	}
	req, err := SavedPlanRequest(plan, plan.OperationID, "public-apply")
	if err != nil {
		t.Fatal("saved choices did not decode", err)
	}
	data, err = json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	req, err = DecodeRequest(bytes.NewReader(data))
	if err != nil {
		t.Fatal("one JSON apply request did not decode", err)
	}
	return req
}

func publicCreated(t *testing.T, e Engine, root, path string) Response {
	t.Helper()
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: path})
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, filepath.Dir(e.StateRoot))
	preview := e.Handle(fixtureContext(t), req)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, filepath.Dir(e.StateRoot), beforeState)
	result := e.Handle(fixtureContext(t), publicSavedApply(t, preview))
	if result.Error != nil || result.Disposition != "succeeded" || result.Receipt == nil || result.Phases.Git.State != "succeeded" {
		t.Fatalf("public creation failed: %+v", result)
	}
	return result
}

func TestPublicSavedCreateReplayAndStandaloneRemoval(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	marker := filepath.Join(storage, "git-hook-count")
	createInstallHook(t, root, storage, "printf 'once\\n' >> "+createQuote(marker)+"\nprintf hook-output\nprintf hook-error >&2")
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "checkout")})
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	preview := e.Handle(fixtureContext(t), req)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	apply := publicSavedApply(t, preview)
	created := e.Handle(fixtureContext(t), apply)
	if created.Error != nil || created.Receipt == nil || created.Checkout == nil || created.Phases.Git.State != "succeeded" || created.Phases.Attachment.State != "unconfigured" {
		t.Fatalf("first-use standalone create: %+v", created)
	}
	createAbsent(t, e.DataRoot)
	if string(attachmentRead(t, marker)) != "once\n" {
		t.Fatal("native Git hook did not execute exactly once")
	}
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance source")
	apply.RequestID = "historical-correlation"
	replay := e.Handle(fixtureContext(t), apply)
	if !replay.Historical || replay.RequestID != apply.RequestID || !reflect.DeepEqual(replay.Receipt, created.Receipt) || string(attachmentRead(t, marker)) != "once\n" {
		t.Fatal("historical create revalidated current HEAD or repeated Git", replay.Error)
	}
	refs := fixtureGit(t, root, "show-ref", "--head")
	checkout := checkpointOpen(t, e, root, created.Receipt.Plan.Path)
	p := RemoveParams{Path: checkout.Path, CheckoutRef: checkout.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: checkout.CheckoutRef, Confirmed: true}}
	remove := checkpointRequest(t, root, "remove", p)
	remove.OperationID = publicRemoveID
	beforeRepo, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
	removalPreview := e.Handle(fixtureContext(t), remove)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	removeApply := publicSavedApply(t, removalPreview)
	removed := e.Handle(fixtureContext(t), removeApply)
	if removed.Error != nil || removed.Disposition != "succeeded" || removed.Receipt == nil || removed.Phases.Git.State != "succeeded" {
		t.Fatalf("public standalone removal: %+v", removed)
	}
	createAbsent(t, checkout.Path, e.DataRoot)
	if fixtureGit(t, root, "show-ref", "--head") != refs {
		t.Fatal("removal deleted or changed branch refs")
	}
	again := e.Handle(fixtureContext(t), removeApply)
	if !again.Historical || !reflect.DeepEqual(again.Receipt, removed.Receipt) {
		t.Fatal("removal replay required an existing target", again.Error)
	}
}

func TestPublicSavedCreateOriginalChoicesAndGuardTampering(t *testing.T) {
	for _, mode := range []string{"new", "existing"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			base := fixtureGit(t, root, "rev-parse", "HEAD")
			params := CreateParams{BranchMode: mode, Branch: "public-topic", Path: filepath.Join(storage, "checkout")}
			if mode == "existing" {
				fixtureGit(t, root, "branch", params.Branch, base)
			} else {
				params.Base = base
			}
			req := checkpointRequest(t, root, "create", params)
			preview := e.Handle(fixtureContext(t), req)
			apply := publicSavedApply(t, preview)
			if !bytes.Equal(apply.Params, req.Params) {
				t.Fatal("saved plan replaced original choices with resolved defaults")
			}
			bad := apply
			plan := *bad.Plan
			plan.ParentIdentity = "edited-identity"
			plan.Digest, _ = planDigest(plan)
			bad.Plan = &plan
			bad.Expected = &Expected{plan.RepoID, plan.InventoryRevision, plan.Digest}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			if r := e.Handle(fixtureContext(t), bad); r.Error == nil {
				t.Fatal("rehashed edited plan bypassed domain validation")
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			r := e.Handle(fixtureContext(t), apply)
			if r.Error != nil || r.Receipt == nil || r.Receipt.Plan.BaseCommit != base || fixtureGit(t, root, "rev-parse", "refs/heads/"+params.Branch) != base {
				t.Fatal("saved pinned create did not apply", r.Error)
			}
		})
	}
}

func TestPublicAttachmentRetryReadOnlyPreviewAndProtectedRemoval(t *testing.T) {
	root, e, storage, manager := attachmentFixture(t)
	target := filepath.Join(storage, "checkout")
	marker := filepath.Join(storage, "git-hook-count")
	conflict := filepath.Join(target, ".env.arc47")
	createInstallHook(t, root, storage, "printf 'once\\n' >> "+createQuote(marker)+"\nprintf owned-conflict > "+createQuote(conflict))
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: target})
	createApply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
	created := e.Handle(fixtureContext(t), createApply)
	attachmentPartial(t, created, "attachment_blocked")
	parent := *created.Receipt
	parentBytes, err := json.Marshal(parent)
	if err != nil {
		t.Fatal(err)
	}
	if string(attachmentRead(t, conflict)) != "owned-conflict" {
		t.Fatal("refusing to remove an unowned conflict")
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	retry := checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "attachment"})
	retry.OperationID, retry.AttemptID = parent.OperationID, publicAttemptID
	beforeRepo, beforeStorage, beforeTarget := fixtureFiles(t, root), fixtureFiles(t, storage), fixtureFiles(t, target)
	preview := e.Handle(fixtureContext(t), retry)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	checkpointUnchanged(t, target, beforeTarget)
	apply := publicSavedApply(t, preview)
	result := e.Handle(fixtureContext(t), apply)
	if result.Error != nil || result.Disposition != "succeeded" || result.Receipt == nil || result.Receipt.OperationID != publicAttemptID || result.OperationID == nil || *result.OperationID != parent.OperationID || result.AttemptID == nil || *result.AttemptID != publicAttemptID || result.Phases.Git.State != "not_attempted" || result.Phases.Attachment.State != "succeeded" {
		t.Fatalf("public attachment-only retry: %+v", result)
	}
	attachmentLinks(t, target, manager)
	replayed := e.Handle(fixtureContext(t), apply)
	if !replayed.Historical || !reflect.DeepEqual(replayed.Receipt, result.Receipt) || string(attachmentRead(t, marker)) != "once\n" {
		t.Fatal("attachment retry repeated Git or did not replay the retained attempt")
	}
	original, err := InspectOperation(fixtureContext(t), e, root, parent.OperationID)
	afterParent, _ := json.Marshal(original)
	if err != nil || !bytes.Equal(parentBytes, afterParent) {
		t.Fatal("retry rewrote original Git success/attachment failure", err)
	}
	private := fixtureFiles(t, manager.Root())
	remove := checkpointRequest(t, root, "remove", RemoveParams{Path: target, CheckoutRef: parent.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: parent.CheckoutRef, Confirmed: true}})
	remove.OperationID = publicRemoveID
	removed := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), remove)))
	if removed.Error != nil || removed.Disposition != "succeeded" {
		t.Fatalf("protected removal after retry: %+v", removed)
	}
	createAbsent(t, target)
	checkpointUnchanged(t, manager.Root(), private)
	attachmentLinks(t, root, manager)
}

func TestPublicObserveReconciliationDoesNotResumeStages(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	created := publicCreated(t, e, root, filepath.Join(storage, "checkout"))
	req := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "observe"})
	req.OperationID, req.AttemptID = created.Receipt.OperationID, publicAttemptID
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	preview := e.Handle(fixtureContext(t), req)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	apply := publicSavedApply(t, preview)
	result := e.Handle(fixtureContext(t), apply)
	if result.Error != nil || result.Receipt == nil || result.Receipt.LatestReconciliation == nil || !reflect.DeepEqual(result.Phases, created.Phases) {
		t.Fatalf("observe changed execution phases: %+v", result)
	}
	if replay := e.Handle(fixtureContext(t), apply); !replay.Historical || replay.Error != nil {
		t.Fatal("observe did not replay", replay.Error)
	}
	fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance after observation")
	beforeRepo, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
	repeated := e.Handle(fixtureContext(t), req)
	if repeated.Error != nil || !reflect.DeepEqual(repeated.Plan, preview.Plan) {
		t.Fatal("same observe attempt preview did not retain the original review", repeated.Error)
	}
	if replay := e.Handle(fixtureContext(t), publicSavedApply(t, repeated)); !replay.Historical || replay.Error != nil {
		t.Fatal("retained observe preview did not replay", replay.Error)
	}
	// Manufacture a valid but unrecorded review using the same attempt UUID.
	plan := *apply.Plan
	evidence, err := decodePublicEvidence(plan)
	if err != nil {
		t.Fatal(err)
	}
	evidence.Observation.Review.ExpectedRevision++
	evidence.Observation.IntentDigest, err = reconciliationIntent(evidence.Observation.Review)
	if err != nil {
		t.Fatal(err)
	}
	plan.Evidence, _ = json.Marshal(evidence)
	plan.Digest, _ = planDigest(plan)
	bad := apply
	bad.Plan, bad.Expected = &plan, &Expected{plan.RepoID, plan.InventoryRevision, plan.Digest}
	if replay := e.Handle(fixtureContext(t), bad); replay.Error == nil || replay.Historical || replay.Receipt != nil {
		t.Fatal("unrecorded observe evidence was acknowledged as historical success")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestPublicPlanEvidenceIsClosedAndCannotAuthorizeStaleRemoval(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	created := publicCreated(t, e, root, filepath.Join(storage, "checkout"))
	remove := checkpointRequest(t, root, "remove", RemoveParams{Path: created.Receipt.Plan.Path, CheckoutRef: created.Receipt.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: created.Receipt.CheckoutRef, Confirmed: true}})
	remove.OperationID = publicRemoveID
	preview := e.Handle(fixtureContext(t), remove)
	apply := publicSavedApply(t, preview)
	// Even a consistently rehashed outer envelope cannot redirect the nested
	// storage operation to a different idempotency key.
	bad := apply
	plan := *apply.Plan
	evidence, err := decodePublicEvidence(plan)
	if err != nil {
		t.Fatal(err)
	}
	evidence.Remove.Plan.OperationID = publicAttemptID
	evidence.Remove.Plan.Digest, _ = planDigest(evidence.Remove.Plan)
	plan.Evidence, _ = json.Marshal(evidence)
	plan.Digest, _ = planDigest(plan)
	bad.Plan, bad.Expected = &plan, &Expected{plan.RepoID, plan.InventoryRevision, plan.Digest}
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	if result := e.Handle(fixtureContext(t), bad); result.Error == nil || result.Receipt != nil {
		t.Fatal("nested removal operation redirected the public operation UUID")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	for _, evidence := range []string{`{}`, `{"version":1,"arbitrary":{}}`, `{"version":1,"remove":{}}`, `{"version":1,"version":1}`} {
		bad := *preview.Plan
		bad.Evidence = json.RawMessage(evidence)
		bad.Digest, _ = planDigest(bad)
		data, _ := json.Marshal(bad)
		if _, err := DecodeSavedPlan(bytes.NewReader(data)); err == nil {
			t.Fatal("accepted opaque/incomplete/duplicate evidence", evidence)
		}
	}
	createWrite(t, filepath.Join(created.Receipt.Plan.Path, "dirty-after-review"), "owned-test-data", 0600)
	beforeRepo, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
	if result := e.Handle(fixtureContext(t), apply); result.Error == nil || result.Receipt != nil {
		t.Fatal("stale saved removal was blessed by a new review")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestPublicUnsupportedPresentationAndModesHaveNoEffects(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	presentation := &PresentationParams{AdapterID: "explicit", EndpointID: "endpoint", HostInstance: "instance", Mode: "create"}
	requests := []Request{
		checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Presentation: presentation}),
		checkpointRequest(t, root, "open", OpenParams{Path: root, Presentation: presentation}),
		checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "abandon_unstarted"}),
		checkpointRequest(t, root, "operation.retry", RetryParams{Stage: "git"}),
	}
	for _, req := range requests {
		req.OperationID = checkpointOperationID
		if strings.HasPrefix(req.Action, "operation.") {
			req.AttemptID = publicAttemptID
		}
		result := e.Handle(fixtureContext(t), req)
		if result.Error == nil || result.Error.Code != "action_unavailable" {
			t.Fatalf("unsupported path did not explicitly refuse: %+v", result)
		}
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestPublicInjectedHostOpenAfterStandaloneCreate(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	created := publicCreated(t, e, root, filepath.Join(storage, "checkout"))
	destination := hostDestination{AdapterID: "synthetic", EndpointID: "explicit", HostInstance: "instance-v1"}
	adapter := &hostedExecAdapter{}
	calls, presentations := 0, 0
	noLeases := func() {
		t.Helper()
		calls++
		createAbsent(t, filepath.Join(root, ".git", "yggdrasil-worktree.lock"), filepath.Join(root, ".git", managedHookLockName))
	}
	adapter.caps = func(_ context.Context, d hostDestination) (hostCapabilities, error) {
		noLeases()
		return hostCapabilities{Version: 1, Destination: d, Platforms: []string{runtime.GOOS}, Modes: []string{"create"}, References: hostReferenceProfile{Workspace: true, RuntimeGeneration: true}}, nil
	}
	adapter.binding = func(_ context.Context, r hostBindingRequest) (hostBindingObservation, error) {
		noLeases()
		return hostBindingObservation{Version: 1, Call: r.Call, State: "absent", TopologyRevision: "topology-v1"}, nil
	}
	adapter.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		noLeases()
		presentations++
		pending, err := InspectOperation(ctx, e, root, r.Call.OperationID)
		if err != nil || pending.PendingPhase != "presentation" || pending.Phases.Presentation.State != "unknown" || pending.Phases.Git.State != "not_attempted" {
			t.Fatal("host effect preceded durable pending", err)
		}
		return hostedExecSuccess(r), nil
	}
	adapter.presentation = func(context.Context, hostPresentationRequest) (hostPresentationObservation, error) {
		t.Fatal("hosted open must not poll or reconcile")
		return hostPresentationObservation{}, ErrStateBlocked
	}
	adapter.removal = func(context.Context, hostRemovalRequest) (hostRemovalObservation, error) {
		t.Fatal("hosted open must not request removal authority")
		return hostRemovalObservation{}, ErrStateBlocked
	}
	catalog, err := newHostCatalog([]hostEndpoint{{Destination: destination, Adapter: adapter}})
	if err != nil {
		t.Fatal(err)
	}
	e.hosts = catalog
	capabilities := e.Handle(fixtureContext(t), checkpointRequest(t, root, "capabilities", struct{}{}))
	if capabilities.Error != nil || !reflect.DeepEqual(capabilities.Capabilities.PresentationAdapters, []string{"synthetic"}) {
		t.Fatal("injected actual adapter was not advertised", capabilities.Error)
	}
	req := checkpointRequest(t, root, "open", OpenParams{CheckoutID: created.Receipt.CheckoutID, Presentation: &PresentationParams{AdapterID: destination.AdapterID, EndpointID: destination.EndpointID, HostInstance: destination.HostInstance, Mode: "create"}})
	req.OperationID = publicRemoveID
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	preview := e.Handle(fixtureContext(t), req)
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	apply := publicSavedApply(t, preview)
	result := e.Handle(fixtureContext(t), apply)
	if result.Error != nil || result.Receipt == nil || result.Phases.Presentation.State != "succeeded" || result.Phases.Git.State != "not_attempted" || presentations != 1 {
		t.Fatalf("public injected host open did not succeed: %+v", result)
	}
	stored, err := decodeHostedOpenParams(result.Receipt.Intent)
	var original OpenParams
	if err != nil || strictJSON(req.Params, &original) != nil || stored.Public == nil || stored.Public.Action != "open" || !reflect.DeepEqual(stored.Public.Params, original) {
		t.Fatal("public action and original choices were not durably retained", err)
	}
	beforeCalls := calls
	for _, alternate := range []OpenParams{
		{Path: created.Receipt.Plan.Path, Presentation: original.Presentation},
		{Branch: created.Receipt.Plan.Branch, Presentation: original.Presentation},
	} {
		bad := apply
		bad.Params, _ = json.Marshal(alternate)
		if replay := e.Handle(fixtureContext(t), bad); replay.Error == nil || replay.Historical || calls != beforeCalls || presentations != 1 {
			t.Fatal("changed original selector replayed or called an adapter")
		}
	}
	e.hosts = nil
	replay := e.Handle(fixtureContext(t), apply)
	if !replay.Historical || replay.Error != nil || calls != beforeCalls || presentations != 1 {
		t.Fatal("host replay required adapters or repeated presentation", replay.Error)
	}
	parent, err := InspectOperation(fixtureContext(t), e, root, created.Receipt.OperationID)
	if err != nil || !reflect.DeepEqual(parent, *created.Receipt) {
		t.Fatal("host open rewrote original Git/attachment phases", err)
	}
}

func TestPublicPreviewRejectsNoncanonicalSourceWithoutEffects(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	alias := filepath.Join(storage, "source-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, source := range []string{alias, subdir, root + "/"} {
		req := checkpointRequest(t, source, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "checkout")})
		r := e.Handle(fixtureContext(t), req)
		if r.Error == nil || r.Error.Code != "invalid_request" || r.Plan != nil {
			t.Fatalf("unsupported source spelling emitted a preview: %q %+v", source, r)
		}
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestPublicObserveSavedResponseRequiresCompleteNestedPlan(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	created := publicCreated(t, e, root, filepath.Join(storage, "checkout"))
	req := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "observe"})
	req.OperationID, req.AttemptID = created.Receipt.OperationID, publicAttemptID
	preview := e.Handle(fixtureContext(t), req)
	apply := publicSavedApply(t, preview)
	responseJSON, _ := json.Marshal(preview)
	planJSON, _ := json.Marshal(preview.Plan)
	requestJSON, _ := json.Marshal(apply)
	if !bytes.Contains(planJSON, []byte(`"path":""`)) {
		t.Fatal("observe fixture did not contain required zero-valued path")
	}
	for name, data := range map[string][]byte{"response": responseJSON, "plan": planJSON, "request": requestJSON} {
		t.Run(name, func(t *testing.T) {
			incomplete := bytes.Replace(data, []byte(`"path":"",`), nil, 1)
			if bytes.Equal(incomplete, data) {
				t.Fatal("fixture path was not removed")
			}
			if name == "request" {
				if _, err := DecodeRequest(bytes.NewReader(incomplete)); err == nil {
					t.Fatal("incomplete API plan accepted")
				}
			} else if _, err := DecodeSavedPlan(bytes.NewReader(incomplete)); err == nil {
				t.Fatal("incomplete saved plan accepted")
			}
		})
	}
}

func TestPublicHostedRetryCannotReplayAsNormalOpen(t *testing.T) {
	f := hostedExecNew(t, false)
	f.e.hosts = f.catalog
	p := OpenParams{CheckoutID: f.parent.CheckoutID, Presentation: &PresentationParams{AdapterID: f.dest.AdapterID, EndpointID: f.dest.EndpointID, HostInstance: f.dest.HostInstance, Mode: "create"}}
	open := checkpointRequest(t, f.root, "open", p)
	open.OperationID = hostedExecID
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "public-failed-present")
		return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "failed", Settled: true, Effect: "none"}, nil
	}
	failed := f.e.Handle(fixtureContext(t), publicSavedApply(t, f.e.Handle(fixtureContext(t), open)))
	if failed.Receipt == nil || !hostedSettledFailure(*failed.Receipt) {
		t.Fatal("public host fixture did not retain settled failure", failed.Error)
	}
	retry := checkpointRequest(t, f.root, "operation.retry", RetryParams{Stage: "host"})
	retry.OperationID, retry.AttemptID = hostedExecID, hostedExecNextID
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "public-retry-present")
		return hostedExecSuccess(req), nil
	}
	apply := publicSavedApply(t, f.e.Handle(fixtureContext(t), retry))
	result := f.e.Handle(fixtureContext(t), apply)
	if result.Error != nil || result.Receipt == nil || result.Receipt.OperationID != hostedExecNextID {
		t.Fatal("public host retry failed", result.Error)
	}
	before := len(f.trace)
	if replay := f.e.Handle(fixtureContext(t), apply); replay.Error != nil || !replay.Historical || len(f.trace) != before {
		t.Fatal("host retry did not replay before adapter calls", replay.Error)
	}
	masquerade := open
	masquerade.OperationID, masquerade.Apply = hostedExecNextID, true
	if replay := f.e.Handle(fixtureContext(t), masquerade); replay.Error == nil || replay.Historical || len(f.trace) != before {
		t.Fatal("host retry replayed as a normal open or called adapters")
	}
	masquerade = retry
	masquerade.OperationID, masquerade.AttemptID, masquerade.Apply = f.parent.OperationID, hostedExecID, true
	if replay := f.e.Handle(fixtureContext(t), masquerade); replay.Error == nil || replay.Historical || len(f.trace) != before {
		t.Fatal("normal open replayed as a host retry or called adapters")
	}
}

func TestPublicHostedReuseRequiresExplicitInheritedReadiness(t *testing.T) {
	root, e, l, parent := retryParentFixture(t)
	attached, err := l.applyAttachmentRetry(fixtureContext(t), retryExecutionReview(t, l, parent, retryExecutionAttemptA))
	if err != nil || attached.Receipt == nil || attached.Receipt.Phases.Attachment.State != "succeeded" {
		t.Fatal("attachment retry fixture failed", err)
	}
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	dest := hostDestination{AdapterID: "synthetic", EndpointID: "explicit", HostInstance: "instance-v1"}
	adapter := &hostedExecAdapter{}
	calls := 0
	var binding *hostBinding
	adapter.caps = func(_ context.Context, d hostDestination) (hostCapabilities, error) {
		calls++
		return hostCapabilities{Version: 1, Destination: d, Platforms: []string{runtime.GOOS}, Modes: []string{"create", "reuse"}, References: hostReferenceProfile{Workspace: true, RuntimeGeneration: true}}, nil
	}
	adapter.binding = func(_ context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		calls++
		if binding == nil {
			return hostBindingObservation{Version: 1, Call: req.Call, State: "absent", TopologyRevision: "before-create"}, nil
		}
		copy := *binding
		return hostBindingObservation{Version: 1, Call: req.Call, State: "fresh", TopologyRevision: "after-create", Binding: &copy}, nil
	}
	adapter.present = func(_ context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		calls++
		reply := hostedExecSuccess(req)
		if req.Mode == "reuse" {
			reply.Effect = "reused"
		}
		binding = reply.Binding
		return reply, nil
	}
	e.hosts, err = newHostCatalog([]hostEndpoint{{Destination: dest, Adapter: adapter}})
	if err != nil {
		t.Fatal(err)
	}
	p := OpenParams{CheckoutID: parent.CheckoutID, Presentation: &PresentationParams{AdapterID: dest.AdapterID, EndpointID: dest.EndpointID, HostInstance: dest.HostInstance, Mode: "create", ReadyRetryOperationID: retryExecutionAttemptA}}
	open := checkpointRequest(t, root, "open", p)
	open.OperationID = hostedExecID
	created := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), open)))
	if created.Error != nil || created.Receipt == nil {
		t.Fatal("explicit retry-ready public open failed", created.Error)
	}
	p.Presentation.Mode, p.Presentation.ReuseSourceOperationID, p.Presentation.ReadyRetryOperationID = "reuse", hostedExecID, ""
	reuse := checkpointRequest(t, root, "open", p)
	reuse.OperationID = hostedExecNextID
	beforeCalls := calls
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, e.StateRoot)
	refused := e.Handle(fixtureContext(t), reuse)
	if refused.Error == nil || refused.Plan != nil || refused.Receipt != nil || calls != beforeCalls {
		t.Fatal("omitted inherited readiness emitted a preview or called an adapter", refused.Error)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, e.StateRoot, beforeState)
	p.Presentation.ReadyRetryOperationID = retryExecutionAttemptA
	reuse.Params, _ = json.Marshal(p)
	apply := publicSavedApply(t, e.Handle(fixtureContext(t), reuse))
	result := e.Handle(fixtureContext(t), apply)
	if result.Error != nil || result.Receipt == nil || result.Receipt.HostedOpen.Result.Effect != "reused" {
		t.Fatal("explicit inherited readiness did not roundtrip", result.Error)
	}
	beforeCalls = calls
	if replay := e.Handle(fixtureContext(t), apply); replay.Error != nil || !replay.Historical || calls != beforeCalls {
		t.Fatal("explicit readiness reuse replay called an adapter", replay.Error)
	}
	retained, err := InspectOperation(fixtureContext(t), e, root, retryExecutionAttemptA)
	if err != nil || !reflect.DeepEqual(retained, *attached.Receipt) {
		t.Fatal("public readiness changed original retry consent or receipt", err)
	}
}
