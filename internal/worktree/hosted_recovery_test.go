//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func hostedRecoveryPending(t *testing.T, f *hostedExecFixture) (hostedOpenTicket, Receipt) {
	t.Helper()
	review := f.review(t, hostedExecID)
	l := reconciliationAcquire(t, f.root, f.e)
	prepared, file := hostedStatePrepare(t, l, review, f.parent)
	ticket, pending := hostedStateBegin(t, l, prepared, file)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	return ticket, pending
}

func hostedRecoveryReply(t *testing.T, r Receipt, outcome string) hostPresentationReply {
	t.Helper()
	if outcome != "succeeded" {
		return hostedStateReply(t, r, outcome)
	}
	call, err := hostedOpenCall(r)
	if err != nil {
		t.Fatal(err)
	}
	return hostedExecSuccess(hostPresentRequest{Call: call})
}

func TestHostedRecoveryExactReuseSourceAndRetainedBindings(t *testing.T) {
	f := hostedExecNew(t, false)
	baseCaps := f.a.caps
	f.a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		caps, err := baseCaps(ctx, d)
		caps.Modes = []string{"reuse", "create"}
		return caps, err
	}
	created, err := f.e.applyHostedOpen(fixtureContext(t), f.review(t, hostedExecID), f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	binding := *created.Receipt.HostedOpen.Result.Binding
	f.a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "reuse-binding")
		copy := binding
		return hostBindingObservation{Version: 1, Call: req.Call, State: "fresh", TopologyRevision: "topology-v2", Binding: &copy}, nil
	}
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "reuse-present")
		if req.Mode != "reuse" || req.ExpectedBinding == nil || *req.ExpectedBinding != binding || validateHostPresentRequest(req) != nil {
			t.Fatal("reuse lost exact binding")
		}
		f.requests = append(f.requests, req)
		copy := binding
		return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "succeeded", Settled: true, Effect: "reused", Binding: &copy}, nil
	}
	for _, id := range []string{hostedExecNextID, hostedExecSiblingID} {
		review, err := f.e.reviewHostedReuse(fixtureContext(t), f.root, id, f.parent.CheckoutID, f.dest, f.catalog, hostedExecID)
		if err != nil {
			t.Fatal(err)
		}
		p, err := decodeHostedOpenParams(review.Intent)
		if err != nil || p.SourceHostedOperationID != hostedExecID || p.ExpectedBinding == nil || *p.ExpectedBinding != binding {
			t.Fatal("source not frozen", err)
		}
		got, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog)
		if err != nil || got.Receipt == nil || got.Receipt.HostedOpen.Result.Effect != "reused" {
			t.Fatalf("reuse: %+v %v", got, err)
		}
		hostedExecReplay(t, f, review, *got.Receipt)
	}
	_, _, records, _, err := readRegistryScope(f.ns)
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := retainedHostBindings(records, f.parent.CheckoutID, f.parent.CheckoutRef)
	if err != nil || len(bindings) != 1 || bindings[0].Binding != binding {
		t.Fatalf("retained dedup: %+v %v", bindings, err)
	}
	if _, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecObservationID, f.parent.CheckoutID, f.dest, f.catalog); !errors.Is(err, ErrOperationConflict) {
		t.Fatal("success admitted new create", err)
	}
	if _, err := f.e.reviewHostedReuse(fixtureContext(t), f.root, hostedExecObservationID, f.parent.CheckoutID, f.dest, f.catalog, f.parent.OperationID); err == nil {
		t.Fatal("non-host source adopted")
	}
	binding.AssociationRevision = "replaced-association"
	if _, err := f.e.reviewHostedReuse(fixtureContext(t), f.root, hostedExecObservationID, f.parent.CheckoutID, f.dest, f.catalog, hostedExecID); err == nil {
		t.Fatal("changed association adopted")
	}
}

func TestHostedRecoveryPositiveSettlementNeverRepresentsAndStalesWorker(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			f := hostedExecNew(t, false)
			if outcome == "succeeded" {
				fixtureGit(t, f.parent.Plan.Path, "checkout", "-b", "recovery-current-branch")
				fixtureGit(t, f.parent.Plan.Path, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "owned recovery current HEAD")
			}
			ticket, pending := hostedRecoveryPending(t, f)
			call, err := hostedOpenCall(pending)
			if err != nil {
				t.Fatal(err)
			}
			want := hostedRecoveryReply(t, pending, outcome)
			calls := 0
			f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
				f.unlocked(t, ctx, "recover")
				calls++
				if req.Call != call {
					t.Fatal("recovery replaced original call")
				}
				return hostPresentationObservation{Version: 1, Call: req.Call, State: "fresh", Reply: &want}, nil
			}
			review, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, f.catalog)
			if err != nil || got.Receipt == nil || got.ObservedHost == nil || got.Receipt.Status != "complete" || got.Receipt.HostedOpen.Result.Outcome != outcome || len(f.requests) != 0 || calls != 1 {
				t.Fatalf("positive settlement: %+v %v", got, err)
			}
			if got.Receipt.WorkerEpoch != pending.WorkerEpoch || got.Receipt.Revision != pending.Revision+1 || got.Receipt.OwnerEpoch == pending.WorkerEpoch {
				t.Fatal("recovery minted execution or lost origin")
			}
			replayed, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, nil)
			if err != nil || !replayed.Historical || !reflect.DeepEqual(replayed.Receipt, got.Receipt) || calls != 1 {
				t.Fatal("recovery replay called host", err)
			}
			changed := review
			changed.ReceiptDigest = strings.Repeat("f", 64)
			if _, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, changed, f.catalog); !errors.Is(err, ErrOperationConflict) {
				t.Fatal("changed attempt intent accepted", err)
			}
			l := reconciliationAcquire(t, f.root, f.e)
			err = l.owner.withOwner(func() error { _, err := l.finishHostedOpenLocked(ticket, want, ""); return err })
			if !errors.Is(err, ErrStaleReceipt) {
				t.Fatal("old worker survived recovery CAS", err)
			}
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(hostedExecRead(t, f, f.parent.OperationID), f.parent) {
				t.Fatal("recovery changed parent")
			}
		})
	}
}

func TestHostedRecoveryUnknownNewEpochCannotAuthorizeRetry(t *testing.T) {
	for _, state := range []string{"absent", "stale", "unavailable", "unknown", "fresh-unknown", "mismatched", "error"} {
		t.Run(state, func(t *testing.T) {
			f := hostedExecNew(t, false)
			_, pending := hostedRecoveryPending(t, f)
			f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
				f.unlocked(t, ctx, "recover-unknown")
				obs := hostPresentationObservation{Version: 1, Call: req.Call, State: state}
				switch state {
				case "fresh-unknown":
					obs.State = "fresh"
					reply := hostedRecoveryReply(t, pending, "unknown")
					obs.Reply = &reply
				case "mismatched":
					obs.State = "fresh"
					reply := hostedRecoveryReply(t, pending, "succeeded")
					reply.Call.OperationID = hostedExecNextID
					obs.Reply = &reply
				case "error":
					return obs, errors.New("owned synthetic unavailable")
				}
				return obs, nil
			}
			review, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, f.catalog)
			if err != nil || got.Receipt == nil || got.Receipt.Status != "uncertain" || got.Receipt.PendingPhase != "presentation" || got.Receipt.WorkerEpoch != pending.WorkerEpoch || got.Receipt.OwnerEpoch == pending.WorkerEpoch || len(f.requests) != 0 {
				t.Fatalf("unknown lost fence: %+v %v", got, err)
			}
			if _, err := f.e.reviewHostedRetry(fixtureContext(t), f.root, hostedExecNextID, pending.OperationID, f.catalog); err == nil {
				t.Fatal("new epoch became retry authority")
			}
			if _, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecNextID, f.parent.CheckoutID, f.dest, f.catalog); !errors.Is(err, ErrOperationBusy) {
				t.Fatal("unknown allowed independent create", err)
			}
			_, _, records, _, err := readRegistryScope(f.ns)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := retainedHostBindings(records, f.parent.CheckoutID, f.parent.CheckoutRef); !errors.Is(err, ErrOperationBusy) {
				t.Fatal("unknown allowed removal", err)
			}
		})
	}
}

func TestHostedRecoveryTombstonesLateOriginalCallAndRetainsRetry(t *testing.T) {
	f := hostedExecNew(t, false)
	_, pending := hostedRecoveryPending(t, f)
	call, err := hostedOpenCall(pending)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(map[hostCall]bool)
	effects := 0
	// This typed adapter's settlement is a permanent call-map fence, including
	// an original invocation which has not reached Present yet.
	f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "tombstone")
		closed[req.Call] = true
		reply := hostPresentationReply{Version: 1, Call: req.Call, Outcome: "failed", Settled: true, Effect: "none"}
		return hostPresentationObservation{Version: 1, Call: req.Call, State: "fresh", Reply: &reply}, nil
	}
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "fenced-present")
		if closed[req.Call] {
			return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "failed", Settled: true, Effect: "none"}, nil
		}
		effects++
		f.requests = append(f.requests, req)
		return hostedExecSuccess(req), nil
	}
	review, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, call.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	settled, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, f.catalog)
	if err != nil || !hostedSettledFailure(*settled.Receipt) {
		t.Fatal("no settled failure", err)
	}
	late, err := f.a.Present(fixtureContext(t), hostPresentRequest{Call: call, Path: pending.Plan.Path, Mode: "create", ExpectedTopologyRevision: pending.HostedOpen.TopologyRevision})
	if err != nil || late.Outcome != "failed" || effects != 0 {
		t.Fatal("late original call created after settlement", err)
	}
	retry, err := f.e.reviewHostedRetry(fixtureContext(t), f.root, hostedExecNextID, call.OperationID, f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	p, err := decodeHostedOpenParams(retry.Intent)
	if err != nil || p.RetryOfOperationID != call.OperationID || !reconciliationHash(p.RetryOfDigest) || p.ParentOperationID != f.parent.OperationID || p.ConsentDigest == "" {
		t.Fatal("retry lost provenance", err)
	}
	success, err := f.e.applyHostedOpen(fixtureContext(t), retry, f.catalog)
	if err != nil || success.Receipt == nil || success.Receipt.HostedOpen.Result.Outcome != "succeeded" || effects != 1 || len(f.requests) != 1 || f.requests[0].Call.OperationID != hostedExecNextID {
		t.Fatalf("new retry call: %+v %v", success, err)
	}
	hostedExecReplay(t, f, retry, *success.Receipt)
	replayed, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, nil)
	if err != nil || !replayed.Historical || !reflect.DeepEqual(replayed.Receipt, settled.Receipt) {
		t.Fatal("older failure replay changed after success", err)
	}
	if !reflect.DeepEqual(hostedExecRead(t, f, pending.OperationID), *settled.Receipt) || !reflect.DeepEqual(hostedExecRead(t, f, f.parent.OperationID), f.parent) {
		t.Fatal("retry rewrote historical stages")
	}
}

func TestHostedRecoveryPhysicalCASPreservesObservation(t *testing.T) {
	f := hostedExecNew(t, false)
	_, pending := hostedRecoveryPending(t, f)
	f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "replace-receipt")
		path := filepath.Join(f.ns.Root, "operations", pending.OperationID+".json")
		file, err := readNamespaceReceipt(f.ns, pending.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path, path+".owned-backup"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, file.Data, 0600); err != nil {
			t.Fatal(err)
		}
		// Keep the synthetic backup outside the strict operations collection.
		if err := os.Rename(path+".owned-backup", filepath.Join(filepath.Dir(f.e.StateRoot), "recovery-owned-backup.json")); err != nil {
			t.Fatal(err)
		}
		reply := hostedRecoveryReply(t, pending, "succeeded")
		return hostPresentationObservation{Version: 1, Call: req.Call, State: "fresh", Reply: &reply}, nil
	}
	review, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, f.catalog)
	if err == nil || got.ObservedHost == nil || got.ObservedHost.Outcome != "succeeded" || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, pending) || len(f.requests) != 0 {
		t.Fatalf("physical CAS failure fabricated ACK: %+v %v", got, err)
	}
}

func TestHostedRecoveryLatestSlotStalesOlderRevision(t *testing.T) {
	f := hostedExecNew(t, false)
	_, pending := hostedRecoveryPending(t, f)
	f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "bounded-slot")
		return hostPresentationObservation{Version: 1, Call: req.Call, State: "absent"}, nil
	}
	first, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, first, f.catalog); err != nil {
		t.Fatal(err)
	}
	second, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecSiblingID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, second, f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, first, f.catalog); !errors.Is(err, ErrStaleReceipt) {
		t.Fatal("older attempt replayed after slot overwrite", err)
	}
	proof := hostedStateJSON(t, got.Receipt.HostedOpen.Reconciliation)
	if len(proof)+len(`,"reconciliation":`) > maxHostRecoveryBytes || maxHostRecoveryBytes >= 2<<10 {
		t.Fatal("unbounded latest recovery slot")
	}
	if validateHostedOpenEncoding(hostedStateJSON(t, got.Receipt)) != nil {
		t.Fatal("valid recovery presence encoding refused")
	}
	for _, name := range []string{"review", "intent_digest", "applied_revision", "publishing_epoch", "state", "reply_digest"} {
		for _, change := range []string{"missing", "null", "case", "duplicate"} {
			bad := hostedStateMutateJSON(t, hostedStateJSON(t, got.Receipt), []string{"hosted_open_evidence", "reconciliation"}, name, change)
			if _, err := decodeReceipt(f.ns, pending.OperationID, StateFile{Data: bad}); err == nil {
				t.Fatal("malformed recovery slot accepted", name, change)
			}
		}
	}
}

func TestHostedRecoveryHeadroomIncludesReplyAndProofAt56KiB(t *testing.T) {
	f := hostedExecNew(t, false)
	review := f.review(t, hostedExecID)
	l := reconciliationAcquire(t, f.root, f.e)
	r, file := hostedStatePrepare(t, l, review, f.parent)
	r.Plan.Warnings = append(r.Plan.Warnings, "")
	hostedStateRehash(t, &r)
	padding := (56 << 10) - len(hostedStateJSON(t, r)) - 1
	if padding <= 0 {
		t.Fatal("fixture oversized")
	}
	r.Plan.Warnings[len(r.Plan.Warnings)-1] = strings.Repeat("w", padding)
	hostedStateRehash(t, &r)
	if len(hostedStateJSON(t, r))+1 != 56<<10 || !receiptAdmissionFits(r) {
		t.Fatal("exact base refused")
	}
	if err := l.owner.withOwner(func() error { return l.save(r, &file) }); err != nil {
		t.Fatal(err)
	}
	file, err := readNamespaceReceipt(f.ns, r.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	_, pending := hostedStateBegin(t, l, r, file)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "headroom")
		reply := hostedRecoveryReply(t, pending, "succeeded")
		reply.Binding.AssociationRevision = strings.Repeat("x", 128)
		reply.Binding.References.Workspace = strings.Repeat("x", 128)
		return hostPresentationObservation{Version: 1, Call: req.Call, State: "fresh", Reply: &reply}, nil
	}
	recovery, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, recovery, f.catalog)
	if err != nil || got.Receipt == nil {
		t.Fatal("reserved finalization failed", err)
	}
	before := hostedStateJSON(t, got.Receipt)
	if len(before)+1 > MaxReceiptBytes || !receiptAdmissionFits(*got.Receipt) || !receiptLifecycleGrowthBound(*got.Receipt) || !reflect.DeepEqual(before, hostedStateJSON(t, got.Receipt)) {
		t.Fatal("recovery exceeded reserve or normalization mutated evidence")
	}
	copy := *got.Receipt
	copy.Revision = math.MaxUint64
	if !receiptLifecycleGrowthBound(copy) {
		t.Fatal("max revision exceeds bounded growth")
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

func TestHostedRecoveryRetryRetainsItsOwnFailureAfterLaterSuccess(t *testing.T) {
	f := hostedExecNew(t, false)
	original := f.a.present
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		_, err := original(ctx, req)
		return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "failed", Settled: true, Effect: "none"}, err
	}
	first, err := f.e.applyHostedOpen(fixtureContext(t), f.review(t, hostedExecID), f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := f.e.reviewHostedRetry(fixtureContext(t), f.root, hostedExecNextID, hostedExecID, f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := f.e.applyHostedOpen(fixtureContext(t), retry, f.catalog)
	if err != nil || !hostedSettledFailure(*failed.Receipt) {
		t.Fatal("retry did not retain failure", err)
	}
	f.a.present = original
	next, err := f.e.reviewHostedRetry(fixtureContext(t), f.root, hostedExecSiblingID, hostedExecNextID, f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	success, err := f.e.applyHostedOpen(fixtureContext(t), next, f.catalog)
	if err != nil || success.Receipt.HostedOpen.Result.Outcome != "succeeded" || len(f.requests) != 3 {
		t.Fatal("retry chain failed", err)
	}
	hostedExecReplay(t, f, retry, *failed.Receipt)
	retained, err := f.e.reviewHostedRetry(fixtureContext(t), f.root, hostedExecNextID, hostedExecID, nil)
	if err != nil {
		t.Fatal("old retry review needs no host", err)
	}
	hostedExecReplay(t, f, retained, *failed.Receipt)
	if !reflect.DeepEqual(hostedExecRead(t, f, hostedExecID), *first.Receipt) {
		t.Fatal("retry overwrote direct failed parent")
	}
	sp, err := decodeHostedOpenParams(success.Receipt.Intent)
	if err != nil {
		t.Fatal(err)
	}
	changedFailure := hostedStateClone(t, *failed.Receipt)
	changedFailure.WorkerEpoch = hostedExecObservationID
	if validateHostedLineage(*success.Receipt, sp, map[string]Receipt{hostedExecNextID: changedFailure}) == nil {
		t.Fatal("retry accepted rewritten failed worker provenance")
	}
}

func TestHostedRecoveryExplicitReadyAttachmentRetryAfterAbandonmentPreservesOriginalParent(t *testing.T) {
	root, e, l, parent := retryExecutionParent(t)
	parentFile, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	abandonedReview := retryExecutionReview(t, l, parent, retryExecutionAttemptB)
	prepared, _ := retryStatePrepare(t, l, parent, abandonedReview)
	abandonmentApply(t, l, abandonmentReview(t, l, prepared), prepared)
	abandoned := arc47Read(t, l.owner, prepared.OperationID)
	abandonedFile, err := readNamespaceReceipt(l.owner.ns, abandoned.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	attachmentReview := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	attached, err := l.applyAttachmentRetry(fixtureContext(t), attachmentReview)
	if err != nil || attached.Receipt == nil || attached.Receipt.Phases.Attachment.State != "succeeded" {
		t.Fatal("attachment fixture failed", err)
	}
	ns := l.owner.ns
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	f := &hostedExecFixture{root: root, e: e, parent: parent, ns: ns, dest: hostStateDest}
	a := &hostedExecAdapter{}
	a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		f.unlocked(t, ctx, "ready-caps")
		return hostAdapterTestCaps(d, hostReferenceProfile{Workspace: true, RuntimeGeneration: true}), nil
	}
	a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "ready-binding")
		return hostBindingObservation{Version: 1, Call: req.Call, State: "absent", TopologyRevision: "ready-topology"}, nil
	}
	a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "ready-present")
		f.requests = append(f.requests, req)
		return hostedExecSuccess(req), nil
	}
	f.catalog, err = newHostCatalog([]hostEndpoint{{Destination: f.dest, Adapter: a}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.reviewHostedOpen(fixtureContext(t), root, hostedExecID, parent.CheckoutID, f.dest, f.catalog); err == nil {
		t.Fatal("failed parent silently inferred retry readiness")
	}
	review, err := e.reviewHostedSelection(fixtureContext(t), root, hostedExecID, parent.CheckoutID, f.dest, f.catalog, hostedOpenSelection{Mode: "create", ReadyRetryOperationID: retryExecutionAttemptA})
	if err != nil {
		t.Fatal("explicit ready retry refused", err)
	}
	p, err := decodeHostedOpenParams(review.Intent)
	if err != nil || p.ReadyRetryOperationID != retryExecutionAttemptA || !reconciliationHash(p.ReadyRetryDigest) {
		t.Fatal("readiness proof not frozen", err)
	}
	got, err := e.applyHostedOpen(fixtureContext(t), review, f.catalog)
	if err != nil || got.Receipt == nil || got.Receipt.HostedOpen.Result.Outcome != "succeeded" || len(f.requests) != 1 {
		t.Fatal("ready retry host presentation failed", err)
	}
	afterParent, err := readNamespaceReceipt(ns, parent.OperationID)
	if err != nil || !sameStateFile(parentFile, afterParent) || !reflect.DeepEqual(hostedExecRead(t, f, parent.OperationID), parent) {
		t.Fatal("readiness rewrote failed create", err)
	}
	if !reflect.DeepEqual(hostedExecRead(t, f, retryExecutionAttemptA), *attached.Receipt) {
		t.Fatal("host presentation rewrote successful attachment retry")
	}
	afterAbandoned, err := readNamespaceReceipt(ns, abandoned.OperationID)
	if err != nil || !sameStateFile(abandonedFile, afterAbandoned) || !reflect.DeepEqual(hostedExecRead(t, f, abandoned.OperationID), abandoned) {
		t.Fatal("host presentation rewrote abandoned attachment retry", err)
	}
	selectedAbandoned := p
	selectedAbandoned.ReadyRetryOperationID = abandoned.OperationID
	selectedAbandoned.ReadyRetryDigest, err = hostedParentContinuity(abandoned)
	if err != nil || hostedParentReadyWithRetry(parent, selectedAbandoned, []Receipt{abandoned, *attached.Receipt}) {
		t.Fatal("abandonment supplied successful readiness", err)
	}
	malformed := hostedStateClone(t, abandoned)
	malformed.PreparedAbandonment.IntentDigest = strings.Repeat("f", 64)
	if hostedParentReadyWithRetry(parent, p, []Receipt{malformed, *attached.Receipt}) {
		t.Fatal("malformed abandonment bypassed all-history readiness")
	}
	if hostedParentReadyWithRetry(parent, p, []Receipt{prepared, *attached.Receipt}) {
		t.Fatal("unresolved sibling retry bypassed all-history readiness")
	}
	unsafe := hostedStateClone(t, *attached.Receipt)
	unsafe.Status, unsafe.PendingPhase, unsafe.Phases.Attachment.State = "uncertain", "attachment", "unknown"
	if hostedParentReadyWithRetry(parent, p, []Receipt{abandoned, unsafe}) {
		t.Fatal("unknown retry provided readiness")
	}
}

func TestHostedRecoveryACKFailureDoesNotAcknowledgeObservedBinding(t *testing.T) {
	f := hostedExecNew(t, false)
	_, pending := hostedRecoveryPending(t, f)
	f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "ack-failure-inspect")
		reply := hostedRecoveryReply(t, pending, "succeeded")
		return hostPresentationObservation{Version: 1, Call: req.Call, State: "fresh", Reply: &reply}, nil
	}
	review, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.e.applyHostedRecoveryWithHooks(fixtureContext(t), f.root, review, f.catalog, hostedOpenHooks{beforeACK: func(o *Owner) {
		o.hooks.fileSync = func(*os.File) error { return errors.New("owned recovery sync failure") }
	}})
	if err == nil || got.ObservedHost == nil || got.ObservedHost.Outcome != "succeeded" || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, pending) || len(f.requests) != 0 {
		t.Fatalf("recovery sync failure overstated durable evidence: %+v %v", got, err)
	}
}

func TestHostedRecoveryHistoricalReplayRequiresCurrentSchemas(t *testing.T) {
	f := hostedExecNew(t, false)
	_, pending := hostedRecoveryPending(t, f)
	f.a.presentation = func(ctx context.Context, req hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "safe-schema-inspect")
		return hostPresentationObservation{Version: 1, Call: req.Call, State: "absent"}, nil
	}
	review, err := f.e.reviewHostedRecovery(fixtureContext(t), f.root, pending.OperationID, hostedExecObservationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, f.catalog); err != nil {
		t.Fatal(err)
	}
	file, err := readNamespaceRegistry(f.ns)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := decodeRegistry(f.ns, file)
	if err != nil {
		t.Fatal(err)
	}
	reg.Version = 99
	// Only the fixture's own lifecycle registry is changed; unsupported bytes
	// must survive the attempted historical read unchanged.
	path := filepath.Join(f.ns.Root, "operations", "checkouts.json")
	data := hostedStateJSON(t, reg)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.applyHostedRecovery(fixtureContext(t), f.root, review, nil); err == nil {
		t.Fatal("historical proof bypassed unsupported registry")
	}
	current, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(current, data) {
		t.Fatal("unsupported registry repaired or replaced", err)
	}
}
