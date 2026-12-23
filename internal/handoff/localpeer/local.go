// Package localpeer invokes only an explicitly selected digest-pinned local
// helper. It supplies no shell, SSH, installation or qualification authority.
// Stable artifacts/ancestors and an exclusively owned work directory are required.
package localpeer

import (
	"context"
	"errors"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/peer"
)

const MaxArtifactBytes = 128 << 20
const MaxDiagnosticsBytes = 64 << 10

var (
	ErrRequest     = errors.New("invalid explicit local helper configuration or request")
	ErrArtifact    = errors.New("local helper artifact unavailable, unsafe or changed")
	ErrBusy        = errors.New("local helper work directory already in use")
	ErrUnsupported = errors.New("local helper process ownership unsupported")
	ErrProcess     = errors.New("local helper process outcome or cleanup unconfirmed")
	ErrDiagnostics = errors.New("local helper diagnostics exceed bounds")
)

type Config struct {
	Identity   peer.Identity
	HelperPath string
	WorkDir    string
}
type Peer struct{ config Config }

// New inspects but never launches the helper. The digest binds the configured
// file, not dynamic loader dependencies, mutable inode contents or native testing.
func New(ctx context.Context, config Config) (*Peer, error)         { return newPlatform(ctx, config) }
func (p *Peer) Identity(ctx context.Context) (peer.Identity, error) { return identityPlatform(ctx, p) }
func (p *Peer) Control(ctx context.Context, request peer.ControlRequest) (peer.ControlResult, error) {
	return controlPlatform(ctx, p, request)
}
func (p *Peer) StartReceive(ctx context.Context, approval destination.ReceiveApproval) (peer.Session, error) {
	return receivePlatform(ctx, p, approval)
}
