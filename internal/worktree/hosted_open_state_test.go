//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/store"
)

var hostStateDest = hostDestination{AdapterID: "state-fixture", EndpointID: "local", HostInstance: "instance-1"}

// This adapter qualifies only metadata reviews. State tests never present a host.
type hostedStateFake struct {
	t    *testing.T
	full bool
}

func (f hostedStateFake) Capabilities(_ context.Context, dest hostDestination) (hostCapabilities, error) {
	return hostCapabilities{Version: 1, Destination: dest, Platforms: []string{"linux", "darwin"}, Modes: []string{"create"}, References: hostReferenceProfile{Workspace: true, Tab: f.full, Pane: f.full, Terminal: f.full, RuntimeGeneration: f.full}}, nil
}

func (f hostedStateFake) InspectBinding(_ context.Context, req hostBindingRequest) (hostBindingObservation, error) {
	return hostBindingObservation{Version: 1, Call: req.Call, State: "absent", TopologyRevision: "topology-1"}, nil
}

func (f hostedStateFake) Present(context.Context, hostPresentRequest) (hostPresentationReply, error) {
	f.t.Fatal("state test invoked Present")
	return hostPresentationReply{}, ErrStateBlocked
}

func (f hostedStateFake) InspectPresentation(context.Context, hostPresentationRequest) (hostPresentationObservation, error) {
	f.t.Fatal("state test inspected a real presentation")
	return hostPresentationObservation{}, ErrStateBlocked
}

func (f hostedStateFake) CheckRemoval(context.Context, hostRemovalRequest) (hostRemovalObservation, error) {
	f.t.Fatal("state test invoked host removal checker")
	return hostRemovalObservation{}, ErrStateBlocked
}

// Shared with executor tests: a registered, ready direct create and no held owner.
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
	if result.Error != nil || result.Disposition != "succeeded" || result.Receipt == nil {
		t.Fatalf("create fixture: %+v", result)
	}
	parent = *result.Receipt
	if !hostedOpenParentReady(parent) || parent.RegistryID == "" || parent.CheckoutID == "" {
		t.Fatal("fixture is not a registered ready direct create")
	}
	// Verify the executor released ownership, without creating a namespace.
	o, err := AcquireOwner(fixtureContext(t), e, root, false)
	if err != nil {
		t.Fatal("fixture retained owner", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	return root, e, parent
}

func hostedStateReview(t *testing.T, root string, e Engine, parent Receipt, id string) hostedOpenReview {
	t.Helper()
	catalog, err := newHostCatalog([]hostEndpoint{{Destination: hostStateDest, Adapter: hostedStateFake{t: t}}})
	if err != nil {
		t.Fatal(err)
	}
	review, err := e.reviewHostedOpen(fixtureContext(t), root, id, parent.CheckoutID, hostStateDest, catalog)
	if err != nil {
		t.Fatal("review hosted open", err)
	}
	continuity, err := hostedParentContinuity(parent)
	if err != nil || review.Evidence.ParentContinuityDigest != continuity {
		t.Fatal("review omitted frozen parent continuity", err)
	}
	return review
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
	if err := json.Unmarshal(hostedStateJSON(t, r), &copy); err != nil {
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
		// Deliberately rewritten test records must remain independently valid;
		// continuity fencing, not a stale witness checksum, is under test here.
		witness := *r.SettledCreate
		witness.WorkerEpoch = r.WorkerEpoch
		witness.ReceiptScopeDigest = settledCreateScope(*r)
		r.SettledCreate = &witness
	}
}

func hostedStatePrepare(t *testing.T, l *Ledger, review hostedOpenReview, parent Receipt) (r Receipt, file StateFile) {
	t.Helper()
	if err := l.owner.withOwner(func() error {
		var err error
		r, file, err = l.prepareHostedOpenLocked(review, parent)
		return err
	}); err != nil {
		t.Fatal("prepare hosted open", err)
	}
	if r.HostedOpen.ParentContinuityDigest != review.Evidence.ParentContinuityDigest {
		t.Fatal("prepare changed frozen parent continuity")
	}
	return r, file
}

func hostedStateBegin(t *testing.T, l *Ledger, r Receipt, file StateFile) (ticket hostedOpenTicket, pending Receipt) {
	t.Helper()
	if err := l.owner.withOwner(func() error {
		var err error
		ticket, pending, err = l.beginHostedOpenLocked(r, file)
		return err
	}); err != nil {
		t.Fatal("begin hosted open", err)
	}
	if pending.HostedOpen.ParentContinuityDigest != r.HostedOpen.ParentContinuityDigest {
		t.Fatal("pending ticket publication changed frozen parent continuity")
	}
	return ticket, pending
}

func hostedStateReply(t *testing.T, r Receipt, outcome string) hostPresentationReply {
	t.Helper()
	call, err := hostedOpenCall(r)
	if err != nil {
		t.Fatal(err)
	}
	reply := hostPresentationReply{Version: 1, Call: call, Outcome: outcome, Settled: outcome != "unknown", Effect: "none"}
	switch outcome {
	case "succeeded":
		reply.Effect = "created"
		reply.Binding = &hostBinding{Destination: call.Destination, AssociationRevision: "association-1", References: hostReferences{Workspace: "workspace-1"}}
	case "unknown":
		reply.Effect = "unknown"
	}
	return reply
}

func hostedStateComplete(t *testing.T, r Receipt, outcome string) Receipt {
	t.Helper()
	r = hostedStateClone(t, r)
	r.WorkerEpoch, r.Status, r.PendingPhase = r.OwnerEpoch, "complete", ""
	r.Phases.Presentation.State = outcome
	reply := hostedStateReply(t, r, outcome)
	r.HostedOpen.Result = &reply
	switch outcome {
	case "failed":
		r.ErrorCode = "host_failed"
	case "unknown":
		r.Status, r.PendingPhase, r.ErrorCode = "uncertain", "presentation", "host_unknown"
	}
	if err := validateHostedOpenReceipt(r); err != nil {
		t.Fatal("invalid retained fixture", err)
	}
	return r
}

// Mutate raw objects, so omitted false flags cannot be filled by typed marshaling.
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

func TestHostedOpenStateStrictParams(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(review.Intent.Params, &fields); err != nil || len(fields) != 10 {
		t.Fatal("expected exactly ten required params", err)
	}
	if review.Intent.Action != hostedOpenAction || review.Intent.SourceDir != root || review.Intent.DataRoot != e.DataRoot || review.Intent.StateRoot != e.StateRoot {
		t.Fatal("review lost actual source or execution roots")
	}
	for name := range fields {
		for _, change := range []string{"missing", "null", "case", "alias", "duplicate", "unknown"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				intent := review.Intent
				intent.Params = hostedStateMutateJSON(t, intent.Params, nil, name, change)
				if _, err := decodeHostedOpenParams(intent); err == nil {
					t.Fatal("invalid params decoded")
				}
				if _, _, err := canonicalIntent(intent); err == nil {
					t.Fatal("invalid params canonicalized")
				}
			})
		}
	}
	for name, value := range map[string]any{"version": 2, "mode": "reuse", "parent_operation_id": "bad", "registry_id": "bad", "checkout_id": "bad", "checkout_ref": "", "parent_intent_digest": "BAD", "parent_plan_digest": strings.Repeat("A", 64), "consent_digest": "bad", "extra_root": root} {
		t.Run("invalid/"+name, func(t *testing.T) {
			var copy map[string]json.RawMessage
			if err := json.Unmarshal(review.Intent.Params, &copy); err != nil {
				t.Fatal(err)
			}
			copy[name] = hostedStateJSON(t, value)
			intent := review.Intent
			intent.Params = hostedStateJSON(t, copy)
			if _, err := decodeHostedOpenParams(intent); err == nil {
				t.Fatal("invalid param value accepted")
			}
		})
	}
}

func TestHostedOpenStateStrictEvidenceAndRequiredFalseFlags(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, _ := hostedStatePrepare(t, l, review, parent)
	complete := hostedStateComplete(t, r, "succeeded")
	var evidence map[string]json.RawMessage
	if err := json.Unmarshal(hostedStateJSON(t, r.HostedOpen), &evidence); err != nil || len(evidence) != 10 {
		t.Fatal("expected exactly ten required evidence fields before result", err)
	}
	for level, names := range map[string][]string{
		"":                   {"version", "parent_revision", "parent_identity_digest", "parent_receipt_digest", "parent_continuity_digest", "review_scope_digest", "root_identity_digest", "profile", "topology_revision", "binding_observation_digest"},
		"profile":            {"version", "destination", "platforms", "modes", "references"},
		"profile/references": {"workspace", "tab", "pane", "terminal", "runtime_generation"},
		"result":             {"version", "call", "outcome", "settled", "effect"},
	} {
		for _, name := range names {
			for _, change := range []string{"missing", "null", "case", "alias", "duplicate", "unknown"} {
				t.Run(level+"/"+name+"/"+change, func(t *testing.T) {
					path := []string{"hosted_open_evidence"}
					if level != "" {
						path = append(path, strings.Split(level, "/")...)
					}
					raw := hostedStateMutateJSON(t, hostedStateJSON(t, complete), path, name, change)
					if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: raw}); err != ErrStateBlocked {
						t.Fatal("incomplete or non-closed evidence decoded", err)
					}
				})
			}
		}
	}
	for _, valid := range []Receipt{r, complete} {
		if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, valid)}); err != nil {
			t.Fatal("optional result absent/present did not round trip", err)
		}
	}
	for _, invalid := range []string{"", "bad", strings.Repeat("A", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		bad := hostedStateClone(t, r)
		bad.HostedOpen.ParentContinuityDigest = invalid
		if _, err := decodeReceipt(l.owner.ns, bad.OperationID, StateFile{Data: hostedStateJSON(t, bad)}); err != ErrStateBlocked {
			t.Fatal("malformed parent continuity digest decoded", err)
		}
	}
}

func TestHostedOpenStateParentContinuityNormalizesOnlyObservationEnvelope(t *testing.T) {
	// Pure hashing contract: no Git, store, owner, or schema admission is involved.
	parent := Receipt{Version: 1, OperationID: checkpointOperationID, Revision: 7, OwnerEpoch: reconciliationAttemptA, WorkerEpoch: reconciliationAttemptB, Status: "complete", Phases: emptyPhases(), AttachmentEffects: &AttachmentEffects{Changed: true, LinksCreated: 2, ReleaseHealthy: true}, AttachmentConsent: &store.AttachmentConsent{}, LatestReconciliation: &reconciliationRecord{AppliedRevision: 7, PublishingEpoch: reconciliationAttemptA}}
	parent.Phases.Git.State, parent.Phases.Attachment.State = "succeeded", "succeeded"
	before := hostedStateJSON(t, parent)
	want, err := hostedParentContinuity(parent)
	if err != nil || !reconciliationHash(want) {
		t.Fatal("continuity did not produce a bounded hash", err)
	}
	normalized := hostedStateClone(t, parent)
	normalized.Revision, normalized.OwnerEpoch, normalized.LatestReconciliation = 0, "", nil
	if want != digest("hosted-open-parent-continuity.v1", string(hostedStateJSON(t, normalized))) {
		t.Fatal("continuity did not hash the entire normalized parent")
	}
	for name, mutate := range map[string]func(*Receipt){
		"revision":                func(r *Receipt) { r.Revision++ },
		"publishing-owner":        func(r *Receipt) { r.OwnerEpoch = arc47OtherOperation },
		"latest-absent":           func(r *Receipt) { r.LatestReconciliation = nil },
		"latest-publishing-epoch": func(r *Receipt) { r.LatestReconciliation.PublishingEpoch = arc47OtherOperation },
		"latest-observation":      func(r *Receipt) { r.LatestReconciliation.Review.Observation.Target = "present" },
		"combined": func(r *Receipt) {
			r.Revision, r.OwnerEpoch = math.MaxUint64, arc47OtherOperation
			r.LatestReconciliation = &reconciliationRecord{AppliedRevision: math.MaxUint64, PublishingEpoch: arc47OtherOperation, IntentDigest: digest("later observation")}
		},
	} {
		t.Run("excluded/"+name, func(t *testing.T) {
			changed := hostedStateClone(t, parent)
			mutate(&changed)
			if got, err := hostedParentContinuity(changed); err != nil || got != want {
				t.Fatal("observation-only progress changed parent continuity", err)
			}
		})
	}
	for name, mutate := range map[string]func(*Receipt){
		"worker-origin":      func(r *Receipt) { r.WorkerEpoch = arc47OtherOperation },
		"effects-absent":     func(r *Receipt) { r.AttachmentEffects = nil },
		"effects-changed":    func(r *Receipt) { r.AttachmentEffects.Changed = false },
		"effects-count":      func(r *Receipt) { r.AttachmentEffects.LinksCreated++ },
		"effects-release":    func(r *Receipt) { r.AttachmentEffects.ReleaseHealthy = false },
		"git-phase":          func(r *Receipt) { r.Phases.Git.State = "unknown" },
		"attachment-phase":   func(r *Receipt) { r.Phases.Attachment.State = "already_attached" },
		"setup-phase":        func(r *Receipt) { r.Phases.Setup.State = "succeeded" },
		"presentation-phase": func(r *Receipt) { r.Phases.Presentation.State = "unknown" },
		"managed-digest":     func(r *Receipt) { r.ManagedHookDigest = digest("managed hook") },
		"status":             func(r *Receipt) { r.Status = "uncertain" },
		"pending-phase":      func(r *Receipt) { r.PendingPhase = "attachment" },
		"error-code":         func(r *Receipt) { r.ErrorCode = "attachment_blocked" },
		"consent":            func(r *Receipt) { r.AttachmentConsent.Initialized = true },
		"registry":           func(r *Receipt) { r.RegistryID = arc47OtherOperation },
		"checkout":           func(r *Receipt) { r.CheckoutID = arc47OtherOperation },
		"intent":             func(r *Receipt) { r.IntentDigest = digest("other intent") },
		"plan":               func(r *Receipt) { r.Plan.Warnings = []string{"changed control fact"} },
		"abandonment":        func(r *Receipt) { r.PreparedAbandonment = &preparedAbandonmentProof{} },
	} {
		t.Run("retained/"+name, func(t *testing.T) {
			changed := hostedStateClone(t, parent)
			mutate(&changed)
			if got, err := hostedParentContinuity(changed); err != nil || got == want {
				t.Fatal("changed parent control fact escaped continuity hash", err)
			}
		})
	}
	if !bytes.Equal(before, hostedStateJSON(t, parent)) {
		t.Fatal("continuity normalization mutated the original parent")
	}
}

func TestHostedOpenStateParentReadiness(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		root, e, parent := hostedStateFixture(t, initialized)
		if !hostedOpenParentReady(parent) {
			t.Fatal("ready direct parent refused")
		}
		if initialized {
			already := hostedStateClone(t, parent)
			already.Phases.Attachment.State = "already_attached"
			already.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true}
			if !hostedOpenParentReady(already) {
				t.Fatal("known already-attached direct parent refused")
			}
			for _, unsafe := range []*AttachmentEffects{nil, {}, {Changed: true, LinksCreated: 1}, {LinksCreated: 1, ReleaseHealthy: true}, {Changed: true, LinksCreated: 129, ReleaseHealthy: true}} {
				bad := hostedStateClone(t, parent)
				bad.AttachmentEffects = unsafe
				if hostedOpenParentReady(bad) {
					t.Fatal("missing or unsafe effects became ready attachment evidence")
				}
			}
		}
		for name, mutate := range map[string]func(*Receipt){
			"retry":       func(r *Receipt) { r.Intent.Action = attachmentRetryAction },
			"failed":      func(r *Receipt) { r.Phases.Attachment.State = "failed" },
			"unknown":     func(r *Receipt) { r.Phases.Attachment.State = "unknown" },
			"inflight":    func(r *Receipt) { r.Status, r.PendingPhase = "applying", "attachment" },
			"legacy":      func(r *Receipt) { r.AttachmentConsent = nil },
			"no-registry": func(r *Receipt) { r.RegistryID = "" },
			"no-checkout": func(r *Receipt) { r.CheckoutID = "" },
			"no-ref":      func(r *Receipt) { r.CheckoutRef = "" },
			"git-unknown": func(r *Receipt) { r.Phases.Git.State = "unknown" },
		} {
			t.Run(name+"/"+parent.Phases.Attachment.State, func(t *testing.T) {
				bad := hostedStateClone(t, parent)
				mutate(&bad)
				if hostedOpenParentReady(bad) {
					t.Fatal("ineligible parent became fresh admission authority")
				}
			})
		}
		// Readiness is historical; retirement is a separate fresh-admission fence.
		l := reconciliationAcquire(t, root, e)
		if err := l.owner.withOwner(func() error {
			reg, file, _, _, err := readRegistryScope(l.owner.ns)
			if err != nil {
				return err
			}
			reg.Entries[0].Retired = true
			reg.Revision++
			return NewRegistry(l.owner).save(reg, &file)
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.owner.Close(); err != nil {
			t.Fatal(err)
		}
		catalog, err := newHostCatalog([]hostEndpoint{{Destination: hostStateDest, Adapter: hostedStateFake{t: t}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.reviewHostedOpen(fixtureContext(t), root, reconciliationAttemptA, parent.CheckoutID, hostStateDest, catalog); err == nil {
			t.Fatal("retired registration admitted a new hosted open")
		}
	}
}

func TestHostedOpenStateTypedLifecycleAndGenericBoundary(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, true)
			review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
			l := reconciliationAcquire(t, root, e)
			parentFile, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			registryFile, err := readNamespaceRegistry(l.owner.ns)
			if err != nil {
				t.Fatal(err)
			}
			manifest, pin, ns := l.owner.manifest, l.owner.pin, l.owner.ns
			if _, err := l.Prepare(review.Intent, review.Plan); err != ErrOperationConflict {
				t.Fatal("generic prepare minted hosted authority", err)
			}
			r, file := hostedStatePrepare(t, l, review, parent)
			if r.HostedOpen == nil || r.HostedOpen.Result != nil || r.AttachmentConsent == parent.AttachmentConsent || !reflect.DeepEqual(r.AttachmentConsent, parent.AttachmentConsent) || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.Phases != emptyPhases() {
				t.Fatal("hosted prepare acquired creation authority or lost copied consent")
			}
			for _, phase := range []string{"git", "attachment", "presentation"} {
				if _, _, err := l.BeginPhase(r.OperationID, r.Revision, phase); err != ErrOperationConflict {
					t.Fatal("generic begin minted hosted worker", phase, err)
				}
			}
			if phaseSlot(&r.Phases, "presentation") != nil || preparedUnstarted(r) {
				t.Fatal("presentation acquired generic phase/abandonment authority")
			}
			if _, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationAttemptB); err == nil {
				t.Fatal("new kind admitted prepared abandonment intent")
			}
			abandon := preparedAbandonmentReview{Version: 1, Mode: "abandon_unstarted", Reason: "operator_request", Kind: hostedOpenAction, NamespaceID: r.NamespaceID, RepoID: r.RepoID, OperationID: r.OperationID, OriginalIntentDigest: r.IntentDigest, AttemptID: reconciliationAttemptB, ExpectedRevision: r.Revision, ReceiptIdentityDigest: digest("identity"), ReceiptDigest: digest(string(file.Data)), ScopeDigest: digest("scope")}
			if _, err := preparedAbandonmentIntent(abandon); err != ErrOperationConflict {
				t.Fatal("new abandonment intent accepted hosted kind", err)
			}
			ticket, pending := hostedStateBegin(t, l, r, file)
			if _, err := l.FinishPhase(ticket.Worker, "succeeded"); err != ErrOperationConflict {
				t.Fatal("generic finish accepted typed hosted worker", err)
			}
			if pending.Status != "applying" || pending.PendingPhase != "presentation" || pending.Phases.Presentation.State != "unknown" {
				t.Fatal("pending publication did not fence presentation")
			}
			reply := hostedStateReply(t, pending, outcome)
			code := map[string]string{"failed": "host_failed", "unknown": "host_unknown"}[outcome]
			var final Receipt
			if err := l.owner.withOwner(func() error {
				var err error
				final, err = l.finishHostedOpenLocked(ticket, reply, code)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(final, arc47Read(t, l.owner, final.OperationID)) {
				t.Fatal("ACK result differs from durable receipt")
			}
			if final.HostedOpen.ParentContinuityDigest != pending.HostedOpen.ParentContinuityDigest {
				t.Fatal("ACK changed frozen parent continuity")
			}
			if reply.Binding != nil {
				reply.Binding.References.Workspace = "producer-mutated-after-ACK"
				if final.HostedOpen.Result.Binding.References.Workspace != "workspace-1" {
					t.Fatal("retained result aliases producer binding")
				}
			}
			for _, got := range []Receipt{r, pending, final} {
				decoded, err := decodeReceipt(ns, got.OperationID, StateFile{Data: hostedStateJSON(t, got)})
				if err != nil || !reflect.DeepEqual(decoded, got) || got.Phases.Git.State != "not_attempted" || got.Phases.Attachment.State != "not_attempted" || got.Phases.Setup.State != "not_requested" {
					t.Fatal("presentation changed another phase or failed round trip", err)
				}
			}
			if outcome == "unknown" && (final.Status != "uncertain" || final.PendingPhase != "presentation") || outcome != "unknown" && (final.Status != "complete" || final.PendingPhase != "") {
				t.Fatal("settlement lost durable pending/terminal facts")
			}
			if err := l.owner.withOwner(func() error {
				_, err := l.finishHostedOpenLocked(ticket, reply, code)
				return err
			}); err != ErrStaleReceipt {
				t.Fatal("stale ticket acknowledged twice", err)
			}
			afterParent, err := readNamespaceReceipt(ns, parent.OperationID)
			if err != nil || !sameStateFile(parentFile, afterParent) || !bytes.Equal(parentFile.Data, afterParent.Data) {
				t.Fatal("hosted lifecycle rewrote parent", err)
			}
			afterRegistry, err := readNamespaceRegistry(ns)
			if err != nil || !sameStateFile(registryFile, afterRegistry) || !bytes.Equal(registryFile.Data, afterRegistry.Data) || l.owner.ns != ns || !sameStateFile(manifest, l.owner.manifest) || !sameStateFile(pin, l.owner.pin) {
				t.Fatal("hosted lifecycle allocated namespace/checkout or rewrote registry", err)
			}
			loaded, afterManifest, afterPin, err := loadNamespace(e, l.owner.repo)
			if err != nil || loaded != ns || !sameStateFile(manifest, afterManifest) || !sameStateFile(pin, afterPin) || !bytes.Equal(manifest.Data, afterManifest.Data) || !bytes.Equal(pin.Data, afterPin.Data) {
				t.Fatal("hosted lifecycle replaced namespace identity or bytes", err)
			}
		})
	}
}

func TestHostedOpenStateForbiddenAuthorityAndMalformedResults(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, _ := hostedStatePrepare(t, l, review, parent)
	for name, mutate := range map[string]func(*Receipt){
		"git":         func(r *Receipt) { r.Phases.Git.State = "succeeded" },
		"attachment":  func(r *Receipt) { r.Phases.Attachment.State = "succeeded" },
		"setup":       func(r *Receipt) { r.Phases.Setup.State = "succeeded" },
		"registry":    func(r *Receipt) { r.RegistryID = parent.RegistryID },
		"proposal":    func(r *Receipt) { r.ProposedCheckoutID = parent.CheckoutID },
		"checkout":    func(r *Receipt) { r.CheckoutID = parent.CheckoutID },
		"ref":         func(r *Receipt) { r.CheckoutRef = parent.CheckoutRef },
		"effects":     func(r *Receipt) { r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true} },
		"hook":        func(r *Receipt) { r.ManagedHookDigest = digest("hook") },
		"latest":      func(r *Receipt) { r.LatestReconciliation = &reconciliationRecord{} },
		"abandonment": func(r *Receipt) { r.PreparedAbandonment = &preparedAbandonmentProof{} },
		"removal":     func(r *Receipt) { r.Removal = &removalEvidence{} },
		"evidence":    func(r *Receipt) { r.HostedOpen = nil },
	} {
		t.Run(name, func(t *testing.T) {
			bad := hostedStateClone(t, r)
			mutate(&bad)
			if _, err := decodeReceipt(l.owner.ns, bad.OperationID, StateFile{Data: hostedStateJSON(t, bad)}); err != ErrStateBlocked {
				t.Fatal("forbidden hosted authority decoded", err)
			}
		})
	}
	success := hostedStateComplete(t, r, "succeeded")
	for name, mutate := range map[string]func(*hostPresentationReply){
		"unsettled":         func(r *hostPresentationReply) { r.Settled = false },
		"workspace-missing": func(r *hostPresentationReply) { r.Binding.References.Workspace = "" },
		"extra-tab":         func(r *hostPresentationReply) { r.Binding.References.Tab = "tab-1" },
		"label-not-id":      func(r *hostPresentationReply) { r.Binding.References.Workspace = "Workspace One" },
		"non-ascii":         func(r *hostPresentationReply) { r.Binding.References.Workspace = "workspace-\u00e9" },
		"wrong-instance":    func(r *hostPresentationReply) { r.Binding.Destination.HostInstance = "other" },
		"wrong-call":        func(r *hostPresentationReply) { r.Call.OperationID = reconciliationAttemptB },
		"no-binding":        func(r *hostPresentationReply) { r.Binding = nil },
		"effect":            func(r *hostPresentationReply) { r.Effect = "none" },
	} {
		t.Run("result/"+name, func(t *testing.T) {
			bad := hostedStateClone(t, success)
			mutate(bad.HostedOpen.Result)
			if _, err := decodeReceipt(l.owner.ns, bad.OperationID, StateFile{Data: hostedStateJSON(t, bad)}); err != ErrStateBlocked {
				t.Fatal("malformed success decoded", err)
			}
		})
	}
}

func TestHostedOpenStateCrossKindEvidenceRejected(t *testing.T) {
	for _, kind := range []string{"create", "attachment_retry", "remove", "abandonment"} {
		t.Run(kind, func(t *testing.T) {
			fixtureKind := kind
			if kind == "abandonment" {
				fixtureKind = "create"
			}
			_, _, l, r := abandonmentFixture(t, fixtureKind)
			if kind == "abandonment" {
				r = abandonmentStateApply(t, l, r)
			}
			if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, r)}); err != nil {
				t.Fatal("invalid baseline cross-kind fixture", err)
			}
			r.HostedOpen = &hostedOpenEvidence{Version: 1}
			if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, r)}); err != ErrStateBlocked {
				t.Fatal("cross-kind hosted pointer decoded", err)
			}
		})
	}
}

func TestHostedOpenStateRelationsAndHistoricalCreationHead(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, _ := hostedStatePrepare(t, l, review, parent)
	reg, _, _, _, err := readRegistryScope(l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"missing-parent", "retry-parent", "intent-digest", "plan-digest", "continuity-digest", "consent", "data-root", "state-root", "creation-id", "checkout-id", "checkout-ref", "registry-id", "entry-ref", "entry-creation", "entry-head", "entry-branch", "future-parent-revision"} {
		t.Run(change, func(t *testing.T) {
			bad, p := hostedStateClone(t, r), hostedStateClone(t, parent)
			registry := reg
			registry.Entries = append([]CheckoutRegistration(nil), reg.Entries...)
			params, err := decodeHostedOpenParams(bad.Intent)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "missing-parent":
				p.OperationID = reconciliationAttemptB
			case "retry-parent":
				p.Intent.Action = attachmentRetryAction
			case "intent-digest":
				params.ParentIntentDigest = digest("wrong intent")
			case "plan-digest":
				params.ParentPlanDigest = digest("wrong plan")
			case "continuity-digest":
				bad.HostedOpen.ParentContinuityDigest = digest("wrong parent continuity")
			case "consent":
				bad.AttachmentConsent.ConfigDigest = digest("new capture is not old consent")
				params.ConsentDigest = digest(string(hostedStateJSON(t, bad.AttachmentConsent)))
			case "data-root":
				bad.Intent.DataRoot += "-other"
			case "state-root":
				bad.Intent.StateRoot += "-other"
			case "creation-id":
				bad.ProposedCheckoutID = parent.CheckoutID
			case "checkout-id":
				params.CheckoutID = reconciliationAttemptB
			case "checkout-ref":
				params.CheckoutRef = digest("other checkout")
			case "registry-id":
				params.RegistryID = reconciliationAttemptB
			case "entry-ref":
				registry.Entries[0].CheckoutRef = digest("other entry")
			case "entry-creation":
				registry.Entries[0].OperationID = reconciliationAttemptB
			case "entry-head":
				registry.Entries[0].Head = strings.Repeat("a", 40)
			case "entry-branch":
				registry.Entries[0].Branch = "other-branch"
			case "future-parent-revision":
				bad.HostedOpen.ParentRevision = parent.Revision + 1
			}
			bad.Intent.Params = hostedStateJSON(t, params)
			hostedStateRehash(t, &bad)
			if err := validateHostedOpenRelations(registry, []Receipt{p, bad}); err != ErrStateBlocked {
				t.Fatal("bad cross-record relationship accepted", err)
			}
		})
	}
	// The registry preserves creation HEAD/branch, not the checkout's later HEAD.
	current := hostedStateClone(t, r)
	current.Plan.Branch, current.Plan.BaseCommit = "later-branch", strings.Repeat("b", 40)
	hostedStateRehash(t, &current)
	if err := validateHostedOpenRelations(reg, []Receipt{parent, current}); err != nil {
		t.Fatal("current hosted plan incorrectly required historical creation HEAD/branch", err)
	}
	parent.Revision++
	reg.Entries[0].Retired = true
	if err := validateHostedOpenRelations(reg, []Receipt{parent, r}); err != nil {
		t.Fatal("later parent revision/retirement invalidated retained history", err)
	}
}

func TestHostedOpenStateCapacityAndACKAfterOwnerReacquisition(t *testing.T) {
	for _, limit := range []string{"records", "active", "total-bytes", "active-bytes"} {
		t.Run(limit, func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, false)
			review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
			l := reconciliationAcquire(t, root, e)
			if limit == "active" || limit == "active-bytes" {
				intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
				arc47Prepare(t, l, intent, plan)
				if err := l.owner.Close(); err != nil {
					t.Fatal(err)
				}
				review = hostedStateReview(t, root, e, parent, reconciliationAttemptA)
				l = reconciliationAcquire(t, root, e)
			}
			switch limit {
			case "records":
				l.limits.records = 1
			case "active":
				l.limits.active = 1
			case "total-bytes":
				l.limits.totalBytes = int64(len(l.owner.manifest.Data)+len(l.owner.pin.Data)+len(l.owner.lock.Data)+MaxRegistryBytes+maxPlacementPreferencesBytes) + MaxReceiptBytes
			case "active-bytes":
				l.limits.activeBytes = MaxReceiptBytes
			}
			before := fixtureFiles(t, l.owner.ns.Root)
			if err := l.owner.withOwner(func() error {
				_, _, err := l.prepareHostedOpenLocked(review, parent)
				return err
			}); err != ErrCapacityExceeded {
				t.Fatal("retained/active full slots did not count", err)
			}
			checkpointUnchanged(t, l.owner.ns.Root, before)
		})
	}
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, file := hostedStatePrepare(t, l, review, parent)
	ticket, pending := hostedStateBegin(t, l, r, file)
	origin := ticket.Worker.OriginEpoch
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	l = reconciliationAcquire(t, root, e)
	l.limits.records, l.limits.active = 2, 1
	if l.owner.epoch == origin {
		t.Fatal("fixture did not acquire a new owner epoch")
	}
	if err := l.owner.withOwner(func() error {
		records, err := l.all()
		if err != nil {
			return err
		}
		if len(records) != 2 || l.capacity(records) != ErrCapacityExceeded {
			t.Fatal("full ledger still admitted a new slot")
		}
		final, err := l.finishHostedOpenLocked(ticket, hostedStateReply(t, pending, "succeeded"), "")
		if err == nil && (final.WorkerEpoch != origin || final.OwnerEpoch != l.owner.epoch) {
			t.Fatal("ACK refreshed worker origin instead of preserving ticket")
		}
		return err
	}); err != nil {
		t.Fatal("reserved ACK failed at admission capacity", err)
	}
}

func TestHostedOpenStateTicketFencesAndInvalidACK(t *testing.T) {
	for _, change := range []string{"replacement", "origin", "revision", "digest", "unsettled", "wrong-call", "missing-reference"} {
		t.Run(change, func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, false)
			review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
			l := reconciliationAcquire(t, root, e)
			r, file := hostedStatePrepare(t, l, review, parent)
			ticket, pending := hostedStateBegin(t, l, r, file)
			reply := hostedStateReply(t, pending, "succeeded")
			want := ErrStaleReceipt
			switch change {
			case "replacement":
				if err := l.owner.Close(); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
				if err := os.Rename(path, filepath.Join(t.TempDir(), "owned-old-pending.json")); err != nil {
					t.Fatal(err)
				}
				createWrite(t, path, string(ticket.PendingFile.Data), 0600)
				l = reconciliationAcquire(t, root, e)
			case "origin":
				ticket.Worker.OriginEpoch = reconciliationAttemptB
			case "revision":
				ticket.Worker.Revision++
			case "digest":
				ticket.Worker.ReceiptDigest = digest("other pending")
			case "unsettled":
				reply.Settled, want = false, ErrOperationConflict
			case "wrong-call":
				reply.Call.OperationID, want = reconciliationAttemptB, ErrOperationConflict
			case "missing-reference":
				reply.Binding.References.Workspace, want = "", ErrOperationConflict
			}
			before := fixtureFiles(t, l.owner.ns.Root)
			if err := l.owner.withOwner(func() error {
				_, err := l.finishHostedOpenLocked(ticket, reply, "")
				return err
			}); err != want {
				t.Fatal("invalid ACK was not fenced", err, want)
			}
			checkpointUnchanged(t, l.owner.ns.Root, before)
		})
	}
}

func TestHostedOpenStateHistoryAndConservativeRemoval(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, _ := hostedStatePrepare(t, l, review, parent)
	other := hostedStateClone(t, r)
	other.OperationID, other.Plan.OperationID = reconciliationAttemptB, reconciliationAttemptB
	hostedStateRehash(t, &other)
	failed := hostedStateComplete(t, other, "failed")
	for _, state := range []string{"prepared", "applying", "unknown", "succeeded", "failed"} {
		t.Run(state, func(t *testing.T) {
			candidate := hostedStateClone(t, r)
			switch state {
			case "applying":
				candidate.WorkerEpoch, candidate.Status, candidate.PendingPhase, candidate.Phases.Presentation.State = candidate.OwnerEpoch, "applying", "presentation", "unknown"
			case "unknown", "succeeded", "failed":
				candidate = hostedStateComplete(t, candidate, state)
			}
			for _, endpoint := range []string{"same", "new-instance", "other-endpoint"} {
				dest := hostStateDest
				if endpoint == "new-instance" {
					dest.HostInstance = "instance-2"
				} else if endpoint == "other-endpoint" {
					dest.EndpointID = "other"
				}
				var want error
				if state != "failed" && state != "succeeded" {
					want = ErrOperationBusy
				} else if state == "succeeded" && endpoint != "other-endpoint" {
					want = ErrOperationConflict
				}
				for _, records := range [][]Receipt{{candidate, failed}, {failed, candidate}} {
					if err := hostedOpenHistory(records, parent.CheckoutID, dest); err != want {
						t.Fatal("history ignored retained evidence", state, endpoint, err, want)
					}
					if blocked := hostedOpenRemovalBlocked(records, parent.CheckoutID); blocked != (state != "failed") {
						t.Fatal("removal treated host evidence as close/stop authority", state, blocked)
					}
				}
			}
		})
	}
	bad := hostedStateClone(t, failed)
	bad.HostedOpen.Result.Settled = false
	if !hostedOpenRemovalBlocked([]Receipt{bad}, parent.CheckoutID) || hostedOpenHistory([]Receipt{bad}, parent.CheckoutID, hostStateDest) != ErrOperationBusy {
		t.Fatal("failed without positive settlement became no-effect permission")
	}
}

func TestHostedOpenStateExactHeadroomAndNormalizerDoesNotMutateResult(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, file := hostedStatePrepare(t, l, review, parent)
	// Grow only owned metadata. Parent warnings are intentionally not copied by review.
	r.Plan.Warnings = append(r.Plan.Warnings, "")
	hostedStateRehash(t, &r)
	padding := (56 << 10) - len(hostedStateJSON(t, r)) - 1
	if padding <= 0 {
		t.Fatal("fixture exceeds immutable budget")
	}
	r.Plan.Warnings[len(r.Plan.Warnings)-1] = strings.Repeat("w", padding)
	hostedStateRehash(t, &r)
	if len(hostedStateJSON(t, r))+1 != 56<<10 || !receiptAdmissionFits(r) {
		t.Fatal("exact 56 KiB base refused")
	}
	over := hostedStateClone(t, r)
	over.Plan.Warnings[len(over.Plan.Warnings)-1] += "w"
	hostedStateRehash(t, &over)
	if receiptAdmissionFits(over) {
		t.Fatal("56 KiB plus one byte admitted")
	}
	if err := l.owner.withOwner(func() error { return l.save(r, &file) }); err != nil {
		t.Fatal(err)
	}
	var err error
	file, err = readNamespaceReceipt(l.owner.ns, r.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	ticket, pending := hostedStateBegin(t, l, r, file)
	reply := hostedStateReply(t, pending, "succeeded")
	reply.Binding.AssociationRevision = strings.Repeat("x", 128)
	reply.Binding.References.Workspace = strings.Repeat("x", 128)
	if len(hostedStateJSON(t, reply))+len(`,"result":`) > 4096 || maxHostResultBytes != 4096 {
		t.Fatal("whole result field exceeded 4 KiB reservation")
	}
	var final Receipt
	if err := l.owner.withOwner(func() error {
		var err error
		final, err = l.finishHostedOpenLocked(ticket, reply, "")
		return err
	}); err != nil {
		t.Fatal("near-boundary finalization", err)
	}
	result := final.HostedOpen.Result
	before := hostedStateJSON(t, final)
	if !receiptAdmissionFits(final) || !receiptLifecycleGrowthBound(final) || final.HostedOpen.Result != result || !bytes.Equal(before, hostedStateJSON(t, final)) || len(before)+1 > 64<<10 {
		t.Fatal("value normalization mutated original result or exhausted reserve")
	}
	// All legal ASCII references and maximal destination tokens must fit too.
	call := reply.Call
	call.Destination = hostDestination{AdapterID: strings.Repeat("a", 64), EndpointID: strings.Repeat("e", 128), HostInstance: strings.Repeat("i", 128)}
	profile := hostReferenceProfile{Workspace: true, Tab: true, Pane: true, Terminal: true, RuntimeGeneration: true}
	if !hostPresentationResultFits(call, profile) {
		t.Fatal("maximal legal call/profile cannot reserve its result")
	}
	max := strings.Repeat("x", 128)
	maxReply := hostPresentationReply{Version: 1, Call: call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &hostBinding{Destination: call.Destination, AssociationRevision: max, References: hostReferences{Workspace: max, Tab: max, Pane: max, Terminal: max, RuntimeGeneration: max}}}
	if err := validateHostPresentationReply(maxReply, call, profile); err != nil || len(hostedStateJSON(t, maxReply))+len(`,"result":`) > maxHostResultBytes {
		t.Fatal("maximal legal ASCII result exceeded reservation", err)
	}
	maximal := hostedStateClone(t, final)
	maximal.Revision = math.MaxUint64
	if !receiptAdmissionFits(maximal) || !receiptLifecycleGrowthBound(maximal) {
		t.Fatal("maximal revision consumed immutable admission budget")
	}
}

func TestHostedOpenStateCopiesOriginalConsentNotCurrentCapture(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	current, err := store.CaptureAttachmentConsent(fixtureContext(t), root, e.DataRoot)
	if err != nil || current == *parent.AttachmentConsent || !current.Initialized {
		t.Fatal("fixture did not change current capture", err)
	}
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, _ := hostedStatePrepare(t, l, review, parent)
	if *r.AttachmentConsent != *parent.AttachmentConsent || *r.AttachmentConsent == current || r.AttachmentConsent == parent.AttachmentConsent {
		t.Fatal("hosted open recaptured current consent or aliased parent")
	}
}

func TestHostedOpenStateLaterParentObservationAndRetiredHistory(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, file := hostedStatePrepare(t, l, review, parent)
	ticket, pending := hostedStateBegin(t, l, r, file)
	preview := reconciliationPreviewAfterClose(t, root, e, l.owner, reconciliationAttemptB)
	l = reconciliationAcquire(t, root, e)
	reconciliationApply(t, l, preview, parent)
	observed := arc47Read(t, l.owner, parent.OperationID)
	if observed.Revision != parent.Revision+1 || observed.LatestReconciliation == nil {
		t.Fatal("parent did not gain a legitimate observation revision")
	}
	continuity, err := hostedParentContinuity(observed)
	if err != nil || continuity != pending.HostedOpen.ParentContinuityDigest {
		t.Fatal("legitimate parent observation changed frozen continuity", err)
	}
	var final Receipt
	if err := l.owner.withOwner(func() error {
		var err error
		final, err = l.finishHostedOpenLocked(ticket, hostedStateReply(t, pending, "failed"), "host_failed")
		return err
	}); err != nil {
		t.Fatal("directed ACK incorrectly required obsolete parent observation bytes", err)
	}
	if final.HostedOpen.ParentContinuityDigest != pending.HostedOpen.ParentContinuityDigest {
		t.Fatal("ACK replaced continuity with fresh parent evidence")
	}
	if err := l.owner.withOwner(func() error {
		reg, file, _, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		reg.Entries[0].Retired = true
		reg.Revision++
		if err := NewRegistry(l.owner).save(reg, &file); err != nil {
			return err
		}
		_, _, records, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		if len(records) != 2 || !reflect.DeepEqual(arc47Read(t, l.owner, final.OperationID), final) {
			t.Fatal("retirement invalidated or rewrote historical hosted evidence")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	catalog, err := newHostCatalog([]hostEndpoint{{Destination: hostStateDest, Adapter: hostedStateFake{t: t}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.reviewHostedOpen(fixtureContext(t), root, arc47OtherOperation, parent.CheckoutID, hostStateDest, catalog); err == nil {
		t.Fatal("settled no-effect history bypassed fresh retirement fence")
	}
}

func TestHostedOpenStateCurrentHeadAndLargeParentWarnings(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	parent.Plan.Warnings = append(parent.Plan.Warnings, "")
	hostedStateRehash(t, &parent)
	padding := (56 << 10) - len(hostedStateJSON(t, parent)) - 1
	if padding <= 0 {
		t.Fatal("parent fixture already too large")
	}
	parent.Plan.Warnings[len(parent.Plan.Warnings)-1] = strings.Repeat("w", padding)
	hostedStateRehash(t, &parent)
	if len(hostedStateJSON(t, parent))+1 != 56<<10 || !receiptAdmissionFits(parent) {
		t.Fatal("parent metadata did not reach exact immutable boundary")
	}
	if err := l.owner.withOwner(func() error {
		_, file, err := l.load(parent.OperationID)
		if err != nil {
			return err
		}
		return l.save(parent, &file)
	}); err != nil {
		t.Fatal(err)
	}
	parentFile, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	registryFile, err := readNamespaceRegistry(l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, parent.Plan.Path, "checkout", "-b", "hosted-current-branch")
	fixtureGit(t, parent.Plan.Path, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "later hosted fixture HEAD")
	head := fixtureGit(t, parent.Plan.Path, "rev-parse", "HEAD")
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	if head == parent.Plan.BaseCommit || review.Plan.BaseCommit != head || review.Plan.Branch != "hosted-current-branch" || reflect.DeepEqual(review.Plan.Warnings, parent.Plan.Warnings) || len(hostedStateJSON(t, review.Plan)) >= 8<<10 {
		t.Fatal("review copied historical HEAD/branch or oversized parent plan warnings")
	}
	l = reconciliationAcquire(t, root, e)
	r, _ := hostedStatePrepare(t, l, review, parent)
	if err := l.owner.withOwner(func() error {
		reg, _, records, _, err := readRegistryScope(l.owner.ns)
		if err == nil && (reg.Entries[0].Head != parent.Plan.BaseCommit || reg.Entries[0].Branch != parent.Plan.Branch || len(records) != 2 || r.Plan.BaseCommit != head) {
			t.Fatal("current presentation rewrote historical creation registration")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	afterParent, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil || !sameStateFile(parentFile, afterParent) || !bytes.Equal(parentFile.Data, afterParent.Data) {
		t.Fatal("large parent was rewritten", err)
	}
	afterRegistry, err := readNamespaceRegistry(l.owner.ns)
	if err != nil || !sameStateFile(registryFile, afterRegistry) || !bytes.Equal(registryFile.Data, afterRegistry.Data) {
		t.Fatal("large parent admission rewrote registry", err)
	}
}

func TestHostedOpenStateFailedSettlementAdmitsNewIDAndFreezesProfile(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	review := hostedStateReview(t, root, e, parent, reconciliationAttemptA)
	l := reconciliationAcquire(t, root, e)
	r, file := hostedStatePrepare(t, l, review, parent)
	review.Evidence.Profile.Platforms[0] = "changed-producer-array"
	review.Evidence.Profile.Modes[0] = "reuse"
	if r.HostedOpen.Profile.Platforms[0] != "darwin" || r.HostedOpen.Profile.Modes[0] != "create" || !r.HostedOpen.Profile.References.Workspace || r.HostedOpen.Profile.References.Tab {
		t.Fatal("prepared profile retained producer arrays instead of frozen capabilities")
	}
	ticket, pending := hostedStateBegin(t, l, r, file)
	if err := l.owner.withOwner(func() error {
		_, err := l.finishHostedOpenLocked(ticket, hostedStateReply(t, pending, "failed"), "host_failed")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	fresh := hostedStateReview(t, root, e, parent, reconciliationAttemptB)
	l = reconciliationAcquire(t, root, e)
	newReceipt, _ := hostedStatePrepare(t, l, fresh, parent)
	if newReceipt.OperationID == r.OperationID || newReceipt.Status != "prepared" {
		t.Fatal("settled no-effect failure did not allow independent new ID")
	}
}

func TestHostedOpenStatePublicStandaloneOpenAndNoImplicitProvider(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	before := fixtureFiles(t, e.StateRoot)
	r := e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", OpenParams{CheckoutID: parent.CheckoutID}))
	if r.Error != nil || r.Disposition != "succeeded" || r.Checkout == nil || r.Checkout.Path != parent.Plan.Path || r.Receipt != nil || r.Plan != nil {
		t.Fatal("standalone open became hosted presentation", r.Error)
	}
	caps := e.Handle(fixtureContext(t), checkpointRequest(t, root, "capabilities", struct{}{}))
	if caps.Error != nil || caps.Capabilities == nil || !reflect.DeepEqual(caps.Capabilities.ApplyActions, []string{"create", "remove", "operation.retry", "operation.reconcile"}) || caps.Capabilities.PresentationAdapters == nil || len(caps.Capabilities.PresentationAdapters) != 0 {
		t.Fatal("public capabilities advertised internal provider catalog")
	}
	for _, field := range []string{"destination", "mode", "host", "adapter_id"} {
		req := checkpointRequest(t, root, "open", map[string]any{"checkout_id": parent.CheckoutID, field: "create"})
		if got := e.Handle(fixtureContext(t), req); got.Error == nil || got.Error.Code != "invalid_request" {
			t.Fatal("public open accepted host selection", field)
		}
	}
	req := checkpointRequest(t, root, hostedOpenAction, struct{}{})
	if got := e.Handle(fixtureContext(t), req); got.Error == nil || got.Error.Code != "action_unavailable" {
		t.Fatal("internal kind became a public action")
	}
	checkpointUnchanged(t, e.StateRoot, before)
}
