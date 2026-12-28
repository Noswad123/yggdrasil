package worktreebackend

import "context"

// PrivateFileStatus is configured relative-path metadata, never a private value
// or link destination. State describes the mapping root, not its contents.
type PrivateFileStatus struct {
	Path  string
	State string
}

type PrivateFilesDetails struct {
	// observed, unconfigured, busy, blocked, limit or unavailable.
	State string
	Files []PrivateFileStatus
}

type CheckoutDetails struct {
	Selection    Selection
	PrivateFiles PrivateFilesDetails
}

// DetailsReader is optional; existing read-only Backend implementations remain
// valid. It observes the exact captured source/target without switching to it.
type DetailsReader interface {
	ReadDetails(context.Context, Selection) (CheckoutDetails, error)
}
