package sshpeer

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/transfer"
)

func testProfile() start.Profile {
	return start.Profile{Contract: start.ProfileContract, Version: start.Version, ID: "ssh-test", Revision: 1,
		SourceDir: "/source", WorktreeParent: "/worktrees", OperationRoot: "/operations", LifecycleStateRoot: "/state", LifecycleDataRoot: "/data",
		Remote: start.Remote{SSHHost: "trusted-alias", AddressFamily: "auto", Root: "/remote/root"},
		Policy: start.Policy{Paths: []string{"file"}, Excluded: []string{}}}
}

func testConfig() Config {
	return Config{SSHPath: "/nonexistent/ssh", SSHDigest: strings.Repeat("a", 64), RemoteHelperPath: "/remote/helper", RemoteHelperDigest: strings.Repeat("b", 64), WorkDir: "/nonexistent/work", HomeDir: "/home/operator"}
}

func testPeer() *Peer {
	profile := testProfile()
	digest, err := profile.Digest()
	if err != nil {
		panic(err)
	}
	p := &Peer{config: testConfig(), remote: profile.Remote, profileDigest: digest, valid: true}
	p.identity = p.bindingIdentity()
	return p
}

func testApproval() destination.ReceiveApproval {
	return destination.ReceiveApproval{Confirmed: true, Quiescent: true, Root: destination.RootRef{Path: "/remote/root", Identity: "0:1:1"},
		Expected:                transfer.Expected{OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-9222-222222222222", Incarnation: "33333333-3333-4333-a333-333333333333", PolicyDigest: strings.Repeat("c", 64), ManifestDigest: strings.Repeat("d", 64)},
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
}

// Spell the policy independently so accidental omissions in production fail tests.
func expectedOptions() []string {
	return []string{"-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "NoHostAuthenticationForLocalhost=no", "-o", "UpdateHostKeys=no", "-o", "VerifyHostKeyDNS=no", "-o", "ConnectionAttempts=1", "-o", "ConnectTimeout=10", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "SessionType=default", "-o", "ForkAfterAuthentication=no", "-o", "StdinNull=no"}
}

func TestFixedArgvAndEnvironment(t *testing.T) {
	p := testPeer()
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		p.remote.AddressFamily = family
		got, err := p.argv([]string{"inspect-root", "--root", p.remote.Root})
		want := expectedOptions()
		switch family {
		case "auto":
			want = append(want, "-o", "AddressFamily=any")
		case "ipv4":
			want = append(want, "-4")
		case "ipv6":
			want = append(want, "-6")
		}
		want = append(want, "trusted-alias", "exec '/remote/helper' 'inspect-root' '--root' '/remote/root'")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("argv=%q err=%v", got, err)
		}
		got[0] = "mutated"
		if !reflect.DeepEqual(fixedOptions(), expectedOptions()) {
			t.Fatal("mutable shared options")
		}
	}
	t.Setenv("SSH_ASKPASS", "must-not-inherit")
	t.Setenv("DISPLAY", "must-not-inherit")
	t.Setenv("LD_PRELOAD", "must-not-inherit")
	want := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=/home/operator", "TMPDIR=/nonexistent/work"}
	if !reflect.DeepEqual(p.environment(), want) {
		t.Fatal("unexpected environment")
	}
	p.config.AuthSocket = "/run/user/auth socket"
	want = append(want, "SSH_AUTH_SOCK=/run/user/auth socket")
	if !reflect.DeepEqual(p.environment(), want) {
		t.Fatal("unexpected agent environment")
	}
}

func TestQuotedCommandAndBounds(t *testing.T) {
	got, err := command("/remote/he'lper $()`; space", []string{"inspect-root", "--root", "/remote/it's $(touch nope);*"})
	want := "exec '/remote/he'\\''lper $()`; space' 'inspect-root' '--root' '/remote/it'\\''s $(touch nope);*'"
	if err != nil || got != want {
		t.Fatalf("command=%q err=%v", got, err)
	}
	for _, args := range [][]string{{strings.Repeat("a", 64<<10)}, {strings.Repeat("'", 20<<10)}, {"nul\x00"}, {strings.Repeat("a", 32<<10), strings.Repeat("b", 32<<10)}} {
		if _, err := command("/helper", args); !errors.Is(err, ErrRequest) {
			t.Fatal("unbounded command accepted")
		}
	}
	// Quote expansion is counted exactly, including fixed exec and separators.
	got, err = command("/h", []string{strings.Repeat("a", (64<<10)-12)})
	if err != nil || len(got) != 64<<10 {
		t.Fatalf("boundary len=%d err=%v", len(got), err)
	}
	p := testPeer()
	if _, err := p.argv([]string{strings.Repeat("a", (64<<10)-13)}); err == nil {
		t.Fatal("aggregate argv bound ignored")
	}
}

func TestPathValidation(t *testing.T) {
	for _, s := range []string{"/helper", "/dir/a'b \"$();*`", "/dir/caf\u00e9", "/" + strings.Repeat("a", 4095)} {
		if !validPath(s, false) {
			t.Fatalf("valid path rejected %q", s)
		}
	}
	for _, s := range []string{"", "/", "relative", "/a/..", "/a/../b", "/a//b", "/a/./b", "/a/", "/a\\b", "/a\x00", "/a\n", "/a\x7f", "/a\u0085", "/a\u200b", "/\xff", "/" + strings.Repeat("a", 4096)} {
		if validPath(s, false) {
			t.Fatalf("unsafe path accepted %q", s)
		}
	}
	if !validPath("/", true) {
		t.Fatal("absolute HOME root rejected")
	}
}

func TestTypedRequestConfinement(t *testing.T) {
	p := testPeer()
	for _, r := range []peer.ControlRequest{{Kind: "capabilities", Root: "/remote/root"}, {Kind: "inspect-root"}, {Kind: "inspect-root", Root: "/other"}, {Kind: "inspect-root", Root: "/remote/root/"}, {Kind: "--proxy-command=evil"}, {Kind: "capabilities; evil"}, {Kind: "receive"}} {
		if _, err := p.controlArgs(r); !errors.Is(err, ErrRequest) {
			t.Fatalf("accepted %+v", r)
		}
		if result, err := p.Control(context.Background(), r); !errors.Is(err, ErrRequest) || result.EOF {
			t.Fatalf("invalid control=%+v %v", result, err)
		}
	}
	for _, r := range []peer.ControlRequest{{Kind: "capabilities"}, {Kind: "inspect-root", Root: "/remote/root"}} {
		if _, err := p.controlArgs(r); err != nil {
			t.Fatal(err)
		}
	}
	a := testApproval()
	e := a.Expected
	want := []string{"receive", "--root", a.Root.Path, "--confirm-root", a.Root.Identity, "--expect-operation", e.OperationID, "--expect-workspace", e.WorkspaceID, "--expect-incarnation", e.Incarnation, "--expect-policy", e.PolicyDigest, "--expect-manifest", e.ManifestDigest, "--confirm-destination-policy", a.DestinationPolicyDigest, "--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}
	if got, err := p.receiveArgs(a); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("approval mapping %q %v", got, err)
	}
	for _, change := range []func(*destination.ReceiveApproval){
		func(a *destination.ReceiveApproval) { a.Root.Path = "/other" },
		func(a *destination.ReceiveApproval) { a.Root.Identity = "" },
		func(a *destination.ReceiveApproval) { a.Confirmed = false },
		func(a *destination.ReceiveApproval) { a.Quiescent = false },
		func(a *destination.ReceiveApproval) { a.Expected.OperationID = "evil;command" },
		func(a *destination.ReceiveApproval) { a.Expected.WorkspaceID = "" },
		func(a *destination.ReceiveApproval) { a.Expected.Incarnation = "" },
		func(a *destination.ReceiveApproval) { a.Expected.ManifestDigest = "" },
		func(a *destination.ReceiveApproval) { a.Expected.PolicyDigest = "" },
		func(a *destination.ReceiveApproval) { a.DestinationPolicyDigest = "" },
		func(a *destination.ReceiveApproval) { a.StagingPolicyDigest = "" },
	} {
		a := testApproval()
		change(&a)
		if s, err := p.StartReceive(context.Background(), a); s != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("invalid approval launched: %v", err)
		}
	}
}

func TestProfileAndConfigRejectedBeforeArtifactIO(t *testing.T) {
	for _, change := range []func(*start.Profile){
		func(p *start.Profile) { p.Contract = "unknown" }, func(p *start.Profile) { p.Version++ },
		func(p *start.Profile) { p.Revision = 0 }, func(p *start.Profile) { p.Policy.Paths = nil },
		func(p *start.Profile) { p.Remote.Root = "/" }, func(p *start.Profile) { p.Remote.AddressFamily = "-4" },
		func(p *start.Profile) { p.Remote.SSHHost = "-oProxyCommand=evil" },
		func(p *start.Profile) { p.Remote.SSHHost = "host command" },
		func(p *start.Profile) { p.Remote.SSHHost = "user@host" },
		func(p *start.Profile) { p.Remote.SSHHost = "host;evil" },
	} {
		profile := testProfile()
		change(&profile)
		if p, err := New(context.Background(), profile, testConfig()); p != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("invalid profile accepted: %v", err)
		}
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.HomeDir = "" }, func(c *Config) { c.HomeDir = "/home/../other" },
		func(c *Config) { c.AuthSocket = "relative" }, func(c *Config) { c.AuthSocket = "/a\n" },
		func(c *Config) { c.SSHDigest = "bad" }, func(c *Config) { c.RemoteHelperDigest = "" },
		func(c *Config) { c.RemoteHelperPath = "/a/../helper" }, func(c *Config) { c.RemoteHelperPath = "/" },
		func(c *Config) { c.WorkDir = "relative" }, func(c *Config) { c.SSHPath = "ssh" },
	} {
		c := testConfig()
		change(&c)
		if p, err := New(context.Background(), testProfile(), c); p != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("invalid config accepted: %v", err)
		}
	}
}

func TestCompleteDeterministicIdentityBinding(t *testing.T) {
	base := testPeer()
	if !validDigest(base.identity.ID) || base.identity.HelperDigest != base.config.RemoteHelperDigest || base.bindingIdentity() != base.identity {
		t.Fatal("unstable or invalid identity")
	}
	for _, change := range []func(*Peer){
		func(p *Peer) { p.profileDigest = strings.Repeat("e", 64) },
		func(p *Peer) { p.remote.SSHHost = "other" }, func(p *Peer) { p.remote.AddressFamily = "ipv6" }, func(p *Peer) { p.remote.Root = "/other" },
		func(p *Peer) { p.config.SSHPath = "/other/ssh" }, func(p *Peer) { p.config.SSHDigest = strings.Repeat("e", 64) },
		func(p *Peer) { p.config.RemoteHelperPath = "/other/helper" }, func(p *Peer) { p.config.RemoteHelperDigest = strings.Repeat("e", 64) },
		func(p *Peer) { p.config.HomeDir = "/other/home" }, func(p *Peer) { p.config.WorkDir = "/other/work" }, func(p *Peer) { p.config.AuthSocket = "/other/agent" },
	} {
		p := *base
		change(&p)
		if p.bindingIdentity().ID == base.identity.ID {
			t.Fatal("binding selection omitted")
		}
	}
}

func TestNilAndCanceledFailClosed(t *testing.T) {
	for _, p := range []*Peer{nil, {}, testPeer()} {
		if _, err := p.Identity(nil); !errors.Is(err, ErrRequest) {
			t.Fatal(err)
		}
		if _, err := p.Control(nil, peer.ControlRequest{Kind: "capabilities"}); !errors.Is(err, ErrRequest) {
			t.Fatal(err)
		}
		if s, err := p.StartReceive(nil, testApproval()); s != nil || !errors.Is(err, ErrRequest) {
			t.Fatal(err)
		}
	}
	if _, err := New(nil, testProfile(), testConfig()); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(ctx, testProfile(), testConfig()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p := testPeer()
	if _, err := p.Control(ctx, peer.ControlRequest{Kind: "capabilities"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := p.StartReceive(ctx, testApproval()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBoundedErrorsPreserveCategoriesNotDetails(t *testing.T) {
	if boundedError(nil) != nil {
		t.Fatal("nil error changed")
	}
	err := boundedError(errors.Join(ErrArtifact, context.Canceled, errors.New("secret path and remote stderr")))
	if !errors.Is(err, ErrArtifact) || !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsafe error mapping: %v", err)
	}
	if !errors.Is(boundedError(errors.New("unrecognized secret failure")), ErrProcess) {
		t.Fatal("unknown error accepted")
	}
}
