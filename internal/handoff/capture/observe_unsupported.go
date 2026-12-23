//go:build !linux && !darwin

package capture

import (
	"context"

	"yggdrasil/internal/handoff"
)

func observePlatform(context.Context, Selection, Approval) ([]handoff.Observation, error) {
	return nil, ErrUnsupported
}
