//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"io"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

type receiveDeps struct {
	inspect func(context.Context, string) (*Inspection, error)
	admit   func(context.Context, *Inspection, handoff.Export, Approval) (*Admission, error)
	stage   stageDeps
}

func receivePlatform(ctx context.Context, a ReceiveApproval, in io.Reader) (StageResult, error) {
	return receive(ctx, a, in, receiveDeps{inspect: InspectRoot, admit: OpenApproved, stage: stageDeps{probe: probeLinux, io: nativeStageIO()}})
}

func receive(ctx context.Context, a ReceiveApproval, in io.Reader, deps receiveDeps) (result StageResult, err error) {
	result = StageResult{Contract: "ygg.handoff.destination-stage.v1", Disposition: "refused", Creation: "not_attempted", Transfer: "not_attempted", Publication: "not_attempted"}
	if ctx == nil {
		return result, ErrApproval
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := a.Validate(); err != nil {
		return result, err
	}
	decoder, err := transfer.Open(ctx, in, a.Expected)
	if err != nil {
		return result, err
	}
	m := decoder.Manifest()
	i, err := deps.inspect(ctx, a.Root.Path)
	if err != nil {
		return result, err
	}
	defer func() {
		if closeErr := i.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil && result.Receipt != nil {
			result.Receipt = nil
			result.Disposition = "publication_unknown"
			result.Publication = "visible_unconfirmed"
			err = errors.Join(ErrPublication, err)
		}
	}()
	if i.Ref() != a.Root {
		return result, ErrChanged
	}
	admission, err := deps.admit(ctx, i, m, Approval{Approved: true, Quiescent: true, Root: a.Root, ManifestDigest: a.Expected.ManifestDigest, DestinationPolicyDigest: a.DestinationPolicyDigest})
	if err != nil {
		return result, err
	}
	return stageWithDecoder(ctx, admission, m, StageApproval{Confirmed: true, Quiescent: true, Root: a.Root, ManifestDigest: a.Expected.ManifestDigest, DestinationPolicyDigest: a.DestinationPolicyDigest, StagingPolicyDigest: a.StagingPolicyDigest}, func(expected transfer.Expected) (*transfer.Decoder, error) {
		if expected != a.Expected {
			return nil, ErrApproval
		}
		return decoder, nil
	}, deps.stage)
}
