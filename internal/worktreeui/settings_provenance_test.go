//go:build linux || darwin

package worktreeui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/worktree"
)

func TestSettingsPlacementReviewRequiresOriginalOpaqueObservation(t *testing.T) {
	base, repoA, engine := ownedFixture(t)
	ctx := settingsContext(t)
	repoB := filepath.Join(base, "source-b")
	if err := os.Mkdir(repoB, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, repoB, "init", "-b", "main")
	fixtureGit(t, repoB, "config", "core.hooksPath", os.DevNull)
	fixtureGit(t, repoB, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "second preferences source")
	m := settingsStart(t, ctx, engine, repoA)
	m = settingsClick(t, ctx, engine, m, ActionSettings)
	m, effects := click(m, ReviewPlacement)
	e := effects[0]
	original := executePreferences(ctx, engine, e)
	if original.Err != nil || original.Settings.Frozen == nil {
		t.Fatal("original review", original.Err)
	}
	observationB, err := engine.ReadPlacementPreferences(ctx, repoB)
	if err != nil {
		t.Fatal(err)
	}
	reviewB, err := engine.ReviewPlacementPreferences(ctx, observationB, m.Settings.Root)
	if err != nil {
		t.Fatal(err)
	}
	freshA, err := engine.ReadPlacementPreferences(ctx, repoA)
	if err != nil {
		t.Fatal(err)
	}
	reviewFreshA, err := engine.ReviewPlacementPreferences(ctx, freshA, m.Settings.Root)
	if err != nil {
		t.Fatal(err)
	}
	// The generic backend UI boundary accepts this version-only document, so
	// wrong-kind and placement reviews have exactly identical public metadata.
	wrongKind, err := engine.ReviewPresentationPreferences(ctx, *m.Settings.Presentation, original.Settings.Frozen.ProposedBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	reviewed, _ := Complete(m, original)
	_, saveEffects := click(reviewed, SavePreferences)
	if len(saveEffects) != 1 {
		t.Fatal("original immutable capability could not admit Save")
	}
	for _, test := range []struct {
		name   string
		review worktree.PreferencesReview
		accept bool
	}{
		{"original value copy", original.Settings.Frozen.Review, true},
		{"other absent repository", reviewB, false},
		{"equivalent fresh read", reviewFreshA, false},
		{"wrong document kind", wrongKind, false},
		{"zero review", worktree.PreferencesReview{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.name != "zero review" && (!reflect.DeepEqual(test.review.Expected(), original.Settings.Frozen.Expected) || !bytes.Equal(test.review.ProposedBytes(), original.Settings.Frozen.ProposedBytes) || test.review.RootChoice() != original.Settings.Frozen.RootChoice) {
				t.Fatal("fixture does not have identical public expected metadata/proposal/root choice")
			}
			saves := 0
			backend := preferencesTestBackend{Backend: engine,
				reviewPlacement: func(context.Context, worktree.PlacementObservation, string) (worktree.PreferencesReview, error) {
					return test.review, nil
				},
				save: func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
					saves++
					return worktree.PreferencesSaveResult{}, errors.New("unexpected Save")
				},
			}
			completion := executePreferences(ctx, backend, clone(e))
			if test.accept {
				if completion.Err != nil || completion.Settings.Frozen == nil || !completion.Settings.Frozen.Review.MatchesPlacementObservation(*completion.Effect.Settings.Draft.Placement) || !validFrozenPreferences(clone(saveEffects[0])) {
					t.Fatal("legitimate cloned observation/review lost original scope pointer", completion.Err)
				}
				return
			}
			if completion.Err == nil || completion.Settings.Frozen != nil {
				t.Fatal("worker exposed Save for an unrelated opaque review")
			}
			next, extra := Complete(m, completion)
			if len(extra) != 0 || next.FrozenPreferences != nil {
				t.Fatal("rejected worker review exposed Save")
			}
			// Check reducer revalidation and worker Save validation independently
			// of the worker's initial review rejection.
			forged := clone(original)
			forged.Settings.Frozen.Review = test.review
			next, _ = Complete(m, forged)
			if next.FrozenPreferences != nil {
				t.Fatal("forged completion bypassed original-observation binding")
			}
			if _, save := click(next, SavePreferences); len(save) != 0 {
				t.Fatal("unrelated review admitted Save")
			}
			forgedSave := clone(saveEffects[0])
			forgedSave.Settings.Frozen.Review = test.review
			if c := executePreferences(ctx, backend, forgedSave); c.Err == nil || saves != 0 {
				t.Fatal("Save delegated unrelated opaque authority to backend")
			}
		})
	}
	zeroObservation := clone(e)
	zeroObservation.Settings.Draft.Placement = &worktree.PlacementObservation{}
	if _, err := frozenPreferences(zeroObservation, original.Settings.Frozen.Review); err == nil {
		t.Fatal("zero original observation matched a real review")
	}
	settingsAbsent(t, engine.StateRoot, engine.DataRoot)
}

func TestSettingsPresentationReviewRequiresOriginalOpaqueObservation(t *testing.T) {
	_, repo, engine := ownedFixture(t)
	ctx := settingsContext(t)
	m := settingsStart(t, ctx, engine, repo)
	m = settingsClick(t, ctx, engine, m, ActionLabel)
	m = settingsEdit(m, LabelField, "scope-bound label")
	m, effects := click(m, ReviewPresentation)
	e := effects[0]
	original := executePreferences(ctx, engine, e)
	if original.Err != nil || original.Settings.Frozen == nil {
		t.Fatal("original review", original.Err)
	}
	fresh, err := engine.ReadPresentationPreferences(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	reviewFresh, err := engine.ReviewPresentationPreferences(ctx, fresh, original.Settings.Frozen.ProposedBytes, e.Settings.Draft.TouchedRefs)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reviewFresh.Expected(), original.Settings.Frozen.Expected) || !bytes.Equal(reviewFresh.ProposedBytes(), original.Settings.Frozen.ProposedBytes) || !reflect.DeepEqual(reviewFresh.TouchedRefs(), original.Settings.Frozen.TouchedRefs) {
		t.Fatal("fresh-read fixture has different public metadata")
	}
	wrongKind, err := engine.ReviewPlacementPreferences(ctx, *m.Settings.Placement, "")
	if err != nil {
		t.Fatal(err)
	}
	reviewed, _ := Complete(m, original)
	_, saveEffects := click(reviewed, SavePreferences)
	if len(saveEffects) != 1 {
		t.Fatal("original presentation review could not admit Save")
	}
	for _, test := range []struct {
		name   string
		review worktree.PreferencesReview
		accept bool
	}{
		{"original value copy", original.Settings.Frozen.Review, true},
		{"equivalent fresh read", reviewFresh, false},
		{"wrong document kind", wrongKind, false},
		{"zero review", worktree.PreferencesReview{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			saves := 0
			backend := preferencesTestBackend{Backend: engine,
				reviewPresentation: func(context.Context, worktree.PreferencesObservation, []byte, []string) (worktree.PreferencesReview, error) {
					return test.review, nil
				},
				save: func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
					saves++
					return worktree.PreferencesSaveResult{}, errors.New("unexpected Save")
				},
			}
			completion := executePreferences(ctx, backend, clone(e))
			if test.accept {
				if completion.Err != nil || completion.Settings.Frozen == nil || !completion.Settings.Frozen.Review.MatchesPresentationObservation(*completion.Effect.Settings.Draft.Presentation) || !validFrozenPreferences(clone(saveEffects[0])) {
					t.Fatal("legitimate cloned presentation scope lost", completion.Err)
				}
				return
			}
			if completion.Err == nil || completion.Settings.Frozen != nil {
				t.Fatal("worker exposed unrelated presentation review")
			}
			forged := clone(original)
			forged.Settings.Frozen.Review = test.review
			next, _ := Complete(m, forged)
			if next.FrozenPreferences != nil {
				t.Fatal("reducer accepted unrelated presentation review")
			}
			forgedSave := clone(saveEffects[0])
			forgedSave.Settings.Frozen.Review = test.review
			if c := executePreferences(ctx, backend, forgedSave); c.Err == nil || saves != 0 {
				t.Fatal("Save delegated unrelated presentation authority")
			}
		})
	}
	zeroObservation := clone(e)
	zeroObservation.Settings.Draft.Presentation = &worktree.PreferencesObservation{}
	if _, err := frozenPreferences(zeroObservation, original.Settings.Frozen.Review); err == nil {
		t.Fatal("zero original presentation observation matched a real review")
	}
	settingsAbsent(t, engine.StateRoot, engine.DataRoot)
}
