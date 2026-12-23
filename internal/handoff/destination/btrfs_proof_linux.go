//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// Equality covers stable kernel-reported identity, not accounting or transaction
// progress. This is trusted-kernel singleton UUID-to-block inference, not hardware
// attestation, an atomic snapshot, or snapshot ancestry authorization. The parent
// owns the held mount, shared metadata budgets, and two complete sampling passes.
type btrfsProof struct {
	FSID, MetadataUUID                   [16]byte
	MaxID                                uint64
	MemberUUID                           [16]byte
	MemberTotal                          uint64
	SubvolTreeID                         uint64
	SubvolUUID, ParentUUID, ReceivedUUID [16]byte
	Nodesize, Sectorsize, CloneAlignment uint32
	CsumType, CsumSize                   uint16
	Features                             btrfsFeatures
	DataFlags, SystemFlags               uint64
	MetadataFlags, GlobalFlags           uint64
	MemberPath                           string
	NVMe                                 nvmeProof
}

func btrfsUUID(u [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}

func validateBtrfsLayout(s btrfsSample) (btrfsProof, btrfsProfiles, error) {
	var zero btrfsProof
	var profiles btrfsProfiles
	bad := func() (btrfsProof, btrfsProfiles, error) {
		return zero, btrfsProfiles{}, ErrBacking
	}
	f := s.FS
	if f.Flags != btrfsMetadataUUIDFlag || f.NumDevices != 1 || f.MaxID == 0 || f.FSID == ([16]byte{}) || f.MetadataUUID != f.FSID {
		return bad()
	}
	power2 := func(n uint32) bool { return n != 0 && n&(n-1) == 0 }
	if !power2(f.Sectorsize) || f.Sectorsize < 4096 || f.Sectorsize > 65536 || !power2(f.Nodesize) || f.Nodesize < f.Sectorsize || f.Nodesize > 65536 || f.CloneAlignment != f.Sectorsize {
		return bad()
	}
	d := s.Device
	if d.ID != f.MaxID || d.UUID == ([16]byte{}) || d.FSID != f.FSID || d.Total == 0 || d.Used > d.Total {
		return bad()
	}
	if s.Features.Compat != 0 || (s.Features.CompatRO != 3 && s.Features.CompatRO != 0xb) || s.Features.Incompat&^uint64(0x037b) != 0 {
		return bad()
	}
	v := s.Subvol
	// GET_SUBVOL_INFO uses the raw on-disk read-only bit (1), not the
	// BTRFS_SUBVOL_RDONLY ioctl flag (2). No raw flags are accepted.
	if v.Flags != 0 {
		return bad()
	}
	if v.TreeID == 5 {
		if v.ParentID != 0 || v.DirID != 0 {
			return bad()
		}
	} else if v.TreeID < 256 || v.UUID == ([16]byte{}) {
		return bad()
	}
	if s.Space.Slots != 64 || s.Space.Count != 4 {
		return bad()
	}
	var seen uint8
	for _, row := range s.Space.Rows[:4] {
		var bit uint8
		switch row.Flags {
		case 1:
			bit, profiles.Data = 1, row
		case 2, 0x22:
			bit, profiles.System = 2, row
		case 4, 0x24:
			bit, profiles.Metadata = 4, row
		case btrfsGlobalReserve:
			bit, profiles.Global = 8, row
		default:
			return bad()
		}
		if seen&bit != 0 || row.Used > row.Total || (bit != 8 && row.Total == 0) {
			return bad()
		}
		seen |= bit
	}
	if seen != 15 {
		return bad()
	}
	return btrfsProof{
		FSID: f.FSID, MetadataUUID: f.MetadataUUID, MaxID: f.MaxID,
		MemberUUID: d.UUID, MemberTotal: d.Total,
		SubvolTreeID: v.TreeID, SubvolUUID: v.UUID, ParentUUID: v.ParentUUID, ReceivedUUID: v.ReceivedUUID,
		Nodesize: f.Nodesize, Sectorsize: f.Sectorsize, CloneAlignment: f.CloneAlignment,
		CsumType: f.CsumType, CsumSize: f.CsumSize, Features: s.Features,
		DataFlags: profiles.Data.Flags, SystemFlags: profiles.System.Flags,
		MetadataFlags: profiles.Metadata.Flags, GlobalFlags: profiles.Global.Flags,
	}, profiles, nil
}

func proveBtrfs(ctx context.Context, s btrfsSample, q btrfsMetadata) (btrfsProof, btrfsResources, error) {
	var zero btrfsProof
	var resources btrfsResources
	if err := ctx.Err(); err != nil {
		return zero, resources, err
	}
	p, profiles, err := validateBtrfsLayout(s)
	if err != nil {
		return zero, resources, err
	}
	if q == nil {
		return zero, resources, ErrBacking
	}
	// All operations use the parent's anchored reader and its shared budget,
	// including the calls made by proveNVMe. No DEV_INFO.Path or root st_dev.
	query := func(op, name string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var value string
		var err error
		switch op {
		case "read":
			value, err = q.ReadText(name)
		case "single":
			value, err = q.SingleName(name)
		case "link":
			value, err = q.LinkDir(name)
		case "resolve":
			value, err = q.ResolveDir(name)
		}
		if canceled := ctx.Err(); canceled != nil {
			return "", canceled
		}
		if err != nil {
			return "", fmt.Errorf("%w: %s: %w", ErrBacking, name, err)
		}
		switch op {
		case "read":
			if len(value) > 128 {
				return "", ErrBacking
			}
			value = strings.TrimSuffix(value, "\n")
			if value == "" || strings.ContainsAny(value, "\x00\r\n\t ") {
				return "", ErrBacking
			}
		case "single":
			if value == "" || value == "." || value == ".." || len(value) > 255 || strings.ContainsAny(value, "/\\") {
				return "", ErrBacking
			}
			for _, c := range value {
				if c < 32 || c == 127 {
					return "", ErrBacking
				}
			}
		default:
			if value == "" || value == "." || len(value) > 4096 || strings.HasPrefix(value, "/") || path.Clean(value) != value || value == ".." || strings.HasPrefix(value, "../") || strings.ContainsAny(value, "\\\x00\r\n") {
				return "", ErrBacking
			}
			for _, c := range value {
				if c < 32 || c == 127 {
					return "", ErrBacking
				}
			}
		}
		return value, nil
	}
	fsUUID := btrfsUUID(s.FS.FSID)
	base := "fs/btrfs/" + fsUUID
	memberID := strconv.FormatUint(s.FS.MaxID, 10)
	member := base + "/devinfo/" + memberID
	checkpoint := func() (string, error) {
		for _, attr := range []struct{ name, want string }{
			{base + "/exclusive_operation", "none"},
			{base + "/metadata_uuid", fsUUID},
			{base + "/temp_fsid", "0"},
			{member + "/fsid", fsUUID},
			{member + "/in_fs_metadata", "1"},
			{member + "/missing", "0"},
			{member + "/replace_target", "0"},
			{member + "/writeable", "1"},
		} {
			value, err := query("read", attr.name)
			if err != nil {
				return "", err
			}
			if value != attr.want {
				if attr.name == base+"/exclusive_operation" {
					return "", ErrChanged
				}
				return "", ErrBacking
			}
		}
		id, err := query("single", base+"/devinfo")
		if err != nil {
			return "", err
		}
		if id != memberID {
			return "", ErrBacking
		}
		return query("single", base+"/devices")
	}
	name, err := checkpoint()
	if err != nil {
		return zero, btrfsResources{}, err
	}
	p.MemberPath, err = query("link", base+"/devices/"+name)
	if err != nil {
		return zero, btrfsResources{}, err
	}
	numeric, err := query("read", p.MemberPath+"/dev")
	if err != nil {
		return zero, btrfsResources{}, err
	}
	if !nvmeDevice(numeric) {
		return zero, btrfsResources{}, ErrBacking
	}
	block, err := query("resolve", "dev/block/"+numeric)
	if err != nil {
		return zero, btrfsResources{}, err
	}
	if block != p.MemberPath {
		return zero, btrfsResources{}, ErrBacking
	}
	cross, err := query("read", block+"/dev")
	if err != nil {
		return zero, btrfsResources{}, err
	}
	if cross != numeric {
		return zero, btrfsResources{}, ErrChanged
	}
	p.NVMe, err = proveNVMe(ctx, numeric, q)
	if err != nil {
		return zero, btrfsResources{}, err
	}
	// A partition's selected block path is a child of NamespacePath. Bind the
	// numeric data device, not MemberPath == NVMe.NamespacePath.
	for _, group := range []struct {
		name string
		out  *btrfsCounters
		row  btrfsSpaceRow
	}{
		{"metadata", &resources.Metadata, profiles.Metadata},
		{"system", &resources.System, profiles.System},
	} {
		for _, attr := range []struct {
			name string
			out  *uint64
		}{
			{"total_bytes", &group.out.Total},
			{"bytes_used", &group.out.Used},
			{"bytes_pinned", &group.out.Pinned},
			{"bytes_reserved", &group.out.Reserved},
			{"bytes_may_use", &group.out.MayUse},
			{"bytes_readonly", &group.out.Readonly},
			{"bytes_zone_unusable", &group.out.ZoneUnusable},
		} {
			text, err := query("read", base+"/allocation/"+group.name+"/"+attr.name)
			if err != nil {
				return zero, btrfsResources{}, err
			}
			n, err := strconv.ParseUint(text, 10, 64)
			if err != nil || strconv.FormatUint(n, 10) != text {
				return zero, btrfsResources{}, ErrBacking
			}
			*attr.out = n
		}
		// A consistency gate under the caller's quiescence assumption, not a
		// claim that separate ioctl/sysfs reads form an atomic snapshot.
		if group.out.Total != group.row.Total || group.out.Used != group.row.Used {
			return zero, btrfsResources{}, ErrChanged
		}
	}
	after, err := checkpoint()
	if err != nil {
		return zero, btrfsResources{}, err
	}
	if after != name {
		return zero, btrfsResources{}, ErrChanged
	}
	resources.GlobalReserve = profiles.Global.Total
	return p, resources, nil
}
