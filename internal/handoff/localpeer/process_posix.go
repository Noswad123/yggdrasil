//go:build (linux && (amd64 || arm64)) || (darwin && arm64)

package localpeer

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/peer"
)

type pipeEnd struct {
	file *os.File
	once sync.Once
	err  error
}

func (p *pipeEnd) close() error { p.once.Do(func() { p.err = p.file.Close() }); return p.err }

type processInput struct {
	s   *processSession
	end *pipeEnd
}

func (p *processInput) Write(data []byte) (int, error) {
	p.s.mu.Lock()
	if p.s.inTerminal {
		p.s.mu.Unlock()
		return 0, os.ErrClosed
	}
	p.s.inActive++
	p.s.mu.Unlock()
	n, err := p.end.file.Write(data)
	p.s.mu.Lock()
	p.s.inActive--
	p.s.mu.Unlock()
	p.s.wake()
	return n, err
}
func (p *processInput) Close() error {
	err := p.end.close()
	p.s.mu.Lock()
	p.s.inTerminal = true
	if err != nil {
		p.s.failure = errors.Join(p.s.failure, ErrProcess)
	}
	p.s.mu.Unlock()
	p.s.wake()
	return err
}

type processOutput struct {
	s   *processSession
	end *pipeEnd
}

func (p *processOutput) Read(data []byte) (int, error) {
	p.s.mu.Lock()
	if p.s.outClosed {
		p.s.mu.Unlock()
		return 0, os.ErrClosed
	}
	p.s.outActive++
	p.s.mu.Unlock()
	n, err := p.end.file.Read(data)
	p.s.mu.Lock()
	p.s.outActive--
	if err == io.EOF {
		p.s.outTerminal = true
	}
	p.s.mu.Unlock()
	p.s.wake()
	return n, err
}
func (p *processOutput) Close() error {
	err := p.end.close()
	p.s.mu.Lock()
	p.s.outTerminal = true
	p.s.outClosed = true
	if err != nil {
		p.s.failure = errors.Join(p.s.failure, ErrProcess)
	}
	p.s.mu.Unlock()
	p.s.wake()
	return err
}

type processSession struct {
	mu                                                                 sync.Mutex
	cmd                                                                *exec.Cmd
	verified                                                           *verifiedHelper
	ctx                                                                context.Context
	cancel                                                             context.CancelFunc
	watchStop                                                          func() bool
	watchDone                                                          chan struct{}
	done, notify                                                       chan struct{}
	input                                                              *processInput
	output                                                             *processOutput
	stderr                                                             *pipeEnd
	stderrDone                                                         bool
	stderrBytes                                                        int
	stderrPrefix                                                       []byte
	inTerminal, outTerminal, outClosed                                 bool
	inActive, outActive                                                int
	stopped, exitObserved, reaping, reaped, ownershipLost, queryFailed bool
	failure                                                            error
	exit                                                               helper.ProcessExit
	observation                                                        childObservation
}

func (s *processSession) Input() io.WriteCloser { return s.input }
func (s *processSession) Output() io.ReadCloser { return s.output }
func (s *processSession) wake() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Interruption never joins; workers may request it safely. Only the reaper owns
// Cmd.Wait, and signaling is serialized against reaping of the reserved child PID.
func (s *processSession) requestStop(cause error) {
	s.mu.Lock()
	if s.reaping || s.reaped {
		s.mu.Unlock()
		return
	}
	if !s.stopped {
		s.stopped = true
		s.failure = errors.Join(s.failure, cause)
		if !s.ownershipLost {
			if err := unix.Kill(-s.cmd.Process.Pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
				s.failure = errors.Join(s.failure, ErrProcess)
			}
		}
	}
	s.mu.Unlock()
	// Never expose Fd() for these pollable parent pipe endpoints.
	_ = s.input.Close()
	_ = s.output.Close()
	_ = s.stderr.close()
	s.wake()
}

func (s *processSession) Wait(ctx context.Context) (helper.ProcessExit, error) {
	if ctx == nil {
		s.requestStop(ErrRequest)
		<-s.done
		return s.observed(ErrRequest)
	}
	select {
	case <-s.done:
	case <-ctx.Done():
		s.requestStop(ctx.Err())
		<-s.done
	}
	return s.observed(ctx.Err())
}
func (s *processSession) Abort(ctx context.Context) error {
	s.requestStop(ErrProcess)
	<-s.done // Mandatory joins; arbitrary kernel D-state is not hard-interruptible.
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	_, err := s.observed(ctxErr)
	return err
}
func (s *processSession) observed(extra error) (helper.ProcessExit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exit, errors.Join(s.failure, extra)
}

func (s *processSession) drainStderr() {
	var buffer [4096]byte
	for {
		n, err := s.stderr.file.Read(buffer[:])
		if n > 0 {
			s.mu.Lock()
			left := MaxDiagnosticsBytes - len(s.stderrPrefix)
			keep := min(n, left)
			s.stderrPrefix = append(s.stderrPrefix, buffer[:keep]...)
			s.stderrBytes += n
			overflow := s.stderrBytes > MaxDiagnosticsBytes
			s.mu.Unlock()
			if overflow {
				s.requestStop(ErrDiagnostics)
				break
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			s.mu.Lock()
			stopped := s.stopped
			s.mu.Unlock()
			if !stopped {
				s.requestStop(ErrProcess)
			}
			break
		}
		if n == 0 {
			s.requestStop(ErrProcess)
			break
		}
	}
	closeErr := s.stderr.close()
	s.mu.Lock()
	if closeErr != nil {
		s.failure = errors.Join(s.failure, ErrProcess)
	}
	s.stderrDone = true
	s.mu.Unlock()
	s.wake()
}

func (s *processSession) reap() {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		if !s.exitObserved && !s.ownershipLost {
			exited, err := s.observation.observe(s.cmd.Process.Pid)
			if err != nil {
				if errors.Is(err, unix.ECHILD) {
					s.ownershipLost = true
				}
				if !s.ownershipLost {
					s.queryFailed = true
				}
				s.failure = errors.Join(s.failure, ErrProcess)
				s.mu.Unlock()
				s.requestStop(ErrProcess)
				// No other wait consumer is allowed. Non-ECHILD query failures do
				// not reap the child; our stop still has the reserved PID.
				s.mu.Lock()
			} else if exited {
				s.exitObserved = true
			}
		}
		terminal := s.inTerminal && s.outTerminal && s.stderrDone && s.inActive == 0 && s.outActive == 0
		if terminal && (s.exitObserved || s.ownershipLost || s.queryFailed && s.stopped) {
			s.reaping = true
			// Normally only after non-reaping exit observation. If the observation
			// API fails, a stopped session has already attempted its final owned
			// group kill; enter blocking owned Wait without any later numeric signal.
			waitErr := s.cmd.Wait()
			if s.cmd.ProcessState != nil {
				if status, ok := s.cmd.ProcessState.Sys().(syscall.WaitStatus); ok {
					code := s.cmd.ProcessState.ExitCode()
					if status.Signaled() {
						code = 128 + int(status.Signal())
					}
					s.exit = helper.ProcessExit{Known: true, Code: code}
				}
			}
			var exitErr *exec.ExitError
			if waitErr != nil && !errors.As(waitErr, &exitErr) {
				s.failure = errors.Join(s.failure, ErrProcess)
			}
			if err := s.verified.Close(); err != nil {
				s.failure = errors.Join(s.failure, ErrProcess)
			}
			if s.ctx.Err() != nil {
				s.failure = errors.Join(s.failure, s.ctx.Err())
			}
			s.reaped = true
			s.mu.Unlock()
			// Stop/join the callback without holding the mutex it may need.
			if s.watchStop() {
				close(s.watchDone)
			}
			<-s.watchDone
			s.mu.Lock()
			if s.ctx.Err() != nil {
				s.failure = errors.Join(s.failure, s.ctx.Err())
			}
			s.mu.Unlock()
			s.cancel()
			close(s.done)
			return
		}
		s.mu.Unlock()
		select {
		case <-ticker.C:
		case <-s.notify:
		}
	}
}

func launchPinnedPlatform(ctx context.Context, c Config, invocation Invocation) (peer.Session, error) {
	if err := validateInvocation(ctx, invocation); err != nil {
		return nil, err
	}
	args := append([]string{}, invocation.Args...)
	env := append([]string{}, invocation.Env...)
	s, err := startPinned(ctx, c, args, env, c.HelperPath, invocation.Budget)
	if s == nil {
		return nil, err
	}
	return s, err
}

func startPinned(ctx context.Context, c Config, args, env []string, argv0 string, budget time.Duration) (*processSession, error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	v, err := verifyHelper(ctx, c)
	if err != nil {
		cancel()
		return nil, err
	}
	var files []*os.File
	closeUnstarted := func() error {
		var err error
		for _, file := range files {
			err = errors.Join(err, file.Close())
		}
		return errors.Join(err, v.Close())
	}
	pipe := func() (*os.File, *os.File, error) {
		r, w, err := os.Pipe()
		if err == nil {
			files = append(files, r, w)
		}
		return r, w, err
	}
	inR, inW, err := pipe()
	if err != nil {
		cancel()
		return nil, errors.Join(ErrProcess, closeUnstarted())
	}
	outR, outW, err := pipe()
	if err != nil {
		cancel()
		return nil, errors.Join(ErrProcess, closeUnstarted())
	}
	errR, errW, err := pipe()
	if err != nil {
		cancel()
		return nil, errors.Join(ErrProcess, closeUnstarted())
	}
	if err := v.revalidate(ctx); err != nil {
		cancel()
		return nil, errors.Join(err, closeUnstarted())
	}
	cmd := &exec.Cmd{Args: append([]string{argv0}, args...), Dir: c.WorkDir,
		Env:   env,
		Stdin: inR, Stdout: outW, Stderr: errW, SysProcAttr: &syscall.SysProcAttr{Setpgid: true}, WaitDelay: 2 * time.Second}
	if err := configurePinnedCommand(cmd, v); err != nil {
		cancel()
		return nil, errors.Join(err, closeUnstarted())
	}
	if err := ctx.Err(); err != nil {
		cancel()
		return nil, errors.Join(err, closeUnstarted())
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, errors.Join(ErrProcess, closeUnstarted())
	}
	postErr := errors.Join(inR.Close(), outW.Close(), errW.Close(), v.revalidate(ctx), v.file.Close())
	v.file = nil
	s := &processSession{cmd: cmd, verified: v, ctx: ctx, cancel: cancel, watchDone: make(chan struct{}), done: make(chan struct{}), notify: make(chan struct{}, 1), stderr: &pipeEnd{file: errR}}
	s.input = &processInput{s: s, end: &pipeEnd{file: inW}}
	s.output = &processOutput{s: s, end: &pipeEnd{file: outR}}
	s.watchStop = context.AfterFunc(ctx, func() { defer close(s.watchDone); s.requestStop(ctx.Err()) })
	go s.drainStderr()
	go s.reap()
	if postErr != nil {
		s.requestStop(ErrProcess)
		return s, errors.Join(ErrProcess, postErr)
	}
	return s, nil
}
