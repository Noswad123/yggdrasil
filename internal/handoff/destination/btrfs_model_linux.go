//go:build linux && (amd64 || arm64)

package destination

const btrfsProfile = "btrfs-singleton-ordinary-fsid-writable-subvolume/direct-pcie-nvme"

type btrfsProfiles struct{ Data, System, Metadata, Global btrfsSpaceRow }
type btrfsCounters struct{ Total, Used, Pinned, Reserved, MayUse, Readonly, ZoneUnusable uint64 }
type btrfsResources struct {
	Metadata, System btrfsCounters
	GlobalReserve    uint64
}

// Dynamic accounting is private evidence attached ONLY after complete native
// Btrfs identity/topology validation. No exported Capacity label enables it.
type dynamicResources struct {
	metadata, system uint64
	validated        bool
}

type btrfsMetadata interface {
	sysfsMetadata
	SingleName(string) (string, error)
	LinkDir(string) (string, error)
}
