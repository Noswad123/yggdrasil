//go:build linux || darwin

package worktree

import (
	"bytes"
	"math"
	"testing"
)

func retiredRecoveryReview(t *testing.T, r Receipt, attempt string) hostRecoveryReview {
	t.Helper()
	review := hostRecoveryReview{Version: 1, NamespaceID: r.NamespaceID, RepoID: r.RepoID, OperationID: r.OperationID, AttemptID: attempt, ExpectedRevision: r.Revision, OriginalIntentDigest: r.IntentDigest, ReceiptIdentityDigest: digest("host-recovery-receipt", r.NamespaceID, r.OperationID), ReceiptDigest: digest(string(hostedStateJSON(t, r))), ScopeDigest: r.HostedOpen.ReviewScopeDigest, SourceDigest: digest("host-recovery-source", r.Intent.SourceDir)}
	if _, err := hostRecoveryIntent(review); err != nil {
		t.Fatal("invalid historical recovery review", err)
	}
	return review
}

func retiredRecoveredReceipt(t *testing.T, r Receipt, review hostRecoveryReview, state string) Receipt {
	t.Helper()
	r = hostedStateClone(t, r)
	r.Revision, r.OwnerEpoch = review.ExpectedRevision+1, hostedExecSiblingID
	hash, err := hostRecoveryIntent(review)
	if err != nil {
		t.Fatal(err)
	}
	r.HostedOpen.Reconciliation = &hostRecoveryRecord{Review: review, IntentDigest: hash, AppliedRevision: r.Revision, PublishingEpoch: r.OwnerEpoch, State: state, ReplyDigest: digest("host-recovery-reply", string(hostedStateJSON(t, r.HostedOpen.Result)))}
	if err := validateHostedOpenReceipt(r); err != nil {
		t.Fatal("invalid retained recovery fixture", err)
	}
	return r
}

func TestHostedRecoveryLatestSlotStalesOlderRevision(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	pending := retiredHostReceipt(t, l, parent, hostedExecID, "unknown", nil)
	first := retiredRecoveryReview(t, pending, hostedExecObservationID)
	observed := retiredRecoveredReceipt(t, pending, first, "absent")
	second := retiredRecoveryReview(t, observed, hostedExecNextID)
	latest := retiredRecoveredReceipt(t, observed, second, "unknown")
	retiredHostSave(t, l, latest)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	proof := hostedStateJSON(t, latest.HostedOpen.Reconciliation)
	if len(proof)+len(`,"reconciliation":`) > maxHostRecoveryBytes || maxHostRecoveryBytes >= 2<<10 {
		t.Fatal("unbounded latest recovery slot")
	}
	for _, name := range []string{"review", "intent_digest", "applied_revision", "publishing_epoch", "state", "reply_digest"} {
		for _, change := range []string{"missing", "null", "case", "alias", "duplicate", "unknown"} {
			bad := hostedStateMutateJSON(t, hostedStateJSON(t, latest), []string{"hosted_open_evidence", "reconciliation"}, name, change)
			if _, err := decodeReceipt(l.owner.ns, pending.OperationID, StateFile{Data: bad}); err == nil {
				t.Fatal("malformed recovery slot accepted", name, change)
			}
		}
	}
	for _, name := range []string{"version", "namespace_id", "repo_id", "operation_id", "attempt_id", "expected_revision", "original_intent_digest", "receipt_identity_digest", "receipt_digest", "scope_digest", "source_digest"} {
		bad := hostedStateMutateJSON(t, hostedStateJSON(t, latest), []string{"hosted_open_evidence", "reconciliation", "review"}, name, "missing")
		if _, err := decodeReceipt(l.owner.ns, pending.OperationID, StateFile{Data: bad}); err == nil {
			t.Fatal("incomplete recovery review accepted", name)
		}
	}
	bad := hostedStateClone(t, latest)
	bad.HostedOpen.Reconciliation = observed.HostedOpen.Reconciliation
	if validateHostedOpenReceipt(bad) == nil {
		t.Fatal("obsolete proof accepted against later revision")
	}
	before := removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path)
	for _, review := range []hostRecoveryReview{first, second} {
		req := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "host"})
		req.OperationID, req.AttemptID = latest.OperationID, review.AttemptID
		apply := publicSavedApply(t, publicPlanReply(req, latest.Plan, publicPlanEvidence{AttemptID: req.AttemptID, Reconcile: &ReconcileParams{Mode: "host"}, HostRecovery: &review}))
		got := e.Handle(fixtureContext(t), apply)
		if review.AttemptID == second.AttemptID {
			if !got.Historical || got.Receipt == nil || !bytes.Equal(hostedStateJSON(t, got.Receipt), hostedStateJSON(t, latest)) || got.Disposition != "unknown" {
				t.Fatal("latest proof replay changed unknown history", got)
			}
		} else if got.Error == nil || got.Historical || got.Receipt != nil {
			t.Fatal("obsolete proof resumed or acquired latest proof authority", got)
		}
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path))
}

func TestHostedRecoveryUnknownObservationNeverProvesQuiescence(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	for _, state := range []string{"fresh", "absent", "stale", "unavailable", "unknown"} {
		r := retiredHostReceipt(t, l, parent, hostedExecID, "unknown", nil)
		r = retiredRecoveredReceipt(t, r, retiredRecoveryReview(t, r, hostedExecObservationID), state)
		if r.Status != "uncertain" || r.PendingPhase != "presentation" || r.HostedOpen.Result.Settled || !hostedOpenRemovalBlocked([]Receipt{r}, parent.CheckoutID) {
			t.Fatal("observation promoted absence/unknown to quiescence", state)
		}
		if _, err := retainedHostBindings([]Receipt{r}, parent.CheckoutID, parent.CheckoutRef); err == nil {
			t.Fatal("unknown observation supplied removal authority", state)
		}
		for _, outcome := range []string{"succeeded", "failed"} {
			settled := hostedStateComplete(t, retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil), outcome)
			settled.Revision, settled.OwnerEpoch, settled.HostedOpen.Reconciliation = r.Revision, r.OwnerEpoch, r.HostedOpen.Reconciliation
			proof := *settled.HostedOpen.Reconciliation
			proof.ReplyDigest = digest("host-recovery-reply", string(hostedStateJSON(t, settled.HostedOpen.Result)))
			settled.HostedOpen.Reconciliation = &proof
			if (validateHostedOpenReceipt(settled) == nil) != (state == "fresh") {
				t.Fatal("non-fresh observation settled a call", state, outcome)
			}
		}
	}
}

func TestHostedRecoveryModeAwareReplyValidation(t *testing.T) {
	call := hostAdapterTestCall()
	binding := hostAdapterTestBinding(call)
	profile := hostReferenceProfile{Pane: true}
	for _, mode := range []string{"create", "reuse"} {
		p := hostedOpenParams{Mode: mode}
		if mode == "reuse" {
			p.ExpectedBinding = &binding
		}
		for _, effect := range []string{"created", "reused"} {
			reply := hostPresentationReply{Version: 1, Call: call, Outcome: "succeeded", Settled: true, Effect: effect, Binding: &binding}
			want := mode == "create" && effect == "created" || mode == "reuse" && effect == "reused"
			if (validateHostedReply(reply, call, profile, p) == nil) != want {
				t.Fatal("mode/effect mismatch admitted", mode, effect)
			}
		}
	}
	for _, modes := range [][]string{{"reuse"}, {"create"}, {"create", "reuse"}, {"reuse", "create"}} {
		caps := hostAdapterTestCaps(call.Destination, profile)
		caps.Modes = modes
		if validateHostCapabilities(caps, call.Destination) != nil {
			t.Fatal("valid bounded modes refused")
		}
	}
}

func TestHostedRecoveryHeadroomIncludesReplyAndProofAt56KiB(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "prepared", nil)
	r.Plan.Warnings = []string{""}
	hostedStateRehash(t, &r)
	padding := (56 << 10) - len(hostedStateJSON(t, r)) - 1
	if padding <= 0 {
		t.Fatal("fixture oversized")
	}
	r.Plan.Warnings[0] = string(bytes.Repeat([]byte("w"), padding))
	hostedStateRehash(t, &r)
	if len(hostedStateJSON(t, r))+1 != 56<<10 || !receiptAdmissionFits(r) {
		t.Fatal("exact immutable base refused")
	}
	over := hostedStateClone(t, r)
	over.Plan.Warnings[0] += "w"
	hostedStateRehash(t, &over)
	if receiptAdmissionFits(over) {
		t.Fatal("56 KiB plus one byte admitted")
	}
	r = hostedStateComplete(t, r, "succeeded")
	r.HostedOpen.Result.Binding.AssociationRevision = string(bytes.Repeat([]byte("x"), 128))
	r.HostedOpen.Result.Binding.References.Workspace = string(bytes.Repeat([]byte("x"), 128))
	r = retiredRecoveredReceipt(t, r, retiredRecoveryReview(t, r, hostedExecObservationID), "fresh")
	if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: hostedStateJSON(t, r)}); err != nil {
		t.Fatal("bounded historical reply/proof did not decode", err)
	}
	before := hostedStateJSON(t, r)
	if len(before)+1 > MaxReceiptBytes || !receiptAdmissionFits(r) || !receiptLifecycleGrowthBound(r) || !bytes.Equal(before, hostedStateJSON(t, r)) {
		t.Fatal("recovery exceeded reserve or normalization mutated evidence")
	}
	copy := r
	copy.Revision = math.MaxUint64
	if !receiptLifecycleGrowthBound(copy) {
		t.Fatal("max revision exceeds bounded growth")
	}
}

func TestHostedRecoveryExplicitReadyAttachmentRetryAfterAbandonmentPreservesOriginalParent(t *testing.T) {
	_, _, l, parent := retryExecutionParent(t)
	before, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	abandonedReview := retryExecutionReview(t, l, parent, retryExecutionAttemptB)
	prepared, _ := retryStatePrepare(t, l, parent, abandonedReview)
	abandonmentApply(t, l, abandonmentReview(t, l, prepared), prepared)
	abandoned := arc47Read(t, l.owner, prepared.OperationID)
	attached, err := l.applyAttachmentRetry(fixtureContext(t), retryExecutionReview(t, l, parent, retryExecutionAttemptA))
	if err != nil || attached.Receipt == nil || attached.Receipt.Phases.Attachment.State != "succeeded" {
		t.Fatal("native attachment fixture failed", err)
	}
	hash, err := hostedParentContinuity(*attached.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	p := hostedOpenParams{CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, ReadyRetryOperationID: attached.Receipt.OperationID, ReadyRetryDigest: hash}
	if !hostedParentReadyWithRetry(parent, p, []Receipt{abandoned, *attached.Receipt}) || hostedOpenParentReady(parent) {
		t.Fatal("explicit retained retry readiness lost or failed create promoted")
	}
	selectedAbandoned := p
	selectedAbandoned.ReadyRetryOperationID = abandoned.OperationID
	selectedAbandoned.ReadyRetryDigest, err = hostedParentContinuity(abandoned)
	if err != nil || hostedParentReadyWithRetry(parent, selectedAbandoned, []Receipt{abandoned, *attached.Receipt}) {
		t.Fatal("abandonment supplied successful readiness", err)
	}
	malformed := hostedStateClone(t, abandoned)
	malformed.PreparedAbandonment.IntentDigest = digest("wrong abandonment")
	unknown := hostedStateClone(t, *attached.Receipt)
	unknown.Status, unknown.PendingPhase, unknown.Phases.Attachment.State = "uncertain", "attachment", "unknown"
	for _, records := range [][]Receipt{{malformed, *attached.Receipt}, {prepared, *attached.Receipt}, {abandoned, unknown}} {
		if hostedParentReadyWithRetry(parent, p, records) {
			t.Fatal("malformed/unresolved sibling supplied all-history readiness")
		}
	}
	after, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil || !sameStateFile(before, after) || !bytes.Equal(before.Data, after.Data) {
		t.Fatal("readiness changed original native parent", err)
	}
}
