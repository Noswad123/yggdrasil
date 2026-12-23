//go:build !linux && !darwin

package collect

import (
	"context"
	"errors"
	"testing"

	"yggdrasil/internal/handoff/capture"
)

func TestApplyFSUnsupportedHasNoEffects(t *testing.T) {
	if _, _, err := applyFSPreflight(context.Background(), capture.RootRef{}, []ApplyStep{}); !errors.Is(err, ErrApplyQualification) {
		t.Fatal(err)
	}
	called := false
	r, err := applyFSMutate(context.Background(), ApplyPlan{Steps: []ApplyStep{{Path: "a", Action: "add"}}}, nil, func(ApplyEvent) error { called = true; return nil })
	if !errors.Is(err, ErrApplyQualification) || called || r.Effects || r.Paths[0].State != "not_attempted" {
		t.Fatalf("%+v %v callback %v", r, err, called)
	}
}
