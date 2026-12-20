package worktreeui

import (
	"errors"
	"reflect"

	"yggdrasil/internal/worktree"
)

func (m Model) settingsTargetEligible() bool {
	d := m.Settings
	return d.SourceDir == m.RepositorySource && d.SourceDir == m.SourceDir && d.SourceGeneration == m.SourceGeneration &&
		editableUIRef(d.NativePage.Items, d.SelectedRef) && editableUIRef(m.Page.Items, d.SelectedRef)
}

func (m Model) settingsControls() []Control {
	controls := []Control{{Action: Back}}
	if m.Settings.PlacementReady {
		controls = append(controls, Control{Field: PreferencesRootField})
	}
	if m.Settings.PresentationReady && m.settingsTargetEligible() {
		controls = append(controls, Control{Field: LabelField})
		if m.Settings.Search == "" {
			controls = append(controls, Control{Action: MovePreferenceUp}, Control{Action: MovePreferenceDown})
		}
		controls = append(controls, Control{Action: DiscardSelectedPreference})
	}
	if m.Settings.PlacementReady {
		controls = append(controls, Control{Action: ReviewPlacement})
	}
	if m.Settings.PresentationReady && len(m.Settings.TouchedRefs) != 0 {
		controls = append(controls, Control{Action: ReviewPresentation})
	}
	return controls
}

func (m *Model) selectPreferenceRef(ref string) {
	m.Selected = UISelectionIndexByRef(m.VisibleRows(), ref)
	if m.Selected < 0 {
		// This is only a presentation reset, not an automatic checkout action.
		m.Selected = 0
	}
}

func (m *Model) clearSourcePreferences() {
	m.UIPreferences = DefaultUIPreferences()
	m.UIPreferencesError = ""
	m.PlacementRoot, m.PlacementRootKnown = "", false
	m.Settings = SettingsDraft{}
	m.FrozenPreferences = nil
}

func settingsAction(a Action) bool {
	switch a {
	case ActionSettings, ActionLabel, MovePreferenceUp, MovePreferenceDown, DiscardSelectedPreference, ReviewPlacement, ReviewPresentation, SavePreferences:
		return true
	}
	return false
}

func actSettings(m Model, a Action) (Model, []Effect) {
	if m.Screen == SettingsReview && (a == MovePreferenceUp || a == MovePreferenceDown || a == DiscardSelectedPreference) {
		m.invalidate()
	}
	if a == ActionSettings || a == ActionLabel || (a == MovePreferenceUp || a == MovePreferenceDown) && m.Screen == Inventory {
		if m.Screen != Inventory {
			return m, nil
		}
		if !m.PreferencesAvailable {
			m.Message = ErrPreferencesUnavailable.Error()
			return m, nil
		}
		if m.RepositorySource == "" || m.RepositorySource != m.SourceDir {
			m.Message = "Load a native repository page before opening Settings"
			return m, nil
		}
		ref := ""
		if row, ok := m.SelectedCheckout(); ok && UIPreferenceEligible(row) {
			ref = row.CheckoutRef
		}
		if a != ActionSettings && ref == "" {
			m.Message = "Preferences require a selected available Git checkout with an exact physical ref"
			return m, nil
		}
		if (a == MovePreferenceUp || a == MovePreferenceDown) && m.Search != "" {
			m.Message = "Clear search before editing order on the unfiltered loaded page"
			return m, nil
		}
		m.invalidate()
		m.Settings = SettingsDraft{SourceDir: m.RepositorySource, SourceGeneration: m.SourceGeneration, NativePage: clone(m.Page),
			Search: m.Search, SelectedRef: ref, EntryAction: a, UIPreferences: DefaultUIPreferences()}
		m.Screen, m.Focus = ScreenSettingsForm, 0
		return m.start(Effect{Kind: LoadSettings, SourceDir: m.Settings.SourceDir, Settings: &SettingsEffect{Draft: clone(m.Settings)}})
	}
	if a == SavePreferences {
		if m.Screen != SettingsReview || m.FrozenPreferences == nil {
			return m, nil
		}
		if !m.settingsDraftCurrent() {
			m.invalidate()
			m.Message = "Settings source or physical target changed; reload and review again"
			return m, nil
		}
		f := m.FrozenPreferences
		e := Effect{Kind: SavePreferencesEffect, SourceDir: f.SourceDir, SourceGeneration: m.SourceGeneration, FormRevision: m.FormRevision,
			Settings: &SettingsEffect{Draft: clone(m.Settings), DocumentKind: f.DocumentKind, Frozen: newFrozenPreferences(*f)}}
		if f.DraftRevision != m.FormRevision || !validFrozenPreferences(e) {
			m.invalidate()
			m.Message = "Settings review changed; reload and review again"
			return m, nil
		}
		m.FrozenPreferences = nil // Consume before admission; never retry an uncertain Save.
		return m.start(e)
	}
	if m.Screen != ScreenSettingsForm || !m.settingsDraftCurrent() {
		return m, nil
	}
	switch a {
	case MovePreferenceUp, MovePreferenceDown, DiscardSelectedPreference:
		if !m.Settings.PresentationReady || !m.settingsTargetEligible() {
			m.Message = "Reload presentation settings and select an eligible exact ref"
			return m, nil
		}
		var next UIPreferences
		var err error
		if a == DiscardSelectedPreference {
			next, err = DiscardUIPreference(m.Settings.UIPreferences, m.Settings.SelectedRef)
		} else {
			direction := -1
			if a == MovePreferenceDown {
				direction = 1
			}
			next, err = MoveUIOrder(m.Settings.UIPreferences, m.Settings.NativePage, m.Settings.Search, m.Settings.SelectedRef, direction)
		}
		if err != nil {
			m.Message = err.Error()
			return m, nil
		}
		if !reflect.DeepEqual(next, m.Settings.UIPreferences) {
			previousOrder := m.Settings.UIPreferences.Order
			m.invalidate()
			m.Settings.UIPreferences = next
			m.Settings.Label = m.settingsDraftLabel()
			m.touchSettingsRef(m.Settings.SelectedRef)
			if a != DiscardSelectedPreference {
				previousRanks, nextRanks := map[string]int{}, map[string]int{}
				for i, ref := range previousOrder {
					previousRanks[ref] = i
				}
				for i, ref := range next.Order {
					nextRanks[ref] = i
				}
				for _, row := range m.Settings.NativePage.Items {
					oldRank, oldOK := previousRanks[row.CheckoutRef]
					newRank, newOK := nextRanks[row.CheckoutRef]
					if (oldOK != newOK || oldRank != newRank) && editableUIRef(m.Settings.NativePage.Items, row.CheckoutRef) {
						m.touchSettingsRef(row.CheckoutRef)
					}
				}
			}
		}
	case ReviewPlacement, ReviewPresentation:
		kind := PlacementPreferences
		if a == ReviewPresentation {
			kind = PresentationPreferences
			if _, err := settingsPresentationProposal(m.Settings); err != nil {
				m.Message = err.Error()
				return m, nil
			}
		} else if !m.Settings.PlacementReady || m.Settings.Placement == nil {
			m.Message = "Reload placement settings before review"
			return m, nil
		}
		m.invalidate()
		return m.start(Effect{Kind: ReviewPreferences, SourceDir: m.Settings.SourceDir,
			Settings: &SettingsEffect{Draft: clone(m.Settings), DocumentKind: kind}})
	}
	return m, nil
}

func newFrozenPreferences(f FrozenPrefsReview) *FrozenPrefsReview {
	v := clone(f)
	return &v
}

func (m Model) settingsDraftCurrent() bool {
	d := m.Settings
	if d.SourceDir == "" || d.SourceDir != m.RepositorySource || d.SourceDir != m.SourceDir || d.SourceGeneration != m.SourceGeneration || !reflect.DeepEqual(d.NativePage, m.Page) || d.Search != m.Search {
		return false
	}
	return d.SelectedRef == "" || m.settingsTargetEligible()
}

func (m Model) settingsDraftLabel() string {
	i := UISelectionIndexByRef(m.Settings.NativePage.Items, m.Settings.SelectedRef)
	if i < 0 {
		return ""
	}
	return m.Settings.UIPreferences.LabelFor(m.Settings.NativePage.Items[i])
}

func (m *Model) touchSettingsRef(ref string) {
	for _, current := range m.Settings.TouchedRefs {
		if current == ref {
			return
		}
	}
	m.Settings.TouchedRefs = append(m.Settings.TouchedRefs, ref)
}

func (m *Model) setSettingsText(field Field, value string) {
	if !m.settingsDraftCurrent() {
		m.Message = "Settings source or loaded target changed; reopen Settings"
		return
	}
	if field == PreferencesRootField && m.Settings.PlacementReady {
		m.Settings.Root = value
	}
	if field == LabelField && m.Settings.PresentationReady && m.settingsTargetEligible() {
		p, err := SetUILabel(m.Settings.UIPreferences, m.Settings.NativePage.Items, m.Settings.SelectedRef, value)
		if err != nil {
			m.Message = err.Error()
			return
		}
		m.Settings.UIPreferences, m.Settings.Label = p, value
		m.touchSettingsRef(m.Settings.SelectedRef)
	}
}

func completeSettings(m Model, c Completion) (Model, []Effect) {
	if m.Pending == nil || m.Pending.Kind != c.Effect.Kind || m.Pending.CallID != c.Effect.CallID {
		return m, nil
	}
	pending := *m.Pending
	// Save outcomes are accepted only for the exact admitted capability, but do
	// not depend on the current source, screen, or cancellation state.
	matched := reflect.DeepEqual(pending, c.Effect)
	if pending.Kind == SavePreferencesEffect && !matched {
		return m, nil
	}
	m.Busy, m.Pending, m.InputMode = false, nil, NormalMode
	if pending.Kind == SavePreferencesEffect {
		return completePreferencesSave(m, pending, c)
	}
	if pending.Kind == LoadSettings && pending.SourceDir == m.SourceDir && pending.SourceGeneration == m.SourceGeneration {
		m.PlacementRootKnown = false
	}
	if !matched || pending.SourceDir != m.SourceDir || pending.SourceGeneration != m.SourceGeneration || pending.FormRevision != m.FormRevision {
		m.FrozenPreferences = nil
		m.Message = "Stale settings completion ignored; reload and review again"
		return m, nil
	}
	if c.Err != nil || c.Settings == nil {
		m.Message = "Preferences service returned no result"
		if c.Err != nil {
			m.Message = c.Err.Error()
		}
		if pending.Kind == LoadUIPreferences || pending.Kind == LoadSettings {
			ref := ""
			if row, ok := m.SelectedCheckout(); ok {
				ref = row.CheckoutRef
			}
			m.UIPreferences, m.UIPreferencesError = DefaultUIPreferences(), m.Message
			m.selectPreferenceRef(ref)
		}
		return m, nil
	}
	s := c.Settings
	switch pending.Kind {
	case LoadUIPreferences, LoadSettings:
		ref := ""
		if row, ok := m.SelectedCheckout(); ok {
			ref = row.CheckoutRef
		}
		m.UIPreferences = DefaultUIPreferences()
		m.UIPreferencesError = s.PresentationError
		if s.Presentation != nil && s.PresentationError == "" {
			p, err := observedUIPreferences(*s.Presentation)
			if err != nil || !reflect.DeepEqual(p, s.UIPreferences) {
				m.UIPreferencesError = "Presentation observation does not match decoded document"
			} else {
				m.UIPreferences, m.UIPreferencesError = detachedUIPreferences(p), ""
			}
		} else if m.UIPreferencesError == "" {
			m.UIPreferencesError = "No presentation observation; editing is disabled"
		}
		m.selectPreferenceRef(ref)
		m.Message = m.UIPreferencesError
		if pending.Kind == LoadSettings {
			if pending.Settings == nil || !reflect.DeepEqual(m.Settings, pending.Settings.Draft) || !m.settingsDraftCurrent() {
				m.Message = "Settings target changed; reopen Settings"
				return m, nil
			}
			d := &m.Settings
			d.PlacementError, d.PresentationError = s.PlacementError, m.UIPreferencesError
			d.PlacementReady = s.Placement != nil && validPreferencesExpected(s.Placement.Expected()) && s.PlacementError == ""
			m.PlacementRootKnown = d.PlacementReady
			d.PresentationReady = s.Presentation != nil && m.UIPreferencesError == ""
			if d.PlacementReady {
				v := *s.Placement
				d.Placement = &v
				d.Root = v.WorktreeRoot()
				m.PlacementRoot, m.PlacementRootKnown = d.Root, true
			}
			if d.PresentationReady {
				v := *s.Presentation
				d.Presentation = &v
				d.UIPreferences = detachedUIPreferences(m.UIPreferences)
				d.Label = m.settingsDraftLabel()
			}
			m.Message = d.PlacementError
			if d.PresentationError != "" {
				m.Message += " Presentation preferences: " + d.PresentationError
			}
			m.Focus = 0
			field := PreferencesRootField
			if d.EntryAction == ActionLabel {
				field = LabelField
			}
			for i, control := range m.Controls() {
				if control.Field == field {
					m.Focus = i
				}
			}
			if d.EntryAction == MovePreferenceUp || d.EntryAction == MovePreferenceDown {
				return actSettings(m, d.EntryAction)
			}
		}
	case ReviewPreferences:
		m.FrozenPreferences = nil
		if pending.Settings == nil || !reflect.DeepEqual(m.Settings, pending.Settings.Draft) || !m.settingsDraftCurrent() || s.Frozen == nil {
			m.Message = "Settings draft changed; review again"
			return m, nil
		}
		f, err := frozenPreferences(pending, s.Frozen.Review)
		if err != nil || !reflect.DeepEqual(f, *s.Frozen) {
			m.Message = "Preferences review does not match the admitted proposal"
			return m, nil
		}
		m.FrozenPreferences = newFrozenPreferences(f)
		m.Screen, m.Focus = SettingsReview, 0
	}
	return m, nil
}

func completePreferencesSave(m Model, pending Effect, c Completion) (Model, []Effect) {
	outcome := &PreferencesOutcome{SourceDir: pending.SourceDir, CallID: pending.CallID, Err: c.Err}
	if pending.Settings != nil {
		outcome.DocumentKind = pending.Settings.DocumentKind
	}
	if c.Settings != nil {
		outcome.Result = c.Settings.SaveResult
	} else if outcome.Err == nil {
		outcome.Err = errors.New("preferences Save returned no result; outcome unconfirmed")
	}
	if outcome.Err == nil && outcome.Result.Publication != worktree.PublishedSynced {
		outcome.Err = errors.New("preferences publication is not confirmed; reload and review before any further Save")
	}
	m.PreferenceOutcome, m.LatestWasPreferences = outcome, true
	if pending.SourceDir != m.SourceDir || pending.SourceGeneration != m.SourceGeneration {
		return m, nil
	}
	rootWasKnown := m.PlacementRootKnown
	m.PlacementRootKnown = false
	m.Settings.PlacementReady, m.Settings.PresentationReady = false, false
	m.Settings.Placement, m.Settings.Presentation = nil, nil
	m.FrozenPreferences = nil
	m.Screen, m.Focus = ScreenSettingsForm, 0
	if outcome.Err != nil {
		m.Message = outcome.Err.Error()
		return m, nil
	}
	if !validFrozenPreferences(pending) {
		outcome.Err = errors.New("preferences Save completion has no exact supported proposal")
		m.Message = outcome.Err.Error()
		return m, nil
	}
	f := pending.Settings.Frozen
	switch f.DocumentKind {
	case PresentationPreferences:
		p, err := DecodeUIPreferences(f.ProposedBytes)
		if err != nil {
			outcome.Err, m.Message = err, err.Error()
			return m, nil
		}
		m.UIPreferences, m.UIPreferencesError = p, ""
		m.Settings.UIPreferences = detachedUIPreferences(p)
		m.selectPreferenceRef(f.SelectedRef)
		m.PlacementRootKnown = rootWasKnown
	case PlacementPreferences:
		m.PlacementRoot, m.PlacementRootKnown = f.WorktreeRoot, true
	}
	m.Message = "Saved only " + string(f.DocumentKind) + " preferences. Reopen Settings to read fresh observations before another Save."
	return m, nil
}
