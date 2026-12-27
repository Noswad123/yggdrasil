//go:build linux || darwin

package start

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/payload"
)

type readyState struct {
	dev, ino, links uint64
	size            int64
	mode, uid, gid  uint32
	mtime, ctime    unix.Timespec
}

func (s readyState) private(dir bool) bool {
	if s.uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return s.mode == unix.S_IFDIR|0700
	}
	return s.mode == unix.S_IFREG|0600 && s.links == 1 && s.size >= 0 && s.size <= MaxPreviewBytes
}

func readyStat(file *os.File) (readyState, error) {
	var s unix.Stat_t
	if unix.Fstat(int(file.Fd()), &s) != nil {
		return readyState{}, ErrStorage
	}
	return readyNativeState(s), nil
}

func readyNamed(parent *os.File, name string) (readyState, error) {
	fd := unix.AT_FDCWD
	if parent != nil {
		fd = int(parent.Fd())
	}
	var s unix.Stat_t
	if unix.Fstatat(fd, name, &s, unix.AT_SYMLINK_NOFOLLOW) != nil {
		return readyState{}, ErrStorage
	}
	return readyNativeState(s), nil
}

type readyRecords struct {
	root, op           *os.File
	rootPath, id       string
	rootState, opState readyState
	states             map[string]readyState
}

func (r *readyRecords) check() error {
	physical, err := filepath.EvalSymlinks(r.rootPath)
	if err != nil || physical != r.rootPath {
		return ErrStorage
	}
	for _, d := range []struct {
		file, parent *os.File
		name         string
		state        readyState
	}{{r.root, nil, r.rootPath, r.rootState}, {r.op, r.root, r.id, r.opState}} {
		held, e1 := readyStat(d.file)
		named, e2 := readyNamed(d.parent, d.name)
		if e1 != nil || e2 != nil || held != d.state || named != d.state || !held.private(true) {
			return ErrStorage
		}
	}
	for name, initial := range r.states {
		current, err := readyNamed(r.op, name)
		if err != nil || current != initial {
			return ErrStorage
		}
	}
	return nil
}

func (r *readyRecords) read(ctx context.Context, name string) (data []byte, err error) {
	if ctx.Err() != nil || r.check() != nil {
		return nil, ErrStorage
	}
	// Only fixed protocol record names are accepted, never caller paths.
	switch name {
	case "intent.json", "create-started.json", "create-result.json", "payload-started.json", "payload-result.json":
	default:
		return nil, ErrRequest
	}
	before, err := readyNamed(r.op, name)
	if err != nil || !before.private(false) || before.dev != r.opState.dev {
		return nil, ErrStorage
	}
	file, err := readyOpenRecord(r.op, name, before)
	if err != nil {
		return nil, ErrStorage
	}
	defer func() {
		if file.Close() != nil {
			data, err = nil, ErrStorage
		}
	}()
	held, err := readyStat(file)
	if err != nil || held != before {
		return nil, ErrStorage
	}
	data, err = io.ReadAll(io.LimitReader(file, MaxPreviewBytes+1))
	if err != nil || int64(len(data)) != before.size || ctx.Err() != nil {
		return nil, ErrStorage
	}
	held, err = readyStat(file)
	named, namedErr := readyNamed(r.op, name)
	if err != nil || namedErr != nil || held != before || named != before {
		return nil, ErrStorage
	}
	r.states[name] = before
	if r.check() != nil {
		return nil, ErrStorage
	}
	return data, nil
}

func openLocalReady(ctx context.Context, p Profile, id string, receipt payload.Receipt, reports ...*RootCreationResult) (result *ReadyInspection, err error) {
	root, err := payload.OpenRoot(p.OperationRoot)
	if err != nil {
		return nil, ErrStorage
	}
	var op *os.File
	var retained *payload.Retained
	defer func() {
		// Close every temporary FD before publishing an owned retained handle.
		if op != nil && op.Close() != nil {
			err = ErrStorage
		}
		if root.Close() != nil {
			err = ErrStorage
		}
		if err != nil {
			if retained != nil {
				_ = retained.Close()
			}
			result = nil
		}
	}()
	r := readyRecords{root: root, rootPath: p.OperationRoot, id: id, states: map[string]readyState{}}
	r.rootState, err = readyStat(root)
	if err != nil || !r.rootState.private(true) {
		return nil, ErrStorage
	}
	before, err := readyNamed(root, id)
	if err != nil || !before.private(true) || before.dev != r.rootState.dev {
		return nil, ErrStorage
	}
	fd, err := unix.Openat(int(root.Fd()), id, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStorage
	}
	op = os.NewFile(uintptr(fd), "local-ready-operation")
	r.op = op
	r.opState, err = readyStat(op)
	if err != nil || r.opState != before || r.check() != nil {
		return nil, ErrStorage
	}
	data, err := r.read(ctx, "intent.json")
	if err != nil {
		return nil, err
	}
	plan, expected, err := readyPlan(p, id, data)
	if err != nil {
		return nil, err
	}
	if err := validateRetainedRootReport(plan, reports...); err != nil {
		return nil, err
	}
	expected.ManifestDigest = receipt.ManifestDigest
	if expected.Validate() != nil {
		return nil, ErrStale
	}
	data, err = r.read(ctx, "create-started.json")
	if err != nil {
		return nil, err
	}
	var create struct {
		Digest string `json:"plan_digest"`
	}
	if readyComplete(data, &create) != nil || create.Digest != plan.Digest {
		return nil, ErrLocalUnknown
	}
	data, err = r.read(ctx, "create-result.json")
	if err != nil {
		return nil, err
	}
	checkout, err := readyCheckoutProof(data, p, plan)
	if err != nil {
		return nil, err
	}
	data, err = r.read(ctx, "payload-started.json")
	if err != nil {
		return nil, err
	}
	var started struct {
		Policy string `json:"policy_digest"`
	}
	if readyComplete(data, &started) != nil || started.Policy != expected.PolicyDigest {
		return nil, ErrLocalUnknown
	}
	data, err = r.read(ctx, "payload-result.json")
	if err != nil {
		return nil, err
	}
	var finished struct {
		Receipt   payload.Receipt `json:"receipt"`
		Succeeded bool            `json:"succeeded"`
	}
	if readyComplete(data, &finished) != nil || !finished.Succeeded || finished.Receipt != receipt {
		return nil, ErrLocalUnknown
	}
	if ctx.Err() != nil || r.check() != nil {
		return nil, ErrStorage
	}
	retained, err = payload.InspectRetained(ctx, p.OperationRoot, receipt, expected)
	if err != nil {
		return nil, ErrStorage
	}
	manifest := retained.Manifest()
	if len(manifest.Files) != len(plan.Files) {
		return nil, ErrStale
	}
	var total int64
	for i, entry := range manifest.Files {
		declared := plan.Files[i]
		// The reviewed Git blob sizes/modes are provenance, not the actual
		// checkout representation. EOL conversion can legitimately change size.
		// The acknowledged receipt and retained manifest bind the captured bytes
		// and executable intent; never substitute committed metadata for them.
		if entry.Path != p.Policy.Paths[i] || entry.Path != declared.Path {
			return nil, ErrStale
		}
		total += entry.Size
	}
	if total != receipt.Bytes || ctx.Err() != nil || r.check() != nil {
		return nil, ErrStale
	}
	return &ReadyInspection{Plan: plan, Expected: expected, Retained: retained, Checkout: checkout}, nil
}
