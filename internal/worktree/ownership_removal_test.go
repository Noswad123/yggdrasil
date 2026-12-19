//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type removalOwnerFixture struct {
	o      *Owner
	l      *Ledger
	r      Receipt
	ticket WorkerTicket
	path   string
	id     string
}

// Creation has known absent-store consent. Removal itself is never executed:
// tests hold the original directory under another name and restore it on exit.
func removalOwnerNew(t *testing.T) removalOwnerFixture {
	t.Helper()
	root, e, storage := checkpointFixture(t)
	parentDir := filepath.Join(storage, "checkout-parent")
	if err := os.Mkdir(parentDir, 0700); err != nil {
		t.Fatal(err)
	}
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "ownership-removal", Path: filepath.Join(parentDir, "target")}))
	parent := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	if parent.AttachmentConsent == nil || parent.AttachmentConsent.Initialized {
		t.Fatal("fixture must have original known absent-store consent")
	}
	l := reconciliationAcquire(t, root, e)
	params := RemoveParams{CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: parent.CheckoutRef, Confirmed: true}}
	review, err := l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, params, removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
		return removalAdmissionWitness(req), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	f := removalOwnerFixture{o: l.owner, l: l, path: review.Plan.Path, id: review.TargetRootIdentity}
	if err := f.o.withOwner(func() error {
		prepared, file, err := l.prepareRemovalLocked(review, parent)
		if err != nil {
			return err
		}
		f.ticket, f.r, _, err = l.beginRemovalLocked(prepared, file)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f removalOwnerFixture) install(t *testing.T) {
	t.Helper()
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	if err := f.o.installRemovalAbsenceLocked(f.ticket, f.path, f.id); err != nil {
		t.Fatal(err)
	}
}

func removalOwnerHold(t *testing.T, path string) func() {
	t.Helper()
	held := path + ".ownership-removal-held"
	if _, err := os.Lstat(held); !os.IsNotExist(err) {
		t.Fatal("hold destination must be absent", err)
	}
	restored := false
	restore := func() {
		t.Helper()
		if restored {
			return
		}
		if _, err := os.Lstat(path); err == nil {
			replacement := held + ".replacement"
			if _, err := os.Lstat(replacement); !os.IsNotExist(err) {
				t.Error("replacement destination must be absent", err)
				return
			}
			if err := os.Rename(path, replacement); err != nil {
				t.Error(err)
				return
			}
		} else if !os.IsNotExist(err) {
			t.Error(err)
			return
		}
		if err := os.Rename(held, path); err != nil {
			t.Error(err)
			return
		}
		restored = true
	}
	if err := os.Rename(path, held); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	return restore
}

func removalOwnerFence(t *testing.T, o *Owner) {
	t.Helper()
	if !o.poisoned || o.Close() != ErrStateBlocked {
		t.Fatal("failed proof did not poison owner")
	}
	lock, err := observedLock(o.repo.CommonDir)
	if err != nil || !sameStateFile(lock, o.lock) {
		t.Fatal("failed proof removed or replaced lock", err)
	}
}

func TestRemovalOwnershipExactAbsenceAndRevoke(t *testing.T) {
	f := removalOwnerNew(t)
	before := len(f.o.ancestors)
	f.install(t)
	// Models deletion inside Start's callback: the permit exists before Start.
	restore := removalOwnerHold(t, f.path)
	if f.o.validate() != nil || f.o.removalPermit == nil || len(f.o.ancestors) != before {
		t.Fatal("exact expected absence was not healthy or changed capture")
	}
	if validateAncestors(f.o.ancestors) != ErrStateBlocked {
		t.Fatal("standalone ancestor validation was relaxed")
	}
	restore()
	f.o.mu.Lock()
	err := f.o.revokeRemovalAbsenceLocked(f.ticket)
	f.o.mu.Unlock()
	if err != nil || f.o.removalPermit != nil || f.o.validate() != nil || len(f.o.ancestors) != before {
		t.Fatal("original root did not permit failed-Start revocation", err)
	}
}

func TestRemovalOwnershipInstallRefusals(t *testing.T) {
	for _, kind := range []string{"ticket-namespace", "ticket-operation", "ticket-worker", "ticket-revision", "ticket-identity", "ticket-digest", "ticket-phase", "wrong-root-id", "noncanonical", "uncaptured", "nested-capture", "source", "common", "namespace", "state", "data", "stacked", "missing-target", "symlink-target"} {
		t.Run(kind, func(t *testing.T) {
			f := removalOwnerNew(t)
			ticket, path, id := f.ticket, f.path, f.id
			switch kind {
			case "ticket-namespace":
				ticket.NamespaceID = checkpointOperationID
			case "ticket-operation":
				ticket.OperationID = checkpointOperationID
			case "ticket-worker":
				ticket.OriginEpoch = checkpointOperationID
			case "ticket-revision":
				ticket.Revision++
			case "ticket-identity":
				ticket.ReceiptIdentity += "other"
			case "ticket-digest":
				ticket.ReceiptDigest = digest("other")
			case "ticket-phase":
				ticket.Phase = "attachment"
			case "wrong-root-id":
				id += "other"
			case "noncanonical":
				path += string(filepath.Separator) + "."
			case "uncaptured":
				path = filepath.Join(filepath.Dir(path), "uncaptured")
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				id, _ = PathIdentity(path)
			case "nested-capture":
				child := filepath.Join(path, "captured-child")
				if err := os.Mkdir(child, 0700); err != nil {
					t.Fatal(err)
				}
				f.o.ancestors[child], _ = PathIdentity(child)
			case "source", "common", "namespace", "state", "data":
				path = map[string]string{"source": f.o.repo.SourceDir, "common": f.o.repo.CommonDir, "namespace": f.o.ns.Root, "state": f.o.roots.StateRoot, "data": f.o.roots.DataRoot}[kind]
				if _, err := os.Lstat(path); os.IsNotExist(err) {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				}
				id, _ = PathIdentity(path)
				f.o.ancestors[path] = id
			case "stacked":
				f.install(t)
			case "missing-target", "symlink-target":
				removalOwnerHold(t, path)
				if kind == "symlink-target" {
					if err := os.Symlink(path+".ownership-removal-held", path); err != nil {
						t.Fatal(err)
					}
				}
			}
			oldPermit := f.o.removalPermit
			before := make(map[string]string, len(f.o.ancestors))
			for p, identity := range f.o.ancestors {
				before[p] = identity
			}
			f.o.mu.Lock()
			err := f.o.installRemovalAbsenceLocked(ticket, path, id)
			f.o.mu.Unlock()
			if err != ErrStateBlocked || f.o.removalPermit != oldPermit || !reflect.DeepEqual(before, f.o.ancestors) {
				t.Fatal("refused install changed permit or capture", err)
			}
		})
	}
}

func TestRemovalOwnershipNoOtherAbsenceOrReplacement(t *testing.T) {
	for _, kind := range []string{"replacement", "symlink", "parent", "prefix-peer", "other-capture", "source", "pin", "receipt"} {
		t.Run(kind, func(t *testing.T) {
			f := removalOwnerNew(t)
			other := filepath.Join(filepath.Dir(f.path), "other")
			if kind == "prefix-peer" {
				other = f.path + "-peer"
			}
			if kind == "prefix-peer" || kind == "other-capture" {
				if err := os.Mkdir(other, 0700); err != nil {
					t.Fatal(err)
				}
				f.o.ancestors[other], _ = PathIdentity(other)
			}
			f.install(t)
			restoreTarget := removalOwnerHold(t, f.path)
			var restoreOther func()
			switch kind {
			case "replacement":
				if err := os.Mkdir(f.path, 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(f.path+".ownership-removal-held", f.path); err != nil {
					t.Fatal(err)
				}
			case "parent":
				restoreOther = removalOwnerHold(t, filepath.Dir(f.path))
			case "prefix-peer", "other-capture":
				restoreOther = removalOwnerHold(t, other)
			case "source":
				restoreOther = removalOwnerHold(t, f.o.repo.SourceDir)
			case "pin":
				restoreOther = removalOwnerHold(t, filepath.Join(f.o.repo.CommonDir, ownerPinName))
			case "receipt":
				restoreOther = removalOwnerHold(t, filepath.Join(f.o.ns.Root, "operations", f.ticket.OperationID+".json"))
			}
			if f.o.validate() != ErrStateBlocked {
				t.Fatal("permit accepted unrelated absence or replacement")
			}
			if restoreOther != nil {
				restoreOther()
			}
			restoreTarget()
		})
	}
}

func TestRemovalOwnershipPendingUnknownCASAndClose(t *testing.T) {
	f := removalOwnerNew(t)
	f.install(t)
	removalOwnerHold(t, f.path)
	// Exercise owner-specific writeStateLeaf cleanup after Rename consumes temp.
	if err := f.o.withOwner(func() error {
		file, err := readNamespaceReceipt(f.o.ns, f.ticket.OperationID)
		if err != nil {
			return err
		}
		r := f.r
		r.Revision++
		r.Status = "uncertain"
		return f.l.save(r, &file)
	}); err != nil {
		t.Fatal("pending unknown CAS with expected absence failed", err)
	}
	if f.o.validate() != nil || f.o.removalPermit == nil {
		t.Fatal("unknown ACK cleared permit or poisoned owner")
	}
	// The executor alone chooses whether cleanup permits healthy Close.
	if err := f.o.Close(); err != nil || f.o.removalPermit == nil {
		t.Fatal("healthy unknown close failed or cleared permit", err)
	}
	if _, err := os.Lstat(filepath.Join(f.o.repo.CommonDir, ownerLockName)); !os.IsNotExist(err) {
		t.Fatal("healthy close retained lock", err)
	}
}

func TestRemovalOwnershipReceiptMustRemainPendingAndBound(t *testing.T) {
	for _, kind := range []string{"action", "evidence", "worker", "path", "ref", "root", "status", "phase", "ack"} {
		t.Run(kind, func(t *testing.T) {
			f := removalOwnerNew(t)
			f.install(t)
			removalOwnerHold(t, f.path)
			r := f.r
			switch kind {
			case "action":
				r.Intent.Action = "create"
			case "evidence":
				r.Removal = nil
			case "worker":
				r.WorkerEpoch = checkpointOperationID
			case "path":
				r.Plan.Path += "-other"
			case "ref":
				r.Plan.CheckoutRef = digest("other")
			case "root":
				copy := *r.Removal
				copy.TargetRootIdentity += "other"
				r.Removal = &copy
			case "status":
				r.Status = "complete"
				r.PendingPhase = ""
				r.Phases.Git.State = "succeeded"
			case "phase":
				r.PendingPhase = "attachment"
			case "ack":
				r.Plan.QuiescenceAck = nil
			}
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.o.ns.Root, "operations", f.ticket.OperationID+".json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if f.o.validate() != ErrStateBlocked {
				t.Fatal("invalid pending typed removal receipt accepted")
			}
		})
	}
}

func TestRemovalOwnershipCommitForgetsOnlyExactCapture(t *testing.T) {
	f := removalOwnerNew(t)
	f.install(t)
	before := make(map[string]string, len(f.o.ancestors))
	for path, identity := range f.o.ancestors {
		before[path] = identity
	}
	removalOwnerHold(t, f.path)
	f.o.mu.Lock()
	err := f.o.commitRemovalAbsenceLocked(f.ticket)
	f.o.mu.Unlock()
	delete(before, f.path)
	if err != nil || f.o.removalPermit != nil || !reflect.DeepEqual(before, f.o.ancestors) || f.o.validate() != nil {
		t.Fatal("commit changed more than exact target capture", err)
	}
}

func TestRemovalOwnershipFailedProofRetainsFenceAndPermit(t *testing.T) {
	for _, kind := range []string{"revoke-absent", "revoke-replacement", "revoke-ticket", "commit-present", "commit-ticket", "commit-capture", "commit-parent", "commit-pin"} {
		t.Run(kind, func(t *testing.T) {
			f := removalOwnerNew(t)
			f.install(t)
			permit := f.o.removalPermit
			ticket := f.ticket
			var restore func()
			switch kind {
			case "revoke-absent", "revoke-replacement", "commit-parent", "commit-pin":
				removalOwnerHold(t, f.path)
				if kind == "revoke-replacement" {
					if err := os.Mkdir(f.path, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "commit-parent" {
					restore = removalOwnerHold(t, filepath.Dir(f.path))
				}
				if kind == "commit-pin" {
					restore = removalOwnerHold(t, filepath.Join(f.o.repo.CommonDir, ownerPinName))
				}
			case "revoke-ticket", "commit-ticket":
				ticket.OriginEpoch = checkpointOperationID
			case "commit-capture":
				f.o.ancestors[f.path] += "other"
			}
			f.o.mu.Lock()
			var err error
			if kind[:6] == "revoke" {
				err = f.o.revokeRemovalAbsenceLocked(ticket)
			} else {
				err = f.o.commitRemovalAbsenceLocked(ticket)
			}
			f.o.mu.Unlock()
			if err != ErrStateBlocked || f.o.removalPermit != permit {
				t.Fatal("failed proof cleared permit", err)
			}
			if restore != nil {
				restore()
			}
			removalOwnerFence(t, f.o)
		})
	}
}

func TestRemovalOwnershipOrdinaryOwnerStaysStrict(t *testing.T) {
	f := removalOwnerNew(t)
	if f.o.removalPermit != nil || f.o.validateOwnedAncestors() != nil {
		t.Fatal("ordinary owner unexpectedly has a permit or is unhealthy")
	}
	removalOwnerHold(t, f.path)
	if f.o.validateOwnedAncestors() != ErrStateBlocked || f.o.validate() != ErrStateBlocked {
		t.Fatal("ordinary owner accepted missing captured target")
	}
}

func TestRemovalOwnershipPermissionErrorIsNotAbsence(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory search permissions")
	}
	f := removalOwnerNew(t)
	f.install(t)
	removalOwnerHold(t, f.path)
	parent := filepath.Dir(f.path)
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0700); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.path); err == nil || os.IsNotExist(err) {
		t.Fatal("fixture did not produce a non-absence error", err)
	}
	if f.o.validateOwnedAncestors() != ErrStateBlocked {
		t.Fatal("permission failure treated as expected absence")
	}
}

func TestRemovalOwnershipInstallRequiresTypedPending(t *testing.T) {
	for _, kind := range []string{"prepared", "uncertain", "no-evidence", "no-ack", "wrong-root"} {
		t.Run(kind, func(t *testing.T) {
			f := removalOwnerNew(t)
			r := f.r
			switch kind {
			case "prepared":
				r.Status, r.PendingPhase, r.WorkerEpoch = "prepared", "", ""
				r.Phases.Git.State = "not_attempted"
			case "uncertain":
				r.Status = "uncertain"
			case "no-evidence":
				r.Removal = nil
			case "no-ack":
				r.Plan.QuiescenceAck = nil
			case "wrong-root":
				copy := *r.Removal
				copy.TargetRootIdentity += "other"
				r.Removal = &copy
			}
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.o.ns.Root, "operations", f.ticket.OperationID+".json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			file, err := readNamespaceReceipt(f.o.ns, f.ticket.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			// Refresh the byte fence so refusal must come from typed pending
			// state or target binding, not merely an obsolete receipt digest.
			ticket := f.ticket
			ticket.ReceiptIdentity, ticket.ReceiptDigest = file.Identity, digest(string(file.Data))
			f.o.mu.Lock()
			err = f.o.installRemovalAbsenceLocked(ticket, f.path, f.id)
			f.o.mu.Unlock()
			if err != ErrStateBlocked || f.o.removalPermit != nil || f.o.ancestors[f.path] != f.id {
				t.Fatal("invalid typed pending receipt installed a permit", err)
			}
		})
	}
}
