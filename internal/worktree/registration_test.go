//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func registrationFixture(t *testing.T) (string, Engine, string, *hostedExecAdapter, *int) {
	t.Helper()
	root, e, storage := checkpointFixture(t)
	calls := new(int)
	dest := hostDestination{"synthetic", "fixture", "instance-v1"}
	a := &hostedExecAdapter{}
	unlocked := func() {
		(*calls)++
		createAbsent(t, filepath.Join(root, ".git", ownerLockName))
	}
	a.caps = func(_ context.Context, d hostDestination) (hostCapabilities, error) {
		unlocked()
		return hostCapabilities{Version: 1, Destination: d, Platforms: []string{runtime.GOOS}, Modes: []string{"create", "reuse"}, References: hostReferenceProfile{Workspace: true, RuntimeGeneration: true}}, nil
	}
	a.binding = func(_ context.Context, r hostBindingRequest) (hostBindingObservation, error) {
		unlocked()
		return hostBindingObservation{Version: 1, Call: r.Call, State: "absent", TopologyRevision: "topology-v1"}, nil
	}
	a.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		unlocked()
		o, err := AcquireOwner(ctx, e, root, false)
		if err != nil {
			t.Fatal("presentation preceded registration lease release", err)
		}
		if err := o.Close(); err != nil {
			t.Fatal(err)
		}
		return hostedExecSuccess(r), nil
	}
	var err error
	e.hosts, err = newHostCatalog([]hostEndpoint{{Destination: dest, Adapter: a}})
	if err != nil {
		t.Fatal(err)
	}
	return root, e, storage, a, calls
}

func registrationRequest(t *testing.T, root, path string) Request {
	t.Helper()
	req := checkpointRequest(t, root, "open", OpenParams{Path: path, Presentation: &PresentationParams{AdapterID: "synthetic", EndpointID: "fixture", HostInstance: "instance-v1", Mode: "create"}})
	req.OperationID = checkpointOperationID
	return req
}

func TestRegistrationExistingMainLinkedAndDetached(t *testing.T) {
	for _, kind := range []string{"main", "linked", "detached"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, _, calls := registrationFixture(t)
			path := root
			if kind != "main" {
				path = filepath.Join(storage, "existing")
				if kind == "detached" {
					fixtureGit(t, root, "worktree", "add", "--detach", path, "HEAD")
				} else {
					fixtureGit(t, root, "worktree", "add", "-b", "existing-topic", path)
				}
			}
			req := registrationRequest(t, root, path)
			if kind == "linked" {
				var p OpenParams
				if json.Unmarshal(req.Params, &p) != nil {
					t.Fatal("params")
				}
				p.Path, p.Branch = "", "existing-topic"
				req.Params, _ = json.Marshal(p)
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			preview := e.Handle(fixtureContext(t), req)
			if preview.Error != nil || preview.Plan == nil {
				t.Fatal("registration preview", preview.Error)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			v, err := decodePublicEvidence(*preview.Plan)
			if err != nil || v.Registration == nil || v.Hosted != nil {
				t.Fatal("untyped registration preview", err)
			}
			p, err := decodeExistingRegistrationParams(v.Registration.Intent)
			if err != nil || !uuidPattern.MatchString(p.ProposedCheckoutID) {
				t.Fatal("missing proposed identity", err)
			}
			apply := publicSavedApply(t, preview)
			got := e.Handle(fixtureContext(t), apply)
			if got.Error != nil || got.Disposition != "succeeded" || got.Receipt == nil || got.PresentationReceipt == nil {
				t.Fatalf("registration+open: %+v", got)
			}
			parent, child := got.Receipt, got.PresentationReceipt
			if parent.Intent.Action != registerExistingAction || parent.Phases != emptyPhases() || parent.AttachmentConsent != nil || parent.AttachmentEffects != nil || parent.ExistingRegistration == nil || parent.CheckoutID != p.ProposedCheckoutID || child.OperationID != registrationPresentationID(parent.OperationID) || got.Phases.Git.State != "not_attempted" || got.Phases.Attachment.State != "not_attempted" || got.Phases.Presentation.State != "succeeded" {
				t.Fatal("fabricated creation or attachment evidence", parent, child)
			}
			reg, err := ObserveRegistry(fixtureContext(t), e, root)
			if err != nil || reg.Version != 2 || len(reg.Entries) != 1 || reg.Entries[0].OperationID != "" || reg.Entries[0].RegistrationOperationID != parent.OperationID || checkoutOriginOperationID(reg.Entries[0]) != parent.OperationID {
				t.Fatal("false creation provenance", reg, err)
			}
			createAbsent(t, e.DataRoot)
			if kind == "main" {
				remove := checkpointRequest(t, root, "remove", RemoveParams{CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: parent.CheckoutRef, Confirmed: true}})
				remove.OperationID = publicRemoveID
				if removal := e.Handle(fixtureContext(t), remove); removal.Error == nil {
					t.Fatal("registration authorized main removal", removal)
				}
			}
			count := *calls
			e.hosts = nil
			for _, replayReq := range []Request{apply, req} {
				replay := e.Handle(fixtureContext(t), replayReq)
				if !replay.Historical || replay.Error != nil || !reflect.DeepEqual(replay.Receipt, parent) || !reflect.DeepEqual(replay.PresentationReceipt, child) || *calls != count {
					t.Fatalf("replay invoked IPC or changed evidence: %+v", replay)
				}
			}
			bad := apply
			bad.Params, _ = json.Marshal(OpenParams{Branch: "different", Presentation: p.OriginalOpen.Presentation})
			if r := e.Handle(fixtureContext(t), bad); r.Error == nil || *calls != count {
				t.Fatal("operation key rebound", r)
			}
		})
	}
}

func TestRegistrationMissingChildNeverResumesAndFreshOpenCanPresent(t *testing.T) {
	root, e, _, _, calls := registrationFixture(t)
	req := registrationRequest(t, root, root)
	preview := e.Handle(fixtureContext(t), req)
	apply := publicSavedApply(t, preview)
	v, err := validatePublicPlan(apply)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.applyExistingRegistration(fixtureContext(t), *v.Registration)
	if err != nil || result.Receipt == nil || !existingRegistrationReady(*result.Receipt) {
		t.Fatal(result, err)
	}
	before := *calls
	for _, r := range []Request{req, apply} {
		got := e.Handle(fixtureContext(t), r)
		if !got.Historical || got.PresentationReceipt != nil || got.Disposition != "partial" || *calls != before {
			t.Fatal("missing child resumed", got)
		}
	}
	req.OperationID = hostedExecNextID
	got := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), req)))
	if got.Error != nil || got.Receipt == nil || got.Receipt.Intent.Action != hostedOpenAction {
		t.Fatal("fresh reviewed open refused", got)
	}
}

func TestRegistrationRefusesInitializedStoreAndReplacement(t *testing.T) {
	t.Run("initialized", func(t *testing.T) {
		root, e, _, _ := attachmentFixture(t)
		// No adapter is required to prove the metadata-only review itself refuses.
		req := registrationRequest(t, root, root)
		var p OpenParams
		_ = json.Unmarshal(req.Params, &p)
		before := fixtureFiles(t, root)
		if _, err := e.reviewExistingRegistration(fixtureContext(t), req, p); err == nil {
			t.Fatal("initialized store adopted")
		}
		checkpointUnchanged(t, root, before)
	})
	t.Run("physical-ref", func(t *testing.T) {
		root, e, storage, _, _ := registrationFixture(t)
		path := filepath.Join(storage, "existing")
		fixtureGit(t, root, "worktree", "add", "--detach", path, "HEAD")
		req := registrationRequest(t, root, path)
		apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
		old := registryCheckout(t, root, path)
		fixtureGit(t, root, "worktree", "remove", path)
		fixtureGit(t, root, "worktree", "add", "--detach", path, "HEAD")
		if registryCheckout(t, root, path).CheckoutRef == old.CheckoutRef {
			t.Fatal("replacement fixture did not change incarnation")
		}
		if got := e.Handle(fixtureContext(t), apply); got.Error == nil || got.Receipt != nil {
			t.Fatal("replacement adopted", got)
		}
	})
}

func TestRegistrationPublicationCrashesRetainPreparedNotFakeSuccess(t *testing.T) {
	for _, boundary := range []string{"prepared", "registry", "unconfirmed-registry", "unconfirmed-ack"} {
		t.Run(boundary, func(t *testing.T) {
			root, e, _, _, calls := registrationFixture(t)
			req := registrationRequest(t, root, root)
			apply := publicSavedApply(t, e.Handle(fixtureContext(t), req))
			v, err := validatePublicPlan(apply)
			if err != nil {
				t.Fatal(err)
			}
			injected := errors.New("injected publication crash")
			hooks := existingRegistrationHooks{}
			switch boundary {
			case "prepared":
				hooks.afterPrepared = func(*Owner) error { return injected }
			case "registry":
				hooks.afterRegistry = func(*Owner) error { return injected }
			case "unconfirmed-registry", "unconfirmed-ack":
				install := func(o *Owner) error {
					o.hooks.publish = func(temp, target string, replace bool) error {
						if err := publishPrivate(temp, target, replace); err != nil {
							return err
						}
						return injected
					}
					return nil
				}
				if boundary == "unconfirmed-registry" {
					hooks.afterPrepared = install
				} else {
					hooks.afterRegistry = install
				}
			}
			result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), *v.Registration, hooks)
			if err == nil || result.Receipt == nil || result.Receipt.Status != "prepared" || result.Receipt.CheckoutID != "" || result.Receipt.Phases != emptyPhases() {
				t.Fatal("unconfirmed publication acknowledged", result, err)
			}
			before := *calls
			e.hosts = nil
			replay := e.Handle(fixtureContext(t), apply)
			if replay.PresentationReceipt != nil || *calls != before {
				t.Fatal("crash replay resumed child", replay)
			}
			if boundary == "prepared" || boundary == "registry" {
				if !replay.Historical {
					t.Fatal("confirmed prepared history was not retained", replay)
				}
			} else if replay.Error == nil {
				t.Fatal("uncertain publication dropped owner fence", replay)
			}
		})
	}
}

func TestRegistrationUnknownHostFencesFreshOpen(t *testing.T) {
	root, e, _, a, _ := registrationFixture(t)
	a.present = func(_ context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		return hostPresentationReply{Version: 1, Call: r.Call, Outcome: "unknown", Effect: "unknown"}, nil
	}
	req := registrationRequest(t, root, root)
	got := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), req)))
	if got.Disposition != "unknown" || got.Receipt == nil || got.Receipt.Status != "complete" || got.PresentationReceipt == nil || got.PresentationReceipt.PendingPhase != "presentation" {
		t.Fatal("unknown host lost parent or fence", got)
	}
	req.OperationID = hostedExecNextID
	if fresh := e.Handle(fixtureContext(t), req); fresh.Error == nil {
		t.Fatal("unknown call allowed fresh presentation", fresh)
	}
}

func TestRegistrationHostedReuseAndRecovery(t *testing.T) {
	for _, mode := range []string{"reuse", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			root, e, _, a, calls := registrationFixture(t)
			var original hostPresentRequest
			a.present = func(_ context.Context, r hostPresentRequest) (hostPresentationReply, error) {
				original = r
				if mode == "recovery" {
					return hostPresentationReply{Version: 1, Call: r.Call, Outcome: "unknown", Effect: "unknown"}, nil
				}
				return hostedExecSuccess(r), nil
			}
			req := registrationRequest(t, root, root)
			got := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), req)))
			if got.Receipt == nil || got.PresentationReceipt == nil {
				t.Fatal("missing registration presentation", got)
			}
			if mode == "reuse" {
				binding := *got.PresentationReceipt.HostedOpen.Result.Binding
				a.binding = func(_ context.Context, r hostBindingRequest) (hostBindingObservation, error) {
					return hostBindingObservation{Version: 1, Call: r.Call, State: "fresh", TopologyRevision: "topology-v1", Binding: &binding}, nil
				}
				a.present = func(_ context.Context, r hostPresentRequest) (hostPresentationReply, error) {
					return hostPresentationReply{Version: 1, Call: r.Call, Outcome: "succeeded", Settled: true, Effect: "reused", Binding: &binding}, nil
				}
				p := OpenParams{CheckoutID: got.Receipt.CheckoutID, Presentation: &PresentationParams{AdapterID: "synthetic", EndpointID: "fixture", HostInstance: "instance-v1", Mode: "reuse", ReuseSourceOperationID: got.PresentationReceipt.OperationID}}
				reuse := checkpointRequest(t, root, "open", p)
				reuse.OperationID = hostedExecNextID
				reused := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), reuse)))
				if reused.Error != nil || reused.Receipt == nil || reused.Receipt.HostedOpen.Result.Effect != "reused" {
					t.Fatal("registered main could not reuse", reused)
				}
			} else {
				before := *calls
				a.present = func(context.Context, hostPresentRequest) (hostPresentationReply, error) {
					t.Fatal("recovery presented again")
					return hostPresentationReply{}, ErrStateBlocked
				}
				a.presentation = func(_ context.Context, r hostPresentationRequest) (hostPresentationObservation, error) {
					if r.Call != original.Call {
						t.Fatal("recovery changed original call")
					}
					reply := hostedExecSuccess(original)
					return hostPresentationObservation{Version: 1, Call: r.Call, State: "fresh", Reply: &reply}, nil
				}
				recover := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "host"})
				recover.OperationID, recover.AttemptID = req.OperationID, publicAttemptID
				recovered := e.Handle(fixtureContext(t), publicSavedApply(t, e.Handle(fixtureContext(t), recover)))
				if recovered.Error != nil || recovered.Receipt == nil || recovered.Receipt.Intent.Action != registerExistingAction || recovered.PresentationReceipt == nil || recovered.Phases.Git.State != "not_attempted" || recovered.Phases.Attachment.State != "not_attempted" || recovered.Phases.Presentation.State != "succeeded" || *calls != before {
					t.Fatal("recovery fabricated work or lost parent", recovered)
				}
				e.hosts = nil
				replay := e.Handle(fixtureContext(t), req)
				if !replay.Historical || replay.Error != nil || *calls != before {
					t.Fatal("recovered open replay consulted adapter", replay)
				}
			}
		})
	}
}

func TestRegistrationRegistryV1BytesAndDigestRemainUnchanged(t *testing.T) {
	root, e, o := kernelOwner(t)
	_, _ = registryEnsure(t, o)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	ns, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil {
		t.Fatal(err)
	}
	before, err := readNamespaceRegistry(ns)
	if err != nil {
		t.Fatal(err)
	}
	state, err := decodeRegistry(ns, before)
	if err != nil || state.Version != 1 {
		t.Fatal(err)
	}
	encoded, err := marshalState(state)
	if err != nil || string(append(encoded, '\n')) != string(before.Data) {
		t.Fatal("v1 bytes changed", err)
	}
	if _, err := ObserveRegistry(fixtureContext(t), e, root); err != nil {
		t.Fatal(err)
	}
	after, err := readNamespaceRegistry(ns)
	if err != nil || !sameStateFile(before, after) {
		t.Fatal("read upgraded v1", err)
	}
	entry := CheckoutRegistration{ID: registryProposal, OperationID: checkpointOperationID, Path: root, CheckoutRef: digest("physical fixture"), Branch: "fixture", Head: fixtureGit(t, root, "rev-parse", "HEAD")}
	// Match the original seven-field entry schema, not merely an empty registry.
	legacy, err := marshalState(struct {
		ID          string `json:"checkout_id"`
		OperationID string `json:"creation_operation_id"`
		Path        string `json:"path"`
		CheckoutRef string `json:"checkout_ref"`
		Branch      string `json:"branch"`
		Head        string `json:"head"`
		Retired     bool   `json:"retired"`
	}{entry.ID, entry.OperationID, entry.Path, entry.CheckoutRef, entry.Branch, entry.Head, entry.Retired})
	current, currentErr := marshalState(entry)
	if err != nil || currentErr != nil || string(legacy) != string(current) || digest(string(legacy)) != digest(string(current)) {
		t.Fatal("created entry bytes/digest changed")
	}
	state.Entries = []CheckoutRegistration{entry}
	encoded, err = marshalState(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRegistry(ns, StateFile{Data: encoded}); err != nil {
		t.Fatal("nonempty legacy registry refused", err)
	}
}

func TestRegistrationLockedUpgradePreservesCreatedEntryAndReceipt(t *testing.T) {
	root, e, storage, _, _ := registrationFixture(t)
	created := publicCreated(t, e, root, filepath.Join(storage, "created"))
	ns, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil {
		t.Fatal(err)
	}
	beforeRegistry, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || beforeRegistry.Version != 1 || len(beforeRegistry.Entries) != 1 {
		t.Fatal(beforeRegistry, err)
	}
	beforeEntry, _ := marshalState(beforeRegistry.Entries[0])
	beforeReceipt, err := readNamespaceReceipt(ns, created.Receipt.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	req := registrationRequest(t, root, root)
	req.OperationID = hostedExecNextID
	preview := e.Handle(fixtureContext(t), req)
	stillV1, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || stillV1.Version != 1 {
		t.Fatal("preview upgraded registry", err)
	}
	got := e.Handle(fixtureContext(t), publicSavedApply(t, preview))
	if got.Error != nil {
		t.Fatal("mixed-origin registration", got)
	}
	afterRegistry, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || afterRegistry.Version != 2 || len(afterRegistry.Entries) != 2 {
		t.Fatal(afterRegistry, err)
	}
	afterEntry, _ := marshalState(afterRegistry.Entries[0])
	afterReceipt, err := readNamespaceReceipt(ns, created.Receipt.OperationID)
	if err != nil || string(beforeEntry) != string(afterEntry) || !sameStateFile(beforeReceipt, afterReceipt) {
		t.Fatal("upgrade rewrote created provenance", err)
	}
}
