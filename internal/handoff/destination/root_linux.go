//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

const directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK

func signature(file *os.File) (rootSignature, error) {
	var stat unix.Stat_t
	var sx unix.Statx_t
	if unix.Fstat(int(file.Fd()), &stat) != nil {
		return rootSignature{}, ErrIO
	}
	const need = unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_INO | unix.STATX_UID | unix.STATX_GID | unix.STATX_MNT_ID
	if unix.Statx(int(file.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, need, &sx) != nil || sx.Mask&need != need || sx.Mnt_id == 0 {
		return rootSignature{}, ErrUnsupported
	}
	if uint64(stat.Dev) != unix.Mkdev(sx.Dev_major, sx.Dev_minor) || stat.Ino != sx.Ino || stat.Uid != sx.Uid || stat.Gid != sx.Gid || stat.Mode != uint32(sx.Mode) {
		return rootSignature{}, ErrChanged
	}
	return rootSignature{uint64(stat.Dev), stat.Ino, sx.Mnt_id, stat.Uid, stat.Gid, stat.Mode}, nil
}

func safeDirectory(s rootSignature, final bool) bool {
	if s.mode&unix.S_IFMT != unix.S_IFDIR || s.mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) != 0 {
		return false
	}
	if final {
		return s.uid == uint32(os.Geteuid()) && s.mode&0777 == 0700
	}
	return (s.uid == 0 || s.uid == uint32(os.Geteuid())) && s.mode&0022 == 0
}

func inspectPlatform(ctx context.Context, path string) (result *Inspection, err error) {
	if ctx == nil {
		return nil, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return nil, ErrUnsafe
	}
	if err := handoff.ValidatePaths([]string{strings.TrimPrefix(path, "/")}); err != nil {
		return nil, ErrUnsafe
	}
	fd, openErr := unix.Open("/", directoryFlags, 0)
	if openErr != nil {
		return nil, ErrUnsafe
	}
	current := os.NewFile(uintptr(fd), "destination-ancestor")
	defer func() {
		if current != nil {
			if closeErr := current.Close(); closeErr != nil && err == nil {
				result = nil
				err = ErrIO
			}
		}
	}()
	first, statErr := signature(current)
	if statErr != nil {
		return nil, statErr
	}
	if !safeDirectory(first, false) {
		return nil, ErrUnsafe
	}
	chain := []rootSignature{first}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for index, part := range parts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fd, openErr := unix.Openat(int(current.Fd()), part, directoryFlags, 0)
		if openErr != nil {
			return nil, ErrUnsafe
		}
		next := os.NewFile(uintptr(fd), "destination-directory")
		state, statErr := signature(next)
		if statErr != nil || !safeDirectory(state, index == len(parts)-1) {
			next.Close()
			if statErr != nil {
				return nil, statErr
			}
			return nil, ErrUnsafe
		}
		if err := current.Close(); err != nil {
			current = nil
			next.Close()
			return nil, ErrIO
		}
		current = next
		chain = append(chain, state)
	}
	last := chain[len(chain)-1]
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result = &Inspection{file: current, ref: RootRef{Path: path, Identity: fmt.Sprintf("%x:%x:%x", last.dev, last.ino, last.mount)}, chain: chain}
	current = nil
	return result, nil
}

func revalidate(ctx context.Context, held *os.File, ref RootRef, chain []rootSignature) error {
	if len(chain) == 0 {
		return ErrUnsafe
	}
	state, err := signature(held)
	if err != nil {
		return err
	}
	if state != chain[len(chain)-1] || !safeDirectory(state, true) {
		return ErrChanged
	}
	fresh, err := inspectPlatform(ctx, ref.Path)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrChanged
	}
	equal := fresh.ref == ref && reflect.DeepEqual(fresh.chain, chain)
	if err := fresh.Close(); err != nil {
		return err
	}
	if !equal {
		return ErrChanged
	}
	return nil
}

func namespaceAdmission(root *os.File, name string) error {
	var state unix.Stat_t
	err := unix.Fstatat(int(root.Fd()), name, &state, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil {
		return ErrNamespace
	}
	if !errors.Is(err, unix.ENOENT) {
		return ErrIO
	}
	fd, err := unix.Openat(int(root.Fd()), ".", directoryFlags, 0)
	if err != nil {
		return ErrIO
	}
	copy := os.NewFile(uintptr(fd), "destination-retention-sample")
	entries, readErr := copy.Readdirnames(MaxRootEntries + 1)
	closeErr := copy.Close()
	if closeErr != nil || readErr != nil && readErr != io.EOF {
		return ErrIO
	}
	if len(entries) >= MaxRootEntries {
		return ErrLimit
	}
	return nil
}

type storageSample struct {
	filesystem, profile, dataDevice, namespaceDevice string
	capacity                                         Capacity
	fingerprint                                      string
	dynamic                                          *dynamicResources
}

func openPlatform(ctx context.Context, i *Inspection, m handoff.Export, a Approval) (*Admission, error) {
	return openApproved(ctx, i, m, a, probeLinux)
}

// Private deterministic observation seam; no caller/flag/environment selects it.
func openApproved(ctx context.Context, i *Inspection, m handoff.Export, a Approval, probe func(context.Context, *os.File, rootSignature) (storageSample, error)) (result *Admission, err error) {
	if i == nil || i.file == nil {
		return nil, ErrUnsafe
	}
	root := i.file
	i.file = nil
	defer func() {
		if root != nil {
			if closeErr := root.Close(); closeErr != nil && err == nil {
				result = nil
				err = ErrIO
			}
		}
	}()
	if ctx == nil {
		return nil, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if manifestErr := m.Validate(); manifestErr != nil {
		if errors.Is(manifestErr, handoff.ErrLimitExceeded) {
			return nil, errors.Join(ErrLimit, manifestErr)
		}
		return nil, errors.Join(ErrManifest, manifestErr)
	}
	if m.Files != nil {
		m.Files = append([]handoff.File{}, m.Files...)
	}
	digest, manifestErr := m.Digest()
	if manifestErr != nil {
		return nil, errors.Join(ErrManifest, manifestErr)
	}
	// Preflight directory/resource-policy input before any new filesystem sample.
	if _, planErr := PlanResources(m, 4096); planErr != nil {
		return nil, planErr
	}
	if !a.Approved || !a.Quiescent || a.Root != i.ref || a.ManifestDigest != digest || a.DestinationPolicyDigest != PolicyDigest() {
		return nil, ErrApproval
	}
	if err := revalidate(ctx, root, i.ref, i.chain); err != nil {
		return nil, err
	}
	name := "workspace-" + m.WorkspaceID
	if err := namespaceAdmission(root, name); err != nil {
		return nil, err
	}
	sample, err := probe(ctx, root, i.chain[len(i.chain)-1])
	if err != nil {
		return nil, err
	}
	requirements, err := PlanResources(m, sample.capacity.AllocationUnit)
	if err != nil {
		return nil, err
	}
	if err := checkStorageCapacity(requirements, sample); err != nil {
		return nil, err
	}
	if err := revalidate(ctx, root, i.ref, i.chain); err != nil {
		return nil, err
	}
	if err := namespaceAdmission(root, name); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result = &Admission{file: root, snapshot: Snapshot{Root: i.ref, Namespace: name, ManifestDigest: digest, DestinationPolicyDigest: PolicyDigest(), Filesystem: sample.filesystem, Profile: sample.profile, DataDevice: sample.dataDevice, NamespaceDevice: sample.namespaceDevice, Requirements: requirements, Capacity: sample.capacity}, chain: append([]rootSignature{}, i.chain...), fingerprint: sample.fingerprint}
	if sample.dynamic != nil {
		result.snapshot.InodeAccounting = "dynamic_not_reported"
		result.snapshot.MetadataHeadroom = sample.dynamic.metadata
		result.snapshot.SystemHeadroom = sample.dynamic.system
	}
	root = nil
	return result, nil
}
