//go:build linux || darwin

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
)

const (
	MaxJournalRecords = 3
	MaxJournalBytes   = 64 << 10
	MaxJournalFences  = 128
	journalContract   = "ygg.handoff.attempt-journal.v1"
)

// These seams are per call. A close seam must close its file even on error.
type journalIO struct {
	sync  func(*os.File) error
	close func(*os.File) error
	write func(*os.File, []byte) (int, error)
}

func defaultJournalIO() journalIO {
	return journalIO{sync: (*os.File).Sync, close: (*os.File).Close, write: (*os.File).Write}
}

// Local execution accounting only: no paths, manifests, raw replies or errors.
// Even a durable result is not evidence that the caller observed a successful ACK.
type journalRecord struct {
	Contract           string                        `json:"contract"`
	Phase              string                        `json:"phase"`
	OperationID        string                        `json:"operation_id"`
	AttemptID          string                        `json:"attempt_id"`
	WorkspaceID        string                        `json:"workspace_id"`
	Incarnation        string                        `json:"incarnation"`
	ManifestDigest     string                        `json:"manifest_digest"`
	SourcePolicyDigest string                        `json:"source_policy_digest"`
	ProfileDigest      string                        `json:"profile_digest"`
	PeerID             string                        `json:"peer_id"`
	HelperDigest       string                        `json:"helper_digest"`
	RootIdentity       string                        `json:"root_identity"`
	PlanDigest         string                        `json:"plan_digest"`
	Disposition        string                        `json:"disposition"`
	Sender             string                        `json:"sender"`
	HalfClose          string                        `json:"half_close"`
	Reply              string                        `json:"reply"`
	Process            helper.ProcessExit            `json:"process"`
	Receipt            *destination.WorkspaceReceipt `json:"receipt"`
}

func newJournalRecord(plan SendPlan, phase string) journalRecord {
	return journalRecord{Contract: journalContract, Phase: phase, OperationID: plan.OperationID,
		AttemptID: plan.AttemptID, WorkspaceID: plan.WorkspaceID, Incarnation: plan.Incarnation,
		ManifestDigest: plan.ManifestDigest, SourcePolicyDigest: plan.PolicyDigest,
		ProfileDigest: plan.ProfileDigest, PeerID: plan.Peer.ID, HelperDigest: plan.Peer.HelperDigest,
		RootIdentity: plan.Root.Identity, PlanDigest: plan.Digest}
}

type journalIdentity struct {
	dev, ino       uint64
	mode, uid, gid uint32
}

func journalID(s unix.Stat_t) journalIdentity {
	return journalIdentity{uint64(s.Dev), uint64(s.Ino), uint32(s.Mode), s.Uid, s.Gid}
}

// Access time and allocation counters are not sealed-record identity. Ordinary
// read-only inspection must not poison an attempt on relatime/strictatime mounts.
func sameJournalRecord(a, b unix.Stat_t) bool {
	return journalID(a) == journalID(b) && a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func journalStat(file *os.File) (unix.Stat_t, error) {
	var s unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &s)
	return s, err
}

func journalNamed(parent *os.File, name string) (unix.Stat_t, error) {
	var s unix.Stat_t
	fd := unix.AT_FDCWD
	if parent != nil {
		fd = int(parent.Fd())
	}
	err := unix.Fstatat(fd, name, &s, unix.AT_SYMLINK_NOFOLLOW)
	return s, err
}

func journalPrivate(s unix.Stat_t, dir bool, device uint64) bool {
	if uint64(s.Dev) != device || s.Uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return uint32(s.Mode) == unix.S_IFDIR|0700
	}
	return uint32(s.Mode) == unix.S_IFREG|0600 && s.Nlink == 1
}

// Missing exclusion suffixes are allowed, but symlink spellings are not. The
// path-byte bound also bounds this nearest-existing-ancestor walk.
func journalPhysical(ctx context.Context, name string, missing bool) (string, error) {
	if !planPath(name) {
		return "", ErrJournal
	}
	ancestor := name
	for steps := 0; steps <= len(name); steps++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		info, err := os.Lstat(ancestor)
		if err == nil {
			physical, err := filepath.EvalSymlinks(ancestor)
			if err != nil || physical != ancestor || !info.IsDir() {
				return "", ErrJournal
			}
			return filepath.Join(physical, strings.TrimPrefix(name, ancestor)), nil
		}
		if !missing || !errors.Is(err, os.ErrNotExist) || ancestor == "/" {
			return "", ErrJournal
		}
		ancestor = filepath.Dir(ancestor)
	}
	return "", ErrJournal
}

func journalContains(parent, child string) bool {
	return parent == child || strings.HasPrefix(child, parent+"/")
}

// This is a private physical-path check, NOT hardware attestation. Disk backing
// is a trusted caller prerequisite before any future production qualification.
// Remote plan.Root.Path belongs to another namespace and is never inspected.
// Callers must keep the local namespace and cooperating writers stable; these
// sampled checks are not a hostile-writer or mount-namespace sandbox.
func validateJournalRoot(ctx context.Context, plan SendPlan) error {
	if ctx == nil || len(plan.LocalRoots) > 8 {
		return ErrJournal
	}
	root, err := journalPhysical(ctx, plan.JournalRoot, false)
	if err != nil {
		return err
	}
	state, err := journalNamed(nil, root)
	if err != nil || !journalPrivate(state, true, uint64(state.Dev)) {
		return ErrJournal
	}
	roots := append([]string{plan.Source.Path}, plan.LocalRoots...)
	for i, other := range roots {
		physical, err := journalPhysical(ctx, other, i != 0)
		if err != nil || journalContains(root, physical) || journalContains(physical, root) {
			return errors.Join(ErrJournal, err)
		}
	}
	return ctx.Err()
}

// Single-caller owned handle. Nothing is adopted, replayed, removed or repaired.
type attemptJournal struct {
	plan             SendPlan
	ops              journalIO
	root, fence      *os.File
	rootID, fenceID  journalIdentity
	name             string
	owned            []*os.File
	records          map[string]unix.Stat_t
	failed, closeErr error
	closed           bool
}

func (j *attemptJournal) own(file *os.File) *os.File {
	j.owned = append(j.owned, file)
	return file
}

func (j *attemptJournal) closeOne(file *os.File) error {
	for i, owned := range j.owned {
		if owned == file && file != nil {
			j.owned[i] = nil
			return j.ops.close(file)
		}
	}
	return nil
}

func (j *attemptJournal) check(ctx context.Context) error {
	if j == nil || j.closed || ctx == nil {
		return ErrJournal
	}
	if err := validateJournalRoot(ctx, j.plan); err != nil {
		return err
	}
	for _, dir := range []struct {
		file, parent *os.File
		name         string
		id           journalIdentity
	}{{j.root, nil, j.plan.JournalRoot, j.rootID}, {j.fence, j.root, j.name, j.fenceID}} {
		if dir.file == nil {
			continue
		}
		held, err := journalStat(dir.file)
		named, namedErr := journalNamed(dir.parent, dir.name)
		if err != nil || namedErr != nil || !journalPrivate(held, true, j.rootID.dev) || journalID(held) != dir.id || journalID(named) != dir.id {
			return ErrJournal
		}
	}
	for name, initial := range j.records {
		named, err := journalNamed(j.fence, name)
		if err != nil || !sameJournalRecord(named, initial) {
			return ErrJournal
		}
	}
	return ctx.Err()
}

func beginJournal(ctx context.Context, plan SendPlan, ops journalIO) (result *attemptJournal, err error) {
	if ctx == nil || ops.sync == nil || ops.close == nil || ops.write == nil || !planUUID.MatchString(plan.OperationID) || ValidatePlan(plan) != nil {
		return nil, ErrJournal
	}
	if err := validateJournalRoot(ctx, plan); err != nil {
		return nil, errors.Join(ErrJournal, err)
	}
	root, err := payload.OpenRoot(plan.JournalRoot)
	if err != nil {
		return nil, errors.Join(ErrJournal, err)
	}
	plan.LocalRoots = append([]string{}, plan.LocalRoots...)
	j := &attemptJournal{plan: plan, ops: ops, root: root, name: "operation-" + plan.OperationID, records: make(map[string]unix.Stat_t)}
	j.own(root)
	created := false
	defer func() {
		if err != nil {
			j.failed = errors.Join(ErrJournal, err)
			if created {
				result = j
			} else {
				err = errors.Join(err, j.Close())
			}
		}
	}()
	state, err := journalStat(root)
	if err != nil || !journalPrivate(state, true, uint64(state.Dev)) {
		return nil, ErrJournal
	}
	j.rootID = journalID(state)
	if err := j.check(ctx); err != nil {
		return nil, errors.Join(ErrJournal, err)
	}
	// Any object at this operation-only key wins, including an unreadable or
	// apparently successful prior fence. Never inspect its records.
	if _, err := journalNamed(root, j.name); err == nil {
		return nil, ErrExisting
	} else if !errors.Is(err, unix.ENOENT) {
		return nil, errors.Join(ErrJournal, err)
	}
	names, readErr := root.Readdirnames(MaxJournalFences + 1)
	if readErr != nil && readErr != io.EOF || len(names) >= MaxJournalFences {
		return nil, ErrJournal
	}
	if err := j.check(ctx); err != nil {
		return nil, errors.Join(ErrJournal, err)
	}
	if err := unix.Mkdirat(int(root.Fd()), j.name, 0700); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return nil, ErrExisting
		}
		return nil, errors.Join(ErrJournal, err)
	}
	created = true
	before, err := journalNamed(root, j.name)
	if err != nil || !journalPrivate(before, true, j.rootID.dev) {
		return j, ErrJournal
	}
	fd, err := unix.Openat(int(root.Fd()), j.name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return j, errors.Join(ErrJournal, err)
	}
	j.fence = j.own(os.NewFile(uintptr(fd), "journal-fence"))
	j.fenceID = journalID(before)
	if err := j.check(ctx); err != nil {
		return j, errors.Join(ErrJournal, err)
	}
	if err := j.Record(ctx, "intent.json", newJournalRecord(plan, "intent")); err != nil {
		return j, err
	}
	return j, nil
}

func (j *attemptJournal) validRecord(name string, record journalRecord) bool {
	phase := ""
	switch name {
	case "intent.json":
		phase = "intent"
	case "receive-started.json":
		phase = "receive-started"
	case "result.json":
		phase = "result"
	default:
		return false
	}
	expected := newJournalRecord(j.plan, phase)
	bound := record
	bound.Disposition, bound.Sender, bound.HalfClose, bound.Reply = "", "", "", ""
	bound.Process, bound.Receipt = helper.ProcessExit{}, nil
	if bound != expected {
		return false
	}
	for _, field := range []string{record.Disposition, record.Sender, record.HalfClose, record.Reply} {
		if field != "" && (len(field) > 64 || !planSlug.MatchString(field)) {
			return false
		}
	}
	if record.Process.Code < 0 || record.Process.Code > 255 || !record.Process.Known && record.Process.Code != 0 {
		return false
	}
	if phase != "result" && (record.Receipt != nil || record.Process != (helper.ProcessExit{})) {
		return false
	}
	if r := record.Receipt; r != nil {
		p := j.plan
		// Fixed strings are checked before marshaling, including all receipt fields.
		if r.Contract != "ygg.handoff.workspace-receipt.v1" || r.Version != 1 || r.Disposition != "receiver_ready" ||
			r.OperationID != p.OperationID || r.WorkspaceID != p.WorkspaceID || r.Incarnation != p.Incarnation ||
			r.PolicyDigest != p.PolicyDigest || r.ManifestDigest != p.ManifestDigest ||
			r.DestinationPolicyDigest != p.Capabilities.DestinationPolicyDigest || r.StagingPolicyDigest != p.Capabilities.StagingPolicyDigest ||
			r.Files != p.Files || r.Bytes != p.Bytes {
			return false
		}
	}
	return true
}

func (j *attemptJournal) Record(ctx context.Context, name string, record journalRecord) (err error) {
	if j == nil || j.closed || j.fence == nil || j.failed != nil || !j.validRecord(name, record) {
		return ErrJournal
	}
	if _, exists := j.records[name]; exists {
		return errors.Join(ErrJournal, ErrExisting)
	}
	if len(j.records) >= MaxJournalRecords || name == "receive-started.json" && len(j.records) != 1 || name == "intent.json" && len(j.records) != 0 {
		return ErrJournal
	}
	// Copy the bounded receipt value before serialization; there are no interface
	// fields or custom marshalers in this model. Callers must not mutate concurrently.
	if record.Receipt != nil {
		receipt := *record.Receipt
		record.Receipt = &receipt
	}
	data, err := json.Marshal(record)
	if err != nil || len(data) > MaxJournalBytes {
		return ErrJournal
	}
	defer func() {
		if err != nil {
			j.failed = errors.Join(ErrJournal, err)
			err = j.failed
		}
	}()
	if err := j.check(ctx); err != nil {
		return err
	}
	fd, err := unix.Openat(int(j.fence.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		if errors.Is(err, unix.EEXIST) {
			return ErrExisting
		}
		return err
	}
	file := j.own(os.NewFile(uintptr(fd), name))
	defer func() { err = errors.Join(err, j.closeOne(file)) }()
	before, statErr := journalStat(file)
	named, namedErr := journalNamed(j.fence, name)
	if statErr != nil || namedErr != nil || !journalPrivate(before, false, j.rootID.dev) || !sameJournalRecord(before, named) || before.Size != 0 {
		return ErrJournal
	}
	if err := j.check(ctx); err != nil {
		return err
	}
	n, writeErr := j.ops.write(file, data)
	syncErr := j.ops.sync(file)
	after, statErr := journalStat(file)
	named, namedErr = journalNamed(j.fence, name)
	closeErr := j.closeOne(file)
	if n != len(data) || writeErr != nil || syncErr != nil || closeErr != nil || statErr != nil || namedErr != nil ||
		!journalPrivate(after, false, j.rootID.dev) || journalID(before) != journalID(after) || !sameJournalRecord(after, named) || after.Size != int64(len(data)) {
		return errors.Join(ErrJournal, writeErr, syncErr, closeErr, statErr, namedErr)
	}
	j.records[name] = after
	if err := j.check(ctx); err != nil {
		return err
	}
	if err := j.ops.sync(j.fence); err != nil {
		return err
	}
	if err := j.check(ctx); err != nil {
		return err
	}
	if err := j.ops.sync(j.root); err != nil {
		return err
	}
	return j.check(ctx)
}

// Close never removes evidence or grants success. All owned handles are attempted
// even if an earlier close fails; no descriptor is retried after it is consumed.
func (j *attemptJournal) Close() error {
	if j == nil {
		return nil
	}
	if j.closed {
		return j.closeErr
	}
	j.closed = true
	var err error
	for i := len(j.owned) - 1; i >= 0; i-- {
		if file := j.owned[i]; file != nil {
			err = errors.Join(err, j.closeOne(file))
		}
	}
	if err != nil {
		j.closeErr = errors.Join(ErrJournal, err)
	}
	return j.closeErr
}
