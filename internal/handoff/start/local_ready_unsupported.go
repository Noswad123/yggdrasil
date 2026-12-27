//go:build !linux && !darwin

package start

import (
	"context"

	"yggdrasil/internal/handoff/payload"
)

func openLocalReady(context.Context, Profile, string, payload.Receipt, ...*RootCreationResult) (*ReadyInspection, error) {
	return nil, ErrStorage
}
