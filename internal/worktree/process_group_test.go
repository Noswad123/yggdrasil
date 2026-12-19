//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func init() {
	if handled, code := RunProcessAnchor(os.Args[1:]); handled {
		os.Exit(code)
	}
}

// Every sibling here is owned by the test, not discovered through ancestry or
// PID files. These tests establish group delivery, not universal containment.
type processGroupTestOwner struct {
	t     *testing.T
	g     *processGroup
	armed bool
}

func newProcessGroupTestOwner(t *testing.T) *processGroupTestOwner {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	g, err := startProcessGroup(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	o := &processGroupTestOwner{t: t, g: g}
	// Registered before any member can start; this is also the sole anchor
	// Wait owner if the test fails before handing the group to the runner.
	t.Cleanup(func() {
		if !o.armed {
			o.arm(nil)
		}
		_, _ = g.finish(context.Background(), true)
		select {
		case <-g.done:
			if g.anchor.ProcessState == nil {
				t.Error("anchor cleanup did not reap the owned process")
			}
		default:
			t.Error("anchor cleanup returned before Wait")
		}
	})
	return o
}

func (o *processGroupTestOwner) arm(p *os.Process) {
	o.armed = true
	o.g.arm(p)
}

func (o *processGroupTestOwner) run(ctx context.Context, cmd *exec.Cmd, admit func(func() error) error, afterWait func()) gitCreateResult {
	o.t.Cleanup(func() {
		// Normally the synchronous runner has already performed the sole Wait.
		// A broken early-return path must still not leak an actual owned child.
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			o.t.Error("runner left an unreaped Git process")
		}
	})
	// The runner owns Wait and arm, including when a callback unwinds. Tests
	// recover callback panics outside this call so cleanup cannot mask them.
	o.armed = true
	return runCreateCommandInGroup(ctx, cmd, admit, afterWait, o.g)
}

type processGroupTestMember struct {
	cmd   *exec.Cmd
	done  chan struct{}
	err   error
	stdin *os.File
}

func newProcessGroupTestMember(t *testing.T, g *processGroup, role string) *processGroupTestMember {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := createProcessCommand(t, ctx, role)
	readyR, readyW := createProcessReadyPipe(t)
	cmd.ExtraFiles = []*os.File{readyW}
	m := &processGroupTestMember{cmd: cmd}
	var stdinR *os.File
	if role == "holder" {
		stdinR, m.stdin = createProcessReadyPipe(t)
		cmd.Stdin = stdinR
	}
	// Nil stdout/stderr use os.DevNull, so the member cannot hold Git's
	// output pipes open. Each independent member has its own process group.
	if g == nil {
		if !configureProcessGroup(cmd, 0) {
			t.Fatal("cannot configure independent member")
		}
	} else {
		g.mu.Lock()
		open := g.mode == 0
		g.mu.Unlock()
		select {
		case <-g.done:
			t.Fatal("cannot join a reaped anchor")
		default:
		}
		if !open || !configureProcessGroup(cmd, g.anchor.Process.Pid) {
			t.Fatal("cannot join closed process group")
		}
	}
	t.Cleanup(func() {
		m.stop(t)
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	m.done = make(chan struct{})
	go func() {
		m.err = cmd.Wait()
		close(m.done)
	}()
	_ = readyW.Close()
	if stdinR != nil {
		_ = stdinR.Close()
	}
	createProcessAwaitReady(t, readyR)
	return m
}

func (m *processGroupTestMember) stop(t *testing.T) {
	t.Helper()
	if m.done == nil {
		return
	}
	if m.stdin != nil {
		_ = m.stdin.Close()
	} else {
		_ = m.cmd.Process.Kill()
	}
	select {
	case <-m.done:
	case <-time.After(5 * time.Second):
		_ = m.cmd.Process.Kill()
		<-m.done
		t.Error("member needed direct-process fallback after stdin shutdown")
	}
	if m.cmd.ProcessState == nil {
		t.Error("owned member was not reaped")
	}
}

func (m *processGroupTestMember) alive(t *testing.T) {
	t.Helper()
	select {
	case <-m.done:
		t.Errorf("owned member exited unexpectedly: %v", m.err)
	default:
		if err := m.cmd.Process.Signal(syscall.Signal(0)); err != nil {
			t.Errorf("owned member is not alive: %v", err)
		}
	}
}

func (m *processGroupTestMember) killed(t *testing.T) {
	t.Helper()
	select {
	case <-m.done:
		processGroupTestKilled(t, m.cmd.ProcessState)
	case <-time.After(5 * time.Second):
		t.Error("group member survived termination")
	}
}

func processGroupTestKilled(t *testing.T, state *os.ProcessState) {
	t.Helper()
	if state == nil {
		t.Error("missing reaped process state")
		return
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Errorf("exit = %v, want SIGKILL", state)
	}
}

func processGroupTestSettled(t *testing.T, g *processGroup, mode byte) {
	t.Helper()
	select {
	case <-g.done:
		if g.anchor.ProcessState == nil {
			t.Error("settled group has no reaped anchor")
		}
	default:
		t.Error("cleanup returned before anchor Wait")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mode != mode {
		t.Errorf("terminal decision = %q, want %q", g.mode, mode)
	}
}

func TestProcessGroupReleasePreservesOwnedBackgroundMember(t *testing.T) {
	for _, code := range []int{0, 7} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			member := newProcessGroupTestMember(t, o.g, "holder")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := createProcessCommand(t, ctx, fmt.Sprintf("exit%d", code))
			got := o.run(ctx, cmd, func(start func() error) error {
				if o.g.anchor.ProcessState != nil {
					t.Error("anchor was reaped before Git Start")
				}
				if err := start(); err != nil {
					return err
				}
				select {
				case <-o.g.done:
					t.Error("anchor Wait ran before admission closed")
				default:
				}
				return nil
			}, nil)
			if !got.Started || !got.Reaped || got.ExitedOK != (code == 0) || got.Canceled || got.GroupUncertain || !got.CleanupSettled || !got.directCleanupKnown() {
				t.Errorf("release result = %+v", got)
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
				t.Errorf("Git state = %v, want exit %d", cmd.ProcessState, code)
			}
			processGroupTestSettled(t, o.g, processAnchorRelease)
			member.alive(t)
			member.stop(t)
			if member.err != nil {
				t.Errorf("holder stdin shutdown: %v", member.err)
			}
		})
	}
}

func TestProcessGroupCancellationKillsOwnedGroupOnly(t *testing.T) {
	o := newProcessGroupTestOwner(t)
	member := newProcessGroupTestMember(t, o.g, "ignore-term")
	unrelated := newProcessGroupTestMember(t, nil, "holder")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := createProcessCommand(t, ctx, "ignore-term")
	readyR, readyW := createProcessReadyPipe(t)
	cmd.ExtraFiles = []*os.File{readyW}
	var requested time.Time
	got := o.run(ctx, cmd, func(start func() error) error {
		if o.g.anchor.ProcessState != nil {
			t.Error("anchor reaped before Start")
		}
		if err := start(); err != nil {
			return err
		}
		_ = readyW.Close()
		if err := readyR.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
		var b [1]byte
		if _, err := io.ReadFull(readyR, b[:]); err != nil {
			return err
		}
		if b[0] != 1 {
			return fmt.Errorf("invalid Git readiness: %v", b)
		}
		requested = time.Now()
		cancel()
		select {
		case <-o.g.done:
			t.Error("anchor Wait ran while admission was still open")
		default:
		}
		return nil
	}, nil)
	if !got.Started || !got.Reaped || !got.Canceled || got.ExitedOK || got.GroupUncertain || !got.CleanupSettled || got.directCleanupKnown() {
		t.Errorf("canceled result = %+v", got)
	}
	if elapsed := time.Since(requested); requested.IsZero() || elapsed < 1500*time.Millisecond || elapsed > 8*time.Second {
		t.Errorf("TERM-to-KILL elapsed = %v, want approximately 2s (1.5s..8s)", elapsed)
	}
	processGroupTestSettled(t, o.g, processAnchorTerminate)
	processGroupTestKilled(t, cmd.ProcessState)
	processGroupTestKilled(t, o.g.anchor.ProcessState)
	member.killed(t)
	unrelated.alive(t)
}

func TestProcessGroupNoGitStartReleasesAnchor(t *testing.T) {
	for _, kind := range []string{"refused", "declined", "missing-executable"} {
		t.Run(kind, func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := createProcessCommand(t, ctx, "exit0")
			var admit func(func() error) error
			switch kind {
			case "refused":
				admit = func(func() error) error { return errors.New("test refusal") }
			case "declined":
				admit = func(func() error) error { return nil }
			case "missing-executable":
				cmd = exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing-executable"))
			}
			got := o.run(ctx, cmd, admit, nil)
			if got.Started || got.Reaped || got.ExitedOK || got.Canceled || got.GroupUncertain || !got.CleanupSettled || got.AdmissionRefused != (kind != "missing-executable") || got.directCleanupKnown() {
				t.Errorf("no-start result = %+v", got)
			}
			if cmd.Process != nil || cmd.ProcessState != nil {
				t.Error("refused/failed Start unexpectedly owned a Git process")
			}
			processGroupTestSettled(t, o.g, processAnchorRelease)
		})
	}
}

func TestProcessGroupRetainedStartIsSealed(t *testing.T) {
	o := newProcessGroupTestOwner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := createProcessCommand(t, ctx, "exit0")
	var retained func() error
	got := o.run(ctx, cmd, func(start func() error) error {
		retained = start
		return nil
	}, nil)
	if !got.AdmissionRefused || got.Started || got.GroupUncertain || !got.CleanupSettled {
		t.Errorf("declined result = %+v", got)
	}
	processGroupTestSettled(t, o.g, processAnchorRelease)
	if cmd.Process != nil || retained == nil {
		t.Fatal("invalid retained-start setup")
	}
	// Inspect the already-joined anchor before any extra invocation. A retained
	// callback must not attach a new process to a potentially recycled PGID.
	if o.g.anchor.ProcessState == nil {
		t.Fatal("anchor has not been reaped")
	}
	if err := retained(); err == nil {
		t.Error("retained Start accepted after runner returned")
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Error("retained Start launched a new process")
	}
}

func TestProcessGroupStartAttemptIsSingleUse(t *testing.T) {
	o := newProcessGroupTestOwner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing-executable"))
	got := o.run(ctx, cmd, func(start func() error) error {
		first := start()
		if first == nil {
			t.Error("missing executable unexpectedly started")
		}
		// Even a failed first attempt consumes admission. Changing Path must not
		// make the same closure capable of performing a second OS Start.
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		cmd.Path = exe
		cmd.Args = []string{exe, "-test.run=^$"}
		if err := start(); err == nil {
			t.Error("second Start accepted after a failed attempt")
		}
		return first
	}, nil)
	if got.Started || cmd.Process != nil || got.GroupUncertain || !got.CleanupSettled {
		t.Errorf("single-attempt result = %+v, process=%v", got, cmd.Process)
	}
}

func TestProcessGroupAnchorFailureIsSticky(t *testing.T) {
	for _, when := range []string{"before-start", "after-start"} {
		t.Run(when, func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := createProcessCommand(t, ctx, "ignore-term")
			readyR, readyW := createProcessReadyPipe(t)
			cmd.ExtraFiles = []*os.File{readyW}
			if when == "before-start" {
				if err := o.g.anchor.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			}
			began := time.Now()
			got := o.run(ctx, cmd, func(start func() error) error {
				if err := start(); err != nil {
					return err
				}
				if when == "after-start" {
					_ = readyW.Close()
					if err := readyR.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
						return err
					}
					var b [1]byte
					if _, err := io.ReadFull(readyR, b[:]); err != nil {
						return err
					}
					if b[0] != 1 {
						return errors.New("invalid readiness")
					}
					return o.g.anchor.Process.Kill()
				}
				return nil
			}, nil)
			if !got.GroupUncertain || !got.CleanupSettled || got.directCleanupKnown() {
				t.Errorf("anchor failure evidence = %+v", got)
			}
			if got.Started && (!got.Reaped || cmd.ProcessState == nil) {
				t.Errorf("started Git did not receive direct fallback: %+v", got)
			}
			if elapsed := time.Since(began); elapsed > 15*time.Second {
				t.Errorf("anchor failure fallback took %v", elapsed)
			}
			uncertain, _ := o.g.finish(context.Background(), false)
			if !uncertain {
				t.Error("finish cleared sticky anchor uncertainty")
			}
		})
	}
}

func TestProcessGroupTerminalDecisionIsIrreversible(t *testing.T) {
	for _, first := range []byte{processAnchorRelease, processAnchorTerminate} {
		t.Run(string(first), func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "not-started")
			if !o.g.configure(cmd) {
				t.Fatal("cannot configure dummy cancellation")
			}
			o.arm(nil)
			if first == processAnchorTerminate {
				if err := cmd.Cancel(); err != nil {
					t.Fatal(err)
				}
				uncertain, canceled := o.g.finish(context.Background(), false)
				if uncertain || !canceled {
					t.Errorf("T then finish(false): uncertain=%v canceled=%v", uncertain, canceled)
				}
				processGroupTestKilled(t, o.g.anchor.ProcessState)
			} else {
				uncertain, canceled := o.g.finish(context.Background(), false)
				if uncertain || canceled {
					t.Errorf("R result: uncertain=%v canceled=%v", uncertain, canceled)
				}
				if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
					t.Errorf("late Cancel = %v, want ErrProcessDone", err)
				}
				uncertain, canceled = o.g.finish(context.Background(), false)
				if uncertain || canceled {
					t.Errorf("late Cancel changed committed R facts: uncertain=%v canceled=%v", uncertain, canceled)
				}
				cancel()
				uncertain, canceled = o.g.finish(ctx, true)
				if uncertain || canceled {
					t.Errorf("late cancellation changed committed R facts: uncertain=%v canceled=%v", uncertain, canceled)
				}
			}
			processGroupTestSettled(t, o.g, first)
		})
	}
}

func TestProcessGroupCompletedWaitWinsExpiredDeadline(t *testing.T) {
	for _, mode := range []byte{processAnchorRelease, processAnchorTerminate} {
		t.Run(string(mode), func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			var background *processGroupTestMember
			if mode == processAnchorRelease {
				background = newProcessGroupTestMember(t, o.g, "holder")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "not-started")
			if !o.g.configure(cmd) {
				t.Fatal("cannot configure dummy cancellation")
			}
			o.arm(nil)
			if mode == processAnchorTerminate {
				if err := cmd.Cancel(); err != nil {
					t.Fatal(err)
				}
			}
			wantUncertain, wantCanceled := o.g.finish(context.Background(), false)
			if wantUncertain || wantCanceled != (mode == processAnchorTerminate) {
				t.Fatalf("initial settlement: uncertain=%v canceled=%v", wantUncertain, wantCanceled)
			}
			processGroupTestSettled(t, o.g, mode)
			// No sleep or timer scheduling is needed to make the deadline stale.
			past := time.Now().Add(-time.Hour)
			o.g.mu.Lock()
			o.g.requestedAt = past
			o.g.mu.Unlock()
			for i := 0; i < 128; i++ {
				uncertain, canceled := o.g.finish(context.Background(), i%2 == 0)
				if uncertain != wantUncertain || canceled != wantCanceled {
					t.Fatalf("repeated finish %d reinterpreted completion: uncertain=%v canceled=%v", i, uncertain, canceled)
				}
			}
			o.g.mu.Lock()
			requestedAt := o.g.requestedAt
			o.g.mu.Unlock()
			if !requestedAt.Equal(past) {
				t.Error("repeated finish restarted the terminal-decision deadline")
			}
			processGroupTestSettled(t, o.g, mode)
			if background != nil {
				background.alive(t)
			}
		})
	}
}

func processGroupTestAwaitReady(r *os.File) error {
	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return err
	}
	if b[0] != 1 {
		return fmt.Errorf("invalid fixture readiness: %v", b)
	}
	return nil
}

func TestProcessGroupCallbackPanicReapsAndSeals(t *testing.T) {
	for _, where := range []string{"admission", "after-wait"} {
		t.Run(where, func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			member := newProcessGroupTestMember(t, o.g, "ignore-term")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			role := "exit0"
			if where == "admission" {
				role = "ignore-term"
			}
			cmd := createProcessCommand(t, ctx, role)
			readyR, readyW := createProcessReadyPipe(t)
			if where == "admission" {
				cmd.ExtraFiles = []*os.File{readyW}
			}
			original := errors.New("original " + where + " panic")
			var retained func() error
			var recovered any
			var observedState *os.ProcessState
			observerCalls := 0
			func() {
				defer func() { recovered = recover() }()
				admit := func(start func() error) error {
					retained = start
					if err := start(); err != nil {
						return err
					}
					if where == "admission" {
						_ = readyW.Close()
						if err := processGroupTestAwaitReady(readyR); err != nil {
							return err
						}
						panic(original)
					}
					return nil
				}
				var afterWait func()
				if where == "after-wait" {
					afterWait = func() {
						observerCalls++
						observedState = cmd.ProcessState
						panic(original)
					}
				}
				o.run(ctx, cmd, admit, afterWait)
				t.Error("runner returned instead of preserving callback panic")
			}()
			if recovered != original {
				t.Errorf("recovered = %v, want original panic %v", recovered, original)
			}
			if cmd.Process == nil || cmd.ProcessState == nil {
				t.Fatal("panic escaped without reaping the owned Git process")
			}
			if where == "after-wait" {
				if observerCalls != 1 || observedState == nil || observedState != cmd.ProcessState || cmd.ProcessState.ExitCode() != 0 {
					t.Errorf("completed Wait was not preserved: calls=%d observed=%v final=%v", observerCalls, observedState, cmd.ProcessState)
				}
			} else {
				processGroupTestKilled(t, cmd.ProcessState)
			}
			processGroupTestSettled(t, o.g, processAnchorTerminate)
			processGroupTestKilled(t, o.g.anchor.ProcessState)
			member.killed(t)
			if retained == nil {
				t.Fatal("admission did not capture Start")
			}
			process := cmd.Process
			if err := retained(); !errors.Is(err, ErrStateBlocked) {
				t.Errorf("Start after panic = %v, want sealed gate", err)
			}
			if cmd.Process != process {
				t.Error("retained Start replaced the owned process after panic")
			}
		})
	}
}

func TestProcessGroupPostStartScopeFailureTerminates(t *testing.T) {
	o := newProcessGroupTestOwner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := createProcessCommand(t, ctx, "ignore-term")
	readyR, readyW := createProcessReadyPipe(t)
	cmd.ExtraFiles = []*os.File{readyW}
	scopeErr := errors.New("scope failed after successful Start")
	got := o.run(ctx, cmd, func(start func() error) error {
		if err := start(); err != nil {
			return err
		}
		_ = readyW.Close()
		if err := processGroupTestAwaitReady(readyR); err != nil {
			return err
		}
		return scopeErr
	}, nil)
	if !got.Started || !got.Reaped || !got.ScopeUncertain || got.ExitedOK || got.Canceled || got.PipeUncertain || got.AdmissionRefused || got.GroupUncertain || !got.CleanupSettled || got.directCleanupKnown() {
		t.Errorf("post-start scope failure = %+v", got)
	}
	processGroupTestKilled(t, cmd.ProcessState)
	processGroupTestSettled(t, o.g, processAnchorTerminate)
}

func TestProcessGroupHeldOutputTerminatesOwnedSibling(t *testing.T) {
	for _, code := range []int{0, 7} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := createProcessCommand(t, ctx, fmt.Sprintf("exit%d", code))
			memberCtx, memberCancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(memberCancel)
			holder := createProcessCommand(t, memberCtx, "holder")
			stdinR, stdinW := createProcessReadyPipe(t)
			readyR, readyW := createProcessReadyPipe(t)
			holder.Stdin = stdinR
			holder.ExtraFiles = []*os.File{readyW}
			member := &processGroupTestMember{cmd: holder, stdin: stdinW}
			// Ownership is registered before the callback can start this sibling.
			t.Cleanup(func() { member.stop(t) })
			var started time.Time
			got := o.run(ctx, cmd, func(start func() error) error {
				stdout, outOK := cmd.Stdout.(*os.File)
				stderr, errOK := cmd.Stderr.(*os.File)
				if !outOK || !errOK {
					return fmt.Errorf("runner writers are not OS files: %T, %T", cmd.Stdout, cmd.Stderr)
				}
				holder.Stdout, holder.Stderr = stdout, stderr
				o.g.mu.Lock()
				if o.g.mode != 0 || !configureProcessGroup(holder, o.g.anchor.Process.Pid) {
					o.g.mu.Unlock()
					return errors.New("cannot configure owned output holder")
				}
				err := holder.Start()
				o.g.mu.Unlock()
				if err != nil {
					return err
				}
				member.done = make(chan struct{})
				go func() {
					member.err = holder.Wait()
					close(member.done)
				}()
				_ = stdinR.Close()
				_ = readyW.Close()
				if err := processGroupTestAwaitReady(readyR); err != nil {
					return err
				}
				started = time.Now()
				return start()
			}, nil)
			if !got.Started || !got.Reaped || got.ExitedOK != (code == 0) || !got.PipeUncertain || got.Canceled || got.ScopeUncertain || got.AdmissionRefused || got.GroupUncertain || !got.CleanupSettled || got.directCleanupKnown() {
				t.Errorf("held-output result = %+v", got)
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
				t.Errorf("Git state = %v, want exit %d", cmd.ProcessState, code)
			}
			// Drain grace and anchor termination grace are separate phases, each
			// approximately 2s. Do not mistake the combined path for a 2s bound.
			if elapsed := time.Since(started); started.IsZero() || elapsed < 3*time.Second || elapsed > 12*time.Second {
				t.Errorf("drain plus termination elapsed = %v, want approximately 4s (3s..12s)", elapsed)
			}
			processGroupTestSettled(t, o.g, processAnchorTerminate)
			select {
			case <-member.done:
				if holder.ProcessState == nil {
					t.Error("owned output holder was not reaped")
				} else if status, ok := holder.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
					t.Errorf("holder state = %v, want SIGTERM", holder.ProcessState)
				}
			case <-time.After(5 * time.Second):
				t.Error("owned output holder survived group termination")
			}
		})
	}
}

func TestProcessGroupLiveGitAfterAdmission(t *testing.T) {
	for _, action := range []string{"cancel", "control-eof"} {
		t.Run(action, func(t *testing.T) {
			o := newProcessGroupTestOwner(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(cancel)
			cmd := createProcessCommand(t, ctx, "ignore-term")
			readyR, readyW := createProcessReadyPipe(t)
			cmd.ExtraFiles = []*os.File{readyW}
			admitted := make(chan error, 1)
			result := make(chan gitCreateResult, 1)
			finished := make(chan struct{})
			// Join the synchronous runner before inspecting ProcessState or using
			// the fallback. This test deliberately runs it on another goroutine.
			t.Cleanup(func() {
				if cmd.Process != nil && cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					t.Error("runner left live Git unreaped")
				}
			})
			t.Cleanup(func() {
				cancel()
				_ = readyR.Close()
				<-finished
			})
			o.armed = true
			go func() {
				defer close(finished)
				result <- runCreateCommandInGroup(ctx, cmd, func(start func() error) error {
					err := start()
					if err == nil {
						_ = readyW.Close()
						err = processGroupTestAwaitReady(readyR)
					}
					admitted <- err
					return err
				}, nil, o.g)
			}()
			select {
			case err := <-admitted:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("Git did not reach readiness during admission")
			}
			// arm publishes g.git under the mutex only after admission has
			// returned and the start gate is sealed. Readiness alone is earlier.
			gateDeadline := time.NewTimer(5 * time.Second)
			defer gateDeadline.Stop()
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				o.g.mu.Lock()
				armed := o.g.git == cmd.Process
				o.g.mu.Unlock()
				if armed {
					break
				}
				select {
				case <-tick.C:
				case <-gateDeadline.C:
					t.Fatal("runner did not close admission and arm Git")
				case <-finished:
					t.Fatal("runner returned before the live-Git action")
				}
			}
			requested := time.Now()
			if action == "cancel" {
				cancel()
			} else {
				// Git is still alive. EOF, not a delivered T byte, must reach
				// the anchor: an inherited writer would keep this read blocked.
				o.g.mu.Lock()
				var err error
				if o.g.mode != 0 || o.g.writer == nil {
					err = errors.New("group already closed before control EOF")
				} else {
					err = o.g.writer.Close()
				}
				o.g.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				o.g.terminate()
			}
			select {
			case got := <-result:
				<-finished
				if !got.Started || !got.Reaped || got.ExitedOK || got.Canceled != (action == "cancel") || got.ScopeUncertain || got.PipeUncertain || got.AdmissionRefused || got.GroupUncertain != (action == "control-eof") || !got.CleanupSettled || got.directCleanupKnown() {
					t.Errorf("live Git %s result = %+v", action, got)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("live Git did not finish after group cancellation/EOF; control writer may have crossed exec")
			}
			if elapsed := time.Since(requested); elapsed < 1500*time.Millisecond || elapsed > 8*time.Second {
				t.Errorf("live Git %s termination elapsed = %v, want approximately 2s (1.5s..8s)", action, elapsed)
			}
			processGroupTestKilled(t, cmd.ProcessState)
			processGroupTestSettled(t, o.g, processAnchorTerminate)
		})
	}
}

func TestProcessGroupControlEOFDeliversTermination(t *testing.T) {
	o := newProcessGroupTestOwner(t)
	member := newProcessGroupTestMember(t, o.g, "ignore-term")
	unrelated := newProcessGroupTestMember(t, nil, "holder")
	// This is explicit EOF delivery while the parent is alive, not a simulated
	// parent-death or inherited-writer containment guarantee.
	if err := o.g.writer.Close(); err != nil {
		t.Fatal(err)
	}
	o.arm(nil)
	uncertain, _ := o.g.finish(context.Background(), true)
	if !uncertain {
		t.Error("writing a terminal decision to the closed writer was not uncertain")
	}
	processGroupTestSettled(t, o.g, processAnchorTerminate)
	processGroupTestKilled(t, o.g.anchor.ProcessState)
	member.killed(t)
	unrelated.alive(t)
}

func TestProcessGroupUncertaintyBlocksDirectCleanup(t *testing.T) {
	for bits := 0; bits < 1<<10; bits++ {
		r := gitCreateResult{
			Started: bits&1 != 0, Reaped: bits&2 != 0,
			Canceled: bits&4 != 0, PipeUncertain: bits&8 != 0,
			ScopeUncertain: bits&16 != 0, GroupUncertain: bits&32 != 0,
			ExitedOK: bits&64 != 0, OutputTruncated: bits&128 != 0,
			CleanupSettled: bits&256 != 0, AdmissionRefused: bits&512 != 0,
		}
		want := r.Started && r.Reaped && !r.Canceled && !r.PipeUncertain && !r.ScopeUncertain && !r.GroupUncertain
		if got := r.directCleanupKnown(); got != want {
			t.Errorf("directCleanupKnown(%+v) = %v, want %v", r, got, want)
		}
	}
}

func TestProcessAnchorInvalidStartup(t *testing.T) {
	for _, kind := range []string{"missing-fds", "missing-ready-fd", "non-pipe", "swapped-pipes", "same-pipe", "wrong-version", "extra-argument"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			args := []string{processAnchorArg}
			if kind == "wrong-version" {
				args[0] = "__ygg-worktree-anchor-v999"
			}
			if kind == "extra-argument" {
				args = append(args, "unexpected")
			}
			cmd := exec.CommandContext(ctx, exe, args...)
			// Never invoke even an invalid private helper in the test's group.
			if !configureProcessGroup(cmd, 0) {
				t.Fatal("cannot isolate invalid helper")
			}
			controlR, controlW := createProcessReadyPipe(t)
			readyR, readyW := createProcessReadyPipe(t)
			switch kind {
			case "missing-ready-fd":
				cmd.ExtraFiles = []*os.File{controlR}
			case "non-pipe":
				f, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.Close() })
				cmd.ExtraFiles = []*os.File{f, readyW}
			case "swapped-pipes":
				cmd.ExtraFiles = []*os.File{controlW, readyR}
			case "same-pipe":
				cmd.ExtraFiles = []*os.File{controlR, controlW}
			case "wrong-version", "extra-argument":
				cmd.ExtraFiles = []*os.File{controlR, readyW}
			}
			var done chan struct{}
			var waitErr error
			t.Cleanup(func() {
				if done != nil {
					_ = cmd.Process.Kill()
					<-done
				}
			})
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done = make(chan struct{})
			go func() {
				waitErr = cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("invalid helper did not reject startup promptly")
			}
			if waitErr == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 2 {
				t.Errorf("invalid helper: error=%v state=%v, want exit 2 (not a signal)", waitErr, cmd.ProcessState)
			}
		})
	}
}

func TestProcessAnchorBuiltCLIProtocol(t *testing.T) {
	binary := hookBridgeBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	controlR, controlW := createProcessReadyPipe(t)
	readyR, readyW := createProcessReadyPipe(t)
	cmd := exec.CommandContext(ctx, binary, processAnchorArg)
	cmd.Dir = t.TempDir() // Not a source repository; no store/config discovery.
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME=invalid-relative-anchor-fixture")
	cmd.ExtraFiles = []*os.File{controlR, readyW}
	if !configureProcessGroup(cmd, 0) {
		t.Fatal("cannot configure owned CLI anchor")
	}
	var done chan struct{}
	var waitErr error
	t.Cleanup(func() {
		if done != nil {
			_ = cmd.Process.Kill()
			<-done
		}
	})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = controlR.Close()
	_ = readyW.Close()
	// No further joins are possible in this smoke test; the launch gate is closed.
	done = make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	createProcessAwaitReady(t, readyR)
	var extra [1]byte
	if n, err := readyR.Read(extra[:]); n != 0 || err != io.EOF {
		t.Fatalf("readiness was not exactly one byte plus EOF: %d, %v", n, err)
	}
	if _, err := controlW.Write([]byte{processAnchorRelease}); err != nil {
		t.Fatal(err)
	}
	_ = controlW.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("built CLI helper did not release")
	}
	if waitErr != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("built CLI helper entered normal parsing or failed release: %v, %v", waitErr, cmd.ProcessState)
	}
}
