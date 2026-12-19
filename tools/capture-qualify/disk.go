package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	diskPlistLimit  = 128 << 10
	diskNodeLimit   = 4096
	diskDepthLimit  = 24
	diskDeviceLimit = 8
)

var diskSelector = regexp.MustCompile(`^disk[0-9]+(s[0-9]+)*$`)
var wholeDiskSelector = regexp.MustCompile(`^disk[0-9]+$`)

// diskQuery is injected for synthetic tests. Production binds it only to
// runMetadata and the fixed /usr/sbin/diskutil executable, never a shell.
type diskQuery func(context.Context, ...string) ([]byte, error)

type diskPlistReader struct {
	d     *xml.Decoder
	nodes int
}

func (p *diskPlistReader) token() (xml.Token, error) {
	for {
		t, err := p.d.Token()
		if err != nil {
			return nil, err
		}
		switch v := t.(type) {
		case xml.Comment:
			continue
		case xml.CharData:
			if strings.TrimSpace(string(v)) == "" {
				continue
			}
		}
		return t, nil
	}
}

func (p *diskPlistReader) value(start xml.StartElement, depth int) (any, error) {
	p.nodes++
	if depth > diskDepthLimit || p.nodes > diskNodeLimit || start.Name.Space != "" || len(start.Attr) != 0 {
		return nil, errors.New("unsupported plist structure")
	}
	switch start.Name.Local {
	case "dict", "array":
		m := make(map[string]any)
		var a []any
		for {
			t, err := p.token()
			if err != nil {
				return nil, errors.New("malformed plist collection")
			}
			if end, ok := t.(xml.EndElement); ok && end.Name == start.Name {
				if start.Name.Local == "dict" {
					return m, nil
				}
				return a, nil
			}
			s, ok := t.(xml.StartElement)
			if !ok {
				return nil, errors.New("malformed plist entry")
			}
			key := ""
			if start.Name.Local == "dict" {
				if s.Name.Local != "key" {
					return nil, errors.New("missing plist key")
				}
				k, err := p.value(s, depth+1)
				if err != nil {
					return nil, err
				}
				key = k.(string)
				if _, exists := m[key]; exists {
					return nil, errors.New("duplicate plist key")
				}
				t, err = p.token()
				if err != nil {
					return nil, errors.New("missing plist value")
				}
				s, ok = t.(xml.StartElement)
				if !ok || s.Name.Local == "key" {
					return nil, errors.New("invalid plist value")
				}
			}
			if s.Name.Local == "key" {
				return nil, errors.New("unexpected plist key")
			}
			v, err := p.value(s, depth+1)
			if err != nil {
				return nil, err
			}
			if start.Name.Local == "dict" {
				m[key] = v
			} else {
				a = append(a, v)
			}
		}
	case "key", "string", "integer", "real", "date", "data", "true", "false":
		var b strings.Builder
		for {
			t, err := p.d.Token()
			if err != nil {
				return nil, errors.New("malformed plist scalar")
			}
			switch v := t.(type) {
			case xml.CharData:
				b.Write(v)
			case xml.EndElement:
				if v.Name != start.Name {
					return nil, errors.New("malformed plist scalar")
				}
				if start.Name.Local == "true" || start.Name.Local == "false" {
					if strings.TrimSpace(b.String()) != "" {
						return nil, errors.New("invalid plist boolean")
					}
					return start.Name.Local == "true", nil
				}
				// Keep scalar types distinct: an integer cannot prove a string field.
				if start.Name.Local == "string" || start.Name.Local == "key" {
					return b.String(), nil
				}
				return struct{}{}, nil
			default:
				return nil, errors.New("unsupported plist scalar content")
			}
		}
	default:
		return nil, errors.New("unsupported plist value type")
	}
}

func parseDiskPlist(data []byte) (map[string]any, error) {
	if len(data) == 0 || len(data) > diskPlistLimit {
		return nil, errors.New("disk metadata exceeds bounds or is empty")
	}
	p := diskPlistReader{d: xml.NewDecoder(bytes.NewReader(data))}
	t, err := p.token()
	if pi, ok := t.(xml.ProcInst); ok && pi.Target == "xml" {
		t, err = p.token()
	}
	if directive, ok := t.(xml.Directive); ok {
		if strings.TrimSpace(string(directive)) != `DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"` {
			return nil, errors.New("unsupported plist declaration")
		}
		t, err = p.token()
	}
	root, ok := t.(xml.StartElement)
	if err != nil || !ok || root.Name != (xml.Name{Local: "plist"}) || len(root.Attr) != 1 || root.Attr[0].Name != (xml.Name{Local: "version"}) || root.Attr[0].Value != "1.0" {
		return nil, errors.New("unsupported plist envelope")
	}
	t, err = p.token()
	start, ok := t.(xml.StartElement)
	if err != nil || !ok || start.Name.Local != "dict" {
		return nil, errors.New("missing plist dictionary")
	}
	v, err := p.value(start, 1)
	if err != nil {
		return nil, err
	}
	t, err = p.token()
	end, ok := t.(xml.EndElement)
	if err != nil || !ok || end.Name != root.Name {
		return nil, errors.New("invalid plist ending")
	}
	if _, err = p.token(); err != io.EOF {
		return nil, errors.New("trailing plist content")
	}
	return v.(map[string]any), nil
}

func diskString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func rejectDiskImage(m map[string]any) error {
	if v, exists := m["DiskImage"]; exists && v != false {
		return errors.New("disk image or ambiguous image metadata refused")
	}
	protocol := strings.ToLower(diskString(m, "BusProtocol"))
	if strings.Contains(protocol, "image") || strings.Contains(protocol, "virtual") || strings.Contains(protocol, "ram") {
		return errors.New("nonphysical disk protocol refused")
	}
	return nil
}

// verifyDiskMetadata proves backing using trusted host/OS reporting. It is not
// a claim that a hypervisor cannot present virtual storage as physical hardware.
// It never creates directories, opens fixtures, or enumerates other containers.
func verifyDiskMetadata(ctx context.Context, filesystem, mount string, query diskQuery) (diskInfo, error) {
	if err := ctx.Err(); err != nil {
		return diskInfo{}, err
	}
	if filesystem != "apfs" && filesystem != "hfs" {
		return diskInfo{}, errors.New("unsupported cache filesystem")
	}
	if !filepath.IsAbs(mount) || filepath.Clean(mount) != mount || strings.ContainsRune(mount, 0) {
		return diskInfo{}, errors.New("invalid kernel mountpoint")
	}
	commands := 0
	get := func(args ...string) (map[string]any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		commands++
		if commands > 2+2*diskDeviceLimit {
			return nil, errors.New("disk query budget exceeded")
		}
		data, err := query(ctx, args...)
		if err != nil {
			// Do not propagate subprocess output, volume names, or serials.
			return nil, errors.New("disk metadata query failed")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return parseDiskPlist(data)
	}
	volume, err := get("info", "-plist", mount)
	if err != nil {
		return diskInfo{}, err
	}
	if diskString(volume, "MountPoint") != mount || !diskSelector.MatchString(diskString(volume, "DeviceIdentifier")) {
		return diskInfo{}, errors.New("unproven mounted volume identity")
	}
	if err := rejectDiskImage(volume); err != nil {
		return diskInfo{}, err
	}
	var stores []string
	if filesystem == "apfs" {
		container := diskString(volume, "APFSContainerReference")
		if !wholeDiskSelector.MatchString(container) {
			return diskInfo{}, errors.New("invalid APFS container reference")
		}
		list, err := get("apfs", "list", "-plist", container)
		if err != nil {
			return diskInfo{}, err
		}
		containers, ok := list["Containers"].([]any)
		if !ok || len(containers) == 0 || len(containers) > diskDeviceLimit {
			return diskInfo{}, errors.New("unsupported APFS container schema")
		}
		matches := 0
		for _, entry := range containers {
			c, ok := entry.(map[string]any)
			if !ok {
				return diskInfo{}, errors.New("unsupported APFS container entry")
			}
			if diskString(c, "ContainerReference") != container {
				continue
			}
			matches++
			physical, ok := c["PhysicalStores"].([]any)
			if !ok || len(physical) == 0 || len(physical) > diskDeviceLimit {
				return diskInfo{}, errors.New("unproven APFS physical stores")
			}
			for _, entry := range physical {
				s, ok := entry.(map[string]any)
				if !ok || !diskSelector.MatchString(diskString(s, "DeviceIdentifier")) {
					return diskInfo{}, errors.New("invalid APFS store selector")
				}
				stores = append(stores, diskString(s, "DeviceIdentifier"))
			}
		}
		if matches != 1 {
			return diskInfo{}, errors.New("selected APFS container not uniquely proven")
		}
	} else {
		// HFS has no APFS container indirection; the mounted volume supplies
		// ParentWholeDisk just as a physical store does.
		stores = []string{diskString(volume, "DeviceIdentifier")}
	}
	physical := make(map[string]bool)
	seenStores := make(map[string]bool)
	for _, store := range stores {
		if seenStores[store] {
			return diskInfo{}, errors.New("duplicate physical store")
		}
		seenStores[store] = true
		info := volume
		if filesystem == "apfs" {
			info, err = get("info", "-plist", store)
			if err != nil {
				return diskInfo{}, err
			}
		}
		if diskString(info, "DeviceIdentifier") != store {
			return diskInfo{}, errors.New("physical store identity mismatch")
		}
		if err := rejectDiskImage(info); err != nil {
			return diskInfo{}, err
		}
		if v, exists := info["VirtualOrPhysical"]; exists && v != "Physical" {
			return diskInfo{}, errors.New("nonphysical or ambiguous store metadata refused")
		}
		whole := diskString(info, "ParentWholeDisk")
		if !wholeDiskSelector.MatchString(whole) {
			return diskInfo{}, errors.New("unproven parent whole disk")
		}
		if physical[whole] {
			continue
		}
		info, err = get("info", "-plist", whole)
		if err != nil {
			return diskInfo{}, err
		}
		protocol := diskString(info, "BusProtocol")
		if diskString(info, "DeviceIdentifier") != whole || info["Whole"] != true || diskString(info, "VirtualOrPhysical") != "Physical" || strings.TrimSpace(protocol) == "" {
			return diskInfo{}, errors.New("whole disk lacks positive physical proof")
		}
		if err := rejectDiskImage(info); err != nil {
			return diskInfo{}, err
		}
		physical[whole] = true
	}
	if len(physical) == 0 || len(physical) > diskDeviceLimit {
		return diskInfo{}, errors.New("physical backing not bounded and proven")
	}
	disks := make([]string, 0, len(physical))
	for disk := range physical {
		disks = append(disks, disk)
	}
	sort.Strings(disks)
	if err := ctx.Err(); err != nil {
		return diskInfo{}, err
	}
	return diskInfo{Filesystem: filesystem, Mount: mount, PhysicalDisks: disks}, nil
}
