package destination

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func resourceFixture(files ...handoff.File) handoff.Export {
	if files == nil {
		files = []handoff.File{}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return handoff.Export{
		Contract: handoff.Contract, Version: handoff.Version,
		OperationID:  "11111111-1111-4111-8111-111111111111",
		WorkspaceID:  "22222222-2222-4222-9222-222222222222",
		Incarnation:  "33333333-3333-4333-a333-333333333333",
		PolicyDigest: strings.Repeat("a", 64), Files: files,
	}
}

func resourceFile(path string, size int64) handoff.File {
	digest := sha256.Sum256(nil)
	return handoff.File{Path: path, Size: size, SHA256: hex.EncodeToString(digest[:]), Mode: handoff.Regular}
}

func TestResourceGenericLayouts(t *testing.T) {
	for _, layout := range []struct {
		name  string
		paths []string
	}{
		{"typescript", []string{"app/src/main.ts", "app/src/util.ts", "tools/check.ts"}},
		{"python", []string{"app/pkg/main.py", "app/pkg/util.py", "tools/check.py"}},
	} {
		t.Run(layout.name, func(t *testing.T) {
			manifest := resourceFixture(resourceFile(layout.paths[0], 1), resourceFile(layout.paths[1], 4097), resourceFile(layout.paths[2], 0))
			got, err := PlanResources(manifest, 4096)
			want := Requirements{Files: 3, Directories: 3, LogicalBytes: 4098,
				RequiredBytes:  2*(4096+8192) + (3+3+16)*(64<<10) + (64 << 20),
				RequiredInodes: 3 + 3 + 16 + 1024, AllocationUnit: 4096}
			if err != nil || got != want {
				t.Fatalf("PlanResources = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

func TestResourceEmptyAndZeroSize(t *testing.T) {
	for _, count := range []int{0, 1, 10} {
		files := make([]handoff.File, count)
		for i := range files {
			files[i] = resourceFile(fmt.Sprintf("f%02d", i), 0)
		}
		got, err := PlanResources(resourceFixture(files...), 512)
		objects := uint64(count + ReservedObjects)
		want := Requirements{Files: count, RequiredBytes: objects*(64<<10) + (64 << 20), RequiredInodes: objects + 1024, AllocationUnit: 512}
		if err != nil || got != want {
			t.Fatalf("count %d: got %+v, %v; want %+v", count, got, err, want)
		}
	}
}

// At most 160 short paths describe 20,001 directories. The fixture stores
// components, not quadratic full-prefix inventories, and needs no disk artifacts.
func resourceDirectoryFixture(count int) handoff.Export {
	files := []handoff.File{}
	remaining := count - 1 // All branches share the root directory "tree".
	for branch := 0; remaining > 0; branch++ {
		depth := min(remaining, handoff.MaxPathDepth-2)
		path := fmt.Sprintf("tree/b%03d/", branch) + strings.Repeat("d/", depth-1) + "file"
		files = append(files, resourceFile(path, 0))
		remaining -= depth
	}
	return resourceFixture(files...)
}

func TestResourceDirectoryBoundary(t *testing.T) {
	for _, count := range []int{MaxDirectories, MaxDirectories + 1} {
		manifest := resourceDirectoryFixture(count)
		got, err := PlanResources(manifest, 4096)
		if count == MaxDirectories {
			if err != nil || got.Directories != count {
				t.Fatalf("boundary = %+v, %v", got, err)
			}
		} else if !errors.Is(err, ErrLimit) || got != (Requirements{}) {
			t.Fatalf("over limit = %+v, %v", got, err)
		}
	}
}

func TestResourceTopLevelPathsAreNotNamespaceRetention(t *testing.T) {
	for _, count := range []int{MaxRootEntries, MaxRootEntries + 1} {
		files := make([]handoff.File, count)
		for i := range files {
			path := fmt.Sprintf("r%03d", i)
			if i%2 == 0 {
				path += "/file"
			}
			files[i] = resourceFile(path, 0)
		}
		got, err := PlanResources(resourceFixture(files...), 4096)
		if err != nil || got.Directories != (count+1)/2 {
			t.Fatalf("valid inventory confused with existing namespace limit = %+v, %v", got, err)
		}
	}
}

func TestResourceInodePercentageCeiling(t *testing.T) {
	files := make([]handoff.File, 10240)
	for i := range files {
		files[i] = resourceFile(fmt.Sprintf("tree/f%05d", i), 0)
	}
	got, err := PlanResources(resourceFixture(files...), 4096)
	if err != nil || got.RequiredInodes != 10257+1026 {
		t.Fatalf("percentage reserve = %+v, %v", got, err)
	}
}

func TestResourceAllocationUnits(t *testing.T) {
	for _, unit := range []uint64{0, 1, 511, 512, 1024, 4096, 32768, 65536, 65537, 131072, math.MaxUint64, 768} {
		got, err := PlanResources(resourceFixture(resourceFile("file", 513)), unit)
		valid := unit >= 512 && unit <= 65536 && unit&(unit-1) == 0
		if !valid {
			if !errors.Is(err, ErrResources) || got != (Requirements{}) {
				t.Fatalf("unit %d = %+v, %v", unit, got, err)
			}
			continue
		}
		rounded := ((513 + unit - 1) / unit) * unit
		if err != nil || got.AllocationUnit != unit || got.RequiredBytes != 2*rounded+17*(64<<10)+(64<<20) {
			t.Fatalf("unit %d = %+v, %v", unit, got, err)
		}
	}
}

func TestResourceManifestValidation(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.Export){
		"identity":      func(m *handoff.Export) { m.OperationID = "invalid" },
		"contract":      func(m *handoff.Export) { m.Contract = "invalid" },
		"policy":        func(m *handoff.Export) { m.PolicyDigest = "invalid" },
		"nil inventory": func(m *handoff.Export) { m.Files = nil },
		"negative size": func(m *handoff.Export) { m.Files[0].Size = -1 },
		"oversize file": func(m *handoff.Export) { m.Files[0].Size = handoff.MaxFileBytes + 1 },
		"overflow size": func(m *handoff.Export) { m.Files[0].Size = math.MaxInt64 },
		"bad hash":      func(m *handoff.Export) { m.Files[0].SHA256 = "invalid" },
		"empty hash":    func(m *handoff.Export) { m.Files[0].SHA256 = strings.Repeat("a", 64) },
		"mode":          func(m *handoff.Export) { m.Files[0].Mode = "symlink" },
		"unsafe path":   func(m *handoff.Export) { m.Files[0].Path = "../file" },
		"duplicate":     func(m *handoff.Export) { m.Files = append(m.Files, m.Files[0]) },
		"collision": func(m *handoff.Export) {
			m.Files = []handoff.File{resourceFile("A/file", 0), resourceFile("a/other", 0)}
		},
		"file parent": func(m *handoff.Export) {
			m.Files = []handoff.File{resourceFile("file", 0), resourceFile("file/child", 0)}
		},
		"unsorted":       func(m *handoff.Export) { m.Files = []handoff.File{resourceFile("z", 0), resourceFile("a", 0)} },
		"too many files": func(m *handoff.Export) { m.Files = make([]handoff.File, handoff.MaxFiles+1) },
		"total bytes": func(m *handoff.Export) {
			m.Files = make([]handoff.File, handoff.MaxTotalBytes/handoff.MaxFileBytes+1)
			for i := range m.Files {
				m.Files[i] = resourceFile(fmt.Sprintf("f%02d", i), handoff.MaxFileBytes)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			manifest := resourceFixture(resourceFile("file", 0))
			mutate(&manifest)
			validationErr := manifest.Validate()
			if validationErr == nil {
				t.Fatal("invalid test fixture accepted")
			}
			// A bad unit must not hide the full manifest validation failure.
			for _, unit := range []uint64{0, 4096} {
				got, err := PlanResources(manifest, unit)
				category := ErrManifest
				if errors.Is(validationErr, handoff.ErrLimitExceeded) {
					category = ErrLimit
				}
				if got != (Requirements{}) || !errors.Is(err, validationErr) || !errors.Is(err, category) {
					t.Fatalf("got %+v, %v; want %v and %v", got, err, validationErr, category)
				}
			}
		})
	}
}

func TestResourceCapacity(t *testing.T) {
	req, err := PlanResources(resourceFixture(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	// The empty-manifest policy is exactly block-aligned.
	blocks := req.RequiredBytes / req.AllocationUnit
	base := Capacity{AllocationUnit: req.AllocationUnit, Blocks: blocks, FreeBlocks: blocks,
		AvailableBlocks: blocks, Files: req.RequiredInodes, FreeInodes: req.RequiredInodes}
	if err := CheckCapacity(req, base); err != nil {
		t.Fatalf("exact boundary rejected: %v", err)
	}
	for name, mutate := range map[string]func(*Capacity){
		"readonly":                func(c *Capacity) { c.ReadOnly = true },
		"zero unit":               func(c *Capacity) { c.AllocationUnit = 0 },
		"non power unit":          func(c *Capacity) { c.AllocationUnit = 768 },
		"small unit":              func(c *Capacity) { c.AllocationUnit = 256 },
		"large unit":              func(c *Capacity) { c.AllocationUnit = 131072 },
		"mismatched unit":         func(c *Capacity) { c.AllocationUnit = 512 },
		"available above free":    func(c *Capacity) { c.AvailableBlocks++ },
		"free above total":        func(c *Capacity) { c.FreeBlocks++ },
		"zero blocks":             func(c *Capacity) { c.Blocks, c.FreeBlocks, c.AvailableBlocks = 0, 0, 0 },
		"byte shortage":           func(c *Capacity) { c.AvailableBlocks-- },
		"inode shortage":          func(c *Capacity) { c.FreeInodes-- },
		"zero inode total":        func(c *Capacity) { c.Files = 0 },
		"zero free inodes":        func(c *Capacity) { c.FreeInodes = 0 },
		"unknown inode total":     func(c *Capacity) { c.Files = math.MaxUint64 },
		"unknown free inodes":     func(c *Capacity) { c.FreeInodes = math.MaxUint64 },
		"free inodes above total": func(c *Capacity) { c.FreeInodes++ },
		"total byte overflow":     func(c *Capacity) { c.Blocks = math.MaxUint64/c.AllocationUnit + 1 },
		"free byte overflow":      func(c *Capacity) { c.Blocks, c.FreeBlocks = math.MaxUint64, math.MaxUint64 },
		"available byte overflow": func(c *Capacity) {
			c.Blocks, c.FreeBlocks, c.AvailableBlocks = math.MaxUint64, math.MaxUint64, math.MaxUint64
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := base
			mutate(&c)
			if err := CheckCapacity(req, c); !errors.Is(err, ErrResources) {
				t.Fatalf("CheckCapacity = %v; want ErrResources", err)
			}
		})
	}
	unbound := req
	unbound.AllocationUnit = 0
	if err := CheckCapacity(unbound, base); !errors.Is(err, ErrResources) {
		t.Fatalf("unbound plan accepted: %v", err)
	}
	unaligned := req
	unaligned.RequiredBytes++
	if err := CheckCapacity(unaligned, base); !errors.Is(err, ErrResources) {
		t.Fatalf("partial-block shortage accepted: %v", err)
	}
	base.Blocks++
	base.FreeBlocks++
	base.AvailableBlocks++
	if err := CheckCapacity(unaligned, base); err != nil {
		t.Fatalf("sufficient extra block rejected: %v", err)
	}
}

func TestResourceArithmeticOverflow(t *testing.T) {
	for _, tc := range []struct {
		a, b uint64
		want uint64
		ok   bool
	}{
		{0, 0, 0, true}, {math.MaxUint64, 0, math.MaxUint64, true},
		{math.MaxUint64 - 1, 1, math.MaxUint64, true}, {math.MaxUint64, 1, 0, false},
	} {
		if got, ok := resourceAdd(tc.a, tc.b); got != tc.want || ok != tc.ok {
			t.Fatalf("add(%d, %d) = %d, %t", tc.a, tc.b, got, ok)
		}
	}
	for _, tc := range []struct {
		a, b uint64
		want uint64
		ok   bool
	}{
		{0, math.MaxUint64, 0, true}, {math.MaxUint64, 0, 0, true},
		{math.MaxUint64, 1, math.MaxUint64, true},
		{math.MaxUint64 / 2, 2, math.MaxUint64 - 1, true},
		{math.MaxUint64/2 + 1, 2, 0, false},
	} {
		if got, ok := resourceMultiply(tc.a, tc.b); got != tc.want || ok != tc.ok {
			t.Fatalf("multiply(%d, %d) = %d, %t", tc.a, tc.b, got, ok)
		}
	}
}
