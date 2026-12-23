//go:build !linux || (!amd64 && !arm64)

package capture

import (
	"context"
	"io"
	"os"

	"yggdrasil/internal/handoff"
)

// HeldRoot is unavailable outside Linux amd64 and arm64.
type HeldRoot struct{}

func OpenHeldRoot(ctx context.Context, source *os.File, expected RootRef) (*HeldRoot, error) {
	return nil, ErrUnsupported
}

func (h *HeldRoot) Ref() RootRef { return RootRef{} }

func (h *HeldRoot) ObserveAffected(ctx context.Context, selected Selection, approval Approval) ([]handoff.Observation, error) {
	return nil, ErrUnsupported
}

func (h *HeldRoot) StreamFile(ctx context.Context, selected Selection, approval Approval, expected handoff.File, out io.Writer) error {
	return ErrUnsupported
}

func (h *HeldRoot) Close() error { return ErrUnsupported }
