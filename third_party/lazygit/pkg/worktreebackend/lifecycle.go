package worktreebackend

import "context"

const MaxSessionOutcomes = 32

// Source binds a dialog to the captured checkout/repository, never process cwd.
type Source struct {
	SourceDir string
	RepoID    string
	CommonDir string
	Reference string
}

type BranchMode string

const (
	BranchNew      BranchMode = "new"
	BranchExisting BranchMode = "existing"
)

type CreateOptions struct {
	Mode   BranchMode
	Branch string
	Base   string
	Path   string
}

type RemoveOptions struct {
	Quiescent bool
	Force     bool
	ForceLoss bool
}

type Operation struct {
	Source      Source
	OperationID string
}

// Review exposes only a detached display summary. The root implementation owns
// the complete frozen native plan and rejects foreign/consumed capabilities.
type Review interface {
	Summary() ReviewSummary
}

type ReviewSummary struct {
	Operation Operation
	// SessionKey identifies non-durable attachment/import reviews, not operation.inspect.
	SessionKey  string
	Action      string
	Path        string
	BranchMode  BranchMode
	Branch      string
	BaseCommit  string
	CheckoutID  string
	CheckoutRef string
	Force       bool
	Quiescent   bool
	Warnings    []string
	Attachment  *AttachReviewSummary
	Track       *TrackReviewSummary
	Initialize  *PrivateInitializeReviewSummary
	Settings    *SettingsReviewSummary
}

type Preparation struct {
	Review  Review
	Outcome *Outcome
}

type Phases struct {
	Git          string
	Attachment   string
	Setup        string
	Presentation string
}

type NativeError struct {
	Code    string
	Message string
}

type ReceiptSummary struct {
	OperationID  string
	Action       string
	Revision     uint64
	Status       string
	PendingPhase string
	Phases       Phases
	ErrorCode    string
	Path         string
	Branch       string
	BaseCommit   string
	CheckoutID   string
	CheckoutRef  string
}

// Native distinguishes validated native evidence from a client-side diagnostic.
// Unconfirmed is never a claim of no effects. ExitCode is computed by the host.
type Outcome struct {
	Operation         Operation
	SessionLocal      bool
	SessionKey        string
	TargetPath        string
	Action            string
	Disposition       string
	Historical        bool
	Native            bool
	Unconfirmed       bool
	Diagnostic        string
	ExitCode          int
	Phases            *Phases
	Receipt           *ReceiptSummary
	Error             *NativeError
	Warnings          []string
	AttachmentEffects *AttachEffects
	TrackEffects      *TrackEffects
	InitializeEffects *PrivateInitializeEffects
	SettingsEffects   *SettingsEffects
}

// Lifecycle is optional. Read-only Backend implementations remain valid, and
// missing lifecycle capability never falls back to the carried raw Git mutators.
type Lifecycle interface {
	PrepareCreate(context.Context, Source, CreateOptions) (Preparation, error)
	PrepareRemove(context.Context, Selection, RemoveOptions) (Preparation, error)
	Apply(context.Context, Review) (Outcome, error)
}

// OutcomeReporter retains all admitted outcomes, including earlier uncertainty.
// It is read after terminal restoration; inspection/preview does not append here.
type OutcomeReporter interface {
	Outcomes() []Outcome
}

func CloneOutcome(value Outcome) Outcome {
	value.Warnings = append([]string(nil), value.Warnings...)
	if value.Phases != nil {
		phases := *value.Phases
		value.Phases = &phases
	}
	if value.Receipt != nil {
		receipt := *value.Receipt
		value.Receipt = &receipt
	}
	if value.Error != nil {
		err := *value.Error
		value.Error = &err
	}
	if value.AttachmentEffects != nil {
		effects := *value.AttachmentEffects
		value.AttachmentEffects = &effects
	}
	if value.TrackEffects != nil {
		effects := *value.TrackEffects
		value.TrackEffects = &effects
	}
	if value.InitializeEffects != nil {
		effects := *value.InitializeEffects
		value.InitializeEffects = &effects
	}
	if value.SettingsEffects != nil {
		effects := *value.SettingsEffects
		value.SettingsEffects = &effects
	}
	return value
}
