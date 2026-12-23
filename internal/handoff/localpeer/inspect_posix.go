//go:build (linux && (amd64 || arm64)) || (darwin && arm64)

package localpeer

import (
	"context"
	"errors"
	"time"
)

func inspectPinnedPlatform(ctx context.Context, c Config) error {
	if ctx == nil {
		return ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := observationAvailable(); err != nil {
		return err
	}
	v, err := verifyHelper(ctx, c)
	if err != nil {
		return err
	}
	if err := v.Close(); err != nil {
		return errors.Join(ErrArtifact, err, ctx.Err())
	}
	return ctx.Err()
}
