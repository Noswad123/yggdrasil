//go:build !darwin

package main

import (
	"context"
	"errors"
)

func probePlatform(context.Context) (platformInfo, error) {
	return platformInfo{}, errors.New("qualification requires macOS; no fixtures or cache were opened")
}

func verifyDisk(context.Context, string) (diskInfo, error) {
	return diskInfo{}, errors.New("physical cache backing can only be verified on macOS")
}
