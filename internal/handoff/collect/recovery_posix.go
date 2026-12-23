//go:build linux || darwin

package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

// All seams are per-call and private. A close seam must close the exact handle
// even when reporting failure. There are no configurable permissions/backends.
type recoveryIO struct {
	sync       func(*os.File) error
	close      func(*os.File) error
	write      func(*os.File, []byte) (int, error)
	read       func(*os.File, []byte) (int, error)
	link       func(int, string, int, string, int) error
	unlink     func(int, string, int) error
	checkpoint func(string) error
	privacy    func(*os.File) error
}

func recoveryDefaultIO() recoveryIO {
	return recoveryIO{sync: (*os.File).Sync, close: (*os.File).Close,
		write: (*os.File).Write, read: (*os.File).Read, link: unix.Linkat, unlink: unix.Unlinkat,
		privacy: recoveryPrivacy}
}

// Call only after matching the held descriptor to safe owner/mode and identity.
// Bracket the query so metadata changes during the proof also fail closed.
func (s *recoveryStore) private(f *os.File, state recoveryState) error {
	if !(state.safeDir(true) || state.privateFile(state.size)) {
		return ErrRecovery
	}
	if err := s.ops.privacy(f); err != nil {
		return errors.Join(ErrRecovery, ErrRecoveryPrivacy, err)
	}
	after, err := recoveryStat(f)
	if err != nil || after != state {
		return ErrRecovery
	}
	return nil
}

type recoveryState struct {
	dev, ino, links uint64
	size            int64
	mode, uid, gid  uint32
	mtime, ctime    unix.Timespec
}

func recoveryNative(s unix.Stat_t) recoveryState {
	return recoveryState{uint64(s.Dev), uint64(s.Ino), uint64(s.Nlink), s.Size,
		uint32(s.Mode), s.Uid, s.Gid, s.Mtim, s.Ctim}
}

func recoveryStat(f *os.File) (recoveryState, error) {
	var s unix.Stat_t
	err := unix.Fstat(int(f.Fd()), &s)
	return recoveryNative(s), err
}

func recoveryNamed(parent *os.File, name string) (recoveryState, error) {
	var s unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &s, unix.AT_SYMLINK_NOFOLLOW)
	return recoveryNative(s), err
}

func (s recoveryState) privateFile(size int64) bool {
	return s.mode == unix.S_IFREG|0600 && s.uid == uint32(os.Geteuid()) && s.links == 1 && s.size == size
}

func (s recoveryState) safeDir(private bool) bool {
	if private {
		return s.mode == unix.S_IFDIR|0700 && s.uid == uint32(os.Geteuid())
	}
	return s.mode&unix.S_IFMT == unix.S_IFDIR && s.mode&07022 == 0 && (s.uid == 0 || s.uid == uint32(os.Geteuid()))
}

// Directory size/timestamps/link count change during our own insertions. Check
// name identity and immutable authority throughout, then seal full state when
// writes finish. Ordinary atime is deliberately excluded everywhere.
func (s recoveryState) sameDir(t recoveryState) bool {
	return s.dev == t.dev && s.ino == t.ino && s.mode == t.mode && s.uid == t.uid && s.gid == t.gid
}

type recoveryDir struct {
	f, parent *os.File
	name      string
	state     recoveryState
	private   bool
}

type recoveryLeaf struct {
	parent *os.File
	name   string
	state  recoveryState
	hash   string
}

type recoveryStore struct {
	ops    recoveryIO
	owned  map[*os.File]bool
	dirs   []recoveryDir
	leaves []recoveryLeaf
	ctx    context.Context
	buffer []byte
}

func (s *recoveryStore) own(fd int, name string) *os.File {
	f := os.NewFile(uintptr(fd), name)
	s.owned[f] = true
	return f
}

func (s *recoveryStore) close(f *os.File) error {
	if f == nil || !s.owned[f] {
		return nil
	}
	var bindingErr error
	if len(s.dirs) != 0 {
		bindingErr = s.checkDirs(false)
	}
	delete(s.owned, f)
	return errors.Join(bindingErr, s.ops.close(f))
}

func (s *recoveryStore) closeAll() error {
	var err error
	for f := range s.owned {
		err = errors.Join(err, s.close(f))
	}
	return err
}

func (s *recoveryStore) checkpoint(name string) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.ops.checkpoint != nil {
		return s.ops.checkpoint(name)
	}
	return nil
}

func (s *recoveryStore) addDir(parent *os.File, name string, private bool) (*os.File, error) {
	before, err := recoveryNamed(parent, name)
	if err != nil || !before.safeDir(private) {
		return nil, ErrRecovery
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := s.own(fd, "recovery-directory")
	after, err := recoveryStat(f)
	if err != nil || before != after {
		return nil, ErrRecovery
	}
	if private {
		if err := s.private(f, after); err != nil {
			return nil, err
		}
	}
	s.dirs = append(s.dirs, recoveryDir{f, parent, name, after, private})
	return f, nil
}

func (s *recoveryStore) checkDirs(sealed bool) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	for _, d := range s.dirs {
		held, err := recoveryStat(d.f)
		if err != nil || !held.safeDir(d.private) || !held.sameDir(d.state) || sealed && held != d.state {
			return ErrRecovery
		}
		var named recoveryState
		if d.parent == nil {
			var st unix.Stat_t
			err = unix.Lstat("/", &st)
			named = recoveryNative(st)
		} else {
			named, err = recoveryNamed(d.parent, d.name)
		}
		if err != nil || named != held {
			return ErrRecovery
		}
		if d.private {
			if err := s.private(d.f, held); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *recoveryStore) sealDirs() error {
	if err := s.checkDirs(false); err != nil {
		return err
	}
	for i := range s.dirs {
		state, err := recoveryStat(s.dirs[i].f)
		if err != nil {
			return err
		}
		s.dirs[i].state = state
	}
	return s.checkDirs(true)
}

func (s *recoveryStore) openRoot(root string) (*os.File, error) {
	if len(root) > handoff.MaxPathBytes || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return nil, ErrRecovery
	}
	parts := strings.Split(strings.TrimPrefix(root, "/"), "/")
	if len(parts) > handoff.MaxPathDepth {
		return nil, ErrRecovery
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := s.own(fd, "recovery-ancestor")
	state, err := recoveryStat(f)
	if err != nil || !state.safeDir(false) {
		return nil, ErrRecovery
	}
	s.dirs = append(s.dirs, recoveryDir{f: f, state: state})
	for i, part := range parts {
		f, err = s.addDir(f, part, i == len(parts)-1)
		if err != nil {
			return nil, err
		}
	}
	return f, s.checkDirs(false)
}

func (s *recoveryStore) mkdir(parent *os.File, name string) (*os.File, error) {
	if err := s.checkDirs(false); err != nil {
		return nil, err
	}
	if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil {
		return nil, err
	}
	f, err := s.addDir(parent, name, true)
	if err != nil {
		return nil, err
	}
	parentState, err := recoveryStat(parent)
	if err != nil || s.dirs[len(s.dirs)-1].state.dev != parentState.dev {
		return nil, ErrRecovery
	}
	return f, nil
}

func (s *recoveryStore) newFile(parent *os.File, name string) (*os.File, error) {
	if err := s.checkDirs(false); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := s.own(fd, "recovery-write")
	state, err := recoveryStat(f)
	named, nameErr := recoveryNamed(parent, name)
	parentState, parentErr := recoveryStat(parent)
	if err != nil || nameErr != nil || parentErr != nil || state.dev != parentState.dev || !state.privateFile(0) || state != named {
		return nil, ErrRecovery
	}
	return f, s.private(f, state)
}

type recoveryWriter struct {
	s *recoveryStore
	f *os.File
}

func (w recoveryWriter) Write(p []byte) (int, error) { return w.s.ops.write(w.f, p) }

// finishFile closes the writer before opening a separate read description. The
// saved inode and full metadata are checked through the read and its close.
func (s *recoveryStore) finishFile(f, parent *os.File, name string, size int64, hash string) error {
	state, statErr := recoveryStat(f)
	syncErr := s.ops.sync(f)
	closeErr := s.close(f)
	if statErr != nil || syncErr != nil || closeErr != nil || !state.privateFile(size) {
		return errors.Join(ErrRecovery, statErr, syncErr, closeErr)
	}
	leaf := recoveryLeaf{parent, name, state, hash}
	if err := s.verifyLeaf(leaf); err != nil {
		return err
	}
	s.leaves = append(s.leaves, leaf)
	return nil
}

func (s *recoveryStore) verifyLeaf(leaf recoveryLeaf) (err error) {
	before, err := recoveryNamed(leaf.parent, leaf.name)
	if err != nil || before != leaf.state || !before.privateFile(leaf.state.size) {
		return ErrRecovery
	}
	fd, err := unix.Openat(int(leaf.parent.Fd()), leaf.name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := s.own(fd, "recovery-read-proof")
	defer func() {
		held, e := recoveryStat(f)
		named, ne := recoveryNamed(leaf.parent, leaf.name)
		if e != nil || ne != nil || held != leaf.state || named != leaf.state {
			err = errors.Join(err, ErrRecovery)
		} else {
			err = errors.Join(err, s.private(f, held))
		}
		err = errors.Join(err, s.close(f))
		// Named proof also survives the read descriptor's close.
		named, ne = recoveryNamed(leaf.parent, leaf.name)
		if ne != nil || named != leaf.state {
			err = errors.Join(err, ErrRecovery)
		}
	}()
	held, err := recoveryStat(f)
	if err != nil || held != leaf.state {
		return ErrRecovery
	}
	if err := s.private(f, held); err != nil {
		return err
	}
	h := sha256.New()
	if s.buffer == nil {
		s.buffer = make([]byte, transfer.BufferBytes)
	}
	buffer := s.buffer
	left := leaf.state.size
	for left > 0 {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		part := buffer
		if int64(len(part)) > left {
			part = part[:int(left)]
		}
		n, e := s.ops.read(f, part)
		if n < 0 || n > len(part) {
			return ErrRecovery
		}
		if n > 0 {
			_, _ = h.Write(part[:n])
			left -= int64(n)
		}
		if e != nil && !(e == io.EOF && left == 0) || n == 0 {
			return errors.Join(ErrRecovery, e)
		}
	}
	var one [1]byte
	n, e := s.ops.read(f, one[:])
	if n != 0 || e != io.EOF || hex.EncodeToString(h.Sum(nil)) != leaf.hash {
		return ErrRecovery
	}
	return s.ctx.Err()
}

func (s *recoveryStore) record(parent *os.File, name string, data []byte) error {
	if len(data) > handoff.MaxManifestBytes {
		return ErrRecovery
	}
	f, err := s.newFile(parent, name)
	if err != nil {
		return err
	}
	n, writeErr := s.ops.write(f, data)
	if writeErr != nil || n != len(data) {
		return errors.Join(ErrRecovery, writeErr, s.close(f))
	}
	h := sha256.Sum256(data)
	return s.finishFile(f, parent, name, int64(len(data)), hex.EncodeToString(h[:]))
}

func (s *recoveryStore) members(dir *os.File, want []string) error {
	fd, err := unix.Openat(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := s.own(fd, "recovery-members")
	names, readErr := f.Readdirnames(len(want) + 1)
	closeErr := s.close(f)
	if readErr != nil && readErr != io.EOF || closeErr != nil {
		return errors.Join(ErrRecovery, readErr, closeErr)
	}
	sort.Strings(names)
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) && !(len(names) == 0 && len(want) == 0) {
		return ErrRecovery
	}
	return nil
}

// Retain owns stream on every path. The caller supplies fresh approval, positive
// physical storage/free-space proof and root/source disjointness. This internal
// I/O component makes no native-effect qualification or destination-stage claim.
func Retain(ctx context.Context, root string, spec RecoverySpec, stream io.ReadCloser) (RecoveryReceipt, error) {
	return retainRecoveryIO(ctx, root, spec, stream, recoveryDefaultIO())
}

func retainRecoveryIO(ctx context.Context, root string, spec RecoverySpec, stream io.ReadCloser, ops recoveryIO) (receipt RecoveryReceipt, err error) {
	closedInput := false
	closeInput := func() error {
		if stream == nil || closedInput {
			return nil
		}
		closedInput = true
		return stream.Close()
	}
	s := &recoveryStore{ops: ops, owned: make(map[*os.File]bool), ctx: ctx}
	linked := false
	defer func() {
		err = errors.Join(err, closeInput(), s.closeAll())
		if err != nil {
			err = errors.Join(ErrRecovery, err)
			if linked {
				receipt.Disposition = "publication_unknown"
				err = errors.Join(ErrRecoveryPublication, err)
			}
		} else {
			receipt.Disposition = "verified"
		}
	}()
	m, err := ReturnExport(spec)
	if err != nil {
		return receipt, err
	}
	if ctx == nil || stream == nil || ops.sync == nil || ops.close == nil || ops.write == nil || ops.read == nil || ops.link == nil || ops.unlink == nil || ops.privacy == nil {
		return receipt, ErrRecovery
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	// Typed canonical records have been bounded and validated before marshaling.
	baseData, err := json.Marshal(spec.Baseline)
	if err != nil || len(baseData) > handoff.MaxManifestBytes {
		return receipt, ErrRecovery
	}
	collectionData, err := json.Marshal(spec.Collection)
	if err != nil || len(collectionData) > handoff.MaxManifestBytes {
		return receipt, ErrRecovery
	}
	manifestData, err := json.Marshal(m)
	if err != nil || len(manifestData) > handoff.MaxManifestBytes {
		return receipt, ErrRecovery
	}
	manifestDigest, err := m.Digest()
	if err != nil {
		return receipt, err
	}
	collectionSum := sha256.Sum256(collectionData)
	parent, err := s.openRoot(root)
	if err != nil {
		return receipt, err
	}
	name := "collect-" + spec.Collection.CaptureID
	if _, e := recoveryNamed(parent, name); e == nil {
		return receipt, ErrRecoveryExists
	} else if !errors.Is(e, unix.ENOENT) {
		return receipt, e
	}
	entries, readErr := parent.Readdirnames(129)
	if readErr != nil && readErr != io.EOF {
		return receipt, readErr
	}
	if len(entries) >= 128 {
		return receipt, ErrRecovery
	}
	if err := s.checkDirs(false); err != nil {
		return receipt, err
	}
	if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return receipt, ErrRecoveryExists
		}
		return receipt, err
	}
	receipt = RecoveryReceipt{Contract: "ygg.handoff.recovery.v1", Disposition: "partial",
		OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation,
		CaptureID: spec.Collection.CaptureID, Directory: filepath.Join(root, name),
		BaselineDigest: spec.Collection.BaselineDigest, CollectionDigest: hex.EncodeToString(collectionSum[:]),
		PolicyDigest: m.PolicyDigest, ManifestDigest: manifestDigest, Files: len(m.Files)}
	for _, f := range m.Files {
		receipt.Bytes += f.Size
	}
	child, err := s.addDir(parent, name, true)
	if err != nil {
		return receipt, err
	}
	parentState, err := recoveryStat(parent)
	if err != nil || s.dirs[len(s.dirs)-1].state.dev != parentState.dev {
		return receipt, ErrRecovery
	}
	if err := ops.sync(parent); err != nil {
		return receipt, err
	}
	files, err := s.mkdir(child, "files")
	if err != nil {
		return receipt, err
	}
	for _, record := range []struct {
		name string
		data []byte
	}{
		{"baseline.json", baseData}, {"collection.json", collectionData}, {"returned-manifest.json", manifestData},
	} {
		if err := s.record(child, record.name, record.data); err != nil {
			return receipt, err
		}
	}
	expected := transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID,
		Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: manifestDigest}
	d, err := transfer.Open(ctx, stream, expected)
	if err != nil {
		return receipt, err
	}
	if !reflect.DeepEqual(d.Manifest(), m) {
		return receipt, ErrRecovery
	}
	fileNames := make([]string, len(m.Files))
	for i, entry := range m.Files {
		if err := s.checkpoint("before-file"); err != nil {
			return receipt, err
		}
		ordinal := fmt.Sprintf("%06d.bin", i)
		fileNames[i] = ordinal
		f, err := s.newFile(files, ordinal)
		if err != nil {
			return receipt, err
		}
		readErr := d.ReadFile(recoveryWriter{s, f})
		if readErr != nil {
			return receipt, errors.Join(readErr, s.close(f))
		}
		if err := s.finishFile(f, files, ordinal, entry.Size, entry.SHA256); err != nil {
			return receipt, err
		}
	}
	if _, err := d.Finish(); err != nil {
		return receipt, err
	}
	// Actual transport EOF and its Close must both succeed before readiness.
	if err := closeInput(); err != nil {
		return receipt, err
	}
	if err := s.checkpoint("before-verify"); err != nil {
		return receipt, err
	}
	for _, leaf := range s.leaves {
		if err := s.verifyLeaf(leaf); err != nil {
			return receipt, err
		}
	}
	if err := s.members(files, fileNames); err != nil {
		return receipt, err
	}
	if err := s.members(child, []string{"baseline.json", "collection.json", "returned-manifest.json", "files"}); err != nil {
		return receipt, err
	}
	if err := ops.sync(files); err != nil {
		return receipt, err
	}
	if err := ops.sync(child); err != nil {
		return receipt, err
	}
	if err := s.sealDirs(); err != nil {
		return receipt, err
	}
	if err := s.checkpoint("before-ready"); err != nil {
		return receipt, err
	}
	if err := s.checkDirs(true); err != nil {
		return receipt, err
	}
	// Persist the intended successful receipt. The returned receipt remains partial
	// until publication AND all final owned-handle closes complete successfully.
	readyReceipt := receipt
	readyReceipt.Disposition = "verified"
	ready, err := json.Marshal(readyReceipt)
	if err != nil || len(ready) > 64<<10 {
		return receipt, ErrRecovery
	}
	if err := s.record(child, ".ready-staging.json", ready); err != nil {
		return receipt, err
	}
	if err := s.sealDirs(); err != nil {
		return receipt, err
	}
	if err := s.checkpoint("before-link"); err != nil {
		return receipt, err
	}
	if err := s.checkDirs(true); err != nil {
		return receipt, err
	}
	// Revalidate all named leaves after the final checkpoint, including stage.
	for _, leaf := range s.leaves {
		if err := s.verifyLeaf(leaf); err != nil {
			return receipt, err
		}
	}
	if err := ops.link(int(child.Fd()), ".ready-staging.json", int(child.Fd()), "ready.json", 0); err != nil {
		return receipt, err
	}
	linked = true
	if err := ops.unlink(int(child.Fd()), ".ready-staging.json", 0); err != nil {
		return receipt, err
	}
	if err := ops.sync(child); err != nil {
		return receipt, err
	}
	if err := ops.sync(parent); err != nil {
		return receipt, err
	}
	if err := s.checkDirs(false); err != nil {
		return receipt, err
	}
	// Link/unlink intentionally changed the staging inode's ctime/link count.
	// Prove the final marker is that same inode, not a replacement, then read it
	// through the same bounded named-read proof as every other retained record.
	stage := s.leaves[len(s.leaves)-1]
	readyState, err := recoveryNamed(child, "ready.json")
	if err != nil || !readyState.privateFile(stage.state.size) || readyState.dev != stage.state.dev || readyState.ino != stage.state.ino {
		return receipt, ErrRecovery
	}
	if err := s.verifyLeaf(recoveryLeaf{child, "ready.json", readyState, stage.hash}); err != nil {
		return receipt, err
	}
	for _, leaf := range s.leaves[:len(s.leaves)-1] {
		if err := s.verifyLeaf(leaf); err != nil {
			return receipt, err
		}
	}
	if err := s.members(child, []string{"baseline.json", "collection.json", "returned-manifest.json", "files", "ready.json"}); err != nil {
		return receipt, err
	}
	if err := s.members(files, fileNames); err != nil {
		return receipt, err
	}
	if err := s.sealDirs(); err != nil {
		return receipt, err
	}
	// Close in reverse ancestry order with bindings checked before each release.
	for i := len(s.dirs) - 1; i >= 0; i-- {
		if err := s.checkDirs(true); err != nil {
			return receipt, err
		}
		if err := s.close(s.dirs[i].f); err != nil {
			return receipt, err
		}
		s.dirs = s.dirs[:i]
	}
	return receipt, nil
}
