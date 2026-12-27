//go:build !linux && !(darwin && arm64)

package start

import (
	"context"
	"os"
	"yggdrasil/internal/worktree"
)

type operationRoot struct{}

func observeOperationRoot(context.Context, Profile, worktree.Repository) (*RootCreationEffect, error) {
	return nil, ErrUnsupported
}
func holdOperationRoot(context.Context, Profile, worktree.Repository, *RootCreationEffect) (*operationRoot, error) {
	return nil, ErrUnsupported
}
func (*operationRoot) Check() error           { return ErrUnsupported }
func (*operationRoot) FilesystemCheck() error { return ErrUnsupported }
func (*operationRoot) ProofPath() string      { return "" }
func (*operationRoot) File() *os.File         { return nil }
func (*operationRoot) Prepare(context.Context) (RootCreationResult, error) {
	return RootCreationResult{}, ErrUnsupported
}
func (*operationRoot) Close() error { return nil }
func (*operationRoot) Result() RootCreationResult {
	return RootCreationResult{Contract: RootCreationResultContract, Disposition: "unknown", Created: []string{}}
}
