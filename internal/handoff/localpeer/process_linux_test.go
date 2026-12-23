//go:build linux && (amd64 || arm64)

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Fixture dispatch precedes testing flag parsing. Only this test executable is
// copied/launched; neither the source application nor a shell is ever executed.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "capabilities", "inspect-root", "receive":
			fixtureCoverageDirectory()
			os.Exit(processFixture())
		case "--localpeer-fixture-child":
			fixtureCoverageDirectory()
			os.Exit(processFixtureChild())
		}
	}
	os.Exit(m.Run())
}

// Covered test executables emit a runtime warning if exited as a helper without
// GOCOVERDIR. Keep fixture-only counters bounded under its owned cwd so exact
// stderr-limit tests measure their intended bytes. Production environment stays fixed.
func fixtureCoverageDirectory() {
	cwd, err := os.Getwd()
	if err != nil {
		os.Exit(89)
	}
	dir := filepath.Join(cwd, "fixture-coverage")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		os.Exit(89)
	}
	if os.Setenv("GOCOVERDIR", dir) != nil {
		os.Exit(89)
	}
}

const fixtureModeFile = "localpeer-fixture-mode"

func fixtureWrite(name string, value []byte) bool {
	// Publish complete reports; a polling parent must never see partial JSON.
	return os.WriteFile(name+"-pending", value, 0600) == nil && os.Rename(name+"-pending", name) == nil
}

func fixtureAwait(name string) bool {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(name); err == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func processFixture() int {
	mode, err := os.ReadFile(fixtureModeFile)
	if err != nil || len(mode) > 64 {
		return 90
	}
	if !fixtureWrite("started", []byte(strconv.Itoa(os.Getpid()))) {
		return 91
	}
	switch string(mode) {
	case "exit7":
		return 7
	case "signal":
		_ = unix.Kill(os.Getpid(), unix.SIGKILL)
		return 92
	case "stderr-exact", "stderr-overflow":
		n := 64 << 10
		if string(mode) == "stderr-overflow" {
			n++
		}
		if _, err := os.Stderr.Write(bytes.Repeat([]byte{'e'}, n)); err != nil {
			return 93
		}
		return 0
	case "stdout-large":
		_, err := os.Stdout.Write(bytes.Repeat([]byte{'o'}, 256<<10))
		if err != nil {
			return 94
		}
		return 0
	case "blocked-stdin", "blocked-stdout", "hold":
		if string(mode) == "blocked-stdout" {
			// Fill our own pipe without guessing the kernel's pipe capacity.
			if err := unix.SetNonblock(1, true); err != nil {
				return 95
			}
			chunk := bytes.Repeat([]byte{'b'}, 4096)
			full := false
			for total := 0; total < 4<<20; {
				n, err := unix.Write(1, chunk)
				if errors.Is(err, unix.EINTR) {
					continue
				}
				if errors.Is(err, unix.EAGAIN) {
					full = true
					break
				}
				if err != nil || n <= 0 {
					return 95
				}
				total += n
			}
			if unix.SetNonblock(1, false) != nil || !full {
				return 95
			}
			if !fixtureWrite("ready", []byte("pipe full")) {
				return 95
			}
			_, _ = os.Stdout.Write(bytes.Repeat([]byte{'b'}, 1<<20))
		} else if !fixtureWrite("ready", []byte("ready")) {
			return 95
		}
		time.Sleep(4 * time.Second)
		return 96
	case "holder-stdin", "holder-output":
		// No Setpgid/setsid: the descendant must retain the adapter-owned PGID.
		cmd := exec.Command("/proc/self/exe", "--localpeer-fixture-child")
		cmd.Env = os.Environ()
		if string(mode) == "holder-stdin" {
			cmd.Stdin = os.Stdin
		} else {
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		}
		if err := cmd.Start(); err != nil {
			return 97
		}
		if !fixtureAwait("holder-ready") || !fixtureAwait("leader-exit") {
			// This is our own unreaped child, never a PID supplied by a caller.
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return 98
		}
		return 7
	case "environment":
		keys := []string{"PATH", "LANG", "LC_ALL", "HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "LOCALPEER_TEST_SECRET", "LD_PRELOAD", "GIT_CONFIG_COUNT"}
		values := make(map[string]string)
		for _, key := range keys {
			values[key] = os.Getenv(key)
		}
		if json.NewEncoder(os.Stdout).Encode(values) != nil {
			return 99
		}
		return 0
	case "success", "json-hold":
		code := requestFixtureResponse()
		if string(mode) == "json-hold" && code == 0 {
			time.Sleep(4 * time.Second)
		}
		return code
	default:
		return 100
	}
}

func processFixtureChild() int {
	if len(os.Args) != 2 {
		return 101
	}
	mode, err := os.ReadFile(fixtureModeFile)
	if err != nil || (string(mode) != "holder-stdin" && string(mode) != "holder-output") {
		return 102
	}
	pgid, err := unix.Getpgid(0)
	if err != nil {
		return 103
	}
	data, _ := json.Marshal([]int{os.Getpid(), os.Getppid(), pgid})
	if !fixtureWrite("holder-ready", data) {
		return 104
	}
	// A bounded fallback, not a containment claim for detached/no-stream children.
	// The parent uses a pidfd to join termination, never an arbitrary PID kill.
	time.Sleep(4 * time.Second)
	_ = fixtureWrite("holder-escaped", []byte("watchdog expired"))
	return 105
}

func processTestConfig(t *testing.T, mode string) Config {
	t.Helper()
	c := artifactTestConfig(t)
	name, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := in.Close(); err != nil {
			t.Error(err)
		}
	}()
	out, err := os.OpenFile(c.HelperPath, os.O_WRONLY|os.O_TRUNC, 0700)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, MaxArtifactBytes+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		t.Fatal(err)
	}
	if n > MaxArtifactBytes {
		t.Skip("own test executable exceeds 128 MiB artifact bound")
	}
	c.Identity.HelperDigest = hex.EncodeToString(h.Sum(nil))
	if err := os.WriteFile(filepath.Join(c.WorkDir, fixtureModeFile), []byte(mode), 0600); err != nil {
		t.Fatal(err)
	}
	return c
}

func processTestContext(t *testing.T) context.Context {
	t.Helper()
	// Two seconds of normal operation plus race/startup cushion, below five seconds.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func processTestCleanup(s *processSession) {
	if s == nil {
		return
	}
	select {
	case <-s.done:
		return
	default:
	}
	// Never Wait here: unread stdout or an open input could prevent completion.
	_ = s.Abort(context.Background())
}

func processTestStart(t *testing.T, ctx context.Context, c Config) *processSession {
	t.Helper()
	s, err := startProcess(ctx, &Peer{config: c}, []string{"capabilities"}, 4*time.Second)
	t.Cleanup(func() { processTestCleanup(s) })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func processTestUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("fixture condition did not become true within two seconds")
}

func processTestMarker(t *testing.T, c Config, name string) []byte {
	t.Helper()
	var data []byte
	processTestUntil(t, func() bool {
		var err error
		data, err = os.ReadFile(filepath.Join(c.WorkDir, name))
		return err == nil && len(data) > 0
	})
	return data
}

func processTestReserved(t *testing.T, s *processSession) {
	t.Helper()
	// Serialize against the reaper; WNOWAIT queries only our own child.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reaping || s.reaped {
		t.Fatal("root reaped before parent stream/operation became terminal")
	}
	exited, err := observeChild(s.cmd.Process.Pid)
	if err != nil || !exited {
		t.Fatalf("root PID not reserved as exited child: exited=%v err=%v", exited, err)
	}
}

func TestProcessNativeExitDiagnosticsAndCachedWait(t *testing.T) {
	for _, mode := range []string{"success", "exit7", "signal", "stderr-exact", "stderr-overflow", "stdout-large"} {
		t.Run(mode, func(t *testing.T) {
			c := processTestConfig(t, mode)
			ctx := processTestContext(t)
			s := processTestStart(t, ctx, c)
			if err := s.Input().Close(); err != nil {
				t.Fatal(err)
			}
			data, readErr := io.ReadAll(s.Output())
			_ = s.Output().Close()
			exit, err := s.Wait(ctx)
			if !exit.Known {
				t.Fatalf("unknown exit: %v", err)
			}
			if mode == "stderr-overflow" {
				if !errors.Is(err, ErrDiagnostics) {
					t.Fatalf("overflow accepted: %v", err)
				}
			} else if err != nil || readErr != nil {
				t.Fatalf("read=%v wait=%v", readErr, err)
			}
			want := 0
			if mode == "exit7" {
				want = 7
			}
			if mode == "signal" {
				want = 128 + int(unix.SIGKILL)
			}
			if mode != "stderr-overflow" && exit.Code != want {
				t.Fatalf("exit=%+v want code %d", exit, want)
			}
			if mode == "stdout-large" && !bytes.Equal(data, bytes.Repeat([]byte{'o'}, 256<<10)) {
				t.Fatal("manual stdout pipe lost bytes")
			}
			s.mu.Lock()
			count, prefix := s.stderrBytes, bytes.Clone(s.stderrPrefix)
			s.mu.Unlock()
			if strings.HasPrefix(mode, "stderr-") {
				wantCount := 64 << 10
				if mode == "stderr-overflow" {
					wantCount++
				}
				if count != wantCount || !bytes.Equal(prefix, bytes.Repeat([]byte{'e'}, 64<<10)) {
					t.Fatalf("diagnostics count=%d prefix=%d", count, len(prefix))
				}
			}
			cached, cachedErr := s.Wait(ctx)
			if cached != exit || (cachedErr == nil) != (err == nil) {
				t.Fatalf("Wait not cached: %+v %v", cached, cachedErr)
			}
			s.mu.Lock()
			stopped := s.stopped
			s.mu.Unlock()
			_ = s.Abort(ctx)
			s.mu.Lock()
			stoppedAfter := s.stopped
			s.mu.Unlock()
			if stoppedAfter != stopped {
				t.Fatal("Abort signaled after done")
			}
			if err := s.Input().Close(); err != nil {
				t.Error(err)
			}
			if err := s.Output().Close(); err != nil {
				t.Error(err)
			}
			v, err := verifyHelper(ctx, c)
			if err != nil {
				t.Fatalf("lease not released: %v", err)
			}
			if err := v.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProcessFixedEnvironmentAndLease(t *testing.T) {
	c := processTestConfig(t, "environment")
	t.Setenv("LOCALPEER_TEST_SECRET", "must-not-leak")
	ctx := processTestContext(t)
	s := processTestStart(t, ctx, c)
	processTestMarker(t, c, "started")
	if v, err := verifyHelper(ctx, c); v != nil || !errors.Is(err, ErrBusy) {
		if v != nil {
			_ = v.Close()
		}
		t.Fatalf("live work lease not exclusive: %v", err)
	}
	_ = s.Input().Close()
	data, err := io.ReadAll(s.Output())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Output().Close()
	if exit, err := s.Wait(ctx); err != nil || !exit.Known || exit.Code != 0 {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"PATH": "/usr/bin:/bin", "LANG": "C", "LC_ALL": "C", "LOCALPEER_TEST_SECRET": "", "LD_PRELOAD": "", "GIT_CONFIG_COUNT": ""}
	for _, key := range []string{"HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		want[key] = c.WorkDir
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fixed child environment mismatch: %+v", got)
	}
}

func TestProcessExitedRootRetainedUntilOutputAndInputTerminal(t *testing.T) {
	c := processTestConfig(t, "exit7")
	ctx := processTestContext(t)
	s := processTestStart(t, ctx, c)
	processTestUntil(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.exitObserved })
	processTestReserved(t, s)
	if _, err := io.ReadAll(s.Output()); err != nil {
		t.Fatal(err)
	}
	processTestReserved(t, s) // Actual output EOF alone does not close input.
	_ = s.Input().Close()
	_ = s.Output().Close()
	if exit, err := s.Wait(ctx); err != nil || !exit.Known || exit.Code != 7 {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
}

func TestProcessWaitDoesNotDiscardUnreadOutput(t *testing.T) {
	c := processTestConfig(t, "success")
	ctx := processTestContext(t)
	s := processTestStart(t, ctx, c)
	if err := s.Input().Close(); err != nil {
		t.Fatal(err)
	}
	processTestUntil(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.exitObserved })
	processTestReserved(t, s)
	joined := make(chan struct{})
	go func() { defer close(joined); _, _ = s.Wait(ctx) }()
	defer func() { processTestCleanup(s); <-joined }()
	select {
	case <-joined:
		t.Fatal("Wait completed before unread output reached EOF")
	default:
	}
	data, err := io.ReadAll(s.Output())
	if err != nil || !bytes.Contains(data, []byte(`"disposition":"capabilities"`)) {
		t.Fatalf("unread stdout discarded: %s %v", data, err)
	}
	if err := s.Output().Close(); err != nil {
		t.Fatal(err)
	}
	if exit, err := s.Wait(ctx); err != nil || !exit.Known || exit.Code != 0 {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
}

func TestProcessOwnExecutableRemainsPinnedAfterRename(t *testing.T) {
	c := processTestConfig(t, "success")
	ctx := processTestContext(t)
	v := artifactTestVerify(t, c)
	if err := os.Rename(c.HelperPath, c.HelperPath+"-renamed"); err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(v.file, MaxArtifactBytes+1))
	if err != nil || n > MaxArtifactBytes || hex.EncodeToString(h.Sum(nil)) != c.Identity.HelperDigest {
		t.Fatalf("renamed native executable lost its pin: %v", err)
	}
	// The pin survives, but launch revalidation must reject the changed binding.
	// No production hook is introduced to inject a rename between checks and exec.
	if err := v.revalidate(ctx); !errors.Is(err, ErrArtifact) {
		t.Fatalf("renamed helper binding accepted: %v", err)
	}
}

func TestProcessAbortAndCancellationJoinBlockedOperations(t *testing.T) {
	for _, mode := range []string{"blocked-stdin", "blocked-stdout", "hold"} {
		for _, stop := range []string{"abort", "cancel", "nil-wait"} {
			t.Run(mode+"/"+stop, func(t *testing.T) {
				c := processTestConfig(t, mode)
				ctx, cancel := context.WithCancel(processTestContext(t))
				defer cancel()
				s := processTestStart(t, ctx, c)
				processTestMarker(t, c, "ready")
				worker := make(chan error, 1)
				go func() {
					if mode == "blocked-stdin" {
						_, err := s.Input().Write(bytes.Repeat([]byte{'i'}, 1<<20))
						worker <- err
					} else {
						var b [1]byte
						if mode == "blocked-stdout" {
							worker <- nil
							return
						}
						_, err := s.Output().Read(b[:])
						worker <- err
					}
				}()
				defer func() { processTestCleanup(s); <-worker }()
				if mode != "blocked-stdout" {
					processTestUntil(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.inActive+s.outActive > 0 })
				}
				switch stop {
				case "abort":
					_ = s.Abort(ctx)
				case "cancel":
					cancel()
				case "nil-wait":
					if _, err := s.Wait(nil); !errors.Is(err, ErrRequest) {
						t.Fatalf("nil Wait: %v", err)
					}
				}
				exit, err := s.Wait(processTestContext(t))
				if err == nil || !exit.Known || exit.Code == 0 {
					t.Fatalf("interrupted exit=%+v err=%v", exit, err)
				}
			})
		}
	}
}

func TestProcessStreamHoldingDescendants(t *testing.T) {
	// Qualified production helpers must not spawn. These adversarial fixtures
	// cover only descendants retaining owned streams, not detached/no-stream work.
	// Adopt only for this nonparallel test, so orphan fixture descendants can be
	// reaped as well as terminated. Wait4 below selects only our owned PGID.
	var previous int32
	if err := unix.Prctl(unix.PR_GET_CHILD_SUBREAPER, uintptr(unsafe.Pointer(&previous)), 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, uintptr(previous), 0, 0, 0); err != nil {
			t.Error(err)
		}
	}()
	for _, mode := range []string{"holder-stdin", "holder-output"} {
		t.Run(mode, func(t *testing.T) {
			c := processTestConfig(t, mode)
			ctx := processTestContext(t)
			s := processTestStart(t, ctx, c)
			defer func() {
				processTestCleanup(s)
				deadline := time.Now().Add(2 * time.Second)
				for {
					var status unix.WaitStatus
					pid, err := unix.Wait4(-s.cmd.Process.Pid, &status, unix.WNOHANG, nil)
					if errors.Is(err, unix.ECHILD) {
						return
					}
					if errors.Is(err, unix.EINTR) {
						continue
					}
					if err != nil {
						t.Errorf("reap owned fixture group: %v", err)
						return
					}
					if pid > 0 {
						if !status.Signaled() || status.Signal() != unix.SIGKILL {
							t.Errorf("holder not killed by owned group stop: %v", status)
						}
						continue
					}
					if time.Now().After(deadline) {
						t.Error("owned descendant not joined before fixture cleanup")
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			}()
			var report []int
			if err := json.Unmarshal(processTestMarker(t, c, "holder-ready"), &report); err != nil || len(report) != 3 {
				t.Fatalf("holder report: %v", err)
			}
			if report[0] <= 0 || report[1] != s.cmd.Process.Pid || report[2] != s.cmd.Process.Pid {
				t.Fatalf("holder escaped owned group: %v", report)
			}
			fd, err := unix.PidfdOpen(report[0], 0)
			if err != nil {
				t.Fatalf("pidfd needed to join fixture descendant termination: %v", err)
			}
			defer func() {
				processTestCleanup(s)
				poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
				deadline := time.Now().Add(2 * time.Second)
				var n int
				var err error
				for {
					n, err = unix.Poll(poll, max(0, int(time.Until(deadline).Milliseconds())))
					if !errors.Is(err, unix.EINTR) || time.Now().After(deadline) {
						break
					}
				}
				if err != nil || n != 1 || poll[0].Revents&unix.POLLIN == 0 {
					t.Errorf("owned holder termination unconfirmed: %d %v", n, err)
				}
				if err := unix.Close(fd); err != nil {
					t.Error(err)
				}
				if _, err := os.Stat(filepath.Join(c.WorkDir, "holder-escaped")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("holder outlived group stop: %v", err)
				}
			}()
			worker := make(chan error, 1)
			go func() {
				if mode == "holder-stdin" {
					_, err := s.Input().Write(bytes.Repeat([]byte{'i'}, 1<<20))
					worker <- err
				} else {
					_, err := io.Copy(io.Discard, s.Output())
					worker <- err
				}
			}()
			defer func() { processTestCleanup(s); <-worker }()
			processTestUntil(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.inActive+s.outActive > 0 })
			if err := os.WriteFile(filepath.Join(c.WorkDir, "leader-exit"), []byte("exit"), 0600); err != nil {
				t.Fatal(err)
			}
			processTestUntil(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.exitObserved })
			processTestReserved(t, s)
			_ = s.Abort(ctx) // Group stop is required even though the leader is dead.
			exit, err := s.Wait(ctx)
			if err == nil || !exit.Known || exit.Code != 7 {
				t.Fatalf("leader cached exit=%+v err=%v", exit, err)
			}
		})
	}
}
