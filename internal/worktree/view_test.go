//go:build linux || darwin

package worktree

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryViewAbsentAndInitializedRevisionZeroAreDistinctReadOnly(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	absent := e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{}))
	if absent.Error != nil || absent.Page == nil || len(absent.Page.Items) != 1 || absent.Page.Items[0].CheckoutID != nil {
		t.Fatalf("absent registry view: %+v", absent)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	createAbsent(t, e.StateRoot, e.DataRoot)
	o, err := AcquireOwner(fixtureContext(t), e, root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
	registry, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || registry.NamespaceID == "" || registry.ID != "" || registry.Revision != 0 || registry.Entries == nil || len(registry.Entries) != 0 {
		t.Fatalf("initialized revision-zero observation: %+v %v", registry, err)
	}
	initialized := e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{}))
	if initialized.Error != nil || initialized.Page == nil || initialized.Page.Revision == absent.Page.Revision || initialized.Page.Items[0].CheckoutID != nil {
		t.Fatalf("namespace presence missing from composite revision: %+v", initialized)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	createAbsent(t, filepath.Join(o.ns.Root, "operations", "checkouts.json"))
}

func TestRegistryViewMissingRegistryAfterCompletedCreationBlocks(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}))
	record := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	registryPath := filepath.Join(e.StateRoot, record.RepoID, "operations", "checkouts.json")
	if err := os.Rename(registryPath, filepath.Join(storage, "retained-registry")); err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	for _, req := range []Request{
		checkpointRequest(t, root, "list", ListParams{}),
		checkpointRequest(t, root, "open", OpenParams{CheckoutID: record.CheckoutID}),
		checkpointRequest(t, root, "open", OpenParams{Path: record.Plan.Path}),
	} {
		checkpointError(t, e.Handle(fixtureContext(t), req), "state_blocked")
	}
	if _, err := ObserveRegistry(fixtureContext(t), e, root); err != ErrStateBlocked {
		t.Fatal("missing registry became empty inventory", err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	createAbsent(t, registryPath)
}

func TestRegistryViewBranchSwitchRetainsPhysicalUUID(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}))
	record := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	fixtureGit(t, record.Plan.Path, "switch", "-c", "switched")
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	r := e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", OpenParams{CheckoutID: record.CheckoutID}))
	if r.Error != nil || r.Checkout == nil || r.Checkout.CheckoutID == nil || *r.Checkout.CheckoutID != record.CheckoutID || r.Checkout.CheckoutRef != record.CheckoutRef || r.Checkout.Branch != "switched" {
		t.Fatalf("same physical checkout lost UUID after branch switch: %+v", r)
	}
	registry, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || len(registry.Entries) != 1 || registry.Entries[0].Branch != record.Plan.Branch || registry.Entries[0].ID != record.CheckoutID {
		t.Fatalf("view rewrote historical creation facts: %+v %v", registry, err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestRegistryViewPhysicalReplacementWithAdminMarkerRejectsStaleUUID(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}))
	record := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	retained := record.Plan.Path + "-retained"
	if err := os.Rename(record.Plan.Path, retained); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(record.Plan.Path, 0700); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(retained, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	createWrite(t, filepath.Join(record.Plan.Path, ".git"), string(marker), 0600)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	physical := checkpointOpen(t, e, root, record.Plan.Path)
	if physical.CheckoutID != nil || physical.CheckoutRef == record.CheckoutRef {
		t.Fatal("copied admin marker rebound historical UUID to replacement root")
	}
	checkpointError(t, e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", OpenParams{CheckoutID: record.CheckoutID})), "identity_mismatch")
	listed := e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{}))
	if listed.Error != nil || listed.Page == nil {
		t.Fatalf("replacement inventory: %+v", listed)
	}
	for _, c := range listed.Page.Items {
		if c.CheckoutID != nil && *c.CheckoutID == record.CheckoutID {
			t.Fatal("list attached stale UUID")
		}
	}
	registry, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || len(registry.Entries) != 1 || registry.Entries[0].ID != record.CheckoutID || registry.Entries[0].CheckoutRef != record.CheckoutRef {
		t.Fatalf("observation discarded historical registration: %+v %v", registry, err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}
