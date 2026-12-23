//go:build linux && (amd64 || arm64)

package sshpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/remotecollect"
)

const collectFixtureFile = "collect-fixture.json"

type collectFixture struct {
	Mode, Family, Host, Command, Home, AuthSocket string
	InputDigest                                   string
	OutputBytes                                   int
}

// Only the owned copy's basename dispatches here, before Go flag parsing. Test
// mode is owned cwd data, never a production environment or runtime bypass.
func runCollectFixture() int {
	f, err := os.Open(collectFixtureFile)
	if err != nil {
		return 80
	}
	b, readErr := io.ReadAll(io.LimitReader(f, 8193))
	closeErr := f.Close()
	var mode collectFixture
	if readErr != nil || closeErr != nil || len(b) > 8192 || json.Unmarshal(b, &mode) != nil {
		return 81
	}
	want := expectedOptions()
	switch mode.Family {
	case "auto":
		want = append(want, "-o", "AddressFamily=any")
	case "ipv4":
		want = append(want, "-4")
	case "ipv6":
		want = append(want, "-6")
	default:
		return 82
	}
	want = append(want, mode.Host, mode.Command)
	if !reflect.DeepEqual(os.Args[1:], want) {
		return 83
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 84
	}
	wantEnv := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + mode.Home, "TMPDIR=" + cwd}
	if mode.AuthSocket != "" {
		wantEnv = append(wantEnv, "SSH_AUTH_SOCK="+mode.AuthSocket)
	}
	gotEnv := os.Environ()
	sort.Strings(gotEnv)
	sort.Strings(wantEnv)
	if !reflect.DeepEqual(gotEnv, wantEnv) {
		return 85
	}
	if err := os.Mkdir("collect-coverage", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return 86
	}
	if os.Setenv("GOCOVERDIR", filepath.Join(cwd, "collect-coverage")) != nil || os.WriteFile("started", []byte("validated"), 0600) != nil {
		return 87
	}
	if mode.Mode == "early" {
		// This exceeds a pipe's capacity before we read a single input byte.
		if _, err := os.Stdout.Write(append([]byte("{}"), bytes.Repeat([]byte{' '}, collecthelper.MaxResponseBytes-2)...)); err != nil {
			return 88
		}
	}
	if mode.Mode == "input-closed" {
		_ = os.Stdin.Close()
		_, _ = io.WriteString(os.Stdout, "{}")
		time.Sleep(10 * time.Second)
		return 89
	}
	in, err := io.ReadAll(io.LimitReader(os.Stdin, remotecollect.MaxIntentBytes+1))
	if err != nil || len(in) > remotecollect.MaxIntentBytes {
		return 90
	}
	sum := sha256.Sum256(in)
	if hex.EncodeToString(sum[:]) != mode.InputDigest {
		return 91
	}
	if os.WriteFile("stdin-eof", []byte("observed"), 0600) != nil {
		return 92
	}
	switch mode.Mode {
	case "early":
		return 0
	case "no-eof", "closed-output":
		_, _ = io.WriteString(os.Stdout, "{}")
		if mode.Mode == "closed-output" {
			_ = os.Stdout.Close()
			_ = os.Stderr.Close()
		}
		if os.WriteFile("reply-written", []byte("not complete"), 0600) != nil {
			return 93
		}
		time.Sleep(10 * time.Second)
		return 94
	case "stderr-overflow":
		if _, err := os.Stderr.Write(bytes.Repeat([]byte{'e'}, localpeer.MaxDiagnosticsBytes+1)); err != nil {
			return 95
		}
	case "stderr-exact":
		if _, err := os.Stderr.Write(bytes.Repeat([]byte{'e'}, localpeer.MaxDiagnosticsBytes)); err != nil {
			return 96
		}
	}
	if mode.OutputBytes < 2 || mode.OutputBytes > 256<<10 {
		return 97
	}
	if _, err := os.Stdout.Write(append([]byte("{}"), bytes.Repeat([]byte{' '}, mode.OutputBytes-2)...)); err != nil {
		return 98
	}
	if mode.Mode == "exit7" {
		return 7
	}
	return 0
}

func collectProcessConfig(t *testing.T, f collectFixture, input []byte) CollectConfig {
	t.Helper()
	// Reuse only the existing owned self-executable copy and disk/ancestor
	// checks. Neither the legacy fixture nor an operator SSH is ever executed.
	legacy := processConfig(t, fixture{})
	c := collectTestConfig()
	c.SSHPath, c.SSHDigest, c.WorkDir, c.HomeDir, c.AuthSocket = legacy.SSHPath, legacy.SSHDigest, legacy.WorkDir, legacy.HomeDir, legacy.AuthSocket
	name := filepath.Join(filepath.Dir(c.SSHPath), "collect-pinned-test-executable")
	if err := os.Rename(c.SSHPath, name); err != nil {
		t.Fatal(err)
	}
	c.SSHPath = name
	f.Home, f.AuthSocket = c.HomeDir, c.AuthSocket
	if f.Family == "" {
		f.Family = "auto"
	}
	if f.Host == "" {
		f.Host = "trusted-alias"
	}
	if f.Command == "" {
		f.Command = "exec '/remote/collect helper' 'capabilities'"
	}
	if f.OutputBytes == 0 {
		f.OutputBytes = 2
	}
	sum := sha256.Sum256(input)
	f.InputDigest = hex.EncodeToString(sum[:])
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.WorkDir, collectFixtureFile), b, 0600); err != nil {
		t.Fatal(err)
	}
	return c
}

func collectProcessPeer(t *testing.T, c CollectConfig) *CollectPeer {
	t.Helper()
	p, err := NewCollect(processContext(t), testProfile(), c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func collectLeaseReleased(t *testing.T, p *CollectPeer) {
	t.Helper()
	if _, err := p.Identity(processContext(t)); err != nil {
		t.Fatalf("collect lease retained: %v", err)
	}
}

func TestCollectPinnedIdentityNoLaunchAndFreshPin(t *testing.T) {
	c := collectProcessConfig(t, collectFixture{}, nil)
	profile := testProfile()
	p, err := NewCollect(processContext(t), profile, c)
	if err != nil {
		t.Fatal(err)
	}
	want := p.identity
	profile.Remote.SSHHost = "mutated"
	profile.Policy.Paths[0] = "mutated"
	c.HomeDir = "/mutated"
	if got, err := p.Identity(processContext(t)); err != nil || got != want {
		t.Fatalf("identity=%+v err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(p.config.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("New/Identity launched SSH")
	}
	if err := os.Rename(p.config.SSHPath, p.config.SSHPath+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.config.SSHPath, []byte("replacement"), 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Identity(processContext(t)); got != (peer.Identity{}) || !errors.Is(err, ErrArtifact) || strings.Contains(err.Error(), p.config.SSHPath) {
		t.Fatalf("stale identity=%+v err=%v", got, err)
	}
	if r, err := p.Capabilities(processContext(t)); !errors.Is(err, ErrArtifact) || r.EOF || len(r.Output) != 0 {
		t.Fatal("changed executable launched")
	}
}

func TestCollectControlBoundsAndExit(t *testing.T) {
	t.Setenv("SSH_ASKPASS", "/must/not/run")
	t.Setenv("DISPLAY", "must-not-inherit")
	for _, mode := range []string{"normal", "exit7", "stdout-exact", "stdout-overflow", "stderr-exact", "stderr-overflow"} {
		t.Run(mode, func(t *testing.T) {
			f := collectFixture{Mode: mode}
			if strings.HasPrefix(mode, "stdout-") {
				f.OutputBytes = collecthelper.MaxResponseBytes
				if mode == "stdout-overflow" {
					f.OutputBytes++
				}
			}
			c := collectProcessConfig(t, f, nil)
			p := collectProcessPeer(t, c)
			r, err := p.Capabilities(processContext(t))
			if strings.HasSuffix(mode, "overflow") {
				if err == nil || r.EOF || r.Exit.Known || len(r.Output) != 0 {
					t.Fatalf("success-looking overflow: %+v %v", r, err)
				}
				if mode == "stderr-overflow" && !errors.Is(err, ErrDiagnostics) {
					t.Fatal(err)
				}
			} else {
				code := 0
				if mode == "exit7" {
					code = 7
				}
				if err != nil || !r.EOF || !r.Exit.Known || r.Exit.Code != code {
					t.Fatalf("control=%+v err=%v", r, err)
				}
				if mode == "stdout-exact" && len(r.Output) != collecthelper.MaxResponseBytes {
					t.Fatal("128 KiB response truncated")
				}
			}
			collectLeaseReleased(t, p)
		})
	}
}

func TestCollectReviewConcurrentLargeIntentAndExactSelection(t *testing.T) {
	i := collectTestIntent(400)
	if _, err := i.Digest(); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(i)
	if err != nil || len(input) <= 64<<10 {
		t.Fatalf("fixture must exceed pipe capacity: %d %v", len(input), err)
	}
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		t.Run(family, func(t *testing.T) {
			f := collectFixture{Mode: "early", Family: family, Host: "only-selected-alias", Command: "exec '/remote/it'\\''s $(never); helper' 'review'"}
			c := collectProcessConfig(t, f, input)
			c.RemoteCollectHelperPath = "/remote/it's $(never); helper"
			profile := testProfile()
			profile.Remote.AddressFamily, profile.Remote.SSHHost = family, f.Host
			p, err := NewCollect(processContext(t), profile, c)
			if err != nil {
				t.Fatal(err)
			}
			r, err := p.Review(processContext(t), i)
			if err != nil || !r.EOF || !r.Exit.Known || r.Exit.Code != 0 || len(r.Output) != collecthelper.MaxResponseBytes {
				t.Fatalf("concurrent review len=%d exit=%+v err=%v", len(r.Output), r.Exit, err)
			}
			if _, err := os.Stat(filepath.Join(c.WorkDir, "stdin-eof")); err != nil {
				t.Fatal("intent upload/half-close not observed")
			}
			collectLeaseReleased(t, p)
		})
	}
}

func TestCollectControlRequiresEOFAndProcessCompletion(t *testing.T) {
	for _, mode := range []string{"no-eof", "closed-output"} {
		t.Run(mode, func(t *testing.T) {
			c := collectProcessConfig(t, collectFixture{Mode: mode}, nil)
			p := collectProcessPeer(t, c)
			ctx, cancel := context.WithCancel(processContext(t))
			var r peer.ControlResult
			var err error
			done := make(chan struct{})
			t.Cleanup(func() { cancel(); <-done })
			go func() { defer close(done); r, err = p.Capabilities(ctx) }()
			collectWaitMarker(t, c, "reply-written")
			select {
			case <-done:
				t.Fatal("prefix/EOF without process completion accepted")
			case <-time.After(30 * time.Millisecond):
			}
			cancel()
			<-done
			if !errors.Is(err, context.Canceled) || r.EOF || r.Exit.Known || len(r.Output) != 0 {
				t.Fatalf("cancellation=%+v err=%v", r, err)
			}
			collectLeaseReleased(t, p)
		})
	}
}

func collectWaitMarker(t *testing.T, c CollectConfig, name string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(c.WorkDir, name)); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("missing fixture marker %s", name)
}

func TestCollectReviewInputFailureJoins(t *testing.T) {
	i := collectTestIntent(400)
	input, _ := json.Marshal(i)
	c := collectProcessConfig(t, collectFixture{Mode: "input-closed", Command: "exec '/remote/collect helper' 'review'"}, input)
	p := collectProcessPeer(t, c)
	r, err := p.Review(processContext(t), i)
	if err == nil || r.EOF || r.Exit.Known || len(r.Output) != 0 {
		t.Fatalf("failed input returned evidence: %+v %v", r, err)
	}
	collectLeaseReleased(t, p)
}

func TestCollectCaptureStreamingAndReducedWireLimit(t *testing.T) {
	i := collectTestIntent(1)
	d, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(i)
	for _, overflow := range []bool{false, true} {
		name := "above-legacy-64k"
		if overflow {
			name = "overflow"
		}
		t.Run(name, func(t *testing.T) {
			const size = 96 << 10
			f := collectFixture{OutputBytes: size, Command: "exec '/remote/collect helper' 'capture' '--confirm-intent' '" + d + "' '--acknowledge-workspace' '--quiescent'"}
			c := collectProcessConfig(t, f, input)
			p := collectProcessPeer(t, c)
			s, err := p.StartCapture(processContext(t), i, d, true, true)
			ownSession(t, s)
			if err != nil || s == nil {
				t.Fatalf("capture=%v err=%v", s, err)
			}
			if overflow {
				// Private per-session setting, never a global or runtime bypass.
				s.(*collectSession).output.limit = size - 1
			}
			collectWaitMarker(t, c, "started")
			if _, err := p.Identity(processContext(t)); !errors.Is(err, ErrBusy) {
				t.Fatal("capture lost work lease")
			}
			time.Sleep(20 * time.Millisecond)
			if _, err := os.Stat(filepath.Join(c.WorkDir, "stdin-eof")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("StartCapture uploaded/closed input itself")
			}
			if _, err := s.Input().Write(input); err != nil {
				t.Fatal(err)
			}
			if err := s.Input().Close(); err != nil {
				t.Fatal(err)
			}
			// Wait concurrently must not discard stdout or cancel the stream.
			var waitErr error
			var exitCode int
			var exitKnown bool
			waitCtx := processContext(t)
			joined := make(chan struct{})
			t.Cleanup(func() { _ = s.Abort(context.Background()); <-joined })
			go func() {
				defer close(joined)
				exit, err := s.Wait(waitCtx)
				waitErr, exitCode, exitKnown = err, exit.Code, exit.Known
			}()
			data, readErr := io.ReadAll(s.Output())
			<-joined
			if overflow {
				if readErr == nil || errors.Is(readErr, io.EOF) || !errors.Is(waitErr, ErrProcess) || len(data) != size-1 {
					t.Fatalf("overflow len=%d read=%v wait=%v", len(data), readErr, waitErr)
				}
			} else if readErr != nil || waitErr != nil || !exitKnown || exitCode != 0 || len(data) != size {
				t.Fatalf("capture len=%d read=%v wait=%v code=%d", len(data), readErr, waitErr, exitCode)
			}
			collectLeaseReleased(t, p)
		})
	}
}

func TestCollectCaptureCancellationAndDiagnosticsJoinLease(t *testing.T) {
	i := collectTestIntent(1)
	d, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(i)
	for _, mode := range []string{"no-eof", "stderr-overflow"} {
		t.Run(mode, func(t *testing.T) {
			c := collectProcessConfig(t, collectFixture{Mode: mode, Command: "exec '/remote/collect helper' 'capture' '--confirm-intent' '" + d + "' '--acknowledge-workspace' '--quiescent'"}, input)
			p := collectProcessPeer(t, c)
			ctx, cancel := context.WithCancel(processContext(t))
			t.Cleanup(cancel)
			s, err := p.StartCapture(ctx, i, d, true, true)
			ownSession(t, s)
			if err != nil || s == nil {
				t.Fatalf("capture=%v err=%v", s, err)
			}
			if _, err := s.Input().Write(input); err != nil {
				t.Fatal(err)
			}
			if err := s.Input().Close(); err != nil {
				t.Fatal(err)
			}
			if mode == "no-eof" {
				collectWaitMarker(t, c, "reply-written")
				prefix := make([]byte, 2)
				if _, err := io.ReadFull(s.Output(), prefix); err != nil || string(prefix) != "{}" {
					t.Fatalf("prefix=%q err=%v", prefix, err)
				}
				cancel()
			}
			_, readErr := io.ReadAll(s.Output())
			_, waitErr := s.Wait(processContext(t))
			category := ErrDiagnostics
			if mode == "no-eof" {
				category = context.Canceled
				if readErr == nil || errors.Is(readErr, io.EOF) {
					t.Fatalf("canceled stream supplied EOF: %v", readErr)
				}
			}
			if !errors.Is(waitErr, category) {
				t.Fatalf("missing terminal failure: read=%v wait=%v", readErr, waitErr)
			}
			collectLeaseReleased(t, p)
		})
	}
}

func TestCollectInvalidIntentAndConsentBeforeArtifactActivity(t *testing.T) {
	c := collectProcessConfig(t, collectFixture{}, nil)
	p := collectProcessPeer(t, c)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{c.SSHPath, c.WorkDir} {
		if _, err := unix.InotifyAddWatch(fd, name, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
			t.Fatal(err)
		}
	}
	i := collectTestIntent(1)
	d, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	for _, flags := range []struct{ ack, q bool }{{false, true}, {true, false}} {
		if s, err := p.StartCapture(processContext(t), i, d, flags.ack, flags.q); s != nil || !errors.Is(err, ErrRequest) {
			t.Fatal("missing explicit authority launched a child")
		}
	}
	i.RootPath = "/other/root"
	d, _ = i.Digest()
	if s, err := p.StartCapture(processContext(t), i, d, true, true); s != nil || !errors.Is(err, ErrRequest) {
		t.Fatal("wrong root launched capture")
	}
	if r, err := p.Review(processContext(t), i); !errors.Is(err, ErrRequest) || r.EOF {
		t.Fatal("wrong root launched review")
	}
	i = collectTestIntent(1)
	i.PolicyDigest = "invalid"
	if r, err := p.Review(processContext(t), i); !errors.Is(err, ErrRequest) || r.EOF {
		t.Fatal("invalid intent launched review")
	}
	var events [4096]byte
	if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("invalid request touched local artifacts: %d %v", n, err)
	}
}
