package gitui

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
	"yggdrasil/internal/worktreeui"
)

var _ worktreebackend.Settings = (*Backend)(nil)

var errSettings = errors.New("native settings unavailable or changed; reload and review again. No automatic retry")

type settingsSnapshot struct {
	owner      *Backend
	generation uint64
	inventory  worktreebackend.Inventory
	placement  worktree.PlacementObservation
	labels     worktree.PreferencesObservation
	summary    worktreebackend.SettingsSummary
}

func (s *settingsSnapshot) Summary() worktreebackend.SettingsSummary {
	if s == nil {
		return worktreebackend.SettingsSummary{}
	}
	return worktreebackend.CloneSettingsSummary(s.summary)
}

type settingsReview struct {
	owner    *Backend
	snapshot *settingsSnapshot
	service  worktreeui.PreferencesBackend
	native   worktree.PreferencesReview
	summary  worktreebackend.ReviewSummary
	used     bool
}

func (r *settingsReview) Summary() worktreebackend.ReviewSummary {
	if r == nil {
		return worktreebackend.ReviewSummary{}
	}
	return worktreebackend.CloneReviewSummary(r.summary)
}

func (b *Backend) settingsGeneration() (uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.generation, !b.applying
}

func (b *Backend) settingsCurrent(generation uint64) bool {
	g, idle := b.settingsGeneration()
	return idle && g == generation
}

func settingsSource(inv worktreebackend.Inventory, source worktreebackend.Source) bool {
	if inv.SourceDir != source.SourceDir || inv.RepoID != source.RepoID || inv.CommonDir != source.CommonDir || !token(source.Reference, 256) {
		return false
	}
	for _, c := range inv.Checkouts {
		if c.Path == source.SourceDir && c.Reference == source.Reference && c.Available && !c.Bare && !c.Prunable {
			return true
		}
	}
	return false
}

func validSettingsScope(n worktree.PreferencesSummary, source worktreebackend.Source, document string) bool {
	return n.SourceDir == source.SourceDir && n.RepoID == source.RepoID && n.CommonDir == source.CommonDir && n.Reference == source.Reference &&
		n.Document == document && path(n.StateRoot) && path(n.DocumentPath) && filepath.Dir(n.DocumentPath) == filepath.Join(n.StateRoot, source.RepoID)
}

func observedLabels(o worktree.PreferencesObservation) (worktreeui.UIPreferences, error) {
	e := o.Expected()
	if e.Absent {
		if len(o.Bytes()) != 0 || e.State.Identity != "" || len(e.State.Data) != 0 {
			return worktreeui.UIPreferences{}, errSettings
		}
		return worktreeui.DefaultUIPreferences(), nil
	}
	if e.State.Identity == "" || !bytes.Equal(e.State.Data, o.Bytes()) {
		return worktreeui.UIPreferences{}, errSettings
	}
	return worktreeui.DecodeUIPreferences(o.Bytes())
}

func (b *Backend) ReadSettings(parent context.Context, source worktreebackend.Source) (result worktreebackend.SettingsSnapshot, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			result, resultErr = nil, errSettings
		}
	}()
	service, ok := b.engine.(worktreeui.PreferencesBackend)
	generation, idle := b.settingsGeneration()
	if !ok || !idle {
		return nil, errSettings
	}
	inv, err := b.list(ctx, source.SourceDir)
	if err != nil || !settingsSource(inv, source) {
		return nil, errSettings
	}
	s := &settingsSnapshot{owner: b, generation: generation, inventory: inv, summary: worktreebackend.SettingsSummary{Source: source}}
	s.placement, err = service.ReadPlacementPreferences(ctx, source.SourceDir)
	if err == nil && validSettingsScope(s.placement.Summary(), source, "placement") {
		s.summary.Placement = worktreebackend.PlacementSetting{Ready: true, Absent: s.placement.Expected().Absent, Root: s.placement.WorktreeRoot()}
	} else {
		s.summary.Placement.Error = "Native placement preferences unavailable; existing document preserved"
	}
	s.labels, err = service.ReadPresentationPreferences(ctx, source.SourceDir)
	if err == nil && validSettingsScope(s.labels.Summary(), source, "labels") {
		var prefs worktreeui.UIPreferences
		prefs, err = observedLabels(s.labels)
		if err == nil {
			s.summary.Labels = worktreebackend.LabelSettings{Ready: true, Absent: s.labels.Expected().Absent, Values: map[string]string{}}
			for _, entry := range prefs.Entries {
				s.summary.Labels.Values[entry.CheckoutRef] = entry.Label
			}
		}
	} else {
		err = errSettings
	}
	if err != nil {
		s.summary.Labels.Error = "Native label preferences unavailable or unsupported; existing document preserved"
	}
	if !b.settingsInventory(ctx, s) {
		return nil, errSettings
	}
	return s, nil
}

func (b *Backend) settingsInventory(ctx context.Context, s *settingsSnapshot) bool {
	if !b.settingsCurrent(s.generation) || ctx.Err() != nil {
		return false
	}
	inv, err := b.list(ctx, s.summary.Source.SourceDir)
	return err == nil && reflect.DeepEqual(inv, s.inventory) && b.settingsCurrent(s.generation) && ctx.Err() == nil
}

func (b *Backend) PreparePlacement(ctx context.Context, snapshot worktreebackend.SettingsSnapshot, value string) (worktreebackend.Preparation, error) {
	return b.prepareSettings(ctx, snapshot, nil, value)
}

func (b *Backend) PrepareLabel(ctx context.Context, snapshot worktreebackend.SettingsSnapshot, selection worktreebackend.Selection, value string) (worktreebackend.Preparation, error) {
	return b.prepareSettings(ctx, snapshot, &selection, value)
}

func (b *Backend) prepareSettings(parent context.Context, snapshot worktreebackend.SettingsSnapshot, selection *worktreebackend.Selection, value string) (result worktreebackend.Preparation, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			result, resultErr = worktreebackend.Preparation{}, errSettings
		}
	}()
	s, ok := snapshot.(*settingsSnapshot)
	service, supported := b.engine.(worktreeui.PreferencesBackend)
	if !ok || s == nil || s.owner != b || !supported || !b.settingsInventory(ctx, s) {
		return result, errSettings
	}
	var native worktree.PreferencesReview
	var err error
	document, previous, checkoutDir, ref := "placement", s.summary.Placement.Root, "", ""
	var expected worktree.PreferencesSummary
	if selection == nil {
		if !s.summary.Placement.Ready || !text(value, worktree.MaxPathBytes, false) {
			return result, errSettings
		}
		expected = s.placement.Summary()
		native, err = service.ReviewPlacementPreferences(ctx, s.placement, value)
		if err != nil || !native.MatchesPlacementObservation(s.placement) || !reflect.DeepEqual(native.Expected(), s.placement.Expected()) || native.RootChoice() != value || len(native.TouchedRefs()) != 0 {
			return result, errSettings
		}
		canonical := ""
		if value != "" {
			canonical, err = worktree.CanonicalPath(value)
			if err != nil || !path(canonical) {
				return result, errSettings
			}
		}
		expected.WorktreeRoot = canonical
		value = canonical
	} else {
		source := s.summary.Source
		if !s.summary.Labels.Ready || selection.SourceDir != source.SourceDir || selection.RepoID != source.RepoID || selection.CommonDir != source.CommonDir || selection.SourceReference != source.Reference {
			return result, errSettings
		}
		found := false
		for _, c := range s.inventory.Checkouts {
			if reflect.DeepEqual(c, selection.Checkout) && c.Available && !c.Bare && !c.Prunable {
				found = true
			}
		}
		if !found {
			return result, errSettings
		}
		ref, checkoutDir = selection.Checkout.Reference, selection.Checkout.Path
		document, previous, expected = "labels", s.summary.Labels.Values[ref], s.labels.Summary()
		prefs, decodeErr := observedLabels(s.labels)
		if decodeErr != nil {
			return result, errSettings
		}
		prefs, err = worktreeui.SetUILabel(prefs, []worktree.Checkout{{Path: checkoutDir, CheckoutRef: ref, Available: true}}, ref, value)
		if err != nil {
			return result, errSettings
		}
		data, encodeErr := worktreeui.EncodeUIPreferences(prefs)
		if encodeErr != nil {
			return result, errSettings
		}
		native, err = service.ReviewPresentationPreferences(ctx, s.labels, data, []string{ref})
		if err != nil || !native.MatchesPresentationObservation(s.labels) || !reflect.DeepEqual(native.Expected(), s.labels.Expected()) || !bytes.Equal(native.ProposedBytes(), data) || !reflect.DeepEqual(native.TouchedRefs(), []string{ref}) || native.RootChoice() != "" {
			return result, errSettings
		}
	}
	if !reflect.DeepEqual(native.Summary(), expected) || !validSettingsScope(expected, s.summary.Source, document) || !b.settingsInventory(ctx, s) {
		return result, errSettings
	}
	id, err := worktree.NewOperationID()
	if err != nil {
		return result, errSettings
	}
	summary := worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{Source: s.summary.Source}, SessionKey: "settings-" + id,
		Action: "settings", Path: expected.DocumentPath, CheckoutRef: ref,
		Settings: &worktreebackend.SettingsReviewSummary{Document: document, DocumentPath: expected.DocumentPath, StateRoot: expected.StateRoot,
			InitLifecycle: expected.InitLifecycle, Previous: previous, Value: value, CheckoutDir: checkoutDir},
		Warnings: []string{"Saves one preferences document only. Labels are presentation-only; placement affects future creates only.",
			"Publication or lifecycle metadata may remain on failure. No automatic rollback, repair or retry; this reference is session-local, not a durable receipt."}}
	result.Review = &settingsReview{owner: b, snapshot: s, service: service, native: native, summary: summary}
	return result, nil
}

func (b *Backend) applySettings(parent context.Context, r *settingsReview) (out worktreebackend.Outcome, resultErr error) {
	b.mu.Lock()
	if r == nil || r.owner != b || r.used || r.snapshot == nil || r.snapshot.generation != b.generation || r.service == nil {
		b.mu.Unlock()
		return out, errSettings
	}
	if b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes {
		b.mu.Unlock()
		return out, errSettings
	}
	r.used, b.applying = true, true
	b.generation++
	b.mu.Unlock()
	out = worktreebackend.Outcome{Operation: r.summary.Operation, SessionLocal: true, SessionKey: r.summary.SessionKey, TargetPath: r.summary.Path,
		Action: "settings", Disposition: "unknown", Unconfirmed: true, ExitCode: 1,
		SettingsEffects: &worktreebackend.SettingsEffects{Document: r.summary.Settings.Document, Publication: "unconfirmed"},
		Diagnostic:      "Session-local settings outcome; publication and coordination may be unconfirmed. Inspect before retrying. No automatic rollback or retry.", Warnings: append([]string(nil), r.summary.Warnings...)}
	defer func() {
		if recover() != nil {
			out.SettingsEffects = nil
			resultErr = errors.New("native settings save failed; effects are unconfirmed")
		}
		b.mu.Lock()
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(out))
		b.applying = false
		b.mu.Unlock()
		out = worktreebackend.CloneOutcome(out)
	}()
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	raw, err := r.service.SavePreferences(ctx, r.native)
	out.Native = true
	out.SettingsEffects.NamespaceInitialized = raw.NamespaceInitialized
	switch raw.Publication {
	case worktree.NotPublished:
		out.SettingsEffects.Publication = "not_published"
	case worktree.PublishedSynced:
		out.SettingsEffects.Publication = "synced"
	}
	if err == nil && raw.Publication == worktree.PublishedSynced {
		out.Disposition, out.Unconfirmed, out.ExitCode = "succeeded", false, 0
		out.Diagnostic = "Preferences document synced. No checkout was moved or renamed; no durable operation receipt exists."
		return out, nil
	}
	// Publication alone cannot prove coordinator release, even for NotPublished.
	return out, errors.New("native settings save did not complete successfully; inspect publication and coordination before retrying")
}

func (b *Backend) projectLabels(ctx context.Context, inv *worktreebackend.Inventory, generation uint64, idle bool) {
	defer func() {
		if recover() != nil {
			inv.Labels = nil
			inv.LabelsError = "Native label preferences unavailable"
		}
	}()
	inv.LabelsError = "Native label preferences unavailable or changed; reload before using labels"
	service, ok := b.engine.(worktreeui.PreferencesBackend)
	if !ok {
		return
	}
	if !idle || !b.settingsCurrent(generation) {
		return
	}
	source := worktreebackend.Source{SourceDir: inv.SourceDir, RepoID: inv.RepoID, CommonDir: inv.CommonDir}
	for _, c := range inv.Checkouts {
		if c.Path == inv.SourceDir {
			source.Reference = c.Reference
		}
	}
	o, err := service.ReadPresentationPreferences(ctx, inv.SourceDir)
	if err != nil || !validSettingsScope(o.Summary(), source, "labels") {
		return
	}
	prefs, err := observedLabels(o)
	if err != nil {
		return
	}
	fresh, err := b.list(ctx, inv.SourceDir)
	original := *inv
	original.Labels, original.LabelsError = nil, ""
	if err != nil || !reflect.DeepEqual(fresh, original) || !b.settingsCurrent(generation) || ctx.Err() != nil {
		return
	}
	labels := map[string]string{}
	for _, c := range inv.Checkouts {
		if label := prefs.LabelFor(worktree.Checkout{CheckoutRef: c.Reference, Available: c.Available, Bare: c.Bare, Prunable: c.Prunable}); label != "" {
			labels[c.Reference] = label
		}
	}
	inv.Labels, inv.LabelsError = labels, ""
}
