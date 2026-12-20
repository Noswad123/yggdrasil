package worktreeui

import (
	"context"
	"errors"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

type preferencesTestBackend struct {
	Backend
	readPlacement      func(context.Context, string) (worktree.PlacementObservation, error)
	readPresentation   func(context.Context, string) (worktree.PreferencesObservation, error)
	reviewPlacement    func(context.Context, worktree.PlacementObservation, string) (worktree.PreferencesReview, error)
	reviewPresentation func(context.Context, worktree.PreferencesObservation, []byte, []string) (worktree.PreferencesReview, error)
	save               func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error)
}

func (b preferencesTestBackend) ReadPlacementPreferences(ctx context.Context, source string) (worktree.PlacementObservation, error) {
	if b.readPlacement == nil {
		return worktree.PlacementObservation{}, ErrPreferencesUnavailable
	}
	return b.readPlacement(ctx, source)
}
func (b preferencesTestBackend) ReadPresentationPreferences(ctx context.Context, source string) (worktree.PreferencesObservation, error) {
	if b.readPresentation == nil {
		return worktree.PreferencesObservation{}, ErrPreferencesUnavailable
	}
	return b.readPresentation(ctx, source)
}
func (b preferencesTestBackend) ReviewPlacementPreferences(ctx context.Context, o worktree.PlacementObservation, root string) (worktree.PreferencesReview, error) {
	if b.reviewPlacement == nil {
		return worktree.PreferencesReview{}, ErrPreferencesUnavailable
	}
	return b.reviewPlacement(ctx, o, root)
}
func (b preferencesTestBackend) ReviewPresentationPreferences(ctx context.Context, o worktree.PreferencesObservation, data []byte, refs []string) (worktree.PreferencesReview, error) {
	if b.reviewPresentation == nil {
		return worktree.PreferencesReview{}, ErrPreferencesUnavailable
	}
	return b.reviewPresentation(ctx, o, data, refs)
}
func (b preferencesTestBackend) SavePreferences(ctx context.Context, r worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
	if b.save == nil {
		return worktree.PreferencesSaveResult{}, ErrPreferencesUnavailable
	}
	return b.save(ctx, r)
}

func TestSettingsWorkerOptionalServiceHasNoNativeFallback(t *testing.T) {
	nativeCalls := 0
	b := backendFunc(func(context.Context, worktree.Request) worktree.Response {
		nativeCalls++
		return worktree.Response{}
	})
	for _, kind := range []EffectKind{LoadUIPreferences, LoadSettings, ReviewPreferences, SavePreferencesEffect} {
		c := executePreferences(context.Background(), b, Effect{Kind: kind, SourceDir: "/not-a-real-source"})
		if !errors.Is(c.Err, ErrPreferencesUnavailable) || nativeCalls != 0 {
			t.Fatal("optional service fell back to lifecycle requests or real filesystem")
		}
		if _, err := PrepareEffect(c.Effect); err == nil {
			t.Fatal("preferences became a fictional lifecycle plan/request")
		}
	}
}

func TestSettingsWorkerCombinedReadBudgetAndZeroAuthorityRefusal(t *testing.T) {
	var deadline time.Time
	reads, writes, reviews := 0, 0, 0
	backend := preferencesTestBackend{
		readPlacement: func(ctx context.Context, source string) (worktree.PlacementObservation, error) {
			reads++
			var ok bool
			deadline, ok = ctx.Deadline()
			if !ok || time.Until(deadline) > 10*time.Second || source != "/committed" {
				t.Error("settings read is not bounded/source-bound")
			}
			return worktree.PlacementObservation{}, nil
		},
		readPresentation: func(ctx context.Context, source string) (worktree.PreferencesObservation, error) {
			reads++
			got, ok := ctx.Deadline()
			if !ok || !got.Equal(deadline) || source != "/committed" {
				t.Error("read documents did not share one combined budget")
			}
			return worktree.PreferencesObservation{}, nil
		},
		reviewPlacement: func(context.Context, worktree.PlacementObservation, string) (worktree.PreferencesReview, error) {
			reviews++
			return worktree.PreferencesReview{}, nil
		},
		save: func(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
			writes++
			return worktree.PreferencesSaveResult{}, nil
		},
	}
	c := executePreferences(context.Background(), backend, Effect{Kind: LoadSettings, SourceDir: "/committed"})
	if reads != 2 || c.Settings.Placement != nil || c.Settings.Presentation != nil || c.Settings.PlacementError == "" || c.Settings.PresentationError == "" || c.Settings.UIPreferences.Version != 0 {
		t.Fatal("zero opaque observations silently became absent defaults")
	}
	e := Effect{Kind: ReviewPreferences, SourceDir: "/committed", SourceGeneration: 1, Settings: &SettingsEffect{DocumentKind: PlacementPreferences,
		Draft: SettingsDraft{SourceDir: "/committed", SourceGeneration: 1, PlacementReady: true}}}
	c = executePreferences(context.Background(), backend, e)
	if c.Err == nil || reviews != 0 {
		t.Fatal("nil observation delegated a review")
	}
	e.Kind = SavePreferencesEffect
	e.Settings.Frozen = &FrozenPrefsReview{}
	c = executePreferences(context.Background(), backend, e)
	if c.Err == nil || writes != 0 {
		t.Fatal("zero review delegated a Save")
	}
}

func TestSettingsWorkerUsesOwnedMailboxAndPublishesBeforeWake(t *testing.T) {
	d := newFakeDriver()
	jobs, results, done := make(chan Effect, 1), make(chan Completion, 1), make(chan struct{})
	// Only one job is submitted; cleanup always joins before terminal finalization.
	t.Cleanup(func() { close(jobs); waitTest(t, done); d.Fini() })
	backend := preferencesTestBackend{readPresentation: func(context.Context, string) (worktree.PreferencesObservation, error) {
		return worktree.PreferencesObservation{}, errors.New("blocked document")
	}}
	d.Wake() // A coalesced/full wake cannot block completion publication.
	go worker(context.Background(), backend, d, jobs, results, done)
	e := Effect{Kind: LoadUIPreferences, CallID: 19, SourceDir: "/committed"}
	jobs <- e
	c := waitTest(t, results)
	if c.Effect.CallID != e.CallID || c.Settings == nil || c.Settings.PresentationError != "blocked document" || c.Effect.OperationID != "" {
		t.Fatal("preferences worker lost correlation or allocated lifecycle identity")
	}
}
