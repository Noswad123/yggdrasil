//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

type stageIO struct {
	sync   func(*os.File) error
	close  func(*os.File) error
	write  func(*os.File, []byte) (int, error)
	chmod  func(*os.File, os.FileMode) error
	link   func(int, string, int, string, int) error
	unlink func(int, string, int) error
}

func nativeStageIO() stageIO {
	return stageIO{(*os.File).Sync, (*os.File).Close, (*os.File).Write, (*os.File).Chmod, unix.Linkat, unix.Unlinkat}
}

type stageState struct {
	sig                      rootSignature
	size                     int64
	links                    uint64
	mtSec, mtNS, ctSec, ctNS int64
}

func stageStateOf(file *os.File) (stageState, error) {
	sig, err := signature(file)
	if err != nil {
		return stageState{}, err
	}
	var s unix.Stat_t
	if unix.Fstat(int(file.Fd()), &s) != nil {
		return stageState{}, ErrIO
	}
	if uint64(s.Dev) != sig.dev || s.Ino != sig.ino || s.Mode != sig.mode || s.Uid != sig.uid || s.Gid != sig.gid {
		return stageState{}, ErrChanged
	}
	return stageState{sig: sig, size: s.Size, links: uint64(s.Nlink), mtSec: int64(s.Mtim.Sec), mtNS: int64(s.Mtim.Nsec), ctSec: int64(s.Ctim.Sec), ctNS: int64(s.Ctim.Nsec)}, nil
}

func validStageState(s stageState, root rootSignature, directory bool, mode uint32) bool {
	kind := uint32(unix.S_IFREG)
	if directory {
		kind = unix.S_IFDIR
	}
	if s.sig.dev != root.dev || s.sig.mount != root.mount || s.sig.uid != root.uid || s.sig.mode != kind|mode {
		return false
	}
	return directory || s.links == 1 && s.size >= 0
}

func stageObjectAt(parent *os.File, name string) (*os.File, stageState, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, stageState{}, ErrChanged
	}
	file := os.NewFile(uintptr(fd), "stage-metadata")
	state, err := stageStateOf(file)
	if err != nil {
		file.Close()
		return nil, stageState{}, err
	}
	return file, state, nil
}

func stageOpenDir(parent *os.File, name string, expected stageState, root rootSignature) (*os.File, error) {
	meta, current, err := stageObjectAt(parent, name)
	if err != nil {
		return nil, err
	}
	closeErr := meta.Close()
	if closeErr != nil {
		return nil, ErrIO
	}
	if current.sig != expected.sig || !validStageState(current, root, true, 0700) {
		return nil, ErrChanged
	}
	fd, err := unix.Openat(int(parent.Fd()), name, directoryFlags, 0)
	if err != nil {
		return nil, ErrChanged
	}
	file := os.NewFile(uintptr(fd), "stage-directory")
	state, err := stageStateOf(file)
	if err != nil || state.sig != expected.sig || !validStageState(state, root, true, 0700) {
		file.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrChanged
	}
	return file, nil
}

func stageMembers(parent *os.File, expected map[string]bool, ops stageIO) error {
	if len(expected) > handoff.MaxFiles+MaxDirectories+ReservedObjects {
		return ErrLimit
	}
	fd, err := unix.Openat(int(parent.Fd()), ".", directoryFlags, 0)
	if err != nil {
		return ErrIO
	}
	file := os.NewFile(uintptr(fd), "stage-membership")
	names, readErr := file.Readdirnames(len(expected) + 1)
	closeErr := ops.close(file)
	if closeErr != nil || readErr != nil && readErr != io.EOF {
		return ErrIO
	}
	if len(names) != len(expected) {
		return ErrChanged
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !expected[name] || seen[name] {
			return ErrChanged
		}
		seen[name] = true
	}
	return nil
}

func openStageProc() (*os.File, error) {
	root, err := metadataAnchor("proc", unix.PROC_SUPER_MAGIC)
	if err != nil {
		return nil, err
	}
	file, openErr := openBeneath(root, strconv.Itoa(os.Getpid())+"/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, false)
	closeErr := root.Close()
	if openErr != nil {
		return nil, ErrIO
	}
	if closeErr != nil {
		file.Close()
		return nil, ErrIO
	}
	return file, nil
}

// Metadata is pinned with O_PATH before a data-open. Only the held validated own
// FD is reopened through trusted procfs; mutable source names are never data-opened.
func verifyStageRegular(ctx context.Context, parent *os.File, name string, record stageState, expected handoff.File, root rootSignature, proc *os.File, ops stageIO, buffer []byte, content bool) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	meta, before, err := stageObjectAt(parent, name)
	if err != nil {
		return err
	}
	defer func() {
		if ops.close(meta) != nil && err == nil {
			err = ErrIO
		}
	}()
	mode := uint32(0600)
	if expected.Mode == handoff.Executable {
		mode = 0700
	}
	if !validStageState(before, root, false, mode) || before != record || before.size != expected.Size {
		return ErrChanged
	}
	if content {
		if proc == nil || len(buffer) == 0 {
			return ErrUnsafe
		}
		fd, openErr := unix.Openat(int(proc.Fd()), strconv.FormatUint(uint64(meta.Fd()), 10), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if openErr != nil {
			return ErrIO
		}
		file := os.NewFile(uintptr(fd), "stage-retained-read")
		readErr := func() error {
			opened, err := stageStateOf(file)
			if err != nil {
				return err
			}
			if opened != record {
				return ErrChanged
			}
			hash := sha256.New()
			left := expected.Size + 1
			var total int64
			for left > 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
				nmax := int64(len(buffer))
				if left < nmax {
					nmax = left
				}
				n, readErr := file.Read(buffer[:int(nmax)])
				if n > 0 {
					total += int64(n)
					left -= int64(n)
					_, _ = hash.Write(buffer[:n])
				}
				if readErr == io.EOF {
					break
				}
				if readErr != nil || n == 0 {
					return ErrIO
				}
			}
			if total != expected.Size || hex.EncodeToString(hash.Sum(nil)) != expected.SHA256 {
				return handoff.ErrContentMismatch
			}
			after, err := stageStateOf(file)
			if err != nil {
				return err
			}
			if after != record {
				return ErrChanged
			}
			return ctx.Err()
		}()
		closeErr := ops.close(file)
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return ErrIO
		}
	}
	after, err := stageStateOf(meta)
	if err != nil {
		return err
	}
	if after != record {
		return ErrChanged
	}
	named, current, err := stageObjectAt(parent, name)
	if err != nil {
		return err
	}
	closeErr := ops.close(named)
	if closeErr != nil {
		return ErrIO
	}
	if current != record {
		return ErrChanged
	}
	return ctx.Err()
}

func createStageDir(parent *os.File, name string, root rootSignature, ops stageIO) (*os.File, stageState, error) {
	if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil {
		return nil, stageState{}, ErrIO
	}
	fd, err := unix.Openat(int(parent.Fd()), name, directoryFlags, 0)
	if err != nil {
		return nil, stageState{}, ErrIO
	}
	file := os.NewFile(uintptr(fd), "stage-directory")
	state, err := stageStateOf(file)
	if err != nil || !validStageState(state, root, true, 0700) {
		ops.close(file)
		if err != nil {
			return nil, stageState{}, err
		}
		return nil, stageState{}, ErrUnsafe
	}
	return file, state, nil
}

type stageWriter struct {
	file *os.File
	ops  stageIO
}

func (w stageWriter) Write(p []byte) (int, error) { return w.ops.write(w.file, p) }

func createStageRecord(parent *os.File, name string, data []byte, root rootSignature, ops stageIO) (state stageState, err error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return stageState{}, ErrIO
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() {
		if ops.close(file) != nil && err == nil {
			state = stageState{}
			err = ErrIO
		}
	}()
	if len(data) > handoff.MaxManifestBytes {
		return stageState{}, ErrLimit
	}
	if n, err := ops.write(file, data); err != nil || n != len(data) {
		return stageState{}, ErrIO
	}
	if ops.chmod(file, 0600) != nil || ops.sync(file) != nil {
		return stageState{}, ErrIO
	}
	state, err = stageStateOf(file)
	if err != nil {
		return stageState{}, err
	}
	if !validStageState(state, root, false, 0600) || state.size != int64(len(data)) {
		return stageState{}, ErrUnsafe
	}
	return state, nil
}
