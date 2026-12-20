//go:build linux || darwin

package worktree

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const arc47OtherOperation = "22222222-2222-4222-8222-222222222222"

func arc47Owner(t *testing.T) (string, Engine, *Owner, *Ledger) {
	t.Helper()
	root, e, _ := checkpointFixture(t)
	o := arc47Acquire(t, root, e)
	return root, e, o, NewLedger(o)
}

func arc47Acquire(t *testing.T, root string, e Engine) *Owner {
	t.Helper()
	o, err := AcquireOwner(fixtureContext(t), e, root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	return o
}

func arc47Plan(t *testing.T, root string, e Engine, id string) (OriginalIntent, Plan) {
	t.Helper()
	e, err := e.normalizedRoots()
	if err != nil {
		t.Fatal(err)
	}
	params := CreateParams{BranchMode: "new", Path: filepath.Join(filepath.Dir(e.StateRoot), "target-"+id)}
	req := checkpointRequest(t, root, "create", params)
	req.OperationID = id
	snapshot, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	// Handle intentionally refuses previews once a namespace exists. This pure
	// builder observes Git but neither admits a receipt nor executes an effect.
	r := e.createPreview(fixtureContext(t), req, snapshot, params)
	if r.Error != nil || r.Plan == nil || r.Disposition != "preview" {
		t.Fatalf("fixture plan: %+v", r)
	}
	original, hash, err := e.originalIntent(req, params)
	if err != nil || hash != r.Plan.OriginalIntentDigest {
		t.Fatalf("fixture original/preview mismatch: %v", err)
	}
	return original, *r.Plan
}

func arc47Prepare(t *testing.T, l *Ledger, original OriginalIntent, plan Plan) Receipt {
	t.Helper()
	prepared, err := l.Prepare(original, plan)
	if err != nil || prepared.Historical || prepared.Receipt.Revision != 1 || prepared.Receipt.Status != "prepared" {
		t.Fatalf("prepare: %+v %v", prepared, err)
	}
	return prepared.Receipt
}

func arc47Read(t *testing.T, o *Owner, id string) Receipt {
	t.Helper()
	file, err := readNamespaceReceipt(o.Namespace(), id)
	if err != nil {
		t.Fatal(err)
	}
	r, err := decodeReceipt(o.Namespace(), id, file)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func arc47Begin(t *testing.T, l *Ledger, r Receipt, phase string) (WorkerTicket, Receipt) {
	t.Helper()
	ticket, pending, err := l.BeginPhase(r.OperationID, r.Revision, phase)
	if err != nil || ticket.OperationID != r.OperationID || ticket.NamespaceID != r.NamespaceID || ticket.OriginEpoch != l.owner.Epoch() || ticket.Revision != r.Revision+1 || ticket.Phase != phase || pending.Status != "applying" || pending.PendingPhase != phase || phaseSlot(&pending.Phases, phase).State != "unknown" {
		t.Fatalf("begin did not return a fenced pending phase: %+v %+v %v", ticket, pending, err)
	}
	if !reflect.DeepEqual(pending, arc47Read(t, l.owner, r.OperationID)) {
		t.Fatal("ticket escaped without durable pending record")
	}
	return ticket, pending
}

func arc47Finish(t *testing.T, l *Ledger, ticket WorkerTicket, outcome string) Receipt {
	t.Helper()
	r, err := l.FinishPhase(ticket, outcome)
	if err != nil || r.Revision != ticket.Revision+1 || phaseSlot(&r.Phases, ticket.Phase).State != outcome {
		t.Fatalf("finish: %+v %v", r, err)
	}
	if !reflect.DeepEqual(r, arc47Read(t, l.owner, r.OperationID)) {
		t.Fatal("result differs from stored record")
	}
	return r
}

func TestARC47OriginalTicketRejectsReplacedPendingReceipt(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-bytes", true: "changed-valid-bytes"}[changed], func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			intent, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, intent, plan)
			ticket, pending := arc47Begin(t, l, r, "git")
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(o.Namespace().Root, "operations", r.OperationID+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if changed {
				pending.Plan.Warnings = []string{"changed after admission"}
				pending.Plan.Digest, err = planDigest(pending.Plan)
				if err != nil {
					t.Fatal(err)
				}
				data, err = json.Marshal(pending)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(path, filepath.Join(t.TempDir(), "original-receipt")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			next := arc47Acquire(t, root, e)
			if _, err := NewLedger(next).FinishPhase(ticket, "succeeded"); err != ErrStaleReceipt {
				t.Fatal("old ticket adopted a replacement receipt", err)
			}
		})
	}
}

func TestARC47AuthorityRequiresOwnersOriginalDataRoot(t *testing.T) {
	for _, action := range []string{"prepare", "begin"} {
		t.Run(action, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			intent, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, intent, plan)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			other := e
			other.DataRoot = filepath.Join(filepath.Dir(e.DataRoot), "other-data")
			next := arc47Acquire(t, root, other)
			ledger := NewLedger(next)
			if replay, err := ledger.Prepare(intent, plan); err != nil || !replay.Historical {
				t.Fatal("historical lookup was mistaken for effect-root adoption", err)
			}
			if action == "begin" {
				if _, _, err := ledger.BeginPhase(r.OperationID, r.Revision, "git"); err != ErrOperationConflict {
					t.Fatal("phase authority used roots not fenced by owner", err)
				}
			} else {
				original, newPlan := arc47Plan(t, root, e, arc47OtherOperation)
				if _, err := ledger.Prepare(original, newPlan); err != ErrOperationConflict {
					t.Fatal("fresh admission used another data root", err)
				}
			}
		})
	}
}

func TestARC47FinishingWorkerRequiresOriginalDataRoot(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, intent, plan)
	ticket, _ := arc47Begin(t, l, r, "git")
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	other := e
	other.DataRoot = filepath.Join(filepath.Dir(e.DataRoot), "other-data")
	next := arc47Acquire(t, root, other)
	if _, err := NewLedger(next).FinishPhase(ticket, "succeeded"); err != ErrOperationConflict {
		t.Fatal("worker result adopted unfenced original roots", err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	correct := arc47Acquire(t, root, e)
	arc47Finish(t, NewLedger(correct), ticket, "succeeded")
}

func TestARC47PrepareSyncedAndHistoricalReplayBeforePlanAndCapacity(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	original, plan := arc47Plan(t, root, e, checkpointOperationID)
	beforeGit := fixtureFiles(t, root)
	var synced []string
	o.hooks.fileSync = func(f *os.File) error { synced = append(synced, "file"); return f.Sync() }
	o.hooks.dirSync = func(path string) error { synced = append(synced, "directory"); return syncDirectory(path) }
	r := arc47Prepare(t, l, original, plan)
	if !reflect.DeepEqual(synced, []string{"file", "directory"}) || !reflect.DeepEqual(r, arc47Read(t, o, plan.OperationID)) {
		t.Fatal("prepare returned before synchronized publication")
	}
	checkpointUnchanged(t, root, beforeGit)
	if r.IntentDigest != plan.OriginalIntentDigest || r.NamespaceID != o.Namespace().ID || r.OwnerEpoch != o.Epoch() || !reflect.DeepEqual(r.Phases, emptyPhases()) {
		t.Fatal("prepared evidence lost original identity or claimed execution")
	}
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance receipt fixture")
	_, freshPlan := arc47Plan(t, root, e, checkpointOperationID)
	if freshPlan.BaseCommit == plan.BaseCommit || freshPlan.OriginalIntentDigest != plan.OriginalIntentDigest {
		t.Fatal("fixture did not isolate HEAD from original identity")
	}
	l.limits.records, l.limits.active = 1, 1
	before := fixtureFiles(t, o.Namespace().Root)
	// Retain only routing identity: replay must precede old-plan validation.
	oldPlan := Plan{OperationID: plan.OperationID, RepoID: plan.RepoID, Digest: "invalid-old-plan"}
	for _, replayPlan := range []Plan{plan, freshPlan, oldPlan} {
		got, err := l.Prepare(original, replayPlan)
		if err != nil || !got.Historical || !reflect.DeepEqual(got.Receipt, r) {
			t.Fatalf("historical replay recomputed/revalidated old plan or capacity: %+v %v", got, err)
		}
	}
	checkpointUnchanged(t, o.Namespace().Root, before)
	if len(synced) != 2 {
		t.Fatal("historical replay published new evidence")
	}
}

func TestARC47PrepareConflictingOriginalPreservesBytes(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	original, plan := arc47Plan(t, root, e, checkpointOperationID)
	arc47Prepare(t, l, original, plan)
	for _, field := range []string{"branch", "source", "action", "data-root"} {
		t.Run(field, func(t *testing.T) {
			changed := original
			switch field {
			case "branch":
				var params CreateParams
				if err := strictJSON(original.Params, &params); err != nil {
					t.Fatal(err)
				}
				params.Branch = "different-branch"
				var err error
				changed.Params, err = json.Marshal(params)
				if err != nil {
					t.Fatal(err)
				}
			case "source":
				changed.SourceDir = filepath.Join(root, "different-source")
			case "action":
				changed.Action, changed.Params = "remove", json.RawMessage(`{}`)
			case "data-root":
				changed.DataRoot = filepath.Join(filepath.Dir(e.DataRoot), "different-data")
			}
			before := fixtureFiles(t, o.Namespace().Root)
			got, err := l.Prepare(changed, plan)
			if err != ErrOperationConflict || !reflect.DeepEqual(got, Preparation{}) {
				t.Fatalf("conflicting original accepted: %+v %v", got, err)
			}
			checkpointUnchanged(t, o.Namespace().Root, before)
		})
	}
}

func TestARC47InspectReadOnlyAbsentBusyStoredAndReacquired(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	beforeGit, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	if r, err := InspectOperation(fixtureContext(t), e, root, checkpointOperationID); err != ErrOperationNotFound || !reflect.DeepEqual(r, Receipt{}) {
		t.Fatalf("absent inspect: %+v %v", r, err)
	}
	checkpointUnchanged(t, root, beforeGit)
	checkpointUnchanged(t, storage, beforeStorage)
	o := arc47Acquire(t, root, e)
	l := NewLedger(o)
	original, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, original, plan)
	beforeGit, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
	if _, err := InspectOperation(fixtureContext(t), e, root, r.OperationID); err != ErrOperationBusy {
		t.Fatalf("owned inspect did not report busy: %v", err)
	}
	checkpointUnchanged(t, root, beforeGit)
	checkpointUnchanged(t, storage, beforeStorage)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	beforeGit, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, id := range []string{r.OperationID, arc47OtherOperation} {
		got, err := InspectOperation(fixtureContext(t), e, root, id)
		if id == r.OperationID {
			if err != nil || !reflect.DeepEqual(got, r) {
				t.Fatalf("stored inspect: %+v %v", got, err)
			}
		} else if err != ErrOperationNotFound {
			t.Fatal(err)
		}
	}
	checkpointUnchanged(t, root, beforeGit)
	checkpointUnchanged(t, storage, beforeStorage)
	next := arc47Acquire(t, root, e)
	if next.Epoch() == o.Epoch() || next.Namespace() != o.Namespace() || !reflect.DeepEqual(arc47Read(t, next, r.OperationID), r) {
		t.Fatal("reacquisition refreshed historical receipt or lost namespace")
	}
}

func TestARC47MalformedSelectedAndOtherReceiptsBlockWithoutOverwrite(t *testing.T) {
	for _, kind := range []string{"malformed", "unknown-version", "wrong-namespace", "unknown-entry"} {
		t.Run(kind, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			original, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, original, plan)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(o.Namespace().Root, "operations", r.OperationID+".json")
			data := []byte("{broken receipt")
			if kind == "unknown-version" || kind == "wrong-namespace" {
				if kind == "unknown-version" {
					r.Version = 2
				} else {
					r.NamespaceID = arc47OtherOperation
				}
				var err error
				data, err = json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
			} else if kind == "unknown-entry" {
				path = filepath.Join(o.Namespace().Root, "operations", "unknown")
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			before := fixtureFiles(t, o.Namespace().Root)
			if kind != "unknown-entry" {
				if _, err := InspectOperation(fixtureContext(t), e, root, r.OperationID); err != ErrStateBlocked {
					t.Fatal(err)
				}
			}
			next := arc47Acquire(t, root, e)
			ledger := NewLedger(next)
			if kind != "unknown-entry" {
				if _, err := ledger.Prepare(original, plan); err != ErrStateBlocked {
					t.Fatal("selected receipt repaired", err)
				}
			}
			other, otherPlan := arc47Plan(t, root, e, arc47OtherOperation)
			if _, err := ledger.Prepare(other, otherPlan); err != ErrStateBlocked {
				t.Fatal("unsafe other receipt admitted new work", err)
			}
			checkpointUnchanged(t, o.Namespace().Root, before)
		})
	}
}

func TestARC47PhasePendingPublicationTicketCASAndNoGitEffects(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	original, plan := arc47Plan(t, root, e, checkpointOperationID)
	beforeGit := fixtureFiles(t, root)
	r := arc47Prepare(t, l, original, plan)
	ticket, pending := arc47Begin(t, l, r, "git")
	for _, field := range []string{"phase", "namespace", "epoch", "revision"} {
		t.Run(field, func(t *testing.T) {
			wrong := ticket
			switch field {
			case "phase":
				wrong.Phase = "attachment"
			case "namespace":
				wrong.NamespaceID = arc47OtherOperation
			case "epoch":
				wrong.OriginEpoch = arc47OtherOperation
			case "revision":
				wrong.Revision++
			}
			before := fixtureFiles(t, o.Namespace().Root)
			if got, err := l.FinishPhase(wrong, "succeeded"); err != ErrStaleReceipt || !reflect.DeepEqual(got, Receipt{}) {
				t.Fatalf("wrong ticket accepted: %+v %v", got, err)
			}
			checkpointUnchanged(t, o.Namespace().Root, before)
		})
	}
	if got, err := l.FinishPhase(ticket, "not_attempted"); err != ErrOperationConflict || !reflect.DeepEqual(got, Receipt{}) {
		t.Fatalf("invalid outcome: %+v %v", got, err)
	}
	if !reflect.DeepEqual(arc47Read(t, o, r.OperationID), pending) {
		t.Fatal("refused finish changed pending evidence")
	}
	done := arc47Finish(t, l, ticket, "succeeded")
	if done.Status != "prepared" || done.PendingPhase != "" || done.Phases.Attachment.State != "not_attempted" {
		t.Fatal("Git success prematurely completed create")
	}
	before := fixtureFiles(t, o.Namespace().Root)
	if _, err := l.FinishPhase(ticket, "failed"); err != ErrStaleReceipt {
		t.Fatal("consumed ticket reused", err)
	}
	checkpointUnchanged(t, o.Namespace().Root, before)
	attachment, _ := arc47Begin(t, l, done, "attachment")
	complete := arc47Finish(t, l, attachment, "succeeded")
	if complete.Status != "complete" || complete.PendingPhase != "" {
		t.Fatal("attachment result did not complete metadata")
	}
	checkpointUnchanged(t, root, beforeGit)
	if _, err := os.Lstat(plan.Path); !os.IsNotExist(err) {
		t.Fatal("kernel phase methods created target")
	}
}

func TestARC47PhaseAdmissionAndAttachmentObservation(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			original, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, original, plan)
			beforeGit := fixtureFiles(t, root)
			for _, phase := range []string{"attachment", "setup", "presentation", "invalid"} {
				if ticket, got, err := l.BeginPhase(r.OperationID, r.Revision, phase); err != ErrOperationConflict || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
					t.Fatalf("premature/unsupported phase %s: %v", phase, err)
				}
			}
			if _, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured"); err != ErrOperationConflict {
				t.Fatal("attachment before Git", err)
			}
			if ticket, _, err := l.BeginPhase(r.OperationID, r.Revision+1, "git"); err != ErrStaleReceipt || ticket != (WorkerTicket{}) {
				t.Fatal("stale begin", err)
			}
			ticket, _ := arc47Begin(t, l, r, "git")
			r = arc47Finish(t, l, ticket, outcome)
			if outcome == "succeeded" {
				if _, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "succeeded"); err != ErrOperationConflict {
					t.Fatal("effect outcome accepted as observation", err)
				}
				observed, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured")
				if err != nil || observed.Status != "complete" || observed.Phases.Attachment.State != "unconfigured" || observed.Revision != r.Revision+1 || !reflect.DeepEqual(observed, arc47Read(t, o, r.OperationID)) {
					t.Fatalf("observation: %+v %v", observed, err)
				}
				if _, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured"); err != ErrStaleReceipt {
					t.Fatal("observation CAS reused", err)
				}
				r = observed
			} else if _, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured"); err != ErrStaleReceipt {
				t.Fatal("failed/unknown Git allowed observation", err)
			}
			for _, phase := range []string{"git", "attachment"} {
				if ticket, got, err := l.BeginPhase(r.OperationID, r.Revision, phase); err != ErrStaleReceipt || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
					t.Fatalf("failed/unknown/completed work resumed: %s %v", phase, err)
				}
			}
			checkpointUnchanged(t, root, beforeGit)
		})
	}
}

func TestARC47OriginalWorkerTicketSurvivesOwnerNotExecutionAuthority(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	original, plan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, original, plan)
	ticket, pending := arc47Begin(t, l, r, "git")
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	next := arc47Acquire(t, root, e)
	ledger := NewLedger(next)
	before := fixtureFiles(t, next.Namespace().Root)
	if got, err := l.FinishPhase(ticket, "succeeded"); err != ErrStateBlocked || !reflect.DeepEqual(got, Receipt{}) {
		t.Fatalf("closed owner published: %+v %v", got, err)
	}
	if fresh, _, err := ledger.BeginPhase(r.OperationID, pending.Revision, "git"); err != ErrStaleReceipt || fresh != (WorkerTicket{}) {
		t.Fatal("new owner minted another execution ticket", err)
	}
	checkpointUnchanged(t, next.Namespace().Root, before)
	finished := arc47Finish(t, ledger, ticket, "succeeded")
	if finished.WorkerEpoch != ticket.OriginEpoch || finished.OwnerEpoch != next.Epoch() || next.Epoch() == ticket.OriginEpoch {
		t.Fatal("publication refreshed original worker token")
	}
	if _, err := ledger.FinishPhase(ticket, "succeeded"); err != ErrStaleReceipt {
		t.Fatal("original ticket consumed twice", err)
	}
}

func TestARC47FailedOrUnknownAttachmentCannotResume(t *testing.T) {
	for _, outcome := range []string{"failed", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			original, plan := arc47Plan(t, root, e, checkpointOperationID)
			r := arc47Prepare(t, l, original, plan)
			gitTicket, _ := arc47Begin(t, l, r, "git")
			r = arc47Finish(t, l, gitTicket, "succeeded")
			attachment, _ := arc47Begin(t, l, r, "attachment")
			r = arc47Finish(t, l, attachment, outcome)
			if outcome == "unknown" && (r.Status != "uncertain" || r.PendingPhase != "attachment") {
				t.Fatal("unknown attachment lost its pending fence")
			}
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			next := arc47Acquire(t, root, e)
			ledger := NewLedger(next)
			before := fixtureFiles(t, next.Namespace().Root)
			if ticket, got, err := ledger.BeginPhase(r.OperationID, r.Revision, "attachment"); err != ErrStaleReceipt || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
				t.Fatalf("failed/unknown attachment resumed: %+v %v", ticket, err)
			}
			if _, err := ledger.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured"); err != ErrStaleReceipt {
				t.Fatal("observation erased failed/unknown attachment", err)
			}
			if _, err := ledger.FinishPhase(attachment, "succeeded"); err != ErrStaleReceipt {
				t.Fatal("consumed attachment ticket reused", err)
			}
			checkpointUnchanged(t, next.Namespace().Root, before)
		})
	}
}

func TestARC47GlobalGitFenceSurvivesReacquisitionAndUnknownOutcome(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		name := "pending"
		if unknown {
			name = "unknown"
		}
		t.Run(name, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			original, plan := arc47Plan(t, root, e, checkpointOperationID)
			other, otherPlan := arc47Plan(t, root, e, arc47OtherOperation)
			r := arc47Prepare(t, l, original, plan)
			second := arc47Prepare(t, l, other, otherPlan)
			ticket, pending := arc47Begin(t, l, r, "git")
			if unknown {
				pending = arc47Finish(t, l, ticket, "unknown")
			}
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			next := arc47Acquire(t, root, e)
			ledger := NewLedger(next)
			before := fixtureFiles(t, next.Namespace().Root)
			if fresh, got, err := ledger.BeginPhase(second.OperationID, second.Revision, "git"); err != ErrOperationBusy || fresh != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
				t.Fatalf("global Git fence lost: %+v %v", fresh, err)
			}
			if fresh, _, err := ledger.BeginPhase(r.OperationID, pending.Revision, "git"); err != ErrStaleReceipt || fresh != (WorkerTicket{}) {
				t.Fatal("pending/unknown operation resumed", err)
			}
			checkpointUnchanged(t, next.Namespace().Root, before)
			if unknown {
				if _, err := ledger.FinishPhase(ticket, "failed"); err != ErrStaleReceipt {
					t.Fatal("unknown outcome silently retried/completed", err)
				}
			} else {
				arc47Finish(t, ledger, ticket, "failed")
				arc47Begin(t, ledger, second, "git")
			}
		})
	}
}

func TestARC47CapacityReservesSlotsFinalizesWithoutEviction(t *testing.T) {
	for _, bound := range []string{"records", "active", "total-bytes", "active-bytes"} {
		t.Run(bound, func(t *testing.T) {
			root, e, o, l := arc47Owner(t)
			overhead := int64(len(o.manifest.Data) + len(o.pin.Data) + len(o.lock.Data) + MaxRegistryBytes + maxPlacementPreferencesBytes + MaxUIPreferencesBytes)
			switch bound {
			case "records":
				l.limits.records = 1
			case "active":
				l.limits.active = 1
			case "total-bytes":
				l.limits.totalBytes = MaxReceiptBytes + overhead
			case "active-bytes":
				l.limits.activeBytes = MaxReceiptBytes
			}
			original, plan := arc47Plan(t, root, e, checkpointOperationID)
			other, otherPlan := arc47Plan(t, root, e, arc47OtherOperation)
			preferencePath := filepath.Join(o.ns.Root, "preferences.json")
			if bound == "total-bytes" {
				createAbsent(t, preferencePath)
				exact := l.limits.totalBytes
				before := fixtureFiles(t, o.ns.Root)
				for _, shortfall := range []int64{maxPlacementPreferencesBytes + MaxUIPreferencesBytes, MaxUIPreferencesBytes, 1} {
					l.limits.totalBytes = exact - shortfall
					if got, err := l.Prepare(original, plan); err != ErrCapacityExceeded || !reflect.DeepEqual(got, Preparation{}) {
						t.Fatalf("absent preferences did not reserve their maximum: %+v %v", got, err)
					}
					checkpointUnchanged(t, o.ns.Root, before)
				}
				l.limits.totalBytes = exact
			}
			r := arc47Prepare(t, l, original, plan)
			var preferenceFile StateFile
			if bound == "total-bytes" {
				data := `{"version":1}`
				createWrite(t, preferencePath, data+strings.Repeat(" ", maxPlacementPreferencesBytes-len(data)), 0600)
				var err error
				preferenceFile, err = readPrivateFile(preferencePath, maxPlacementPreferencesBytes)
				if err != nil {
					t.Fatal(err)
				}
			}
			before := fixtureFiles(t, o.Namespace().Root)
			if got, err := l.Prepare(other, otherPlan); err != ErrCapacityExceeded || !reflect.DeepEqual(got, Preparation{}) {
				t.Fatalf("reserved slot not accounted: %+v %v", got, err)
			}
			checkpointUnchanged(t, o.Namespace().Root, before)
			ticket, _ := arc47Begin(t, l, r, "git")
			r = arc47Finish(t, l, ticket, "succeeded")
			final, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured")
			if err != nil || final.Status != "complete" {
				t.Fatalf("finalization stranded at cap: %+v %v", final, err)
			}
			if bound == "active" || bound == "active-bytes" {
				arc47Prepare(t, l, other, otherPlan)
			} else if _, err := l.Prepare(other, otherPlan); err != ErrCapacityExceeded {
				t.Fatal("complete history was evicted", err)
			}
			if !reflect.DeepEqual(arc47Read(t, o, r.OperationID), final) {
				t.Fatal("admission evicted/changed historical evidence")
			}
			if bound == "total-bytes" {
				current, err := readPrivateFile(preferencePath, maxPlacementPreferencesBytes)
				if err != nil || !sameStateFile(current, preferenceFile) {
					t.Fatal("finalization at cap changed or evicted preferences", err)
				}
			}
		})
	}
}

func TestARC47LargePlanWarningsRefuseHeadroomBeforeAuthority(t *testing.T) {
	root, e, o, l := arc47Owner(t)
	original, plan := arc47Plan(t, root, e, checkpointOperationID)
	plan.Warnings = []string{strings.Repeat("w", MaxReceiptBytes-receiptRecoveryHeadroom)}
	var err error
	plan.Digest, err = planDigest(plan)
	if err != nil {
		t.Fatal("fixture plan should fit request bound", err)
	}
	before := fixtureFiles(t, o.Namespace().Root)
	if got, err := l.Prepare(original, plan); err != ErrCapacityExceeded || !reflect.DeepEqual(got, Preparation{}) {
		t.Fatalf("recovery headroom not reserved: %+v %v", got, err)
	}
	checkpointUnchanged(t, o.Namespace().Root, before)
	if ticket, got, err := l.BeginPhase(plan.OperationID, 1, "git"); err != ErrOperationNotFound || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
		t.Fatalf("rejected admission yielded authority: %+v %v", ticket, err)
	}
	// A valid but oversized historical record is fixture metadata, not an
	// admission path. Begin must independently reserve result growth as well.
	_, smallPlan := arc47Plan(t, root, e, checkpointOperationID)
	r := arc47Prepare(t, l, original, smallPlan)
	r.Plan = plan
	data, err := json.Marshal(r)
	if err != nil || len(data)+1 > MaxReceiptBytes || len(data)+1 <= MaxReceiptBytes-receiptRecoveryHeadroom {
		t.Fatalf("large receipt fixture is outside the intended headroom band: %d %v", len(data), err)
	}
	path := filepath.Join(o.Namespace().Root, "operations", r.OperationID+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	before = fixtureFiles(t, o.Namespace().Root)
	if ticket, got, err := l.BeginPhase(r.OperationID, r.Revision, "git"); err != ErrCapacityExceeded || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
		t.Fatalf("oversized stored receipt yielded authority: %+v %v", ticket, err)
	}
	checkpointUnchanged(t, o.Namespace().Root, before)
}

func TestARC47PublicationFailuresReturnNoAuthorityAndRetainLock(t *testing.T) {
	for _, method := range []string{"prepare", "begin", "finish", "observation"} {
		for _, sync := range []string{"file", "directory"} {
			t.Run(method+"/"+sync, func(t *testing.T) {
				root, e, o, l := arc47Owner(t)
				original, plan := arc47Plan(t, root, e, checkpointOperationID)
				var r Receipt
				var ticket WorkerTicket
				if method != "prepare" {
					r = arc47Prepare(t, l, original, plan)
				}
				if method == "finish" || method == "observation" {
					ticket, _ = arc47Begin(t, l, r, "git")
				}
				if method == "observation" {
					r = arc47Finish(t, l, ticket, "succeeded")
				}
				beforeGit := fixtureFiles(t, root)
				injected := errors.New("injected private sync failure")
				calls := 0
				if sync == "file" {
					o.hooks.fileSync = func(*os.File) error { calls++; return injected }
				} else {
					o.hooks.dirSync = func(string) error { calls++; return injected }
				}
				switch method {
				case "prepare":
					if got, err := l.Prepare(original, plan); err != ErrStateBlocked || !reflect.DeepEqual(got, Preparation{}) {
						t.Fatalf("prepare leaked result: %+v %v", got, err)
					}
				case "begin":
					if fresh, got, err := l.BeginPhase(r.OperationID, r.Revision, "git"); err != ErrStateBlocked || fresh != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
						t.Fatalf("begin leaked ticket/result: %+v %+v %v", fresh, got, err)
					}
				case "finish":
					if got, err := l.FinishPhase(ticket, "succeeded"); err != ErrStateBlocked || !reflect.DeepEqual(got, Receipt{}) {
						t.Fatalf("finish leaked result: %+v %v", got, err)
					}
				case "observation":
					if got, err := l.RecordAttachmentObservation(r.OperationID, r.Revision, "unconfigured"); err != ErrStateBlocked || !reflect.DeepEqual(got, Receipt{}) {
						t.Fatalf("observation leaked result: %+v %v", got, err)
					}
				}
				if calls != 1 || !o.poisoned {
					t.Fatal("write did not fail at requested synchronization boundary")
				}
				if err := o.Close(); err != ErrStateBlocked {
					t.Fatal("poisoned close", err)
				}
				if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != ErrOperationBusy {
					t.Fatal("poisoned writer released fence", err)
				}
				if _, err := InspectOperation(fixtureContext(t), e, root, plan.OperationID); err != ErrOperationBusy {
					t.Fatal("uncertain publication readable through retained fence", err)
				}
				if fresh, got, err := l.BeginPhase(plan.OperationID, 1, "git"); err != ErrStateBlocked || fresh != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
					t.Fatal("poisoned owner issued authority", err)
				}
				checkpointUnchanged(t, root, beforeGit)
			})
		}
	}
}
