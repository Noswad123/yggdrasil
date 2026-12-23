//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"path"
	"strconv"
	"strings"
)

func btrfsMountNumber(s string, limit uint64) (uint64, bool) {
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil && n <= limit && strconv.FormatUint(n, 10) == s
}

// Paths are descriptive kernel strings only, never authority for opening files.
func btrfsMountPath(s string) bool {
	if len(s) == 0 || len(s) > 4096 {
		return false
	}
	var decoded strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			if i+3 >= len(s) {
				return false
			}
			switch s[i+1 : i+4] {
			case "040":
				c = ' '
			case "011":
				c = '\t'
			case "012":
				c = '\n'
			case "134":
				c = '\\'
			default:
				return false
			}
			i += 3
		} else if c <= ' ' || c == 127 {
			return false
		}
		decoded.WriteByte(c)
	}
	p := decoded.String()
	return strings.HasPrefix(p, "/") && path.Clean(p) == p
}

func btrfsMountOptions(text string, super bool, treeID uint64) bool {
	options := strings.Split(text, ",")
	if len(options) > 64 {
		return false
	}
	seen := make(map[string]bool, len(options))
	rw, subvolID := false, false
	for _, option := range options {
		key, value, hasValue := strings.Cut(option, "=")
		// Normalize mutually exclusive variants as well as literal duplicate keys.
		group := key
		switch key {
		case "rw", "ro":
			group = "rw"
		case "relatime", "noatime", "strictatime":
			group = "atime"
		case "ssd", "nossd":
			group = "ssd"
		case "ssd_spread", "nossd_spread":
			group = "ssd_spread"
		case "discard", "nodiscard":
			group = "discard"
		case "compress", "compress-force":
			group = "compress"
		case "flushoncommit", "noflushoncommit":
			group = "flushoncommit"
		}
		if seen[group] {
			return false
		}
		seen[group] = true
		if key == "rw" && !hasValue {
			rw = true
			continue
		}
		if !super {
			switch key {
			case "relatime", "noatime", "strictatime", "nodiratime", "lazytime", "seclabel", "nosuid", "nodev", "noexec":
				if !hasValue {
					continue
				}
			}
			return false
		}
		switch key {
		case "ssd", "nossd", "ssd_spread", "nossd_spread", "nodiscard", "datacow", "datasum", "noautodefrag", "flushoncommit", "noflushoncommit", "user_subvol_rm_allowed":
			if hasValue {
				return false
			}
		case "discard":
			if hasValue && value != "async" {
				return false
			}
		case "space_cache":
			if !hasValue || value != "v2" {
				return false
			}
		case "compress", "compress-force":
			algorithm, level, hasLevel := strings.Cut(value, ":")
			if !hasValue || algorithm != "zlib" && algorithm != "lzo" && algorithm != "zstd" {
				return false
			}
			if hasLevel {
				limit := uint64(9)
				if algorithm == "zstd" {
					limit = 15
				}
				n, ok := btrfsMountNumber(level, limit)
				if !ok || n == 0 || algorithm == "lzo" {
					return false
				}
			}
		case "commit", "thread_pool", "max_inline", "metadata_ratio":
			limit := uint64(1024)
			if key == "commit" {
				limit = 300
			} else if key == "max_inline" {
				limit = 65536
			}
			n, ok := btrfsMountNumber(value, limit)
			if !hasValue || !ok || n == 0 && (key == "commit" || key == "thread_pool") {
				return false
			}
		case "subvolid":
			n, ok := btrfsMountNumber(value, ^uint64(0))
			if !hasValue || !ok || n != treeID {
				return false
			}
			subvolID = true
		case "subvol":
			if !hasValue || !btrfsMountPath(value) {
				return false
			}
		default:
			return false
		}
	}
	return rw && (!super || subvolID)
}

// matchBtrfsMount joins the held root's ordinary STATX_MNT_ID to mountinfo;
// GET_SUBVOL_INFO.TreeID is the subvolume authority. Anonymous st_dev and
// mountinfo major:minor need not equal each other or any member block device.
// Visible options cannot attest administrative history: one-shot recovery
// options may have cleared. Trusted history remains a caller precondition.
func matchBtrfsMount(data []byte, wantID, treeID uint64) error {
	if len(data) == 0 || len(data) > 1<<20 || data[len(data)-1] != '\n' || bytes.IndexByte(data, 0) >= 0 {
		return ErrLimit
	}
	if wantID == 0 || treeID != 5 && treeID < 256 {
		return ErrBacking
	}
	matched := false
	for _, line := range strings.Split(string(data[:len(data)-1]), "\n") {
		if len(line) > 16<<10 {
			return ErrLimit
		}
		idText, _, found := strings.Cut(line, " ")
		id, ok := btrfsMountNumber(idText, ^uint64(0))
		if !found || !ok || id == 0 {
			return ErrBacking
		}
		// Unrelated filesystems need only a bounded ordinary mount ID parse.
		if id != wantID {
			continue
		}
		if matched {
			return ErrBacking
		}
		matched = true
		fields := strings.Split(line, " ")
		if len(fields) < 10 || len(fields) > 64 {
			return ErrBacking
		}
		separator := -1
		for i, field := range fields {
			if field == "" {
				return ErrBacking
			}
			if field == "-" {
				if separator != -1 {
					return ErrBacking
				}
				separator = i
			}
		}
		parent, ok := btrfsMountNumber(fields[1], ^uint64(0))
		if !ok || parent == 0 || separator < 6 || separator+4 != len(fields) || fields[separator+1] != "btrfs" {
			return ErrBacking
		}
		major, minor, found := strings.Cut(fields[2], ":")
		_, majorOK := btrfsMountNumber(major, 1<<32-1)
		_, minorOK := btrfsMountNumber(minor, 1<<32-1)
		if !found || !majorOK || !minorOK || !btrfsMountPath(fields[3]) || !btrfsMountPath(fields[4]) {
			return ErrBacking
		}
		optional := make(map[string]bool)
		for _, field := range fields[6:separator] {
			key, value, hasValue := strings.Cut(field, ":")
			if optional[key] {
				return ErrBacking
			}
			optional[key] = true
			switch key {
			case "shared", "master", "propagate_from":
				n, ok := btrfsMountNumber(value, ^uint64(0))
				if !hasValue || !ok || n == 0 {
					return ErrBacking
				}
			case "unbindable":
				if hasValue {
					return ErrBacking
				}
			default:
				return ErrBacking
			}
		}
		if !btrfsMountOptions(fields[5], false, treeID) || !btrfsMountOptions(fields[separator+3], true, treeID) {
			return ErrBacking
		}
	}
	if !matched {
		return ErrBacking
	}
	return nil
}
