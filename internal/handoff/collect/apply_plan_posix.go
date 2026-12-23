//go:build linux || darwin

package collect

import (
	"context"
	"errors"
)

func applyPlanStages(ctx context.Context, plan ApplyPlan) (err error) {
	s := newApplyFS(ctx, applyFSDefaultIO())
	defer func() { err = errors.Join(err, s.closeAll()) }()
	if err = s.open(plan.Source); err != nil {
		return err
	}
	return s.stages(plan)
}
