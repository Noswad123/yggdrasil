//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path"
	"strconv"

	"golang.org/x/sys/unix"
)

func (k *kernelMetadata) SingleName(p string) (string, error) {
	if err := k.budget(); err != nil {
		return "", err
	}
	file, err := openBeneath(k.sys, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK, false)
	if err != nil {
		return "", err
	}
	names, readErr := file.Readdirnames(2)
	// Readdirnames(n>0) can return a short nonempty batch with nil error.
	// Require a separate empty EOF observation rather than treating that normal
	// singleton result as failure (or silently accepting an incomplete listing).
	if readErr == nil && len(names) == 1 {
		tail, tailErr := file.Readdirnames(1)
		if len(tail) != 0 || tailErr != io.EOF {
			readErr = ErrBacking
		} else {
			readErr = io.EOF
		}
	}
	closeErr := file.Close()
	if closeErr != nil {
		return "", ErrIO
	}
	if readErr != io.EOF || len(names) != 1 {
		return "", ErrBacking
	}
	if err := k.ctx.Err(); err != nil {
		return "", err
	}
	return names[0], nil
}

func (k *kernelMetadata) LinkDir(p string) (string, error) {
	if err := k.budget(); err != nil {
		return "", err
	}
	if !confined(p) {
		return "", ErrBacking
	}
	parent, err := openBeneath(k.sys, path.Dir(p), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK, false)
	if err != nil {
		return "", err
	}
	var state unix.Stat_t
	statErr := unix.Fstatat(int(parent.Fd()), path.Base(p), &state, unix.AT_SYMLINK_NOFOLLOW)
	closeErr := parent.Close()
	if closeErr != nil {
		return "", ErrIO
	}
	if statErr != nil || state.Mode&unix.S_IFMT != unix.S_IFLNK {
		return "", ErrBacking
	}
	return k.ResolveDir(p)
}

type btrfsNativeQueries struct {
	sample    func() (btrfsSample, error)
	metadata  func() btrfsMetadata
	mountinfo func() ([]byte, error)
	statfs    func() (unix.Statfs_t, Capacity, error)
}

func probeBtrfsLinux(ctx context.Context, root *os.File, identity rootSignature, fs unix.Statfs_t, capacity Capacity) (result storageSample, err error) {
	if err := ctx.Err(); err != nil {
		return storageSample{}, err
	}
	procRoot, err := metadataAnchor("proc", unix.PROC_SUPER_MAGIC)
	if err != nil {
		return storageSample{}, err
	}
	proc, openErr := openBeneath(procRoot, strconv.Itoa(os.Getpid()), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, false)
	closeErr := procRoot.Close()
	if openErr != nil {
		return storageSample{}, ErrBacking
	}
	if closeErr != nil {
		proc.Close()
		return storageSample{}, ErrIO
	}
	defer func() {
		if proc.Close() != nil && err == nil {
			result = storageSample{}
			err = ErrIO
		}
	}()
	sys, err := metadataAnchor("sys", unix.SYSFS_MAGIC)
	if err != nil {
		return storageSample{}, err
	}
	defer func() {
		if sys.Close() != nil && err == nil {
			result = storageSample{}
			err = ErrIO
		}
	}()
	return verifyBtrfsSamples(ctx, identity, fs, capacity, btrfsNativeQueries{
		sample:   func() (btrfsSample, error) { return readBtrfsSample(ctx, root) },
		metadata: func() btrfsMetadata { return &kernelMetadata{ctx: ctx, sys: sys, proc: proc} },
		mountinfo: func() ([]byte, error) {
			file, err := openBeneath(proc, "mountinfo", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, false)
			if err != nil {
				return nil, ErrBacking
			}
			return readMetadata(file, 1<<20)
		},
		statfs: func() (unix.Statfs_t, Capacity, error) { return statfsFD(root) },
	})
}

// Stable comparison uses only identity/configuration. Transaction generations,
// allocation totals/usage and reservation counters are deliberately not frozen.
func verifyBtrfsSamples(ctx context.Context, identity rootSignature, fs unix.Statfs_t, initial Capacity, q btrfsNativeQueries) (storageSample, error) {
	if ctx == nil {
		return storageSample{}, ErrUnsafe
	}
	if err := ctx.Err(); err != nil {
		return storageSample{}, err
	}
	if fs.Type != unix.BTRFS_SUPER_MAGIC {
		return storageSample{}, ErrUnsupported
	}
	if initial.Files != 0 || initial.FreeInodes != 0 || initial.ReadOnly {
		return storageSample{}, ErrResources
	}
	var previous btrfsProof
	var budgets [2]btrfsResources
	for pass := 0; pass < 2; pass++ {
		if err := ctx.Err(); err != nil {
			return storageSample{}, err
		}
		s, err := q.sample()
		if err != nil {
			return storageSample{}, err
		}
		key, _, err := validateBtrfsLayout(s)
		if err != nil {
			return storageSample{}, err
		}
		if uint64(s.FS.Sectorsize) != initial.AllocationUnit {
			return storageSample{}, ErrUnsupported
		}
		mount, err := q.mountinfo()
		if err != nil {
			return storageSample{}, err
		}
		if err := ctx.Err(); err != nil {
			return storageSample{}, err
		}
		if err := matchBtrfsMount(mount, identity.mount, s.Subvol.TreeID); err != nil {
			return storageSample{}, err
		}
		proof, budget, err := proveBtrfs(ctx, s, q.metadata())
		if err != nil {
			return storageSample{}, err
		}
		if pass == 1 && proof != previous {
			return storageSample{}, ErrChanged
		}
		previous = proof
		budgets[pass] = budget
		fresh, err := q.sample()
		if err != nil {
			return storageSample{}, err
		}
		freshKey, _, err := validateBtrfsLayout(fresh)
		if err != nil {
			return storageSample{}, err
		}
		if freshKey != key {
			return storageSample{}, ErrChanged
		}
	}
	freshFS, capacity, err := q.statfs()
	if err != nil {
		return storageSample{}, err
	}
	if freshFS.Type != fs.Type || freshFS.Fsid != fs.Fsid || freshFS.Bsize != fs.Bsize || freshFS.Frsize != fs.Frsize || freshFS.Flags != fs.Flags {
		return storageSample{}, ErrChanged
	}
	if capacity.Files != 0 || capacity.FreeInodes != 0 || capacity.ReadOnly || capacity.AllocationUnit != initial.AllocationUnit {
		return storageSample{}, ErrResources
	}
	dynamic, err := combineBtrfsResources(budgets[0], budgets[1])
	if err != nil {
		return storageSample{}, err
	}
	data, _ := json.Marshal(struct {
		Proof       btrfsProof
		FSID        unix.Fsid
		Flags, Unit int64
	}{previous, fs.Fsid, fs.Flags, fs.Bsize})
	sum := sha256.Sum256(data)
	if err := ctx.Err(); err != nil {
		return storageSample{}, err
	}
	return storageSample{filesystem: "btrfs", profile: btrfsProfile, dataDevice: previous.NVMe.DataDevice, namespaceDevice: previous.NVMe.NamespaceDevice, capacity: capacity, fingerprint: hex.EncodeToString(sum[:]), dynamic: dynamic}, nil
}
