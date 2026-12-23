package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"yggdrasil/internal/handoff/collecthelper"
)

func TestGuardNormalReturnStopsWatchdog(t *testing.T) {
	if collecthelper.MaxDuration != 15*time.Minute || cancellationGrace != 2*time.Second {
		t.Fatal("production process budget changed")
	}
	const budget = 50 * time.Millisecond
	expired := make(chan struct{}, 1)
	cancelExpired := make(chan struct{}, 1)
	interrupted := make(chan struct{}, 1)
	var workContext context.Context
	code := guarded(context.Background(), budget, 20*time.Millisecond, func(ctx context.Context) int {
		workContext = ctx
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > budget || ctx.Err() != nil {
			t.Error("missing private test budget")
		}
		return 23
	}, func() { interrupted <- struct{}{} }, func() { expired <- struct{}{} }, func() { cancelExpired <- struct{}{} })
	if code != 23 || workContext == nil || workContext.Err() != context.Canceled {
		t.Fatalf("code=%d context=%v", code, workContext)
	}
	timer := time.NewTimer(3 * budget)
	defer timer.Stop()
	select {
	case <-expired:
		t.Fatal("watchdog outlived normal return")
	case <-interrupted:
		t.Fatal("normal return interrupted borrowed/test handles")
	case <-cancelExpired:
		t.Fatal("normal deferred context cancellation armed grace expiry")
	case <-timer.C:
	}
}

// io.Pipe is owned by each test case. No test closes the test runner's stdio.
func TestGuardCancellationClosesOwnedBlockedIO(t *testing.T) {
	for _, mode := range []string{"input", "output"} {
		t.Run(mode, func(t *testing.T) {
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan struct{})
			done := make(chan int, 1)
			interrupted := make(chan struct{})
			go func() {
				done <- guarded(parent, time.Second, 100*time.Millisecond, func(context.Context) int {
					close(entered)
					if mode == "input" {
						_, _ = r.Read(make([]byte, 1))
					} else {
						_, _ = w.Write([]byte("owned-test-output"))
					}
					return 0
				}, func() {
					_ = r.Close()
					_ = w.Close()
					close(interrupted)
				}, func() { t.Error("hard watchdog fired on cooperative cancellation") }, func() { t.Error("grace expired on cooperative cancellation") })
			}()
			<-entered
			cancel()
			outer := time.NewTimer(2 * time.Second)
			defer outer.Stop()
			select {
			case code := <-done:
				if code == 0 || code == 124 {
					t.Fatalf("cancellation code=%d", code)
				}
			case <-outer.C:
				_ = r.Close()
				_ = w.Close()
				<-done
				t.Fatal("cancellation failed to unblock owned pipe")
			}
			select {
			case <-interrupted:
			default:
				t.Fatal("interrupt callback not joined")
			}
		})
	}
}

func TestGuardHardExpiryJoinsCallbacksAndIsNeverSuccess(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	expired := make(chan struct{})
	interrupted := make(chan struct{})
	var once sync.Once
	var workContext context.Context
	code := guarded(context.Background(), 20*time.Millisecond, time.Second, func(ctx context.Context) int {
		workContext = ctx
		close(entered)
		// The watchdog, not context cancellation, releases this callback.
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-release:
		case <-timer.C:
			t.Error("watchdog did not release blocked work")
		}
		return 0
	}, func() { close(interrupted) }, func() {
		<-entered
		once.Do(func() { close(release) })
		close(expired)
	}, func() { t.Error("budget expiry classified as signal cancellation") })
	if code != 124 || workContext == nil || workContext.Err() == nil {
		t.Fatalf("timeout code=%d context=%v", code, workContext)
	}
	for _, ch := range []chan struct{}{expired, interrupted} {
		select {
		case <-ch:
		default:
			t.Fatal("guard left callback running")
		}
	}
}

func TestGuardCancellationGraceCoversBlockedInterruptAndWorker(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	release := make(chan struct{})
	interrupted := make(chan struct{})
	graceExpired := make(chan struct{})
	budgetExpired := make(chan struct{}, 1)
	var releaseOnce sync.Once
	start := time.Now()
	code := guarded(parent, time.Second, 20*time.Millisecond, func(context.Context) int {
		cancel()
		<-release
		return 0
	}, func() {
		<-release // Simulates Close waiting for an outstanding blocking syscall.
		close(interrupted)
	}, func() {
		budgetExpired <- struct{}{}
		releaseOnce.Do(func() { close(release) })
	}, func() {
		releaseOnce.Do(func() { close(release) })
		close(graceExpired)
	})
	if code != 1 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("signal cancellation code=%d elapsed=%s", code, time.Since(start))
	}
	for _, ch := range []chan struct{}{interrupted, graceExpired} {
		select {
		case <-ch:
		default:
			t.Fatal("cancellation callback not joined")
		}
	}
	select {
	case <-budgetExpired:
		t.Fatal("signal cancellation waited for or invoked budget expiry")
	default:
	}
}

// os/exec is confined to the test: the only executable is this already-built
// owned test binary, never a source helper, SSH, Git, host or service command.
const fixtureKey = "YGG_COLLECT_HELPER_OWNED_PROCESS_TEST"

// Dispatch before testing flag parsing, so the child readiness marker proves
// signal.NotifyContext is installed, not that default SIGTERM happened to exit.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fixtureKey); mode == "stdin" || mode == "stdout" || mode == "noncooperative" {
		code := guarded(context.Background(), 100*time.Millisecond, cancellationGrace, func(context.Context) int {
			switch mode {
			case "stdin":
				_, _ = io.ReadAll(os.Stdin) // Parent supplies no actual EOF.
			case "stdout":
				_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 2<<20))
			default:
				// Alive but deliberately ignores context and stdio closure.
				for {
					time.Sleep(time.Second)
				}
			}
			return 0
		}, func() {
			_ = os.Stdin.Close()
			_ = os.Stdout.Close()
			_ = os.Stderr.Close()
		}, func() { os.Exit(124) }, func() { os.Exit(1) })
		os.Exit(code)
	}
	if mode := os.Getenv(fixtureKey); mode == "signal-stdin" || mode == "signal-stdout" || mode == "signal-stderr" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		code := guarded(ctx, collecthelper.MaxDuration, cancellationGrace, func(ctx context.Context) int {
			ready := os.NewFile(3, "owned-readiness")
			if ready == nil {
				return 90
			}
			_, err := ready.Write([]byte{'R'})
			_ = ready.Close()
			if err != nil {
				return 91
			}
			args := []string{"review"}
			if mode == "signal-stdout" {
				args = []string{"capabilities"}
			} else if mode == "signal-stderr" {
				args = []string{"unknown"}
			}
			return collecthelper.Run(ctx, args, os.Stdin, os.Stdout, os.Stderr)
		}, func() {
			_ = os.Stdin.Close()
			_ = os.Stdout.Close()
			_ = os.Stderr.Close()
		}, func() { os.Exit(124) }, func() { os.Exit(1) })
		stop()
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestOwnedProcessExpiry(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"stdin", "stdout", "noncooperative"} {
		t.Run(mode, func(t *testing.T) {
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			defer write.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestOwnedProcessExpiry$")
			cmd.Env = append(os.Environ(), fixtureKey+"="+mode)
			cmd.WaitDelay = time.Second
			var diagnostic bytes.Buffer
			cmd.Stderr = &diagnostic
			if mode == "stdin" {
				cmd.Stdin = read
				cmd.Stdout = io.Discard
			} else if mode == "stdout" {
				cmd.Stdout = write // No reader drains this owned pipe.
			} else {
				cmd.Stdout = io.Discard
			}
			err = cmd.Run() // Wait joins/reaps the child even on deadline failure.
			exit, ok := err.(*exec.ExitError)
			if ctx.Err() != nil || !ok || exit.ExitCode() != 124 {
				t.Fatalf("%s exit=%v context=%v stderr=%q", mode, err, ctx.Err(), diagnostic.String())
			}
		})
	}
}

func ownedPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return r, w
}

// Fill bounded OS IPC without blocking the parent, then restore the inherited
// descriptor's blocking mode. No reader drains it until the child has exited.
func prefillPipe(t *testing.T, w *os.File) {
	t.Helper()
	fd := int(w.Fd())
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.SetNonblock(fd, false); err != nil {
			t.Error(err)
		}
	}()
	for _, data := range [][]byte{make([]byte, 4096), {0}} {
		for {
			_, err := unix.Write(fd, data)
			if err == unix.EINTR {
				continue
			}
			if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestOwnedProcessSignalCancellation(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"signal-stdin", "signal-stdout", "signal-stderr"} {
		t.Run(mode, func(t *testing.T) {
			blockedRead, blockedWrite := ownedPipe(t)
			readyRead, readyWrite := ownedPipe(t)
			if mode != "signal-stdin" {
				prefillPipe(t, blockedWrite)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable)
			cmd.Env = append(os.Environ(), fixtureKey+"="+mode)
			cmd.ExtraFiles = []*os.File{readyWrite} // Child FD 3, independent of stdio.
			cmd.WaitDelay = time.Second
			cmd.Stdout = io.Discard
			cmd.Stderr = io.Discard
			switch mode {
			case "signal-stdin":
				cmd.Stdin = blockedRead // blockedWrite stays open without data/EOF.
			case "signal-stdout":
				cmd.Stdout = blockedWrite
			case "signal-stderr":
				cmd.Stderr = blockedWrite
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var waitErr error
			waited := make(chan struct{})
			readyDone := make(chan struct{})
			go func() {
				waitErr = cmd.Wait()
				close(waited)
			}()
			// Reap this exact owned child on every path, BEFORE t.Cleanup closes
			// any pipes. Context cancellation is the bounded fallback kill only.
			defer func() {
				cancel()
				<-waited
				_ = readyRead.Close()
				<-readyDone
			}()
			_ = readyWrite.Close()
			ready := make(chan error, 1)
			go func() {
				defer close(readyDone)
				var marker [1]byte
				_, err := io.ReadFull(readyRead, marker[:])
				if err == nil && marker[0] != 'R' {
					err = io.ErrUnexpectedEOF
				}
				ready <- err
			}()
			select {
			case err := <-ready:
				if err != nil {
					t.Fatalf("child did not install signal handling: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("readiness deadline expired")
			}
			// Let Run enter the inherited blocking syscall. Neither output pipe
			// is drained, and stdin's writer is still held open by the parent.
			time.Sleep(100 * time.Millisecond)
			select {
			case <-waited:
				t.Fatalf("child exited before signal: %v", waitErr)
			default:
			}
			start := time.Now()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			<-waited
			elapsed := time.Since(start)
			exit, ok := waitErr.(*exec.ExitError)
			if ctx.Err() != nil || !ok || exit.ExitCode() != 1 || elapsed > cancellationGrace+2*time.Second {
				t.Fatalf("signal cancellation: exit=%v elapsed=%s context=%v", waitErr, elapsed, ctx.Err())
			}
		})
	}
}
