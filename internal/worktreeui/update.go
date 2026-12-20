package worktreeui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/worktree"
)

// Update is a pure reducer. Busy freezes all editing, focus, source and selection.
func Update(m Model, input Input) (Model, []Effect) {
	m = clone(m)
	if input.Kind == Resize {
		m.Width, m.Height = input.Width, input.Height
		return m, nil
	}
	if input.Kind == Close || input.Kind == Interrupt || input.Kind == ClickAction && input.Action == Quit {
		m.Closing = true
		if input.Kind == Interrupt && !m.Cancelled {
			m.Cancelled = true
			return m, []Effect{{Kind: CancelWork}}
		}
		return m, nil
	}
	if m.Busy || m.Closing {
		return m, nil
	}
	if (m.Width != 0 || m.Height != 0) && (m.Width < minCanvasWidth || m.Height < minCanvasHeight) && input.Kind != KeyEscape {
		return m, nil
	}
	switch input.Kind {
	case EnterInsert:
		if m.Screen == RecoveryForm {
			m.Focus = 1
		}
		if m.GetFocus().Field != "" {
			m.InputMode = InsertMode
		}
	case ExitInsert:
		m.InputMode = NormalMode
	case Text, Paste:
		if m.InputMode != InsertMode {
			return m, nil
		}
		field := m.GetFocus().Field
		if field == "" {
			return m, nil
		}
		limit := MaxTextBytes
		if field == SearchField {
			limit = MaxSearchBytes
		}
		if field == LabelField {
			limit = MaxUIPreferenceLabelBytes
		}
		value := m.ControlText(field) + input.Text
		if len(input.Text) > MaxTextBytes || len(value) > limit || !utf8.ValidString(input.Text) {
			m.Message = "Text exceeds the field limit or is not UTF-8"
			return m, nil
		}
		for _, r := range input.Text {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || field == LabelField && unicode.Is(unicode.Cf, r) {
				m.Message = "Only single-line text without controls is accepted"
				return m, nil
			}
		}
		m.setText(field, value)
	case ClearField:
		if m.InputMode == InsertMode {
			m.setText(m.GetFocus().Field, "")
		}
	case KeyBackspace:
		if m.InputMode != InsertMode {
			return act(m, Back)
		}
		f := m.GetFocus().Field
		v := m.ControlText(f)
		if len(v) > 0 {
			_, n := utf8.DecodeLastRuneInString(v)
			m.setText(f, v[:len(v)-n])
		}
	case KeyTab, KeyBackTab, KeyLeft, KeyRight:
		delta := 1
		if input.Kind == KeyBackTab || input.Kind == KeyLeft {
			delta = -1
		}
		n := len(m.Controls())
		m.Focus = (m.Focus + delta + n) % n
		m.InputMode = NormalMode
	case ClickField:
		for i, c := range m.Controls() {
			if c.Field == input.Field && c.Field != "" {
				m.Focus = i
				m.InputMode = InsertMode
				break
			}
		}
	case ClickRow:
		if m.Screen == Inventory && input.Row >= 0 && input.Row < len(m.VisibleRows()) {
			m.InputMode = NormalMode
			m.Selected = input.Row
			m.invalidate()
		}
	case KeyUp, KeyDown:
		if m.InputMode == InsertMode {
			return m, nil
		}
		if m.Screen == Inventory {
			delta := 1
			if input.Kind == KeyUp {
				delta = -1
			}
			n := min(max(0, m.Selected+delta*max(1, input.Row)), max(0, len(m.VisibleRows())-1))
			if n != m.Selected {
				m.Selected = n
				m.invalidate()
			}
		} else if m.Screen == CreateForm || m.Screen == RemoveForm || m.Screen == RecoveryForm || m.Screen == ScreenSettingsForm {
			delta := 1
			if input.Kind == KeyUp {
				delta = -1
			}
			if input.Row > 1 {
				m.Focus = min(max(0, m.Focus+delta*input.Row), len(m.Controls())-1)
			} else {
				m.Focus = (m.Focus + delta + len(m.Controls())) % len(m.Controls())
			}
		}
	case KeyFirst, KeyLast:
		if m.InputMode != NormalMode {
			return m, nil
		}
		if m.Screen == Inventory {
			m.Selected = 0
			if input.Kind == KeyLast {
				m.Selected = max(0, len(m.VisibleRows())-1)
			}
			m.invalidate()
		} else if m.Screen == CreateForm || m.Screen == RemoveForm || m.Screen == RecoveryForm || m.Screen == ScreenSettingsForm {
			m.Focus = 0
			if input.Kind == KeyLast {
				m.Focus = len(m.Controls()) - 1
			}
		}
	case KeyPageUp:
		return act(m, PreviousPage)
	case KeyPageDown:
		return act(m, NextPage)
	case KeyEscape:
		if m.InputMode == InsertMode {
			m.InputMode = NormalMode
			return m, nil
		}
		return act(m, Back)
	case KeyEnter:
		if m.InputMode == InsertMode {
			m.InputMode = NormalMode
			if m.Screen == Inventory && m.GetFocus().Field == SourceField {
				return act(m, UseSource)
			}
			return m, nil
		}
		if m.Screen == RecoveryForm {
			m.Focus, m.InputMode = 1, InsertMode
			return m, nil
		}
		if m.Screen == Inventory {
			if a := m.GetFocus().Action; a != "" && a != Open {
				return act(m, a)
			}
			return act(m, Open)
		}
		if m.GetFocus().Field != "" {
			m.InputMode = InsertMode
			return m, nil
		}
		if a := m.GetFocus().Action; a != "" {
			// Apply requires deliberate activation (mouse or Normal y), never Enter.
			if a == Apply || a == SavePreferences {
				m.Message = "Activate Apply explicitly; Enter cannot submit a mutation"
				return m, nil
			}
			return act(m, a)
		}
	case ClickAction:
		return act(m, input.Action)
	}
	return m, nil
}

func (m *Model) setText(f Field, value string) {
	if f == "" || value == m.ControlText(f) {
		return
	}
	selectedRef := ""
	if f == SearchField {
		if row, ok := m.SelectedCheckout(); ok {
			selectedRef = row.CheckoutRef
		}
	}
	m.invalidate()
	switch f {
	case PreferencesRootField, LabelField:
		m.setSettingsText(f, value)
	case SourceField:
		m.SourceInput = value
	case SearchField:
		m.Search = value
		m.selectPreferenceRef(selectedRef)
	case BranchField:
		m.Form.Branch = value
	case BaseField:
		m.Form.Base = value
	case PathField:
		m.Form.Path = value
		if value != "" {
			m.Form.Root = ""
		}
	case RootField:
		m.Form.Root = value
		if value != "" {
			m.Form.Path = ""
		}
	case OperationIDField:
		m.clearRecoveryEvidence()
		m.Recovery.OperationID = value
	}
}

func act(m Model, a Action) (Model, []Effect) {
	m.InputMode = NormalMode
	if settingsAction(a) {
		return actSettings(m, a)
	}
	switch a {
	case ToggleDetails:
		m.ShowDetails = !m.ShowDetails
	case Quit:
		m.Closing = true
	case Back:
		wasReview := m.Screen == Review || m.Screen == SettingsReview
		m.invalidate()
		if !wasReview {
			m.Screen = Inventory
		}
		m.Focus = 0
	case UseSource:
		if m.Screen != Inventory {
			break
		}
		m.invalidate()
		m.SourceGeneration++
		m.clearRecoveryEvidence()
		m.Recovery = RecoveryDraft{}
		m.SourceDir = m.SourceInput
		m.RepositorySource = ""
		m.clearSourcePreferences()
		m.Page = worktree.Page{}
		m.Cursor = ""
		m.CursorHistory = nil
		m.Selected = 0
		m.Form = Form{BranchMode: "new"}
		m.Search = ""
		return m.start(Effect{Kind: LoadPage, Limit: m.PageSize})
	case Refresh:
		if m.Screen != Inventory {
			break
		}
		m.invalidate()
		m.CursorHistory = nil
		m.Cursor = ""
		return m.start(Effect{Kind: LoadPage, Limit: m.PageSize})
	case NextPage:
		if m.Screen != Inventory || m.Page.NextCursor == "" {
			break
		}
		if len(m.CursorHistory) >= MaxCursorHistory {
			m.Message = "Cursor history limit reached; refresh to restart"
			break
		}
		return m.start(Effect{Kind: LoadPage, Limit: m.PageSize, Cursor: m.Page.NextCursor})
	case PreviousPage:
		if m.Screen != Inventory || len(m.CursorHistory) == 0 {
			break
		}
		return m.start(Effect{Kind: LoadPage, Limit: m.PageSize, Cursor: m.CursorHistory[len(m.CursorHistory)-1]})
	case Open:
		if m.Screen != Inventory {
			break
		}
		if row, ok := m.SelectedCheckout(); ok {
			m.OpenDirectory, m.OpenJSON = "", ""
			return m.start(Effect{Kind: ReadOpen, Open: worktree.OpenParams{Path: row.Path}, ExpectedCheckoutRef: row.CheckoutRef, ExpectedCheckoutID: row.CheckoutID})
		}
	case Create:
		if m.Screen != Inventory {
			break
		}
		m.invalidate()
		m.Form = Form{BranchMode: "new"}
		m.Screen = CreateForm
		m.Focus = 0
	case Recovery:
		if m.Screen == Inventory || m.Screen == Result {
			m.enterRecovery()
		}
	case ToggleRecoveryChoice:
		if m.Screen == RecoveryForm {
			m.invalidate()
			if m.Recovery.Choice == Observe {
				m.Recovery.Choice = RetryAttachment
			} else {
				m.Recovery.Choice = Observe
			}
		}
	case Remove:
		if m.Screen != Inventory {
			break
		}
		row, ok := m.SelectedCheckout()
		if !ok || row.CheckoutID == nil || row.CheckoutRef == "" || row.Main || !row.Available || row.Prunable || row.Bare {
			m.Message = "Removal requires an available registered non-main checkout with an exact reference"
			break
		}
		m.invalidate()
		m.Form = Form{BranchMode: "new", Target: &row}
		m.Screen = RemoveForm
		m.Focus = 0
	case ToggleMode:
		if m.Screen != CreateForm {
			break
		}
		m.invalidate()
		if m.Form.BranchMode == "new" {
			m.Form.BranchMode = "existing"
		} else {
			m.Form.BranchMode = "new"
		}
	case ToggleQuiescence:
		if m.Screen != RemoveForm {
			break
		}
		m.invalidate()
		m.Form.Quiescence = !m.Form.Quiescence
	case ToggleForceLoss:
		if m.Screen != RemoveForm {
			break
		}
		m.invalidate()
		m.Form.ForceLoss = !m.Form.ForceLoss
		m.Form.Force = false
	case Preview, ForceReview:
		if m.Screen == RecoveryForm && a == Preview {
			if !recoveryUUID.MatchString(m.Recovery.OperationID) {
				m.Message = "Enter the original operation UUID before inspection or preview"
				return m, nil
			}
			m.invalidate()
			e := Effect{SourceDir: m.Recovery.SourceDir, OperationID: m.Recovery.OperationID}
			switch m.Recovery.Choice {
			case Observe:
				e.Kind, e.Reconcile = PreviewObserveReconcile, worktree.ReconcileParams{Mode: "observe"}
			case RetryAttachment:
				e.Kind, e.Retry = PreviewAttachmentRetry, worktree.RetryParams{Stage: "attachment"}
			default:
				return m, nil
			}
			return m.start(e)
		}
		if m.Screen == CreateForm && a == Preview {
			m.invalidate()
			return m.start(Effect{Kind: PreviewCreate, Create: worktree.CreateParams{BranchMode: m.Form.BranchMode, Branch: m.Form.Branch, Base: m.Form.Base, Path: m.Form.Path, WorktreeRoot: m.Form.Root}})
		}
		if m.Screen != RemoveForm || m.Form.Target == nil || m.Form.Target.CheckoutID == nil {
			break
		}
		if !m.Form.Quiescence {
			m.Message = "Confirm checkout quiescence separately before preview"
			break
		}
		if a == ForceReview && !m.Form.ForceLoss {
			m.Message = "Force review requires the separate loss acknowledgement"
			break
		}
		m.invalidate()
		m.Form.Force = a == ForceReview
		t := m.Form.Target
		p := worktree.RemoveParams{CheckoutID: *t.CheckoutID, CheckoutRef: t.CheckoutRef, Force: m.Form.Force, Mode: "operator_quiescent", QuiescenceAck: &worktree.QuiescenceAck{CheckoutRef: t.CheckoutRef, Confirmed: true}}
		return m.start(Effect{Kind: PreviewRemove, Remove: p})
	case Apply:
		if m.Screen != Review || m.Frozen == nil || m.Frozen.SourceGeneration != m.SourceGeneration || m.Frozen.FormRevision != m.FormRevision {
			break
		}
		p := clone(m.Frozen.Plan)
		e := Effect{Kind: ApplyPlan, Plan: &p}
		if recoveryAction(p.Action) && m.Frozen.ReturnScreen != RecoveryForm {
			m.invalidate()
			m.Message = "Recovery review context changed; preview again"
			return m, nil
		}
		if m.Frozen.ReturnScreen == RecoveryForm {
			r, err := worktree.SavedPlanRequest(p, p.OperationID, "ui-apply-validation")
			if err != nil || !allowedRecovery(r) || r.SourceDir != m.Recovery.SourceDir || r.OperationID != m.Recovery.OperationID || (r.Action == "operation.retry") != (m.Recovery.Choice == RetryAttachment) {
				m.invalidate()
				m.Message = "Recovery choices changed; preview again"
				return m, nil
			}
			e.SourceDir, e.OperationID, e.AttemptID = r.SourceDir, r.OperationID, r.AttemptID
		}
		m.Frozen = nil // Consume before admission; double activation cannot enqueue another apply.
		return m.start(e)
	case Inspect:
		if m.Screen == RecoveryForm {
			if !recoveryUUID.MatchString(m.Recovery.OperationID) {
				m.Message = "Enter the original operation UUID before inspection"
				break
			}
			return m.start(Effect{Kind: ReadInspect, SourceDir: m.Recovery.SourceDir, OperationID: m.Recovery.OperationID})
		}
		if m.Screen == Result {
			if source, id := m.resultOperation(); id != "" {
				return m.start(Effect{Kind: ReadInspect, SourceDir: source, OperationID: id})
			}
		}
		m.Message = "No operation identity available for inspection"
	default:
		m.Message = "Unavailable in this standalone UI: " + string(a)
	}
	return m, nil
}

// Complete correlates all reads; admitted mutation outcomes are always retained.
func Complete(m Model, c Completion) (Model, []Effect) {
	m = clone(m)
	if preferencesEffect(c.Effect.Kind) {
		return completeSettings(m, c)
	}
	matching := m.Pending != nil && m.Pending.CallID == c.Effect.CallID && m.Pending.Kind == c.Effect.Kind
	if c.Effect.Kind == ApplyPlan {
		matching = admittedApply(m.Pending, c)
		if matching {
			m.LatestWasPreferences = false
			p := m.Pending.Plan
			outcome := &StageOutcome{SourceDir: p.SourceDir, OperationID: p.OperationID, Action: p.Action, Response: clone(c.Response)}
			if recoveryAction(p.Action) {
				outcome.AttemptID = m.Pending.AttemptID
			}
			if req, err := worktree.SavedPlanRequest(*p, p.OperationID, "ui-outcome-correlation"); err == nil {
				outcome.SourceDir, outcome.OperationID, outcome.AttemptID = req.SourceDir, req.OperationID, req.AttemptID
			}
			if c.Err != nil {
				outcome.Err = c.Err.Error()
			}
			m.LatestMutation = outcome
			m.ResultIsRecovery = recoveryAction(p.Action)
			if m.ResultIsRecovery {
				m.LastStage = outcome
			} else if c.Err == nil {
				r := clone(c.Response)
				m.Operation = &r
				m.OperationSourceDir = m.Pending.SourceDir
			}
		}
	}
	if !matching {
		return m, nil
	}
	pending := *m.Pending
	m.InputMode = NormalMode
	m.Busy = false
	m.Pending = nil
	if c.Err != nil {
		m.Message = c.Err.Error()
		if c.Effect.Kind == ApplyPlan {
			m.Screen = Result
			m.ResultKind = ApplyPlan
			m.Focus = 0
		}
		return m, nil
	}
	if c.Effect.SourceGeneration != m.SourceGeneration || c.Effect.FormRevision != m.FormRevision || pending.SourceGeneration != c.Effect.SourceGeneration || pending.FormRevision != c.Effect.FormRevision || pending.SourceDir != c.Effect.SourceDir {
		if c.Effect.Kind == PreviewCreate || c.Effect.Kind == PreviewRemove || recoveryPreview(c.Effect.Kind) {
			m.Frozen = nil
		}
		m.Message = "Stale completion ignored; preview again"
		return m, nil
	}
	r := clone(c.Response)
	m.LastResponse = &r
	if c.Effect.Kind == ReadInspect {
		if pending.OperationID != c.Effect.OperationID || r.Receipt != nil && r.Receipt.OperationID != pending.OperationID || r.OperationID != nil && *r.OperationID != pending.OperationID {
			m.Message = "Inspection identity mismatch; baseline unchanged"
			return m, nil
		}
		m.Inspection, m.InspectionOperationID, m.InspectionSourceDir = &r, pending.OperationID, pending.SourceDir
		if r.Receipt != nil && pending.OperationID == m.Recovery.OperationID && pending.SourceDir == m.Recovery.SourceDir {
			m.RecoveryBaseline = &RecoveryBaseline{SourceDir: pending.SourceDir, OperationID: pending.OperationID, FromInspection: true, Response: clone(r)}
		}
	}
	if r.Error != nil {
		m.Message = fmt.Sprintf("%s: %s", r.Error.Code, r.Error.Message)
	}
	switch c.Effect.Kind {
	case LoadCapabilities:
		m.Capabilities = r.Capabilities
		if !m.Closing {
			return m.start(Effect{Kind: LoadPage, Limit: m.PageSize})
		}
	case LoadPage:
		if r.Error != nil || r.Page == nil || r.Repository == nil {
			break
		}
		if len(r.Page.Items) > m.PageSize || len(r.Page.NextCursor) > MaxTextBytes {
			m.Message = "Backend page exceeds UI bounds"
			break
		}
		if c.Effect.Cursor == "" {
			m.CursorHistory = nil
		} else if n := len(m.CursorHistory); n > 0 && c.Effect.Cursor == m.CursorHistory[n-1] {
			m.CursorHistory = m.CursorHistory[:n-1]
		} else if len(m.CursorHistory) < MaxCursorHistory {
			m.CursorHistory = append(m.CursorHistory, m.Cursor)
		}
		selectedRef := ""
		if row, ok := m.SelectedCheckout(); ok {
			selectedRef = row.CheckoutRef
		}
		if m.RepositorySource != r.Repository.SourceDir {
			m.clearSourcePreferences()
		}
		m.Cursor = c.Effect.Cursor
		m.Page = *r.Page
		m.SourceDir = r.Repository.SourceDir
		m.RepositorySource = r.Repository.SourceDir
		m.SourceInput = m.SourceDir
		m.selectPreferenceRef(selectedRef)
		m.invalidate()
		if m.PreferencesAvailable && !m.Closing {
			return m.start(Effect{Kind: LoadUIPreferences, SourceDir: m.RepositorySource})
		}
	case PreviewCreate, PreviewRemove, PreviewAttachmentRetry, PreviewObserveReconcile:
		m.Frozen = nil
		if r.Error != nil || r.Disposition != "preview" {
			break
		}
		plan, err := validatedPreview(m, pending, c)
		if err != nil {
			m.Message = "Preview cannot authorize Apply: " + err.Error() + ". Native response retained; preview again."
		} else {
			m.Frozen = &FrozenReview{Plan: plan, ReturnScreen: m.Screen, SourceGeneration: m.SourceGeneration, FormRevision: m.FormRevision}
			m.Screen = Review
			m.Focus = 0
		}
	case ApplyPlan:
		m.Screen = Result
		m.ResultKind = ApplyPlan
		m.Focus = 0
	case ReadOpen:
		m.ResultIsRecovery = false
		m.OpenDirectory, m.OpenJSON = "", ""
		if r.Error == nil && r.Disposition == "succeeded" {
			if r.Checkout == nil || c.Effect.ExpectedCheckoutRef == "" || r.Checkout.CheckoutRef != c.Effect.ExpectedCheckoutRef || r.Checkout.Path != c.Effect.Open.Path || c.Effect.ExpectedCheckoutID != nil && (r.Checkout.CheckoutID == nil || *r.Checkout.CheckoutID != *c.Effect.ExpectedCheckoutID) {
				m.Message = "Selected checkout changed since inventory was loaded; refresh before opening. Native response retained."
			} else {
				m.OpenDirectory = r.Checkout.Path
				m.OpenJSON = boundedResponseJSON(r)
			}
		}
		m.Screen = Result
		m.ResultKind = ReadOpen
		m.Focus = 0
	}
	return m, nil
}

// validatedPreview is pure. SavedPlanRequest recovers original choices; resolved
// branch/base/path defaults never substitute for the choices that were submitted.
func validatedPreview(m Model, pending Effect, c Completion) (worktree.Plan, error) {
	conflict := errors.New("saved plan does not match the pending choices or acknowledgements")
	if c.Response.Plan == nil || c.Response.OperationID == nil || c.Effect.OperationID == "" {
		return worktree.Plan{}, conflict
	}
	data, err := json.Marshal(c.Response.Plan)
	if err != nil {
		return worktree.Plan{}, err
	}
	plan, err := worktree.DecodeSavedPlan(bytes.NewReader(data))
	if err != nil {
		return worktree.Plan{}, err
	}
	req, err := worktree.SavedPlanRequest(plan, plan.OperationID, "ui-preview-validation")
	if err != nil {
		return worktree.Plan{}, err
	}
	if recoveryPreview(pending.Kind) {
		if err := validatedRecoveryPreview(m, pending, c, plan, req); err != nil {
			return worktree.Plan{}, err
		}
		return plan, nil
	}
	if req.SourceDir != pending.SourceDir || req.SourceDir != m.SourceDir || req.OperationID != c.Effect.OperationID || *c.Response.OperationID != req.OperationID || pending.OperationID != "" && pending.OperationID != req.OperationID || plan.Path == "" || plan.RepoID == "" || plan.InventoryRevision == "" {
		return worktree.Plan{}, conflict
	}
	switch pending.Kind {
	case PreviewCreate:
		var original worktree.CreateParams
		if req.Action != "create" || json.Unmarshal(req.Params, &original) != nil || !reflect.DeepEqual(original, pending.Create) {
			return worktree.Plan{}, conflict
		}
	case PreviewRemove:
		var original worktree.RemoveParams
		if req.Action != "remove" || json.Unmarshal(req.Params, &original) != nil || !reflect.DeepEqual(original, pending.Remove) {
			return worktree.Plan{}, conflict
		}
		target := m.Form.Target
		if target == nil || target.CheckoutID == nil || *target.CheckoutID == "" || target.CheckoutRef == "" || !m.Form.Quiescence || original.Mode != "operator_quiescent" || original.OriginOperationID != "" || original.Force != m.Form.Force || original.Force && !m.Form.ForceLoss {
			return worktree.Plan{}, conflict
		}
		if original.CheckoutID == "" && original.Path == "" || original.CheckoutID != "" && original.CheckoutID != *target.CheckoutID || original.Path != "" && original.Path != target.Path || original.CheckoutRef != target.CheckoutRef || original.QuiescenceAck == nil || !original.QuiescenceAck.Confirmed || original.QuiescenceAck.CheckoutRef != target.CheckoutRef {
			return worktree.Plan{}, conflict
		}
		if plan.Path != target.Path || plan.CheckoutRef != original.CheckoutRef || plan.Force != original.Force || plan.Mode != original.Mode || !reflect.DeepEqual(plan.QuiescenceAck, original.QuiescenceAck) {
			return worktree.Plan{}, conflict
		}
	default:
		return worktree.Plan{}, conflict
	}
	return plan, nil
}
