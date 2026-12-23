//go:build !linux && !darwin

package collect

import (
	"context"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

func applyFSPreflight(context.Context, capture.RootRef, []ApplyStep) ([]ApplyBinding, []string, error) {
	return nil, nil, ErrApplyQualification
}

func applyFSMutate(_ context.Context, plan ApplyPlan, _ *RecoveryInspection, _ func(ApplyEvent) error) (applyFSResult, error) {
	if len(plan.Steps) > handoff.MaxFiles || len(plan.Directories) > handoff.MaxFiles {
		return applyFSResult{}, ErrBounds
	}
	r := applyFSResult{Paths: make([]ApplyPathResult, len(plan.Steps)), Directories: make([]ApplyPathResult, len(plan.Directories))}
	for i, step := range plan.Steps {
		r.Paths[i] = ApplyPathResult{Path: step.Path, Action: step.Action, State: "not_attempted"}
	}
	for i, path := range plan.Directories {
		r.Directories[i] = ApplyPathResult{Path: path, Action: "mkdir", State: "not_attempted"}
	}
	return r, ErrApplyQualification
}
