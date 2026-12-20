package worktree

import (
	"bytes"
	"context"
	"path/filepath"
	"time"
)

type reconciliationScope struct {
	record    Receipt
	file      StateFile
	registry  RegistryState
	digest    string
	hookFence string
	ns        Namespace
}

func reconciliationReservationFits(records, active int, controlBytes int64) bool {
	return preferencesReservationFits(records, active, controlBytes, true)
}

// New admissions reserve both documents. Existing reservations without a UI
// document retain the original accounting so migration cannot strand workers.
func preferencesReservationFits(records, active int, controlBytes int64, reserveUI bool) bool {
	if records < 0 || records > MaxReceiptRecords || active < 0 || active > records || active > MaxActiveRecords || controlBytes < 0 || controlBytes > MaxLifecycleMetadata {
		return false
	}
	if reserveUI {
		controlBytes += MaxUIPreferencesBytes
	}
	return int64(active)*MaxReceiptBytes <= MaxActiveMetadata && int64(records)*MaxReceiptBytes+MaxRegistryBytes+maxPlacementPreferencesBytes+controlBytes <= MaxLifecycleMetadata
}

func existingPreferencesReservationFits(ns Namespace, records, active int, controlBytes int64) (bool, error) {
	_, err := readNamespaceLeaf(ns, presentationPreferencesLeaf, "")
	if err != nil && err != ErrOperationNotFound {
		return false, err
	}
	return preferencesReservationFits(records, active, controlBytes, err == nil), nil
}

// readReconciliationScope reads only lifecycle metadata and the retained hook
// fence. It never acquires ownership, initializes a registry, or invokes Git.
// The common owner lock is deliberately excluded: preview observes it absent,
// whereas apply must already hold it.
func readReconciliationScope(ns Namespace, repo Repository, id string) (reconciliationScope, error) {
	scope, err := readJoinedOperationScope(ns, repo, id)
	if err == nil && scope.record.Intent.Action != "create" {
		return reconciliationScope{}, ErrStateBlocked
	}
	return scope, err
}

// readJoinedOperationScope is kind-neutral; effect admission belongs to callers.
func readJoinedOperationScope(ns Namespace, repo Repository, id string) (reconciliationScope, error) {
	var result reconciliationScope
	if !uuidPattern.MatchString(id) || repo.ID != ns.RepoID || repo.CommonDir != ns.CommonDir || namespaceScope(ns) != nil {
		return result, ErrStateBlocked
	}
	loaded, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(ns.Root)}, repo)
	if err != nil {
		return result, err
	}
	if loaded != ns {
		return result, ErrStateBlocked
	}
	registry, registryFile, records, stamp, err := readRegistryScope(ns)
	if err != nil {
		return result, err
	}
	active := 0
	found := false
	for _, record := range records {
		if record.Status != "complete" && !leftoverRecovered(record) {
			active++
		}
		if record.OperationID == id {
			result.record, found = record, true
		}
	}
	// This is an existing reservation, not fresh admission. Equality is allowed.
	fits, err := existingPreferencesReservationFits(ns, len(records), active, int64(len(manifest.Data)+len(pin.Data)+37))
	if err != nil {
		return reconciliationScope{}, err
	}
	if !fits {
		return reconciliationScope{}, ErrCapacityExceeded
	}
	if !found {
		return reconciliationScope{}, ErrOperationNotFound
	}
	file, err := readNamespaceReceipt(ns, id)
	if err != nil {
		if err == ErrOperationNotFound {
			err = ErrOperationBusy
		}
		return reconciliationScope{}, err
	}
	decoded, err := decodeReceipt(ns, id, file)
	if err != nil {
		return reconciliationScope{}, err
	}
	expected, err := marshalState(result.record)
	if err != nil {
		return reconciliationScope{}, ErrStateBlocked
	}
	actual, err := marshalState(decoded)
	if err != nil {
		return reconciliationScope{}, ErrStateBlocked
	}
	if !bytes.Equal(expected, actual) {
		return reconciliationScope{}, ErrOperationBusy
	}
	hook, err := readPrivateFile(filepath.Join(repo.CommonDir, managedHookLockName), 64)
	hookFence := "present"
	if err == ErrOperationNotFound {
		hookFence = "absent"
	} else if err != nil {
		return reconciliationScope{}, err
	}
	// Presence is evidence only, not liveness or authority. Legacy empty locks
	// are valid when the safe-file reader accepts their metadata.
	namespaceData, err := marshalState(ns)
	if err != nil {
		return reconciliationScope{}, ErrStateBlocked
	}
	registryFence := "present"
	if registry.ID == "" {
		registryFence = "absent"
	}
	result.digest = digest("ygg.worktree.reconcile.scope.v1", string(namespaceData),
		manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data),
		registryFence, registryFile.Identity, stamp, hookFence, hook.Identity, string(hook.Data))
	loaded, nextManifest, nextPin, err := loadNamespace(Engine{StateRoot: filepath.Dir(ns.Root)}, repo)
	if err != nil || loaded != ns {
		return reconciliationScope{}, ErrStateBlocked
	}
	if !sameStateFile(manifest, nextManifest) || !sameStateFile(pin, nextPin) {
		return reconciliationScope{}, ErrOperationBusy
	}
	// Fence the parent again, including its inode: equal bytes alone cannot
	// establish that this is still the receipt version captured above.
	next, err := readNamespaceReceipt(ns, id)
	if err != nil {
		if err == ErrOperationNotFound {
			err = ErrOperationBusy
		}
		return reconciliationScope{}, err
	}
	nextRecord, err := decodeReceipt(ns, id, next)
	if err != nil {
		return reconciliationScope{}, err
	}
	nextData, err := marshalState(nextRecord)
	if err != nil {
		return reconciliationScope{}, ErrStateBlocked
	}
	if !sameStateFile(file, next) || !bytes.Equal(expected, nextData) {
		return reconciliationScope{}, ErrOperationBusy
	}
	result.file, result.registry, result.hookFence, result.ns = file, registry, hookFence, ns
	return result, nil
}

// observeReconciliation uses Discover's hooks-disabled, read-only provider. A
// registered path without stored creation evidence is never adopted, even when
// its current branch and HEAD match. Retired evidence stays retired.
// not_registered describes Git inventory, not physical path absence.
func observeReconciliation(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
	var result reconciliationObservation
	if ctx.Err() != nil || repo.ID != scope.ns.RepoID || repo.CommonDir != scope.ns.CommonDir || namespaceScope(scope.ns) != nil {
		return result, ErrStateBlocked
	}
	snapshot, err := Discover(ctx, repo.SourceDir)
	if err != nil || ctx.Err() != nil || snapshot.Repository != repo || namespaceScope(scope.ns) != nil || !reconciliationHash(snapshot.Revision) {
		return result, ErrStateBlocked
	}
	result = reconciliationObservation{Registry: "unregistered", Target: "not_registered", InventoryDigest: snapshot.Revision, HookFence: scope.hookFence}
	if scope.registry.ID == "" {
		result.Registry = "absent"
	}
	var entry CheckoutRegistration
	for _, candidate := range scope.registry.Entries {
		if candidate.OperationID == scope.record.OperationID {
			entry = candidate
			result.Registry = "recorded"
			if candidate.Retired {
				result.Registry = "retired"
			}
			break
		}
	}
	for _, checkout := range snapshot.Checkouts {
		if checkout.Path != scope.record.Plan.Path {
			continue
		}
		switch {
		case !checkout.Available || checkout.Prunable || checkout.Bare:
			result.Target = "unavailable"
		case entry.OperationID == "":
			result.Target = "unproven"
		case checkout.CheckoutRef != entry.CheckoutRef:
			result.Target = "replacement"
		case checkout.Branch != scope.record.Plan.Branch || checkout.Head != scope.record.Plan.BaseCommit:
			result.Target = "changed"
		default:
			result.Target = "matching"
		}
		break
	}
	if !validReconciliationObservation(result) {
		return reconciliationObservation{}, ErrStateBlocked
	}
	return result, nil
}

func previewReconciliation(ctx context.Context, e Engine, source, operationID, attemptID string) (reconciliationPreview, error) {
	return previewReconciliationObserved(ctx, e, source, operationID, attemptID, observeReconciliation)
}

// previewReconciliationObserved provides a bounded coherent read, not an atomic
// global Git snapshot. One deadline covers every retry. Apply must recheck the
// scope after Git immediately before the existing secure CAS; out-of-protocol
// concurrent writers are not made part of a global transaction by these fences.
func previewReconciliationObserved(ctx context.Context, e Engine, source, id, attempt string, observe reconciliationObserver) (reconciliationPreview, error) {
	var result reconciliationPreview
	if !uuidPattern.MatchString(id) || !uuidPattern.MatchString(attempt) || id == attempt {
		return result, ErrOperationConflict
	}
	if observe == nil {
		return result, ErrStateBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	e, err := e.normalizedRoots()
	if err != nil {
		return result, ErrStateBlocked
	}
	for retry := 0; retry < 3; retry++ {
		if ctx.Err() != nil {
			return result, ErrStateBlocked
		}
		ns, err := ObserveNamespace(ctx, e, source)
		if err == ErrNamespaceAbsent {
			return result, ErrOperationNotFound
		}
		if err != nil {
			return result, err
		}
		_, snapshot, _, err := ownerScope(ctx, e, source)
		if err != nil {
			return result, err
		}
		scope, err := readReconciliationScope(ns, snapshot.Repository, id)
		if err == ErrOperationBusy {
			continue
		}
		if err != nil {
			return result, err
		}
		if scope.record.Intent.DataRoot != e.DataRoot || scope.record.Intent.StateRoot != e.StateRoot {
			return result, ErrOperationConflict
		}
		observed, err := observe(ctx, snapshot.Repository, scope)
		if err != nil {
			return result, err
		}
		current, err := readReconciliationScope(ns, snapshot.Repository, id)
		if err == ErrOperationBusy {
			continue
		}
		if err != nil {
			return result, err
		}
		final, err := ObserveNamespace(ctx, e, source)
		if err != nil {
			return result, err
		}
		if ctx.Err() != nil {
			return result, ErrStateBlocked
		}
		if final != ns || current.digest != scope.digest || !sameStateFile(current.file, scope.file) {
			continue
		}
		result.Review = reconciliationReview{Version: 1, NamespaceID: ns.ID, RepoID: ns.RepoID,
			OperationID: id, AttemptID: attempt, OriginalIntentDigest: scope.record.IntentDigest,
			ExpectedRevision: scope.record.Revision, ReceiptIdentityDigest: digest("reconcile-receipt", scope.file.Identity),
			ReceiptDigest: digest(string(scope.file.Data)), ScopeDigest: scope.digest, Observation: observed}
		result.IntentDigest, err = reconciliationIntent(result.Review)
		if err != nil {
			return reconciliationPreview{}, err
		}
		return result, nil
	}
	return result, ErrOperationBusy
}
