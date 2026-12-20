package worktree

import "errors"

// State errors are safe classifications, never raw filesystem or private payloads.
var (
	ErrStateBlocked          = errors.New("lifecycle state is blocked")
	ErrOperationBusy         = errors.New("lifecycle operation is busy")
	ErrNamespaceAbsent       = errors.New("lifecycle namespace is uninitialized")
	ErrOperationNotFound     = errors.New("lifecycle operation record not found")
	ErrOperationConflict     = errors.New("lifecycle operation identity conflicts")
	ErrCapacityExceeded      = errors.New("lifecycle admission capacity exceeded")
	ErrStaleReceipt          = errors.New("lifecycle receipt or worker ticket is stale")
	ErrPlanChanged           = errors.New("reviewed lifecycle plan changed")
	ErrAttachmentUnavailable = errors.New("guarded attachment is not available for this store")
)

const (
	MaxReceiptBytes          = 64 << 10
	MaxReceiptRecords        = 1000
	MaxActiveRecords         = 128
	MaxActiveMetadata        = 8 << 20
	MaxLifecycleMetadata     = 64 << 20
	MaxRegistryBytes         = 4 << 20
	MaxRegistryEntries       = 4096
	RegistryEntryReservation = 64 << 10
	MaxUIPreferencesBytes    = 32 << 10
)

// Publication describes visibility independently of synchronization. An uncertain
// published write poisons its owner; it must not silently release the writer fence.
type Publication uint8

const (
	NotPublished Publication = iota
	PublishedUnconfirmed
	PublishedSynced
)

type StateFile struct {
	Data     []byte
	Identity string
}

type StateFileInfo struct {
	Name string
	Size int64
}
