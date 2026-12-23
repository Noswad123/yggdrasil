//go:build !(linux && (amd64 || arm64)) && !(darwin && arm64)

package localpeer

import (
	"context"

	"yggdrasil/internal/handoff/peer"
)

func inspectPinnedPlatform(context.Context, Config) error { return ErrUnsupported }

func launchPinnedPlatform(context.Context, Config, Invocation) (peer.Session, error) {
	return nil, ErrUnsupported
}
