//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Native LP64 ABI from Linux v6.12 fs/xfs/libxfs/xfs_fs.h, not a raw-device read.
// Modern geometry includes known-sick reporting and returns version 5. Other
// architectures/ABIs are deliberately unsupported; no compat ioctl fallback.
type xfsGeometry struct {
	Blocksize, Rtextsize, Agblocks, Agcount, Logblocks, Sectsize, Inodesize, Imaxpct uint32
	Datablocks, Rtblocks, Rtextents, Logstart                                        uint64
	UUID                                                                             [16]byte
	Sunit, Swidth                                                                    uint32
	Version                                                                          int32
	Flags, Logsectsize, Rtsectsize, Dirblocksize, Logsunit, Sick, Checked            uint32
	Reserved                                                                         [17]uint64
}

const xfsGeometryRequest = 0x8100587e

var _ [256 - int(unsafe.Sizeof(xfsGeometry{}))]byte
var _ [int(unsafe.Sizeof(xfsGeometry{})) - 256]byte
var _ [112 - int(unsafe.Offsetof(xfsGeometry{}.Sick))]byte
var _ [int(unsafe.Offsetof(xfsGeometry{}.Sick)) - 112]byte

func geometryFD(file *os.File) (xfsGeometry, error) {
	var g xfsGeometry
	result, _, errno := unix.Syscall(unix.SYS_IOCTL, file.Fd(), xfsGeometryRequest, uintptr(unsafe.Pointer(&g)))
	runtime.KeepAlive(file)
	runtime.KeepAlive(&g)
	if errno != 0 || result != 0 {
		return xfsGeometry{}, ErrBacking
	}
	return g, nil
}

func validateGeometry(g xfsGeometry, unit uint64) error {
	if g.Version != 5 || g.Sick != 0 || g.Blocksize < 512 || g.Blocksize > 65536 || g.Blocksize&(g.Blocksize-1) != 0 || uint64(g.Blocksize) != unit || g.Datablocks == 0 || g.Agblocks == 0 || g.Agcount == 0 || g.Logblocks == 0 || g.Logstart == 0 || g.Logstart >= g.Datablocks || uint64(g.Logblocks) > g.Datablocks-g.Logstart || g.Rtblocks != 0 || g.Rtextents != 0 || g.UUID == ([16]byte{}) {
		return ErrBacking
	}
	// rtblocks=0 excludes configured realtime allocation capacity, not every
	// possible open realtime device or flush. No hardware/health attestation.
	return nil
}

func statfsFD(file *os.File) (unix.Statfs_t, Capacity, error) {
	var s unix.Statfs_t
	if unix.Fstatfs(int(file.Fd()), &s) != nil {
		return s, Capacity{}, ErrIO
	}
	if s.Type != unix.XFS_SUPER_MAGIC && s.Type != unix.BTRFS_SUPER_MAGIC {
		return s, Capacity{}, ErrUnsupported
	}
	if s.Bsize <= 0 || s.Frsize != s.Bsize {
		return s, Capacity{}, ErrResources
	}
	return s, Capacity{AllocationUnit: uint64(s.Frsize), Blocks: s.Blocks, FreeBlocks: s.Bfree, AvailableBlocks: s.Bavail, Files: s.Files, FreeInodes: s.Ffree, ReadOnly: s.Flags&unix.ST_RDONLY != 0}, nil
}

// matchMount joins ordinary STATX_MNT_ID, not the distinct UNIQUE ID domain.
// Refuse subtree/bind mounts and ambiguous/incomplete/malformed mount records.
func matchMount(data []byte, wantID uint64, device string) error {
	if len(data) == 0 || len(data) > 1<<20 || data[len(data)-1] != '\n' || strings.ContainsRune(string(data), 0) {
		return ErrLimit
	}
	matched := false
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if len(line) > 16<<10 {
			return ErrLimit
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			return ErrBacking
		}
		id, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || strconv.FormatUint(id, 10) != fields[0] {
			return ErrBacking
		}
		if id != wantID {
			continue
		}
		if matched {
			return ErrBacking
		}
		matched = true
		separator := -1
		for index, field := range fields {
			if field == "-" {
				if separator != -1 {
					return ErrBacking
				}
				separator = index
			}
		}
		if separator < 6 || separator+4 != len(fields) || fields[2] != device || fields[3] != "/" || fields[separator+1] != "xfs" {
			return ErrBacking
		}
		for _, options := range []string{fields[5], fields[separator+3]} {
			rw := false
			for _, option := range strings.Split(options, ",") {
				if option == "ro" {
					return ErrBacking
				}
				if option == "rw" {
					rw = true
				}
			}
			if !rw {
				return ErrBacking
			}
		}
	}
	if !matched {
		return ErrBacking
	}
	return nil
}

type kernelMetadata struct {
	ctx       context.Context
	sys, proc *os.File
	queries   int
}

func metadataAnchor(name string, magic int64) (*os.File, error) {
	// /sys and /proc are fixed single-component roots. Privileged mount namespace
	// replacement is outside scope; filesystem magic alone is not authentication.
	rootFD, err := unix.Open("/", directoryFlags, 0)
	if err != nil {
		return nil, ErrIO
	}
	fd, openErr := unix.Openat(rootFD, name, directoryFlags, 0)
	closeErr := unix.Close(rootFD)
	if openErr != nil {
		return nil, ErrBacking
	}
	file := os.NewFile(uintptr(fd), "kernel-metadata-anchor")
	var s unix.Statfs_t
	var stat unix.Stat_t
	if closeErr != nil || unix.Fstatfs(fd, &s) != nil || int64(s.Type) != magic || unix.Fstat(fd, &stat) != nil || stat.Uid != 0 || stat.Mode&0022 != 0 {
		file.Close()
		return nil, ErrBacking
	}
	return file, nil
}

func (k *kernelMetadata) budget() error {
	if err := k.ctx.Err(); err != nil {
		return err
	}
	k.queries++
	if k.queries > 64 {
		return ErrLimit
	}
	return nil
}
func confined(p string) bool {
	return p != "" && p != "." && len(p) <= 4096 && !strings.HasPrefix(p, "/") && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\x00\\\n\r")
}
func openBeneath(parent *os.File, p string, flags int, links bool) (*os.File, error) {
	if !confined(p) {
		return nil, ErrBacking
	}
	resolve := uint64(unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS)
	if !links {
		resolve |= unix.RESOLVE_NO_SYMLINKS
	}
	fd, err := unix.Openat2(int(parent.Fd()), p, &unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC), Resolve: resolve})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "bounded-kernel-metadata"), nil
}

func (k *kernelMetadata) ResolveDir(p string) (string, error) {
	if err := k.budget(); err != nil {
		return "", err
	}
	file, err := openBeneath(k.sys, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, true)
	if err != nil {
		return "", err
	}
	var fs unix.Statfs_t
	if unix.Fstatfs(int(file.Fd()), &fs) != nil || fs.Type != unix.SYSFS_MAGIC {
		file.Close()
		return "", ErrBacking
	}
	// Read only this process's held FD link, not any other process metadata.
	buffer := make([]byte, 4097)
	n, readErr := unix.Readlinkat(int(k.proc.Fd()), fmt.Sprintf("fd/%d", file.Fd()), buffer)
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || n <= len("/sys/") || n >= 4096 {
		return "", ErrBacking
	}
	value := string(buffer[:n])
	if !strings.HasPrefix(value, "/sys/") || !confined(value[len("/sys/"):]) {
		return "", ErrBacking
	}
	return value[len("/sys/"):], nil
}

func readMetadata(file *os.File, limit int) (data []byte, err error) {
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			data = nil
			err = ErrIO
		}
	}()
	var state unix.Stat_t
	if unix.Fstat(int(file.Fd()), &state) != nil || state.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, ErrBacking
	}
	data, err = io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, ErrIO
	}
	if len(data) > limit {
		return nil, ErrLimit
	}
	return data, nil
}

func (k *kernelMetadata) ReadText(p string) (string, error) {
	if err := k.budget(); err != nil {
		return "", err
	}
	file, err := openBeneath(k.sys, p, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, false)
	if err != nil {
		return "", err
	}
	data, err := readMetadata(file, 128)
	if err != nil {
		return "", err
	}
	if err := k.ctx.Err(); err != nil {
		return "", err
	}
	return string(data), nil
}

func (k *kernelMetadata) EmptyDir(p string) error {
	if err := k.budget(); err != nil {
		return err
	}
	file, err := openBeneath(k.sys, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK, false)
	if err != nil {
		return err
	}
	entries, readErr := file.Readdirnames(1)
	closeErr := file.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) || closeErr != nil {
		return ErrIO
	}
	if len(entries) != 0 {
		return ErrBacking
	}
	return k.ctx.Err()
}

func probeLinux(ctx context.Context, root *os.File, identity rootSignature) (result storageSample, err error) {
	if err := ctx.Err(); err != nil {
		return storageSample{}, err
	}
	fs, capacity, err := statfsFD(root)
	if err != nil {
		return storageSample{}, err
	}
	if fs.Type == unix.BTRFS_SUPER_MAGIC {
		return probeBtrfsLinux(ctx, root, identity, fs, capacity)
	}
	g, err := geometryFD(root)
	if err != nil {
		return storageSample{}, err
	}
	if err := validateGeometry(g, capacity.AllocationUnit); err != nil {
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
	return verifyBackingSamples(ctx, identity, fs, capacity, g, nativeSamples{
		mountinfo: func() ([]byte, error) {
			mount, err := openBeneath(proc, "mountinfo", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, false)
			if err != nil {
				return nil, ErrBacking
			}
			return readMetadata(mount, 1<<20)
		},
		nvme: func(device string) (nvmeProof, error) {
			return proveNVMe(ctx, device, &kernelMetadata{ctx: ctx, sys: sys, proc: proc})
		},
		geometry: func() (xfsGeometry, error) { return geometryFD(root) },
		statfs:   func() (unix.Statfs_t, Capacity, error) { return statfsFD(root) },
	})
}

// Private sampling seam exercises drift/error orchestration without touching
// live kernel topology in synthetic tests. Production bindings above are fixed.
type nativeSamples struct {
	mountinfo func() ([]byte, error)
	nvme      func(string) (nvmeProof, error)
	geometry  func() (xfsGeometry, error)
	statfs    func() (unix.Statfs_t, Capacity, error)
}

func verifyBackingSamples(ctx context.Context, identity rootSignature, fs unix.Statfs_t, initialCapacity Capacity, g xfsGeometry, samples nativeSamples) (storageSample, error) {
	if fs.Type != unix.XFS_SUPER_MAGIC {
		return storageSample{}, ErrUnsupported
	}
	if err := validateGeometry(g, initialCapacity.AllocationUnit); err != nil {
		return storageSample{}, err
	}
	device := fmt.Sprintf("%d:%d", unix.Major(identity.dev), unix.Minor(identity.dev))
	var previous nvmeProof
	for pass := 0; pass < 2; pass++ {
		if err := ctx.Err(); err != nil {
			return storageSample{}, err
		}
		data, err := samples.mountinfo()
		if err != nil {
			return storageSample{}, err
		}
		if err := ctx.Err(); err != nil {
			return storageSample{}, err
		}
		if err := matchMount(data, identity.mount, device); err != nil {
			return storageSample{}, err
		}
		proof, err := samples.nvme(device)
		if err != nil {
			return storageSample{}, err
		}
		if err := ctx.Err(); err != nil {
			return storageSample{}, err
		}
		if pass == 1 && proof != previous {
			return storageSample{}, ErrChanged
		}
		previous = proof
		fresh, err := samples.geometry()
		if err != nil {
			return storageSample{}, err
		}
		if fresh != g {
			return storageSample{}, ErrChanged
		}
	}
	freshFS, capacity, err := samples.statfs()
	if err != nil {
		return storageSample{}, err
	}
	if freshFS.Type != fs.Type || freshFS.Fsid != fs.Fsid || freshFS.Bsize != fs.Bsize || freshFS.Frsize != fs.Frsize || freshFS.Flags != fs.Flags {
		return storageSample{}, ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return storageSample{}, err
	}
	data, _ := json.Marshal(struct {
		Geometry    xfsGeometry
		Proof       nvmeProof
		FSID        unix.Fsid
		Flags, Unit int64
	}{g, previous, fs.Fsid, fs.Flags, fs.Bsize})
	sum := sha256.Sum256(data)
	return storageSample{filesystem: "xfs", profile: "xfs-internal-log-zero-rt-capacity/direct-pcie-nvme", dataDevice: device, namespaceDevice: previous.NamespaceDevice, capacity: capacity, fingerprint: hex.EncodeToString(sum[:])}, nil
}
