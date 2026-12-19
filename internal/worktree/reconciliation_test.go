//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/store"
)

const reconciliationAttemptA = "33333333-3333-4333-8333-333333333333"
const reconciliationAttemptB = "44444444-4444-4444-8444-444444444444"

func reconciliationAcquire(t *testing.T, root string, e Engine) *Ledger {
	t.Helper()
	o, err := AcquireOwner(fixtureContext(t), e, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	return NewLedger(o)
}

func reconciliationPreviewAfterClose(t *testing.T, root string, e Engine, o *Owner, attempt string) reconciliationPreview {
	t.Helper()
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := previewReconciliation(fixtureContext(t), e, root, checkpointOperationID, attempt)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func reconciliationRehash(t *testing.T, p reconciliationPreview) reconciliationPreview {
	t.Helper()
	var err error
	p.IntentDigest, err = reconciliationIntent(p.Review)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func reconciliationNoObservation(t *testing.T) reconciliationObserver {
	t.Helper()
	return func(context.Context, Repository, reconciliationScope) (reconciliationObservation, error) {
		t.Fatal("historical/conflicting/stale request reached fresh observation")
		return reconciliationObservation{}, ErrStateBlocked
	}
}

func reconciliationApply(t *testing.T, l *Ledger, p reconciliationPreview, before Receipt) reconciliationResult {
	t.Helper()
	got, err := l.applyReconciliation(fixtureContext(t), p)
	if err != nil || got.Historical {
		t.Fatalf("apply: %+v %v", got, err)
	}
	want := reconciliationRecord{Review: p.Review, IntentDigest: p.IntentDigest, AppliedRevision: before.Revision + 1, PublishingEpoch: l.owner.Epoch()}
	if !reflect.DeepEqual(got.Evidence, want) {
		t.Fatalf("evidence: %+v, want %+v", got.Evidence, want)
	}
	before.Revision++
	before.OwnerEpoch = l.owner.Epoch()
	before.LatestReconciliation = &want
	if !reflect.DeepEqual(arc47Read(t, l.owner, before.OperationID), before) {
		t.Fatal("reconciliation changed fields outside revision, publishing owner and latest slot")
	}
	return got
}

func TestReconciliationPreservesPendingEvidenceAndGlobalGitFence(t *testing.T) {
	for _, state := range []string{"pending", "unknown"} {
		for _, hook := range []string{"", reconciliationAttemptB} {
			t.Run(state+"/hook-bytes-"+hook, func(t *testing.T) {
				root, e, o, l := arc47Owner(t)
				intent, plan := arc47Plan(t, root, e, checkpointOperationID)
				other, otherPlan := arc47Plan(t, root, e, arc47OtherOperation)
				r := arc47Prepare(t, l, intent, plan)
				second := arc47Prepare(t, l, other, otherPlan)
				ticket, pending := arc47Begin(t, l, r, "git")
				if state == "unknown" {
					pending = arc47Finish(t, l, ticket, "unknown")
				}
				hookPath := filepath.Join(o.Repository().CommonDir, managedHookLockName)
				if err := os.WriteFile(hookPath, []byte(hook), 0600); err != nil {
					t.Fatal(err)
				}
				p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
				ledger := reconciliationAcquire(t, root, e)
				beforeGit := fixtureFiles(t, root)
				reconciliationApply(t, ledger, p, pending)
				if data, err := os.ReadFile(hookPath); err != nil || string(data) != hook {
					t.Fatalf("managed hook fence changed: %q %v", data, err)
				}
				before := fixtureFiles(t, ledger.owner.Namespace().Root)
				if got, err := ledger.FinishPhase(ticket, "succeeded"); err != ErrStaleReceipt || !reflect.DeepEqual(got, Receipt{}) {
					t.Fatalf("old worker ticket survived reconciliation: %+v %v", got, err)
				}
				if fresh, got, err := ledger.BeginPhase(pending.OperationID, pending.Revision+1, "git"); err != ErrStaleReceipt || fresh != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
					t.Fatalf("reconciliation minted execution authority: %+v %+v %v", fresh, got, err)
				}
				if fresh, got, err := ledger.BeginPhase(second.OperationID, second.Revision, "git"); err != ErrOperationBusy || fresh != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
					t.Fatalf("global Git fence lost: %+v %+v %v", fresh, got, err)
				}
				checkpointUnchanged(t, ledger.owner.Namespace().Root, before)
				checkpointUnchanged(t, root, beforeGit)
			})
		}
	}
}

func TestReconciliationReplayPrecedesGitDefaultsAndCapacity(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, intent, plan)
	p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	ledger := reconciliationAcquire(t, root, e)
	first := reconciliationApply(t, ledger, p, r)
	ledger.limits = ledgerLimits{}
	t.Setenv("PATH", "")
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "changed-default"))
	before := fixtureFiles(t, ledger.owner.Namespace().Root)
	got, err := ledger.applyReconciliationObserved(fixtureContext(t), p, reconciliationNoObservation(t))
	if err != nil || !got.Historical || !reflect.DeepEqual(got.Evidence, first.Evidence) {
		t.Fatalf("replay recomputed historical evidence: %+v %v", got, err)
	}
	for _, change := range []string{"revision", "witness", "hash", "attempt"} {
		t.Run(change, func(t *testing.T) {
			changed := p
			wantErr := ErrOperationConflict
			switch change {
			case "revision":
				changed.Review.ExpectedRevision++
				changed = reconciliationRehash(t, changed)
			case "witness":
				changed.Review.Observation.InventoryDigest = strings.Repeat("f", 64)
				if changed.Review.Observation.InventoryDigest == p.Review.Observation.InventoryDigest {
					changed.Review.Observation.InventoryDigest = strings.Repeat("a", 64)
				}
				changed = reconciliationRehash(t, changed)
			case "hash":
				changed.IntentDigest = "invalid"
			case "attempt":
				changed.Review.AttemptID = reconciliationAttemptB
				changed = reconciliationRehash(t, changed)
				wantErr = ErrStaleReceipt
			}
			got, err := ledger.applyReconciliationObserved(fixtureContext(t), changed, reconciliationNoObservation(t))
			if err != wantErr || !reflect.DeepEqual(got, reconciliationResult{}) {
				t.Fatalf("changed replay accepted: %+v %v, want %v", got, err, wantErr)
			}
		})
	}
	checkpointUnchanged(t, ledger.owner.Namespace().Root, before)
}

func TestReconciliationLatestSlotReplacementAndHistoricalEvidence(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, intent, plan)
	a := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	ledger := reconciliationAcquire(t, root, e)
	reconciliationApply(t, ledger, a, r)
	r = arc47Read(t, ledger.owner, r.OperationID)
	b := reconciliationPreviewAfterClose(t, root, e, ledger.owner, reconciliationAttemptB)
	ledger = reconciliationAcquire(t, root, e)
	second := reconciliationApply(t, ledger, b, r)
	if got, err := ledger.applyReconciliationObserved(fixtureContext(t), a, reconciliationNoObservation(t)); err != ErrStaleReceipt || !reflect.DeepEqual(got, reconciliationResult{}) {
		t.Fatalf("replaced slot replayed old attempt: %+v %v", got, err)
	}
	r = arc47Read(t, ledger.owner, r.OperationID)
	ticket, _ := arc47Begin(t, ledger, r, "git")
	r = arc47Finish(t, ledger, ticket, "succeeded")
	before := fixtureFiles(t, ledger.owner.Namespace().Root)
	got, err := ledger.applyReconciliationObserved(fixtureContext(t), b, reconciliationNoObservation(t))
	if err != nil || !got.Historical || !reflect.DeepEqual(got.Evidence, second.Evidence) || got.Evidence.AppliedRevision >= r.Revision {
		t.Fatalf("replay projected current parent instead of stored evidence: %+v %v", got, err)
	}
	checkpointUnchanged(t, ledger.owner.Namespace().Root, before)
}

func TestReconciliationRootsConflictButHistoricalReplayIgnoresCurrentRoots(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, intent, plan)
	p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	other := e
	other.DataRoot = filepath.Join(filepath.Dir(e.DataRoot), "different-data")
	wrong := reconciliationAcquire(t, root, other)
	before := fixtureFiles(t, wrong.owner.Namespace().Root)
	if got, err := wrong.applyReconciliationObserved(fixtureContext(t), p, reconciliationNoObservation(t)); err != ErrOperationConflict || !reflect.DeepEqual(got, reconciliationResult{}) {
		t.Fatalf("fresh reconciliation adopted wrong roots: %+v %v", got, err)
	}
	checkpointUnchanged(t, wrong.owner.Namespace().Root, before)
	if err := wrong.owner.Close(); err != nil {
		t.Fatal(err)
	}
	correct := reconciliationAcquire(t, root, e)
	first := reconciliationApply(t, correct, p, r)
	if err := correct.owner.Close(); err != nil {
		t.Fatal(err)
	}
	wrong = reconciliationAcquire(t, root, other)
	t.Setenv("PATH", "")
	got, err := wrong.applyReconciliationObserved(fixtureContext(t), p, reconciliationNoObservation(t))
	if err != nil || !got.Historical || !reflect.DeepEqual(got.Evidence, first.Evidence) {
		t.Fatalf("historical replay required original execution roots: %+v %v", got, err)
	}
}

func TestReconciliationRejectsSameByteParentReplacement(t *testing.T) {
	for _, when := range []string{"before-apply", "during-observation", "physical-cas"} {
		t.Run(when, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			intent, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, intent, plan)
			p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
			path := filepath.Join(o.Namespace().Root, "operations", r.OperationID+".json")
			retained := filepath.Join(t.TempDir(), "retained-parent")
			replace := func() {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				// Keep the old inode alive so allocation cannot reuse its identity.
				if err := os.Rename(path, retained); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before-apply" {
				replace()
			}
			ledger := reconciliationAcquire(t, root, e)
			observe := reconciliationNoObservation(t)
			if when != "before-apply" {
				observe = func(context.Context, Repository, reconciliationScope) (reconciliationObservation, error) {
					if when == "during-observation" {
						replace()
					}
					return p.Review.Observation, nil
				}
			}
			if when == "physical-cas" {
				ledger.owner.hooks.fileSync = func(f *os.File) error { replace(); return f.Sync() }
			}
			got, err := ledger.applyReconciliationObserved(fixtureContext(t), p, observe)
			if err != ErrStaleReceipt || !reflect.DeepEqual(got, reconciliationResult{}) {
				t.Fatalf("replacement accepted: %+v %v", got, err)
			}
			if !reflect.DeepEqual(arc47Read(t, ledger.owner, r.OperationID), r) {
				t.Fatal("replacement was overwritten")
			}
		})
	}
}

func TestReconciliationPublicationFailuresReturnNoEvidenceAndRetainFence(t *testing.T) {
	for _, boundary := range []string{"file-sync", "directory-sync", "publication-before", "publication-after"} {
		t.Run(boundary, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			intent, plan := arc47Plan(t, root, e, checkpointOperationID)
			arc47Prepare(t, l, intent, plan)
			p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
			ledger := reconciliationAcquire(t, root, e)
			failure := errors.New("injected reconciliation publication failure")
			calls := 0
			switch boundary {
			case "file-sync":
				ledger.owner.hooks.fileSync = func(*os.File) error { calls++; return failure }
			case "directory-sync":
				ledger.owner.hooks.dirSync = func(string) error { calls++; return failure }
			case "publication-before":
				ledger.owner.hooks.publish = func(string, string, bool) error { calls++; return failure }
			case "publication-after":
				ledger.owner.hooks.publish = func(a, b string, replace bool) error {
					calls++
					if err := publishPrivate(a, b, replace); err != nil {
						return err
					}
					return failure
				}
			}
			beforeGit := fixtureFiles(t, root)
			got, err := ledger.applyReconciliation(fixtureContext(t), p)
			if err != ErrStateBlocked || !reflect.DeepEqual(got, reconciliationResult{}) || calls != 1 || !ledger.owner.poisoned {
				t.Fatalf("failed publication leaked evidence or healthy owner: %+v %v calls=%d", got, err, calls)
			}
			if err := ledger.owner.Close(); err != ErrStateBlocked {
				t.Fatal("poisoned owner released fence", err)
			}
			if next, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
				if next != nil {
					_ = next.Close()
				}
				t.Fatal("uncertain publication lost owner fence", err)
			}
			if _, err := InspectOperation(fixtureContext(t), e, root, plan.OperationID); err != ErrOperationBusy {
				t.Fatal("uncertain evidence exposed through retained fence", err)
			}
			if got, err := ledger.applyReconciliation(fixtureContext(t), p); err != ErrStateBlocked || !reflect.DeepEqual(got, reconciliationResult{}) {
				t.Fatalf("poisoned owner replayed evidence: %+v %v", got, err)
			}
			checkpointUnchanged(t, root, beforeGit)
		})
	}
}

func TestReconciliationReplacementUsesExistingCapacityReservation(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	other, otherPlan := arc47Plan(t, root, e, arc47OtherOperation)
	r := arc47Prepare(t, l, intent, plan)
	p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	ledger := reconciliationAcquire(t, root, e)
	ledger.limits.records, ledger.limits.active = 1, 1
	if got, err := ledger.Prepare(other, otherPlan); err != ErrCapacityExceeded || !reflect.DeepEqual(got, Preparation{}) {
		t.Fatalf("fixture did not exhaust fresh admission: %+v %v", got, err)
	}
	reconciliationApply(t, ledger, p, r)
}

func TestReconciliationRequiresHealthyHeldOwner(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	arc47Prepare(t, l, intent, plan)
	p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	before := fixtureFiles(t, o.Namespace().Root)
	for _, ledger := range []*Ledger{nil, NewLedger(nil), l} {
		got, err := ledger.applyReconciliationObserved(fixtureContext(t), p, reconciliationNoObservation(t))
		if err != ErrStateBlocked || !reflect.DeepEqual(got, reconciliationResult{}) {
			t.Fatalf("unheld owner accepted: %+v %v", got, err)
		}
	}
	checkpointUnchanged(t, o.Namespace().Root, before)
}

func TestReconciliationPreviewRejectsExhaustedParentRevision(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, intent, plan)
	r.Revision = math.MaxUint64
	data, err := marshalState(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(o.Namespace().Root, "operations", r.OperationID+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	before := fixtureFiles(t, o.Namespace().Root)
	got, err := previewReconciliation(fixtureContext(t), e, root, r.OperationID, reconciliationAttemptA)
	if err != ErrOperationConflict || !reflect.DeepEqual(got, reconciliationPreview{}) {
		t.Fatalf("exhausted revision yielded publishable preview: %+v %v", got, err)
	}
	checkpointUnchanged(t, o.Namespace().Root, before)
}

func TestReconciliationReceiptV1ClosedDecoderAndRevisionBounds(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, intent, plan)
	legacy, err := marshalState(r)
	if err != nil || strings.Contains(string(legacy), "latest_reconciliation") {
		t.Fatal("legacy optional slot was encoded", err)
	}
	if decoded, err := decodeReceipt(o.Namespace(), r.OperationID, StateFile{Data: legacy}); err != nil || !reflect.DeepEqual(decoded, r) {
		t.Fatalf("legacy v1 receipt without slot refused: %+v %v", decoded, err)
	}
	for _, field := range []string{"latest_reconciliation", "reconciliation", "attempt_id"} {
		var req Request
		if err := strictJSON([]byte(`{"version":1,"request_id":"closed-request","action":"inspect","params":{},"`+field+`":{}}`), &req); err == nil {
			t.Fatalf("private reconciliation field %q escaped into public request", field)
		}
	}
	p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	ledger := reconciliationAcquire(t, root, e)
	reconciliationApply(t, ledger, p, r)
	r = arc47Read(t, ledger.owner, r.OperationID)
	if r.Version != 1 {
		t.Fatal("reconciliation changed receipt schema version")
	}
	for _, mutation := range []string{"record-version", "review-version", "unknown-review", "unknown-record", "digest", "applied", "epoch", "max-revision"} {
		t.Run(mutation, func(t *testing.T) {
			data, err := marshalState(r)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]any
			if err := json.Unmarshal(data, &object); err != nil {
				t.Fatal(err)
			}
			latest := object["latest_reconciliation"].(map[string]any)
			review := latest["review"].(map[string]any)
			switch mutation {
			case "record-version":
				object["version"] = 2
			case "review-version":
				review["version"] = 2
			case "unknown-review":
				review["execution_permission"] = true
			case "unknown-record":
				latest["worker_ticket"] = map[string]any{}
			case "digest":
				latest["intent_digest"] = strings.Repeat("0", 64)
			case "applied":
				latest["applied_revision"] = r.Revision + 1
			case "epoch":
				latest["publishing_epoch"] = "invalid"
			case "max-revision":
				review["expected_revision"] = uint64(math.MaxUint64)
			}
			data, err = json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := decodeReceipt(ledger.owner.Namespace(), r.OperationID, StateFile{Data: data}); err != ErrStateBlocked || !reflect.DeepEqual(got, Receipt{}) {
				t.Fatalf("open or invalid receipt accepted: %+v %v", got, err)
			}
		})
	}
	for _, revision := range []uint64{0, math.MaxUint64} {
		changed := p.Review
		changed.ExpectedRevision = revision
		if hash, err := reconciliationIntent(changed); err != ErrOperationConflict || hash != "" {
			t.Fatalf("unpublishable revision accepted: %d %q %v", revision, hash, err)
		}
	}
	maximal := p.Review
	maximal.ExpectedRevision = math.MaxUint64 - 1
	hash, err := reconciliationIntent(maximal)
	if err != nil {
		t.Fatal("last nonoverflowing intent refused", err)
	}
	maxParent := r
	maxParent.Revision = math.MaxUint64
	maxParent.LatestReconciliation = &reconciliationRecord{Review: maximal, IntentDigest: hash, AppliedRevision: math.MaxUint64, PublishingEpoch: ledger.owner.Epoch()}
	if err := validateReconciliation(maxParent); err != nil {
		t.Fatal("last nonoverflowing evidence refused", err)
	}
}

func TestReconciliationExactAdmissionBoundaryRetainsLifecycleHeadroom(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	plan.Warnings = append(plan.Warnings, "")
	var err error
	plan.Digest, err = planDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	base := Receipt{Version: 1, NamespaceID: o.Namespace().ID, RepoID: o.Namespace().RepoID, OperationID: plan.OperationID, Intent: intent,
		IntentDigest: plan.OriginalIntentDigest, Plan: plan, Revision: 1, Status: "prepared", OwnerEpoch: o.Epoch(), Phases: emptyPhases()}
	data, err := marshalState(base)
	if err != nil {
		t.Fatal(err)
	}
	padding := MaxReceiptBytes - receiptRecoveryHeadroom - len(data) - 1
	if padding <= 0 {
		t.Fatal("fixture exceeds admission boundary before padding")
	}
	plan.Warnings[len(plan.Warnings)-1] = strings.Repeat("w", padding)
	plan.Digest, err = planDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	base.Plan = plan
	data, err = marshalState(base)
	if err != nil || len(data)+1 != MaxReceiptBytes-receiptRecoveryHeadroom || !receiptAdmissionFits(base) {
		t.Fatalf("exact admission boundary: bytes=%d fits=%v err=%v", len(data)+1, receiptAdmissionFits(base), err)
	}
	over := base
	over.Plan.Warnings = append([]string(nil), base.Plan.Warnings...)
	over.Plan.Warnings[len(over.Plan.Warnings)-1] += "w"
	over.Plan.Digest, err = planDigest(over.Plan)
	if err != nil || receiptAdmissionFits(over) {
		t.Fatal("one byte beyond immutable admission shape accepted", err)
	}
	r := arc47Prepare(t, l, intent, plan)
	p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
	ledger := reconciliationAcquire(t, root, e)
	reconciliationApply(t, ledger, p, r)
	r = arc47Read(t, ledger.owner, r.OperationID)
	if !receiptAdmissionFits(r) {
		t.Fatal("occupied recovery slot counted as new immutable admission")
	}
	ticket, _ := arc47Begin(t, ledger, r, "git")
	r = arc47Finish(t, ledger, ticket, "succeeded")
	attachment, _ := arc47Begin(t, ledger, r, "attachment")
	r = arc47Finish(t, ledger, attachment, "succeeded")
	data, err = marshalState(r)
	if err != nil || len(data)+1 > MaxReceiptBytes || !reflect.DeepEqual(r.LatestReconciliation.Review, p.Review) {
		t.Fatalf("lifecycle stranded or discarded reconciliation: bytes=%d err=%v", len(data)+1, err)
	}
	if !receiptLifecycleGrowthBound(base) {
		t.Fatal("maximal escaped mutable fields exceed reserved lifecycle growth")
	}
	maximal := r
	maximal.Revision, maximal.Status, maximal.PendingPhase = math.MaxUint64, "uncertain", "attachment"
	maximal.WorkerEpoch = reconciliationAttemptB
	maximal.CheckoutID, maximal.CheckoutRef = reconciliationAttemptB, strings.Repeat("&", 256)
	maximal.ErrorCode = strings.Repeat("&", 128)
	maximal.AttachmentEffects = &AttachmentEffects{Changed: true, LinksCreated: 128, ReleaseHealthy: false}
	maximal.Phases.Git.State, maximal.Phases.Attachment.State = "succeeded", "unknown"
	data, err = marshalState(maximal)
	if err != nil || len(data)+1 > MaxReceiptBytes || !receiptAdmissionFits(maximal) {
		t.Fatalf("reserved slot plus maximal escaped lifecycle exceeds final bound: %d %v", len(data)+1, err)
	}
	withoutSlot := maximal
	withoutSlot.LatestReconciliation = nil
	grown, err := marshalState(withoutSlot)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := marshalState(base)
	if err != nil || len(grown)-len(initial) > receiptRecoveryHeadroom-maxReconciliationBytes {
		t.Fatalf("actual mutable envelope exceeded 4 KiB: growth=%d err=%v", len(grown)-len(initial), err)
	}
}

func TestReconciliationReplayBlocksUnsafeCurrentControlMetadata(t *testing.T) {
	for _, corruption := range []string{"registry-version", "hook-symlink", "hook-oversize"} {
		t.Run(corruption, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			intent, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, intent, plan)
			p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
			ledger := reconciliationAcquire(t, root, e)
			reconciliationApply(t, ledger, p, r)
			hookPath := filepath.Join(ledger.owner.Repository().CommonDir, managedHookLockName)
			var linkTarget string
			switch corruption {
			case "registry-version":
				_, registry := registryEnsure(t, ledger.owner)
				registry.Version = 3 // Version 2 now supports explicit registration origins.
				data, err := marshalState(registry)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(ledger.owner.Namespace().Root, "operations", "checkouts.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			case "hook-symlink":
				linkTarget = filepath.Join(t.TempDir(), "foreign-hook-lock")
				if err := os.WriteFile(linkTarget, []byte(reconciliationAttemptB), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(linkTarget, hookPath); err != nil {
					t.Fatal(err)
				}
			case "hook-oversize":
				if err := os.WriteFile(hookPath, []byte(strings.Repeat("x", 65)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ledger.owner.hooks.fileSync = func(*os.File) error { t.Fatal("blocked replay staged a write"); return ErrStateBlocked }
			ledger.owner.hooks.dirSync = func(string) error { t.Fatal("blocked replay synced a directory"); return ErrStateBlocked }
			ledger.owner.hooks.publish = func(string, string, bool) error { t.Fatal("blocked replay published"); return ErrStateBlocked }
			beforeState, beforeGit := fixtureFiles(t, ledger.owner.Namespace().Root), fixtureFiles(t, root)
			got, err := ledger.applyReconciliationObserved(fixtureContext(t), p, reconciliationNoObservation(t))
			if err != ErrStateBlocked || !reflect.DeepEqual(got, reconciliationResult{}) {
				t.Fatalf("unsafe metadata replay returned evidence: %+v %v", got, err)
			}
			checkpointUnchanged(t, ledger.owner.Namespace().Root, beforeState)
			checkpointUnchanged(t, root, beforeGit)
			if linkTarget != "" {
				if target, err := os.Readlink(hookPath); err != nil || target != linkTarget {
					t.Fatal("unsafe hook link was replaced", err)
				}
				if data, err := os.ReadFile(linkTarget); err != nil || string(data) != reconciliationAttemptB {
					t.Fatal("unsafe hook link target was changed", err)
				}
			}
		})
	}
}

func TestReconciliationReplacedOwnerControlsBlockFreshApplyAndReplay(t *testing.T) {
	for _, stage := range []string{"fresh", "historical"} {
		for _, control := range []string{"lock", "pin", "manifest"} {
			t.Run(stage+"/"+control, func(t *testing.T) {
				root, e, o, l := arc47Owner(t)
				intent, plan := arc47Plan(t, root, e, checkpointOperationID)
				r := arc47Prepare(t, l, intent, plan)
				p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
				ledger := reconciliationAcquire(t, root, e)
				if stage == "historical" {
					reconciliationApply(t, ledger, p, r)
				}
				common := ledger.owner.Repository().CommonDir
				path := filepath.Join(common, ownerLockName)
				switch control {
				case "pin":
					path = filepath.Join(common, ownerPinName)
				case "manifest":
					path = filepath.Join(ledger.owner.Namespace().Root, "namespace.json")
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				retained := filepath.Join(t.TempDir(), "original-control-inode")
				if err := os.Rename(path, retained); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				ledger.owner.hooks.fileSync = func(*os.File) error { t.Fatal("invalid owner staged a write"); return ErrStateBlocked }
				ledger.owner.hooks.publish = func(string, string, bool) error { t.Fatal("invalid owner published"); return ErrStateBlocked }
				beforeState, beforeGit := fixtureFiles(t, ledger.owner.Namespace().Root), fixtureFiles(t, root)
				got, err := ledger.applyReconciliationObserved(fixtureContext(t), p, reconciliationNoObservation(t))
				if err != ErrStateBlocked || !reflect.DeepEqual(got, reconciliationResult{}) || !ledger.owner.poisoned {
					t.Fatalf("replaced owner control accepted: %+v %v poisoned=%v", got, err, ledger.owner.poisoned)
				}
				if err := ledger.owner.Close(); err != ErrStateBlocked {
					t.Fatal("invalid owner close released fence", err)
				}
				checkpointUnchanged(t, ledger.owner.Namespace().Root, beforeState)
				checkpointUnchanged(t, root, beforeGit)
				if current, err := os.ReadFile(path); err != nil || string(current) != string(data) {
					t.Fatal("replacement control was removed or changed", err)
				}
				if original, err := os.ReadFile(retained); err != nil || string(original) != string(data) {
					t.Fatal("retained original inode was changed", err)
				}
			})
		}
	}
}

func TestReconciliationPreservesAttachmentConsentCheckoutAndEffects(t *testing.T) {
	for _, state := range []string{"pending", "unknown", "failed"} {
		t.Run(state, func(t *testing.T) {
			root, e, _, manager := attachmentFixture(t)
			o := arc47Acquire(t, root, e)
			ledger := NewLedger(o)
			registry, registryState := registryEnsure(t, o)
			intent, plan := arc47Plan(t, root, e, checkpointOperationID)
			consent, err := store.CaptureAttachmentConsent(fixtureContext(t), root, e.DataRoot)
			if err != nil || !consent.Initialized {
				t.Fatal("fixture consent was not initialized", err)
			}
			prepared, err := ledger.prepareCreateWithAttachment(intent, plan, registryState.ID, registryProposal, consent)
			if err != nil {
				t.Fatal(err)
			}
			gitTicket, _ := arc47Begin(t, ledger, prepared.Receipt, "git")
			fixtureGit(t, root, "worktree", "add", "-b", plan.Branch, plan.Path, plan.BaseCommit)
			entry, err := registry.RegisterCreated(fixtureContext(t), registryProposal, plan.OperationID, registryCheckout(t, root, plan.Path))
			if err != nil {
				t.Fatal(err)
			}
			r, err := ledger.finishCreatedCheckout(gitTicket, entry, "")
			if err != nil || r.Status != "prepared" || r.Phases.Git.State != "succeeded" {
				t.Fatal("fixture did not retain known Git success", err)
			}
			attachmentTicket, r := arc47Begin(t, ledger, r, "attachment")
			if state != "pending" {
				r, err = ledger.finishAttachment(attachmentTicket, state, AttachmentEffects{Changed: true, LinksCreated: 1, ReleaseHealthy: false}, "attachment_interrupted")
				if err != nil || r.AttachmentEffects == nil || r.ErrorCode != "attachment_interrupted" {
					t.Fatal("fixture did not retain partial attachment effects", err)
				}
			}
			if r.AttachmentConsent == nil || *r.AttachmentConsent != consent || r.RegistryID != registryState.ID || r.ProposedCheckoutID != registryProposal || r.CheckoutID != entry.ID || r.CheckoutRef != entry.CheckoutRef {
				t.Fatal("fixture lost admitted consent or registered checkout identity")
			}
			beforePrivate := fixtureFiles(t, manager.Root())
			p := reconciliationPreviewAfterClose(t, root, e, o, reconciliationAttemptA)
			ledger = reconciliationAcquire(t, root, e)
			beforeGit, beforeTarget := fixtureFiles(t, root), fixtureFiles(t, plan.Path)
			result := reconciliationApply(t, ledger, p, r)
			beforeState := fixtureFiles(t, ledger.owner.Namespace().Root)
			if got, err := ledger.FinishPhase(attachmentTicket, "succeeded"); err != ErrStaleReceipt || !reflect.DeepEqual(got, Receipt{}) {
				t.Fatal("old attachment ticket completed after reconciliation", err)
			}
			if ticket, got, err := ledger.BeginPhase(r.OperationID, r.Revision+1, "attachment"); err != ErrStaleReceipt || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
				t.Fatal("reconciliation resumed pending or completed attachment", err)
			}
			stored := arc47Read(t, ledger.owner, r.OperationID)
			for _, value := range []any{p, result, stored} {
				encoded, err := marshalState(value)
				if err != nil || strings.Contains(string(encoded), attachmentFixtureValue) {
					t.Fatal("reconciliation leaked private fixture contents or failed encoding", err)
				}
			}
			checkpointUnchanged(t, ledger.owner.Namespace().Root, beforeState)
			checkpointUnchanged(t, root, beforeGit)
			checkpointUnchanged(t, plan.Path, beforeTarget)
			checkpointUnchanged(t, manager.Root(), beforePrivate)
		})
	}
}
