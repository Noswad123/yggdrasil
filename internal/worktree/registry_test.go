//go:build linux || darwin

package worktree

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const registryProposal = "33333333-3333-4333-8333-333333333333"
const registryNextProposal = "44444444-4444-4444-8444-444444444444"

func registryEnsure(t *testing.T, o *Owner) (*Registry, RegistryState) {
	t.Helper()
	r := NewRegistry(o)
	s, err := r.Ensure()
	if err != nil || s.Revision != 1 || !uuidPattern.MatchString(s.ID) || s.Entries == nil || len(s.Entries) != 0 {
		t.Fatalf("ensure: %+v %v", s, err)
	}
	return r, s
}

func registryPending(t *testing.T, root string, e Engine, o *Owner, registryID, proposal, operation, path, branch string) Receipt {
	t.Helper()
	params := CreateParams{BranchMode: "new", Path: path, Branch: branch}
	req := checkpointRequest(t, root, "create", params)
	req.OperationID = operation
	snapshot, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	preview := e.createPreview(fixtureContext(t), req, snapshot, params)
	if preview.Error != nil || preview.Plan == nil {
		t.Fatalf("preview: %+v", preview)
	}
	intent, _, err := e.originalIntent(req, params)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLedger(o)
	prepared, err := l.PrepareCreate(intent, *preview.Plan, registryID, proposal)
	if err != nil {
		t.Fatal(err)
	}
	_, pending, err := l.BeginPhase(operation, prepared.Receipt.Revision, "git")
	if err != nil {
		t.Fatal(err)
	}
	return pending
}

func registryCheckout(t *testing.T, root, path string) Checkout {
	t.Helper()
	s, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range s.Checkouts {
		if c.Path == path {
			return c
		}
	}
	t.Fatal("fixture checkout absent")
	return Checkout{}
}

func registryCreated(t *testing.T) (string, Engine, *Owner, *Registry, Receipt, CheckoutRegistration) {
	t.Helper()
	root, e, o, _ := arc47Owner(t)
	r, state := registryEnsure(t, o)
	path := filepath.Join(filepath.Dir(e.StateRoot), "registered")
	pending := registryPending(t, root, e, o, state.ID, registryProposal, checkpointOperationID, path, "registered")
	fixtureGit(t, root, "worktree", "add", "-b", pending.Plan.Branch, path, pending.Plan.BaseCommit)
	entry, err := r.RegisterCreated(fixtureContext(t), registryProposal, pending.OperationID, registryCheckout(t, root, path))
	if err != nil {
		t.Fatal(err)
	}
	return root, e, o, r, pending, entry
}

func TestRegistryReadOnlyAbsentAndRevisionZero(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	if _, err := ObserveRegistry(fixtureContext(t), e, root); err != ErrNamespaceAbsent {
		t.Fatal("absent namespace", err)
	}
	if _, err := os.Lstat(e.StateRoot); !os.IsNotExist(err) {
		t.Fatal("reader created state", err)
	}
	o := arc47Acquire(t, root, e)
	s, err := NewRegistry(o).Snapshot()
	if err != nil || s.NamespaceID != o.ns.ID || s.ID != "" || s.Revision != 0 || s.Entries == nil {
		t.Fatalf("uninitialized registry: %+v %v", s, err)
	}
	if _, err := os.Lstat(filepath.Join(o.ns.Root, "operations", "checkouts.json")); !os.IsNotExist(err) {
		t.Fatal("snapshot wrote registry", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	observed, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || !reflect.DeepEqual(s, observed) {
		t.Fatalf("readonly revision zero: %+v %v", observed, err)
	}
}

func TestRegistryEnsurePreservesNamespaceAndReloads(t *testing.T) {
	root, e, o, _ := arc47Owner(t)
	manifest, pin := o.manifest, o.pin
	r, initial := registryEnsure(t, o)
	file, err := readNamespaceRegistry(o.ns)
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.Ensure()
	if err != nil || !reflect.DeepEqual(initial, again) {
		t.Fatal("ensure changed baseline", err)
	}
	after, err := readNamespaceRegistry(o.ns)
	if err != nil || !sameStateFile(file, after) || !sameStateFile(manifest, o.manifest) || !sameStateFile(pin, o.pin) {
		t.Fatal("ensure republished metadata", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	observed, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || !reflect.DeepEqual(initial, observed) {
		t.Fatal("reader lost registry", err)
	}
	next := arc47Acquire(t, root, e)
	reloaded, err := NewRegistry(next).Ensure()
	if err != nil || !reflect.DeepEqual(initial, reloaded) {
		t.Fatal("reload changed registry", err)
	}
}

func TestRegistryCreatedReplayAtCapacityAndNoReceiptEdits(t *testing.T) {
	root, _, o, r, pending, entry := registryCreated(t)
	before := arc47Read(t, o, pending.OperationID)
	file, err := readNamespaceRegistry(o.ns)
	if err != nil {
		t.Fatal(err)
	}
	r.limits = registryLimits{1, RegistryEntryReservation}
	if err := r.CanReserve(registryProposal); err != nil {
		t.Fatal("counted registered proposal twice", err)
	}
	if err := r.CanReserve(registryNextProposal); err != ErrCapacityExceeded {
		t.Fatal("overbooked registry", err)
	}
	again, err := r.RegisterCreated(fixtureContext(t), entry.ID, entry.OperationID, registryCheckout(t, root, entry.Path))
	if err != nil || again != entry {
		t.Fatalf("historical replay: %+v %v", again, err)
	}
	after, err := readNamespaceRegistry(o.ns)
	if err != nil || !sameStateFile(file, after) || !reflect.DeepEqual(before, arc47Read(t, o, pending.OperationID)) {
		t.Fatal("registration replay wrote metadata", err)
	}
	if before.Status != "applying" || before.PendingPhase != "git" || before.CheckoutID != "" {
		t.Fatal("registry consumed receipt finalization")
	}
}

func TestRegistryPendingReservationsAndMissingEvidence(t *testing.T) {
	root, e, o, _ := arc47Owner(t)
	r, state := registryEnsure(t, o)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	if _, err := NewLedger(o).PrepareCreate(intent, plan, state.ID, registryProposal); err != nil {
		t.Fatal(err)
	}
	header, err := marshalState(state)
	if err != nil {
		t.Fatal(err)
	}
	r.limits = registryLimits{1, RegistryEntryReservation + int64(len(header)) + 64}
	if err := r.CanReserve(registryProposal); err != nil {
		t.Fatal("reservation replay", err)
	}
	if err := r.CanReserve(registryNextProposal); err != ErrCapacityExceeded {
		t.Fatal("pending reservation not counted", err)
	}
	if err := os.Remove(filepath.Join(o.ns.Root, "operations", "checkouts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Ensure(); err != ErrStateBlocked {
		t.Fatal("repaired missing known registry", err)
	}
	if _, err := r.Snapshot(); err != ErrStateBlocked {
		t.Fatal("silently rolled back registry", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveRegistry(fixtureContext(t), e, root); err != ErrStateBlocked {
		t.Fatal("reader ignored missing registry evidence", err)
	}
}

func TestRegistryPublishedEntriesUseActualBytesNotPermanentWorstCaseSlots(t *testing.T) {
	_, _, o, r, _, _ := registryCreated(t)
	file, err := readNamespaceRegistry(o.ns)
	if err != nil {
		t.Fatal(err)
	}
	r.limits = registryLimits{MaxRegistryEntries, int64(len(file.Data)) + RegistryEntryReservation + 64}
	if err := r.CanReserve(registryNextProposal); err != nil {
		t.Fatal("immutable published entry kept a second worst-case reservation", err)
	}
}

func TestRegistryReplacementRetiresWithoutRebinding(t *testing.T) {
	root, e, o, r, pending, first := registryCreated(t)
	// Model historical coordinator finalization; registry never finishes Git.
	err := o.withOwner(func() error {
		l := NewLedger(o)
		record, file, err := l.load(pending.OperationID)
		if err != nil {
			return err
		}
		record.Revision++
		record.Status, record.PendingPhase = "complete", ""
		record.Phases.Git.State, record.Phases.Attachment.State = "succeeded", "unconfigured"
		record.CheckoutID, record.CheckoutRef = first.ID, first.CheckoutRef
		return l.save(record, &file)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Keep the old root alive so this fixture cannot accidentally reuse its inode.
	fixtureGit(t, root, "worktree", "move", first.Path, filepath.Join(t.TempDir(), "old-root"))
	state, err := r.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	next := registryPending(t, root, e, o, state.ID, registryNextProposal, arc47OtherOperation, first.Path, "replacement")
	fixtureGit(t, root, "worktree", "add", "-b", next.Plan.Branch, next.Plan.Path, next.Plan.BaseCommit)
	observed := registryCheckout(t, root, first.Path)
	if observed.CheckoutRef == first.CheckoutRef {
		t.Fatal("replacement fixture did not change physical identity")
	}
	if _, err := r.RegisterCreated(fixtureContext(t), first.ID, first.OperationID, observed); err != ErrOperationConflict {
		t.Fatal("stale UUID adopted replacement", err)
	}
	second, err := r.RegisterCreated(fixtureContext(t), registryNextProposal, next.OperationID, observed)
	if err != nil || second.ID == first.ID || second.Retired {
		t.Fatalf("replacement registration: %+v %v", second, err)
	}
	state, err = r.Snapshot()
	retired := first
	retired.Retired = true
	if err != nil || state.Revision != 3 || len(state.Entries) != 2 || state.Entries[0] != retired || state.Entries[1] != second {
		t.Fatalf("immutable tombstone: %+v %v", state, err)
	}
	r.limits = registryLimits{2, 2 * RegistryEntryReservation}
	if err := r.CanReserve("55555555-5555-4555-8555-555555555555"); err != ErrCapacityExceeded {
		t.Fatal("retired identity was evicted from accounting", err)
	}
}

func TestRegistryRejectsMalformedAndUnsafeWithoutRepair(t *testing.T) {
	for _, kind := range []string{"namespace", "version", "unknown-entry-field", "missing-entry-field", "no-backref", "symlink", "hardlink", "mode", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			_, _, o, _ := arc47Owner(t)
			r, state := registryEnsure(t, o)
			path := filepath.Join(o.ns.Root, "operations", "checkouts.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "namespace":
				data = bytes.Replace(data, []byte(state.NamespaceID), []byte(registryProposal), 1)
			case "version":
				data = bytes.Replace(data, []byte(`"version":1`), []byte(`"version":3`), 1)
			case "unknown-entry-field", "missing-entry-field", "no-backref":
				state.Entries = []CheckoutRegistration{{ID: registryProposal, OperationID: checkpointOperationID, Path: filepath.Join(t.TempDir(), "missing"), CheckoutRef: "physical-ref", Branch: "branch", Head: strings.Repeat("a", 40)}}
				data, err = marshalState(state)
				if err != nil {
					t.Fatal(err)
				}
				if kind == "unknown-entry-field" {
					data = bytes.Replace(data, []byte(`"retired":false`), []byte(`"retired":false,"extension":true`), 1)
				}
				if kind == "missing-entry-field" {
					data = bytes.Replace(data, []byte(`,"retired":false`), nil, 1)
				}
			case "oversize":
				data = bytes.Repeat([]byte("x"), MaxRegistryBytes+1)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if kind == "symlink" || kind == "hardlink" {
				external := filepath.Join(t.TempDir(), "external")
				if err := os.WriteFile(external, data, 0600); err != nil {
					t.Fatal(err)
				}
				if kind == "symlink" {
					err = os.Symlink(external, path)
				} else {
					err = os.Link(external, path)
				}
			} else {
				err = os.WriteFile(path, data, 0600)
				if err == nil && kind == "mode" {
					err = os.Chmod(path, 0644)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Ensure(); err != ErrStateBlocked {
				t.Fatal("unsafe registry accepted", err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("unsafe registry replaced", err)
			}
			actual, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, actual) {
				t.Fatal("unsafe registry bytes changed", err)
			}
		})
	}
}

func TestRegistryPublicationFailuresRetainFence(t *testing.T) {
	for _, stage := range []string{"file-sync", "publish", "cleanup", "dir-sync"} {
		t.Run(stage, func(t *testing.T) {
			_, _, o, _ := arc47Owner(t)
			failure := errors.New("injected registry publication failure")
			switch stage {
			case "file-sync":
				o.hooks.fileSync = func(*os.File) error { return failure }
			case "publish":
				o.hooks.publish = func(string, string, bool) error { return failure }
			case "cleanup":
				o.hooks.cleanup = func(string) error { return failure }
			case "dir-sync":
				o.hooks.dirSync = func(string) error { return failure }
			}
			if _, err := NewRegistry(o).Ensure(); err != ErrStateBlocked || !o.poisoned || o.lastPublication.Identity != "" {
				t.Fatal("uncertain publication escaped owner fence", err)
			}
			if err := o.Close(); err != ErrStateBlocked {
				t.Fatal("poisoned close released fence", err)
			}
			if _, err := os.Lstat(filepath.Join(o.repo.CommonDir, ownerLockName)); err != nil {
				t.Fatal("common fence missing", err)
			}
		})
	}
}

func TestRegistryReaderBusyAndUnknownMetadata(t *testing.T) {
	root, e, o, _ := arc47Owner(t)
	registryEnsure(t, o)
	if _, err := ObserveRegistry(fixtureContext(t), e, root); err != ErrOperationBusy {
		t.Fatal("reader ignored owner", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(o.ns.Root, "operations", checkpointOperationID+".json")
	if err := os.WriteFile(path, []byte(`{"future_metadata":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveRegistry(fixtureContext(t), e, root); err != ErrStateBlocked {
		t.Fatal("unknown receipt became empty view", err)
	}
}

func TestRegistryRequiresApplyingGitAndAuthoritativeObservation(t *testing.T) {
	root, e, o, _ := arc47Owner(t)
	r, state := registryEnsure(t, o)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	l := NewLedger(o)
	prepared, err := l.PrepareCreate(intent, plan, state.ID, registryProposal)
	if err != nil {
		t.Fatal(err)
	}
	observed := Checkout{Path: plan.Path, Branch: plan.Branch, Head: plan.BaseCommit, Available: true, CheckoutRef: "unproven-reference"}
	if _, err := r.RegisterCreated(fixtureContext(t), registryProposal, plan.OperationID, observed); err != ErrOperationConflict {
		t.Fatal("prepared observation was permission", err)
	}
	if _, _, err := l.BeginPhase(plan.OperationID, prepared.Receipt.Revision, "git"); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "worktree", "add", "-b", plan.Branch, plan.Path, plan.BaseCommit)
	observed = registryCheckout(t, root, plan.Path)
	for _, kind := range []string{"ref", "branch", "head", "availability", "proposal"} {
		candidate, proposal := observed, registryProposal
		switch kind {
		case "ref":
			candidate.CheckoutRef = "invented-reference"
		case "branch":
			candidate.Branch = "invented-branch"
		case "head":
			candidate.Head = strings.Repeat("f", 40)
		case "availability":
			candidate.Available = false
		case "proposal":
			proposal = registryNextProposal
		}
		if _, err := r.RegisterCreated(fixtureContext(t), proposal, plan.OperationID, candidate); err != ErrOperationConflict {
			t.Fatalf("accepted %s: %v", kind, err)
		}
	}
	file, err := readNamespaceRegistry(o.ns)
	if err != nil {
		t.Fatal(err)
	}
	// Change Git after capturing the observation without changing physical ref.
	fixtureGit(t, plan.Path, "switch", "-c", "changed-after-observation")
	if _, err := r.RegisterCreated(fixtureContext(t), registryProposal, plan.OperationID, observed); err != ErrOperationConflict {
		t.Fatal("accepted stale branch observation", err)
	}
	after, err := readNamespaceRegistry(o.ns)
	if err != nil || !sameStateFile(file, after) {
		t.Fatal("rejected registration changed registry", err)
	}
}

func TestRegistryWriterUsesRegistryBoundAndPhysicalCAS(t *testing.T) {
	_, _, o, _ := arc47Owner(t)
	registryEnsure(t, o)
	first, err := readNamespaceRegistry(o.ns)
	if err != nil {
		t.Fatal(err)
	}
	data := append(bytes.Repeat([]byte(" "), MaxReceiptBytes), first.Data...)
	err = o.withOwner(func() error {
		publication, err := o.writeRegistryFile(data, &first)
		if err == nil && publication != PublishedSynced {
			return ErrStateBlocked
		}
		return err
	})
	if err != nil {
		t.Fatal("registry incorrectly used receipt readback limit", err)
	}
	var current StateFile
	err = o.withOwner(func() error {
		var err error
		current, err = o.readRegistryFile()
		return err
	})
	if err != nil || !bytes.Equal(current.Data, data) || !sameStateFile(current, o.lastPublication) {
		t.Fatal("synced physical publication missing", err)
	}
	path := filepath.Join(o.ns.Root, "operations", "checkouts.json")
	if err := os.Rename(path, filepath.Join(t.TempDir(), "original-registry")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	err = o.withOwner(func() error {
		publication, err := o.writeRegistryFile(first.Data, &current)
		if publication != NotPublished {
			t.Fatal("stale CAS published")
		}
		return err
	})
	if err != ErrStaleReceipt {
		t.Fatal("CAS adopted physically replaced registry", err)
	}
}
