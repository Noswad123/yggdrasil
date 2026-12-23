package sshpeer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/start"
)

// CollectMaxWireBytes includes both metadata layers and their framing, not just
// file contents. Capture is streamed; this is not an allocation size.
const CollectMaxWireBytes = handoff.MaxTotalBytes + remotecollect.MaxHeaderBytes + handoff.MaxManifestBytes + 4096

const collectControlTimeout = 30 * time.Second

type CollectConfig struct {
	SSHPath, SSHDigest                                 string
	RemoteCollectHelperPath, RemoteCollectHelperDigest string
	WorkDir, HomeDir, AuthSocket                       string
}

// CollectPeer is a typed source client, deliberately not a peer.Transport.
// Existing SSH configuration remains trusted, just as in the legacy transport.
type CollectPeer struct {
	config        CollectConfig
	remote        start.Remote
	profileDigest string
	identity      peer.Identity
	valid         bool
}

// NewCollect accepts only an already resolved v1 profile. It inspects local
// executable/work artifacts and the observation facility, never SSH config,
// source roots, remote helpers or the network. The native launcher supports
// Linux amd64/arm64 and a Darwin arm64 client candidate, not Darwin production.
func NewCollect(ctx context.Context, profile start.Profile, config CollectConfig) (*CollectPeer, error) {
	if ctx == nil {
		return nil, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	digest, err := profile.Digest()
	if err != nil || !validDigest(config.SSHDigest) || !validDigest(config.RemoteCollectHelperDigest) ||
		!validPath(config.SSHPath, false) || !validPath(config.RemoteCollectHelperPath, false) ||
		!validPath(config.WorkDir, false) || !validPath(config.HomeDir, true) ||
		(config.AuthSocket != "" && !validPath(config.AuthSocket, false)) {
		return nil, ErrRequest
	}
	p := &CollectPeer{config: config, remote: profile.Remote, profileDigest: digest, valid: true}
	p.identity = p.bindingIdentity()
	if err := localpeer.InspectPinned(ctx, p.localConfig()); err != nil {
		return nil, boundedError(err)
	}
	return p, nil
}

func (p *CollectPeer) bindingIdentity() peer.Identity {
	data, _ := json.Marshal(struct {
		Contract                              string
		ProfileDigest                         string
		Remote                                start.Remote
		Config                                CollectConfig
		Options                               []string
		Policy                                string
		ControlTimeout, CaptureTimeout        time.Duration
		MaxResponseBytes, MaxDiagnosticsBytes int
		MaxIntentBytes, MaxHeaderBytes        int
		MaxWireBytes                          int64
	}{"ygg.handoff.sshpeer.collect.identity.v1", p.profileDigest, p.remote, p.config, fixedOptions(),
		"posix-exec-single-quote-v1;command<=64KiB;argv-env<=64KiB/256;typed-capabilities-review-capture;explicit-confirm-ack-quiescent;actual-EOF-exit-upload-close;PATH=/usr/bin:/bin;LANG=C;LC_ALL=C;HOME=config;TMPDIR=work;SSH_AUTH_SOCK=optional",
		collectControlTimeout, remotecollect.MaxDuration, collecthelper.MaxResponseBytes, localpeer.MaxDiagnosticsBytes,
		remotecollect.MaxIntentBytes, remotecollect.MaxHeaderBytes, CollectMaxWireBytes})
	sum := sha256.Sum256(data)
	return peer.Identity{ID: hex.EncodeToString(sum[:]), HelperDigest: p.config.RemoteCollectHelperDigest}
}

func (p *CollectPeer) localConfig() localpeer.Config {
	return localpeer.Config{Identity: peer.Identity{ID: p.identity.ID, HelperDigest: p.config.SSHDigest}, HelperPath: p.config.SSHPath, WorkDir: p.config.WorkDir}
}

// Identity freshly inspects the local pin. HelperDigest is the EXPECTED remote
// collect helper's configured provenance only, never remote attestation.
func (p *CollectPeer) Identity(ctx context.Context) (peer.Identity, error) {
	if p == nil || !p.valid || ctx == nil {
		return peer.Identity{}, ErrRequest
	}
	if err := localpeer.InspectPinned(ctx, p.localConfig()); err != nil {
		return peer.Identity{}, boundedError(err)
	}
	return p.identity, nil
}

func (p *CollectPeer) environment() []string {
	env := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + p.config.HomeDir, "TMPDIR=" + p.config.WorkDir}
	if p.config.AuthSocket != "" {
		env = append(env, "SSH_AUTH_SOCK="+p.config.AuthSocket)
	}
	return env
}

func (p *CollectPeer) argv(args []string) ([]string, error) {
	remoteCommand, err := command(p.config.RemoteCollectHelperPath, args)
	if err != nil {
		return nil, err
	}
	argv := fixedOptions()
	switch p.remote.AddressFamily {
	case "ipv4":
		argv = append(argv, "-4")
	case "ipv6":
		argv = append(argv, "-6")
	case "auto":
		argv = append(argv, "-o", "AddressFamily=any")
	default:
		return nil, ErrRequest
	}
	argv = append(argv, p.remote.SSHHost, remoteCommand)
	total := 0
	for _, arg := range argv {
		if len(arg) >= (64<<10)-total {
			return nil, ErrRequest
		}
		total += len(arg) + 1
	}
	return argv, nil
}

func (p *CollectPeer) launch(ctx context.Context, args []string, budget time.Duration) (peer.Session, error) {
	argv, err := p.argv(args)
	if err != nil {
		return nil, err
	}
	s, err := localpeer.LaunchPinned(ctx, p.localConfig(), localpeer.Invocation{Args: argv, Env: p.environment(), Budget: budget})
	return s, boundedError(err)
}

func (p *CollectPeer) validateIntent(intent remotecollect.Intent) error {
	if intent.RootPath != p.remote.Root {
		return ErrRequest
	}
	digest, err := intent.Digest()
	if err != nil || !validDigest(digest) {
		return ErrRequest
	}
	return nil
}

// StartCapture does not upload intent. The owner must concurrently upload the
// bounded intent, half-close input, consume stdout, then observe Wait's result.
// A nonnil session returned alongside an error still owns Wait/Abort cleanup.
func (p *CollectPeer) StartCapture(ctx context.Context, intent remotecollect.Intent, confirm string, acknowledgeWorkspace, quiescent bool) (peer.Session, error) {
	if p == nil || !p.valid || ctx == nil {
		return nil, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.validateIntent(intent) != nil {
		return nil, ErrRequest
	}
	if _, err := intent.Authorize(confirm, acknowledgeWorkspace, quiescent); err != nil {
		return nil, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, remotecollect.MaxDuration)
	raw, err := p.launch(ctx, []string{"capture", "--confirm-intent", confirm, "--acknowledge-workspace", "--quiescent"}, remotecollect.MaxDuration)
	if raw == nil {
		cancel()
		return nil, err
	}
	return newCollectSession(raw, cancel, CollectMaxWireBytes), err
}
