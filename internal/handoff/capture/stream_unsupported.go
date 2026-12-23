//go:build !linux && !darwin

package capture

import (
	"context"
	"io"

	"yggdrasil/internal/handoff"
)

func StreamFile(ctx context.Context, selected Selection, approval Approval, expected handoff.File, sink io.Writer) error {
	return ErrUnsupported
}
