package capture

import (
	"context"

	"yggdrasil/internal/handoff"
)

// ObserveAffected observes only the explicitly approved paths, in selection order.
// Absence requires positive anchored ENOENT evidence; unsafe or unstable paths are
// Unknown, never inferred absent from a failed Capture. Present bytes are read
// twice with Capture's bounds. Writers must cooperate and remain quiescent: these
// samples are not an atomic snapshot or a hostile-same-user sandbox.
//
// Approval must be fresh trusted local input, exactly as for Capture. This API
// neither discovers policy nor accepts baseline/desired state as filesystem truth.
// Native ObserveAffected qualification is outstanding, including on Darwin arm64
// where the existing Capture engine has separate scoped native qualification.
func ObserveAffected(ctx context.Context, selected Selection, approval Approval) ([]handoff.Observation, error) {
	if ctx == nil {
		return nil, ErrSelection
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSelection(selected, approval); err != nil {
		return nil, err
	}
	return observePlatform(ctx, selected, approval)
}
