package sshpeer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/remotecollect"
)

func collectTestConfig() CollectConfig {
	c := testConfig()
	return CollectConfig{SSHPath: c.SSHPath, SSHDigest: c.SSHDigest,
		RemoteCollectHelperPath: "/remote/collect helper", RemoteCollectHelperDigest: strings.Repeat("c", 64),
		WorkDir: c.WorkDir, HomeDir: c.HomeDir, AuthSocket: c.AuthSocket}
}

func collectTestPeer() *CollectPeer {
	profile := testProfile()
	digest, _ := profile.Digest()
	p := &CollectPeer{config: collectTestConfig(), remote: profile.Remote, profileDigest: digest, valid: true}
	p.identity = p.bindingIdentity()
	return p
}

func collectTestIntent(count int) remotecollect.Intent {
	base := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: strings.Repeat("a", 64), Files: []handoff.File{}}
	paths := []string{}
	empty := sha256.Sum256(nil)
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("file-%04d-%s", i, strings.Repeat("x", 90))
		paths = append(paths, name)
		base.Files = append(base.Files, handoff.File{Path: name, SHA256: hex.EncodeToString(empty[:]), Mode: handoff.Regular})
	}
	digest, _ := base.Digest()
	receipt := destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: base.PolicyDigest, ManifestDigest: digest,
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), Files: count, Bytes: 0}
	return remotecollect.Intent{Contract: remotecollect.IntentContract, Version: remotecollect.Version,
		RootPath: "/remote/root", RootIdentity: "1:2:3", Receipt: receipt, Baseline: base,
		CaptureID: "44444444-4444-4444-8444-444444444444", PolicyDigest: strings.Repeat("b", 64), Paths: paths, Excluded: []string{}}
}

func TestCollectIdentityBindings(t *testing.T) {
	p := collectTestPeer()
	want := p.bindingIdentity()
	if want.HelperDigest != p.config.RemoteCollectHelperDigest || p.localConfig().Identity.HelperDigest != p.config.SSHDigest || want.ID == testPeer().identity.ID {
		t.Fatal("collect and legacy/local provenance were conflated")
	}
	for _, mutate := range []func(*CollectPeer){
		func(p *CollectPeer) { p.profileDigest = strings.Repeat("d", 64) },
		func(p *CollectPeer) { p.remote.SSHHost = "selected-other" },
		func(p *CollectPeer) { p.remote.AddressFamily = "ipv4" },
		func(p *CollectPeer) { p.remote.Root = "/other/root" },
		func(p *CollectPeer) { p.config.SSHPath += "-other" },
		func(p *CollectPeer) { p.config.SSHDigest = strings.Repeat("d", 64) },
		func(p *CollectPeer) { p.config.RemoteCollectHelperPath += "-other" },
		func(p *CollectPeer) { p.config.RemoteCollectHelperDigest = strings.Repeat("d", 64) },
		func(p *CollectPeer) { p.config.WorkDir += "-other" },
		func(p *CollectPeer) { p.config.HomeDir += "-other" },
		func(p *CollectPeer) { p.config.AuthSocket = "/auth/socket" },
	} {
		copy := *p
		mutate(&copy)
		if copy.bindingIdentity().ID == want.ID {
			t.Fatal("selection omitted from identity")
		}
	}
	if collecthelper.MaxResponseBytes != 128<<10 || helper.MaxResponseBytes != 64<<10 || CollectMaxWireBytes != handoff.MaxTotalBytes+remotecollect.MaxHeaderBytes+handoff.MaxManifestBytes+4096 {
		t.Fatal("collect limits changed or leaked into legacy")
	}
}

func TestCollectArgvAndEnvironment(t *testing.T) {
	p := collectTestPeer()
	p.config.RemoteCollectHelperPath = "/remote/it's $(never); helper"
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		p.remote.AddressFamily, p.remote.SSHHost = family, "only-selected-alias"
		got, err := p.argv([]string{"review"})
		want := expectedOptions()
		switch family {
		case "auto":
			want = append(want, "-o", "AddressFamily=any")
		case "ipv4":
			want = append(want, "-4")
		case "ipv6":
			want = append(want, "-6")
		}
		want = append(want, "only-selected-alias", "exec '/remote/it'\\''s $(never); helper' 'review'")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("argv=%q err=%v", got, err)
		}
	}
	wantEnv := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + p.config.HomeDir, "TMPDIR=" + p.config.WorkDir}
	if !reflect.DeepEqual(p.environment(), wantEnv) {
		t.Fatal("unexpected environment")
	}
	p.config.AuthSocket = "/auth/socket"
	if !reflect.DeepEqual(p.environment(), append(wantEnv, "SSH_AUTH_SOCK=/auth/socket")) {
		t.Fatal("unexpected agent environment")
	}
}

func TestCollectInvalidAndNilNoEffects(t *testing.T) {
	ctx := context.Background()
	i := collectTestIntent(1)
	d, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	p := collectTestPeer() // Nonexistent local artifacts must never be inspected.
	for _, flags := range []struct {
		confirm string
		ack, q  bool
	}{{"", true, true}, {d, false, true}, {d, true, false}, {strings.Repeat("0", 64), true, true}} {
		if s, err := p.StartCapture(ctx, i, flags.confirm, flags.ack, flags.q); s != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("unauthorized capture: %v %v", s, err)
		}
	}
	i.RootPath = "/other/root"
	if r, err := p.Review(ctx, i); !errors.Is(err, ErrRequest) || r.EOF {
		t.Fatal("review root mismatch accepted")
	}
	d, _ = i.Digest()
	if s, err := p.StartCapture(ctx, i, d, true, true); s != nil || !errors.Is(err, ErrRequest) {
		t.Fatal("capture root mismatch accepted")
	}
	for _, p := range []*CollectPeer{nil, {}, collectTestPeer()} {
		if r, err := p.Capabilities(nil); !errors.Is(err, ErrRequest) || r.EOF || r.Exit.Known || len(r.Output) != 0 {
			t.Fatal("nil context accepted")
		}
		if _, err := p.Identity(nil); !errors.Is(err, ErrRequest) {
			t.Fatal("nil identity context accepted")
		}
		if s, err := p.StartCapture(nil, i, d, true, true); s != nil || !errors.Is(err, ErrRequest) {
			t.Fatal("nil capture context accepted")
		}
	}
	for _, mutate := range []func(*CollectConfig){
		func(c *CollectConfig) { c.RemoteCollectHelperPath = "relative" },
		func(c *CollectConfig) { c.RemoteCollectHelperDigest = "bad" },
		func(c *CollectConfig) { c.AuthSocket = "relative" },
	} {
		c := collectTestConfig()
		mutate(&c)
		if p, err := NewCollect(ctx, testProfile(), c); p != nil || !errors.Is(err, ErrRequest) {
			t.Fatal("invalid config reached artifacts")
		}
	}
	profile := testProfile()
	profile.Version = 2
	if p, err := NewCollect(ctx, profile, collectTestConfig()); p != nil || !errors.Is(err, ErrRequest) {
		t.Fatal("unresolved/non-v1 profile accepted")
	}
}
