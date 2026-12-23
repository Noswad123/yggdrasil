// Package sshpeer transports typed helper requests through an explicitly pinned
// local SSH executable. Existing user/system SSH configuration is trusted: Match
// exec, Include, ProxyCommand and ProxyJump are not sandboxed by the fixed flags.
// Identity binds selections, not configuration contents or remote attestation.
package sshpeer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/start"
)

var (
	ErrRequest     = localpeer.ErrRequest
	ErrArtifact    = localpeer.ErrArtifact
	ErrBusy        = localpeer.ErrBusy
	ErrUnsupported = localpeer.ErrUnsupported
	ErrProcess     = localpeer.ErrProcess
	ErrDiagnostics = localpeer.ErrDiagnostics
)

type Config struct {
	SSHPath, SSHDigest                   string
	RemoteHelperPath, RemoteHelperDigest string
	WorkDir, HomeDir, AuthSocket         string
}

type Peer struct {
	config        Config
	remote        start.Remote
	profileDigest string
	identity      peer.Identity
	valid         bool
}

var _ peer.Transport = (*Peer)(nil)

// New validates a resolved v1 profile without inspecting any source/destination
// root, reading SSH configuration, launching children or contacting the network.
// The only artifact I/O is localpeer's pinned local executable/work inspection
// and native observation-facility probe. This does not enable localpeer's typed
// local-helper transport on Darwin.
func New(ctx context.Context, profile start.Profile, config Config) (*Peer, error) {
	if ctx == nil {
		return nil, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	digest, err := profile.Digest()
	if err != nil {
		return nil, ErrRequest
	}
	if !validDigest(config.SSHDigest) || !validDigest(config.RemoteHelperDigest) ||
		!validPath(config.RemoteHelperPath, false) || !validPath(config.HomeDir, true) ||
		!validPath(config.SSHPath, false) || !validPath(config.WorkDir, false) ||
		(config.AuthSocket != "" && !validPath(config.AuthSocket, false)) {
		return nil, ErrRequest
	}
	// Retain value-only selections and the digest, never the profile's policy slices.
	p := &Peer{config: config, remote: profile.Remote, profileDigest: digest, valid: true}
	p.identity = p.bindingIdentity()
	if err := localpeer.InspectPinned(ctx, p.localConfig()); err != nil {
		return nil, boundedError(err)
	}
	return p, nil
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validPath(s string, allowRoot bool) bool {
	if len(s) == 0 || len(s) > 4096 || !utf8.ValidString(s) || s[0] != '/' ||
		(!allowRoot && s == "/") || path.Clean(s) != s || strings.ContainsRune(s, '\\') {
		return false
	}
	for _, c := range s {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return false
		}
	}
	return true
}

func (p *Peer) localConfig() localpeer.Config {
	return localpeer.Config{Identity: peer.Identity{ID: p.identity.ID, HelperDigest: p.config.SSHDigest}, HelperPath: p.config.SSHPath, WorkDir: p.config.WorkDir}
}

func (p *Peer) bindingIdentity() peer.Identity {
	// A versioned, unambiguous encoding binds every selection and fixed policy.
	data, _ := json.Marshal(struct {
		Contract                              string
		ProfileDigest                         string
		Remote                                start.Remote
		Config                                Config
		Options                               []string
		Policy                                string
		ControlTimeout, ReceiveTimeout        time.Duration
		MaxResponseBytes, MaxDiagnosticsBytes int
	}{"ygg.handoff.sshpeer.identity.v1", p.profileDigest, p.remote, p.config, fixedOptions(),
		"posix-exec-single-quote-v1;typed-requests;PATH=/usr/bin:/bin;LANG=C;LC_ALL=C;HOME=config;TMPDIR=work;SSH_AUTH_SOCK=optional",
		30 * time.Second, helper.AttemptTimeout, helper.MaxResponseBytes, localpeer.MaxDiagnosticsBytes})
	sum := sha256.Sum256(data)
	return peer.Identity{ID: hex.EncodeToString(sum[:]), HelperDigest: p.config.RemoteHelperDigest}
}

// Identity freshly verifies the local SSH artifact. RemoteHelperDigest is solely
// configured provenance; no remote hash or binary attestation is performed.
func (p *Peer) Identity(ctx context.Context) (peer.Identity, error) {
	if p == nil || !p.valid || ctx == nil {
		return peer.Identity{}, ErrRequest
	}
	if err := localpeer.InspectPinned(ctx, p.localConfig()); err != nil {
		return peer.Identity{}, boundedError(err)
	}
	return p.identity, nil
}

func (p *Peer) environment() []string {
	env := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + p.config.HomeDir, "TMPDIR=" + p.config.WorkDir}
	if p.config.AuthSocket != "" {
		env = append(env, "SSH_AUTH_SOCK="+p.config.AuthSocket)
	}
	return env
}

// Keep error identity without exposing path-bearing OS errors, argv or diagnostics.
func boundedError(err error) error {
	if err == nil {
		return nil
	}
	var out []error
	for _, known := range []error{ErrRequest, ErrArtifact, ErrBusy, ErrUnsupported, ErrProcess, ErrDiagnostics, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			out = append(out, known)
		}
	}
	if len(out) == 0 {
		return ErrProcess
	}
	return errors.Join(out...)
}
