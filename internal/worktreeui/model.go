package worktreeui

import (
	"encoding/json"

	"yggdrasil/internal/worktree"
)

// Model is presentation data only. Treat returned snapshots as immutable.
// Operation is never replaced by inspection, navigation, or an error reading inventory.
type Model struct {
	InputMode          InputMode
	ShowDetails        bool
	Screen             Screen
	SourceDir          string
	SourceInput        string
	SourceGeneration   uint64
	FormRevision       uint64
	PageSize           int
	Capabilities       *worktree.Capabilities
	Page               worktree.Page
	Cursor             string
	CursorHistory      []string
	Search             string
	Selected           int
	Form               Form
	Frozen             *FrozenReview
	Focus              int
	Busy               bool
	Pending            *Effect
	NextCallID         uint64
	Closing            bool
	Cancelled          bool
	Width, Height      int
	Message            string
	LastResponse       *worktree.Response
	Operation          *worktree.Response
	OperationSourceDir string
	Recovery           RecoveryDraft
	RecoveryBaseline   *RecoveryBaseline
	// LastStage is independently attributed last admitted recovery evidence,
	// not an outcome for the current editable Recovery draft.
	LastStage *StageOutcome
	// LatestMutation is the latest admitted Apply outcome, independent of view
	// and of the separately retained last create/remove and recovery outcomes.
	LatestMutation        *StageOutcome
	Inspection            *worktree.Response
	InspectionOperationID string
	InspectionSourceDir   string
	ResultKind            EffectKind
	ResultIsRecovery      bool
	OpenDirectory         string
	OpenJSON              string
	// RepositorySource is committed by a successful native inventory read.
	RepositorySource string
	// Run autodetects this optional service; pure NewModel leaves it disabled.
	PreferencesAvailable bool
	UIPreferences        UIPreferences
	UIPreferencesError   string
	PlacementRoot        string
	PlacementRootKnown   bool
	Settings             SettingsDraft
	FrozenPreferences    *FrozenPrefsReview
	PreferenceOutcome    *PreferencesOutcome
	LatestWasPreferences bool
}

func NewModel(options Options) Model {
	n := options.PageSize
	if n <= 0 || n > worktree.MaxPageSize {
		n = DefaultPageSize
	}
	return Model{Screen: Inventory, InputMode: NormalMode, SourceDir: options.SourceDir, SourceInput: options.SourceDir,
		SourceGeneration: 1, PageSize: n, Form: Form{BranchMode: "new"}, UIPreferences: DefaultUIPreferences()}
}

// VisibleRows filters only the currently loaded page; it performs no discovery.
func (m Model) VisibleRows() []worktree.Checkout {
	rows, err := ProjectUIRows(m.UIPreferences, m.Page, m.Search)
	if err != nil {
		// A blocked document must not block read-only native inventory.
		rows, _ = ProjectUIRows(DefaultUIPreferences(), m.Page, m.Search)
	}
	return rows
}

// DisplayLabel is presentation only; row identity and native text stay intact.
func (m Model) DisplayLabel(row worktree.Checkout) string { return m.UIPreferences.LabelFor(row) }

func (m Model) SelectedCheckout() (worktree.Checkout, bool) {
	rows := m.VisibleRows()
	if m.Selected < 0 || m.Selected >= len(rows) {
		return worktree.Checkout{}, false
	}
	return rows[m.Selected], true
}

// Controls defines tab order. Back deliberately precedes Apply on every review.
func (m Model) Controls() []Control {
	switch m.Screen {
	case ScreenSettingsForm:
		return m.settingsControls()
	case SettingsReview:
		return []Control{{Action: Back}, {Action: SavePreferences}}
	case CreateForm:
		return []Control{{Action: Back}, {Action: ToggleMode}, {Field: BranchField}, {Field: BaseField}, {Field: PathField}, {Field: RootField}, {Action: Preview}}
	case RemoveForm:
		return []Control{{Action: Back}, {Action: ToggleQuiescence}, {Action: ToggleForceLoss}, {Action: Preview}, {Action: ForceReview}}
	case RecoveryForm:
		return []Control{{Action: Back}, {Field: OperationIDField}, {Action: Inspect}, {Action: ToggleRecoveryChoice}, {Action: Preview}}
	case Review:
		return []Control{{Action: Back}, {Action: Apply}}
	case Result:
		return []Control{{Action: Back}, {Action: Inspect}, {Action: Recovery}, {Action: Quit}}
	default:
		return []Control{{Field: SourceField}, {Action: UseSource}, {Field: SearchField}, {Action: Refresh}, {Action: PreviousPage}, {Action: NextPage}, {Action: Open}, {Action: Create}, {Action: Remove}, {Action: Recovery}, {Action: ActionSettings}, {Action: Quit}}
	}
}

func (m Model) GetFocus() Control {
	c := m.Controls()
	if m.Focus < 0 || m.Focus >= len(c) {
		return Control{}
	}
	return c[m.Focus]
}

func (m Model) ControlText(field Field) string {
	switch field {
	case PreferencesRootField:
		return m.Settings.Root
	case LabelField:
		return m.Settings.Label
	case SourceField:
		return m.SourceInput
	case SearchField:
		return m.Search
	case BranchField:
		return m.Form.Branch
	case BaseField:
		return m.Form.Base
	case PathField:
		return m.Form.Path
	case RootField:
		return m.Form.Root
	case OperationIDField:
		return m.Recovery.OperationID
	}
	return ""
}

// clone uses data-only JSON values to detach nested engine evidence and receipts.
// It is pure: no identity allocation, request construction or I/O occurs here.
func clone[T any](v T) T {
	b, err := json.Marshal(v)
	if err != nil {
		panic("worktreeui: non-data model value")
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		panic("worktreeui: invalid data clone")
	}
	// Repository.GitDir is intentionally not on the wire, but snapshots still
	// retain the full native response, not just its transport projection.
	restore := func(dst, src *worktree.Response) {
		if dst != nil && src != nil && dst.Repository != nil && src.Repository != nil {
			dst.Repository.GitDir = src.Repository.GitDir
		}
	}
	switch src := any(v).(type) {
	case Model:
		dst := any(&out).(*Model)
		restore(dst.LastResponse, src.LastResponse)
		restore(dst.Operation, src.Operation)
		restore(dst.Inspection, src.Inspection)
		if src.RecoveryBaseline != nil {
			restore(&dst.RecoveryBaseline.Response, &src.RecoveryBaseline.Response)
		}
		if src.LastStage != nil {
			restore(&dst.LastStage.Response, &src.LastStage.Response)
		}
		if src.LatestMutation != nil {
			restore(&dst.LatestMutation.Response, &src.LatestMutation.Response)
		}
		restoreSettingsDraft(&dst.Settings, src.Settings)
		restoreFrozenPreferences(dst.FrozenPreferences, src.FrozenPreferences)
		restorePreferenceOutcome(dst.PreferenceOutcome, src.PreferenceOutcome)
		if src.Pending != nil {
			restoreSettingsEffect(dst.Pending.Settings, src.Pending.Settings)
		}
	case Effect:
		restoreSettingsEffect(any(&out).(*Effect).Settings, src.Settings)
	case SettingsDraft:
		restoreSettingsDraft(any(&out).(*SettingsDraft), src)
	case SettingsEffect:
		restoreSettingsEffect(any(&out).(*SettingsEffect), &src)
	case SettingsResult:
		restoreSettingsResult(any(&out).(*SettingsResult), &src)
	case FrozenPrefsReview:
		restoreFrozenPreferences(any(&out).(*FrozenPrefsReview), &src)
	case PreferencesOutcome:
		restorePreferenceOutcome(any(&out).(*PreferencesOutcome), &src)
	case RecoveryBaseline:
		restore(&any(&out).(*RecoveryBaseline).Response, &src.Response)
	case StageOutcome:
		restore(&any(&out).(*StageOutcome).Response, &src.Response)
	case Completion:
		dst := any(&out).(*Completion)
		restore(&dst.Response, &src.Response)
		dst.Err = src.Err
		restoreSettingsEffect(dst.Effect.Settings, src.Effect.Settings)
		restoreSettingsResult(dst.Settings, src.Settings)
	case ExitSummary:
		dst := any(&out).(*ExitSummary)
		restore(dst.Operation, src.Operation)
		if src.RecoveryBaseline != nil {
			restore(&dst.RecoveryBaseline.Response, &src.RecoveryBaseline.Response)
		}
		if src.LastStage != nil {
			restore(&dst.LastStage.Response, &src.LastStage.Response)
		}
		if src.LatestMutation != nil {
			restore(&dst.LatestMutation.Response, &src.LatestMutation.Response)
		}
		restorePreferenceOutcome(dst.PreferenceOutcome, src.PreferenceOutcome)
	case worktree.Response:
		restore(any(&out).(*worktree.Response), &src)
	}
	return out
}

func (m *Model) invalidate() {
	m.FormRevision++
	if m.Screen == SettingsReview {
		m.Screen, m.Focus, m.InputMode = ScreenSettingsForm, 0, NormalMode
	}
	m.FrozenPreferences = nil
	if m.Screen == Review {
		if m.Frozen != nil && m.Frozen.ReturnScreen != "" {
			m.Screen = m.Frozen.ReturnScreen
		} else if m.Form.Target == nil {
			m.Screen = CreateForm
		} else {
			m.Screen = RemoveForm
		}
		m.Focus = 0
		m.InputMode = NormalMode
	}
	m.Frozen = nil
}

func (m *Model) start(e Effect) (Model, []Effect) {
	if m.Busy || m.Closing {
		return *m, nil
	}
	m.NextCallID++
	e.CallID, e.SourceGeneration, e.FormRevision = m.NextCallID, m.SourceGeneration, m.FormRevision
	if e.SourceDir == "" {
		e.SourceDir = m.SourceDir
	}
	m.Pending = &e
	m.Busy = true
	m.InputMode = NormalMode
	m.Message = ""
	return *m, []Effect{clone(e)}
}

// Start requests capabilities once. Successful completion requests the first page.
func Start(m Model) (Model, []Effect) {
	m = clone(m)
	return m.start(Effect{Kind: LoadCapabilities})
}
