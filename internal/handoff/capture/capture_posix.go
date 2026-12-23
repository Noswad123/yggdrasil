//go:build linux || darwin

package capture

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"
	"syscall"

	"yggdrasil/internal/handoff"
)

type timestamp struct {
	sec, nsec int64
}

type nativeState struct {
	dev, ino, links uint64
	size            int64
	mode, uid, gid  uint32
	mtime, ctime    timestamp
}

type directoryState struct {
	dev, ino       uint64
	mode, uid, gid uint32
}

type fileState struct {
	dev, ino, links uint64
	size            int64
	mode, uid, gid  uint32
	mtime, ctime    timestamp
}

type sourceRoot struct {
	file   *os.File
	path   string
	chain  [32]byte
	state  directoryState
	strict bool // Held roots check cleanup failures even on failing reads.
}

type observed struct {
	file  handoff.File
	state fileState
	dirs  [32]byte
}

// Private deterministic test seams. Public Capture always supplies fixed hard
// limits and no checkpoint; requests cannot supply callbacks or raise limits.
type captureSettings struct {
	fileBytes, totalBytes int64
	checkpoint            func(stage string, pass int, path string)
}

func inspectPlatform(path string) (result RootRef, err error) {
	if !platformQualified {
		return RootRef{}, ErrUnsupported
	}
	return inspectRoot(path)
}

func inspectRoot(path string) (result RootRef, err error) {
	root, err := openRoot(context.Background(), path)
	if err != nil {
		return RootRef{}, err
	}
	defer func() {
		if closeErr := root.file.Close(); closeErr != nil && err == nil {
			result, err = RootRef{}, ErrIO
		}
	}()
	return RootRef{Path: path, Identity: root.identity()}, nil
}

func capturePlatform(ctx context.Context, selected Selection, approval Approval) (Result, error) {
	if !platformQualified {
		return Result{}, ErrUnsupported
	}
	return captureNative(ctx, selected, approval, captureSettings{
		fileBytes: handoff.MaxFileBytes, totalBytes: handoff.MaxTotalBytes,
	})
}

func captureNative(ctx context.Context, selected Selection, approval Approval, settings captureSettings) (result Result, err error) {
	root, err := openRoot(ctx, selected.Root.Path)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if closeErr := root.file.Close(); closeErr != nil && err == nil {
			result, err = Result{}, ErrIO
		}
	}()
	if root.identity() != selected.Root.Identity {
		return Result{}, ErrChanged
	}
	if settings.checkpoint != nil {
		settings.checkpoint("root-open", 0, "")
	}
	first := make([]observed, len(selected.Paths))
	buffer := make([]byte, 64<<10)
	var actual int64
	for pass := 1; pass <= 2; pass++ {
		var declared int64
		for i, path := range selected.Paths {
			record, readErr := root.read(ctx, path, pass, buffer, &actual, &declared, settings)
			if readErr != nil {
				return Result{}, readErr
			}
			if pass == 1 {
				first[i] = record
			} else if first[i] != record {
				return Result{}, ErrChanged
			}
		}
		if settings.checkpoint != nil {
			settings.checkpoint("after-pass", pass, "")
		}
		// Recheck earlier files after later reads, not only the last leaf. This
		// still samples stability; it is not an atomic multi-file snapshot.
		for i, path := range selected.Paths {
			if err := root.verifyLocation(ctx, path, first[i]); err != nil {
				return Result{}, err
			}
		}
		if err := root.verify(ctx); err != nil {
			return Result{}, err
		}
	}
	files := make([]handoff.File, len(first))
	for i := range first {
		files[i] = first[i].file
	}
	if err := handoff.ValidateInventory(files); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return Result{Root: selected.Root, PolicyDigest: approval.PolicyDigest, Files: files}, nil
}

func directory(state nativeState) directoryState {
	return directoryState{dev: state.dev, ino: state.ino, mode: state.mode, uid: state.uid, gid: state.gid}
}

func (state directoryState) owned() bool {
	return state.mode&syscall.S_IFMT == syscall.S_IFDIR && state.uid == uint32(os.Geteuid()) && state.mode&0022 == 0 && state.mode&(syscall.S_ISUID|syscall.S_ISGID|syscall.S_ISVTX) == 0
}

func writeDirectory(h hash.Hash, state directoryState) {
	var data [28]byte
	binary.BigEndian.PutUint64(data[:8], state.dev)
	binary.BigEndian.PutUint64(data[8:16], state.ino)
	binary.BigEndian.PutUint32(data[16:20], state.mode)
	binary.BigEndian.PutUint32(data[20:24], state.uid)
	binary.BigEndian.PutUint32(data[24:28], state.gid)
	_, _ = h.Write(data[:])
}

func fingerprint(h hash.Hash) (result [32]byte) {
	copy(result[:], h.Sum(nil))
	return result
}

func openRoot(ctx context.Context, path string) (_ *sourceRoot, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	current, openErr := openRootDirectory()
	if openErr != nil {
		return nil, openErr
	}
	keep := false
	defer func() {
		if !keep {
			_ = current.Close()
		}
	}()
	h := sha256.New()
	state, err := stat(current)
	if err != nil {
		return nil, err
	}
	writeDirectory(h, directory(state))
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next, err := openDirectory(int(current.Fd()), part)
		if err != nil {
			return nil, err
		}
		closeErr := current.Close()
		current = next
		if closeErr != nil {
			return nil, ErrIO
		}
		state, err = stat(current)
		if err != nil {
			return nil, err
		}
		writeDirectory(h, directory(state))
	}
	rootState := directory(state)
	if !rootState.owned() {
		return nil, ErrUnsafe
	}
	keep = true
	return &sourceRoot{file: current, path: path, chain: fingerprint(h), state: rootState}, nil
}

func (root *sourceRoot) identity() string {
	return fmt.Sprintf("%x:%x", root.state.dev, root.state.ino)
}

func (root *sourceRoot) verify(ctx context.Context) (err error) {
	if root.strict {
		return root.observeVerify(ctx)
	}
	fresh, err := openRoot(ctx, root.path)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrChanged
	}
	defer func() {
		if closeErr := fresh.file.Close(); closeErr != nil && err == nil {
			err = ErrIO
		}
	}()
	if fresh.chain != root.chain || fresh.state != root.state {
		return ErrChanged
	}
	return nil
}

func leafState(state nativeState, rootDevice uint64) (fileState, error) {
	if state.mode&syscall.S_IFMT != syscall.S_IFREG || state.dev != rootDevice || state.links != 1 || state.uid != uint32(os.Geteuid()) || state.mode&0022 != 0 || state.mode&(syscall.S_ISUID|syscall.S_ISGID|syscall.S_ISVTX) != 0 {
		return fileState{}, ErrUnsafe
	}
	return fileState{dev: state.dev, ino: state.ino, links: state.links, size: state.size,
		mode: state.mode, uid: state.uid, gid: state.gid, mtime: state.mtime, ctime: state.ctime}, nil
}

// leafHandle keeps the inspected leaf's parent anchored until data-open and
// revalidation complete. The root descriptor is borrowed, never owned here.
type leafHandle struct {
	metadata  *os.File
	parent    *os.File
	ownParent bool
	name      string
}

func (ref *leafHandle) Close() error {
	var err error
	if ref.metadata != nil {
		err = ref.metadata.Close()
	}
	if ref.ownParent {
		if closeErr := ref.parent.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}
	return err
}

// openLeaf walks single components and inspects the currently resolved leaf
// before data-open. Backend comments distinguish Linux's O_PATH pin from Darwin's
// cooperative precheck/open boundary; these are not identical race guarantees.
func (root *sourceRoot) openLeaf(ctx context.Context, path string) (leaf *leafHandle, record observed, err error) {
	parent := root.file
	var owned *os.File
	defer func() {
		if owned != nil {
			if closeErr := owned.Close(); closeErr != nil && root.strict {
				leaf, record, err = nil, observed{}, ErrIO
			}
		}
	}()
	h := sha256.New()
	parts := strings.Split(path, "/")
	for _, part := range parts[:len(parts)-1] {
		if err := ctx.Err(); err != nil {
			return nil, observed{}, err
		}
		next, err := openDirectory(int(parent.Fd()), part)
		if err != nil {
			return nil, observed{}, err
		}
		if owned != nil {
			closeErr := owned.Close()
			owned = next
			if closeErr != nil {
				return nil, observed{}, ErrIO
			}
		} else {
			owned = next
		}
		state, err := stat(next)
		if err != nil {
			return nil, observed{}, err
		}
		dir := directory(state)
		if !dir.owned() || dir.dev != root.state.dev {
			return nil, observed{}, ErrUnsafe
		}
		writeDirectory(h, dir)
		parent = next
	}
	if err := ctx.Err(); err != nil {
		return nil, observed{}, err
	}
	name := parts[len(parts)-1]
	metadata, state, err := inspectLeaf(parent, name)
	if err != nil {
		return nil, observed{}, err
	}
	leaf = &leafHandle{metadata: metadata, parent: parent, ownParent: owned != nil, name: name}
	owned = nil // Ownership transfers to leaf, including on validation failure.
	record.state, err = leafState(state, root.state.dev)
	if err != nil {
		if closeErr := leaf.Close(); closeErr != nil && root.strict {
			return nil, observed{}, ErrIO
		}
		return nil, observed{}, err
	}
	record.dirs = fingerprint(h)
	return leaf, record, nil
}

func (root *sourceRoot) verifyLocation(ctx context.Context, path string, expected observed) (err error) {
	if err := root.verify(ctx); err != nil {
		return err
	}
	leaf, current, err := root.openLeaf(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if root.strict && err == ErrIO {
			return ErrIO
		}
		return ErrChanged
	}
	defer func() {
		if closeErr := leaf.Close(); closeErr != nil && (err == nil || root.strict) {
			err = ErrIO
		}
	}()
	if current.state != expected.state || current.dirs != expected.dirs {
		return ErrChanged
	}
	return nil
}

func (root *sourceRoot) read(ctx context.Context, path string, pass int, buffer []byte, actual, declared *int64, settings captureSettings) (record observed, err error) {
	return root.readTo(ctx, path, pass, buffer, actual, declared, settings, nil)
}

// The metadata-only path always passes nil. An explicit trusted local byte-copy
// caller can supply its owned staging writer; no profile/remote callback exists.
func (root *sourceRoot) readTo(ctx context.Context, path string, pass int, buffer []byte, actual, declared *int64, settings captureSettings, sink io.Writer) (record observed, err error) {
	if err := root.verify(ctx); err != nil {
		return observed{}, err
	}
	metadata, record, err := root.openLeaf(ctx, path)
	if err != nil {
		return observed{}, err
	}
	defer func() {
		if closeErr := metadata.Close(); closeErr != nil && (err == nil || root.strict) {
			record, err = observed{}, ErrIO
		}
	}()
	if record.state.size < 0 || record.state.size > settings.fileBytes {
		return observed{}, handoff.ErrLimitExceeded
	}
	*declared += record.state.size
	if *declared > settings.totalBytes {
		return observed{}, handoff.ErrLimitExceeded
	}
	if settings.checkpoint != nil {
		settings.checkpoint("before-read", pass, path)
	}
	if err := root.verifyLocation(ctx, path, record); err != nil {
		return observed{}, err
	}
	if settings.checkpoint != nil {
		settings.checkpoint("before-data-open", pass, path)
	}
	if root.strict {
		if err := root.verifyLocation(ctx, path, record); err != nil {
			return observed{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return observed{}, err
	}
	// The backend opens from the held reference. Validate the opened descriptor's
	// exact identity and state before reading any bytes on every backend.
	data, openErr := openLeafData(metadata)
	if openErr != nil {
		return observed{}, openErr
	}
	defer func() {
		if closeErr := data.Close(); closeErr != nil && (err == nil || root.strict) {
			record, err = observed{}, ErrIO
		}
	}()
	before, err := stat(data)
	if err != nil {
		return observed{}, err
	}
	checked, err := leafState(before, root.state.dev)
	if err != nil || checked != record.state {
		return observed{}, ErrChanged
	}
	if settings.checkpoint != nil {
		settings.checkpoint("data-validated", pass, path)
	}
	if root.strict {
		if err := root.verifyLocation(ctx, path, record); err != nil {
			return observed{}, err
		}
	}
	h := sha256.New()
	reader := io.LimitReader(data, record.state.size+1)
	var read int64
	for {
		if err := ctx.Err(); err != nil {
			return observed{}, err
		}
		n, readErr := reader.Read(buffer)
		read += int64(n)
		*actual += int64(n)
		if read > settings.fileBytes || *actual > 2*settings.totalBytes {
			return observed{}, handoff.ErrLimitExceeded
		}
		_, _ = h.Write(buffer[:n])
		if sink != nil && n > 0 {
			written, writeErr := sink.Write(buffer[:n])
			if writeErr != nil || written != n {
				return observed{}, ErrIO
			}
		}
		if n > 0 && settings.checkpoint != nil {
			settings.checkpoint("read-chunk", pass, path)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return observed{}, ErrIO
		}
	}
	if settings.checkpoint != nil {
		settings.checkpoint("after-read", pass, path)
	}
	after, err := stat(data)
	if err != nil {
		return observed{}, err
	}
	checked, err = leafState(after, root.state.dev)
	if err != nil || checked != record.state || read != record.state.size {
		return observed{}, ErrChanged
	}
	if err := root.verifyLocation(ctx, path, record); err != nil {
		return observed{}, err
	}
	mode := handoff.Regular
	if record.state.mode&0111 != 0 {
		mode = handoff.Executable
	}
	record.file = handoff.File{Path: path, Size: read, SHA256: hex.EncodeToString(h.Sum(nil)), Mode: mode}
	return record, nil
}
