// ygg-handoff-collect-helper is a developer-only read-only collect entry point.
// It is not installed, routed by ygg, or native-qualified by this executable.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"yggdrasil/internal/handoff/collecthelper"
)

const cancellationGrace = 2 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := guarded(ctx, collecthelper.MaxDuration, cancellationGrace, func(ctx context.Context) int {
		return collecthelper.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	}, func() {
		// Only this process owns these handles. The library never closes them.
		_ = os.Stdin.Close()
		_ = os.Stdout.Close()
		_ = os.Stderr.Close()
	}, func() { os.Exit(124) }, func() { os.Exit(1) })
	stop()
	os.Exit(code)
}

// Close cannot unblock every inherited blocking stdio syscall and can itself
// block. Cancellation therefore arms a short hard-exit grace BEFORE interruption.
// Both timers remain independent through worker/interrupt joins. Signal exit 1
// and budget exit 124 mean incomplete/unknown, never ACK. Termination cannot force
// a kernel task out of uninterruptible sleep. All seams are private; production
// budgets and exits are fixed, with no CLI or environment overrides.
func guarded(parent context.Context, budget, grace time.Duration, run func(context.Context) int, interrupt, budgetExpire, cancelExpire func()) int {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	expire := func() {
		if parent.Err() == context.Canceled {
			cancelExpire()
		} else {
			budgetExpire()
		}
	}
	watchdogDone := make(chan struct{})
	timer := time.AfterFunc(budget, func() {
		defer close(watchdogDone)
		cancel()
		expire()
	})
	stopped := make(chan struct{})
	interrupted := make(chan struct{})
	go func() {
		defer close(interrupted)
		select {
		case <-ctx.Done():
		case <-stopped:
		}
		if ctx.Err() == nil {
			return
		}
		graceDone := make(chan struct{})
		graceTimer := time.AfterFunc(grace, func() {
			defer close(graceDone)
			expire()
		})
		interrupt()
		<-stopped
		if !graceTimer.Stop() {
			<-graceDone
		}
	}()
	code := run(ctx)
	close(stopped)
	<-interrupted
	// Keep the hard watchdog armed through owned-I/O interruption and joining.
	expired := !timer.Stop()
	if expired {
		<-watchdogDone
	}
	if parent.Err() == context.Canceled {
		return 1
	}
	deadline, _ := ctx.Deadline()
	if expired || ctx.Err() == context.DeadlineExceeded || !time.Now().Before(deadline) {
		return 124
	}
	if ctx.Err() != nil {
		return 1
	}
	return code
}
