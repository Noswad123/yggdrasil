//go:build !linux || (!amd64 && !arm64)

package destination

import (
	"context"
	"errors"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

type PublishedWorkspace struct{}

func openPublishedPlatform(_ context.Context, i *Inspection, _ handoff.Export, _ WorkspaceReceipt) (*PublishedWorkspace, error) {
	return nil, errors.Join(ErrUnsupported, i.Close())
}

func (*PublishedWorkspace) Verify(context.Context) error { return ErrUnsupported }
func (*PublishedWorkspace) OpenCapture(context.Context) (*capture.HeldRoot, error) {
	return nil, ErrUnsupported
}
func (*PublishedWorkspace) Close() error { return nil }
