package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"yggdrasil/internal/hookbridge"
)

const processGroupReadyTimeout = 3 * time.Second

// processGroup keeps an unreaped anchor until the caller closes its Git start
// gate and calls arm. Parent death, escaped descendants, and an anchor dying
// during an in-flight start are not unconditional containment or ABA guarantees.
// Release deliberately preserves ordinary Git background workers.
type processGroup struct {
	mu          sync.Mutex
	anchor      *exec.Cmd
	writer      *os.File
	done        chan struct{}
	git         *os.Process
	mode        byte // zero is OPEN; otherwise R or T, committed exactly once
	requestedAt time.Time
	uncertain   bool
	canceled    bool
}

func startProcessGroup(ctx context.Context, dir string) (*processGroup, error) {
	if !processGroupSupported() {
		return nil, errors.New("process groups are unsupported on this platform")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	controlRead, controlWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer controlRead.Close()
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		_ = controlWrite.Close()
		return nil, err
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	cmd := exec.Command(executable, processAnchorArg)
	cmd.Dir = dir
	cmd.Env = hookbridge.Scrub(os.Environ())
	// os.Pipe creates close-on-exec descriptors. Only these child duplicates
	// cross exec, in exactly the order required by the private helper protocol.
	cmd.ExtraFiles = []*os.File{controlRead, readyWrite}
	if !configureProcessGroup(cmd, 0) {
		_ = controlWrite.Close()
		return nil, errors.New("cannot configure process group anchor")
	}
	readyCtx, cancel := context.WithTimeout(ctx, processGroupReadyTimeout)
	defer cancel()
	callbackDone := make(chan struct{})
	stop := context.AfterFunc(readyCtx, func() {
		_ = readyRead.Close()
		close(callbackDone)
	})
	joinCallback := func() {
		if !stop() {
			<-callbackDone
		}
	}
	if err = readyCtx.Err(); err == nil {
		err = cmd.Start()
	}
	// Never retain the parent's copies of the child's pipe ends after Start,
	// including exec failure. No Git command inherits the control writer.
	_ = controlRead.Close()
	_ = readyWrite.Close()
	cmd.ExtraFiles = nil
	if err != nil {
		joinCallback()
		_ = controlWrite.Close()
		return nil, err
	}
	g := &processGroup{anchor: cmd, writer: controlWrite, done: make(chan struct{})}
	// A second byte is already invalid; a single byte without EOF is not ready.
	ready, readErr := io.ReadAll(io.LimitReader(readyRead, 2))
	joinCallback()
	if readyErr := readyCtx.Err(); readyErr != nil {
		err = readyErr
	} else if readErr != nil {
		err = readErr
	} else if len(ready) != 1 || ready[0] != processAnchorReady {
		err = errors.New("invalid process group anchor readiness")
	}
	if err != nil {
		// No Git start was possible, so the start gate is already closed.
		g.arm(nil)
		uncertain, _ := g.finish(ctx, true)
		return nil, fmt.Errorf("process group anchor readiness (cleanup uncertain=%t): %w", uncertain, err)
	}
	return g, nil
}

func (g *processGroup) configure(cmd *exec.Cmd) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mode != 0 || g.uncertain || !configureProcessGroup(cmd, g.anchor.Process.Pid) {
		return false
	}
	cmd.Cancel = func() error {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.mode == processAnchorRelease {
			return os.ErrProcessDone
		}
		g.canceled = true
		g.requestLocked(processAnchorTerminate)
		return nil
	}
	return true
}

func (g *processGroup) terminate() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requestLocked(processAnchorTerminate)
}

// requestLocked commits the only write to a fresh pipe. There are no queued
// writes or write goroutines, and no decision can upgrade or downgrade another.
func (g *processGroup) requestLocked(mode byte) {
	if g.mode != 0 {
		return
	}
	g.mode = mode
	g.requestedAt = time.Now()
	n, err := g.writer.Write([]byte{mode})
	closeErr := g.writer.Close()
	g.writer = nil
	if n != 1 || err != nil || closeErr != nil {
		g.uncertain = true
	}
}

// arm must be called exactly once, after every potential Git Start attempt is
// finished and no future attempts are possible. It starts the sole anchor Wait.
func (g *processGroup) arm(process *os.Process) {
	g.mu.Lock()
	g.git = process
	g.mu.Unlock()
	go func() {
		err := g.anchor.Wait()
		g.mu.Lock()
		unexpected := g.mode == 0 || !processGroupExpectedExit(g.anchor.ProcessState, err, g.mode)
		if unexpected {
			g.uncertain = true
		}
		git := g.git
		g.mu.Unlock()
		if unexpected && git != nil {
			_ = git.Kill()
		}
		close(g.done)
	}()
}

// finish requires arm first, and normally follows Git Wait and output draining.
// Cleanup ignores context cancellation once a terminal decision is committed.
// A successful termination status is not proof of descendant quiescence.
func (g *processGroup) finish(ctx context.Context, terminate bool) (uncertain bool, canceled bool) {
	g.mu.Lock()
	if g.mode != processAnchorRelease && ctx.Err() != nil {
		g.canceled = true
	}
	if g.mode == 0 {
		mode := processAnchorTerminate
		if !terminate && !g.canceled && !g.uncertain {
			mode = processAnchorRelease
		}
		g.requestLocked(mode)
	}
	deadline := g.requestedAt.Add(processGroupReadyTimeout)
	if g.mode == processAnchorTerminate {
		deadline = g.requestedAt.Add(createTerminationGrace + time.Second)
	}
	g.mu.Unlock()
	select {
	case <-g.done:
	default:
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case <-g.done:
		case <-timer.C:
			// Completion can race the deadline, or finish may be repeated long
			// after settlement. Never reinterpret an already completed wait.
			select {
			case <-g.done:
			default:
				g.mu.Lock()
				g.uncertain = true
				git := g.git
				g.mu.Unlock()
				// Only owned Process handles, never a raw negative PID.
				// Joining Wait can exceed the deadline in the kernel.
				_ = g.anchor.Process.Kill()
				if git != nil {
					_ = git.Kill()
				}
				<-g.done
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.uncertain, g.canceled
}
