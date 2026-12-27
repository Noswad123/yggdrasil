package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/worktree"
)

func missingStorageFixture(t *testing.T) (Profile, PreviewPlan, LocalApproval, localDeps) {
	t.Helper()
	p := startFixture(t, false)
	p.OperationRoot = filepath.Join(filepath.Dir(p.SourceDir), "operations", "project")
	plan, err := preview(context.Background(), p, Args{fixtureOperation, "feature/prepared-storage", "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	approval := LocalApproval{Confirmed: true, Quiescent: true, PlanDigest: plan.Digest, ProfileDigest: plan.ProfileDigest, PolicyDigest: plan.PolicyDigest}
	deps := localDeps{storage: func(_ context.Context, path string) (storageproof.Info, error) {
		if path != filepath.Dir(p.SourceDir) && path != p.OperationRoot {
			t.Fatalf("storage observation escaped reviewed anchor/root: %s", path)
		}
		return storageproof.Info{Filesystem: "owned-fixture"}, nil
	}, free: func(string) (uint64, error) { return 2 << 30, nil },
		apply: func(ctx context.Context, e worktree.Engine, req worktree.Request) worktree.Response {
			return e.Handle(ctx, req)
		},
		publish: func(ctx context.Context, op *payload.Operation, selected capture.Selection, approval capture.Approval, workspace, incarnation string) (payload.Receipt, error) {
			return op.Build(ctx, selected, approval, workspace, incarnation)
		}}
	return p, plan, approval, deps
}

func TestRootPreparationReadOnlyThenConfirmedStart(t *testing.T) {
	p, plan, approval, deps := missingStorageFixture(t)
	want := []RootDirectoryCreation{{Path: filepath.Dir(p.OperationRoot), Mode: 0700}, {Path: p.OperationRoot, Mode: 0700}}
	if plan.RootCreation == nil || plan.RootCreation.Disposition != "will_create" || !reflect.DeepEqual(plan.RootCreation.Create, want) {
		t.Fatalf("wrong reviewed mkdir effects: %+v", plan.RootCreation)
	}
	beforeIndex, err := os.ReadFile(filepath.Join(p.SourceDir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		result, err := checkReadiness(context.Background(), p, plan, deps)
		if err != nil || result.OperationStorage == nil || result.OperationStorage.Disposition != "will_create" || !reflect.DeepEqual(result.OperationStorage.Create, want) {
			t.Fatalf("missing storage readiness: %+v %v", result, err)
		}
		if _, err := os.Lstat(filepath.Dir(p.OperationRoot)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("readiness created directories", err)
		}
	}
	refused := approval
	refused.Confirmed = false
	if _, err := executeLocal(context.Background(), p, plan, refused, deps); !errors.Is(err, ErrApproval) {
		t.Fatal("unconfirmed setup was admitted", err)
	}
	if _, err := os.Lstat(filepath.Dir(p.OperationRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unconfirmed setup created directories", err)
	}
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err != nil || result.Disposition != "local_ready" || result.RootCreation == nil || result.RootCreation.Validate(plan.RootCreation, true) != nil || result.OperationReservation != "created" {
		t.Fatalf("confirmed setup: %+v %v", result, err)
	}
	for _, c := range want {
		st, err := os.Lstat(c.Path)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
			t.Fatal("created storage not private", c.Path, st, err)
		}
	}
	currentIndex, err := os.ReadFile(filepath.Join(p.SourceDir, ".git", "index"))
	if err != nil || !bytes.Equal(beforeIndex, currentIndex) {
		t.Fatal("storage preparation changed source index", err)
	}
	// Newly generated v2 historical creation evidence must remain usable without
	// regenerating the now-obsolete will_create observation or inventing an ACK.
	encoded, err := json.Marshal(map[string]any{"contract": "ygg.handoff.cli.v1", "version": 1, "disposition": "local_ready", "warning": "owned fixture", "plan": nil, "local_start": result, "error": nil})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := DecodeLocalReady(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal("new result decode", err)
	}
	inspection, err := OpenLocalReady(context.Background(), p, plan.OperationID, ack, true)
	if err != nil {
		t.Fatal("new retained intent failed historical inspection", err)
	}
	if err := inspection.Retained.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := executeLocal(context.Background(), p, plan, approval, deps); !errors.Is(err, ErrOperation) {
		t.Fatal("replayed completed setup", err)
	}
}

func TestRootPreparationPreEffectFailuresDoNotCreate(t *testing.T) {
	for _, kind := range []string{"capacity", "proof", "appeared", "legacy", "dirty"} {
		t.Run(kind, func(t *testing.T) {
			p, plan, approval, deps := missingStorageFixture(t)
			deps.apply, deps.publish = nil, nil
			switch kind {
			case "capacity":
				deps.free = func(string) (uint64, error) { return (2 << 30) - 1, nil }
			case "proof":
				deps.storage = func(context.Context, string) (storageproof.Info, error) { return storageproof.Info{}, ErrStorage }
			case "appeared":
				if err := os.Mkdir(filepath.Dir(p.OperationRoot), 0700); err != nil {
					t.Fatal(err)
				}
			case "dirty":
				if err := os.WriteFile(filepath.Join(p.SourceDir, p.Policy.Paths[0]), []byte("dirty fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "legacy":
				var err error
				plan, err = previewVersioned(context.Background(), p, Args{plan.OperationID, plan.Worktree.Branch, plan.Source.BaseCommit}, Version, nil)
				if err != nil {
					t.Fatal(err)
				}
				approval.PlanDigest = plan.Digest
			}
			result, err := executeLocal(context.Background(), p, plan, approval, deps)
			if err == nil || result.Git != "not_attempted" || result.Payload != "not_attempted" {
				t.Fatalf("unsafe pre-effect admission: %+v %v", result, err)
			}
			if _, err := os.Lstat(p.OperationRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refusal created root", err)
			}
		})
	}
}

func TestRootPreparationPostCreateFailureRetainsEffects(t *testing.T) {
	p, plan, approval, deps := missingStorageFixture(t)
	deps.apply, deps.publish = nil, nil
	deps.storage = func(_ context.Context, path string) (storageproof.Info, error) {
		if path == p.OperationRoot {
			return storageproof.Info{}, ErrStorage
		}
		return storageproof.Info{}, nil
	}
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err == nil || result.Disposition != "partial" || result.RootCreation == nil || len(result.RootCreation.Created) != 2 || result.OperationReservation != "not_attempted" || result.Git != "not_attempted" || result.Payload != "not_attempted" {
		t.Fatalf("storage effects hidden after failed final proof: %+v %v", result, err)
	}
	if _, err := os.Stat(p.OperationRoot); err != nil {
		t.Fatal("lost created evidence", err)
	}
	if _, err := os.Stat(filepath.Join(p.OperationRoot, plan.OperationID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reserved operation after failed proof", err)
	}
}

func TestRootPreparationProtectedAliasDriftRefusesBeforeMkdir(t *testing.T) {
	p, plan, approval, deps := missingStorageFixture(t)
	deps.apply, deps.publish = nil, nil
	calls := 0
	deps.storage = func(context.Context, string) (storageproof.Info, error) {
		calls++
		if calls == 1 {
			if err := os.Symlink(filepath.Dir(p.OperationRoot), p.LifecycleDataRoot); err != nil {
				t.Fatal(err)
			}
		}
		return storageproof.Info{}, nil
	}
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err == nil || result.Git != "not_attempted" || result.Payload != "not_attempted" || result.RootCreation != nil {
		t.Fatalf("protected alias admitted creation: %+v %v", result, err)
	}
	if _, err := os.Lstat(filepath.Dir(p.OperationRoot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created aliased root", err)
	}
}

func TestRootPreparationLateDriftNeverAcknowledgesReady(t *testing.T) {
	for _, kind := range []string{"post-checkout-mode", "post-checkout-rename", "post-publication-mode"} {
		t.Run(kind, func(t *testing.T) {
			p, plan, approval, deps := missingStorageFixture(t)
			publishes := 0
			originalPublish := deps.publish
			deps.publish = func(ctx context.Context, op *payload.Operation, selected capture.Selection, approve capture.Approval, workspace, incarnation string) (payload.Receipt, error) {
				publishes++
				receipt, err := originalPublish(ctx, op, selected, approve, workspace, incarnation)
				if kind == "post-publication-mode" {
					if err := os.Chmod(p.OperationRoot, 0755); err != nil {
						t.Fatal(err)
					}
				}
				return receipt, err
			}
			deps.apply = func(ctx context.Context, engine worktree.Engine, req worktree.Request) worktree.Response {
				response := engine.Handle(ctx, req)
				if response.Error != nil {
					t.Fatal(response.Error)
				}
				switch kind {
				case "post-checkout-mode":
					if err := os.Chmod(p.OperationRoot, 0755); err != nil {
						t.Fatal(err)
					}
				case "post-checkout-rename":
					if err := os.Rename(p.OperationRoot, p.OperationRoot+"-retained"); err != nil {
						t.Fatal(err)
					}
				}
				return response
			}
			result, err := executeLocal(context.Background(), p, plan, approval, deps)
			if err == nil || result.Disposition != "unknown" || result.Git != "succeeded" || result.PayloadReceipt != nil || result.RootCreation == nil || result.OperationReservation != "created" || readySuccess(result) {
				t.Fatalf("unsafe final readiness: %+v %v", result, err)
			}
			wantPublishes := 0
			if kind == "post-publication-mode" {
				wantPublishes = 1
			}
			if publishes != wantPublishes {
				t.Fatal("payload continued after failed root admission", publishes)
			}
		})
	}
}

func TestRootPreparationLegacyExistingRootStillInspects(t *testing.T) {
	p, plan, approval, deps := localFixture(t, false)
	legacy, err := previewVersioned(context.Background(), p, Args{plan.OperationID, plan.Worktree.Branch, plan.Source.BaseCommit}, Version, nil)
	if err != nil {
		t.Fatal(err)
	}
	approval.PlanDigest = legacy.Digest
	result, err := executeLocal(context.Background(), p, legacy, approval, deps)
	if err != nil || result.Disposition != "local_ready" || result.RootCreation != nil || result.OperationReservation != "" {
		t.Fatalf("legacy Start: %+v %v", result, err)
	}
	inspection, err := OpenLocalReady(context.Background(), p, plan.OperationID, result, true)
	if err != nil {
		t.Fatal("legacy retained inspection", err)
	}
	if err := inspection.Retained.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRootPreparationTransientPostPublicationFailureIsLatched(t *testing.T) {
	p, plan, approval, deps := missingStorageFixture(t)
	originalPublish := deps.publish
	published, failedOnce, finalCheckPassed := false, false, false
	deps.publish = func(ctx context.Context, op *payload.Operation, selected capture.Selection, approve capture.Approval, workspace, incarnation string) (payload.Receipt, error) {
		receipt, err := originalPublish(ctx, op, selected, approve, workspace, incarnation)
		published = err == nil
		return receipt, err
	}
	deps.afterRootCheck = func() error {
		if published && !failedOnce {
			failedOnce = true
			return rootRefuse(ErrStorage, "owned one-shot post-publication observation failure", p.OperationRoot)
		}
		if published && failedOnce {
			finalCheckPassed = true
		}
		return nil
	}
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err == nil || !errors.Is(err, ErrLocalUnknown) || !published || !failedOnce || !finalCheckPassed || result.Disposition != "unknown" || result.PayloadReceipt != nil || result.RootCreation == nil || result.RootCreation.Disposition != "created" || result.OperationReservation != "created" {
		t.Fatalf("post-publication uncertainty was cleared: %+v %v published=%t failed=%t final=%t", result, err, published, failedOnce, finalCheckPassed)
	}
}
