package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"reflect"
	"sort"
)

type attachmentRetryScope struct {
	parent         Receipt
	parentFile     StateFile
	entry          CheckoutRegistration
	registryFile   StateFile
	records        []Receipt
	attempt        *Receipt
	attemptFile    StateFile
	fullDigest     string
	externalDigest string
	restDigest     string // Excludes own receipt AND registry, for planned retirement.
}

// The caller already holds a healthy owner.mu. No ownership or store session is
// acquired here. Own-attempt publications are excluded only from externalDigest.
func readAttachmentRetryScope(o *Owner, parentID, attemptID string) (attachmentRetryScope, error) {
	var result attachmentRetryScope
	if o == nil || !uuidPattern.MatchString(parentID) || !uuidPattern.MatchString(attemptID) || parentID == attemptID {
		return result, ErrOperationConflict
	}
	first, err := readJoinedOperationScope(o.ns, o.repo, parentID)
	if err != nil {
		return result, err
	}
	ns, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(o.ns.Root)}, o.repo)
	if err != nil {
		return result, err
	}
	if ns != o.ns {
		return result, ErrStaleReceipt
	}
	reg, registryFile, records, stamp, err := readRegistryScope(o.ns)
	if err != nil {
		return result, err
	}
	hook, err := readPrivateFile(filepath.Join(o.repo.CommonDir, managedHookLockName), 64)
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
	parts := []string{"ygg.worktree.attachment-retry.external.v1", string(namespaceData), manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data), registryFence, registryFile.Identity, string(registryFile.Data), hookFence, hook.Identity, string(hook.Data)}
	rest := []string{"ygg.worktree.operation-rest.v1", string(namespaceData), manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data), hookFence, hook.Identity, string(hook.Data)}
	// Reproduce the registry scan stamp from these exact physical receipt reads,
	// so neither a newer parent nor a mixed scan can be blessed by the final fence.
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
			return attachmentRetryScope{}, err
		}
		decoded, err := decodeReceipt(ns, record.OperationID, file)
		if err != nil {
			return attachmentRetryScope{}, err
		}
		if !reflect.DeepEqual(decoded, record) {
			return attachmentRetryScope{}, ErrStaleReceipt
		}
		h.Write([]byte(record.OperationID + "\x00" + file.Identity + "\x00"))
		h.Write(file.Data)
		if record.OperationID == parentID {
			result.parent, result.parentFile = record, file
		}
		if record.OperationID == attemptID {
			copy := record
			result.attempt, result.attemptFile = &copy, file
		} else {
			parts = append(parts, record.OperationID, file.Identity, string(file.Data))
			rest = append(rest, record.OperationID, file.Identity, string(file.Data))
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != stamp || !sameStateFile(first.file, result.parentFile) || !reflect.DeepEqual(first.record, result.parent) {
		return attachmentRetryScope{}, ErrStaleReceipt
	}
	full := digest("ygg.worktree.reconcile.scope.v1", string(namespaceData), manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data), registryFence, registryFile.Identity, stamp, hookFence, hook.Identity, string(hook.Data))
	if full != first.digest {
		return attachmentRetryScope{}, ErrStaleReceipt
	}
	found := false
	for _, entry := range reg.Entries {
		if entry.ID == result.parent.CheckoutID && checkoutOriginOperationID(entry) == parentID {
			result.entry, found = entry, true
			break
		}
	}
	if !found {
		return attachmentRetryScope{}, ErrOperationConflict
	}
	last, err := readJoinedOperationScope(o.ns, o.repo, parentID)
	if err != nil {
		return attachmentRetryScope{}, err
	}
	if last.digest != first.digest || !sameStateFile(last.file, result.parentFile) {
		return attachmentRetryScope{}, ErrStaleReceipt
	}
	result.registryFile, result.records = registryFile, records
	result.fullDigest, result.externalDigest = full, digest(parts...)
	result.restDigest = digest(rest...)
	return result, nil
}
