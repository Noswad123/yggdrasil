package start

import (
	"context"

	"yggdrasil/internal/worktree"
)

func rootRefuse(kind error, reason, path string) error {
	return readinessRefuse(kind, ReadinessIssue{Reason: reason, View: "storage", Path: path})
}

func operationEffect(ctx context.Context, p Profile, repo worktree.Repository, plan PreviewPlan) (*RootCreationEffect, error) {
	if plan.RootCreation != nil {
		return plan.RootCreation, nil
	}
	// Historical v1 confirmation never authorizes newly introduced setup effects.
	effect, err := observeOperationRoot(ctx, p, repo)
	if err != nil {
		return nil, err
	}
	if effect.Disposition != "existing_private" {
		return nil, rootRefuse(ErrStorage, "legacy preview cannot authorize directory creation; request a fresh v2 preview", p.OperationRoot)
	}
	return effect, nil
}

// Native backing/capacity queries use the current held anchor before creation
// and the held final root afterward. Bracketing binds their pathname samples to
// held directory and filesystem identities; no capacity value enters plan hashes.
func checkOperationStorage(ctx context.Context, root *operationRoot, deps localDeps) error {
	if ctx == nil || deps.storage == nil || deps.free == nil {
		return ErrStorage
	}
	if err := root.Check(); err != nil {
		return err
	}
	path := root.ProofPath()
	_, proofErr := deps.storage(ctx, path)
	if err := root.Check(); err != nil {
		return err
	}
	if proofErr != nil {
		return rootRefuse(ErrStorage, "positive native physical-storage proof unavailable", path)
	}
	free, freeErr := deps.free(path)
	if err := root.Check(); err != nil {
		return err
	}
	if freeErr != nil {
		return rootRefuse(ErrStorage, "available storage capacity could not be observed", path)
	}
	if free < 2<<30 {
		return rootRefuse(ErrStorage, "at least 2 GiB of available storage is required", path)
	}
	return ctx.Err()
}
