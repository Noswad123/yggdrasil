package start

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"yggdrasil/internal/handoff/storageproof"
)

func TestReadinessReadOnlyWithoutApproval(t *testing.T) {
	p, plan, _, deps := localFixture(t, false)
	// A readiness check has no approval parameter, nor any reason to apply or
	// publish. Nil effect dependencies make accidental continuation fail loudly.
	deps.apply, deps.publish = nil, nil
	before := fixtureGit(t, p.SourceDir, "worktree", "list", "--porcelain")
	for i := 0; i < 2; i++ {
		result, err := checkReadiness(context.Background(), p, plan, deps)
		if err != nil || result.Contract != "ygg.handoff.start-readiness.v2" || result.OperationStorage == nil || result.OperationStorage.Disposition != "existing_private" || result.Disposition != "local_checks_passed" || result.PlanDigest != plan.Digest || result.OperationID != plan.OperationID || result.LocalChecks != "sample" || result.RemoteSend != "qualification_blocked" || result.SourceApply != "qualification_blocked" {
			t.Fatalf("readiness: %+v %v", result, err)
		}
	}
	entries, err := os.ReadDir(p.OperationRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("operation effects: %v %v", entries, err)
	}
	if _, err := os.Lstat(plan.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created worktree")
	}
	if after := fixtureGit(t, p.SourceDir, "worktree", "list", "--porcelain"); before != after {
		t.Fatal("worktree registry changed")
	}
}

func TestReadinessRefusalHasNoPartialResult(t *testing.T) {
	for _, kind := range []string{"dirty", "operation", "storage", "capacity", "profile", "plan", "full-plan", "missing-root"} {
		t.Run(kind, func(t *testing.T) {
			p, plan, _, deps := localFixture(t, false)
			deps.apply, deps.publish = nil, nil
			want := ErrStorage
			switch kind {
			case "dirty":
				if err := os.WriteFile(filepath.Join(p.SourceDir, p.Policy.Paths[0]), []byte("dirty fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				want = ErrDirty
			case "operation":
				if err := os.Mkdir(filepath.Join(p.OperationRoot, plan.OperationID), 0700); err != nil {
					t.Fatal(err)
				}
				want = ErrOperation
			case "storage":
				deps.storage = func(context.Context, string) (storageproof.Info, error) { return storageproof.Info{}, ErrStorage }
			case "capacity":
				deps.free = func(string) (uint64, error) { return (2 << 30) - 1, nil }
			case "profile":
				p.Revision++
				want = ErrStale
			case "plan":
				plan.Digest = "wrong"
				want = ErrStale
			case "full-plan":
				plan.Warnings = append(plan.Warnings, "not the current full preview")
				var err error
				plan.Digest, err = planDigest(plan)
				if err != nil {
					t.Fatal(err)
				}
				want = ErrStale
			case "missing-root":
				if err := os.Remove(p.OperationRoot); err != nil {
					t.Fatal(err)
				}
				// Changing a reviewed existing root into a missing path requires
				// new creation consent, never silently expands the old approval.
				want = ErrStale
			}
			result, err := checkReadiness(context.Background(), p, plan, deps)
			if !errors.Is(err, want) || !reflect.DeepEqual(result, ReadinessResult{}) {
				t.Fatalf("%s: %+v %v", kind, result, err)
			}
			if _, err := os.Lstat(plan.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refusal created target")
			}
		})
	}
}

func TestReadinessContextAndPublicPlatformBoundary(t *testing.T) {
	if _, err := CheckReadiness(nil, Profile{}, PreviewPlan{}); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	if _, err := checkReadiness(nil, Profile{}, PreviewPlan{}, localDeps{}); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CheckReadiness(ctx, Profile{}, PreviewPlan{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		p, plan, _, _ := localFixture(t, false)
		if _, err := CheckReadiness(context.Background(), p, plan); !errors.Is(err, ErrUnsupported) {
			t.Fatal(err)
		}
	}
}
