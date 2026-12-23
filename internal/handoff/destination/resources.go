package destination

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"yggdrasil/internal/handoff"
)

const (
	MaxDirectories  = 20_000
	MaxRootEntries  = 128
	ReservedObjects = 16
)

// Requirements describes a manifest-only resource policy, not a proven upper
// bound on filesystem allocation. AllocationUnit binds the rounding policy to
// the capacity snapshot used by CheckCapacity.
type Requirements struct {
	Files          int
	Directories    int
	LogicalBytes   uint64
	RequiredBytes  uint64
	RequiredInodes uint64
	AllocationUnit uint64
}

// Capacity is a caller-supplied snapshot. AvailableBlocks excludes blocks not
// available to the caller; Files and FreeInodes must be meaningful inode counts.
type Capacity struct {
	AllocationUnit  uint64
	Blocks          uint64
	FreeBlocks      uint64
	AvailableBlocks uint64
	Files           uint64
	FreeInodes      uint64
	ReadOnly        bool
}

func resourceUnitValid(unit uint64) bool {
	return unit >= 512 && unit <= 65536 && unit&(unit-1) == 0
}

func resourceAdd(a, b uint64) (uint64, bool) {
	if a > math.MaxUint64-b {
		return 0, false
	}
	return a + b, true
}

func resourceMultiply(a, b uint64) (uint64, bool) {
	if b != 0 && a > math.MaxUint64/b {
		return 0, false
	}
	return a * b, true
}

// PlanResources validates the complete export before applying destination
// limits. It reads no source bytes and performs no filesystem operations.
func PlanResources(manifest handoff.Export, allocationUnit uint64) (Requirements, error) {
	if err := manifest.Validate(); err != nil {
		if errors.Is(err, handoff.ErrLimitExceeded) {
			return Requirements{}, fmt.Errorf("%w: %w", ErrLimit, err)
		}
		return Requirements{}, fmt.Errorf("%w: %w", ErrManifest, err)
	}
	if !resourceUnitValid(allocationUnit) {
		return Requirements{}, fmt.Errorf("%w: invalid allocation unit", ErrResources)
	}

	// Each edge identifies one directory by its parent node and one component.
	// No full prefixes or file nodes are retained; the implicit root is node 0.
	type edge struct {
		parent int
		name   string
	}
	directories := make(map[edge]int)
	req := Requirements{Files: len(manifest.Files), AllocationUnit: allocationUnit}
	var roundedBytes uint64
	for _, file := range manifest.Files {
		parent := 0
		rest := file.Path
		for {
			component, tail, found := strings.Cut(rest, "/")
			if !found {
				break
			}
			key := edge{parent: parent, name: component}
			child, exists := directories[key]
			if !exists {
				if len(directories) == MaxDirectories {
					return Requirements{}, fmt.Errorf("%w: too many implied directories", ErrLimit)
				}
				child = len(directories) + 1
				directories[key] = child
			}
			parent, rest = child, tail
		}
		size := uint64(file.Size) // Validate has rejected negative sizes.
		logical, ok := resourceAdd(req.LogicalBytes, size)
		if !ok {
			return Requirements{}, ErrResources
		}
		req.LogicalBytes = logical
		rounded := size
		if remainder := size % allocationUnit; remainder != 0 {
			rounded, ok = resourceAdd(size, allocationUnit-remainder)
			if !ok {
				return Requirements{}, ErrResources
			}
		}
		roundedBytes, ok = resourceAdd(roundedBytes, rounded)
		if !ok {
			return Requirements{}, ErrResources
		}
	}
	req.Directories = len(directories)
	objects, ok := resourceAdd(uint64(req.Files), uint64(req.Directories))
	if !ok {
		return Requirements{}, ErrResources
	}
	objects, ok = resourceAdd(objects, ReservedObjects)
	if !ok {
		return Requirements{}, ErrResources
	}
	metadata, ok := resourceMultiply(objects, 64<<10)
	if !ok {
		return Requirements{}, ErrResources
	}
	data, ok := resourceMultiply(roundedBytes, 2)
	if !ok {
		return Requirements{}, ErrResources
	}
	bytes, ok := resourceAdd(data, metadata)
	if !ok {
		return Requirements{}, ErrResources
	}
	req.RequiredBytes, ok = resourceAdd(bytes, 64<<20)
	if !ok {
		return Requirements{}, ErrResources
	}
	reserve := objects / 10
	if objects%10 != 0 {
		reserve, ok = resourceAdd(reserve, 1)
		if !ok {
			return Requirements{}, ErrResources
		}
	}
	if reserve < 1024 {
		reserve = 1024
	}
	req.RequiredInodes, ok = resourceAdd(objects, reserve)
	if !ok {
		return Requirements{}, ErrResources
	}
	return req, nil
}

// CheckCapacity checks a snapshot, not a reservation, quota guarantee or proof
// of physical backing. The caller must supply a plan derived for the same unit
// and obtain fresh capacity and any filesystem-specific guarantees separately.
func CheckCapacity(req Requirements, c Capacity) error {
	if c.ReadOnly || !resourceUnitValid(c.AllocationUnit) || req.AllocationUnit != c.AllocationUnit {
		return ErrResources
	}
	if c.AvailableBlocks > c.FreeBlocks || c.FreeBlocks > c.Blocks {
		return ErrResources
	}
	if c.Files == 0 || c.Files == math.MaxUint64 || c.FreeInodes == 0 || c.FreeInodes == math.MaxUint64 || c.FreeInodes > c.Files {
		return ErrResources
	}
	if _, ok := resourceMultiply(c.Blocks, c.AllocationUnit); !ok {
		return ErrResources
	}
	if _, ok := resourceMultiply(c.FreeBlocks, c.AllocationUnit); !ok {
		return ErrResources
	}
	available, ok := resourceMultiply(c.AvailableBlocks, c.AllocationUnit)
	if !ok || available < req.RequiredBytes || c.FreeInodes < req.RequiredInodes {
		return ErrResources
	}
	return nil
}
