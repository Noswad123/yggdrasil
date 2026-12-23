//go:build !linux || (!amd64 && !arm64)

package destination

import (
	"context"
	"io"
	"yggdrasil/internal/handoff"
)

func inspectPlatform(context.Context, string) (*Inspection, error) { return nil, ErrUnsupported }
func openPlatform(_ context.Context, i *Inspection, _ handoff.Export, _ Approval) (*Admission, error) {
	if i != nil {
		if err := i.Close(); err != nil {
			return nil, err
		}
	}
	return nil, ErrUnsupported
}

func stagePlatform(_ context.Context, a *Admission, _ handoff.Export, _ StageApproval, _ io.Reader) (StageResult, error) {
	if a != nil {
		if err := a.Close(); err != nil {
			return StageResult{}, err
		}
	}
	return StageResult{}, ErrUnsupported
}

func receivePlatform(context.Context, ReceiveApproval, io.Reader) (StageResult, error) {
	return StageResult{}, ErrUnsupported
}
