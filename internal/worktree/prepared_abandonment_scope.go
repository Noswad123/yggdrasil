package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"reflect"
	"sort"
)

type preparedAbandonmentScope struct {
	record Receipt
	file   StateFile
	digest string
}

// The caller holds owner.mu. All retained kinds and their parent relationships
// are validated by readRegistryScope; no create-only or entry-specific filter is
// appropriate here. Hook presence is retained evidence, never worker liveness.
func readPreparedAbandonmentScope(o *Owner, id string) (preparedAbandonmentScope, error) {
	var result preparedAbandonmentScope
	if o == nil {
		return result, ErrStateBlocked
	}
	if !uuidPattern.MatchString(id) {
		return result, ErrOperationConflict
	}
	e := Engine{StateRoot: filepath.Dir(o.ns.Root)}
	ns, manifest, pin, err := loadNamespace(e, o.repo)
	if err != nil {
		return result, err
	}
	if ns != o.ns || !sameStateFile(manifest, o.manifest) || !sameStateFile(pin, o.pin) {
		return result, ErrStaleReceipt
	}
	first, err := readNamespaceReceipt(ns, id)
	if err != nil {
		return result, err
	}
	reg, registryFile, records, stamp, err := readRegistryScope(ns)
	if err != nil {
		return result, err
	}
	active := 0
	found := false
	// Reproduce the scan's raw stamp from the exact physical reads used below.
	// Equal decoded values alone cannot bless replaced or differently encoded files.
	h := sha256.New()
	h.Write([]byte(registryFile.Identity))
	h.Write(registryFile.Data)
	sort.Slice(records, func(i, j int) bool { return records[i].OperationID < records[j].OperationID })
	for _, record := range records {
		if record.Status != "complete" && !leftoverRecovered(record) {
			active++
		}
		file, err := readNamespaceReceipt(ns, record.OperationID)
		if err != nil {
			if err == ErrOperationNotFound {
				err = ErrStaleReceipt
			}
			return preparedAbandonmentScope{}, err
		}
		decoded, err := decodeReceipt(ns, record.OperationID, file)
		if err != nil {
			return preparedAbandonmentScope{}, err
		}
		if !reflect.DeepEqual(decoded, record) {
			return preparedAbandonmentScope{}, ErrStaleReceipt
		}
		h.Write([]byte(record.OperationID + "\x00" + file.Identity + "\x00"))
		h.Write(file.Data)
		if record.OperationID == id {
			result.record, result.file, found = record, file, true
		}
	}
	if !found || hex.EncodeToString(h.Sum(nil)) != stamp || !sameStateFile(first, result.file) {
		return preparedAbandonmentScope{}, ErrStaleReceipt
	}
	// Existing reservations allow equality and do not consult custom admission
	// limits or charge another slot. Absolute metadata safety bounds still apply.
	fits, err := existingPreferencesReservationFits(ns, len(records), active, int64(len(manifest.Data)+len(pin.Data)+37))
	if err != nil {
		return preparedAbandonmentScope{}, err
	}
	if !fits {
		return preparedAbandonmentScope{}, ErrCapacityExceeded
	}
	hook, err := readPrivateFile(filepath.Join(o.repo.CommonDir, managedHookLockName), 64)
	hookFence := "present"
	if err == ErrOperationNotFound {
		hookFence = "absent"
	} else if err != nil {
		return preparedAbandonmentScope{}, err
	}
	namespaceData, err := marshalState(ns)
	if err != nil {
		return preparedAbandonmentScope{}, err
	}
	registryFence := "present"
	if reg.ID == "" {
		registryFence = "absent"
	}
	result.digest = digest("ygg.worktree.prepared-abandonment.scope.v1", string(namespaceData),
		manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data),
		registryFence, registryFile.Identity, string(registryFile.Data), stamp,
		hookFence, hook.Identity, string(hook.Data))
	nextNS, nextManifest, nextPin, err := loadNamespace(e, o.repo)
	if err != nil {
		return preparedAbandonmentScope{}, err
	}
	if nextNS != ns || !sameStateFile(manifest, nextManifest) || !sameStateFile(pin, nextPin) {
		return preparedAbandonmentScope{}, ErrStaleReceipt
	}
	next, err := readNamespaceReceipt(ns, id)
	if err != nil {
		if err == ErrOperationNotFound {
			err = ErrStaleReceipt
		}
		return preparedAbandonmentScope{}, err
	}
	if !sameStateFile(result.file, next) {
		return preparedAbandonmentScope{}, ErrStaleReceipt
	}
	return result, nil
}
