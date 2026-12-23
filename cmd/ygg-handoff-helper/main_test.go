package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"yggdrasil/internal/handoff/helper"
)

// os/exec exists only in this test file, never the helper's production closure.
// The child is this owned Go test executable; no Git/SSH/application is invoked.
func TestWatchdogTerminatesBlockedProcess(t *testing.T) {
	if mode := os.Getenv("YGG_HELPER_OWNED_WATCHDOG_TEST"); mode == "stdin" || mode == "stdout" {
		code := guarded(100*time.Millisecond, func(context.Context) int {
			if mode == "stdin" {
				var one [1]byte
				_, _ = os.Stdin.Read(one[:])
			} else {
				_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 2<<20))
			}
			return 9
		}, func() { os.Exit(124) })
		os.Exit(code)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"stdin", "stdout"} {
		t.Run(mode, func(t *testing.T) {
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			defer write.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestWatchdogTerminatesBlockedProcess$")
			cmd.Env = append(os.Environ(), "YGG_HELPER_OWNED_WATCHDOG_TEST="+mode)
			cmd.WaitDelay = time.Second
			var diagnostics bytes.Buffer
			cmd.Stderr = &diagnostics
			if mode == "stdin" {
				cmd.Stdin = read
				cmd.Stdout = io.Discard
			} else {
				cmd.Stdout = write
			}
			err = cmd.Run()
			exit, ok := err.(*exec.ExitError)
			if ctx.Err() != nil || !ok || exit.ExitCode() != 124 {
				t.Fatalf("watchdog process %s: exit=%v context=%v diagnostics=%q", mode, err, ctx.Err(), diagnostics.String())
			}
		})
	}
}

type controlledReader struct {
	entered chan struct{}
	release chan struct{}
}

func (r *controlledReader) Read([]byte) (int, error) {
	close(r.entered)
	<-r.release
	return 0, io.EOF
}

func TestGuardedWatchdogReleasesBlockedWork(t *testing.T) {
	if helper.AttemptTimeout != 15*time.Minute {
		t.Fatal("production attempt budget changed")
	}
	for _, mode := range []string{"reader", "callback"} {
		t.Run(mode, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			expired := make(chan struct{})
			done := make(chan int, 1)
			var unblock sync.Once
			var workContext context.Context
			reader := &controlledReader{entered: entered, release: release}
			// The outer deadline is a test safety net, not the watchdog budget.
			outer := time.NewTimer(time.Second)
			defer outer.Stop()
			go func() {
				done <- guarded(20*time.Millisecond, func(ctx context.Context) int {
					workContext = ctx
					if mode == "reader" {
						var one [1]byte
						_, _ = reader.Read(one[:])
					} else {
						close(entered)
						<-release
					}
					return 37
				}, func() {
					// Do not let scheduler delay expire the budget before work enters.
					<-entered
					unblock.Do(func() { close(release) })
					close(expired)
				})
			}()
			var code int
			select {
			case code = <-done:
			case <-outer.C:
				unblock.Do(func() { close(release) })
				// Always join owned work, including on assertion failure.
				<-done
				t.Fatal("watchdog did not release blocked work within one second")
			}
			// AfterFunc callbacks run separately; join the expiry callback as well.
			select {
			case <-expired:
			case <-outer.C:
				t.Fatal("watchdog callback did not finish within one second")
			}
			if code != 37 || workContext == nil || workContext.Err() == nil {
				t.Fatalf("guarded result=%d context=%v", code, workContext)
			}
		})
	}
}

func TestGuardedNormalReturnCancelsContextAndStopsWatchdog(t *testing.T) {
	const budget = 20 * time.Millisecond
	expired := make(chan struct{}, 1)
	var workContext context.Context
	code := guarded(budget, func(ctx context.Context) int {
		workContext = ctx
		if ctx.Err() != nil {
			t.Fatal("work context already canceled")
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > budget {
			t.Fatal("work context lacks the private budget")
		}
		return 23
	}, func() { expired <- struct{}{} })
	if code != 23 || workContext == nil || workContext.Err() != context.Canceled {
		t.Fatalf("normal result=%d context=%v", code, workContext)
	}
	// Observe beyond the stopped timer's budget without invoking main or os.Exit.
	settled := time.NewTimer(3 * budget)
	defer settled.Stop()
	select {
	case <-expired:
		t.Fatal("watchdog expired after normal work returned")
	case <-settled.C:
	}
}
