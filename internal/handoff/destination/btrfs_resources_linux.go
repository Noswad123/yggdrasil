//go:build linux && (amd64 || arm64)

package destination

import (
	"math"

	"yggdrasil/internal/handoff"
)

// combineBtrfsResources is called only after both native topology proofs succeed.
// Counters are logical bytes, including DUP metadata: no replication multiplier.
// This is conservative admission, not a corruption diagnosis or reservation.
func combineBtrfsResources(a, b btrfsResources) (*dynamicResources, error) {
	remaining := func(x, y btrfsCounters, global uint64) (uint64, error) {
		values := func(c btrfsCounters) [6]uint64 {
			return [6]uint64{c.Used, c.Pinned, c.Reserved, c.MayUse, c.Readonly, c.ZoneUnusable}
		}
		for _, c := range []btrfsCounters{x, y} {
			if c.Total == 0 || c.Total == math.MaxUint64 {
				return 0, ErrResources
			}
			var sum uint64
			for _, n := range values(c) {
				var ok bool
				if n == math.MaxUint64 || n > c.Total {
					return 0, ErrResources
				}
				sum, ok = resourceAdd(sum, n)
				if !ok || sum > c.Total {
					return 0, ErrResources
				}
			}
		}
		total := min(x.Total, y.Total)
		xs, ys := values(x), values(y)
		var unavailable uint64
		for i := range xs {
			var ok bool
			unavailable, ok = resourceAdd(unavailable, max(xs[i], ys[i]))
			if !ok || unavailable > total {
				return 0, ErrResources
			}
		}
		// Subtract the entire reserve target even when MayUse already includes
		// it. Deliberate double accounting avoids treating emergency space as free.
		unavailable, ok := resourceAdd(unavailable, global)
		if !ok || unavailable > total {
			return 0, ErrResources
		}
		return total - unavailable, nil
	}
	global := max(a.GlobalReserve, b.GlobalReserve)
	if global == math.MaxUint64 {
		return nil, ErrResources
	}
	metadata, err := remaining(a.Metadata, b.Metadata, global)
	if err != nil {
		return nil, err
	}
	system, err := remaining(a.System, b.System, 0)
	if err != nil {
		return nil, err
	}
	return &dynamicResources{metadata: metadata, system: system, validated: true}, nil
}

// checkStorageCapacity never manufactures inode availability. The dynamic branch
// is reachable only through private native proof, not an exported Capacity label.
func checkStorageCapacity(req Requirements, s storageSample) error {
	if s.dynamic == nil {
		return CheckCapacity(req, s.capacity)
	}
	if !s.dynamic.validated || s.filesystem != "btrfs" || s.profile != btrfsProfile || len(s.fingerprint) != 64 {
		return ErrResources
	}
	for _, c := range s.fingerprint {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ErrResources
		}
	}
	c := s.capacity
	if c.Files != 0 || c.FreeInodes != 0 || c.ReadOnly || !resourceUnitValid(c.AllocationUnit) || req.AllocationUnit != c.AllocationUnit || c.AvailableBlocks > c.FreeBlocks || c.FreeBlocks > c.Blocks {
		return ErrResources
	}
	for _, blocks := range []uint64{c.Blocks, c.FreeBlocks, c.AvailableBlocks} {
		if _, ok := resourceMultiply(blocks, c.AllocationUnit); !ok {
			return ErrResources
		}
	}
	available, ok := resourceMultiply(c.AvailableBlocks, c.AllocationUnit)
	if !ok || available < req.RequiredBytes || req.Files < 0 || req.Files > handoff.MaxFiles || req.Directories < 0 || req.Directories > MaxDirectories || req.LogicalBytes > handoff.MaxTotalBytes {
		return ErrResources
	}
	objects, ok := resourceAdd(uint64(req.Files), uint64(req.Directories))
	if !ok {
		return ErrResources
	}
	objects, ok = resourceAdd(objects, ReservedObjects)
	if !ok {
		return ErrResources
	}
	metadata, ok := resourceMultiply(objects, 64<<10)
	if !ok {
		return ErrResources
	}
	metadata, ok = resourceAdd(metadata, 64<<20)
	if !ok || s.dynamic.metadata < metadata || s.dynamic.system < 1<<20 {
		return ErrResources
	}
	return nil
}
