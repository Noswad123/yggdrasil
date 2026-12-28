package worktreebackend

import "context"

// PrivateStoreInitializer is explicit, optional repository-wide setup. It is
// never called by startup, details, Track or Attach as an automatic fallback.
type PrivateStoreInitializer interface {
	PrepareInitialize(context.Context, Selection) (Preparation, error)
}

type PrivateInitializeReviewSummary struct {
	CheckoutDir   string
	DataRoot      string
	StoreRoot     string
	CommonDir     string
	Parents       []string
	InitLifecycle bool
	StateRoot     string
}

type PrivateInitializeEffects struct {
	MetadataInitialized       bool
	MetadataUnconfirmed       bool
	InitializeAttempted       bool
	DataRoot                  string
	StoreRoot                 string
	ParentsCreated            int
	Parents                   string
	Staging                   string
	Publication               string
	Durability                string
	StoreReleaseHealthy       bool
	CleanupHealthy            bool
	CoordinatorReleaseHealthy bool
}
