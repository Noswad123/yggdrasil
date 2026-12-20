//go:build linux || darwin

package worktreeui

import (
	"context"
	"errors"
	"testing"

	"yggdrasil/internal/worktree"
)

func TestSettingsControllerJoinsSaveBeforeFiniAndRetainsUncertainOutcome(t *testing.T) {
	for _, mode := range []string{"close", "interrupt", "draw_failure", "poll_failure"} {
		t.Run(mode, func(t *testing.T) {
			_, repo, engine := ownedFixture(t)
			d := newFakeDriver()
			ctx, cancel := context.WithCancel(context.Background())
			release := make(chan struct{})
			unblock := cleanupController(t, d, cancel, release)
			entered := make(chan context.Context, 1)
			exited := make(chan struct{})
			closingObserved := make(chan struct{}, 1)
			failure := errors.New("terminal failed during preferences Save")
			saveError := errors.New("publication remains unconfirmed")
			backend := preferencesTestBackend{
				Backend:            engine,
				readPlacement:      engine.ReadPlacementPreferences,
				readPresentation:   engine.ReadPresentationPreferences,
				reviewPlacement:    engine.ReviewPlacementPreferences,
				reviewPresentation: engine.ReviewPresentationPreferences,
				save: func(ctx context.Context, _ worktree.PreferencesReview) (worktree.PreferencesSaveResult, error) {
					entered <- ctx
					<-release // Even cancellation cannot let Fini race this worker.
					close(exited)
					return worktree.PreferencesSaveResult{Publication: worktree.PublishedUnconfirmed, NamespaceInitialized: true}, saveError
				},
			}
			step := 0
			d.draw = func(m Model) error {
				if m.Closing {
					select {
					case closingObserved <- struct{}{}:
					default:
					}
				}
				switch {
				case step == 0 && m.Screen == Inventory && !m.Busy && m.RepositorySource != "":
					if !m.PreferencesAvailable {
						t.Error("Run did not autodetect optional preferences service")
					}
					step++
					d.inputs <- Input{Kind: ClickAction, Action: ActionSettings}
				case step == 1 && m.Screen == ScreenSettingsForm && !m.Busy:
					step++
					d.inputs <- Input{Kind: ClickAction, Action: ReviewPlacement}
				case step == 2 && m.Screen == SettingsReview && !m.Busy:
					step++
					d.inputs <- Input{Kind: ClickAction, Action: SavePreferences}
				case step == 3 && m.Busy && m.Pending != nil && m.Pending.Kind == SavePreferencesEffect:
					step++
					if mode == "draw_failure" {
						closingObserved <- struct{}{}
						return failure
					}
					if mode == "poll_failure" {
						d.pollError, d.pollFailed = failure, closingObserved
						return nil
					}
					kind := Close
					if mode == "interrupt" {
						kind = Interrupt
					}
					d.inputs <- Input{Kind: kind}
				}
				return nil
			}
			type runResult struct {
				summary ExitSummary
				err     error
			}
			done := make(chan runResult, 1)
			go func() {
				summary, err := Run(ctx, d, backend, Options{SourceDir: repo})
				done <- runResult{summary, err}
			}()
			saveCtx := waitTest(t, entered)
			waitTest(t, closingObserved)
			if mode == "interrupt" {
				waitTest(t, saveCtx.Done())
			} else if err := saveCtx.Err(); err != nil {
				t.Fatal("ordinary close/terminal failure cancelled admitted Save", err)
			}
			select {
			case <-d.finalized:
				t.Fatal("Fini ran before Save joined")
			default:
			}
			select {
			case <-done:
				t.Fatal("Run returned before admitted Save joined")
			default:
			}
			unblock()
			result := waitTest(t, done)
			waitTest(t, exited)
			waitTest(t, d.finalized)
			if mode == "close" && result.err != nil || mode == "interrupt" && !errors.Is(result.err, context.Canceled) || (mode == "draw_failure" || mode == "poll_failure") && !errors.Is(result.err, failure) {
				t.Fatal("wrong terminal exit status", result.err)
			}
			o := result.summary.PreferenceOutcome
			if o == nil || !errors.Is(o.Err, saveError) || o.SourceDir != repo || o.DocumentKind != PlacementPreferences || o.CallID == 0 || o.Result.Publication != worktree.PublishedUnconfirmed || !o.Result.NamespaceInitialized || !result.summary.LatestWasPreferences {
				t.Fatal("exact admitted Save outcome lost on shutdown", result.summary)
			}
			d.mu.Lock()
			late := d.lateWake
			d.mu.Unlock()
			if late {
				t.Fatal("preferences worker woke finalized driver")
			}
		})
	}
}
