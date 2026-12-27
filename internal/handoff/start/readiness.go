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

	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/worktree"
)

// ReadinessResult is a read-only sample, never approval or a reservation.
type ReadinessResult struct {
	Contract         string                `json:"contract"`
	Disposition      string                `json:"disposition"`
	OperationID      string                `json:"operation_id"`
	PlanDigest       string                `json:"plan_digest"`
	LocalChecks      string                `json:"local_checks"`
	RemoteSend       string                `json:"remote_send"`
	SourceApply      string                `json:"source_apply"`
	Warnings         []string              `json:"warnings"`
	OperationStorage *RootStorageReadiness `json:"operation_storage,omitempty"`
}

type RootStorageReadiness struct {
	Disposition string                  `json:"disposition"`
	Create      []RootDirectoryCreation `json:"create"`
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
	fresh, err := refreshPreview(ctx, p, plan)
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
	effect, err := operationEffect(ctx, p, snapshot.Repository, plan)
	if err != nil {
		return ReadinessResult{}, err
	}
	root, err := holdOperationRoot(ctx, p, snapshot.Repository, effect)
	if err != nil {
		return ReadinessResult{}, err
	}
	proofErr := checkOperationStorage(ctx, root, deps)
	closeErr := root.Close()
	if proofErr != nil || closeErr != nil {
		return ReadinessResult{}, errors.Join(proofErr, closeErr)
	}
	if err := ctx.Err(); err != nil {
		return ReadinessResult{}, err
	}
	result := ReadinessResult{Contract: "ygg.handoff.start-readiness.v1", Disposition: "local_checks_passed", OperationID: plan.OperationID,
		PlanDigest: plan.Digest, LocalChecks: "sample", RemoteSend: "qualification_blocked", SourceApply: "qualification_blocked",
		Warnings: []string{"Read-only local checks are a sample, not a reservation or execution approval; inputs can change immediately.",
			"Not full native qualification. Send and source apply remain qualification-blocked; no flag enables them."}}
	if plan.RootCreation != nil {
		result.Contract = "ygg.handoff.start-readiness.v2"
		result.OperationStorage = &RootStorageReadiness{Disposition: effect.Disposition, Create: append([]RootDirectoryCreation{}, effect.Create...)}
		if effect.Disposition == "will_create" {
			result.Warnings = append(result.Warnings, "Operation storage does not yet exist. Only confirmed local execution may create the exact reviewed private directories; this readiness check creates nothing.")
		}
	}
	return result, nil
}
