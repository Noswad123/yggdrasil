//go:build linux || darwin

package worktree

import (
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/store"
)

// Model v2 registration metadata without fabricating a create/attachment phase.
// The namespace and its other entry come from the real native parent creator.
func retiredRegistration(t *testing.T, l *Ledger, native Receipt, retired bool) Receipt {
	t.Helper()
	return retiredRegistrationState(t, l, native, retired, "complete")
}

func retiredRegistrationState(t *testing.T, l *Ledger, native Receipt, retired bool, state string) Receipt {
	t.Helper()
	snapshot, err := Discover(fixtureContext(t), native.Intent.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	checkout := registryCheckout(t, native.Intent.SourceDir, native.Intent.SourceDir)
	root, err := PathIdentity(checkout.Path)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := PathIdentity(snapshot.Repository.GitDir)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := PathIdentity(filepath.Dir(checkout.Path))
	if err != nil {
		t.Fatal(err)
	}
	absence, err := store.ObserveUnconfigured(fixtureContext(t), checkout.Path, native.Intent.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	reg, file, _, _, err := readRegistryScope(l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	p := existingRegistrationParams{Version: 1, OriginalOpen: OpenParams{Path: checkout.Path, Presentation: &PresentationParams{AdapterID: hostStateDest.AdapterID, EndpointID: hostStateDest.EndpointID, HostInstance: hostStateDest.HostInstance, Mode: "create"}}, ProposedCheckoutID: hostedExecNextID}
	r := Receipt{Version: 1, NamespaceID: l.owner.ns.ID, RepoID: l.owner.ns.RepoID, OperationID: hostedExecSiblingID, Intent: OriginalIntent{Action: registerExistingAction, SourceDir: native.Intent.SourceDir, DataRoot: native.Intent.DataRoot, StateRoot: native.Intent.StateRoot, Params: hostedStateJSON(t, p)}, Plan: Plan{Version: Version, Action: registerExistingAction, OperationID: hostedExecSiblingID, RepoID: l.owner.ns.RepoID, SourceDir: native.Intent.SourceDir, InventoryRevision: snapshot.Revision, Path: checkout.Path, CheckoutRef: checkout.CheckoutRef, Branch: checkout.Branch, BaseCommit: checkout.Head, ParentPath: filepath.Dir(checkout.Path), ParentIdentity: parent}, Revision: 1, Status: "complete", OwnerEpoch: l.owner.epoch, Phases: emptyPhases(), RegistryID: reg.ID, ProposedCheckoutID: p.ProposedCheckoutID, CheckoutID: p.ProposedCheckoutID, CheckoutRef: checkout.CheckoutRef, ExistingRegistration: &existingRegistrationEvidence{Version: 1, RootIdentity: root, AdminIdentity: admin, AdminRole: "main", Main: true, Detached: checkout.Detached, Unconfigured: absence}}
	r.Plan.Warnings = []string{}
	switch state {
	case "complete":
	case "prepared-before-registry", "prepared-after-registry":
		r.Status, r.CheckoutID, r.CheckoutRef = "prepared", "", ""
	default:
		t.Fatalf("unsupported registration fixture state %q", state)
	}
	hostedStateRehash(t, &r)
	if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, r)}); err != nil {
		t.Fatal("invalid typed registration fixture", err)
	}
	if state != "prepared-before-registry" {
		entry := CheckoutRegistration{ID: p.ProposedCheckoutID, RegistrationOperationID: r.OperationID, OriginKind: registerExistingAction, Path: r.Plan.Path, CheckoutRef: r.Plan.CheckoutRef, Branch: r.Plan.Branch, Head: r.Plan.BaseCommit, Retired: retired}
		reg.Version, reg.Revision = 2, reg.Revision+1
		reg.Entries = append(reg.Entries, entry)
		if _, err := decodeRegistry(l.owner.ns, StateFile{Data: hostedStateJSON(t, reg)}); err != nil || !registrationEntryMatches(r, entry) {
			t.Fatal("invalid v2 registration fixture", err)
		}
	}
	if err := l.owner.withOwner(func() error {
		if err := l.save(r, nil); err != nil {
			return err
		}
		if state != "prepared-before-registry" {
			if err := NewRegistry(l.owner).save(reg, &file); err != nil {
				return err
			}
		}
		_, _, _, _, err := readRegistryScope(l.owner.ns)
		return err
	}); err != nil {
		t.Fatal("publish joined v2 history fixture", err)
	}
	return r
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

func TestRetiredRegistryV2AndTombstonesRemainReadableWithoutRewrite(t *testing.T) {
	for _, retired := range []bool{false, true} {
		root, e, native := hostedStateFixture(t, false)
		l := reconciliationAcquire(t, root, e)
		nativeFile, err := readNamespaceReceipt(l.owner.ns, native.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		r := retiredRegistration(t, l, native, retired)
		if r.Phases != emptyPhases() || r.SettledCreate != nil || r.AttachmentConsent != nil || r.AttachmentEffects != nil || r.WorkerEpoch != "" {
			t.Fatal("registration fabricated native execution evidence")
		}
		ns := l.owner.ns
		if err := l.owner.Close(); err != nil {
			t.Fatal(err)
		}
		before := removalAdmissionSnapshot(t, root, e.StateRoot, native.Plan.Path)
		reg, err := ObserveRegistry(fixtureContext(t), e, root)
		if err != nil || reg.Version != 2 || len(reg.Entries) != 2 || reg.Entries[1].Retired != retired || reg.Entries[1].OperationID != "" || checkoutOriginOperationID(reg.Entries[1]) != r.OperationID {
			t.Fatal("v2 origin or tombstone lost", reg, err)
		}
		got, err := InspectOperation(fixtureContext(t), e, root, r.OperationID)
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Fatal("retained registration not inspectable", err)
		}
		afterNative, err := readNamespaceReceipt(ns, native.OperationID)
		if err != nil || !sameStateFile(nativeFile, afterNative) {
			t.Fatal("v2 fixture or inspection rewrote native create", err)
		}
		removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, native.Plan.Path))
	}
}

func TestRetiredPreparedRegistrationNeverCompletesOrResumes(t *testing.T) {
	for _, state := range []string{"prepared-before-registry", "prepared-after-registry"} {
		t.Run(state, func(t *testing.T) {
			root, e, native := hostedStateFixture(t, false)
			l := reconciliationAcquire(t, root, e)
			r := retiredRegistrationState(t, l, native, false, state)
			reg, _, _, stamp, err := readRegistryScope(l.owner.ns)
			if err != nil || len(reg.Entries) != map[string]int{"prepared-before-registry": 1, "prepared-after-registry": 2}[state] {
				t.Fatal("invalid prepared registration publication boundary", reg, err)
			}
			if r.Status != "prepared" || r.CheckoutID != "" || r.CheckoutRef != "" || existingRegistrationReady(r) {
				t.Fatal("prepared registration supplied completion authority", r)
			}
			p, err := decodeExistingRegistrationParams(r.Intent)
			if err != nil {
				t.Fatal(err)
			}
			review := existingRegistrationReview{Intent: r.Intent, Plan: r.Plan, Evidence: *r.ExistingRegistration, NamespaceID: r.NamespaceID, ScopeDigest: stamp}
			ns := l.owner.ns
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			req := checkpointRequest(t, root, "open", p.OriginalOpen)
			req.OperationID = r.OperationID
			apply := req
			apply.Apply = true
			saved := publicSavedApply(t, publicPlanReply(req, r.Plan, publicPlanEvidence{Open: &p.OriginalOpen, Registration: &review}))
			inspect := checkpointRequest(t, root, "operation.inspect", InspectParams{OperationID: r.OperationID})
			before := removalAdmissionSnapshot(t, root, ns.Root, native.Plan.Path)
			observed, err := e.readHistoricalOperation(fixtureContext(t), root, r.OperationID)
			if err != nil || !reflect.DeepEqual(observed, r) {
				t.Fatal("strict historical read lost prepared registration", err)
			}
			for _, request := range []Request{req, apply, saved, inspect} {
				got := e.Handle(fixtureContext(t), request)
				if !got.Historical || got.Disposition != "partial" || !reflect.DeepEqual(got.Receipt, &r) || got.PresentationReceipt != nil || got.Plan != nil || got.Phases == nil || *got.Phases != emptyPhases() {
					t.Fatal("prepared registration completed, resumed, or lost historical state", got)
				}
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, ns.Root, native.Plan.Path))
			createAbsent(t, filepath.Join(ns.Root, "operations", registrationPresentationID(r.OperationID)+".json"))
		})
	}
}
