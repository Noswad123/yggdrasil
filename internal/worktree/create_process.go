package worktree

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"yggdrasil/internal/hookbridge"
)

type mutationOutput struct {
	buffer    bytes.Buffer
	truncated bool
}

func (w *mutationOutput) Len() int      { return w.buffer.Len() }
func (w *mutationOutput) Bytes() []byte { return w.buffer.Bytes() }

func (w *mutationOutput) Write(data []byte) (int, error) {
	n := len(data)
	remaining := (64 << 10) - w.Len()
	if len(data) > remaining {
		w.truncated = true
		data = data[:remaining]
	}
	_, _ = w.buffer.Write(data)
	return n, nil
}

type gitCreateResult struct {
	Started          bool
	Reaped           bool
	ExitedOK         bool
	Canceled         bool
	PipeUncertain    bool
	OutputTruncated  bool
	ScopeUncertain   bool
	AdmissionRefused bool
	// Detected helper/protocol failures, not proof of signal provenance or
	// descendant quiescence when false. Termination remains an unknown outcome.
	GroupUncertain bool
	CleanupSettled bool
}

// This is evidence about the directly owned process and output descriptors,
// never a statement that every descendant has stopped. Exit success is separate.
func (r gitCreateResult) directCleanupKnown() bool {
	return r.Started && r.Reaped && !r.Canceled && !r.PipeUncertain && !r.ScopeUncertain && !r.GroupUncertain
}

// NativeMutationEnvironment returns the native mutation environment for fixed,
// metadata-only policy probes. Like mutation itself, it rejects inherited GIT_
// variables and hookbridge context rather than silently scrubbing them.
func NativeMutationEnvironment() ([]string, error) {
	return mutationEnvironment()
}

func mutationEnvironment() ([]string, error) {
	env := make([]string, 0, len(os.Environ())+2)
	for _, value := range os.Environ() {
		key := strings.SplitN(value, "=", 2)[0]
		if strings.EqualFold(key, hookbridge.EnvKey) {
			return nil, ErrOperationConflict
		}
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			return nil, ErrOperationConflict
		}
		env = append(env, value)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"), nil
}

func runCreateGit(ctx context.Context, repo Repository, plan Plan) gitCreateResult {
	return runCreateGitAdmitted(ctx, repo, plan, nil)
}

// nativeCreateContext is a cooperative snapshot, not an atomic environment or
// executable-identity guarantee. Callers must keep process environment and lookup
// context stable during native creation. Never refresh cmd.Env after assessment:
// the assessed context must match the already constructed command.
type nativeCreateContext struct {
	env     []string
	gitPath string
}

func (n nativeCreateContext) check() error {
	env, err := mutationEnvironment()
	if err != nil || !slices.Equal(env, n.env) {
		return ErrOperationConflict
	}
	path, err := exec.LookPath("git")
	if err != nil {
		return ErrOperationConflict
	}
	path, err = filepath.Abs(path)
	if err != nil || path != n.gitPath {
		return ErrOperationConflict
	}
	return nil
}

func (n nativeCreateContext) admission(admit func(func() error) error) func(func() error) error {
	return func(start func() error) error {
		if err := n.check(); err != nil {
			return err
		}
		guardedStart := func() error {
			if err := n.check(); err != nil {
				return err
			}
			return start()
		}
		if admit != nil {
			return admit(guardedStart)
		}
		return guardedStart()
	}
}

func runCreateGitAdmitted(ctx context.Context, repo Repository, plan Plan, admit func(func() error) error) gitCreateResult {
	var result gitCreateResult
	if ctx.Err() != nil {
		result.Canceled = true
		return result
	}
	env, err := mutationEnvironment()
	if err != nil {
		return result
	}
	args := []string{"-c", "core.bare=false", "--git-dir=" + repo.GitDir, "--work-tree=" + repo.SourceDir, "worktree", "add"}
	if plan.BranchMode == "new" {
		args = append(args, "-b", plan.Branch, "--", plan.Path, plan.BaseCommit)
	} else {
		args = append(args, "--", plan.Path, plan.Branch)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	// Normalize only the comparison path; preserve exec's existing command/path
	// behavior, including its refusal of unsafe relative PATH lookups.
	gitPath, err := filepath.Abs(cmd.Path)
	if err != nil {
		return gitCreateResult{AdmissionRefused: true}
	}
	native := nativeCreateContext{env: slices.Clone(env), gitPath: gitPath}
	cmd.Dir = repo.SourceDir
	cmd.Env = env
	if encoded := hookbridge.Carried(ctx); encoded != "" {
		cmd.Env = append(hookbridge.Scrub(cmd.Env), hookbridge.EnvKey+"="+encoded)
	}
	g, err := startProcessGroup(ctx, cmd.Dir)
	if err != nil {
		return gitCreateResult{Canceled: ctx.Err() != nil, GroupUncertain: true, CleanupSettled: true}
	}
	return runCreateCommandInGroup(ctx, cmd, native.admission(admit), nil, g)
}

// The command must have been constructed with CommandContext(ctx). Passing real
// files to os/exec separates direct-child waiting from output collection: Wait's
// ExitError precedence cannot conceal a forced pipe shutdown.
func runCreateCommand(ctx context.Context, cmd *exec.Cmd, admit func(func() error) error) gitCreateResult {
	return runCreateCommandObserved(ctx, cmd, admit, nil)
}

// afterWait is a private characterization seam. Production never supplies it;
// observing the sole completed wait avoids scheduling-based cancellation tests.
func runCreateCommandObserved(ctx context.Context, cmd *exec.Cmd, admit func(func() error) error, afterWait func()) gitCreateResult {
	return runCreateCommandInGroup(ctx, cmd, admit, afterWait, nil)
}

func runCreateCommandInGroup(ctx context.Context, cmd *exec.Cmd, admit func(func() error) error, afterWait func(), group *processGroup) (result gitCreateResult) {
	armed := false
	waited, returned := false, false
	if group != nil {
		defer func() {
			if !armed {
				group.arm(cmd.Process)
			}
			terminate := result.Canceled || result.ScopeUncertain || result.PipeUncertain || result.Started && !result.Reaped
			uncertain, canceled := group.finish(ctx, terminate)
			result.GroupUncertain = uncertain
			result.Canceled = canceled
			result.CleanupSettled = true
		}()
	}
	defer func() {
		if !returned {
			// Preserve panic/Goexit while still owning the direct child's reap.
			// Launch sealing runs before this defer; the anchor is not reaped.
			result.ScopeUncertain = true
			if group != nil {
				group.terminate()
			}
			if result.Started && !waited {
				_ = cmd.Process.Kill()
				waited = true
				_ = cmd.Wait()
				result.Reaped = cmd.ProcessState != nil
			}
		}
	}()
	if ctx.Err() != nil {
		result.Canceled = true
		returned = true
		return result
	}
	configured := false
	if group == nil {
		configured = configureCreateCancellation(cmd)
	} else {
		configured = group.configure(cmd)
	}
	if !configured {
		returned = true
		return result
	}
	pipes, err := newMutationPipes()
	if err != nil {
		result.Canceled = ctx.Err() != nil
		returned = true
		return result
	}
	defer pipes.closeAndJoin()
	cmd.Stdout, cmd.Stderr = pipes.stdout.writer, pipes.stderr.writer
	cmd.WaitDelay = createTerminationGrace
	var startErr error
	var launchMu sync.Mutex
	launchClosed, startAttempted := false, false
	closeLaunch := func() {
		launchMu.Lock()
		launchClosed = true
		launchMu.Unlock()
	}
	defer closeLaunch()
	start := func() error {
		launchMu.Lock()
		defer launchMu.Unlock()
		if launchClosed || startAttempted {
			return ErrStateBlocked
		}
		startAttempted = true
		startErr = cmd.Start()
		if startErr == nil {
			result.Started = true
		}
		return startErr
	}
	if admit != nil {
		err = admit(start)
	} else {
		err = start()
	}
	// Permanently prohibit another join before the anchor can be reaped. The
	// synchronous admission callback must not retain a usable start capability.
	closeLaunch()
	if group != nil {
		group.arm(cmd.Process)
		armed = true
	}
	// Children retain their own duplicated descriptors. These parent copies must
	// close on every path, including refusal and exec failure, to make EOF useful.
	writerErr := pipes.closeWriters()
	if !result.Started {
		result.Canceled = ctx.Err() != nil
		result.AdmissionRefused = startErr == nil
		result.PipeUncertain = pipes.finish(ctx) || writerErr != nil
		result.Canceled = ctx.Err() != nil
		returned = true
		return result
	}
	if err != nil {
		result.Canceled = ctx.Err() != nil
		result.ScopeUncertain = result.Started && !errors.Is(err, startErr)
		// A post-start scope failure is still a started effect. Reap only the
		// actual owned direct child, retain unknown evidence/ownership.
		if group != nil {
			group.terminate()
		}
		_ = cmd.Process.Kill()
	}
	waited = true
	err = cmd.Wait()
	result.Reaped = cmd.ProcessState != nil
	result.ExitedOK = err == nil
	if afterWait != nil {
		afterWait()
	}
	pipeUncertain := pipes.finish(ctx)
	result.PipeUncertain = pipeUncertain || errors.Is(err, exec.ErrWaitDelay) || writerErr != nil
	result.Canceled = ctx.Err() != nil
	result.OutputTruncated = pipes.stdout.output.truncated || pipes.stderr.output.truncated
	// Direct-child exit/reaping does not certify descendant containment. Any
	// cancellation/pipe uncertainty keeps the durable pending-Git fence.
	returned = true
	return result
}
