//go:build !linux && !darwin

package collect

import (
	"context"
	"io"

	"yggdrasil/internal/handoff"
)

type recoveryOpened struct{}

func OpenRecovery(ctx context.Context, in ApplyInputs, ackLocal, ackRecovery bool) (*RecoveryInspection, error) {
	if !ackLocal || !ackRecovery {
		return nil, ErrApplyApproval
	}
	if ctx == nil {
		return nil, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateApplyInputs(in); err != nil {
		return nil, err
	}
	return nil, ErrUnsupported
}
func (*RecoveryInspection) Verify(context.Context) error { return ErrUnsupported }
func (*RecoveryInspection) CopyFile(context.Context, handoff.File, io.Writer) error {
	return ErrUnsupported
}
func (*RecoveryInspection) Close() error { return nil }
