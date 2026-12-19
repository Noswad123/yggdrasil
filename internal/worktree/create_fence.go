package worktree

// createFence binds the exact durable admission evidence, not merely logical
// revisions. It is private to one coordinator, never a serialized permission.
type createFence struct {
	ticket   WorkerTicket
	registry StateFile
	stamp    string
}

func blockCreationOwner(owner *Owner) {
	owner.mu.Lock()
	owner.poisoned = true
	owner.mu.Unlock()
}

func blockedCreationReply(req Request, owner *Owner, known Receipt) Response {
	blockCreationOwner(owner)
	return createReceiptReply(req, known, false, "state_blocked")
}

// Called under the owner mutex/common fence. Missing, replaced or changed
// evidence must not become a healthy unlock and a fresh native admission.
func (f createFence) checkLocked(owner *Owner) (string, error) {
	record, file, err := NewLedger(owner).load(f.ticket.OperationID)
	if err != nil || file.Identity != f.ticket.ReceiptIdentity || digest(string(file.Data)) != f.ticket.ReceiptDigest || record.NamespaceID != f.ticket.NamespaceID || record.WorkerEpoch != f.ticket.OriginEpoch || record.Revision != f.ticket.Revision || record.PendingPhase != f.ticket.Phase || record.Status != "applying" {
		owner.poisoned = true
		return "", ErrStateBlocked
	}
	_, registry, _, stamp, err := readRegistryScope(owner.ns)
	if err != nil || !sameStateFile(f.registry, registry) || (f.stamp != "" && stamp != f.stamp) {
		owner.poisoned = true
		return "", ErrStateBlocked
	}
	return stamp, nil
}

func captureCreateFence(owner *Owner, ticket WorkerTicket, registry StateFile) (createFence, error) {
	fence := createFence{ticket: ticket, registry: registry}
	err := owner.withOwner(func() error {
		stamp, err := fence.checkLocked(owner)
		if err == nil {
			fence.stamp = stamp
		}
		return err
	})
	return fence, err
}

func (f createFence) admit(owner *Owner, start func() error) error {
	return owner.withOwner(func() error {
		if _, err := f.checkLocked(owner); err != nil {
			return err
		}
		return start()
	})
}
