// Package payload retains create-only local operation evidence and approved raw
// file payloads. It never deletes worktrees/operations, executes commands or uses
// SSH. Incomplete staging never publishes readiness. Publication followed by an
// acknowledgement/directory-sync failure is explicitly uncertain, not success.
package payload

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
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

var ErrStore = errors.New("owned payload store unavailable or unsafe")
var ErrExists = errors.New("operation already exists; inspect without replay")
var ErrIO = errors.New("payload store I/O or durability unconfirmed")
var ErrPublication = errors.New("payload readiness visible; publication durability unconfirmed")
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type Operation struct {
	path string
	file *os.File
	info os.FileInfo
}

func (op *Operation) Path() string { return op.path }
func (op *Operation) Close() error { return op.file.Close() }

type Receipt struct {
	Contract       string `json:"contract"`
	OperationID    string `json:"operation_id"`
	Directory      string `json:"directory"`
	ManifestDigest string `json:"manifest_digest"`
	Files          int    `json:"files"`
	Bytes          int64  `json:"bytes"`
}

func owned(info os.FileInfo, dir bool) bool {
	if info == nil || info.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	state, ok := info.Sys().(*syscall.Stat_t)
	if !ok || state.Uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return info.IsDir() && info.Mode().Perm() == 0700
	}
	return info.Mode().IsRegular() && info.Mode().Perm() == 0600 && state.Nlink == 1
}

// OpenRoot requires a pre-existing, physical, private operation root. It never
// prepares/changes operator directories; positive storage proof is caller-owned.
func OpenRoot(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, ErrStore
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || physical != path {
		return nil, ErrStore
	}
	before, err := os.Lstat(path)
	if err != nil || !owned(before, true) {
		return nil, ErrStore
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStore
	}
	file := os.NewFile(uintptr(fd), "operation-root")
	after, err := file.Stat()
	if err != nil || !owned(after, true) || !os.SameFile(before, after) {
		file.Close()
		return nil, ErrStore
	}
	return file, nil
}

// ReservationResult describes namespace reservation, not payload readiness. The
// caller reports this separately; it is never added to stored operation records.
// Disposition is not_attempted, created, existing, or unknown. Unknown preserves
// a known Path without claiming that identity or durability was confirmed.
type ReservationResult struct {
	Disposition string
	Path        string
}

type reservationIO struct {
	mkdir func(int, string, uint32) error
	open  func(int, string, int, uint32) (int, error)
	sync  func(*os.File) error
	close func(*os.File) error
}

func reservationSyscalls() reservationIO {
	return reservationIO{mkdir: unix.Mkdirat, open: unix.Openat, sync: (*os.File).Sync, close: (*os.File).Close}
}

// Begin is the pathname convenience wrapper for BeginHeld.
func Begin(root, id string, intent any) (op *Operation, err error) {
	return begin(root, id, intent, reservationSyscalls())
}

func begin(root, id string, intent any, ops reservationIO) (op *Operation, err error) {
	parent, err := OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := ops.close(parent); closeErr != nil {
			err = errors.Join(err, ErrIO, closeErr)
		}
	}()
	op, _, err = beginHeld(root, parent, id, intent, ops)
	return op, err
}

// heldRoot samples both the physical pathname and the caller's descriptor. It
// detects binding changes, but is not a lock against a concurrent hostile writer.
func heldRoot(root string, parent *os.File) bool {
	if parent == nil || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return false
	}
	physical, err := filepath.EvalSymlinks(root)
	if err != nil || physical != root {
		return false
	}
	named, err := os.Lstat(root)
	if err != nil || !owned(named, true) {
		return false
	}
	held, err := parent.Stat()
	return err == nil && owned(held, true) && os.SameFile(named, held)
}

func privateDirectoryStat(state *unix.Stat_t) bool {
	return uint32(state.Mode) == unix.S_IFDIR|0700 && state.Uid == uint32(os.Geteuid()) && state.Ino != 0 && state.Nlink != 0
}

// Witness the named child before opening it, rather than adopting the identity
// returned by openat. These are sampled checks, not a hostile-writer lock.
func directoryWitness(parent *os.File, name string) (unix.Stat_t, error) {
	var child, heldParent unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &child, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return child, ErrStore
	}
	if err := unix.Fstat(int(parent.Fd()), &heldParent); err != nil || !privateDirectoryStat(&heldParent) || !privateDirectoryStat(&child) || child.Dev != heldParent.Dev {
		return child, ErrStore
	}
	return child, nil
}

func sameDirectoryIdentity(current, witness *unix.Stat_t) bool {
	// Creating records/children changes timestamps and potentially link counts.
	return privateDirectoryStat(current) && current.Dev == witness.Dev && current.Ino == witness.Ino && current.Uid == witness.Uid && current.Gid == witness.Gid && current.Mode == witness.Mode
}

func matchesDirectoryWitness(parent *os.File, name string, held *os.File, witness *unix.Stat_t) bool {
	var opened, named unix.Stat_t
	return unix.Fstat(int(held.Fd()), &opened) == nil &&
		unix.Fstatat(int(parent.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		sameDirectoryIdentity(&opened, witness) && sameDirectoryIdentity(&named, witness)
}

// BeginHeld reserves only a new operation through the supplied descriptor. It
// never closes parent, creates a root, or adopts/replays an existing operation.
// Directory enumeration rewinds parent. Any returned op, even with an error,
// belongs to the caller and must be closed. A known Path remains diagnostic when
// disposition is unknown; it does not authorize retry or pathname adoption.
func BeginHeld(root string, parent *os.File, id string, intent any) (op *Operation, result ReservationResult, err error) {
	return beginHeld(root, parent, id, intent, reservationSyscalls())
}

func beginHeld(root string, parent *os.File, id string, intent any, ops reservationIO) (op *Operation, result ReservationResult, err error) {
	result.Disposition = "not_attempted"
	if !uuid.MatchString(id) || !heldRoot(root, parent) {
		return nil, result, ErrStore
	}
	result.Path = filepath.Join(root, id)
	if _, err := parent.Seek(0, io.SeekStart); err != nil {
		return nil, result, ErrStore
	}
	entries, readErr := parent.Readdirnames(129)
	if readErr != nil && readErr != io.EOF {
		return nil, result, ErrStore
	}
	if len(entries) >= 128 || !heldRoot(root, parent) {
		return nil, result, ErrStore
	}
	result.Disposition = "unknown"
	if mkdirErr := ops.mkdir(int(parent.Fd()), id, 0700); mkdirErr != nil {
		err = ErrIO
		if errors.Is(mkdirErr, unix.EEXIST) {
			result.Disposition = "existing"
			err = ErrExists
		}
		if !heldRoot(root, parent) {
			err = errors.Join(err, ErrStore)
		}
		return nil, result, err
	}
	result.Disposition = "created"
	defer func() {
		// Also sample the binding on error exits from open/stat/sync/Record.
		if !heldRoot(root, parent) && !errors.Is(err, ErrStore) {
			err = errors.Join(err, ErrStore)
		}
		if err != nil {
			result.Disposition = "unknown"
		}
	}()
	witness, witnessErr := directoryWitness(parent, id)
	if witnessErr != nil || !heldRoot(root, parent) {
		return nil, result, ErrStore
	}
	fd, err := ops.open(int(parent.Fd()), id, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, result, ErrIO
	}
	file := os.NewFile(uintptr(fd), "handoff-operation")
	op = &Operation{path: result.Path, file: file}
	defer func() {
		if err != nil && !matchesDirectoryWitness(parent, id, file, &witness) {
			op.info = nil
			if !errors.Is(err, ErrStore) {
				err = errors.Join(err, ErrStore)
			}
		}
	}()
	info, err := file.Stat()
	if err != nil || !owned(info, true) || !matchesDirectoryWitness(parent, id, file, &witness) {
		return op, result, ErrStore
	}
	op.info = info
	if !heldRoot(root, parent) || !op.valid() || !matchesDirectoryWitness(parent, id, file, &witness) {
		return op, result, ErrStore
	}
	if err := ops.sync(parent); err != nil {
		return op, result, ErrIO
	}
	if !heldRoot(root, parent) || !op.valid() || !matchesDirectoryWitness(parent, id, file, &witness) {
		return op, result, ErrStore
	}
	if err := op.Record("intent.json", intent); err != nil {
		return op, result, err
	}
	if !heldRoot(root, parent) || !op.valid() || !matchesDirectoryWitness(parent, id, file, &witness) {
		return op, result, ErrStore
	}
	return op, result, nil
}

func (op *Operation) valid() bool {
	if op.info == nil {
		return false
	}
	current, err := os.Lstat(op.path)
	if err != nil || !owned(current, true) || !os.SameFile(current, op.info) {
		return false
	}
	held, err := op.file.Stat()
	return err == nil && owned(held, true) && os.SameFile(held, op.info)
}

func writeNew(parent *os.File, name string, data []byte) error {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ErrIO
	}
	file := os.NewFile(uintptr(fd), "operation-record")
	n, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || n != len(data) || syncErr != nil || closeErr != nil {
		return ErrIO
	}
	if err := parent.Sync(); err != nil {
		return ErrIO
	}
	return nil
}

// Record accepts already size-bounded trusted local evidence, not decoded remote
// values or arbitrary marshalers. The limit below bounds persisted bytes only;
// callers must bound their values before serialization. Failure preserves the
// reservation and never authorizes retry/adoption of the overall operation.
func (op *Operation) Record(name string, value any) error {
	switch name {
	case "intent.json", "create-started.json", "create-result.json", "payload-started.json", "payload-result.json":
	default:
		return ErrStore
	}
	if !op.valid() {
		return ErrStore
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > 1<<20 {
		return ErrStore
	}
	return writeNew(op.file, name, data)
}

// A held child must still be the named private directory at publication samples.
// This is cooperative identity revalidation, not a hostile-writer lock.
func sameDirectory(parent *os.File, name string, held *os.File) bool {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	current := os.NewFile(uintptr(fd), "payload-directory-check")
	info, statErr := current.Stat()
	closeErr := current.Close()
	heldInfo, heldErr := held.Stat()
	return statErr == nil && closeErr == nil && heldErr == nil && owned(info, true) && owned(heldInfo, true) && os.SameFile(info, heldInfo)
}

type publicationIO struct {
	sync   func(*os.File) error
	close  func(*os.File) error
	link   func(int, string, int, string, int) error
	unlink func(int, string, int) error
}

func publishReady(parent *os.File, data []byte, ops publicationIO) error {
	// Hard-link publication is create-only on both supported POSIX platforms.
	// The private stage survives a prepublication failure for inspection.
	const stage = ".ready-staging.json"
	fd, err := unix.Openat(int(parent.Fd()), stage, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ErrIO
	}
	file := os.NewFile(uintptr(fd), "readiness-staging")
	n, writeErr := file.Write(data)
	syncErr := ops.sync(file)
	closeErr := ops.close(file)
	if writeErr != nil || n != len(data) || syncErr != nil || closeErr != nil {
		return ErrIO
	}
	if err := ops.link(int(parent.Fd()), stage, int(parent.Fd()), "ready.json", 0); err != nil {
		return ErrIO
	}
	// From this point a complete marker is visible. No rollback or claim that an
	// error implies absence: even final directory-sync failure is uncertain.
	if err := ops.unlink(int(parent.Fd()), stage, 0); err != nil {
		return ErrPublication
	}
	if err := ops.sync(parent); err != nil {
		return ErrPublication
	}
	return nil
}

func childDir(parent *os.File, name string) (*os.File, error) {
	return childDirWithIO(parent, name, reservationSyscalls())
}

// On failure this helper closes any opened child itself, preserving all namespace
// entries. Unlike BeginHeld, it never transfers a handle along with an error.
func childDirWithIO(parent *os.File, name string, ops reservationIO) (file *os.File, err error) {
	if err := ops.mkdir(int(parent.Fd()), name, 0700); err != nil {
		return nil, ErrIO
	}
	witness, err := directoryWitness(parent, name)
	if err != nil {
		return nil, err
	}
	fd, err := ops.open(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrIO
	}
	file = os.NewFile(uintptr(fd), "payload-directory")
	defer func() {
		if err != nil {
			if !matchesDirectoryWitness(parent, name, file, &witness) && !errors.Is(err, ErrStore) {
				err = errors.Join(err, ErrStore)
			}
			if closeErr := ops.close(file); closeErr != nil {
				err = errors.Join(err, ErrIO, closeErr)
			}
			file = nil
		}
	}()
	if !matchesDirectoryWitness(parent, name, file, &witness) {
		return file, ErrStore
	}
	if err := ops.sync(parent); err != nil {
		return file, ErrIO
	}
	if !matchesDirectoryWitness(parent, name, file, &witness) {
		return file, ErrStore
	}
	return file, nil
}

func verifyBlob(parent *os.File, name string, expected handoff.File) error {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return ErrIO
	}
	file := os.NewFile(uintptr(fd), "retained-blob")
	defer file.Close()
	before, err := file.Stat()
	if err != nil || !owned(before, false) || before.Size() != expected.Size {
		return ErrStore
	}
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.LimitReader(file, expected.Size+1), make([]byte, 64<<10))
	if err != nil || n != expected.Size || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return ErrIO
	}
	after, err := file.Stat()
	if err != nil || !owned(after, false) || !os.SameFile(before, after) || before.Size() != after.Size() || before.Mode() != after.Mode() || before.ModTime() != after.ModTime() {
		return ErrStore
	}
	return nil
}

// Build publishes readiness only after approved capture, raw file copies, retained
// file re-reads and file/directory synchronization. It does not promise a hardware-
// independent power-loss transaction. Any failure leaves private staged evidence.
func (op *Operation) Build(ctx context.Context, selected capture.Selection, approval capture.Approval, workspace, incarnation string) (receipt Receipt, err error) {
	if ctx == nil || !op.valid() || strings.HasPrefix(op.path+"/", selected.Root.Path+"/") || strings.HasPrefix(selected.Root.Path+"/", op.path+"/") {
		return Receipt{}, ErrStore
	}
	metadata, err := capture.Capture(ctx, selected, approval)
	if err != nil {
		return Receipt{}, err
	}
	manifest := handoff.Export{Contract: handoff.Contract, Version: handoff.Version, OperationID: filepath.Base(op.path), WorkspaceID: workspace, Incarnation: incarnation, PolicyDigest: approval.PolicyDigest, Files: metadata.Files}
	if err := manifest.Validate(); err != nil {
		return Receipt{}, err
	}
	payload, err := childDir(op.file, "payload")
	if err != nil {
		return Receipt{}, err
	}
	defer func() {
		if closeErr := payload.Close(); closeErr != nil && err == nil {
			receipt = Receipt{}
			err = ErrPublication
		}
	}()
	files, err := childDir(payload, "files")
	if err != nil {
		return Receipt{}, err
	}
	defer func() {
		if closeErr := files.Close(); closeErr != nil && err == nil {
			receipt = Receipt{}
			err = ErrPublication
		}
	}()
	var total int64
	for i, entry := range metadata.Files {
		if err := ctx.Err(); err != nil {
			return Receipt{}, err
		}
		if !op.valid() || !sameDirectory(op.file, "payload", payload) || !sameDirectory(payload, "files", files) {
			return Receipt{}, ErrStore
		}
		name := fmt.Sprintf("%06d.bin", i)
		fd, err := unix.Openat(int(files.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
		if err != nil {
			return Receipt{}, ErrIO
		}
		file := os.NewFile(uintptr(fd), "payload-staging")
		copyErr := capture.StreamFile(ctx, selected, approval, entry, file)
		syncErr := file.Sync()
		closeErr := file.Close()
		if copyErr != nil {
			return Receipt{}, copyErr
		}
		if syncErr != nil || closeErr != nil {
			return Receipt{}, ErrIO
		}
		if err := verifyBlob(files, name, entry); err != nil {
			return Receipt{}, err
		}
		total += entry.Size
	}
	if err := files.Sync(); err != nil {
		return Receipt{}, ErrIO
	}
	final, captureErr := capture.Capture(ctx, selected, approval)
	if captureErr != nil {
		return Receipt{}, captureErr
	}
	if !reflect.DeepEqual(metadata, final) {
		return Receipt{}, capture.ErrChanged
	}
	data, err := json.Marshal(manifest)
	if err != nil || len(data) > handoff.MaxManifestBytes {
		return Receipt{}, ErrStore
	}
	if err := writeNew(payload, "manifest.json", data); err != nil {
		return Receipt{}, err
	}
	digest, err := manifest.Digest()
	if err != nil {
		return Receipt{}, err
	}
	result := Receipt{Contract: "ygg.handoff.payload.v1", OperationID: filepath.Base(op.path), Directory: filepath.Join(op.path, "payload"), ManifestDigest: digest, Files: len(metadata.Files), Bytes: total}
	ready, err := json.Marshal(result)
	if err != nil {
		return Receipt{}, ErrStore
	}
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	if !op.valid() || !sameDirectory(op.file, "payload", payload) || !sameDirectory(payload, "files", files) {
		return Receipt{}, ErrStore
	}
	if err := publishReady(payload, ready, publicationIO{sync: (*os.File).Sync, close: (*os.File).Close, link: unix.Linkat, unlink: unix.Unlinkat}); err != nil {
		return Receipt{}, err
	}
	return result, nil
}
