package worktreeui

import "yggdrasil/internal/worktree"

// Input is semantic, not terminal-specific. Text and Paste never activate a control.
// Row is an index into Model.VisibleRows(), not the unfiltered inventory.
// For KeyUp/KeyDown, Row instead carries a navigation count (zero means one).
// ClearField maps Ctrl+U in Insert mode to clearing the focused editable field.
// ClickAction means deliberate activation by mouse OR a keyboard equivalent,
// including Normal-mode y for Apply; it does not mean Enter or pasted text.
type Input struct {
	Kind          InputKind
	Text          string
	Action        Action
	Field         Field
	Row           int
	Width, Height int
}

type InputKind string

const (
	EnterInsert  InputKind = "enter_insert"
	ExitInsert   InputKind = "exit_insert"
	KeyFirst     InputKind = "first"
	KeyLast      InputKind = "last"
	KeyUp        InputKind = "up"
	KeyDown      InputKind = "down"
	KeyLeft      InputKind = "left"
	KeyRight     InputKind = "right"
	KeyPageUp    InputKind = "page_up"
	KeyPageDown  InputKind = "page_down"
	KeyTab       InputKind = "tab"
	KeyBackTab   InputKind = "backtab"
	KeyEnter     InputKind = "enter"
	KeyEscape    InputKind = "escape"
	KeyBackspace InputKind = "backspace"
	ClearField   InputKind = "clear_field"
	Text         InputKind = "text"
	Paste        InputKind = "paste"
	ClickAction  InputKind = "click_action"
	ClickRow     InputKind = "click_row"
	ClickField   InputKind = "click_field"
	Resize       InputKind = "resize"
	Close        InputKind = "close"
	Interrupt    InputKind = "interrupt"
)

type Action string

const (
	Refresh              Action = "refresh"
	NextPage             Action = "next_page"
	PreviousPage         Action = "previous_page"
	UseSource            Action = "use_source"
	Open                 Action = "open"
	Create               Action = "create"
	Remove               Action = "remove"
	Preview              Action = "preview"
	ForceReview          Action = "force_review"
	Apply                Action = "apply"
	Back                 Action = "back"
	Inspect              Action = "inspect"
	Recovery             Action = "recovery"
	ToggleRecoveryChoice Action = "toggle_recovery_choice"
	ToggleMode           Action = "toggle_mode"
	ToggleQuiescence     Action = "toggle_quiescence"
	ToggleForceLoss      Action = "toggle_force_loss"
	Quit                 Action = "quit"
	ToggleDetails        Action = "toggle_details"
)

type InputMode string

const (
	NormalMode InputMode = "normal"
	InsertMode InputMode = "insert"
)

type Field string

const (
	SourceField      Field = "source"
	SearchField      Field = "search"
	BranchField      Field = "branch"
	BaseField        Field = "base"
	PathField        Field = "path"
	RootField        Field = "root"
	OperationIDField Field = "operation_id"
)

type Screen string

const (
	Inventory    Screen = "inventory"
	CreateForm   Screen = "create_form"
	RemoveForm   Screen = "remove_form"
	RecoveryForm Screen = "recovery_form"
	Review       Screen = "review"
	Result       Screen = "result"
)

// Control is the ordered focus contract shared by keyboard and mouse drivers.
type Control struct {
	Field  Field
	Action Action
}

type Form struct {
	BranchMode string
	Branch     string
	Base       string
	Path       string
	Root       string
	Target     *worktree.Checkout
	Quiescence bool
	ForceLoss  bool
	Force      bool
}

type EffectKind string

const (
	LoadCapabilities        EffectKind = "capabilities"
	LoadPage                EffectKind = "list"
	ReadOpen                EffectKind = "open"
	ReadInspect             EffectKind = "operation.inspect"
	PreviewCreate           EffectKind = "preview_create"
	PreviewRemove           EffectKind = "preview_remove"
	PreviewAttachmentRetry  EffectKind = "preview_attachment_retry"
	PreviewObserveReconcile EffectKind = "preview_observe_reconcile"
	ApplyPlan               EffectKind = "apply_plan"
	CancelWork              EffectKind = "cancel"
)

// Effect contains choices, never guessed guards. PrepareEffect is the only request builder.
type Effect struct {
	Kind             EffectKind
	CallID           uint64
	SourceGeneration uint64
	FormRevision     uint64
	SourceDir        string
	Limit            int
	Cursor           string
	Create           worktree.CreateParams
	Remove           worktree.RemoveParams
	Open             worktree.OpenParams
	// Open expectations bind the result to the selected row, not API guards.
	ExpectedCheckoutRef string
	ExpectedCheckoutID  *string
	OperationID         string
	AttemptID           string
	// RequestID is filled by preparation for recovery preview correlation.
	RequestID string
	Retry     worktree.RetryParams
	Reconcile worktree.ReconcileParams
	Plan      *worktree.Plan
	Settings  *SettingsEffect
}

type Completion struct {
	// Preview effects include the actual request OperationID, including when the
	// identity was allocated during preparation rather than present in Pending.
	Effect   Effect
	Response worktree.Response
	Settings *SettingsResult
	Err      error `json:"-"`
}

type FrozenReview struct {
	Plan             worktree.Plan
	ReturnScreen     Screen
	SourceGeneration uint64
	FormRevision     uint64
}

const (
	DefaultPageSize  = 128
	MaxCursorHistory = 64
	MaxSearchBytes   = 256
	MaxTextBytes     = 4096
)
