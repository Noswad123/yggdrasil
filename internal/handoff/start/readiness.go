package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"time"

	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/worktree"
)

// ReadinessResult is a read-only sample, never approval or a reservation.
type ReadinessResult struct {
	Contract    string   `json:"contract"`
	Disposition string   `json:"disposition"`
	OperationID string   `json:"operation_id"`
	PlanDigest  string   `json:"plan_digest"`
	LocalChecks string   `json:"local_checks"`
	RemoteSend  string   `json:"remote_send"`
	SourceApply string   `json:"source_apply"`
	Warnings    []string `json:"warnings"`
}

// CheckReadiness samples local prerequisites without granting execution authority.
// Production callers cannot select a platform or backend.
func CheckReadiness(ctx context.Context, p Profile, reviewed PreviewPlan) (ReadinessResult, error) {
	if ctx == nil {
		return ReadinessResult{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return ReadinessResult{}, err
	}
	if err := p.Validate(); err != nil {
		return ReadinessResult{}, err
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return ReadinessResult{}, ErrUnsupported
	}
	return checkReadiness(ctx, p, reviewed, localDeps{storage: storageproof.Check, free: storageproof.FreeBytes})
}

func checkReadiness(ctx context.Context, p Profile, reviewed PreviewPlan, deps localDeps) (ReadinessResult, error) {
	if ctx == nil {
		return ReadinessResult{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return ReadinessResult{}, err
	}
	if err := p.Validate(); err != nil {
		return ReadinessResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	data, err := json.Marshal(reviewed)
	if err != nil {
		return ReadinessResult{}, ErrRequest
	}
	plan, err := DecodePreview(bytes.NewReader(data))
	if err != nil {
		return ReadinessResult{}, err
	}
	profileDigest, err := p.Digest()
	if err != nil {
		return ReadinessResult{}, err
	}
	policyDigest, err := p.PolicyDigest()
	if err != nil {
		return ReadinessResult{}, err
	}
	if plan.ProfileDigest != profileDigest || plan.PolicyDigest != policyDigest {
		return ReadinessResult{}, ErrStale
	}
	if _, err := os.Lstat(filepath.Join(p.OperationRoot, plan.OperationID)); err == nil {
		return ReadinessResult{}, ErrOperation
	} else if !errors.Is(err, os.ErrNotExist) {
		return ReadinessResult{}, ErrStorage
	}
	fresh, err := preview(ctx, p, Args{OperationID: plan.OperationID, Branch: plan.Worktree.Branch, Base: plan.Source.BaseCommit})
	if err != nil {
		return ReadinessResult{}, err
	}
	if !reflect.DeepEqual(fresh, plan) {
		return ReadinessResult{}, ErrStale
	}
	snapshot, err := worktree.Discover(ctx, p.SourceDir)
	if err != nil || snapshot.Repository.ID != plan.Source.RepoID {
		return ReadinessResult{}, ErrStale
	}
	if err := localAdmission(ctx, p, snapshot.Repository, plan.Source.BaseCommit); err != nil {
		return ReadinessResult{}, err
	}
	root, err := payload.OpenRoot(p.OperationRoot)
	if err != nil {
		return ReadinessResult{}, ErrStorage
	}
	if err := root.Close(); err != nil {
		return ReadinessResult{}, ErrStorage
	}
	if deps.storage == nil || deps.free == nil {
		return ReadinessResult{}, ErrStorage
	}
	if _, err := deps.storage(ctx, p.OperationRoot); err != nil {
		return ReadinessResult{}, ErrStorage
	}
	free, err := deps.free(p.OperationRoot)
	if err != nil || free < 2<<30 {
		return ReadinessResult{}, ErrStorage
	}
	if err := ctx.Err(); err != nil {
		return ReadinessResult{}, err
	}
	return ReadinessResult{Contract: "ygg.handoff.start-readiness.v1", Disposition: "local_checks_passed", OperationID: plan.OperationID,
		PlanDigest: plan.Digest, LocalChecks: "sample", RemoteSend: "qualification_blocked", SourceApply: "qualification_blocked",
		Warnings: []string{"Read-only local checks are a sample, not a reservation or execution approval; inputs can change immediately.",
			"Not full native qualification. Send and source apply remain qualification-blocked; no flag enables them."}}, nil
}
