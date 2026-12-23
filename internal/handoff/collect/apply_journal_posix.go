//go:build linux || darwin

package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

type applyDiskJournal struct {
	store                    *recoveryStore
	dir                      *os.File
	plan                     ApplyPlan
	ordinal                  int
	allowed                  map[string]ApplyEvent
	states                   map[string]string
	failed, finished, closed bool
}

func applyJournalAbsent(ctx context.Context, in ApplyInputs, plan ApplyPlan) (err error) {
	if err = collectPhysicalRoots(append(collectRoots(in.Profile), in.RecoveryRoot)); err != nil {
		return err
	}
	s := &recoveryStore{ctx: ctx, ops: recoveryDefaultIO(), owned: map[*os.File]bool{}}
	defer func() { err = errors.Join(err, closeApplyJournalStore(s)) }()
	root, err := s.openRoot(in.Profile.OperationRoot)
	if err != nil {
		return err
	}
	_, err = recoveryNamed(root, "apply-"+plan.OperationID)
	if err == nil {
		return ErrApplyExisting
	}
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

func newApplyJournal(ctx context.Context, in ApplyInputs, plan ApplyPlan) (applyJournal, error) {
	return newApplyJournalIO(ctx, in, plan, recoveryDefaultIO())
}

func newApplyJournalIO(ctx context.Context, in ApplyInputs, plan ApplyPlan, ops recoveryIO) (journal applyJournal, err error) {
	if ctx == nil || ops.sync == nil || ops.close == nil || ops.write == nil || ops.read == nil || ops.privacy == nil {
		return nil, ErrApplyJournal
	}
	if err = ValidateApplyInputs(in); err != nil {
		return nil, err
	}
	if err = ValidateApplyPlan(plan); err != nil {
		return nil, err
	}
	if plan.JournalDirectory != in.Profile.OperationRoot+"/apply-"+in.OperationID || plan.OperationID != in.OperationID {
		return nil, ErrStale
	}
	if err = collectPhysicalRoots(append(collectRoots(in.Profile), in.RecoveryRoot)); err != nil {
		return nil, err
	}
	s := &recoveryStore{ctx: ctx, ops: ops, owned: map[*os.File]bool{}}
	defer func() {
		if err != nil {
			err = errors.Join(ErrApplyJournal, err, closeApplyJournalStore(s))
		}
	}()
	root, e := s.openRoot(in.Profile.OperationRoot)
	if e != nil {
		return nil, e
	}
	name := "apply-" + in.OperationID
	// Never read, adopt, delete or retry any existing fence, of any kind.
	if _, e = recoveryNamed(root, name); e == nil {
		return nil, ErrApplyExisting
	} else if !errors.Is(e, unix.ENOENT) {
		return nil, e
	}
	fd, e := unix.Openat(int(root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	counter := s.own(fd, "apply-root-counter")
	names, re := counter.Readdirnames(129)
	ce := s.close(counter)
	if re != nil && re != io.EOF || ce != nil || len(names) >= 128 {
		return nil, errors.Join(ErrBounds, re, ce)
	}
	dir, e := s.mkdir(root, name)
	if e != nil {
		if errors.Is(e, unix.EEXIST) {
			return nil, ErrApplyExisting
		}
		return nil, e
	}
	// A fence survives every failure from this point onward.
	if e = ops.sync(root); e != nil {
		return nil, e
	}
	j := &applyDiskJournal{store: s, dir: dir, plan: cloneApplyPlan(plan), allowed: map[string]ApplyEvent{}, states: map[string]string{}}
	for i, step := range plan.Steps {
		stage := ""
		if step.After != nil {
			stage = applyFSStage(plan, i)
		}
		j.allowed[step.Path] = ApplyEvent{Path: step.Path, Action: step.Action, Stage: stage}
	}
	for _, p := range plan.Directories {
		j.allowed[p] = ApplyEvent{Path: p, Action: "mkdir"}
	}
	initial := struct {
		Contract string    `json:"contract"`
		Version  int       `json:"version"`
		Plan     ApplyPlan `json:"plan"`
	}{"ygg.handoff.apply-journal.v1", 1, plan}
	if e = j.write("plan.json", initial); e != nil {
		return nil, e
	}
	return j, nil
}

func (j *applyDiskJournal) write(name string, value any) error {
	if j.failed || j.closed {
		return ErrApplyJournal
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > MaxApplyBytes {
		j.failed = true
		return ErrApplyJournal
	}
	err = j.store.record(j.dir, name, data)
	if err == nil {
		err = j.store.ops.sync(j.dir)
	}
	if err == nil {
		err = j.store.checkDirs(false)
	}
	if err != nil {
		j.failed = true
		return errors.Join(ErrApplyJournal, err)
	}
	return nil
}

func (j *applyDiskJournal) Record(event ApplyEvent) error {
	if j.finished || j.failed || j.closed || j.ordinal >= 8*handoff.MaxFiles+2 {
		return ErrApplyJournal
	}
	allowed, ok := j.allowed[event.Path]
	previous := j.states[event.Path]
	// A final descriptor-close failure may supersede an applied acknowledgment.
	// Append the uncertainty without rewriting history; unknown is terminal.
	valid := event.Kind == "intent" && previous == "" || event.Kind == "staged" && previous == "intent" && event.Stage != "" || event.Kind == "published" && (previous == "staged" || previous == "intent" && event.Action == handoff.Delete) || event.Kind == "applied" && (previous == "published" || previous == "intent" && event.Action == "mkdir") || event.Kind == "unknown" && previous != "" && previous != "unknown"
	if !ok || allowed.Action != event.Action || allowed.Stage != event.Stage || !valid || event.State != event.Kind {
		j.failed = true
		return ErrApplyJournal
	}
	record := struct {
		Contract   string     `json:"contract"`
		Ordinal    int        `json:"ordinal"`
		PlanDigest string     `json:"plan_digest"`
		Event      ApplyEvent `json:"event"`
	}{"ygg.handoff.apply-event.v1", j.ordinal, j.plan.Digest, event}
	if err := j.write(fmt.Sprintf("%06d.json", j.ordinal), record); err != nil {
		return err
	}
	j.ordinal++
	j.states[event.Path] = event.Kind
	return nil
}

func (j *applyDiskJournal) Finish(result ApplyResult) error {
	if j.finished || j.failed || j.closed {
		return ErrApplyJournal
	}
	j.finished = true
	return j.write("result.json", result)
}

func (j *applyDiskJournal) Close() error {
	if j.closed {
		return nil
	}
	j.closed = true
	return closeApplyJournalStore(j.store)
}

// Keep every parent open while checking and closing its children. The shared
// store's unordered closeAll cannot recheck a binding after its FD was consumed.
func closeApplyJournalStore(s *recoveryStore) (err error) {
	err = s.checkDirs(false)
	// Cancellation must not prevent consuming all remaining descriptors.
	s.ctx = context.Background()
	directory := make(map[*os.File]bool, len(s.dirs))
	for _, d := range s.dirs {
		directory[d.f] = true
	}
	for f := range s.owned {
		if !directory[f] {
			err = errors.Join(err, s.close(f))
		}
	}
	for len(s.dirs) > 0 {
		i := len(s.dirs) - 1
		d := s.dirs[i]
		before, statErr := recoveryStat(d.f)
		closeErr := s.close(d.f)
		// The child's name must still identify the state checked through close;
		// its parent remains held until the next iteration.
		var named recoveryState
		var nameErr error
		if d.parent != nil {
			named, nameErr = recoveryNamed(d.parent, d.name)
		} else {
			var st unix.Stat_t
			nameErr = unix.Lstat("/", &st)
			named = recoveryNative(st)
		}
		if statErr != nil || nameErr != nil || named != before {
			err = errors.Join(err, ErrApplyJournal, statErr, nameErr)
		}
		err = errors.Join(err, closeErr)
		s.dirs = s.dirs[:i]
	}
	return err
}
