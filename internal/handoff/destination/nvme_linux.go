//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// sysfsMetadata operates only relative to the caller's held, verified /sys
// anchor. ResolveDir returns a canonical, confined relative directory path.
// The native reader owns query, byte, and traversal budgets.
type sysfsMetadata interface {
	ResolveDir(string) (string, error)
	ReadText(string) (string, error)
	EmptyDir(string) error
}

// nvmeProof records kernel-reported topology, not hardware attestation. It is
// meaningful only in a trusted namespace with quiescent administrative state.
// Equality binds two passes to the same paths and critical attribute values;
// it does not make either pass an atomic snapshot or exclude an ABA change.
type nvmeProof struct {
	DataDevice      string
	NamespaceDevice string
	NamespacePath   string
	ControllerPath  string
	PCIPath         string
	Partition       bool
	NamespaceID     string
	PartitionNumber string
}

var (
	nvmePCIRoot        = regexp.MustCompile(`^pci[0-9a-f]{4}:[0-9a-f]{2}$`)
	nvmePCIBase        = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[01][0-9a-f]\.[0-7]$`)
	nvmeControllerName = regexp.MustCompile(`^nvme(0|[1-9][0-9]*)$`)
)

func nvmeDecimal(s string, positive bool) bool {
	n, err := strconv.ParseUint(s, 10, 32)
	return err == nil && (!positive || n != 0) && strconv.FormatUint(n, 10) == s
}

func nvmeDevice(s string) bool {
	major, minor, ok := strings.Cut(s, ":")
	return ok && nvmeDecimal(major, true) && nvmeDecimal(minor, false)
}

// proveNVMe binds device (obtained by the parent from the held root's st_dev)
// to a directly PCI-attached namespace or its actual partition child. Names
// constrain supported topology but never substitute for positive sysfs evidence.
// There are at most 20 metadata calls, with no directory walks or retries.
func proveNVMe(ctx context.Context, device string, q sysfsMetadata) (nvmeProof, error) {
	var zero nvmeProof
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !nvmeDevice(device) || q == nil {
		return zero, fmt.Errorf("%w: invalid NVMe device or metadata reader", ErrBacking)
	}

	// Check cancellation after calls too, including the final call. Preserve
	// reader errors (including limits) so the parent retains their classification.
	query := func(p string, resolve bool) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var s string
		var err error
		if resolve {
			s, err = q.ResolveDir(p)
		} else {
			s, err = q.ReadText(p)
		}
		if canceled := ctx.Err(); canceled != nil {
			return "", canceled
		}
		if err != nil {
			return "", fmt.Errorf("%w: %s: %w", ErrBacking, p, err)
		}
		if resolve {
			if s == "" || s == "." || len(s) > 4096 || strings.HasPrefix(s, "/") || path.Clean(s) != s || s == ".." || strings.HasPrefix(s, "../") || strings.ContainsAny(s, "\x00\\\r\n") {
				return "", fmt.Errorf("%w: noncanonical sysfs path", ErrBacking)
			}
		} else {
			// Accept the usual single sysfs newline, never arbitrary whitespace,
			// embedded newlines, or a potentially truncated oversized attribute.
			if len(s) > 128 {
				return "", fmt.Errorf("%w: oversized sysfs attribute", ErrBacking)
			}
			s = strings.TrimSuffix(s, "\n")
			if s == "" || strings.ContainsAny(s, "\x00\r\n\t ") {
				return "", fmt.Errorf("%w: malformed sysfs attribute", ErrBacking)
			}
		}
		return s, nil
	}
	check := func(p, want string, resolve bool) error {
		got, err := query(p, resolve)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%w: inconsistent %s", ErrBacking, p)
		}
		return nil
	}

	dataPath, err := query("dev/block/"+device, true)
	if err != nil {
		return zero, err
	}
	if err := check(dataPath+"/dev", device, false); err != nil {
		return zero, err
	}
	p := nvmeProof{DataDevice: device, NamespacePath: dataPath}
	partition, err := query(dataPath+"/partition", false)
	if err == nil {
		if !nvmeDecimal(partition, true) {
			return zero, fmt.Errorf("%w: invalid partition number", ErrBacking)
		}
		p.Partition, p.PartitionNumber = true, partition
		p.NamespacePath = path.Dir(dataPath)
		if path.Base(dataPath) != path.Base(p.NamespacePath)+"p"+partition {
			return zero, fmt.Errorf("%w: partition name contradicts attribute", ErrBacking)
		}
		if err := check(dataPath+"/subsystem", "class/block", true); err != nil {
			return zero, err
		}
		if _, err := query(p.NamespacePath+"/partition", false); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return zero, err
			}
			return zero, fmt.Errorf("%w: partition parent is not a namespace", ErrBacking)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return zero, err
	}

	parts := strings.Split(p.NamespacePath, "/")
	n := len(parts)
	if n < 6 || parts[0] != "devices" || !nvmePCIRoot.MatchString(parts[1]) || parts[n-3] != "nvme" || !nvmeControllerName.MatchString(parts[n-2]) {
		return zero, fmt.Errorf("%w: unsupported NVMe topology", ErrBacking)
	}
	for i := 2; i < n-3; i++ {
		if !nvmePCIBase.MatchString(parts[i]) || parts[i][:4] != parts[1][3:7] {
			return zero, fmt.Errorf("%w: unsupported PCI topology", ErrBacking)
		}
	}
	if parts[2][:7] != parts[1][3:] {
		return zero, fmt.Errorf("%w: inconsistent PCI root", ErrBacking)
	}
	nsName := strings.TrimPrefix(parts[n-1], parts[n-2]+"n")
	if nsName == parts[n-1] || !nvmeDecimal(nsName, true) {
		return zero, fmt.Errorf("%w: unsupported namespace name", ErrBacking)
	}
	p.ControllerPath = strings.Join(parts[:n-1], "/")
	p.PCIPath = strings.Join(parts[:n-3], "/")
	p.NamespaceDevice, err = query(p.NamespacePath+"/dev", false)
	if err != nil {
		return zero, err
	}
	if !nvmeDevice(p.NamespaceDevice) || (p.NamespaceDevice == device) == p.Partition {
		return zero, fmt.Errorf("%w: inconsistent namespace device", ErrBacking)
	}
	p.NamespaceID, err = query(p.NamespacePath+"/nsid", false)
	if err != nil {
		return zero, err
	}
	if !nvmeDecimal(p.NamespaceID, true) {
		return zero, fmt.Errorf("%w: invalid namespace ID", ErrBacking)
	}
	for _, relation := range []struct {
		p, want string
		resolve bool
	}{
		{p.NamespacePath + "/subsystem", "class/block", true},
		{p.NamespacePath + "/device", p.ControllerPath, true},
		{p.ControllerPath + "/subsystem", "class/nvme", true},
		{p.ControllerPath + "/device", p.PCIPath, true},
		{p.ControllerPath + "/transport", "pcie", false},
		{p.ControllerPath + "/state", "live", false},
		{p.ControllerPath + "/address", path.Base(p.PCIPath), false},
		{p.PCIPath + "/class", "0x010802", false},
		{p.PCIPath + "/subsystem", "bus/pci", true},
		{p.PCIPath + "/driver", "bus/pci/drivers/nvme", true},
	} {
		if err := check(relation.p, relation.want, relation.resolve); err != nil {
			return zero, err
		}
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	err = q.EmptyDir(p.NamespacePath + "/slaves")
	if canceled := ctx.Err(); canceled != nil {
		return zero, canceled
	}
	if err != nil {
		return zero, fmt.Errorf("%w: namespace slaves: %w", ErrBacking, err)
	}
	return p, nil
}
