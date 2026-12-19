package worktree

import (
	"path/filepath"
	"reflect"
	"sort"
)

// Removal also admits a settled create proposal without an ACK or registry
// entry. It must not weaken the attachment retry scope for ordinary retries.
func readRemovalScope(o *Owner, parentID, attemptID string) (attachmentRetryScope, error) {
	var result attachmentRetryScope
	if o == nil || !uuidPattern.MatchString(parentID) || !uuidPattern.MatchString(attemptID) || parentID == attemptID {
		return result, ErrOperationConflict
	}
	first, err := readReconciliationScope(o.ns, o.repo, parentID)
	if err != nil {
		return result, err
	}
	if first.record.SettledCreate == nil || first.record.Phases.Git.State != "unknown" {
		return readAttachmentRetryScope(o, parentID, attemptID)
	}
	ns, manifest, pin, err := loadNamespace(Engine{StateRoot: filepath.Dir(o.ns.Root)}, o.repo)
	if err != nil || ns != o.ns {
		return result, ErrStaleReceipt
	}
	reg, registryFile, records, stamp, err := readRegistryScope(ns)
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
	sort.Slice(records, func(i, j int) bool { return records[i].OperationID < records[j].OperationID })
	for _, record := range records {
		file, err := readNamespaceReceipt(ns, record.OperationID)
		if err != nil {
			return attachmentRetryScope{}, err
		}
		decoded, err := decodeReceipt(ns, record.OperationID, file)
		if err != nil || !reflect.DeepEqual(decoded, record) {
			return attachmentRetryScope{}, ErrStaleReceipt
		}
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
	full := digest("ygg.worktree.reconcile.scope.v1", string(namespaceData), manifest.Identity, string(manifest.Data), pin.Identity, string(pin.Data), registryFence, registryFile.Identity, stamp, hookFence, hook.Identity, string(hook.Data))
	last, err := readReconciliationScope(ns, o.repo, parentID)
	_, lastFile, _, lastStamp, scanErr := readRegistryScope(ns)
	if err != nil || scanErr != nil || lastStamp != stamp || !sameStateFile(lastFile, registryFile) || last.digest != first.digest || full != first.digest || !sameStateFile(first.file, result.parentFile) || !sameStateFile(last.file, result.parentFile) || !reflect.DeepEqual(result.parent, first.record) {
		return attachmentRetryScope{}, ErrStaleReceipt
	}
	for _, entry := range reg.Entries {
		if entry.ID == result.parent.ProposedCheckoutID && entry.OperationID == parentID {
			result.entry = entry
		}
	}
	result.registryFile, result.records = registryFile, records
	result.fullDigest, result.externalDigest, result.restDigest = full, digest(parts...), digest(rest...)
	return result, nil
}
