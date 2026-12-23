//go:build darwin && arm64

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

const darwinSSHFixtureName = "pinned-darwin-ssh-fixture"

type darwinSSHFixture struct {
	Mode, Host, Family, Command, Home, AuthSocket string
}

// Dispatch before flags: only the owned copy acts as SSH. These are native
// transport tests, not operator qualification, and never run SSH or a helper.
func TestMain(m *testing.M) {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == darwinSSHFixtureName {
		os.Exit(runDarwinSSHFixture())
	}
	os.Exit(m.Run())
}

func runDarwinSSHFixture() int {
	// mode.json is trusted test-only data in the owned cwd, not product config.
	file, err := os.Open("mode.json")
	if err != nil {
		return 90
	}
	data, readErr := io.ReadAll(io.LimitReader(file, 8193))
	closeErr := file.Close()
	var f darwinSSHFixture
	if readErr != nil || closeErr != nil || len(data) > 8192 || json.Unmarshal(data, &f) != nil {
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
	// Coverage output, if this is an instrumented binary, remains owned too.
	if err := os.Mkdir("fixture-coverage", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return 96
	}
	if os.Setenv("GOCOVERDIR", filepath.Join(cwd, "fixture-coverage")) != nil || os.WriteFile("started", []byte("validated"), 0600) != nil {
		return 97
	}
	// LimitReader reaching its bound is not EOF evidence. Read one byte beyond
	// the only accepted input, then explicitly require the underlying EOF.
	in, err := io.ReadAll(io.LimitReader(os.Stdin, 1024))
	if err != nil || len(in) == 1024 {
		return 98
	}
	var probe [1]byte
	if n, err := os.Stdin.Read(probe[:]); n != 0 || err != io.EOF {
		return 99
	}
	if f.Mode == "stream" {
		if string(in) != "inert stream payload\x00" {
			return 100
		}
	} else if len(in) != 0 {
		return 101
	}
	if os.WriteFile("stdin-eof", []byte("actual EOF"), 0600) != nil {
		return 102
	}
	switch f.Mode {
	case "capabilities":
		_, err = io.WriteString(os.Stdout, "{\"capabilities\":{\"fixture\":true}}\n")
	case "inspect":
		_, err = io.WriteString(os.Stdout, "{\"inspection\":{\"identity\":\"0:1:1\"}}\n")
	case "stream":
		_, err = io.WriteString(os.Stdout, "{\"stream\":true}\n")
	case "no-eof":
		if _, err = io.WriteString(os.Stdout, "{}\n"); err != nil {
			return 103
		}
		if os.WriteFile("reply-written", []byte("JSON without EOF"), 0600) != nil {
			return 103
		}
		time.Sleep(5 * time.Second)
		return 104
	case "stdout-overflow":
		_, err = os.Stdout.Write(append([]byte("{}"), bytes.Repeat([]byte{' '}, helper.MaxResponseBytes-1)...))
	case "stderr-overflow":
		if _, err = os.Stderr.Write(bytes.Repeat([]byte{'e'}, localpeer.MaxDiagnosticsBytes+1)); err == nil {
			_, err = io.WriteString(os.Stdout, "{}\n")
		}
	default:
		return 105
	}
	if err != nil {
		return 106
	}
	return 0
}

func darwinSSHContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func darwinSSHConfig(t *testing.T, f darwinSSHFixture) Config {
	t.Helper()
	// Resolve aliases only for this fixture; never rewrite operator selections
	// or chmod any existing directory outside the newly owned root.
	if os.Getenv("TMPDIR") == "" {
		t.Skip("requires explicit disk-backed TMPDIR")
	}
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(base, "/Users/") {
		t.Skip("requires physical TMPDIR under /Users")
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(base, &fs); err != nil {
		t.Fatal(err)
	}
	fsType := unix.ByteSliceToString(fs.Fstypename[:])
	if !strings.HasPrefix(unix.ByteSliceToString(fs.Mntfromname[:]), "/dev/disk") || (fsType != "apfs" && fsType != "hfs") {
		t.Skip("requires parent-verified physical APFS/HFS disk-backed TMPDIR")
	}
	if fs.Bavail*uint64(fs.Bsize) < 2*localpeer.MaxArtifactBytes {
		t.Skip("insufficient fixture disk space")
	}
	for dir := base; ; dir = filepath.Dir(dir) {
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
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(root, base+"/") {
		t.Fatal("owned fixture escaped physical TMPDIR")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	c := testConfig()
	c.SSHPath = filepath.Join(root, darwinSSHFixtureName)
	c.WorkDir = filepath.Join(root, "work")
	c.HomeDir, c.AuthSocket = "/explicit/home with spaces", "/explicit/auth socket"
	if err := os.Mkdir(c.WorkDir, 0700); err != nil {
		t.Fatal(err)
	}
	name, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Close(); err != nil {
			t.Error(err)
		}
	}()
	st, err := src.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > localpeer.MaxArtifactBytes {
		t.Fatal("native test executable must be regular and at most 128 MiB")
	}
	dst, err := os.OpenFile(c.SSHPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	// Copy signed logical bytes unchanged, without resigning or patching Mach-O.
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, st.Size()))
	if err := errors.Join(copyErr, dst.Close()); err != nil || n != st.Size() {
		t.Fatalf("copy native executable: n=%d err=%v", n, err)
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
	darwinSSHWriteMode(t, c, f)
	return c
}

func darwinSSHWriteMode(t *testing.T, c Config, f darwinSSHFixture) {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.WorkDir, "mode.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func darwinSSHPeer(t *testing.T, c Config) *Peer {
	t.Helper()
	p, err := New(darwinSSHContext(t), testProfile(), c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func darwinSSHNoChild(t *testing.T, c Config) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(c.WorkDir, "started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected child marker: %v", err)
	}
}

func darwinSSHError(t *testing.T, err, category error) {
	t.Helper()
	if !errors.Is(err, category) || len(err.Error()) > 512 || strings.Contains(err.Error(), "/Users/") || strings.Contains(err.Error(), "/remote/") {
		t.Fatalf("expected bounded %v error, got %v", category, err)
	}
}

func darwinSSHReceive(t *testing.T, ctx context.Context, p *Peer) peer.Session {
	t.Helper()
	var s peer.Session
	// LIFO cleanup joins the owned process before TempDir removes its files.
	t.Cleanup(func() {
		if s != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.Abort(cleanupCtx)
		}
	})
	var err error
	s, err = p.StartReceive(ctx, testApproval())
	if err != nil || s == nil {
		t.Fatalf("receive: session=%v err=%v", s, err)
	}
	return s
}

func darwinSSHReceiveCommand() string {
	a := testApproval()
	return "exec '/remote/helper' 'receive' '--root' '/remote/root' '--confirm-root' '0:1:1' '--expect-operation' '11111111-1111-4111-8111-111111111111' '--expect-workspace' '22222222-2222-4222-9222-222222222222' '--expect-incarnation' '33333333-3333-4333-a333-333333333333' '--expect-policy' '" + strings.Repeat("c", 64) + "' '--expect-manifest' '" + strings.Repeat("d", 64) + "' '--confirm-destination-policy' '" + a.DestinationPolicyDigest + "' '--confirm-staging-policy' '" + a.StagingPolicyDigest + "' '--confirm-create' '--quiescent'"
}

func TestDarwinSSHIdentityNoLaunchAndDigestProvenance(t *testing.T) {
	c := darwinSSHConfig(t, darwinSSHFixture{Mode: "capabilities"})
	p := darwinSSHPeer(t, c)
	want := p.bindingIdentity()
	got, err := p.Identity(darwinSSHContext(t))
	if err != nil || got != want || got.HelperDigest != c.RemoteHelperDigest || p.localConfig().Identity.HelperDigest != c.SSHDigest {
		t.Fatalf("identity=%+v err=%v", got, err)
	}
	darwinSSHNoChild(t, c)
	bad := c
	bad.SSHDigest = strings.Repeat("0", 64)
	if rejected, err := New(darwinSSHContext(t), testProfile(), bad); rejected != nil || !errors.Is(err, ErrArtifact) {
		t.Fatalf("changed expected local digest accepted: %v", err)
	} else {
		darwinSSHError(t, err, ErrArtifact)
	}
	p.config.SSHDigest = bad.SSHDigest
	if got, err := p.Identity(darwinSSHContext(t)); got != (peer.Identity{}) || !errors.Is(err, ErrArtifact) {
		t.Fatalf("stale digest identity=%+v err=%v", got, err)
	}
	if result, err := p.Control(darwinSSHContext(t), peer.ControlRequest{Kind: "capabilities"}); result.EOF || !errors.Is(err, ErrArtifact) {
		t.Fatalf("changed digest launched: %+v %v", result, err)
	}
	darwinSSHNoChild(t, c)
}

func TestDarwinSSHControlMapping(t *testing.T) {
	t.Setenv("SSH_ASKPASS", "/must/not/run")
	t.Setenv("DISPLAY", "must-not-inherit")
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		for _, kind := range []string{"capabilities", "inspect-root"} {
			t.Run(family+"/"+kind, func(t *testing.T) {
				f := darwinSSHFixture{Mode: "capabilities", Family: family, Host: "chosen-alias", Command: "exec '/remote/he'\\''lper $(never); space' 'capabilities'"}
				r := peer.ControlRequest{Kind: kind}
				want := "{\"capabilities\":{\"fixture\":true}}\n"
				if kind == "inspect-root" {
					f.Mode = "inspect"
					f.Command = "exec '/remote/he'\\''lper $(never); space' 'inspect-root' '--root' '/remote/root'"
					r.Root = "/remote/root"
					want = "{\"inspection\":{\"identity\":\"0:1:1\"}}\n"
				}
				c := darwinSSHConfig(t, f)
				c.RemoteHelperPath = "/remote/he'lper $(never); space"
				profile := testProfile()
				profile.Remote.AddressFamily, profile.Remote.SSHHost = family, "chosen-alias"
				p, err := New(darwinSSHContext(t), profile, c)
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					result, err := p.Control(darwinSSHContext(t), r)
					if err != nil || !result.EOF || !result.Exit.Known || result.Exit.Code != 0 || string(result.Output) != want {
						t.Fatalf("control=%+v err=%v", result, err)
					}
				}
			})
		}
	}
}

func TestDarwinSSHInvalidRequestsNoChild(t *testing.T) {
	c := darwinSSHConfig(t, darwinSSHFixture{Mode: "capabilities"})
	p := darwinSSHPeer(t, c)
	for _, root := range []string{"/other", "/remote/root/", ""} {
		result, err := p.Control(darwinSSHContext(t), peer.ControlRequest{Kind: "inspect-root", Root: root})
		darwinSSHError(t, err, ErrRequest)
		if result.EOF || result.Exit.Known || len(result.Output) != 0 {
			t.Fatal("invalid root returned success-looking result")
		}
	}
	for _, wrongRoot := range []bool{false, true} {
		a := testApproval()
		if wrongRoot {
			a.Root.Path = "/other"
		} else {
			a.Confirmed = false
		}
		s, err := p.StartReceive(darwinSSHContext(t), a)
		if s != nil {
			_ = s.Abort(darwinSSHContext(t))
			t.Fatal("invalid approval launched")
		}
		darwinSSHError(t, err, ErrRequest)
	}
	darwinSSHNoChild(t, c)
}

func TestDarwinSSHReceiveHalfCloseEOFAndWait(t *testing.T) {
	c := darwinSSHConfig(t, darwinSSHFixture{Mode: "stream", Command: darwinSSHReceiveCommand()})
	p := darwinSSHPeer(t, c)
	ctx := darwinSSHContext(t)
	s := darwinSSHReceive(t, ctx, p)
	if _, err := p.Identity(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("live receive lost lease: %v", err)
	}
	if _, err := io.WriteString(s.Input(), "inert stream payload\x00"); err != nil {
		t.Fatal(err)
	}
	if err := s.Input().Close(); err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(s.Output())
	closeErr := s.Output().Close()
	exit, waitErr := s.Wait(ctx)
	if readErr != nil || closeErr != nil || waitErr != nil || !exit.Known || exit.Code != 0 || string(data) != "{\"stream\":true}\n" {
		t.Fatalf("reply=%q read=%v close=%v exit=%+v wait=%v", data, readErr, closeErr, exit, waitErr)
	}
	if data, err := os.ReadFile(filepath.Join(c.WorkDir, "stdin-eof")); err != nil || string(data) != "actual EOF" {
		t.Fatalf("fixture did not observe stdin EOF: %q %v", data, err)
	}
	if _, err := p.Identity(darwinSSHContext(t)); err != nil {
		t.Fatalf("receive retained lease: %v", err)
	}
}

func TestDarwinSSHNoEOFCancellationAndReuse(t *testing.T) {
	c := darwinSSHConfig(t, darwinSSHFixture{Mode: "no-eof", Command: darwinSSHReceiveCommand()})
	p := darwinSSHPeer(t, c)
	ctx, cancel := context.WithCancel(darwinSSHContext(t))
	t.Cleanup(cancel)
	s := darwinSSHReceive(t, ctx, p)
	if err := s.Input().Close(); err != nil {
		t.Fatal(err)
	}
	prefix := make([]byte, 3)
	if _, err := io.ReadFull(s.Output(), prefix); err != nil || string(prefix) != "{}\n" {
		t.Fatalf("JSON prefix=%q err=%v", prefix, err)
	}
	var readErr error
	var tail []byte
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.Abort(cleanupCtx)
		<-done // Join the sole I/O worker, including assertion-failure paths.
	})
	go func() {
		defer close(done)
		tail, readErr = io.ReadAll(s.Output())
	}()
	select {
	case <-done:
		t.Fatal("complete JSON was incorrectly treated as actual EOF")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-done
	closeErr := s.Output().Close()
	exit, waitErr := s.Wait(darwinSSHContext(t))
	if readErr == nil || errors.Is(readErr, io.EOF) || len(tail) != 0 || !exit.Known {
		t.Fatalf("canceled read=%v tail=%q exit=%+v close=%v", readErr, tail, exit, closeErr)
	}
	darwinSSHError(t, waitErr, context.Canceled)
	_ = s.Abort(darwinSSHContext(t))
	darwinSSHWriteMode(t, c, darwinSSHFixture{Mode: "capabilities", Host: "trusted-alias", Family: "auto", Command: "exec '/remote/helper' 'capabilities'", Home: c.HomeDir, AuthSocket: c.AuthSocket})
	result, err := p.Control(darwinSSHContext(t), peer.ControlRequest{Kind: "capabilities"})
	if err != nil || !result.EOF || !result.Exit.Known || result.Exit.Code != 0 {
		t.Fatalf("lease not reusable after abort: %+v %v", result, err)
	}
}

func TestDarwinSSHControlRequiresActualEOF(t *testing.T) {
	c := darwinSSHConfig(t, darwinSSHFixture{Mode: "no-eof"})
	p := darwinSSHPeer(t, c)
	ctx, cancel := context.WithCancel(darwinSSHContext(t))
	var result peer.ControlResult
	var controlErr error
	done := make(chan struct{})
	// Control owns and joins its session; join the caller before TempDir cleanup.
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		result, controlErr = p.Control(ctx, peer.ControlRequest{Kind: "capabilities"})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(c.WorkDir, "reply-written")); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-done:
			t.Fatalf("control ended before fixture reply: %v", controlErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture did not emit JSON within budget")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("control accepted JSON without actual EOF")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-done
	darwinSSHError(t, controlErr, context.Canceled)
	if result.EOF || result.Exit.Known || len(result.Output) != 0 {
		t.Fatalf("cancellation returned success-looking result: %+v", result)
	}
	if _, err := p.Identity(darwinSSHContext(t)); err != nil {
		t.Fatalf("canceled control retained lease: %v", err)
	}
}

func TestDarwinSSHControlOverflow(t *testing.T) {
	for _, mode := range []string{"stdout-overflow", "stderr-overflow"} {
		t.Run(mode, func(t *testing.T) {
			c := darwinSSHConfig(t, darwinSSHFixture{Mode: mode})
			p := darwinSSHPeer(t, c)
			result, err := p.Control(darwinSSHContext(t), peer.ControlRequest{Kind: "capabilities"})
			category := ErrProcess
			if mode == "stderr-overflow" {
				category = ErrDiagnostics
			}
			darwinSSHError(t, err, category)
			if result.EOF || result.Exit.Known || len(result.Output) != 0 {
				t.Fatalf("overflow returned success-looking result: %+v", result)
			}
			if _, err := p.Identity(darwinSSHContext(t)); err != nil {
				t.Fatalf("overflow retained lease: %v", err)
			}
		})
	}
}
