package main

import (
	"context"

	"yggdrasil/internal/handoff/storageproof"
)

const (
	diskPlistLimit        = storageproof.MaxMetadataBytes
	diskNodeLimit         = storageproof.MaxNodes
	diskDepthLimit        = storageproof.MaxDepth
	diskDeviceLimit       = storageproof.MaxStores
	diskPhysicalListLimit = storageproof.MaxPhysicalDisks
)

type diskQuery = storageproof.Query

func parseDiskPlist(data []byte) (map[string]any, error) {
	return storageproof.ParseMetadata(data)
}

func verifyDiskMetadata(ctx context.Context, filesystem, mount string, query diskQuery) (diskInfo, error) {
	return storageproof.VerifyMetadata(ctx, filesystem, mount, query)
}
