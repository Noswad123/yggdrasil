//go:build !linux || (!amd64 && !arm64)

package main

import (
	"context"
	"os"
)

func nativePreflight(context.Context, string, string) (observation, error) {
	return observation{}, errRefused
}
func createOwnedRun(context.Context, options) (*ownedRun, error)    { return nil, errRefused }
func cleanupOwnedRun(context.Context, *ownedRun) error              { return errCleanup }
func (r *ownedRun) allow(string, pathRule) error                    { return errRefused }
func (r *ownedRun) makeDir(context.Context, string) (string, error) { return "", errRefused }
func (r *ownedRun) recordOrigin(string, *os.File) error             { return errRefused }
