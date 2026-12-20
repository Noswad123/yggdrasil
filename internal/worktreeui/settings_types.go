package worktreeui

import "yggdrasil/internal/worktree"

const (
	ScreenSettingsForm        Screen = "settings_form"
	SettingsReview            Screen = "settings_review"
	ActionSettings            Action = "settings"
	ActionLabel               Action = "label"
	MovePreferenceUp          Action = "move_preference_up"
	MovePreferenceDown        Action = "move_preference_down"
	DiscardSelectedPreference Action = "discard_selected_preference"
	ReviewPlacement           Action = "review_placement"
	ReviewPresentation        Action = "review_presentation"
	SavePreferences           Action = "save_preferences"
	PreferencesRootField      Field  = "preferences_root"
	LabelField                Field  = "preference_label"

	LoadUIPreferences     EffectKind = "load_ui_preferences"
	LoadSettings          EffectKind = "load_settings"
	ReviewPreferences     EffectKind = "review_preferences"
	SavePreferencesEffect EffectKind = "save_preferences"
)

type PreferencesDocumentKind string

const (
	PlacementPreferences    PreferencesDocumentKind = "placement"
	PresentationPreferences PreferencesDocumentKind = "presentation"
)

// SettingsDraft captures one committed source and the unfiltered native page.
// The two documents are independent drafts, never a combined transaction.
// Observations are immutable process-local capabilities, not JSON authority.
type SettingsDraft struct {
	SourceDir         string
	SourceGeneration  uint64
	NativePage        worktree.Page
	Search            string
	SelectedRef       string
	EntryAction       Action
	Root              string
	Label             string
	UIPreferences     UIPreferences
	TouchedRefs       []string
	PlacementReady    bool
	PresentationReady bool
	PlacementError    string
	PresentationError string
	Placement         *worktree.PlacementObservation   `json:"-"`
	Presentation      *worktree.PreferencesObservation `json:"-"`
}

// FrozenPrefsReview binds exactly one opaque review to its original metadata,
// choices, source, draft revision, target ref, and exact proposed document bytes.
type FrozenPrefsReview struct {
	SourceDir        string
	SourceGeneration uint64
	DraftRevision    uint64
	SelectedRef      string
	DocumentKind     PreferencesDocumentKind
	Expected         worktree.PreferencesExpected
	ProposedBytes    []byte
	TouchedRefs      []string
	RootChoice       string
	WorktreeRoot     string
	Review           worktree.PreferencesReview `json:"-"`
}

type SettingsEffect struct {
	Draft        SettingsDraft
	DocumentKind PreferencesDocumentKind
	Frozen       *FrozenPrefsReview
}

type SettingsResult struct {
	Placement         *worktree.PlacementObservation   `json:"-"`
	Presentation      *worktree.PreferencesObservation `json:"-"`
	PlacementError    string
	PresentationError string
	UIPreferences     UIPreferences
	Frozen            *FrozenPrefsReview
	SaveResult        worktree.PreferencesSaveResult
}

// PreferencesOutcome is retained even when the source changes, the terminal
// fails, or cancellation races with an admitted Save. Err is not JSON authority.
type PreferencesOutcome struct {
	SourceDir    string
	DocumentKind PreferencesDocumentKind
	CallID       uint64
	Result       worktree.PreferencesSaveResult
	Err          error `json:"-"`
}
