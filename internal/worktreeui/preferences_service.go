package worktreeui

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

var ErrPreferencesUnavailable = errors.New("preferences service unavailable for this backend")

func preferencesEffect(kind EffectKind) bool {
	return kind == LoadUIPreferences || kind == LoadSettings || kind == ReviewPreferences || kind == SavePreferencesEffect
}

// Explicitly restore immutable opaque capabilities after the data-only JSON
// clone. Never reconstruct authority from public metadata or a zero observation.
func restoreSettingsDraft(dst *SettingsDraft, src SettingsDraft) {
	if src.Placement != nil {
		v := *src.Placement
		dst.Placement = &v
	}
	if src.Presentation != nil {
		v := *src.Presentation
		dst.Presentation = &v
	}
}

func restoreFrozenPreferences(dst, src *FrozenPrefsReview) {
	if dst != nil && src != nil {
		dst.Review = src.Review
	}
}

func restoreSettingsEffect(dst, src *SettingsEffect) {
	if dst != nil && src != nil {
		restoreSettingsDraft(&dst.Draft, src.Draft)
		restoreFrozenPreferences(dst.Frozen, src.Frozen)
	}
}

func restoreSettingsResult(dst, src *SettingsResult) {
	if dst != nil && src != nil {
		if src.Placement != nil {
			v := *src.Placement
			dst.Placement = &v
		}
		if src.Presentation != nil {
			v := *src.Presentation
			dst.Presentation = &v
		}
		restoreFrozenPreferences(dst.Frozen, src.Frozen)
	}
}

func restorePreferenceOutcome(dst, src *PreferencesOutcome) {
	if dst != nil && src != nil {
		dst.Err = src.Err
	}
}

func validPreferencesExpected(e worktree.PreferencesExpected) bool {
	if e.Absent {
		return e.State.Identity == "" && len(e.State.Data) == 0
	}
	return e.State.Identity != "" && len(e.State.Data) > 0
}

func observedUIPreferences(o worktree.PreferencesObservation) (UIPreferences, error) {
	expected := o.Expected()
	if !validPreferencesExpected(expected) {
		return UIPreferences{}, errors.New("missing physical preferences observation")
	}
	if expected.Absent {
		if len(o.Bytes()) != 0 {
			return UIPreferences{}, errors.New("absent preferences observation contains data")
		}
		return DefaultUIPreferences(), nil
	}
	if !bytes.Equal(expected.State.Data, o.Bytes()) {
		return UIPreferences{}, errors.New("preferences observation bytes disagree")
	}
	return DecodeUIPreferences(o.Bytes())
}

func settingsPresentationProposal(d SettingsDraft) ([]byte, error) {
	if !d.PresentationReady || d.Presentation == nil || len(d.TouchedRefs) == 0 {
		return nil, errors.New("reload and edit presentation preferences before review")
	}
	original, err := observedUIPreferences(*d.Presentation)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, ref := range d.TouchedRefs {
		if seen[ref] || !editableUIRef(d.NativePage.Items, ref) {
			return nil, errors.New("presentation target is no longer eligible")
		}
		seen[ref] = true
	}
	oldEntries, newEntries := map[string]string{}, map[string]string{}
	for _, entry := range original.Entries {
		oldEntries[entry.CheckoutRef] = entry.Label
	}
	for _, entry := range d.UIPreferences.Entries {
		newEntries[entry.CheckoutRef] = entry.Label
	}
	for ref, label := range oldEntries {
		if next, ok := newEntries[ref]; (!ok || next != label) && !seen[ref] {
			return nil, errors.New("presentation draft changes an untouched entry")
		}
	}
	for ref, label := range newEntries {
		if old, ok := oldEntries[ref]; (!ok || old != label) && !seen[ref] {
			return nil, errors.New("presentation draft changes an untouched entry")
		}
	}
	untouched := func(order []string) []string {
		refs := []string{}
		for _, ref := range order {
			if !seen[ref] {
				refs = append(refs, ref)
			}
		}
		return refs
	}
	if !reflect.DeepEqual(untouched(original.Order), untouched(d.UIPreferences.Order)) {
		return nil, errors.New("presentation draft changes untouched order")
	}
	return EncodeUIPreferences(d.UIPreferences)
}

// frozenPreferences validates backend output against the exact admitted choices
// and original observed metadata before it may become a Save control.
func frozenPreferences(e Effect, review worktree.PreferencesReview) (FrozenPrefsReview, error) {
	conflict := errors.New("preferences review does not match the admitted draft")
	if e.Settings == nil {
		return FrozenPrefsReview{}, conflict
	}
	d := e.Settings.Draft
	if d.SourceDir != e.SourceDir || d.SourceGeneration != e.SourceGeneration {
		return FrozenPrefsReview{}, conflict
	}
	f := FrozenPrefsReview{SourceDir: e.SourceDir, SourceGeneration: e.SourceGeneration, DraftRevision: e.FormRevision,
		SelectedRef: d.SelectedRef, DocumentKind: e.Settings.DocumentKind, Expected: review.Expected(),
		ProposedBytes: review.ProposedBytes(), TouchedRefs: review.TouchedRefs(), RootChoice: review.RootChoice(), Review: review}
	if !validPreferencesExpected(f.Expected) || len(f.ProposedBytes) == 0 {
		return FrozenPrefsReview{}, conflict
	}
	switch f.DocumentKind {
	case PlacementPreferences:
		if !d.PlacementReady || d.Placement == nil || !review.MatchesPlacementObservation(*d.Placement) || !reflect.DeepEqual(d.Placement.Expected(), f.Expected) || f.RootChoice != d.Root || len(f.TouchedRefs) != 0 {
			return FrozenPrefsReview{}, conflict
		}
		var proposed struct {
			Version      int     `json:"version"`
			WorktreeRoot *string `json:"worktree_root"`
		}
		if len(f.ProposedBytes) > MaxUIPreferencesBytes || strictjson.Decode(f.ProposedBytes, &proposed) != nil || proposed.Version != 1 {
			return FrozenPrefsReview{}, conflict
		}
		if proposed.WorktreeRoot != nil {
			f.WorktreeRoot = *proposed.WorktreeRoot
			if f.WorktreeRoot == "" || len(f.WorktreeRoot) > worktree.MaxPathBytes || !filepath.IsAbs(f.WorktreeRoot) {
				return FrozenPrefsReview{}, conflict
			}
		}
		if (d.Root == "") != (f.WorktreeRoot == "") {
			return FrozenPrefsReview{}, conflict
		}
	case PresentationPreferences:
		data, err := settingsPresentationProposal(d)
		if err != nil || !review.MatchesPresentationObservation(*d.Presentation) || !reflect.DeepEqual(d.Presentation.Expected(), f.Expected) || !bytes.Equal(data, f.ProposedBytes) || !reflect.DeepEqual(d.TouchedRefs, f.TouchedRefs) || f.RootChoice != "" {
			return FrozenPrefsReview{}, conflict
		}
	default:
		return FrozenPrefsReview{}, conflict
	}
	return f, nil
}

func validFrozenPreferences(e Effect) bool {
	if e.Settings == nil || e.Settings.Frozen == nil {
		return false
	}
	f := e.Settings.Frozen
	actual, err := frozenPreferences(e, f.Review)
	return err == nil && reflect.DeepEqual(actual, *f)
}

// executePreferences is called only by the existing single owned worker. The
// combined settings read has one budget, not a new goroutine or hidden Engine.
func executePreferences(ctx context.Context, backend Backend, e Effect) Completion {
	c := Completion{Effect: e, Settings: &SettingsResult{}}
	service, ok := backend.(PreferencesBackend)
	if !ok {
		c.Err = ErrPreferencesUnavailable
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch e.Kind {
	case LoadSettings, LoadUIPreferences:
		if e.Kind == LoadSettings {
			o, err := service.ReadPlacementPreferences(ctx, e.SourceDir)
			if err == nil && !validPreferencesExpected(o.Expected()) {
				err = errors.New("missing physical placement observation")
			}
			if err != nil {
				c.Settings.PlacementError = err.Error()
			} else {
				c.Settings.Placement = &o
			}
		}
		o, err := service.ReadPresentationPreferences(ctx, e.SourceDir)
		if err == nil {
			c.Settings.UIPreferences, err = observedUIPreferences(o)
		}
		if err != nil {
			c.Settings.PresentationError = err.Error()
		} else {
			c.Settings.Presentation = &o
		}
	case ReviewPreferences:
		if e.Settings == nil || e.Settings.Draft.SourceDir != e.SourceDir || e.Settings.Draft.SourceGeneration != e.SourceGeneration {
			c.Err = errors.New("settings review has no bound draft")
			break
		}
		d := e.Settings.Draft
		var review worktree.PreferencesReview
		switch e.Settings.DocumentKind {
		case PlacementPreferences:
			if !d.PlacementReady || d.Placement == nil || !validPreferencesExpected(d.Placement.Expected()) {
				c.Err = errors.New("reload placement preferences before review")
				break
			}
			review, c.Err = service.ReviewPlacementPreferences(ctx, *d.Placement, d.Root)
		case PresentationPreferences:
			var data []byte
			data, c.Err = settingsPresentationProposal(d)
			if c.Err == nil {
				review, c.Err = service.ReviewPresentationPreferences(ctx, *d.Presentation, data, append([]string(nil), d.TouchedRefs...))
			}
		default:
			c.Err = errors.New("unknown preferences document")
		}
		if c.Err == nil {
			var f FrozenPrefsReview
			f, c.Err = frozenPreferences(e, review)
			if c.Err == nil {
				c.Settings.Frozen = &f
			}
		}
	case SavePreferencesEffect:
		if !validFrozenPreferences(e) {
			c.Err = errors.New("Save requires the exact immutable preferences review")
			break
		}
		c.Settings.SaveResult, c.Err = service.SavePreferences(ctx, e.Settings.Frozen.Review)
	default:
		c.Err = errors.New("unsupported preferences effect")
	}
	if e.Kind != SavePreferencesEffect && c.Err == nil && ctx.Err() != nil {
		c.Err = ctx.Err()
	}
	return c
}
