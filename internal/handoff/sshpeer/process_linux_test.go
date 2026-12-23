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
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/peer"
)

const fixtureFile = "sshpeer-fixture.json"

type fixture struct {
	Mode, Host, Family, Command, Home, AuthSocket string
}

// Dispatch before flag parsing, exclusively by the owned fixture artifact name.
// No SSH executable, helper, network connection or shell is used by these tests.
func TestMain(m *testing.M) {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == "collect-pinned-test-executable" {
		os.Exit(runCollectFixture())
	}
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == "pinned-test-executable" {
		os.Exit(runFixture())
	}
	os.Exit(m.Run())
}

func runFixture() int {
	data, err := os.ReadFile(fixtureFile)
	if err != nil || len(data) > 8192 {
		return 90
	}
	var f fixture
	if json.Unmarshal(data, &f) != nil {
		return 91
	}
	want := expectedOptions()
	switch f.Family {
	case "auto":
		want = append(want, "-o", "AddressFamily=any")
	case "ipv4":
		want = append(want, "-4")
	case "ipv6":
		want = append(want, "-6")
	default:
		return 92
	}
	want = append(want, f.Host, f.Command)
	if !reflect.DeepEqual(os.Args[1:], want) {
		return 93
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 94
	}
	wantEnv := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + f.Home, "TMPDIR=" + cwd}
	if f.AuthSocket != "" {
		wantEnv = append(wantEnv, "SSH_AUTH_SOCK="+f.AuthSocket)
	}
	gotEnv := os.Environ()
	sort.Strings(gotEnv)
	sort.Strings(wantEnv)
	if !reflect.DeepEqual(gotEnv, wantEnv) {
		return 95
	}
	// Test-only coverage output stays under the owned fixture work directory.
	if err := os.Mkdir("fixture-coverage", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return 96
	}
	if os.Setenv("GOCOVERDIR", filepath.Join(cwd, "fixture-coverage")) != nil {
		return 96
	}
	if os.WriteFile("started", []byte("validated invocation"), 0600) != nil {
		return 97
	}
	if f.Mode == "stream" {
		if _, err := io.WriteString(os.Stdout, "{\"stream\":"); err != nil {
			return 98
		}
	}
	in, err := io.ReadAll(io.LimitReader(os.Stdin, (1<<20)+1))
	if err != nil {
		return 99
	}
	if f.Mode == "stream" {
		if string(in) != "stream payload\x00" {
			return 100
		}
		if _, err := io.WriteString(os.Stdout, "true}\n"); err != nil {
			return 101
		}
		return 0
	}
	if len(in) != 0 {
		return 102
	}
	switch f.Mode {
	case "normal":
		return helper.Run(context.Background(), []string{"capabilities"}, nil, os.Stdout)
	case "inspect":
		_, err = io.WriteString(os.Stdout, "{\"inspection\":{\"identity\":\"0:1:1\"}}\n")
	case "exit7":
		_, _ = io.WriteString(os.Stdout, "{\"refused\":true}\n")
		return 7
	case "malformed":
		_, err = io.WriteString(os.Stdout, "{not json}")
	case "stdout-exact", "stdout-overflow":
		n := helper.MaxResponseBytes
		if f.Mode == "stdout-overflow" {
			n++
		}
		_, err = os.Stdout.Write(append([]byte("{}"), bytes.Repeat([]byte{' '}, n-2)...))
	case "stderr-exact", "stderr-overflow":
		n := localpeer.MaxDiagnosticsBytes
		if f.Mode == "stderr-overflow" {
			n++
		}
		if _, err := os.Stderr.Write(bytes.Repeat([]byte{'e'}, n)); err != nil {
			return 103
		}
		_, err = io.WriteString(os.Stdout, "{}\n")
	case "no-eof":
		_, _ = io.WriteString(os.Stdout, "{}\n")
		time.Sleep(5 * time.Second)
		return 104
	default:
		return 105
	}
	if err != nil {
		return 106
	}
	return 0
}

func processContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func processConfig(t *testing.T, f fixture) Config {
	t.Helper()
	// Central validation must supply a disk-backed TMPDIR with safe physical
	// ancestors. Never weaken directory ownership/modes or default to RAM storage.
	var fs unix.Statfs_t
	if err := unix.Statfs(os.TempDir(), &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		t.Skip("requires disk-backed TMPDIR")
	}
	if fs.Bavail*uint64(fs.Bsize) < 256<<20 {
		t.Skip("requires 256 MiB free fixture space")
	}
	for dir := filepath.Clean(os.TempDir()); ; dir = filepath.Dir(dir) {
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&07022 != 0 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
			t.Skip("requires safe physical TMPDIR ancestors")
		}
		if dir == "/" {
			break
		}
	}
	root := t.TempDir() // Registered cleanup precedes copying or launching.
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	c := testConfig()
	c.SSHPath = filepath.Join(root, "pinned-test-executable")
	c.WorkDir = filepath.Join(root, "work")
	if err := os.Mkdir(c.WorkDir, 0700); err != nil {
		t.Fatal(err)
	}
	c.HomeDir = "/explicit/home with spaces"
	c.AuthSocket = "/explicit/auth socket"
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
	out, err := os.OpenFile(c.SSHPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, localpeer.MaxArtifactBytes+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		t.Fatal(err)
	}
	if n > localpeer.MaxArtifactBytes {
		t.Skip("own test executable exceeds launcher bound")
	}
	c.SSHDigest = hex.EncodeToString(h.Sum(nil))
	f.Home, f.AuthSocket = c.HomeDir, c.AuthSocket
	if f.Host == "" {
		f.Host = "trusted-alias"
	}
	if f.Family == "" {
		f.Family = "auto"
	}
	if f.Command == "" {
		f.Command = "exec '/remote/helper' 'capabilities'"
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.WorkDir, fixtureFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	return c
}

func processPeer(t *testing.T, c Config) *Peer {
	t.Helper()
	p, err := New(processContext(t), testProfile(), c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func marker(t *testing.T, c Config) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(filepath.Join(c.WorkDir, "started")); err == nil && len(data) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("fixture did not validate invocation")
}

func ownSession(t *testing.T, s peer.Session) {
	t.Helper()
	if s != nil {
		t.Cleanup(func() { _ = s.Abort(context.Background()) })
	}
}

func assertLeaseReleased(t *testing.T, p *Peer) {
	t.Helper()
	if _, err := p.Identity(processContext(t)); err != nil {
		t.Fatalf("lease not released: %v", err)
	}
}

func TestNewIdentityNoLaunchAndImmutableSelection(t *testing.T) {
	c := processConfig(t, fixture{Mode: "normal"})
	profile := testProfile()
	p, err := New(processContext(t), profile, c)
	if err != nil {
		t.Fatal(err)
	}
	want := p.identity
	profile.Remote.SSHHost = "mutated"
	profile.Policy.Paths[0] = "mutated"
	c.HomeDir = "/mutated"
	identity, err := p.Identity(processContext(t))
	if err != nil || identity != want {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}
	if _, err := os.Stat(filepath.Join(p.config.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("New/Identity launched a child")
	}
	if err := os.Rename(p.config.SSHPath, p.config.SSHPath+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.config.SSHPath, []byte("replacement"), 0700); err != nil {
		t.Fatal(err)
	}
	identity, err = p.Identity(processContext(t))
	if !errors.Is(err, ErrArtifact) || identity != (peer.Identity{}) || strings.Contains(err.Error(), p.config.SSHPath) {
		t.Fatalf("stale identity=%+v err=%v", identity, err)
	}
	if result, err := p.Control(processContext(t), peer.ControlRequest{Kind: "capabilities"}); !errors.Is(err, ErrArtifact) || result.EOF {
		t.Fatalf("changed artifact accepted: %+v %v", result, err)
	}
}

func TestControlProcessBoundaries(t *testing.T) {
	t.Setenv("SSH_ASKPASS", "/must/not/run")
	t.Setenv("DISPLAY", "must-not-inherit")
	for _, mode := range []string{"normal", "inspect", "exit7", "malformed", "stdout-exact", "stdout-overflow", "stderr-exact", "stderr-overflow"} {
		t.Run(mode, func(t *testing.T) {
			f := fixture{Mode: mode}
			r := peer.ControlRequest{Kind: "capabilities"}
			if mode == "inspect" {
				r = peer.ControlRequest{Kind: "inspect-root", Root: "/remote/root"}
				f.Command = "exec '/remote/helper' 'inspect-root' '--root' '/remote/root'"
			}
			c := processConfig(t, f)
			p := processPeer(t, c)
			result, err := p.Control(processContext(t), r)
			failure := mode == "malformed" || mode == "stdout-overflow" || mode == "stderr-overflow"
			if failure {
				if err == nil || result.EOF || len(result.Output) != 0 || result.Exit.Known {
					t.Fatalf("success-looking failure: %+v %v", result, err)
				}
				if mode == "stderr-overflow" && !errors.Is(err, ErrDiagnostics) {
					t.Fatal(err)
				}
			} else {
				code := 0
				if mode == "exit7" {
					code = 7
				}
				if err != nil || !result.EOF || !result.Exit.Known || result.Exit.Code != code {
					t.Fatalf("control=%+v err=%v", result, err)
				}
				if mode == "normal" {
					if _, err := helper.DecodeCapabilities(bytes.NewReader(result.Output)); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "stdout-exact" && len(result.Output) != helper.MaxResponseBytes {
					t.Fatal("exact output bound rejected")
				}
			}
			marker(t, c)
			assertLeaseReleased(t, p)
			if mode == "normal" {
				// A second launch, not just inspection, can reuse the released lease.
				again, err := p.Control(processContext(t), r)
				if err != nil || !again.EOF || !again.Exit.Known || again.Exit.Code != 0 {
					t.Fatalf("second control=%+v err=%v", again, err)
				}
			}
		})
	}
}

func TestControlCancellationRequiresActualEOF(t *testing.T) {
	c := processConfig(t, fixture{Mode: "no-eof"})
	p := processPeer(t, c)
	ctx, cancel := context.WithCancel(processContext(t))
	t.Cleanup(cancel)
	type outcome struct {
		result peer.ControlResult
		err    error
	}
	var got outcome
	done := make(chan struct{})
	go func() {
		defer close(done)
		got.result, got.err = p.Control(ctx, peer.ControlRequest{Kind: "capabilities"})
	}()
	defer func() { cancel(); <-done }()
	marker(t, c)
	select {
	case <-done:
		t.Fatal("control treated a complete JSON prefix as actual EOF")
	default:
	}
	cancel()
	<-done
	if !errors.Is(got.err, context.Canceled) || got.result.EOF || len(got.result.Output) != 0 {
		t.Fatalf("canceled=%+v err=%v", got.result, got.err)
	}
	assertLeaseReleased(t, p)
}

func receiveCommand() string {
	a := testApproval()
	// Independently spell the complete fixed receive mapping, including all grants.
	return "exec '/remote/helper' 'receive' '--root' '/remote/root' '--confirm-root' '0:1:1' '--expect-operation' '11111111-1111-4111-8111-111111111111' '--expect-workspace' '22222222-2222-4222-9222-222222222222' '--expect-incarnation' '33333333-3333-4333-a333-333333333333' '--expect-policy' '" + strings.Repeat("c", 64) + "' '--expect-manifest' '" + strings.Repeat("d", 64) + "' '--confirm-destination-policy' '" + a.DestinationPolicyDigest + "' '--confirm-staging-policy' '" + a.StagingPolicyDigest + "' '--confirm-create' '--quiescent'"
}

func TestReceiveStreamingHalfCloseAndWait(t *testing.T) {
	c := processConfig(t, fixture{Mode: "stream", Command: receiveCommand()})
	p := processPeer(t, c)
	ctx := processContext(t)
	s, err := p.StartReceive(ctx, testApproval())
	ownSession(t, s)
	if err != nil {
		t.Fatal(err)
	}
	marker(t, c)
	if _, err := p.Identity(processContext(t)); !errors.Is(err, ErrBusy) {
		t.Fatalf("live session did not retain the work lease: %v", err)
	}
	prefix := make([]byte, len("{\"stream\":"))
	if _, err := io.ReadFull(s.Output(), prefix); err != nil || string(prefix) != "{\"stream\":" {
		t.Fatalf("stream prefix=%q %v", prefix, err)
	}
	if _, err := io.WriteString(s.Input(), "stream payload\x00"); err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{})
	go func() { defer close(joined); _, _ = s.Wait(ctx) }()
	defer func() { _ = s.Abort(context.Background()); <-joined }()
	select {
	case <-joined:
		t.Fatal("Wait discarded output or half-closed input")
	default:
	}
	if err := s.Input().Close(); err != nil {
		t.Fatal(err)
	}
	suffix, err := io.ReadAll(s.Output())
	if err != nil || string(suffix) != "true}\n" {
		t.Fatalf("stream reply=%q err=%v", suffix, err)
	}
	if err := s.Output().Close(); err != nil {
		t.Fatal(err)
	}
	exit, err := s.Wait(ctx)
	if err != nil || !exit.Known || exit.Code != 0 {
		t.Fatalf("receive exit=%+v err=%v", exit, err)
	}
	assertLeaseReleased(t, p)
}

func TestProcessFamilyAndQuotedHelper(t *testing.T) {
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		t.Run(family, func(t *testing.T) {
			const helperPath = "/remote/he'lper $(never); space"
			const expectedCommand = "exec '/remote/he'\\''lper $(never); space' 'capabilities'"
			c := processConfig(t, fixture{Mode: "normal", Family: family, Host: "chosen-alias", Command: expectedCommand})
			c.RemoteHelperPath = helperPath
			profile := testProfile()
			profile.Remote.SSHHost, profile.Remote.AddressFamily = "chosen-alias", family
			p, err := New(processContext(t), profile, c)
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.Control(processContext(t), peer.ControlRequest{Kind: "capabilities"})
			if err != nil || !result.EOF || !result.Exit.Known || result.Exit.Code != 0 {
				t.Fatalf("quoted selection=%+v %v", result, err)
			}
			marker(t, c)
			assertLeaseReleased(t, p)
		})
	}
}

func TestReceiveDirectOutputLimitAndCancellation(t *testing.T) {
	for _, mode := range []string{"stdout-exact", "stdout-overflow", "no-eof"} {
		t.Run(mode, func(t *testing.T) {
			c := processConfig(t, fixture{Mode: mode, Command: receiveCommand()})
			p := processPeer(t, c)
			ctx, cancel := context.WithCancel(processContext(t))
			defer cancel()
			s, err := p.StartReceive(ctx, testApproval())
			ownSession(t, s)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Input().Close(); err != nil {
				t.Fatal(err)
			}
			marker(t, c)
			if mode == "no-eof" {
				cancel()
			}
			data, readErr := io.ReadAll(s.Output())
			exit, waitErr := s.Wait(processContext(t))
			if mode == "stdout-exact" {
				if readErr != nil || waitErr != nil || !exit.Known || exit.Code != 0 || len(data) != helper.MaxResponseBytes {
					t.Fatalf("exact reply len=%d read=%v wait=%v exit=%+v", len(data), readErr, waitErr, exit)
				}
			} else {
				if readErr == nil || readErr == io.EOF || waitErr == nil || len(data) > helper.MaxResponseBytes {
					t.Fatalf("overflow/cancel accepted len=%d read=%v wait=%v", len(data), readErr, waitErr)
				}
				if mode == "stdout-overflow" && !errors.Is(waitErr, ErrProcess) {
					t.Fatal(waitErr)
				}
				if mode == "no-eof" && !errors.Is(waitErr, context.Canceled) {
					t.Fatal(waitErr)
				}
			}
			assertLeaseReleased(t, p)
		})
	}
}

func TestInvalidSelectionAndApprovalNoArtifactActivity(t *testing.T) {
	c := processConfig(t, fixture{Mode: "normal"})
	p := processPeer(t, c)
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	}()
	for _, path := range []string{c.SSHPath, c.WorkDir} {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Control(processContext(t), peer.ControlRequest{Kind: "inspect-root", Root: "/other"}); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	a := testApproval()
	a.Root.Path = "/other"
	if s, err := p.StartReceive(processContext(t), a); s != nil || !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	profile := testProfile()
	profile.Remote.SSHHost = "host;command"
	if _, err := New(processContext(t), profile, c); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	badConfig := c
	badConfig.HomeDir = "relative"
	if _, err := New(processContext(t), testProfile(), badConfig); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	var events [4096]byte
	if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("invalid request touched artifacts: %d %v", n, err)
	}
}
