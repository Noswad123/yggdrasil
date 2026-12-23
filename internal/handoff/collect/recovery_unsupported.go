//go:build !linux && !darwin

package collect

import (
	"context"
	"errors"
	"io"
)

func Retain(ctx context.Context, root string, spec RecoverySpec, stream io.ReadCloser) (RecoveryReceipt, error) {
	var closeErr error
	if stream != nil {
		closeErr = stream.Close()
	}
	return RecoveryReceipt{}, errors.Join(ErrRecovery, closeErr)
}
