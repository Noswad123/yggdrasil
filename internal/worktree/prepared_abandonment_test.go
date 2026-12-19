//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func abandonmentReview(t *testing.T, l *Ledger, r Receipt) preparedAbandonmentPreview {
	t.Helper()
	p, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationObserveAttempt)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func abandonmentApply(t *testing.T, l *Ledger, p preparedAbandonmentPreview, before Receipt) preparedAbandonmentResult {
	t.Helper()
	got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
	want := preparedAbandonmentProof{Review: p.Review, IntentDigest: p.IntentDigest,
		AppliedRevision: before.Revision + 1, PublishingEpoch: l.owner.Epoch()}
	if err != nil || got.Historical || !reflect.DeepEqual(got.Evidence, want) {
		t.Fatalf("apply: %+v %v; want %+v", got, err, want)
	}
	before.Revision++
	before.OwnerEpoch = l.owner.Epoch()
	before.Status, before.ErrorCode = "complete", "operation_abandoned_before_effect"
	before.PreparedAbandonment = &want
	if current := arc47Read(t, l.owner, before.OperationID); !reflect.DeepEqual(current, before) {
		t.Fatalf("abandonment changed fields outside its terminal envelope: %+v", current)
	}
	return got
}

func abandonmentRehash(t *testing.T, p preparedAbandonmentPreview) preparedAbandonmentPreview {
	t.Helper()
	var err error
	p.IntentDigest, err = preparedAbandonmentIntent(p.Review)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Compare the entire owned storage tree, including private store history, and
// repository metadata. Only the selected receipt may change during publication.
func abandonmentUnchangedExcept(t *testing.T, root string, before map[string]string, receipt string) {
	t.Helper()
	after := fixtureFiles(t, root)
	delete(before, receipt)
	delete(after, receipt)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("files outside selected receipt changed under %s", root)
	}
}

func TestPreparedAbandonmentHeldOwnerReviewApplyAndHistoricalReplay(t *testing.T) {
	for _, kind := range []string{"create", "create-proposal", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, kind)
			path := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
			oldFile, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			// Hold the old inode alive across the physical CAS.
			held, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			beforeRoot := fixtureFiles(t, root)
			storage := filepath.Dir(e.StateRoot)
			beforeStorage := fixtureFiles(t, storage)
			l.limits.records, l.limits.active = 1, 1
			t.Setenv("PATH", "")
			p := abandonmentReview(t, l, r)
			var scope preparedAbandonmentScope
			if err := l.owner.withOwner(func() error {
				var err error
				scope, err = readPreparedAbandonmentScope(l.owner, r.OperationID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			wantReview := preparedAbandonmentReview{Version: 1, Mode: "abandon_unstarted", Reason: "operator_request",
				Kind: r.Intent.Action, NamespaceID: r.NamespaceID, RepoID: r.RepoID, OperationID: r.OperationID,
				OriginalIntentDigest: r.IntentDigest, AttemptID: reconciliationObserveAttempt, ExpectedRevision: r.Revision,
				ReceiptIdentityDigest: digest("prepared-abandonment-receipt", oldFile.Identity),
				ReceiptDigest:         digest(string(oldFile.Data)), ScopeDigest: scope.digest}
			if p.Review != wantReview {
				t.Fatalf("review lost physical/full-scope bindings: %+v, want %+v", p.Review, wantReview)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(retryStateJSON(t, p.Review), &fields); err != nil || len(fields) != 13 {
				t.Fatal("review must contain exactly thirteen fields", err)
			}
			if hash, err := preparedAbandonmentIntent(p.Review); err != nil || hash != p.IntentDigest {
				t.Fatal("review digest mismatch", err)
			}
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, storage, beforeStorage)
			first := abandonmentApply(t, l, p, r)
			currentFile, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
			if err != nil || currentFile.Identity == oldFile.Identity || reflect.DeepEqual(currentFile.Data, oldFile.Data) {
				t.Fatal("publication did not replace physical receipt and bytes", err)
			}
			abandonmentUnchangedExcept(t, root, beforeRoot, path)
			abandonmentUnchangedExcept(t, storage, beforeStorage, path)
			l.limits = ledgerLimits{}
			t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "changed-default"))
			// Corrupt only fixture-owned private configuration, after publication.
			if _, err := os.Stat(e.DataRoot); err == nil {
				for file := range fixtureFiles(t, e.DataRoot) {
					if filepath.Base(file) == "config.json" {
						createWrite(t, file, "not a private configuration\n", 0600)
					}
				}
			}
			beforeRoot, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
			replayedReview := abandonmentReview(t, l, r)
			if replayedReview != p {
				t.Fatal("historical review regenerated witnesses")
			}
			got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
			if err != nil || !got.Historical || got.Evidence != first.Evidence {
				t.Fatalf("historical replay: %+v %v", got, err)
			}
			for _, change := range []string{"reason", "witness", "attempt"} {
				changed := p
				switch change {
				case "reason":
					changed.Review.Reason = "automatic_resume"
				case "witness":
					changed.Review.ScopeDigest = digest("changed witness", p.Review.ScopeDigest)
					changed = abandonmentRehash(t, changed)
				case "attempt":
					changed.Review.AttemptID = reconciliationObserveOther
					changed = abandonmentRehash(t, changed)
				}
				if got, err := l.applyPreparedAbandonment(fixtureContext(t), changed); err != ErrOperationConflict || got != (preparedAbandonmentResult{}) {
					t.Fatalf("%s replaced permanent proof: %+v %v", change, got, err)
				}
			}
			if got, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationObserveOther); err != ErrOperationConflict || got != (preparedAbandonmentPreview{}) {
				t.Fatalf("different attempt reviewed permanent proof: %+v %v", got, err)
			}
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestPreparedAbandonmentPermanentProofSurvivesMultipleObservations(t *testing.T) {
	root, e, l, r := abandonmentFixture(t, "create")
	observe := func(attempt string) {
		t.Helper()
		if err := l.owner.Close(); err != nil {
			t.Fatal(err)
		}
		p, err := previewReconciliation(fixtureContext(t), e, root, r.OperationID, attempt)
		if err != nil {
			t.Fatal(err)
		}
		l = reconciliationAcquire(t, root, e)
		reconciliationApply(t, l, p, r)
		r = arc47Read(t, l.owner, r.OperationID)
	}
	observe(reconciliationAttemptA)
	priorObservation := r.LatestReconciliation
	p := abandonmentReview(t, l, r)
	first := abandonmentApply(t, l, p, r)
	r = arc47Read(t, l.owner, r.OperationID)
	if !reflect.DeepEqual(r.LatestReconciliation, priorObservation) {
		t.Fatal("abandonment discarded prior observation")
	}
	for _, attempt := range []string{reconciliationAttemptB, reconciliationObserveOther} {
		oldEpoch, oldRevision := r.OwnerEpoch, r.Revision
		observe(attempt)
		if r.OwnerEpoch == oldEpoch || r.Revision != oldRevision+1 || r.LatestReconciliation.Review.AttemptID != attempt ||
			r.PreparedAbandonment == nil || *r.PreparedAbandonment != first.Evidence || first.Evidence.AppliedRevision >= r.Revision {
			t.Fatalf("observation rewrote permanent proof or failed to advance latest slot: %+v", r)
		}
		before := fixtureFiles(t, l.owner.ns.Root)
		got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
		if err != nil || !got.Historical || got.Evidence != first.Evidence || abandonmentReview(t, l, r) != p {
			t.Fatalf("replay projected current receipt rather than original proof: %+v %v", got, err)
		}
		checkpointUnchanged(t, l.owner.ns.Root, before)
	}
}

func TestPreparedAbandonmentInvalidatesSavedBeginInputs(t *testing.T) {
	for _, kind := range []string{"create", "create-proposal", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			_, _, l, r := abandonmentFixture(t, kind)
			file, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			abandonmentApply(t, l, abandonmentReview(t, l, r), r)
			before := fixtureFiles(t, l.owner.ns.Root)
			if kind == "attachment_retry" || kind == "remove" {
				err := l.owner.withOwner(func() error {
					var ticket WorkerTicket
					var pending Receipt
					var next StateFile
					var err error
					if kind == "remove" {
						ticket, pending, next, err = l.beginRemovalLocked(r, file)
					} else {
						ticket, pending, next, err = l.beginAttachmentRetryLocked(r, file)
					}
					if err != ErrStaleReceipt || ticket != (WorkerTicket{}) || !reflect.DeepEqual(pending, Receipt{}) || !reflect.DeepEqual(next, StateFile{}) {
						t.Fatalf("saved typed begin survived: %+v %+v %+v %v", ticket, pending, next, err)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				for _, revision := range []uint64{r.Revision, r.Revision + 1} {
					for _, phase := range []string{"git", "attachment"} {
						ticket, got, err := l.BeginPhase(r.OperationID, revision, phase)
						if err != ErrStaleReceipt || ticket != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) {
							t.Fatalf("generic begin survived: %+v %+v %v", ticket, got, err)
						}
					}
				}
			}
			checkpointUnchanged(t, l.owner.ns.Root, before)
		})
	}
}

func TestPreparedAbandonmentSerializedBeginRace(t *testing.T) {
	for _, first := range []string{"begin", "abandon"} {
		t.Run(first, func(t *testing.T) {
			_, _, l, r := abandonmentFixture(t, "create")
			p := abandonmentReview(t, l, r)
			type beginResult struct {
				ticket  WorkerTicket
				receipt Receipt
				err     error
			}
			begun := make(chan beginResult, 1)
			abandoned := make(chan struct {
				result preparedAbandonmentResult
				err    error
			}, 1)
			begin := func() {
				ticket, receipt, err := l.BeginPhase(r.OperationID, r.Revision, "git")
				begun <- beginResult{ticket, receipt, err}
			}
			apply := func() {
				result, err := l.applyPreparedAbandonment(fixtureContext(t), p)
				abandoned <- struct {
					result preparedAbandonmentResult
					err    error
				}{result, err}
			}
			// Queue only the winning call behind the owner barrier; release the
			// second goroutine only after the winner has durably returned.
			l.owner.mu.Lock()
			if first == "begin" {
				go begin()
				l.owner.mu.Unlock()
				b := <-begun
				if b.err != nil || b.ticket == (WorkerTicket{}) || b.receipt.WorkerEpoch == "" || b.receipt.PendingPhase != "git" {
					t.Fatalf("begin did not win pending publication: %+v", b)
				}
				before := fixtureFiles(t, l.owner.ns.Root)
				go apply()
				a := <-abandoned
				if a.err != ErrStaleReceipt || a.result != (preparedAbandonmentResult{}) {
					t.Fatalf("abandoned a pending worker: %+v", a)
				}
				if got, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationObserveAttempt); err != ErrOperationConflict || got != (preparedAbandonmentPreview{}) {
					t.Fatalf("review admitted pending worker: %+v %v", got, err)
				}
				checkpointUnchanged(t, l.owner.ns.Root, before)
			} else {
				go apply()
				l.owner.mu.Unlock()
				a := <-abandoned
				if a.err != nil || a.result.Historical || a.result.Evidence.IntentDigest != p.IntentDigest {
					t.Fatalf("abandonment did not win: %+v", a)
				}
				before := fixtureFiles(t, l.owner.ns.Root)
				go begin()
				b := <-begun
				if b.err != ErrStaleReceipt || b.ticket != (WorkerTicket{}) || !reflect.DeepEqual(b.receipt, Receipt{}) {
					t.Fatalf("delayed begin obtained authority: %+v", b)
				}
				checkpointUnchanged(t, l.owner.ns.Root, before)
			}
		})
	}
}

func TestPreparedAbandonmentRefusesPendingTypedWorkersAndAbsencePermit(t *testing.T) {
	for _, kind := range []string{"attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, kind)
			p := abandonmentReview(t, l, r)
			file, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			var ticket WorkerTicket
			if err := l.owner.withOwner(func() error {
				var pending Receipt
				var err error
				if kind == "remove" {
					ticket, pending, _, err = l.beginRemovalLocked(r, file)
				} else {
					ticket, pending, _, err = l.beginAttachmentRetryLocked(r, file)
				}
				if err != nil {
					return err
				}
				if ticket == (WorkerTicket{}) || pending.WorkerEpoch == "" || pending.PendingPhase == "" {
					t.Fatal("typed begin did not publish worker authority")
				}
				if kind == "remove" {
					return l.owner.installRemovalAbsenceLocked(ticket, r.Plan.Path, r.Removal.TargetRootIdentity)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			permit := l.owner.removalPermit
			beforeRoot, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, filepath.Dir(e.StateRoot))
			t.Setenv("PATH", "")
			if got, err := l.applyPreparedAbandonment(fixtureContext(t), p); err != ErrStaleReceipt || got != (preparedAbandonmentResult{}) {
				t.Fatalf("pending typed worker abandoned: %+v %v", got, err)
			}
			if got, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, p.Review.AttemptID); err != ErrOperationConflict || got != (preparedAbandonmentPreview{}) {
				t.Fatalf("pending typed worker reviewed: %+v %v", got, err)
			}
			if l.owner.removalPermit != permit || kind == "remove" && permit == nil {
				t.Fatal("abandonment revoked active absence permit")
			}
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, filepath.Dir(e.StateRoot), beforeStorage)
		})
	}
}

func TestPreparedAbandonmentUsesExistingFullReservationWithoutEviction(t *testing.T) {
	root, e, l, r := abandonmentFixture(t, "create")
	other, plan := arc47Plan(t, root, e, arc47OtherOperation)
	l.limits.records, l.limits.active = 1, 1
	before := fixtureFiles(t, l.owner.ns.Root)
	if got, err := l.Prepare(other, plan); err != ErrCapacityExceeded || !reflect.DeepEqual(got, Preparation{}) {
		t.Fatalf("fixture did not exhaust admission: %+v %v", got, err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
	t.Setenv("PATH", "")
	p := abandonmentReview(t, l, r)
	first := abandonmentApply(t, l, p, r)
	l.limits = ledgerLimits{}
	before = fixtureFiles(t, l.owner.ns.Root)
	got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
	if err != nil || !got.Historical || got.Evidence != first.Evidence {
		t.Fatalf("replay charged capacity: %+v %v", got, err)
	}
	// Replay ignores new-admission configuration. Restore a valid but full
	// retained-record limit before checking admission's separate refusal.
	l.limits = ledgerLimits{1, 1, MaxLifecycleMetadata, MaxActiveMetadata}
	if got, err := l.Prepare(other, plan); err != ErrCapacityExceeded || !reflect.DeepEqual(got, Preparation{}) {
		t.Fatalf("admission evicted retained proof: %+v %v", got, err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestPreparedAbandonmentMetadataOnlyPreservesOtherUnknownGitFence(t *testing.T) {
	root, e, l, original := abandonmentFixture(t, "create")
	intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
	selected := arc47Prepare(t, l, intent, plan)
	intent, plan = arc47Plan(t, root, e, reconciliationAttemptB)
	waiting := arc47Prepare(t, l, intent, plan)
	ticket, _ := arc47Begin(t, l, original, "git")
	unknown := arc47Finish(t, l, ticket, "unknown")
	unknownFile, err := readNamespaceReceipt(l.owner.ns, original.OperationID)
	if err != nil || unknown.PendingPhase != "git" || unknown.WorkerEpoch == "" {
		t.Fatal("fixture did not retain unknown Git authority", err)
	}
	t.Setenv("PATH", "")
	if got, err := l.reviewPreparedAbandonment(fixtureContext(t), original.OperationID, reconciliationObserveAttempt); err != ErrOperationConflict || got != (preparedAbandonmentPreview{}) {
		t.Fatalf("unknown Git record reviewed for abandonment: %+v %v", got, err)
	}
	p := abandonmentReview(t, l, selected)
	abandonmentApply(t, l, p, selected)
	before := fixtureFiles(t, l.owner.ns.Root)
	if fresh, receipt, err := l.BeginPhase(waiting.OperationID, waiting.Revision, "git"); err != ErrOperationBusy || fresh != (WorkerTicket{}) || !reflect.DeepEqual(receipt, Receipt{}) {
		t.Fatalf("metadata-only abandonment released global unknown fence: %+v %+v %v", fresh, receipt, err)
	}
	after, err := readNamespaceReceipt(l.owner.ns, original.OperationID)
	if err != nil || !sameStateFile(unknownFile, after) || !reflect.DeepEqual(unknownFile.Data, after.Data) {
		t.Fatal("abandonment rewrote another operation's unknown worker", err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestPreparedAbandonmentScopeDriftDoesNotPublish(t *testing.T) {
	for _, fault := range []string{"receipt-inode", "sibling", "registry-inode", "hook-created", "hook-changed", "namespace-root", "pin", "manifest", "owner-lock"} {
		t.Run(fault, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, "create")
			registryEnsure(t, l.owner)
			var sibling Receipt
			if fault == "sibling" {
				intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
				sibling = arc47Prepare(t, l, intent, plan)
			}
			hook := filepath.Join(l.owner.repo.CommonDir, managedHookLockName)
			if fault == "hook-changed" {
				createWrite(t, hook, reconciliationAttemptA, 0600)
			}
			p := abandonmentReview(t, l, r)
			selected := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
			switch fault {
			case "receipt-inode":
				reconciliationObserveReplace(t, selected)
			case "sibling":
				path := filepath.Join(l.owner.ns.Root, "operations", sibling.OperationID+".json")
				data := attachmentRead(t, path)
				createWrite(t, path, string(append(data, '\n')), 0600)
			case "registry-inode":
				reconciliationObserveReplace(t, filepath.Join(l.owner.ns.Root, "operations", "checkouts.json"))
			case "hook-created", "hook-changed":
				createWrite(t, hook, reconciliationAttemptB, 0600)
			case "namespace-root":
				if err := os.Rename(l.owner.ns.Root, filepath.Join(t.TempDir(), "retained-namespace")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(l.owner.ns.Root, 0700); err != nil {
					t.Fatal(err)
				}
			case "pin":
				reconciliationObserveReplace(t, filepath.Join(l.owner.repo.CommonDir, ownerPinName))
			case "manifest":
				reconciliationObserveReplace(t, filepath.Join(l.owner.ns.Root, "namespace.json"))
			case "owner-lock":
				reconciliationObserveReplace(t, filepath.Join(l.owner.repo.CommonDir, ownerLockName))
			}
			beforeRoot, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, filepath.Dir(e.StateRoot))
			t.Setenv("PATH", "")
			got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
			if (err != ErrStaleReceipt && err != ErrStateBlocked) || got != (preparedAbandonmentResult{}) {
				t.Fatalf("scope drift published proof: %+v %v", got, err)
			}
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, filepath.Dir(e.StateRoot), beforeStorage)
			if fault == "namespace-root" || fault == "pin" || fault == "manifest" || fault == "owner-lock" {
				if !l.owner.poisoned || l.owner.Close() != ErrStateBlocked {
					t.Fatal("invalid owner did not retain poisoned fence")
				}
				checkpointUnchanged(t, root, beforeRoot)
			}
		})
	}
}

func TestPreparedAbandonmentReceiptReplacementDuringStaging(t *testing.T) {
	for _, kind := range []string{"create", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, kind)
			if kind == "create" {
				registryEnsure(t, l.owner)
			}
			selected := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
			retained := filepath.Join(t.TempDir(), "held-original-receipt")
			original, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", "")
			p := abandonmentReview(t, l, r)
			beforeRoot := fixtureFiles(t, root)
			storage := filepath.Dir(e.StateRoot)
			beforeStorage := fixtureFiles(t, storage)
			var replacement StateFile
			syncCalls, publishCalls := 0, 0
			l.owner.hooks.fileSync = func(f *os.File) error {
				syncCalls++
				if syncCalls != 1 || filepath.Dir(f.Name()) != filepath.Dir(selected) || !strings.HasPrefix(filepath.Base(f.Name()), ".write-") {
					return errors.New("unexpected abandonment staging sync")
				}
				current, err := readPrivateFile(selected, MaxReceiptBytes)
				if err != nil {
					return err
				}
				if !sameStateFile(current, original) || !reflect.DeepEqual(current.Data, original.Data) {
					return errors.New("selected receipt changed before adversarial replacement")
				}
				// Model a foreign writer only after the new proof has been staged.
				// Retain the old inode so same-byte replacement cannot reuse it.
				if err := os.Rename(selected, retained); err != nil {
					return err
				}
				if err := os.WriteFile(selected, current.Data, 0600); err != nil {
					return err
				}
				replacement, err = readPrivateFile(selected, MaxReceiptBytes)
				if err != nil {
					return err
				}
				return f.Sync()
			}
			l.owner.hooks.publish = func(string, string, bool) error {
				publishCalls++
				return errors.New("stale abandonment reached publication")
			}
			got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
			if err != ErrStaleReceipt || got != (preparedAbandonmentResult{}) || syncCalls != 1 || publishCalls != 0 {
				t.Fatalf("staging replacement bypassed physical CAS: %+v %v sync=%d publish=%d", got, err, syncCalls, publishCalls)
			}
			after, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
			if err != nil || replacement.Identity == "" || replacement.Identity == original.Identity ||
				!sameStateFile(after, replacement) || !reflect.DeepEqual(after.Data, original.Data) {
				t.Fatal("foreign same-byte replacement was not preserved", err)
			}
			held, err := readPrivateFile(retained, MaxReceiptBytes)
			if err != nil || !sameStateFile(held, original) || !reflect.DeepEqual(held.Data, original.Data) {
				t.Fatal("retained original inode or bytes changed", err)
			}
			if current := arc47Read(t, l.owner, r.OperationID); !reflect.DeepEqual(current, r) || current.PreparedAbandonment != nil || current.WorkerEpoch != "" || current.PendingPhase != "" {
				t.Fatalf("stale publication created proof or worker authority: %+v", current)
			}
			if l.owner.poisoned || l.owner.validate() != nil {
				t.Fatal("clean stale-CAS refusal poisoned the owner")
			}
			// Snapshots include every directory entry, so these also reject any
			// leaked staging file. Receipt bytes and mode are intentionally equal.
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestPreparedAbandonmentRootsAndCancellation(t *testing.T) {
	root, e, l, r := abandonmentFixture(t, "create")
	p := abandonmentReview(t, l, r)
	canceled, cancel := context.WithCancel(fixtureContext(t))
	cancel()
	before := fixtureFiles(t, l.owner.ns.Root)
	if got, err := l.reviewPreparedAbandonment(canceled, r.OperationID, reconciliationObserveAttempt); err != ErrStateBlocked || got != (preparedAbandonmentPreview{}) {
		t.Fatalf("canceled review: %+v %v", got, err)
	}
	if got, err := l.applyPreparedAbandonment(canceled, p); err != ErrStateBlocked || got != (preparedAbandonmentResult{}) {
		t.Fatalf("canceled apply after review: %+v %v", got, err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	other := e
	other.DataRoot = filepath.Join(filepath.Dir(e.DataRoot), "different-data")
	wrong := reconciliationAcquire(t, root, other)
	before = fixtureFiles(t, wrong.owner.ns.Root)
	if got, err := wrong.applyPreparedAbandonment(fixtureContext(t), p); err != ErrOperationConflict || got != (preparedAbandonmentResult{}) {
		t.Fatalf("fresh apply adopted wrong roots: %+v %v", got, err)
	}
	checkpointUnchanged(t, wrong.owner.ns.Root, before)
	if err := wrong.owner.Close(); err != nil {
		t.Fatal(err)
	}
	l = reconciliationAcquire(t, root, e)
	first := abandonmentApply(t, l, p, r)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	wrong = reconciliationAcquire(t, root, other)
	t.Setenv("PATH", "")
	before = fixtureFiles(t, wrong.owner.ns.Root)
	got, err := wrong.applyPreparedAbandonment(fixtureContext(t), p)
	if err != nil || !got.Historical || got.Evidence != first.Evidence {
		t.Fatalf("historical proof required original execution roots: %+v %v", got, err)
	}
	checkpointUnchanged(t, wrong.owner.ns.Root, before)
}

func TestPreparedAbandonmentPublicationFaultsRetainFence(t *testing.T) {
	for _, boundary := range []string{"file-sync", "directory-sync", "publication-before", "publication-after", "cleanup"} {
		t.Run(boundary, func(t *testing.T) {
			root, _, l, r := abandonmentFixture(t, "create")
			p := abandonmentReview(t, l, r)
			failure := errors.New("injected abandonment publication failure")
			calls := 0
			switch boundary {
			case "file-sync":
				l.owner.hooks.fileSync = func(*os.File) error { calls++; return failure }
			case "directory-sync":
				l.owner.hooks.dirSync = func(string) error { calls++; return failure }
			case "publication-before":
				l.owner.hooks.publish = func(string, string, bool) error { calls++; return failure }
			case "publication-after":
				l.owner.hooks.publish = func(a, b string, replace bool) error {
					calls++
					if err := publishPrivate(a, b, replace); err != nil {
						return err
					}
					return failure
				}
			case "cleanup":
				// CAS rename consumes the staged path on success. Force the
				// existing writer's failure-cleanup path while it still exists.
				l.owner.hooks.publish = func(string, string, bool) error { return failure }
				l.owner.hooks.cleanup = func(string) error { calls++; return failure }
			}
			before := fixtureFiles(t, root)
			got, err := l.applyPreparedAbandonment(fixtureContext(t), p)
			if err != ErrStateBlocked || got != (preparedAbandonmentResult{}) || calls != 1 || !l.owner.poisoned {
				t.Fatalf("publication failure leaked successful evidence: %+v %v calls=%d", got, err, calls)
			}
			if err := l.owner.Close(); err != ErrStateBlocked {
				t.Fatal("poisoned owner released fence", err)
			}
			if got, err := l.applyPreparedAbandonment(fixtureContext(t), p); err != ErrStateBlocked || got != (preparedAbandonmentResult{}) {
				t.Fatalf("poisoned owner replayed proof: %+v %v", got, err)
			}
			checkpointUnchanged(t, root, before)
		})
	}
}

type abandonmentHostTrap struct{ t *testing.T }

func (h abandonmentHostTrap) CheckRemoval(context.Context, removalHostRequest) (removalHostWitness, error) {
	h.t.Fatal("abandoned removal consulted runtime host")
	return removalHostWitness{}, ErrStateBlocked
}

func TestPreparedAbandonmentOriginalCoordinatorsNeverResume(t *testing.T) {
	for _, kind := range []string{"create", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, kind)
			abandonmentApply(t, l, abandonmentReview(t, l, r), r)
			var got *Receipt
			var historical bool
			if kind == "create" {
				if err := l.owner.Close(); err != nil {
					t.Fatal(err)
				}
			}
			beforeRoot, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, filepath.Dir(e.StateRoot))
			switch kind {
			case "create":
				// InspectOperation may read Git with ownership closed. The traps
				// and whole-tree comparison prove no product execution, not zero Git.
				req := Request{Version: Version, RequestID: "abandoned-original", Action: "create", Apply: true,
					SourceDir: r.Intent.SourceDir, Params: r.Intent.Params, OperationID: r.OperationID,
					Plan: &r.Plan, Expected: &Expected{RepoID: r.RepoID, InventoryRevision: r.Plan.InventoryRevision, PlanDigest: r.Plan.Digest}}
				reply := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
					beforeAcquire:    func() { t.Fatal("original replay reached new execution admission") },
					beforeGit:        func() { t.Fatal("original replay reached Git execution") },
					beforeAttachment: func() { t.Fatal("original replay reached attachment") },
					run: func(context.Context, Repository, Plan) gitCreateResult {
						t.Fatal("original replay ran Git")
						return gitCreateResult{}
					},
				})
				got, historical = reply.Receipt, reply.Historical
				if reply.Error == nil || reply.Error.Code != "operation_abandoned_before_effect" {
					t.Fatalf("original replay omitted abandonment code: %+v", reply)
				}
			case "attachment_retry":
				t.Setenv("PATH", "")
				reply, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), attachmentRetryReview{Intent: r.Intent, Plan: r.Plan}, attachmentRetryHooks{
					newSession:   func(context.Context) attachmentRetrySession { t.Fatal("replay opened store session"); return nil },
					beforeAttach: func() { t.Fatal("replay attempted attachment") },
				})
				if err != nil || reply.ObservedEffects != nil {
					t.Fatalf("original retry: %+v %v", reply, err)
				}
				got, historical = reply.Receipt, reply.Historical
			case "remove":
				t.Setenv("PATH", "")
				reply, err := l.applyProtectedRemovalWithHooks(fixtureContext(t), protectedRemovalReview{Intent: r.Intent, Plan: r.Plan}, abandonmentHostTrap{t}, removalHooks{
					newSession: func(context.Context) removalGuardSession { t.Fatal("replay opened removal store session"); return nil },
					beforeGit:  func() { t.Fatal("replay attempted removal") },
					run: func(context.Context, Repository, Plan, func(func() error) error) gitCreateResult {
						t.Fatal("replay ran removal Git")
						return gitCreateResult{}
					},
				})
				if err != nil || reply.ObservedGit != nil || reply.TargetAbsent || reply.RegistryRetired {
					t.Fatalf("original removal: %+v %v", reply, err)
				}
				got, historical = reply.Receipt, reply.Historical
			}
			if !historical || got == nil || got.Status != "complete" || got.Phases != emptyPhases() || got.WorkerEpoch != "" || got.PendingPhase != "" || got.ErrorCode != "operation_abandoned_before_effect" || got.PreparedAbandonment == nil {
				t.Fatalf("original operation resumed or lost terminal proof: %+v", got)
			}
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, filepath.Dir(e.StateRoot), beforeStorage)
		})
	}
}

func TestPreparedAbandonmentReplayStillValidatesCurrentSchemas(t *testing.T) {
	for _, fault := range []string{"registry-version", "receipt-type", "receipt-version", "sibling-version"} {
		t.Run(fault, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, "create")
			registryEnsure(t, l.owner)
			var sibling Receipt
			if fault == "sibling-version" {
				intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
				sibling = arc47Prepare(t, l, intent, plan)
			}
			p := abandonmentReview(t, l, r)
			abandonmentApply(t, l, p, r)
			path := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
			if fault == "registry-version" {
				path = filepath.Join(l.owner.ns.Root, "operations", "checkouts.json")
			} else if fault == "sibling-version" {
				path = filepath.Join(l.owner.ns.Root, "operations", sibling.OperationID+".json")
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(attachmentRead(t, path), &fields); err != nil {
				t.Fatal(err)
			}
			if fault == "receipt-type" {
				fields["status"] = json.RawMessage(`42`)
			} else {
				fields["version"] = json.RawMessage(`99`)
			}
			createWrite(t, path, string(retryStateJSON(t, fields)), 0600)
			beforeRoot, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, filepath.Dir(e.StateRoot))
			t.Setenv("PATH", "")
			if got, err := l.applyPreparedAbandonment(fixtureContext(t), p); err != ErrStateBlocked || got != (preparedAbandonmentResult{}) {
				t.Fatalf("historical replay skipped current schema health: %+v %v", got, err)
			}
			if got, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, p.Review.AttemptID); err != ErrStateBlocked || got != (preparedAbandonmentPreview{}) {
				t.Fatalf("historical review skipped current schema health: %+v %v", got, err)
			}
			checkpointUnchanged(t, root, beforeRoot)
			checkpointUnchanged(t, filepath.Dir(e.StateRoot), beforeStorage)
		})
	}
}

func TestPreparedAbandonmentRequiresHealthyAlreadyHeldOwner(t *testing.T) {
	root, e, l, r := abandonmentFixture(t, "create")
	p := abandonmentReview(t, l, r)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	beforeRoot, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, filepath.Dir(e.StateRoot))
	t.Setenv("PATH", "")
	for _, ledger := range []*Ledger{nil, NewLedger(nil), l} {
		if got, err := ledger.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, p.Review.AttemptID); err != ErrStateBlocked || got != (preparedAbandonmentPreview{}) {
			t.Fatalf("unheld owner reviewed: %+v %v", got, err)
		}
		if got, err := ledger.applyPreparedAbandonment(fixtureContext(t), p); err != ErrStateBlocked || got != (preparedAbandonmentResult{}) {
			t.Fatalf("unheld owner published: %+v %v", got, err)
		}
	}
	checkpointUnchanged(t, root, beforeRoot)
	checkpointUnchanged(t, filepath.Dir(e.StateRoot), beforeStorage)
}

func TestPreparedAbandonmentRejectsMalformedPreviewWithoutWrites(t *testing.T) {
	_, _, l, r := abandonmentFixture(t, "create")
	p := abandonmentReview(t, l, r)
	before := fixtureFiles(t, l.owner.ns.Root)
	for _, fault := range []string{"mode", "reason", "kind", "attempt", "hash"} {
		changed := p
		switch fault {
		case "mode":
			changed.Review.Mode = "resume"
		case "reason":
			changed.Review.Reason = "timeout"
		case "kind":
			changed.Review.Kind = "unknown"
		case "attempt":
			changed.Review.AttemptID = r.OperationID
		case "hash":
			changed.IntentDigest = strings.Repeat("z", 64)
		}
		if got, err := l.applyPreparedAbandonment(fixtureContext(t), changed); err != ErrOperationConflict || got != (preparedAbandonmentResult{}) {
			t.Fatalf("%s accepted: %+v %v", fault, got, err)
		}
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}
