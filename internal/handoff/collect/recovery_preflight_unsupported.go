//go:build !linux && !darwin

package collect

import "context"

func preflightRemoteRecovery(context.Context, string, string) error { return ErrUnsupported }
