//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var cleanupUnsafe atomic.Bool

func fileOwner(info os.FileInfo) (uint32, uint64, error) {
	state, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("file ownership metadata unavailable")
	}
	return state.Uid, uint64(state.Nlink), nil
}

type outputCollector struct {
	mu                      sync.Mutex
	data                    []byte
	pending                 []byte
	truncated               bool
	passed, skipped, failed map[string]bool
}

var outcomeLine = regexp.MustCompile(`^--- (PASS|SKIP|FAIL): ([^ \t]+) \(`)

func newCollector() *outputCollector {
	return &outputCollector{passed: map[string]bool{}, skipped: map[string]bool{}, failed: map[string]bool{}}
}

func (c *outputCollector) Write(data []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(data)
	left := maxOutput - len(c.data)
	if len(data) > left {
		c.truncated = true
		c.data = append(c.data, data[:left]...)
	} else {
		c.data = append(c.data, data...)
	}
	for _, b := range data {
		if b == '\n' {
			c.line(c.pending)
			c.pending = c.pending[:0]
			continue
		}
		if len(c.pending) < maxMetadata {
			c.pending = append(c.pending, b)
		} else {
			c.truncated = true
		}
	}
	return n, nil
}

func (c *outputCollector) line(raw []byte) {
	line := strings.TrimSpace(string(raw))
	match := outcomeLine.FindStringSubmatch(line)
	if len(match) != 3 {
		return
	}
	name := match[2]
	if len(name) > 512 {
		c.truncated = true
		return
	}
	if len(c.passed)+len(c.failed)+len(c.skipped) > 1024 {
		c.truncated = true
		return
	}
	switch match[1] {
	case "PASS":
		c.passed[name] = true
	case "SKIP":
		c.skipped[name] = true
	case "FAIL":
		c.failed[name] = true
	}
}

func (c *outputCollector) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) > 0 {
		c.line(c.pending)
		c.pending = nil
	}
}

// All launched processes have a fresh owned process group. No PID/name scanning,
// unrelated-user signals or app lifecycle authority is used. The pinned fixture
// suite is audited not to spawn commands; this is not a hostile escape sandbox.
func waitOwned(ctx context.Context, path string, args []string, dir string, env []string, stdout, stderr io.Writer) (int, bool, bool) {
	if ctx.Err() != nil {
		return -1, true, true
	}
	input, err := os.Open("/dev/null")
	if err != nil {
		return -1, false, true
	}
	defer input.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		return -1, false, true
	}
	defer outR.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		outW.Close()
		return -1, false, true
	}
	defer errR.Close()
	pid, err := syscall.ForkExec(path, append([]string{path}, args...), &syscall.ProcAttr{Dir: dir, Env: env,
		Files: []uintptr{input.Fd(), outW.Fd(), errW.Fd()}, Sys: &syscall.SysProcAttr{Setpgid: true}})
	outW.Close()
	errW.Close()
	if err != nil {
		return -1, false, true
	}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); _, _ = io.Copy(stdout, outR) }()
	go func() { defer readers.Done(); _, _ = io.Copy(stderr, errR) }()
	interrupted := false
	var termination time.Time
	killed := false
	finish := func(exit int, stopped bool) (int, bool, bool) {
		if !stopped {
			cleanupUnsafe.Store(true)
		}
		outR.Close()
		errR.Close()
		readers.Wait()
		return exit, interrupted, stopped
	}
	for {
		var state syscall.WaitStatus
		observed, waitErr := syscall.Wait4(pid, &state, syscall.WNOHANG, nil)
		if waitErr != nil && waitErr != syscall.EINTR {
			return finish(-1, false)
		}
		if observed == pid {
			// No signals after reaping: a reused PID/group is never stop authority.
			stopped := errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
			if stopped {
				done := make(chan struct{})
				go func() { readers.Wait(); close(done) }()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					stopped = false
				}
			}
			exit := -1
			if state.Exited() {
				exit = state.ExitStatus()
			}
			return finish(exit, stopped)
		}
		// This direct child remains unreaped, including if it just became a
		// zombie. Its PID anchors our group and cannot be recycled before Wait4.
		if ctx.Err() != nil && !interrupted {
			interrupted = true
			termination = time.Now()
			_ = syscall.Kill(-pid, syscall.SIGTERM)
		}
		if interrupted && time.Since(termination) > 3*time.Second && !killed {
			killed = true
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		if killed && time.Since(termination) > 6*time.Second {
			return finish(-1, false)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func runFixture(ctx context.Context, binary, run string, expected []string) suiteResult {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	args := []string{"-test.v", "-test.count=1", "-test.parallel=2", "-test.timeout=120s"}
	env := []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C", "TZ=UTC",
		"YGG_CAPTURE_NATIVE_TEST=1", "GOMAXPROCS=2", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off",
		"HOME=" + filepath.Join(run, "home"), "TMPDIR=" + filepath.Join(run, "tmp"), "GOTMPDIR=" + filepath.Join(run, "tmp"),
		"XDG_CONFIG_HOME=" + filepath.Join(run, "config"), "XDG_STATE_HOME=" + filepath.Join(run, "state"), "XDG_CACHE_HOME=" + filepath.Join(run, "cache")}
	stdout, stderr := newCollector(), newCollector()
	exit, interrupted, stopped := waitOwned(ctx, binary, args, run, env, stdout, stderr)
	stdout.finish()
	stderr.finish()
	result := suiteResult{Exit: exit, Passed: sortedKeys(stdout.passed), Skipped: sortedKeys(stdout.skipped), Failed: sortedKeys(stdout.failed),
		Missing: []string{}, Stdout: string(stdout.data), Stderr: string(stderr.data), Truncated: stdout.truncated || stderr.truncated, Interrupted: interrupted, Stopped: stopped}
	for _, name := range expected {
		if !stdout.passed[name] {
			result.Missing = append(result.Missing, name)
		}
	}
	return result
}

type limitedOutput struct {
	data     bytes.Buffer
	exceeded bool
}

func (out *limitedOutput) Write(data []byte) (int, error) {
	n := len(data)
	left := 128<<10 - out.data.Len()
	if len(data) > left {
		out.exceeded = true
		data = data[:left]
	}
	_, _ = out.data.Write(data)
	return n, nil
}

func runMetadata(ctx context.Context, path string, args ...string) ([]byte, error) {
	if path != "/usr/sbin/diskutil" {
		return nil, errors.New("metadata command not allowlisted")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stdout, stderr := &limitedOutput{}, &limitedOutput{}
	exit, interrupted, stopped := waitOwned(ctx, path, args, "", []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C"}, stdout, stderr)
	if exit != 0 || interrupted || !stopped || stdout.exceeded || stderr.exceeded {
		return nil, errors.New("bounded disk metadata command failed")
	}
	return io.ReadAll(bytes.NewReader(stdout.data.Bytes()))
}
