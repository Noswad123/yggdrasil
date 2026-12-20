//go:build linux || darwin

package worktree

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/store"
)

func TestHostedOpenStateStrictParams(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(r.Intent.Params, &fields); err != nil || len(fields) != 10 {
		t.Fatal("expected exactly ten required params", err)
	}
	if r.Intent.Action != hostedOpenAction || r.Intent.SourceDir != root || r.Intent.DataRoot != e.DataRoot || r.Intent.StateRoot != e.StateRoot {
		t.Fatal("fixture lost actual source or execution roots")
	}
	for name := range fields {
		for _, change := range []string{"missing", "null", "case", "alias", "duplicate", "unknown"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				intent := r.Intent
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
			if err := json.Unmarshal(r.Intent.Params, &copy); err != nil {
				t.Fatal(err)
			}
			copy[name] = hostedStateJSON(t, value)
			intent := r.Intent
			intent.Params = hostedStateJSON(t, copy)
			if _, err := decodeHostedOpenParams(intent); err == nil {
				t.Fatal("invalid param value accepted")
			}
		})
	}
}

func TestHostedOpenStateStrictEvidenceAndRequiredFalseFlags(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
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
	_, _, parent := hostedStateFixture(t, true)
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
		"revision":         func(r *Receipt) { r.Revision++ },
		"publishing-owner": func(r *Receipt) { r.OwnerEpoch = hostedExecNextID },
		"latest": func(r *Receipt) {
			r.Revision = math.MaxUint64
			r.LatestReconciliation = &reconciliationRecord{AppliedRevision: math.MaxUint64, PublishingEpoch: hostedExecNextID, IntentDigest: digest("later observation")}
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
		"worker-origin":      func(r *Receipt) { r.WorkerEpoch = hostedExecNextID },
		"effects-absent":     func(r *Receipt) { r.AttachmentEffects = nil },
		"effects-changed":    func(r *Receipt) { r.AttachmentEffects.Changed = !r.AttachmentEffects.Changed },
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
		"consent":            func(r *Receipt) { r.AttachmentConsent.Initialized = false },
		"registry":           func(r *Receipt) { r.RegistryID = hostedExecNextID },
		"checkout":           func(r *Receipt) { r.CheckoutID = hostedExecNextID },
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
		_, _, parent := hostedStateFixture(t, initialized)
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
			"register":    func(r *Receipt) { r.Intent.Action = registerExistingAction },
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
					t.Fatal("ineligible parent became readiness authority")
				}
			})
		}
	}
}

func TestHostedOpenStateForbiddenAuthorityAndMalformedResults(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
	for name, mutate := range map[string]func(*Receipt){
		"git":             func(r *Receipt) { r.Phases.Git.State = "succeeded" },
		"attachment":      func(r *Receipt) { r.Phases.Attachment.State = "succeeded" },
		"setup":           func(r *Receipt) { r.Phases.Setup.State = "succeeded" },
		"registry":        func(r *Receipt) { r.RegistryID = parent.RegistryID },
		"proposal":        func(r *Receipt) { r.ProposedCheckoutID = parent.CheckoutID },
		"checkout":        func(r *Receipt) { r.CheckoutID = parent.CheckoutID },
		"ref":             func(r *Receipt) { r.CheckoutRef = parent.CheckoutRef },
		"effects":         func(r *Receipt) { r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true} },
		"hook":            func(r *Receipt) { r.ManagedHookDigest = digest("hook") },
		"latest":          func(r *Receipt) { r.LatestReconciliation = &reconciliationRecord{} },
		"abandonment":     func(r *Receipt) { r.PreparedAbandonment = &preparedAbandonmentProof{} },
		"removal":         func(r *Receipt) { r.Removal = &removalEvidence{} },
		"evidence":        func(r *Receipt) { r.HostedOpen = nil },
		"future-status":   func(r *Receipt) { r.Status = "future" },
		"future-phase":    func(r *Receipt) { r.Phases.Presentation.State = "future" },
		"wrong-pending":   func(r *Receipt) { r.PendingPhase = "git" },
		"prepared-worker": func(r *Receipt) { r.WorkerEpoch = hostedExecNextID },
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
		"wrong-call":        func(r *hostPresentationReply) { r.Call.OperationID = hostedExecNextID },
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

func TestRetiredHostPendingEncodingKeepsDelayedReceiptFence(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	for _, state := range []string{"applying", "unknown"} {
		r := retiredHostReceipt(t, l, parent, hostedExecID, state, nil)
		for name, edit := range map[string]func(*Receipt){
			"no-worker":      func(r *Receipt) { r.WorkerEpoch = "" },
			"no-pending":     func(r *Receipt) { r.PendingPhase = "" },
			"git-pending":    func(r *Receipt) { r.PendingPhase = "git" },
			"future-phase":   func(r *Receipt) { r.Phases.Presentation.State = "future" },
			"false-complete": func(r *Receipt) { r.Status = "complete" },
		} {
			bad := hostedStateClone(t, r)
			edit(&bad)
			if _, err := decodeReceipt(l.owner.ns, bad.OperationID, StateFile{Data: hostedStateJSON(t, bad)}); err == nil {
				t.Fatal("malformed pending history released delayed-call fence", state, name)
			}
		}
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
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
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
				p.OperationID = hostedExecNextID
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
				params.CheckoutID = hostedExecNextID
			case "checkout-ref":
				params.CheckoutRef = digest("other checkout")
			case "registry-id":
				params.RegistryID = hostedExecNextID
			case "entry-ref":
				registry.Entries[0].CheckoutRef = digest("other entry")
			case "entry-creation":
				registry.Entries[0].OperationID = hostedExecNextID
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

func TestHostedOpenStateHistoryAndConservativeRemoval(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
	failed := retiredHostReceipt(t, l, parent, hostedExecNextID, "failed", nil)
	for _, state := range []string{"prepared", "applying", "unknown", "succeeded", "failed"} {
		t.Run(state, func(t *testing.T) {
			candidate := retiredHostReceipt(t, l, parent, r.OperationID, state, nil)
			for _, records := range [][]Receipt{{candidate, failed}, {failed, candidate}} {
				if blocked := hostedOpenRemovalBlocked(records, parent.CheckoutID); blocked != (state != "failed") {
					t.Fatal("removal treated host evidence as close/stop authority", state, blocked)
				}
			}
		})
	}
	bad := hostedStateClone(t, failed)
	bad.HostedOpen.Result.Settled = false
	if !hostedOpenRemovalBlocked([]Receipt{bad}, parent.CheckoutID) {
		t.Fatal("failed without positive settlement became no-effect permission")
	}
	if reflect.DeepEqual(r.AttachmentConsent, parent.AttachmentConsent) && r.AttachmentConsent == parent.AttachmentConsent {
		t.Fatal("fixture aliases original consent")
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
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
	if *r.AttachmentConsent != *parent.AttachmentConsent || *r.AttachmentConsent == current || r.AttachmentConsent == parent.AttachmentConsent {
		t.Fatal("retained open recaptured current consent or aliased parent")
	}
	retiredHostSave(t, l, r)
}

func TestHostedOpenStateLaterParentObservationAndRetiredHistory(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "failed", nil)
	retiredHostSave(t, l, r)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	preview, err := previewReconciliation(fixtureContext(t), e, root, parent.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	l = reconciliationAcquire(t, root, e)
	reconciliationApply(t, l, preview, parent)
	observed := arc47Read(t, l.owner, parent.OperationID)
	continuity, err := hostedParentContinuity(observed)
	if err != nil || continuity != r.HostedOpen.ParentContinuityDigest || observed.Revision != parent.Revision+1 || observed.LatestReconciliation == nil {
		t.Fatal("legitimate observation changed immutable parent history", err)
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
		if err == nil && (len(records) != 2 || !reflect.DeepEqual(arc47Read(t, l.owner, r.OperationID), r)) {
			t.Fatal("retirement invalidated or rewrote historical hosted evidence")
		}
		return err
	}); err != nil {
		t.Fatal(err)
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
		t.Fatal("public capabilities advertised a provider")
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
