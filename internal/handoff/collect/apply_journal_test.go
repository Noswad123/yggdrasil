//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/worktree"
)

func TestApplyJournalFaultsRetainFenceAndStop(t *testing.T) {
	for _, phase := range []string{"fence-sync", "plan", "intent", "staged", "result"} {
		t.Run(phase, func(t *testing.T) {
			in, d, p := applyEngineFixture(t, "parents")
			ops := recoveryDefaultIO()
			if phase == "fence-sync" {
				ops.sync = func(*os.File) error { return ErrApplyJournal }
			}
			writes := 0
			ops.write = func(f *os.File, b []byte) (int, error) {
				writes++
				fail := phase == "plan" && writes == 1 || phase == "intent" && writes == 2 || phase == "staged" && bytes.Contains(b, []byte(`"kind":"staged"`)) || phase == "result" && bytes.Contains(b, []byte(ApplyResultContract))
				if fail {
					return 0, ErrApplyJournal
				}
				return f.Write(b)
			}
			d.journal = func(ctx context.Context, in ApplyInputs, p ApplyPlan) (applyJournal, error) {
				return newApplyJournalIO(ctx, in, p, ops)
			}
			r, err := applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
			if !errors.Is(err, ErrApplyJournal) || r.JournalDirectory != p.JournalDirectory {
				t.Fatal(r, err)
			}
			if phase == "fence-sync" || phase == "plan" || phase == "intent" {
				if r.Source != "not_attempted" {
					t.Fatal(r)
				}
			} else if r.Source != "unknown" {
				t.Fatal(r)
			}
			if _, err := os.Lstat(p.JournalDirectory); err != nil {
				t.Fatal("lost fence", err)
			}
			if phase == "fence-sync" || phase == "plan" || phase == "intent" {
				if _, err := os.Lstat(filepath.Join(p.Source.Path, "nested")); !os.IsNotExist(err) {
					t.Fatal("later source effects after journal failure", err)
				}
			}
			if phase == "staged" {
				if _, err := os.Lstat(filepath.Join(p.Source.Path, "nested/child/m.txt")); !os.IsNotExist(err) {
					t.Fatal("later target publication after journal failure", err)
				}
			}
			r, err = applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
			if !errors.Is(err, ErrApplyExisting) || r.Source != "not_attempted" || r.Disposition != "existing_apply" {
				t.Fatal("replayed failed journal", r, err)
			}
		})
	}
}

func TestApplyJournalFinalMutatorCloseEscalatesApplied(t *testing.T) {
	in, deps, plan := applyEngineFixture(t, "")
	injected := false
	var events []ApplyEvent
	var appliedBytes []byte
	var appliedPath string
	deps.mutate = func(ctx context.Context, p ApplyPlan, recovery *RecoveryInspection, record func(ApplyEvent) error) (applyFSResult, error) {
		ops := applyFSDefaultIO()
		ops.close = func(f *os.File) error {
			err := f.Close()
			if !injected && f.Name() == "apply-root-ancestor" {
				injected = true
				if len(events) == 0 || events[len(events)-1].Kind != "applied" {
					t.Error("close fault did not follow applied outcome")
				}
				return errors.Join(err, io.ErrClosedPipe)
			}
			return err
		}
		return applyFSMutateIO(ctx, p, recovery, func(event ApplyEvent) error {
			if err := record(event); err != nil {
				return err
			}
			events = append(events, event)
			if event.Kind == "applied" {
				appliedPath = filepath.Join(p.JournalDirectory, fmt.Sprintf("%06d.json", len(events)-1))
				var err error
				appliedBytes, err = os.ReadFile(appliedPath)
				if err != nil {
					t.Fatal(err)
				}
			}
			return nil
		}, ops)
	}
	result, err := applyWithDeps(context.Background(), in, plan, applyTestApproval(plan), deps)
	if !injected || !errors.Is(err, io.ErrClosedPipe) || !errors.Is(err, ErrApplyUnknown) || errors.Is(err, ErrApplyJournal) || result.Source != "unknown" || result.Disposition != "unknown" {
		t.Fatal("close uncertainty was not durably escalated", result, err, injected)
	}
	if len(events) < 2 || events[len(events)-2].Kind != "applied" || events[len(events)-1].Kind != "unknown" || events[len(events)-2].Path != events[len(events)-1].Path {
		t.Fatal("missing applied-to-unknown history", events)
	}
	unchanged, err := os.ReadFile(appliedPath)
	if err != nil || !bytes.Equal(unchanged, appliedBytes) {
		t.Fatal("earlier applied record changed", err)
	}
	for i, expected := range events {
		body, err := os.ReadFile(filepath.Join(plan.JournalDirectory, fmt.Sprintf("%06d.json", i)))
		if err != nil {
			t.Fatal(err)
		}
		var saved struct {
			Ordinal    int        `json:"ordinal"`
			PlanDigest string     `json:"plan_digest"`
			Event      ApplyEvent `json:"event"`
		}
		if json.Unmarshal(body, &saved) != nil || saved.Ordinal != i || saved.PlanDigest != plan.Digest || saved.Event != expected {
			t.Fatal("incorrect persisted event", i, saved)
		}
	}
	final, err := os.ReadFile(filepath.Join(plan.JournalDirectory, "result.json"))
	want, marshalErr := json.Marshal(result)
	if err != nil || marshalErr != nil || !bytes.Equal(final, want) {
		t.Fatal("aggregate unknown result not recorded", err, marshalErr, string(final))
	}
	for i, path := range result.Paths {
		want := "applied"
		if i == len(result.Paths)-1 {
			want = "unknown"
		}
		if path.State != want {
			t.Fatal("completed path outcome lost", path)
		}
	}
	for _, step := range plan.Steps {
		name := filepath.Join(plan.Source.Path, step.Path)
		if step.After == nil {
			if _, err := os.Lstat(name); !os.IsNotExist(err) {
				t.Fatal("delete rolled back", err)
			}
		} else {
			body, err := os.ReadFile(name)
			if err != nil || handoff.VerifyContent(*step.After, body) != nil {
				t.Fatal("publication rolled back", step.Path, err)
			}
		}
	}
}

func TestApplyJournalEscalationIsTerminalAndExact(t *testing.T) {
	for _, fault := range []string{"intent", "staged", "published", "applied", "unknown", "path", "action", "stage", "state", "kind"} {
		t.Run(fault, func(t *testing.T) {
			in, _, plan := applyEngineFixture(t, "")
			journal, err := newApplyJournal(context.Background(), in, plan)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := journal.Close(); err != nil {
					t.Error(err)
				}
			}()
			event := ApplyEvent{Path: plan.Steps[0].Path, Action: plan.Steps[0].Action, Stage: applyFSStage(plan, 0)}
			for _, kind := range []string{"intent", "staged", "published", "applied"} {
				event.Kind, event.State = kind, kind
				if err := journal.Record(event); err != nil {
					t.Fatal(err)
				}
			}
			event.Kind, event.State = "unknown", "unknown"
			switch fault {
			case "path":
				event.Path = "../foreign"
			case "action":
				event.Action = "delete"
			case "stage":
				event.Stage = "/foreign"
			case "state":
				event.State = "applied"
			case "kind":
				event.Kind = "retry"
			default:
				if err := journal.Record(event); err != nil {
					t.Fatal("valid uncertainty escalation refused", err)
				}
				event.Kind, event.State = fault, fault
			}
			next := journal.(*applyDiskJournal).ordinal
			if err := journal.Record(event); !errors.Is(err, ErrApplyJournal) {
				t.Fatal("invalid event or terminal-state replay accepted", fault, err)
			}
			if journal.(*applyDiskJournal).ordinal != next {
				t.Fatal("rejected event advanced journal")
			}
			if _, err := os.Lstat(filepath.Join(plan.JournalDirectory, fmt.Sprintf("%06d.json", next))); !os.IsNotExist(err) {
				t.Fatal("rejected event was published", err)
			}
		})
	}
}

func TestApplyJournalStoreCloseOrderAndFailures(t *testing.T) {
	for _, fault := range []string{"none", "close", "cancel", "replacement"} {
		t.Run(fault, func(t *testing.T) {
			root := filepath.Join(collectFixtureRoot(t), "journal-root")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := recoveryDefaultIO()
			s := &recoveryStore{ctx: ctx, ops: ops, owned: map[*os.File]bool{}}
			if _, err := s.openRoot(root); err != nil {
				t.Fatal(err)
			}
			want := make([]*os.File, len(s.dirs))
			for i, d := range s.dirs {
				want[len(want)-1-i] = d.f
			}
			injected := errors.New("fixture directory close failure")
			closed := 0
			s.ops.close = func(f *os.File) error {
				if closed >= len(want) || f != want[closed] {
					t.Error("directory close did not proceed child to parent")
				}
				if err := s.checkDirs(false); err != nil {
					t.Error("close checked an already consumed descriptor", err)
				}
				closed++
				err := f.Close()
				if closed == 1 {
					if fault == "close" {
						err = errors.Join(err, injected)
					}
					if fault == "replacement" {
						if e := os.Rename(root, root+"-held"); e != nil {
							t.Error(e)
						}
						if e := os.Mkdir(root, 0700); e != nil {
							t.Error(e)
						}
					}
				}
				return err
			}
			if fault == "cancel" {
				cancel()
			}
			err := closeApplyJournalStore(s)
			if fault == "none" && err != nil || fault == "close" && !errors.Is(err, injected) || fault == "cancel" && !errors.Is(err, context.Canceled) || fault == "replacement" && !errors.Is(err, ErrApplyJournal) {
				t.Fatal("incorrect close result", fault, err)
			}
			if errors.Is(err, ErrRecovery) {
				t.Fatal("teardown manufactured a stale-FD recovery failure", err)
			}
			if closed != len(want) || len(s.owned) != 0 || len(s.dirs) != 0 {
				t.Fatal("teardown failed to consume every directory", closed, len(want))
			}
			for _, f := range want {
				var st unix.Stat_t
				if e := unix.Fstat(int(f.Fd()), &st); !errors.Is(e, unix.EBADF) {
					t.Fatal("directory descriptor survived teardown", e)
				}
			}
		})
	}
}

type applyCloseFaultJournal struct{ applyJournal }

func (j applyCloseFaultJournal) Close() error {
	return errors.Join(j.applyJournal.Close(), ErrApplyJournal)
}

func TestApplyOwnerHeldAndCloseUnknown(t *testing.T) {
	in, d, p := applyEngineFixture(t, "")
	mutate := d.mutate
	d.mutate = func(ctx context.Context, p ApplyPlan, r *RecoveryInspection, record func(ApplyEvent) error) (applyFSResult, error) {
		owner, err := worktree.AcquireOwner(ctx, worktree.Engine{StateRoot: in.Profile.LifecycleStateRoot, DataRoot: in.Profile.LifecycleDataRoot}, p.Source.Path, false)
		if owner != nil {
			_ = owner.Close()
			t.Fatal("second owner acquired during mutation")
		}
		if !errors.Is(err, worktree.ErrOperationBusy) {
			t.Fatal("owner not held", err)
		}
		return mutate(ctx, p, r, record)
	}
	open := d.journal
	d.journal = func(ctx context.Context, in ApplyInputs, p ApplyPlan) (applyJournal, error) {
		j, err := open(ctx, in, p)
		if err != nil {
			return j, err
		}
		return applyCloseFaultJournal{j}, nil
	}
	r, err := applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
	if !errors.Is(err, ErrApplyUnknown) || r.Source != "unknown" || r.Disposition != "unknown" {
		t.Fatal(r, err)
	}
	for _, p := range r.Paths {
		if p.State != "applied" {
			t.Fatal("completed path erased", p)
		}
	}
}

func TestApplyJournalRejectsUnplannedEvents(t *testing.T) {
	for _, event := range []ApplyEvent{
		{Kind: "intent", State: "intent", Path: "../escape", Action: "delete"},
		{Kind: "intent", State: "intent", Path: "a.txt", Action: "modify", Stage: "/foreign"},
		{Kind: "applied", State: "applied", Path: "a.txt", Action: "modify"},
	} {
		t.Run(event.Path+event.Kind, func(t *testing.T) {
			in, _, p := applyEngineFixture(t, "")
			j, err := newApplyJournal(context.Background(), in, p)
			if err != nil {
				t.Fatal(err)
			}
			if err := j.Record(event); !errors.Is(err, ErrApplyJournal) {
				t.Fatal(err)
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestApplyFenceKeyIgnoresCaptureAndNeverAdopts(t *testing.T) {
	for _, kind := range []string{"directory", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			in, d, p := applyEngineFixture(t, "")
			switch kind {
			case "directory":
				if err := os.Mkdir(p.JournalDirectory, 0700); err != nil {
					t.Fatal(err)
				}
			case "file":
				collectWrite(t, p.JournalDirectory, []byte("do not adopt"))
			case "symlink":
				if err := os.Symlink("missing", p.JournalDirectory); err != nil {
					t.Fatal(err)
				}
			}
			d.review.open = func(context.Context, ApplyInputs, bool, bool) (*RecoveryInspection, error) {
				t.Fatal("existing fence reached recovery")
				return nil, ErrRequest
			}
			r, err := applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
			if !errors.Is(err, ErrApplyExisting) || r.Source != "not_attempted" {
				t.Fatal(r, err)
			}
			// The fence probe uses the original operation UUID, not CaptureID.
			in.CaptureID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			if err := applyJournalAbsent(context.Background(), in, p); !errors.Is(err, ErrApplyExisting) {
				t.Fatal(err)
			}
		})
	}
}
