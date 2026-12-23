//go:build !linux || (!amd64 && !arm64)

package localpeer

import (
	"context"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/peer"
)

func newPlatform(context.Context, Config) (*Peer, error) { return nil, ErrUnsupported }
func identityPlatform(context.Context, *Peer) (peer.Identity, error) {
	return peer.Identity{}, ErrUnsupported
}
func controlPlatform(context.Context, *Peer, peer.ControlRequest) (peer.ControlResult, error) {
	return peer.ControlResult{}, ErrUnsupported
}
func receivePlatform(context.Context, *Peer, destination.ReceiveApproval) (peer.Session, error) {
	return nil, ErrUnsupported
}
