//go:build !linux && !darwin

package payload

import (
	"context"
	"io"

	"yggdrasil/internal/handoff/transfer"
)

type retainedState struct{}

func inspectRetained(context.Context, string, Receipt, transfer.Expected) (*Retained, error) {
	return nil, ErrExportUnsupported
}
func (*Retained) closeOwned() error                               { return nil }
func (*Retained) exportRetained(context.Context, io.Writer) error { return ErrExportUnsupported }
