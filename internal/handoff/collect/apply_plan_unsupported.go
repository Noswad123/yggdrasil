//go:build !linux && !darwin

package collect

import "context"

func applyPlanStages(context.Context, ApplyPlan) error { return ErrApplyQualification }
