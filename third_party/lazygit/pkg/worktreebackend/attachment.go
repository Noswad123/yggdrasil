package worktreebackend

import "context"

// AttachmentPreparer is optional and separate from durable create/remove. Apply
// uses the same Lifecycle and Session owner; it never falls back to raw store/Git.
type AttachmentPreparer interface {
	PrepareAttach(context.Context, Selection) (Preparation, error)
}

type AttachPath struct {
	Path  string // configured checkout-relative name, never private contents
	Kind  string // file or directory
	State string // linked (leave) or missing (create)
}

type AttachReviewSummary struct {
	Paths          []AttachPath
	Parents        []string // checkout-relative parent directories to create
	ExcludeChanged bool
	ExcludeScope   string // common or checkout Git metadata
	ExcludeParent  bool
	InitLifecycle  bool
	StateRoot      string // reviewed lifecycle metadata root, not private data
}

type AttachEffects struct {
	MetadataInitialized       bool
	MetadataUnconfirmed       bool
	AttachmentAttempted       bool
	Changed                   bool
	LinksCreated              int
	StoreReleaseHealthy       bool
	CoordinatorReleaseHealthy bool
}

func CloneReviewSummary(value ReviewSummary) ReviewSummary {
	value.Warnings = append([]string(nil), value.Warnings...)
	if value.Attachment != nil {
		attachment := *value.Attachment
		attachment.Paths = append([]AttachPath(nil), attachment.Paths...)
		attachment.Parents = append([]string(nil), attachment.Parents...)
		value.Attachment = &attachment
	}
	if value.Track != nil {
		track := *value.Track
		track.CentralParents = append([]string(nil), track.CentralParents...)
		value.Track = &track
	}
	if value.Initialize != nil {
		initialize := *value.Initialize
		initialize.Parents = append([]string(nil), initialize.Parents...)
		value.Initialize = &initialize
	}
	if value.Settings != nil {
		settings := *value.Settings
		value.Settings = &settings
	}
	return value
}
