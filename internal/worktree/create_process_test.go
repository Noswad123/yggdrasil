//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const createProcessFixtureEnv = "YGGDRASIL_CREATE_PROCESS_TEST_ROLE"

// TestCreateProcessFixture runs only in explicitly selected subprocesses.
func TestCreateProcessFixture(t *testing.T) {
	role := os.Getenv(createProcessFixtureEnv)
	if role == "" {
		return
	}
	ready := func() {
		f := os.NewFile(3, "fixture-ready")
		if f == nil {
			os.Exit(90)
		}
		if _, err := f.Write([]byte{1}); err != nil {
			os.Exit(91)
		}
		_ = f.Close()
	}
	switch role {
	case "holder":
		ready()
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			os.Exit(92)
		}
		os.Exit(0)
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		ready()
		// Stdin is deliberately irrelevant: the runner may give it immediate EOF.
		// The parent's CommandContext is the watchdog if escalation is broken.
		select {
		case <-time.After(time.Minute):
			os.Exit(93)
		}
	case "output":
		data := bytes.Repeat([]byte("x"), (64<<10)+1)
		for _, f := range []*os.File{os.Stdout, os.Stderr} {
			if _, err := f.Write(data); err != nil {
				os.Exit(94)
			}
		}
		os.Exit(0)
	case "exit0", "exit7":
		code, err := strconv.Atoi(role[len("exit"):])
		if err != nil {
			os.Exit(95)
		}
		_, _ = io.WriteString(os.Stdout, "stdout fixture\n")
		_, _ = io.WriteString(os.Stderr, "stderr fixture\n")
		os.Exit(code)
	default:
		os.Exit(96)
	}
}

func createProcessCommand(t *testing.T, ctx context.Context, role string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestCreateProcessFixture$")
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key != createProcessFixtureEnv && key != "GORACE" {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	// A race-instrumented subprocess's default one-second exit sleep is not
	// fixture work. Disable only that sleep so drain-cancellation tests observe
	// the intended direct exit, not the detector's post-exit delay.
	cmd.Env = append(cmd.Env, createProcessFixtureEnv+"="+role, "GORACE=atexit_sleep_ms=0")
	return cmd
}

func createProcessReadyPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	return r, w
}

func createProcessAwaitReady(t *testing.T, r *os.File) {
	t.Helper()
	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil || b[0] != 1 {
		t.Fatalf("fixture readiness: byte=%v error=%v", b, err)
	}
}

func TestCreateProcessDirectExitAndEOF(t *testing.T) {
	for _, code := range []int{0, 7} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := createProcessCommand(t, ctx, fmt.Sprintf("exit%d", code))
			got := runCreateCommand(ctx, cmd, nil)
			want := gitCreateResult{Started: true, Reaped: true, ExitedOK: code == 0}
			if got != want {
				t.Fatalf("result = %+v, want %+v", got, want)
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
				t.Fatalf("direct child exit = %v, want %d", cmd.ProcessState, code)
			}
			if !got.directCleanupKnown() {
				t.Fatal("known EOF and reaped direct child must permit direct cleanup, including nonzero exit")
			}
		})
	}
}

func TestCreateProcessStartFailures(t *testing.T) {
	for _, kind := range []string{"admission-refused", "admission-declines", "exec-failure", "pre-canceled"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := createProcessCommand(t, ctx, "exit0")
			var admit func(func() error) error
			want := gitCreateResult{}
			switch kind {
			case "admission-refused":
				admit = func(func() error) error { return errors.New("admission refused") }
				want.AdmissionRefused = true
			case "admission-declines":
				admit = func(func() error) error { return nil }
				want.AdmissionRefused = true
			case "exec-failure":
				cmd = exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing-executable"))
			case "pre-canceled":
				cancel()
				want.Canceled = true
				admit = func(func() error) error {
					t.Error("pre-canceled invocation reached admission")
					return nil
				}
			}
			if got := runCreateCommand(ctx, cmd, admit); got != want {
				t.Fatalf("result = %+v, want %+v", got, want)
			}
			if cmd.Process != nil || cmd.ProcessState != nil {
				t.Fatal("failed admission/start unexpectedly owned a child")
			}
		})
	}
}

func TestCreateProcessPostStartAdmissionFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := createProcessCommand(t, ctx, "exit0")
	got := runCreateCommand(ctx, cmd, func(start func() error) error {
		if err := start(); err != nil {
			return err
		}
		return errors.New("scope failed after start")
	})
	if !got.Started || !got.Reaped || !got.ScopeUncertain || got.AdmissionRefused || got.Canceled || got.PipeUncertain {
		t.Fatalf("post-start failure evidence = %+v", got)
	}
	if cmd.ProcessState == nil || got.directCleanupKnown() {
		t.Fatalf("scope uncertainty must survive direct reaping: %+v, state=%v", got, cmd.ProcessState)
	}
}

func TestCreateProcessOutputBound(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got := runCreateCommand(ctx, createProcessCommand(t, ctx, "output"), nil)
	want := gitCreateResult{Started: true, Reaped: true, ExitedOK: true, OutputTruncated: true}
	if got != want || !got.directCleanupKnown() {
		t.Fatalf("bounded output result = %+v, want %+v with known direct cleanup", got, want)
	}
}

// This is real OS-pipe evidence from a test-owned sibling, not a claim about
// descendant containment. Only the test is responsible for stopping the holder.
func TestCreateProcessSiblingHeldWriters(t *testing.T) {
	for _, code := range []int{0, 7} {
		for _, stream := range []string{"stdout", "stderr", "both", "both-canceled"} {
			t.Run(fmt.Sprintf("exit%d/%s", code, stream), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				cmd := createProcessCommand(t, ctx, fmt.Sprintf("exit%d", code))
				holderCtx, holderCancel := context.WithTimeout(context.Background(), 30*time.Second)
				holder := createProcessCommand(t, holderCtx, "holder")
				stdinR, stdinW := createProcessReadyPipe(t)
				readyR, readyW := createProcessReadyPipe(t)
				holder.Stdin = stdinR
				holder.ExtraFiles = []*os.File{readyW}
				var done chan error
				// Register ownership cleanup before Start, including readiness failures.
				stop := func() {
					_ = stdinW.Close()
					if done != nil {
						select {
						case err := <-done:
							if err != nil {
								t.Errorf("holder exit: %v", err)
							}
						case <-time.After(5 * time.Second):
							_ = holder.Process.Kill()
							<-done
							t.Error("holder required direct-process kill after stdin EOF")
						}
						done = nil
						if holder.ProcessState == nil {
							t.Error("holder was not reaped")
						}
					}
					holderCancel()
				}
				t.Cleanup(stop)
				started := time.Now()
				got := runCreateCommandObserved(ctx, cmd, func(start func() error) error {
					stdout, outOK := cmd.Stdout.(*os.File)
					stderr, errOK := cmd.Stderr.(*os.File)
					if !outOK || !errOK {
						t.Fatalf("runner writers must be explicit OS files: %T, %T", cmd.Stdout, cmd.Stderr)
					}
					if stream != "stderr" {
						holder.Stdout = stdout
					}
					if stream != "stdout" {
						holder.Stderr = stderr
					}
					if err := holder.Start(); err != nil {
						t.Fatal(err)
					}
					done = make(chan error, 1)
					go func(done chan<- error) { done <- holder.Wait() }(done)
					_ = stdinR.Close()
					_ = readyW.Close()
					createProcessAwaitReady(t, readyR)
					started = time.Now()
					if err := start(); err != nil {
						return err
					}
					return nil
				}, func() {
					if stream == "both-canceled" {
						// Cancel only after the runner's sole Wait has completed.
						// The sibling still holds writers, so this deterministically
						// exercises drain cancellation, not process cancellation.
						cancel()
					}
				})
				elapsed := time.Since(started)
				canceled := stream == "both-canceled"
				if !got.Started || !got.Reaped || !got.PipeUncertain || got.Canceled != canceled || got.ScopeUncertain || got.AdmissionRefused || got.directCleanupKnown() {
					t.Errorf("held %s, exit %d: %+v", stream, code, got)
				}
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
					t.Errorf("direct exit = %v, want %d", cmd.ProcessState, code)
				}
				if canceled && elapsed > 2*time.Second {
					t.Errorf("canceled drain took %v; must not start a fresh 2s grace period", elapsed)
				} else if !canceled && (elapsed < 1500*time.Millisecond || elapsed > 8*time.Second) {
					t.Errorf("pipe drain elapsed %v, want approximately 2s (1.5s..8s)", elapsed)
				}
				select {
				case err := <-done:
					done = nil
					t.Errorf("test-owned holder exited before release: %v", err)
				default:
				}
				if err := holder.Process.Signal(syscall.Signal(0)); err != nil {
					t.Errorf("test-owned holder not alive before release: %v", err)
				}
				stop()
			})
		}
	}
}

func TestCreateProcessOutputReadErrorIsUncertain(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			p, err := newMutationPipes()
			if err != nil {
				t.Fatal(err)
			}
			defer p.closeAndJoin()
			s := p.stdout
			if stream == "stderr" {
				s = p.stderr
			}
			// The writer is still open; closing the reader cannot be mistaken
			// for ordinary EOF. The collector must publish its independent error.
			if err := s.reader.Close(); err != nil {
				t.Fatal(err)
			}
			<-s.done
			if s.readErr == nil {
				t.Fatal("reader shutdown was mistaken for EOF")
			}
			if err := p.closeWriters(); err != nil {
				t.Fatal(err)
			}
			if !p.finish(fixtureContext(t)) {
				t.Fatal("read error was mistaken for known drainage")
			}
		})
	}
}

func TestCreateProcessIgnoredTERM(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := createProcessCommand(t, ctx, "ignore-term")
	t.Cleanup(func() {
		// A failed readiness assertion must still reap the actual owned child.
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	readyR, readyW := createProcessReadyPipe(t)
	cmd.ExtraFiles = []*os.File{readyW}
	var canceledAt time.Time
	got := runCreateCommand(ctx, cmd, func(start func() error) error {
		if err := start(); err != nil {
			return err
		}
		_ = readyW.Close()
		createProcessAwaitReady(t, readyR)
		canceledAt = time.Now()
		cancel()
		return nil
	})
	elapsed := time.Since(canceledAt)
	if !got.Started || !got.Reaped || !got.Canceled || got.ExitedOK || got.ScopeUncertain || got.AdmissionRefused || got.directCleanupKnown() {
		t.Fatalf("ignored TERM evidence = %+v", got)
	}
	if elapsed < 1500*time.Millisecond || elapsed > 8*time.Second {
		t.Errorf("TERM escalation elapsed %v, want approximately 2s (1.5s..8s)", elapsed)
	}
	if cmd.ProcessState == nil {
		t.Fatal("owned direct child not reaped")
	}
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("direct child was not killed after ignored TERM: %v", cmd.ProcessState)
	}
}

func TestCreateProcessDirectCleanupKnown(t *testing.T) {
	// ExitedOK and output truncation are independent of direct cleanup evidence.
	for bits := 0; bits < 1<<7; bits++ {
		r := gitCreateResult{
			Started: bits&1 != 0, Reaped: bits&2 != 0,
			Canceled: bits&4 != 0, PipeUncertain: bits&8 != 0,
			ScopeUncertain: bits&16 != 0, ExitedOK: bits&32 != 0,
			OutputTruncated: bits&64 != 0,
		}
		want := r.Started && r.Reaped && !r.Canceled && !r.PipeUncertain && !r.ScopeUncertain
		if got := r.directCleanupKnown(); got != want {
			t.Errorf("directCleanupKnown(%+v) = %v, want %v", r, got, want)
		}
	}
}
