//go:build !linux && !darwin

package collect

import "context"

func newApplyJournal(context.Context, ApplyInputs, ApplyPlan) (applyJournal, error) {
	return nil, ErrApplyQualification
}

func applyJournalAbsent(context.Context, ApplyInputs, ApplyPlan) error { return ErrApplyQualification }
