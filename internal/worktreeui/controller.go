package worktreeui

import (
	"context"
	"errors"
)

// Run owns terminal calls, one persistent worker and one cancellation relay.
// Ordinary Close and driver failure do not cancel an admitted backend context.
// Cancellation is cooperative: even a backend ignoring it is joined before Fini.
// Semantic Interrupt returns context.Canceled even when ctx itself is still live.
func Run(ctx context.Context, driver Driver, backend Backend, options Options) (summary ExitSummary, runErr error) {
	if driver == nil || backend == nil {
		return summary, errors.New("UI driver and backend are required")
	}
	if err := driver.Init(); err != nil {
		return summary, err
	}
	workCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	jobs := make(chan Effect, 1)
	results := make(chan Completion, 1)
	workerDone := make(chan struct{})
	relayStop := make(chan struct{})
	relayDone := make(chan struct{})
	go worker(workCtx, backend, driver, jobs, results, workerDone)
	go func() {
		defer close(relayDone)
		select {
		case <-ctx.Done():
			cancel()
			driver.Wake()
		case <-relayStop:
		}
	}()
	defer func() {
		close(jobs)
		<-workerDone
		close(relayStop)
		<-relayDone
		cancel()
		driver.Fini()
	}()
	m := NewModel(options)
	_, m.PreferencesAvailable = backend.(PreferencesBackend)
	m, effects := Start(m)
	admit := func(effects []Effect) {
		for _, e := range effects {
			if e.Kind == CancelWork {
				cancel()
				continue
			}
			// Cancellation can race with Poll or a completion that starts the
			// initial page. Retire the not-yet-admitted effect, not a real job.
			if err := ctx.Err(); err != nil {
				cancel()
				m.Busy, m.Pending = false, nil
				m.Closing, m.Cancelled = true, true
				if runErr == nil {
					runErr = err
				}
				continue
			}
			// Busy is set by the reducer before publishing. No second job is queued.
			jobs <- e
		}
	}
	admit(effects)
	terminalFailed := false
	for {
		if ctx.Err() != nil && !m.Cancelled {
			m, effects = Update(m, Input{Kind: Interrupt})
			admit(effects)
			if runErr == nil {
				runErr = ctx.Err()
			}
		}
		// Always drain before drawing/polling. Wake may be coalesced by the driver.
		select {
		case c := <-results:
			m, effects = Complete(m, c)
			admit(effects)
		default:
		}
		if m.Closing && !m.Busy {
			source := m.SourceDir
			if m.Operation != nil {
				source = m.OperationSourceDir
			}
			return ExitSummary{SourceDir: source, Operation: m.Operation, RecoveryBaseline: m.RecoveryBaseline, LastStage: m.LastStage, LatestMutation: m.LatestMutation,
				PreferenceOutcome: m.PreferenceOutcome, LatestWasPreferences: m.LatestWasPreferences}, runErr
		}
		if terminalFailed {
			c := <-results
			m, effects = Complete(m, c)
			admit(effects)
			continue
		}
		if err := driver.Draw(clone(m)); err != nil {
			runErr = err
			terminalFailed = true
			m, _ = Update(m, Input{Kind: Close})
			continue
		}
		// A completion during Draw must also be drained before entering Poll.
		select {
		case c := <-results:
			m, effects = Complete(m, c)
			admit(effects)
			continue
		default:
		}
		input, err := driver.Poll()
		if err != nil {
			runErr = err
			terminalFailed = true
			m, _ = Update(m, Input{Kind: Close})
			continue
		}
		if input.Kind == Interrupt && runErr == nil {
			runErr = context.Canceled
		}
		m, effects = Update(m, input)
		admit(effects)
	}
}
