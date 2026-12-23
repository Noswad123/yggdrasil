//go:build linux || darwin

package payload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/strictjson"
)

type exportState struct {
	dev, ino, links uint64
	size            int64
	mode, uid, gid  uint32
	mtime, ctime    unix.Timespec
}

func (s exportState) private(dir bool, device uint64) bool {
	if s.dev != device || s.uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return s.mode == unix.S_IFDIR|0700
	}
	return s.mode == unix.S_IFREG|0600 && s.links == 1
}

type exportDir struct {
	file    *os.File
	parent  *os.File
	name    string
	initial exportState
}

type exportLeaf struct {
	parent *os.File
	name   string
	// Retain metadata, not a descriptor per file. Fresh pins are short-lived.
	initial exportState
	data    []byte // Only bounded operation controls, never blob payloads.
}

// Fault seams are private and per-handle, never backend/environment overrides.
// A close seam must actually close its file, including when reporting a fault.
type retainedState struct {
	// Four persistent directory descriptors. Each operation below adds at most
	// one metadata pin and one data descriptor, independent of inventory size.
	dirs       []exportDir
	controls   []*exportLeaf
	blobs      []*exportLeaf
	owned      map[*os.File]bool
	close      func(*os.File) error
	checkpoint func(string) error
	sourceErr  error
}

type exportIO struct {
	close      func(*os.File) error
	checkpoint func(string) error
}

func (r *Retained) own(file *os.File) *os.File {
	if file != nil {
		r.state.owned[file] = true
	}
	return file
}

func (r *Retained) closeOne(file *os.File) error {
	if file == nil || !r.state.owned[file] {
		return nil
	}
	delete(r.state.owned, file)
	return r.state.close(file)
}

func (r *Retained) closeOwned() error {
	if r.state == nil {
		return nil
	}
	var err error
	for file := range r.state.owned {
		err = errors.Join(err, r.closeOne(file))
	}
	return err
}

func (r *Retained) checkpoint(name string) error {
	if r.state.checkpoint != nil {
		return r.state.checkpoint(name)
	}
	return nil
}

func exportStat(file *os.File) (exportState, error) {
	var s unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &s); err != nil {
		return exportState{}, err
	}
	return exportNativeState(s), nil
}

func exportNamed(parent *os.File, name string) (exportState, error) {
	var s unix.Stat_t
	fd := unix.AT_FDCWD
	if parent != nil {
		fd = int(parent.Fd())
	}
	if err := unix.Fstatat(fd, name, &s, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return exportState{}, err
	}
	return exportNativeState(s), nil
}

func (r *Retained) addDir(parent *os.File, name string) (*os.File, error) {
	before, err := exportNamed(parent, name)
	if err != nil || !before.private(true, r.state.dirs[0].initial.dev) {
		return nil, ErrExport
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := r.own(os.NewFile(uintptr(fd), "retained-directory"))
	after, err := exportStat(file)
	if err != nil || after != before {
		return nil, ErrExport
	}
	r.state.dirs = append(r.state.dirs, exportDir{file, parent, name, before})
	return file, nil
}

func (r *Retained) inspectLeaf(parent *os.File, name string, size, bound int64) (*exportLeaf, error) {
	pin, state, err := exportPin(parent, name)
	r.own(pin)
	leaf := &exportLeaf{parent: parent, name: name, initial: state}
	if err == nil {
		if !state.private(false, r.state.dirs[0].initial.dev) || state.size < 0 || state.size > bound || size >= 0 && state.size != size {
			err = ErrExport
		} else {
			err = r.checkBinding(leaf, pin)
		}
	}
	err = errors.Join(err, r.closeOne(pin))
	if err != nil {
		return nil, err
	}
	return leaf, nil
}

func (r *Retained) checkBinding(leaf *exportLeaf, pin *os.File) error {
	if pin != nil {
		held, err := exportStat(pin)
		if err != nil || held != leaf.initial {
			return ErrExport
		}
	}
	named, err := exportNamed(leaf.parent, leaf.name)
	if err != nil || named != leaf.initial {
		return ErrExport
	}
	return nil
}

func (r *Retained) pinLeaf(leaf *exportLeaf) (*os.File, error) {
	pin, state, err := exportPin(leaf.parent, leaf.name)
	r.own(pin)
	if err == nil {
		// Compare every recorded field, including nanosecond mtime and ctime.
		if state != leaf.initial {
			err = ErrExport
		} else {
			err = r.checkBinding(leaf, pin)
		}
	}
	if err != nil {
		return nil, errors.Join(err, r.closeOne(pin))
	}
	return pin, nil
}

func (r *Retained) checkLeaf(leaf *exportLeaf) error {
	pin, err := r.pinLeaf(leaf)
	return errors.Join(err, r.closeOne(pin))
}

func (r *Retained) openData(leaf *exportLeaf) (*exportReader, error) {
	pin, err := r.pinLeaf(leaf)
	if err != nil {
		return nil, err
	}
	file, err := exportData(leaf, pin)
	r.own(file)
	if err != nil {
		return nil, errors.Join(err, r.closeOne(file), r.closeOne(pin))
	}
	held, err := exportStat(file)
	if err != nil || held != leaf.initial {
		return nil, errors.Join(ErrExport, r.closeOne(file), r.closeOne(pin))
	}
	return &exportReader{File: file, r: r, leaf: leaf, pin: pin}, nil
}

type exportReader struct {
	*os.File
	r    *Retained
	leaf *exportLeaf
	pin  *os.File
}

func (b *exportReader) Close() error {
	held, err := exportStat(b.File)
	if err == nil && held != b.leaf.initial {
		err = ErrExport
	}
	err = errors.Join(err, b.r.checkBinding(b.leaf, b.pin), b.r.closeOne(b.File))
	// Hold the one current pin through data close, then recheck its state and
	// named binding before releasing it. No per-file descriptor survives Close.
	err = errors.Join(err, b.r.checkBinding(b.leaf, b.pin), b.r.closeOne(b.pin))
	b.r.state.sourceErr = errors.Join(b.r.state.sourceErr, err)
	return err
}

type exportContextReader struct {
	ctx context.Context
	in  io.Reader
}

func (c exportContextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.in.Read(p)
}

func (r *Retained) readControl(ctx context.Context, leaf *exportLeaf) ([]byte, error) {
	file, err := r.openData(leaf)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(exportContextReader{ctx, file}, leaf.initial.size+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if int64(len(data)) != leaf.initial.size {
		return nil, ErrExport
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}

func (r *Retained) control(ctx context.Context, parent *os.File, name string, bound int64) (*exportLeaf, error) {
	leaf, err := r.inspectLeaf(parent, name, -1, bound)
	if err != nil {
		return nil, err
	}
	data, err := r.readControl(ctx, leaf)
	if err != nil {
		return nil, err
	}
	leaf.data = data
	r.state.controls = append(r.state.controls, leaf)
	return leaf, nil
}

func inspectRetained(ctx context.Context, root string, ack Receipt, expected transfer.Expected) (*Retained, error) {
	return inspectRetainedIO(ctx, root, ack, expected, exportIO{close: (*os.File).Close})
}

func inspectRetainedIO(ctx context.Context, root string, ack Receipt, expected transfer.Expected, ops exportIO) (result *Retained, err error) {
	if ack.Contract != "ygg.handoff.payload.v1" || ack.OperationID != expected.OperationID || ack.ManifestDigest != expected.ManifestDigest || ack.Files < 0 || ack.Files > handoff.MaxFiles || ack.Bytes < 0 || ack.Bytes > handoff.MaxTotalBytes || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" || len(root) > handoff.MaxPathBytes || ack.Directory != filepath.Join(root, expected.OperationID, "payload") {
		return nil, ErrExport
	}
	if ops.close == nil {
		return nil, ErrExport
	}
	r := &Retained{expected: expected, state: &retainedState{owned: make(map[*os.File]bool), close: ops.close, checkpoint: ops.checkpoint}}
	defer func() {
		if err != nil {
			err = errors.Join(err, r.closeOwned())
		}
	}()
	file, err := OpenRoot(root)
	if err != nil {
		return nil, err
	}
	r.own(file)
	state, err := exportStat(file)
	if err != nil || !state.private(true, state.dev) {
		return nil, ErrExport
	}
	r.ref = RootRef{Path: root}
	r.state.dirs = append(r.state.dirs, exportDir{file, nil, root, state})
	op, err := r.addDir(file, expected.OperationID)
	if err != nil {
		return nil, err
	}
	payload, err := r.addDir(op, "payload")
	if err != nil {
		return nil, err
	}
	files, err := r.addDir(payload, "files")
	if err != nil {
		return nil, err
	}
	// Bind the reviewed reference to every held directory, not just the shared
	// root. A reinspection of a replacement operation cannot reuse old consent.
	identity := ""
	for _, dir := range r.state.dirs {
		s := dir.initial
		identity += fmt.Sprintf("%x:%x:%x:%x:%x/", s.dev, s.ino, s.uid, s.gid, s.mode)
	}
	sum := sha256.Sum256([]byte(identity))
	r.ref.Identity = hex.EncodeToString(sum[:])
	stored, err := r.control(ctx, op, "payload-result.json", 64<<10)
	if err != nil {
		return nil, err
	}
	var record struct {
		Receipt   json.RawMessage `json:"receipt"`
		Succeeded *bool           `json:"succeeded"`
	}
	if strictjson.Decode(stored.data, &record) != nil || record.Succeeded == nil || !*record.Succeeded {
		return nil, ErrExport
	}
	var receipt Receipt
	var fields map[string]json.RawMessage
	if strictjson.Decode(record.Receipt, &receipt) != nil || json.Unmarshal(record.Receipt, &fields) != nil || len(fields) != 6 || receipt != ack {
		return nil, ErrExport
	}
	ready, err := r.control(ctx, payload, "ready.json", 64<<10)
	if err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(ack)
	if err != nil || !bytes.Equal(ready.data, canonical) {
		return nil, ErrExport
	}
	manifest, err := r.control(ctx, payload, "manifest.json", handoff.MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	m, err := handoff.DecodeExport(manifest.data)
	if err != nil {
		return nil, err
	}
	digest, err := m.Digest()
	if err != nil {
		return nil, err
	}
	if (transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest}) != expected || len(m.Files) != ack.Files {
		return nil, ErrExport
	}
	var total int64
	for i, entry := range m.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		leaf, err := r.inspectLeaf(files, fmt.Sprintf("%06d.bin", i), entry.Size, handoff.MaxFileBytes)
		if err != nil {
			return nil, err
		}
		r.state.blobs = append(r.state.blobs, leaf)
		total += entry.Size
	}
	if total != ack.Bytes {
		return nil, ErrExport
	}
	r.manifest = m
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// Read directory entries using a separate open description, not a shared dup
// offset. Every temporary descriptor is owned and its close error is observed.
func (r *Retained) members(dir *os.File, want []string) error {
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	file := r.own(os.NewFile(uintptr(fd), "retained-members"))
	before, statErr := exportStat(file)
	held, heldErr := exportStat(dir)
	if statErr != nil || heldErr != nil || before != held {
		return errors.Join(ErrExport, r.closeOne(file))
	}
	names, readErr := file.Readdirnames(len(want) + 1)
	closeErr := r.closeOne(file)
	if readErr != nil && readErr != io.EOF {
		return errors.Join(readErr, closeErr)
	}
	if closeErr != nil {
		return closeErr
	}
	sort.Strings(names)
	sort.Strings(want)
	if len(names) != len(want) {
		return ErrExport
	}
	for i := range want {
		if names[i] != want[i] {
			return ErrExport
		}
	}
	return nil
}

func (r *Retained) checkDirs(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	physical, err := filepath.EvalSymlinks(r.ref.Path)
	if err != nil || physical != r.ref.Path {
		return ErrExport
	}
	for _, dir := range r.state.dirs {
		held, err := exportStat(dir.file)
		if err != nil || !held.private(true, dir.initial.dev) || held.ino != dir.initial.ino || held.gid != dir.initial.gid {
			return ErrExport
		}
		named, err := exportNamed(dir.parent, dir.name)
		if err != nil || !named.private(true, dir.initial.dev) || named.ino != dir.initial.ino || named.gid != dir.initial.gid {
			return ErrExport
		}
	}
	return ctx.Err()
}

func (r *Retained) check(ctx context.Context) error {
	if err := r.checkDirs(ctx); err != nil {
		return err
	}
	if err := r.members(r.state.dirs[2].file, []string{"files", "manifest.json", "ready.json"}); err != nil {
		return err
	}
	names := make([]string, len(r.state.blobs))
	for i, leaf := range r.state.blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.checkLeaf(leaf); err != nil {
			return err
		}
		names[i] = leaf.name
	}
	if err := r.members(r.state.dirs[3].file, names); err != nil {
		return err
	}
	for _, leaf := range r.state.controls {
		data, err := r.readControl(ctx, leaf)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, leaf.data) {
			return ErrExport
		}
	}
	return r.checkDirs(ctx)
}

func (r *Retained) exportRetained(ctx context.Context, out io.Writer) error {
	if err := r.checkpoint("approved"); err != nil {
		return err
	}
	if err := r.check(ctx); err != nil {
		return err
	}
	next := 0
	streamErr := transfer.EncodeChecked(ctx, out, r.Manifest(), func(entry handoff.File) (io.ReadCloser, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := r.checkDirs(ctx); err != nil {
			return nil, err
		}
		if next >= len(r.state.blobs) || entry != r.manifest.Files[next] {
			return nil, ErrExport
		}
		leaf := r.state.blobs[next]
		next++
		file, err := r.openData(leaf)
		if err != nil {
			r.state.sourceErr = errors.Join(r.state.sourceErr, err)
			return nil, err
		}
		return file, nil
	}, func() error {
		if err := r.checkpoint("final"); err != nil {
			return err
		}
		checkErr := r.check(ctx)
		// Cleanup belongs BEFORE End. The outer failure cleanup becomes a no-op
		// after this callback; no successful close is deferred past the trailer.
		closeErr := r.closeOwned()
		return errors.Join(checkErr, closeErr, ctx.Err())
	})
	// The transfer codec deliberately normalizes source I/O failures. Preserve
	// local close/check causes as well, without changing the framing contract.
	return errors.Join(streamErr, r.state.sourceErr)
}
