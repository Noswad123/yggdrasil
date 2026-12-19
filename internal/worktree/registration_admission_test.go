//go:build linux || darwin

package worktree

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/store"
)

func registrationReviewed(t *testing.T, e Engine, req Request) existingRegistrationReview {
	t.Helper()
	preview := e.Handle(fixtureContext(t), req)
	if preview.Error != nil || preview.Plan == nil {
		t.Fatal("registration preview", preview)
	}
	v, err := validatePublicPlan(publicSavedApply(t, preview))
	if err != nil || v.Registration == nil {
		t.Fatal("registration review", err)
	}
	return *v.Registration
}

func TestRegistrationFencedFirstAdmissionRejectsHEADChangeWithoutInitialization(t *testing.T) {
	root, e, _, _, _ := registrationFixture(t)
	review := registrationReviewed(t, e, registrationRequest(t, root, root))
	result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), review, existingRegistrationHooks{beforeAcquire: func() {
		fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "race before registration fence")
	}})
	if err == nil || result.Receipt != nil {
		t.Fatal("stale first admission succeeded", result, err)
	}
	createAbsent(t, e.StateRoot, e.DataRoot, filepath.Join(root, ".git", ownerPinName), filepath.Join(root, ".git", ownerLockName))
}

func TestRegistrationFencedFirstAdmissionRefusesCompetingEmptyNamespace(t *testing.T) {
	root, e, _, _, _ := registrationFixture(t)
	// Keep ancestor identities unchanged so rejection must distinguish the
	// competing namespace itself, not merely a newly created StateRoot.
	if err := os.Mkdir(e.StateRoot, 0700); err != nil {
		t.Fatal(err)
	}
	review := registrationReviewed(t, e, registrationRequest(t, root, root))
	var competitor Namespace
	var before map[string]string
	result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), review, existingRegistrationHooks{beforeAcquire: func() {
		o, err := AcquireOwner(fixtureContext(t), e, root, true)
		if err != nil {
			t.Fatal(err)
		}
		competitor = o.ns
		if err := o.Close(); err != nil {
			t.Fatal(err)
		}
		before = fixtureFiles(t, e.StateRoot)
	}})
	if err == nil || result.Receipt != nil {
		t.Fatal("adopted independently initialized namespace", result, err)
	}
	checkpointUnchanged(t, e.StateRoot, before)
	ns, observeErr := ObserveNamespace(fixtureContext(t), e, root)
	if observeErr != nil || ns != competitor {
		t.Fatal("replaced competing namespace", ns, observeErr)
	}
	createAbsent(t, filepath.Join(ns.Root, "operations", "checkouts.json"), filepath.Join(ns.Root, "operations", review.Plan.OperationID+".json"), filepath.Join(root, ".git", ownerLockName))
}

func TestRegistrationRechecksPhysicalParentBeforeInitializationAndPreparation(t *testing.T) {
	for _, boundary := range []string{"beforeAcquire", "afterAcquire"} {
		t.Run(boundary, func(t *testing.T) {
			root, e, storage, _, _ := registrationFixture(t)
			parent := filepath.Join(storage, "checkout-parent")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(parent, "existing")
			fixtureGit(t, root, "worktree", "add", "--detach", path, "HEAD")
			review := registrationReviewed(t, e, registrationRequest(t, root, path))
			replace := func() {
				if err := os.Rename(parent, parent+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(parent+"-original", "existing"), path); err != nil {
					t.Fatal(err)
				}
				fresh, err := Discover(fixtureContext(t), root)
				if err != nil || fresh.Revision != review.Plan.InventoryRevision || registryCheckout(t, root, path).CheckoutRef != review.Plan.CheckoutRef {
					t.Fatal("parent replacement changed checkout incarnation", err)
				}
			}
			hooks := existingRegistrationHooks{}
			var acquired Namespace
			var ownedLock StateFile
			if boundary == "beforeAcquire" {
				hooks.beforeAcquire = replace
			} else {
				hooks.afterAcquire = func(o *Owner) {
					acquired, ownedLock = o.ns, o.lock
					replace()
				}
			}
			result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), review, hooks)
			if err == nil || result.Receipt != nil {
				t.Fatal("parent replacement admitted", result, err)
			}
			if boundary == "beforeAcquire" {
				createAbsent(t, e.StateRoot, filepath.Join(root, ".git", ownerPinName))
			} else {
				// Changing a captured ancestor after acquisition poisons ownership.
				// The lock must remain fenced, not be broken to make inspection pass.
				if _, err := ObserveNamespace(fixtureContext(t), e, root); err != ErrOperationBusy {
					t.Fatal("replaced acquired ancestor did not retain its fence", err)
				}
				lock, err := observedLock(filepath.Join(root, ".git"))
				if err != nil || !sameStateFile(lock, ownedLock) {
					t.Fatal("poisoned owner lost or replaced its lock", err)
				}
				createAbsent(t, filepath.Join(acquired.Root, "operations", "checkouts.json"), filepath.Join(acquired.Root, "operations", review.Plan.OperationID+".json"))
				return
			}
			createAbsent(t, filepath.Join(root, ".git", ownerLockName))
		})
	}
}

func TestRegistrationRevisionExhaustionPrecedesPreparation(t *testing.T) {
	root, e, _, _, _ := registrationFixture(t)
	o, err := AcquireOwner(fixtureContext(t), e, root, true)
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := registryEnsure(t, o)
	err = o.withOwner(func() error {
		reg, file, _, _, err := readRegistryScope(o.ns)
		if err != nil {
			return err
		}
		reg.Revision = math.MaxUint64
		return registry.save(reg, &file)
	})
	if err != nil {
		t.Fatal(err)
	}
	ns := o.ns
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	review := registrationReviewed(t, e, registrationRequest(t, root, root))
	before := fixtureFiles(t, e.StateRoot)
	result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), review, existingRegistrationHooks{afterPrepared: func(*Owner) error { t.Fatal("revision exhaustion stranded a prepared receipt"); return nil }})
	if err != ErrCapacityExceeded || result.Receipt != nil {
		t.Fatal("revision exhaustion admitted", result, err)
	}
	checkpointUnchanged(t, e.StateRoot, before)
	createAbsent(t, filepath.Join(ns.Root, "operations", review.Plan.OperationID+".json"), filepath.Join(root, ".git", ownerLockName))
}

func TestRegistrationSiblingMissingParentUsesOnlyOwnedAncestorTransition(t *testing.T) {
	root, e, storage, a, calls := registrationFixture(t)
	missing := filepath.Join(storage, "missing", "shared")
	e.StateRoot, e.DataRoot = filepath.Join(missing, "state"), filepath.Join(missing, "data")
	a.present = func(ctx context.Context, request hostPresentRequest) (hostPresentationReply, error) {
		(*calls)++
		o, err := AcquireOwner(ctx, e, root, false)
		if err != nil {
			t.Fatal("host call held lifecycle ownership", err)
		}
		if err := o.Close(); err != nil {
			t.Fatal(err)
		}
		return hostedExecSuccess(request), nil
	}
	req := registrationRequest(t, root, root)
	preview := e.Handle(fixtureContext(t), req)
	apply := publicSavedApply(t, preview)
	v, err := validatePublicPlan(apply)
	if err != nil {
		t.Fatal(err)
	}
	createAbsent(t, filepath.Join(storage, "missing"))
	got := e.Handle(fixtureContext(t), apply)
	if got.Error != nil || got.Disposition != "succeeded" || got.Receipt == nil || got.PresentationReceipt == nil {
		t.Fatal("own ancestor initialization invalidated original review", got)
	}
	absence, err := store.ObserveUnconfigured(fixtureContext(t), root, e.DataRoot)
	if err != nil || absence != got.Receipt.ExistingRegistration.Unconfigured || absence.AncestorDigest == v.Registration.Evidence.Unconfigured.AncestorDigest {
		t.Fatal("did not retain actual post-init absence", absence, err)
	}
	params, err := decodeExistingRegistrationParams(got.Receipt.Intent)
	reviewedParams, reviewErr := decodeExistingRegistrationParams(v.Registration.Intent)
	if err != nil || reviewErr != nil || !reflect.DeepEqual(params, reviewedParams) || got.Receipt.Plan.Digest != v.Registration.Plan.Digest || got.Phases.Git.State != "not_attempted" || got.Phases.Attachment.State != "not_attempted" {
		t.Fatal("rebased reviewed choices or fabricated phases", got)
	}
	count := *calls
	e.hosts = nil
	for _, replayReq := range []Request{req, apply} {
		replay := e.Handle(fixtureContext(t), replayReq)
		if !replay.Historical || replay.Error != nil || !reflect.DeepEqual(replay.Receipt, got.Receipt) || !reflect.DeepEqual(replay.PresentationReceipt, got.PresentationReceipt) || *calls != count {
			t.Fatal("historical sibling-root replay consulted IPC", replay)
		}
	}
	createAbsent(t, e.DataRoot)
}

func TestRegistrationRejectsUnownedAncestorCreationBeforeFence(t *testing.T) {
	root, e, storage, _, _ := registrationFixture(t)
	missing := filepath.Join(storage, "missing")
	e.StateRoot, e.DataRoot = filepath.Join(missing, "state"), filepath.Join(missing, "data")
	review := registrationReviewed(t, e, registrationRequest(t, root, root))
	result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), review, existingRegistrationHooks{beforeAcquire: func() {
		if err := os.Mkdir(missing, 0700); err != nil {
			t.Fatal(err)
		}
	}})
	if err == nil || result.Receipt != nil {
		t.Fatal("unowned ancestor creation became a new absence baseline", result, err)
	}
	createAbsent(t, e.StateRoot, e.DataRoot, filepath.Join(root, ".git", ownerPinName), filepath.Join(root, ".git", ownerLockName))
}

func TestRegistrationRejectsUnownedDataRootCreationAfterInitialization(t *testing.T) {
	root, e, storage, _, _ := registrationFixture(t)
	missing := filepath.Join(storage, "missing")
	e.StateRoot, e.DataRoot = filepath.Join(missing, "state"), filepath.Join(missing, "data")
	review := registrationReviewed(t, e, registrationRequest(t, root, root))
	result, err := e.applyExistingRegistrationWithHooks(fixtureContext(t), review, existingRegistrationHooks{afterAcquire: func(*Owner) {
		if err := os.Mkdir(e.DataRoot, 0700); err != nil {
			t.Fatal(err)
		}
	}})
	if err == nil || result.Receipt != nil {
		t.Fatal("allowed unowned data-root creation merely because store remained absent", result, err)
	}
	ns, observeErr := ObserveNamespace(fixtureContext(t), e, root)
	if observeErr != nil {
		t.Fatal(observeErr)
	}
	createAbsent(t, filepath.Join(ns.Root, "operations", "checkouts.json"), filepath.Join(ns.Root, "operations", review.Plan.OperationID+".json"), filepath.Join(root, ".git", ownerLockName))
}

func TestRegistrationAncestorDigestMustMatchPhysicalFence(t *testing.T) {
	root, e, _, _, _ := registrationFixture(t)
	review := registrationReviewed(t, e, registrationRequest(t, root, root))
	ancestors, err := registrationAncestors(e.StateRoot, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ValidateUnconfiguredAncestors(review.Evidence.Unconfigured, e.DataRoot, ancestors); err != nil {
		t.Fatal(err)
	}
	bad := review.Evidence.Unconfigured
	bad.AncestorDigest = digest("unrelated physical baseline")
	if store.ValidateUnconfiguredAncestors(bad, e.DataRoot, ancestors) == nil {
		t.Fatal("ignored ancestor digest")
	}
	delete(ancestors, e.DataRoot)
	if store.ValidateUnconfiguredAncestors(review.Evidence.Unconfigured, e.DataRoot, ancestors) == nil {
		t.Fatal("accepted incomplete physical ancestor fence")
	}
}
