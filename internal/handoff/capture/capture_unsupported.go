//go:build !linux && !darwin

package capture

import "context"

func inspectPlatform(path string) (RootRef, error) {
	return RootRef{}, ErrUnsupported
}

func capturePlatform(ctx context.Context, selected Selection, approval Approval) (Result, error) {
	return Result{}, ErrUnsupported
}
