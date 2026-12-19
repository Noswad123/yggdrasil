package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"reflect"
	"sort"
)

type hostedOpenTarget struct {
	parent            Receipt
	parentFile        StateFile
	entry             CheckoutRegistration
	recordScopeDigest string
	registry          RegistryState
	records           []Receipt
	ns                Namespace
	manifest, pin     StateFile
}

// Metadata-only coherent observation, usable without acquiring an owner lease.
// Retirement is retained history; fresh admission separately refuses it.
func readHostedOpenTarget(ns Namespace, repo Repository, parentID string) (hostedOpenTarget, error) {
	var result hostedOpenTarget
	first, err := readJoinedOperationScope(ns, repo, parentID)
	if err != nil {
		return result, err
	}
	loaded, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(ns.Root)}, repo)
	if err != nil {
		return result, err
	}
	if loaded != ns {
		return result, ErrStaleReceipt
	}
	reg, registryFile, records, stamp, err := readRegistryScope(ns)
	if err != nil {
		return result, err
	}
	hook, err := readPrivateFile(filepath.Join(repo.CommonDir, managedHookLockName), 64)
	hookFence := "present"
	if err == ErrOperationNotFound {
		hookFence = "absent"
	} else if err != nil {
		return result, err
	}
	namespaceData, err := marshalState(ns)
	if err != nil {
		return result, err
	}
	registryFence := "present"
	if reg.ID == "" {
		registryFence = "absent"
	}
	// Reproduce the scan stamp from exact receipt instances, including new kinds.
	h := sha256.New()
	h.Write([]byte(registryFile.Identity))
	h.Write(registryFile.Data)
	sort.Slice(records, func(i, j int) bool { return records[i].OperationID < records[j].OperationID })
	for _, record := range records {
		file, err := readNamespaceReceipt(ns, record.OperationID)
		if err != nil {
			if err == ErrOperationNotFound {
				err = ErrStaleReceipt
			}
			return hostedOpenTarget{}, err
		}
		decoded, err := decodeReceipt(ns, record.OperationID, file)
		if err != nil {
			return hostedOpenTarget{}, err
		}
		if !reflect.DeepEqual(decoded, record) {
			return hostedOpenTarget{}, ErrStaleReceipt
		}
		h.Write([]byte(record.OperationID + "\x00" + file.Identity + "\x00"))
		h.Write(file.Data)
		if record.OperationID == parentID {
			result.parent, result.parentFile = record, file
		}
	}
	full := digest("ygg.worktree.reconcile.scope.v1", string(namespaceData), manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data), registryFence, registryFile.Identity, stamp, hookFence, hook.Identity, string(hook.Data))
	if hex.EncodeToString(h.Sum(nil)) != stamp || full != first.digest || !sameStateFile(first.file, result.parentFile) || !reflect.DeepEqual(first.record, result.parent) {
		return hostedOpenTarget{}, ErrStaleReceipt
	}
	found := false
	for _, entry := range reg.Entries {
		if entry.ID == result.parent.CheckoutID && checkoutOriginOperationID(entry) == parentID {
			result.entry, found = entry, true
			break
		}
	}
	if !found {
		return hostedOpenTarget{}, ErrOperationConflict
	}
	last, err := readJoinedOperationScope(ns, repo, parentID)
	if err != nil {
		return hostedOpenTarget{}, err
	}
	if last.digest != full || !sameStateFile(last.file, result.parentFile) {
		return hostedOpenTarget{}, ErrStaleReceipt
	}
	result.recordScopeDigest, result.registry, result.records = full, reg, records
	result.ns, result.manifest, result.pin = ns, manifest, pin
	return result, nil
}
