//go:build linux && (amd64 || arm64)

package destination

import (
	"errors"
	"math"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func TestBtrfsCombineLogicalReservations(t *testing.T) {
	a := btrfsResources{
		Metadata:      btrfsCounters{Total: 1000, Used: 100, Pinned: 20, Reserved: 30, MayUse: 40, Readonly: 50, ZoneUnusable: 60},
		System:        btrfsCounters{Total: 500, Used: 10, Pinned: 20, Reserved: 30, MayUse: 40, Readonly: 50, ZoneUnusable: 60},
		GlobalReserve: 70,
	}
	b := a
	b.Metadata.Total, b.System.Total, b.GlobalReserve = 900, 450, 80
	b.Metadata.Pinned, b.System.Used = 25, 15
	for _, samples := range [][2]btrfsResources{{a, b}, {b, a}} {
		got, err := combineBtrfsResources(samples[0], samples[1])
		want := dynamicResources{metadata: 900 - (100 + 25 + 30 + 40 + 50 + 60) - 80,
			system: 450 - (15 + 20 + 30 + 40 + 50 + 60), validated: true}
		if err != nil || got == nil || *got != want {
			t.Fatalf("logical (including DUP) budgets = %+v, %v; want %+v", got, err, want)
		}
	}
}

func TestBtrfsCombineEveryCounterMaximum(t *testing.T) {
	for i := 0; i < 6; i++ {
		a := btrfsResources{Metadata: btrfsCounters{Total: 100}, System: btrfsCounters{Total: 100}}
		b := a
		set := func(c *btrfsCounters, index int, n uint64) {
			fields := []*uint64{&c.Used, &c.Pinned, &c.Reserved, &c.MayUse, &c.Readonly, &c.ZoneUnusable}
			*fields[index] = n
		}
		set(&a.Metadata, i, 11)
		set(&b.Metadata, (i+1)%6, 13)
		set(&a.System, i, 17)
		set(&b.System, (i+1)%6, 19)
		got, err := combineBtrfsResources(a, b)
		if err != nil || got == nil || got.metadata != 76 || got.system != 64 {
			t.Fatalf("field %d maximums = %+v, %v", i, got, err)
		}
	}
}

func TestBtrfsCombineRefusals(t *testing.T) {
	base := btrfsResources{Metadata: btrfsCounters{Total: 100}, System: btrfsCounters{Total: 100}}
	for name, mutate := range map[string]func(*btrfsResources, *btrfsResources){
		"zero metadata":           func(a, b *btrfsResources) { a.Metadata.Total = 0 },
		"zero system":             func(a, b *btrfsResources) { b.System.Total = 0 },
		"unknown total":           func(a, b *btrfsResources) { a.Metadata.Total = math.MaxUint64 },
		"unknown counter":         func(a, b *btrfsResources) { a.System.ZoneUnusable = math.MaxUint64 },
		"unknown reserve":         func(a, b *btrfsResources) { b.GlobalReserve = math.MaxUint64 },
		"counter above total":     func(a, b *btrfsResources) { a.Metadata.Reserved = 101 },
		"overcommit":              func(a, b *btrfsResources) { a.Metadata.Used, a.Metadata.MayUse = 70, 40 },
		"cross sample overcommit": func(a, b *btrfsResources) { a.Metadata.Used, b.Metadata.Pinned = 60, 60 },
		"minimum total":           func(a, b *btrfsResources) { a.System.Used, b.System.Total = 80, 70 },
		"global exhausted":        func(a, b *btrfsResources) { a.Metadata.MayUse, b.GlobalReserve = 60, 41 },
		"sum overflow": func(a, b *btrfsResources) {
			a.Metadata = btrfsCounters{Total: math.MaxUint64 - 1, Used: math.MaxUint64 - 2, Pinned: 3}
		},
		"combined overflow": func(a, b *btrfsResources) {
			a.Metadata = btrfsCounters{Total: math.MaxUint64 - 1, Used: 1 << 63}
			b.Metadata = btrfsCounters{Total: math.MaxUint64 - 1, MayUse: 1 << 63}
		},
		"global addition overflow": func(a, b *btrfsResources) {
			a.Metadata = btrfsCounters{Total: math.MaxUint64 - 1, Used: 1 << 63}
			b.Metadata = a.Metadata
			b.GlobalReserve = 1 << 63
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := base, base
			mutate(&a, &b)
			got, err := combineBtrfsResources(a, b)
			if got != nil || !errors.Is(err, ErrResources) {
				t.Fatalf("refusal = %+v, %v", got, err)
			}
		})
	}
	base.Metadata.Used, base.GlobalReserve = 60, 40
	base.System.Used = 100
	got, err := combineBtrfsResources(base, base)
	if err != nil || got == nil || got.metadata != 0 || got.system != 0 {
		t.Fatalf("exact subtraction boundary = %+v, %v", got, err)
	}
}

func btrfsCapacityFixture(t *testing.T) (Requirements, storageSample) {
	t.Helper()
	req, err := PlanResources(resourceFixture(resourceFile("dir/file", 1)), 4096)
	if err != nil {
		t.Fatal(err)
	}
	blocks := req.RequiredBytes / req.AllocationUnit
	return req, storageSample{
		filesystem: "btrfs", profile: btrfsProfile, fingerprint: strings.Repeat("a", 64),
		capacity: Capacity{AllocationUnit: 4096, Blocks: blocks, FreeBlocks: blocks, AvailableBlocks: blocks},
		dynamic:  &dynamicResources{metadata: uint64(req.Files+req.Directories+ReservedObjects)*(64<<10) + (64 << 20), system: 1 << 20, validated: true},
	}
}

func TestBtrfsDynamicCapacityExactBoundary(t *testing.T) {
	req, s := btrfsCapacityFixture(t)
	if err := checkStorageCapacity(req, s); err != nil {
		t.Fatalf("exact dynamic boundary: %v", err)
	}
	if err := CheckCapacity(req, s.capacity); !errors.Is(err, ErrResources) {
		t.Fatalf("public zero-inode capacity enabled dynamic admission: %v", err)
	}
	// No claim is made about available inodes, even for an arbitrarily large
	// requested inode count; source object counts drive the metadata envelope.
	req.RequiredInodes = math.MaxUint64
	if err := checkStorageCapacity(req, s); err != nil {
		t.Fatalf("fabricated inode accounting required: %v", err)
	}
}

func TestBtrfsDynamicCapacityAfterReservationSubtraction(t *testing.T) {
	req, s := btrfsCapacityFixture(t)
	raw := btrfsResources{
		Metadata:      btrfsCounters{Total: s.dynamic.metadata + 280, Used: 10, Pinned: 20, Reserved: 30, MayUse: 40, Readonly: 50, ZoneUnusable: 60},
		System:        btrfsCounters{Total: s.dynamic.system + 210, Used: 10, Pinned: 20, Reserved: 30, MayUse: 40, Readonly: 50, ZoneUnusable: 60},
		GlobalReserve: 70,
	}
	var err error
	s.dynamic, err = combineBtrfsResources(raw, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStorageCapacity(req, s); err != nil {
		t.Fatalf("exact post-reservation headroom: %v", err)
	}
	raw.GlobalReserve++
	s.dynamic, err = combineBtrfsResources(raw, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStorageCapacity(req, s); !errors.Is(err, ErrResources) {
		t.Fatalf("global reserve did not reduce metadata headroom: %v", err)
	}
}

func TestBtrfsDynamicAllocationUnitBoundaries(t *testing.T) {
	for _, unit := range []uint64{512, 1024, 4096, 65536} {
		req, s := btrfsCapacityFixture(t)
		req.AllocationUnit, s.capacity.AllocationUnit = unit, unit
		blocks := (req.RequiredBytes + unit - 1) / unit
		s.capacity.Blocks, s.capacity.FreeBlocks, s.capacity.AvailableBlocks = blocks, blocks, blocks
		if err := checkStorageCapacity(req, s); err != nil {
			t.Fatalf("valid allocation unit %d: %v", unit, err)
		}
		s.capacity.AvailableBlocks--
		if err := checkStorageCapacity(req, s); !errors.Is(err, ErrResources) {
			t.Fatalf("unit %d byte shortage: %v", unit, err)
		}
	}
}

func TestBtrfsDynamicCapacityRefusals(t *testing.T) {
	for name, mutate := range map[string]func(*Requirements, *storageSample){
		"no private proof":      func(r *Requirements, s *storageSample) { s.dynamic = nil },
		"unvalidated":           func(r *Requirements, s *storageSample) { s.dynamic.validated = false },
		"filesystem":            func(r *Requirements, s *storageSample) { s.filesystem = "xfs" },
		"profile":               func(r *Requirements, s *storageSample) { s.profile += "-forged" },
		"missing fingerprint":   func(r *Requirements, s *storageSample) { s.fingerprint = "" },
		"uppercase fingerprint": func(r *Requirements, s *storageSample) { s.fingerprint = strings.Repeat("A", 64) },
		"nonhex fingerprint":    func(r *Requirements, s *storageSample) { s.fingerprint = strings.Repeat("g", 64) },
		"inode total":           func(r *Requirements, s *storageSample) { s.capacity.Files = 1 },
		"inode free":            func(r *Requirements, s *storageSample) { s.capacity.FreeInodes = 1 },
		"unknown inodes":        func(r *Requirements, s *storageSample) { s.capacity.Files = math.MaxUint64 },
		"readonly":              func(r *Requirements, s *storageSample) { s.capacity.ReadOnly = true },
		"unit mismatch":         func(r *Requirements, s *storageSample) { r.AllocationUnit = 512 },
		"unit nonpower":         func(r *Requirements, s *storageSample) { r.AllocationUnit, s.capacity.AllocationUnit = 768, 768 },
		"unit small":            func(r *Requirements, s *storageSample) { r.AllocationUnit, s.capacity.AllocationUnit = 256, 256 },
		"unit large":            func(r *Requirements, s *storageSample) { r.AllocationUnit, s.capacity.AllocationUnit = 131072, 131072 },
		"available above free":  func(r *Requirements, s *storageSample) { s.capacity.AvailableBlocks++ },
		"free above total":      func(r *Requirements, s *storageSample) { s.capacity.FreeBlocks++ },
		"total byte overflow":   func(r *Requirements, s *storageSample) { s.capacity.Blocks = math.MaxUint64 },
		"free byte overflow": func(r *Requirements, s *storageSample) {
			s.capacity.Blocks, s.capacity.FreeBlocks = math.MaxUint64, math.MaxUint64
		},
		"available byte overflow": func(r *Requirements, s *storageSample) {
			s.capacity.Blocks, s.capacity.FreeBlocks, s.capacity.AvailableBlocks = math.MaxUint64, math.MaxUint64, math.MaxUint64
		},
		"byte shortage":         func(r *Requirements, s *storageSample) { r.RequiredBytes++ },
		"metadata shortage":     func(r *Requirements, s *storageSample) { s.dynamic.metadata-- },
		"system shortage":       func(r *Requirements, s *storageSample) { s.dynamic.system-- },
		"negative files":        func(r *Requirements, s *storageSample) { r.Files = -1 },
		"negative directories":  func(r *Requirements, s *storageSample) { r.Directories = -1 },
		"file count limit":      func(r *Requirements, s *storageSample) { r.Files = handoff.MaxFiles + 1 },
		"directory count limit": func(r *Requirements, s *storageSample) { r.Directories = MaxDirectories + 1 },
		"logical byte limit":    func(r *Requirements, s *storageSample) { r.LogicalBytes = handoff.MaxTotalBytes + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			req, s := btrfsCapacityFixture(t)
			mutate(&req, &s)
			if err := checkStorageCapacity(req, s); !errors.Is(err, ErrResources) {
				t.Fatalf("refusal = %v", err)
			}
		})
	}
}

func TestBtrfsDynamicSourceCountBoundary(t *testing.T) {
	req, s := btrfsCapacityFixture(t)
	req.Files, req.Directories, req.LogicalBytes = handoff.MaxFiles, MaxDirectories, handoff.MaxTotalBytes
	s.dynamic.metadata = uint64(req.Files+req.Directories+ReservedObjects)*(64<<10) + (64 << 20)
	if err := checkStorageCapacity(req, s); err != nil {
		t.Fatalf("source count boundary: %v", err)
	}
	s.dynamic.metadata--
	if err := checkStorageCapacity(req, s); !errors.Is(err, ErrResources) {
		t.Fatalf("source count envelope not enforced: %v", err)
	}
}

func TestBtrfsStorageCapacityOrdinaryDelegation(t *testing.T) {
	req, s := btrfsCapacityFixture(t)
	s.dynamic, s.filesystem, s.profile, s.fingerprint = nil, "xfs", "ordinary", ""
	s.capacity.Files, s.capacity.FreeInodes = req.RequiredInodes, req.RequiredInodes
	if err := checkStorageCapacity(req, s); err != nil {
		t.Fatalf("ordinary XFS capacity: %v", err)
	}
	s.capacity.FreeInodes--
	if err := checkStorageCapacity(req, s); !errors.Is(err, ErrResources) {
		t.Fatalf("ordinary inode shortage: %v", err)
	}
	s.filesystem, s.profile, s.fingerprint = "btrfs", btrfsProfile, strings.Repeat("a", 64)
	s.capacity.Files, s.capacity.FreeInodes = 0, 0
	if err := checkStorageCapacity(req, s); !errors.Is(err, ErrResources) {
		t.Fatalf("public-looking labels bypassed private proof: %v", err)
	}
}
