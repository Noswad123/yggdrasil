package worktreebackend

import "context"

// TrackPreparer imports one literal checkout-relative regular file. It is
// optional; absent capabilities never fall back to the unreviewed CLI/store.
type TrackPreparer interface {
	PrepareTrack(context.Context, Selection, string) (Preparation, error)
}

type TrackReviewSummary struct {
	CheckoutDir     string
	RelativePath    string
	SizeBytes       int64
	BackupRef       string // relative to the private store, not a full private path
	CentralParents  []string
	ExcludeChanged  bool
	ExcludeScope    string
	ExcludeParent   bool
	PriorCheckpoint string
	InitLifecycle   bool
	StateRoot       string
}

// TrackEffects exposes effect/version metadata only. No acquired bytes or
// private configuration, object data, or command diagnostics cross this seam.
type TrackEffects struct {
	MetadataInitialized       bool
	MetadataUnconfirmed       bool
	ImportAttempted           bool
	RelativePath              string
	BackupRef                 string
	SizeBytes                 int64
	BytesAcquired             int64
	Staging                   string
	Central                   string
	Objects                   string
	Checkpoint                string
	Exclude                   string
	Backup                    string
	SourceMoved               string
	SourceLink                string
	Config                    string
	OldCheckpoint             string
	NewCheckpoint             string
	StoreReleaseHealthy       bool
	CleanupHealthy            bool
	CoordinatorReleaseHealthy bool
}
