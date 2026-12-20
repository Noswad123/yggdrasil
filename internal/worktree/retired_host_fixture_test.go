//go:build linux || darwin

package worktree

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const hostedExecID = "a1111111-1111-4111-8111-111111111111"
const hostedExecNextID = "a2222222-2222-4222-8222-222222222222"
const hostedExecSiblingID = "a3333333-3333-4333-8333-333333333333"
const hostedExecObservationID = "a4444444-4444-4444-8444-444444444444"

var hostStateDest = hostDestination{AdapterID: "state-fixture", EndpointID: "local", HostInstance: "instance-1"}

func hostedStateFixture(t *testing.T, initialized bool) (root string, e Engine, parent Receipt) {
	t.Helper()
	var storage string
	if initialized {
		root, e, storage, _ = attachmentFixture(t)
	} else {
		root, e, storage = checkpointFixture(t)
	}
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "hosted-parent")}))
	result := e.createReviewed(fixtureContext(t), req)
	if result.Error != nil || result.Disposition != "succeeded" || result.Receipt == nil || !hostedOpenParentReady(*result.Receipt) {
		t.Fatalf("native parent fixture: %+v", result)
	}
	return root, e, *result.Receipt
}

func hostedStateJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hostedStateClone(t *testing.T, r Receipt) Receipt {
	t.Helper()
	var copy Receipt
	if err := strictJSON(hostedStateJSON(t, r), &copy); err != nil {
		t.Fatal(err)
	}
	return copy
}

func hostedStateRehash(t *testing.T, r *Receipt) {
	t.Helper()
	var err error
	r.Intent, r.IntentDigest, err = canonicalIntent(r.Intent)
	if err != nil {
		t.Fatal(err)
	}
	r.Plan.OriginalIntentDigest = r.IntentDigest
	r.Plan.Digest, err = planDigest(r.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if r.SettledCreate != nil {
		r.SettledCreate.WorkerEpoch = r.WorkerEpoch
		r.SettledCreate.ReceiptScopeDigest = settledCreateScope(*r)
	}
}

// Construct retained data, not an executor: the parent supplies actual native
// identity, consent and registry provenance. No provider or retired writer runs.
func retiredHostReceipt(t *testing.T, l *Ledger, parent Receipt, id, state string, edit func(*hostedOpenParams)) Receipt {
	t.Helper()
	target, err := readHostedOpenTarget(l.owner.ns, l.owner.repo, parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Discover(fixtureContext(t), parent.Intent.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	view := projectRegistry(raw, target.registry)
	checkout, code := selectCheckout(view, parent.CheckoutID, "", "")
	if code != "" {
		t.Fatal("native fixture checkout missing", code)
	}
	root, err := PathIdentity(parent.Plan.Path)
	if err != nil {
		t.Fatal(err)
	}
	continuity, err := hostedParentContinuity(parent)
	if err != nil {
		t.Fatal(err)
	}
	p := hostedOpenParams{Version: 1, ParentOperationID: parent.OperationID, ParentIntentDigest: parent.IntentDigest, ParentPlanDigest: parent.Plan.Digest, ConsentDigest: digest(string(hostedStateJSON(t, parent.AttachmentConsent))), RegistryID: target.registry.ID, CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, Destination: hostStateDest, Mode: "create"}
	if parent.Intent.Action == registerExistingAction {
		p.ParentKind = registerExistingAction
	}
	if edit != nil {
		edit(&p)
	}
	evidence := &hostedOpenEvidence{Version: 1, ParentRevision: parent.Revision, ParentIdentityDigest: digest("hosted-open-parent", target.parentFile.Identity), ParentReceiptDigest: digest(string(target.parentFile.Data)), ParentContinuityDigest: continuity, ReviewScopeDigest: target.recordScopeDigest, RootIdentityDigest: digest("hosted-open-root", root), Profile: hostCapabilities{Version: 1, Destination: p.Destination, Platforms: []string{"darwin", "linux"}, Modes: []string{"create", "reuse"}, References: hostReferenceProfile{Workspace: true}}, TopologyRevision: "topology-1"}
	r := Receipt{Version: 1, NamespaceID: l.owner.ns.ID, RepoID: l.owner.ns.RepoID, OperationID: id, Intent: OriginalIntent{Action: hostedOpenAction, SourceDir: parent.Intent.SourceDir, DataRoot: parent.Intent.DataRoot, StateRoot: parent.Intent.StateRoot, Params: hostedStateJSON(t, p)}, Plan: parent.Plan, Revision: 1, Status: "prepared", OwnerEpoch: l.owner.epoch, Phases: emptyPhases(), HostedOpen: evidence}
	if parent.AttachmentConsent != nil {
		consent := *parent.AttachmentConsent
		r.AttachmentConsent = &consent
	}
	r.Plan.Action, r.Plan.OperationID = hostedOpenAction, id
	r.Plan.BranchMode, r.Plan.Mode, r.Plan.Force, r.Plan.QuiescenceAck, r.Plan.Evidence = "", "", false, nil, nil
	r.Plan.CheckoutRef = parent.CheckoutRef
	r.Plan.InventoryRevision, r.Plan.Branch, r.Plan.BaseCommit = view.Revision, checkout.Branch, checkout.Head
	r.Plan.Warnings = []string{}
	hostedStateRehash(t, &r)
	call, err := hostedOpenCall(r)
	if err != nil {
		t.Fatal(err)
	}
	observation := hostBindingObservation{Version: 1, Call: call, State: "absent", TopologyRevision: evidence.TopologyRevision}
	if p.Mode == "reuse" {
		observation.State, observation.Binding = "fresh", p.ExpectedBinding
	}
	if err := validateHostBindingObservation(observation, call, evidence.Profile.References); err != nil {
		t.Fatal(err)
	}
	evidence.BindingObservationDigest = digest("hosted-open-binding", string(hostedStateJSON(t, observation)))
	switch state {
	case "prepared":
	case "applying":
		r.Revision = 2
		r.WorkerEpoch, r.Status, r.PendingPhase, r.Phases.Presentation.State = r.OwnerEpoch, "applying", "presentation", "unknown"
	case "succeeded", "failed", "unknown":
		r = hostedStateComplete(t, r, state)
		r.Revision = 3
	default:
		t.Fatalf("unsupported historical fixture state %q", state)
	}
	if _, err := decodeReceipt(l.owner.ns, id, StateFile{Data: hostedStateJSON(t, r)}); err != nil {
		t.Fatal("invalid historical fixture", err)
	}
	return r
}

func hostedStateComplete(t *testing.T, r Receipt, outcome string) Receipt {
	t.Helper()
	r = hostedStateClone(t, r)
	r.WorkerEpoch, r.Status, r.PendingPhase = r.OwnerEpoch, "complete", ""
	r.Phases.Presentation.State = outcome
	call, err := hostedOpenCall(r)
	if err != nil {
		t.Fatal(err)
	}
	reply := hostPresentationReply{Version: 1, Call: call, Outcome: outcome, Settled: outcome != "unknown", Effect: "none"}
	switch outcome {
	case "succeeded":
		reply.Effect = "created"
		reply.Binding = &hostBinding{Destination: call.Destination, AssociationRevision: "association-1", References: hostReferences{Workspace: "workspace-1"}}
		p, err := decodeHostedOpenParams(r.Intent)
		if err != nil {
			t.Fatal(err)
		}
		if p.Mode == "reuse" {
			reply.Effect, reply.Binding = "reused", p.ExpectedBinding
		}
	case "failed":
		r.ErrorCode = "host_failed"
	case "unknown":
		r.Status, r.PendingPhase, r.ErrorCode, reply.Effect = "uncertain", "presentation", "host_unknown", "unknown"
	default:
		t.Fatalf("unsupported historical outcome %q", outcome)
	}
	r.HostedOpen.Result = &reply
	if err := validateHostedOpenReceipt(r); err != nil {
		t.Fatal("invalid retained result", err)
	}
	return r
}

func retiredHostSave(t *testing.T, l *Ledger, r Receipt) {
	t.Helper()
	if err := l.owner.withOwner(func() error {
		reg, _, records, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, r)}); err != nil {
			return err
		}
		if err := validateHostedOpenRelations(reg, append(records, r)); err != nil {
			return err
		}
		return l.save(r, nil)
	}); err != nil {
		t.Fatal("publish validated owned history fixture", err)
	}
}

// Raw mutation preserves omissions: typed bool marshaling must not repair them.
func hostedStateMutateJSON(t *testing.T, raw []byte, path []string, name, change string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if len(path) != 0 {
		fields[path[0]] = hostedStateMutateJSON(t, fields[path[0]], path[1:], name, change)
		return hostedStateJSON(t, fields)
	}
	value := fields[name]
	switch change {
	case "missing":
		delete(fields, name)
	case "null":
		fields[name] = json.RawMessage("null")
	case "case":
		delete(fields, name)
		fields[strings.ToUpper(name)] = value
	case "alias":
		fields[strings.ToUpper(name)] = value
	case "unknown":
		fields["extra"] = json.RawMessage("true")
	}
	b := hostedStateJSON(t, fields)
	if change == "duplicate" {
		b = append(append(b[:len(b)-1], ','), []byte(string(hostedStateJSON(t, name))+":"+string(value)+"}")...)
	}
	return b
}
