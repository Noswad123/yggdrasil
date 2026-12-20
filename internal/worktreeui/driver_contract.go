// Package worktreeui is a standalone terminal client of the worktree lifecycle.
// It owns interaction state, never Git, attachment or host runtime authority.
package worktreeui

import (
	"context"

	"yggdrasil/internal/worktree"
)

type Backend interface {
	Handle(context.Context, worktree.Request) worktree.Response
}

// PreferencesBackend is optional. Missing support is reported honestly; the UI
// never substitutes a filesystem-backed Engine for an injected backend.
type PreferencesBackend interface {
	ReadPlacementPreferences(context.Context, string) (worktree.PlacementObservation, error)
	ReviewPlacementPreferences(context.Context, worktree.PlacementObservation, string) (worktree.PreferencesReview, error)
	ReadPresentationPreferences(context.Context, string) (worktree.PreferencesObservation, error)
	ReviewPresentationPreferences(context.Context, worktree.PreferencesObservation, []byte, []string) (worktree.PreferencesReview, error)
	SavePreferences(context.Context, worktree.PreferencesReview) (worktree.PreferencesSaveResult, error)
}

// Driver owns terminal input/output. The controller alone calls Draw and Poll;
// Wake must be nonblocking and may be called by the one owned backend worker.
// Fini is called only after all owned workers and relays have been joined.
type Driver interface {
	Init() error
	Draw(Model) error
	Poll() (Input, error)
	Wake()
	Fini()
}

type Options struct {
	SourceDir string
	PageSize  int
}

// ExitSummary is printed only after terminal restoration. Operation is retained
// even if inspection fails or the user requested Close during an admitted apply.
// RecoveryBaseline and LastStage carry independent source/parent attribution;
// never label either with this summary's legacy SourceDir or merge their phases.
// LatestMutation is the latest admitted Apply status, including preparation or
// transport errors. It takes precedence over older retained operation/stage status.
// PreferenceOutcome is independent. LatestWasPreferences selects it for latest
// write status; only a matched native Apply completion switches that flag back.
type ExitSummary struct {
	SourceDir            string
	Operation            *worktree.Response
	RecoveryBaseline     *RecoveryBaseline
	LastStage            *StageOutcome
	LatestMutation       *StageOutcome
	PreferenceOutcome    *PreferencesOutcome
	LatestWasPreferences bool
}
