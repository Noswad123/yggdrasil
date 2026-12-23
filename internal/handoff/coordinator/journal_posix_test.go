//go:build linux || darwin

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/transfer"
)

// The parent owns disk-backing verification and the run directory. These tests
// make only tiny private metadata fixtures, never legacy producer records.
func journalFixture(t *testing.T) SendPlan {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	physical, err := filepath.EvalSymlinks(tmp)
	if tmp == "" || err != nil || !filepath.IsAbs(tmp) || filepath.Clean(tmp) != tmp || physical != tmp ||
		journalContains("/tmp", physical) || journalContains("/dev/shm", physical) {
		t.Skip("parent must supply verified disk-backed physical TMPDIR outside /tmp and /dev/shm")
	}
	base := t.TempDir()
	private := func(name string) string {
		name = filepath.Join(base, name)
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, 0700); err != nil {
			t.Fatal(err)
		}
		return name
	}
	plan := SendPlan{Contract: PlanContract, Version: Version, Disposition: "review_only",
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		Incarnation: "33333333-3333-4333-8333-333333333333", AttemptID: "44444444-4444-4444-8444-444444444444",
		ManifestDigest: strings.Repeat("a", 64), PolicyDigest: strings.Repeat("b", 64), ProfileDigest: strings.Repeat("c", 64),
		Peer:        PeerIdentity{ID: "synthetic-peer", HelperDigest: strings.Repeat("d", 64)},
		Root:        destination.RootRef{Path: "/synthetic/remote", Identity: "0:1:2"},
		Source:      payload.RootRef{Path: private("retained"), Identity: strings.Repeat("e", 64)},
		JournalRoot: private("journal"), LocalRoots: []string{private("operational"), filepath.Join(base, "not-created", "local")},
		ExecutionQualification: "blocked_native_qualification"}
	plan.Capabilities = helper.Capabilities{Commands: []string{"capabilities", "verify-stream", "inspect-root", "receive"},
		TransferVersion: transfer.Version, ManifestContract: handoff.Contract, VerificationContract: transfer.VerificationContract,
		ActualEOFRequired: true, DestinationReceive: true, MaxManifestBytes: handoff.MaxManifestBytes, MaxFiles: handoff.MaxFiles,
		MaxFileBytes: handoff.MaxFileBytes, MaxTotalBytes: handoff.MaxTotalBytes, MaxResponseBytes: helper.MaxResponseBytes,
		AttemptSeconds: int(AttemptTimeout.Seconds()), OS: "linux", Arch: "amd64", ReceiveContract: helper.ReceiveContract,
		ReceiveQualification: "synthetic_only_native_pending", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	plan.Inspection = helper.RootInspection{Identity: plan.Root.Identity, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	journalDigest(t, &plan)
	return plan
}

func journalDigest(t *testing.T, plan *SendPlan) {
	t.Helper()
	digest, err := PlanDigest(*plan)
	if err != nil {
		t.Fatal(err)
	}
	plan.Digest = digest
}

func journalPath(plan SendPlan) string {
	return filepath.Join(plan.JournalRoot, "operation-"+plan.OperationID)
}

func journalBegin(t *testing.T, plan SendPlan, ops journalIO) *attemptJournal {
	t.Helper()
	j, err := beginJournal(context.Background(), plan, ops)
	if j != nil {
		t.Cleanup(func() { _ = j.Close() })
	}
	if err != nil || j == nil {
		t.Fatal("begin", err)
	}
	return j
}

func journalRetained(t *testing.T, plan SendPlan) {
	t.Helper()
	info, err := os.Lstat(journalPath(plan))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("reservation not retained", err)
	}
	j, err := beginJournal(context.Background(), plan, defaultJournalIO())
	if j != nil {
		_ = j.Close()
		t.Fatal("existing reservation adopted")
	}
	if !errors.Is(err, ErrExisting) {
		t.Fatal("existing reservation not fenced", err)
	}
}

func journalNames(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestJournalAccessTimeIsNotSealedIdentity(t *testing.T) {
	plan := journalFixture(t)
	j := journalBegin(t, plan, defaultJournalIO())
	initial := j.records["intent.json"]
	if _, err := os.ReadFile(filepath.Join(journalPath(plan), "intent.json")); err != nil {
		t.Fatal(err)
	}
	// Model an old atime even on a noatime backing fixture; do not mutate file
	// timestamps with utimens, which would legitimately change ctime as well.
	initial.Atim.Sec--
	j.records["intent.json"] = initial
	if err := j.Record(context.Background(), "receive-started.json", newJournalRecord(plan, "receive-started")); err != nil {
		t.Fatal("read-only access poisoned the journal", err)
	}
	changed := initial
	changed.Ctim.Nsec++
	if sameJournalRecord(initial, changed) {
		t.Fatal("change time drift ignored")
	}
	changed = initial
	changed.Mtim.Nsec++
	if sameJournalRecord(initial, changed) {
		t.Fatal("modification time drift ignored")
	}
}

func TestJournalDurabilityOrderAndFixedRecords(t *testing.T) {
	plan := journalFixture(t)
	// A remote spelling equal to a local path is not a physical exclusion.
	plan.Root.Path = plan.JournalRoot
	journalDigest(t, &plan)
	var events []string
	ops := defaultJournalIO()
	ops.write = func(f *os.File, data []byte) (int, error) {
		events = append(events, "write:"+f.Name())
		return f.Write(data)
	}
	ops.sync = func(f *os.File) error {
		events = append(events, "sync:"+f.Name())
		return f.Sync()
	}
	ops.close = func(f *os.File) error {
		events = append(events, "close:"+f.Name())
		return f.Close()
	}
	j := journalBegin(t, plan, ops)
	for _, phase := range []string{"receive-started", "result"} {
		record := newJournalRecord(plan, phase)
		if phase == "result" {
			record.Disposition, record.Reply = "unknown", "unconfirmed"
		}
		if err := j.Record(context.Background(), phase+".json", record); err != nil {
			t.Fatal(err)
		}
	}
	var want []string
	for _, name := range []string{"intent.json", "receive-started.json", "result.json"} {
		want = append(want, "write:"+name, "sync:"+name, "close:"+name, "sync:journal-fence", "sync:operation-root")
		data, err := os.ReadFile(filepath.Join(journalPath(plan), name))
		if err != nil || len(data) > MaxJournalBytes || strings.Contains(string(data), plan.JournalRoot) || strings.Contains(string(data), plan.Source.Path) {
			t.Fatal("record leaked paths or exceeded bound", err)
		}
		var record journalRecord
		if err := json.Unmarshal(data, &record); err != nil || !j.validRecord(name, record) {
			t.Fatal("invalid persisted record", err)
		}
		state, err := journalNamed(j.fence, name)
		if err != nil || !journalPrivate(state, false, j.rootID.dev) {
			t.Fatal("unsafe control record", err)
		}
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("durability order\ngot  %v\nwant %v", events, want)
	}
	if got := journalNames(t, journalPath(plan)); !reflect.DeepEqual(got, []string{"intent.json", "receive-started.json", "result.json"}) {
		t.Fatal(got)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	closedEvents := len(events)
	if err := j.Close(); err != nil || len(events) != closedEvents {
		t.Fatal("close was not idempotent", err)
	}
	journalRetained(t, plan)
}

func TestJournalExistingAnyObjectOperationOnly(t *testing.T) {
	for _, kind := range []string{"directory", "regular", "symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			plan := journalFixture(t)
			name := journalPath(plan)
			var err error
			switch kind {
			case "directory":
				err = os.Mkdir(name, 0000)
				t.Cleanup(func() { _ = os.Chmod(name, 0700) })
			case "regular":
				err = os.WriteFile(name, []byte("apparently successful is irrelevant"), 0600)
			case "symlink":
				err = os.Symlink("absent", name)
			case "fifo":
				err = unix.Mkfifo(name, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			plan.AttemptID = "55555555-5555-4555-8555-555555555555"
			plan.WorkspaceID = "66666666-6666-4666-8666-666666666666"
			plan.Peer.HelperDigest = strings.Repeat("f", 64)
			plan.Root.Identity = "0:2:3"
			plan.Inspection.Identity = plan.Root.Identity
			journalDigest(t, &plan)
			var writes int
			ops := defaultJournalIO()
			ops.write = func(*os.File, []byte) (int, error) { writes++; return 0, ErrJournal }
			j, err := beginJournal(context.Background(), plan, ops)
			if j != nil {
				_ = j.Close()
			}
			if j != nil || !errors.Is(err, ErrExisting) || writes != 0 {
				t.Fatal("existing object adopted or touched", err, writes)
			}
		})
	}
}

func TestJournalRetentionBound(t *testing.T) {
	for _, count := range []int{MaxJournalFences - 1, MaxJournalFences, MaxJournalFences + 1} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			plan := journalFixture(t)
			for i := 0; i < count; i++ {
				if err := os.WriteFile(filepath.Join(plan.JournalRoot, fmt.Sprintf("unknown-%03d", i)), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			j, err := beginJournal(context.Background(), plan, defaultJournalIO())
			if j != nil {
				t.Cleanup(func() { _ = j.Close() })
			}
			want := count
			if count < MaxJournalFences {
				want++
				if err != nil || j == nil {
					t.Fatal("last available fence refused", err)
				}
			} else if err == nil || j != nil {
				t.Fatal("full root accepted", err)
			}
			if got := len(journalNames(t, plan.JournalRoot)); got != want {
				t.Fatal("unknown entries changed", got, want)
			}
		})
	}
}

func TestJournalUnsafeRootsRefusedBeforeReservation(t *testing.T) {
	for _, kind := range []string{"public", "special-mode", "missing", "root-file", "root-symlink", "ancestor-symlink", "source-symlink", "source-equal", "source-parent", "source-child", "local-equal", "local-parent", "local-missing-child", "local-symlink", "bad-key", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			plan := journalFixture(t)
			original := plan.JournalRoot
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "public":
				if err := os.Chmod(original, 0755); err != nil {
					t.Fatal(err)
				}
			case "special-mode":
				if err := os.Chmod(original, os.ModeSticky|0700); err != nil {
					t.Fatal(err)
				}
			case "missing":
				plan.JournalRoot = filepath.Join(original, "missing")
			case "root-file":
				plan.JournalRoot = filepath.Join(original, "not-directory")
				if err := os.WriteFile(plan.JournalRoot, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "root-symlink":
				plan.JournalRoot = original + "-alias"
				if err := os.Symlink(original, plan.JournalRoot); err != nil {
					t.Fatal(err)
				}
			case "ancestor-symlink":
				alias := filepath.Join(filepath.Dir(original), "alias")
				if err := os.Symlink(filepath.Dir(original), alias); err != nil {
					t.Fatal(err)
				}
				plan.JournalRoot = filepath.Join(alias, "journal")
			case "source-symlink":
				alias := plan.Source.Path + "-alias"
				if err := os.Symlink(plan.Source.Path, alias); err != nil {
					t.Fatal(err)
				}
				plan.Source.Path = alias
			case "source-equal":
				plan.Source.Path = original
			case "source-parent":
				plan.Source.Path = filepath.Dir(original)
			case "source-child":
				plan.Source.Path = filepath.Join(original, "retained-child")
				if err := os.Mkdir(plan.Source.Path, 0700); err != nil {
					t.Fatal(err)
				}
			case "local-equal":
				plan.LocalRoots = []string{original}
			case "local-parent":
				plan.LocalRoots = []string{filepath.Dir(original)}
			case "local-missing-child":
				plan.LocalRoots = []string{filepath.Join(original, "missing", "local")}
			case "local-symlink":
				alias := filepath.Join(filepath.Dir(original), "local-alias")
				if err := os.Symlink(plan.LocalRoots[0], alias); err != nil {
					t.Fatal(err)
				}
				plan.LocalRoots = []string{filepath.Join(alias, "not-created")}
			case "bad-key":
				plan.OperationID = "../escape"
			case "canceled":
				cancel()
			}
			if kind != "bad-key" {
				journalDigest(t, &plan)
			}
			before := journalNames(t, original)
			j, err := beginJournal(ctx, plan, defaultJournalIO())
			if j != nil {
				_ = j.Close()
			}
			if err == nil || j != nil {
				t.Fatal("unsafe root reserved", err)
			}
			if after := journalNames(t, original); !reflect.DeepEqual(before, after) {
				t.Fatal("refusal changed root", before, after)
			}
		})
	}
}

func TestJournalRecordValidationAndNoOverwrite(t *testing.T) {
	plan := journalFixture(t)
	j := journalBegin(t, plan, defaultJournalIO())
	for _, kind := range []string{"name", "phase", "operation", "attempt", "workspace", "digest", "oversize", "raw-reply", "receipt", "exit"} {
		t.Run(kind, func(t *testing.T) {
			record := newJournalRecord(plan, "result")
			name := "result.json"
			switch kind {
			case "name":
				name = "../result.json"
			case "phase":
				record.Phase = "intent"
			case "operation":
				record.OperationID = plan.AttemptID
			case "attempt":
				record.AttemptID = plan.OperationID
			case "workspace":
				record.WorkspaceID = plan.Incarnation
			case "digest":
				record.PlanDigest = strings.Repeat("f", 64)
			case "oversize":
				record.Sender = strings.Repeat("a", MaxJournalBytes+1)
			case "raw-reply":
				record.Reply = "raw reply /private/path\n"
			case "receipt":
				record.Receipt = &destination.WorkspaceReceipt{Contract: strings.Repeat("x", MaxJournalBytes+1)}
			case "exit":
				record.Process = helper.ProcessExit{Code: 1}
			}
			if err := j.Record(context.Background(), name, record); !errors.Is(err, ErrJournal) {
				t.Fatal(err)
			}
			if got := journalNames(t, journalPath(plan)); !reflect.DeepEqual(got, []string{"intent.json"}) {
				t.Fatal(got)
			}
		})
	}
	if err := j.Record(context.Background(), "intent.json", newJournalRecord(plan, "intent")); !errors.Is(err, ErrExisting) {
		t.Fatal("record overwritten", err)
	}
	if err := j.Record(context.Background(), "result.json", newJournalRecord(plan, "result")); err != nil {
		t.Fatal(err)
	}
	journalRetained(t, plan)
}

func TestJournalFaultsKeepReservationAndCloseAll(t *testing.T) {
	fault := errors.New("injected journal fault")
	for _, kind := range []string{"write", "short-write", "file-sync", "file-close", "fence-sync", "root-sync", "fence-close", "root-close"} {
		t.Run(kind, func(t *testing.T) {
			plan := journalFixture(t)
			ops := defaultJournalIO()
			opened := make(map[*os.File]bool)
			closed := make(map[*os.File]int)
			ops.write = func(f *os.File, data []byte) (int, error) {
				opened[f] = true
				if kind == "write" {
					return 0, fault
				}
				if kind == "short-write" {
					return f.Write(data[:len(data)-1])
				}
				return f.Write(data)
			}
			ops.sync = func(f *os.File) error {
				opened[f] = true
				if kind == "file-sync" && f.Name() == "intent.json" || kind == "fence-sync" && f.Name() == "journal-fence" || kind == "root-sync" && f.Name() == "operation-root" {
					return fault
				}
				return f.Sync()
			}
			ops.close = func(f *os.File) error {
				closed[f]++
				err := f.Close()
				if kind == "file-close" && f.Name() == "intent.json" || kind == "fence-close" && f.Name() == "journal-fence" || kind == "root-close" && f.Name() == "operation-root" {
					return errors.Join(err, fault)
				}
				return err
			}
			j, beginErr := beginJournal(context.Background(), plan, ops)
			if j == nil {
				t.Fatal("created reservation lost its owner", beginErr)
			}
			t.Cleanup(func() { _ = j.Close() })
			closeFault := kind == "fence-close" || kind == "root-close"
			if closeFault && beginErr != nil || !closeFault && !errors.Is(beginErr, ErrJournal) {
				t.Fatal("unexpected begin accounting", beginErr)
			}
			closeErr := j.Close()
			if closeFault && (!errors.Is(closeErr, fault) || !errors.Is(closeErr, ErrJournal)) {
				t.Fatal("close error lost", closeErr)
			}
			for f := range opened {
				if closed[f] != 1 {
					t.Fatal("handle not closed exactly once", f.Name(), closed[f])
				}
			}
			for _, n := range closed {
				if n != 1 {
					t.Fatal("handle close retried", n)
				}
			}
			if len(closed) != 3 {
				t.Fatal("not all owned handles closed", len(closed))
			}
			if !reflect.DeepEqual(journalNames(t, journalPath(plan)), []string{"intent.json"}) {
				t.Fatal("failure produced a success result")
			}
			if err := j.Record(context.Background(), "result.json", newJournalRecord(plan, "result")); !errors.Is(err, ErrJournal) {
				t.Fatal("closed/failed handle reused", err)
			}
			journalRetained(t, plan)
		})
	}
}

func TestJournalReplacementAndCancellation(t *testing.T) {
	for _, kind := range []string{"root-descriptor", "fence-descriptor", "root-name", "fence-name", "record-name", "record-hardlink", "root-mode", "fence-mode", "canceled", "cancel-during-write", "replace-during-sync"} {
		t.Run(kind, func(t *testing.T) {
			plan := journalFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := defaultJournalIO()
			active := false
			ops.write = func(f *os.File, data []byte) (int, error) {
				n, err := f.Write(data)
				if active && kind == "cancel-during-write" {
					cancel()
				}
				return n, err
			}
			ops.sync = func(f *os.File) error {
				err := f.Sync()
				if active && kind == "replace-during-sync" && f.Name() == "journal-fence" {
					if err := os.Rename(journalPath(plan), journalPath(plan)+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(journalPath(plan), 0700); err != nil {
						t.Fatal(err)
					}
				}
				return err
			}
			j := journalBegin(t, plan, ops)
			active = true
			switch kind {
			case "root-descriptor", "fence-descriptor":
				f := j.root
				if kind == "fence-descriptor" {
					f = j.fence
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			case "root-name":
				if err := os.Rename(plan.JournalRoot, plan.JournalRoot+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(plan.JournalRoot, 0700); err != nil {
					t.Fatal(err)
				}
			case "fence-name":
				if err := os.Rename(journalPath(plan), journalPath(plan)+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(journalPath(plan), 0700); err != nil {
					t.Fatal(err)
				}
			case "record-name":
				name := filepath.Join(journalPath(plan), "intent.json")
				if err := os.Rename(name, name+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
			case "record-hardlink":
				if err := os.Link(filepath.Join(journalPath(plan), "intent.json"), filepath.Join(journalPath(plan), "extra-link")); err != nil {
					t.Fatal(err)
				}
			case "root-mode":
				if err := os.Chmod(plan.JournalRoot, 0755); err != nil {
					t.Fatal(err)
				}
			case "fence-mode":
				if err := os.Chmod(journalPath(plan), 0755); err != nil {
					t.Fatal(err)
				}
			case "canceled":
				cancel()
			}
			err := j.Record(ctx, "receive-started.json", newJournalRecord(plan, "receive-started"))
			if !errors.Is(err, ErrJournal) {
				t.Fatal("changed/canceled journal accepted", err)
			}
			if (kind == "canceled" || kind == "cancel-during-write") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost", err)
			}
			if err := j.Record(context.Background(), "result.json", newJournalRecord(plan, "result")); !errors.Is(err, ErrJournal) {
				t.Fatal("failed journal reused", err)
			}
			for _, root := range []string{journalPath(plan), journalPath(plan) + "-retained", filepath.Join(plan.JournalRoot+"-retained", "operation-"+plan.OperationID)} {
				if _, err := os.Lstat(filepath.Join(root, "result.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failure produced result evidence", root, err)
				}
			}
		})
	}
}

func TestJournalUnknownOutcomeDoesNotSynthesizeReceipt(t *testing.T) {
	plan := journalFixture(t)
	j := journalBegin(t, plan, defaultJournalIO())
	if err := j.Record(context.Background(), "receive-started.json", newJournalRecord(plan, "receive-started")); err != nil {
		t.Fatal(err)
	}
	record := newJournalRecord(plan, "result")
	record.Disposition, record.Sender, record.HalfClose, record.Reply = "unknown", "complete", "closed", "unconfirmed"
	record.Process = helper.ProcessExit{Known: true}
	if err := j.Record(context.Background(), "result.json", record); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(journalPath(plan), "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var observed journalRecord
	if err := json.Unmarshal(data, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.Disposition != "unknown" || observed.Receipt != nil {
		t.Fatal("local accounting promoted to observed ACK", observed)
	}
	journalRetained(t, plan)
}

func TestJournalUntrackedRecordIsNeverOverwritten(t *testing.T) {
	for _, kind := range []string{"regular", "directory", "symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			plan := journalFixture(t)
			j := journalBegin(t, plan, defaultJournalIO())
			name := filepath.Join(journalPath(plan), "result.json")
			var err error
			switch kind {
			case "regular":
				err = os.WriteFile(name, []byte("do not adopt or overwrite"), 0600)
			case "directory":
				err = os.Mkdir(name, 0700)
			case "symlink":
				err = os.Symlink("absent", name)
			case "fifo":
				err = unix.Mkfifo(name, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := j.Record(context.Background(), "result.json", newJournalRecord(plan, "result")); !errors.Is(err, ErrExisting) {
				t.Fatal("existing record accepted", err)
			}
			after, err := os.Lstat(name)
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("existing record touched", err)
			}
			journalRetained(t, plan)
		})
	}
}

func TestJournalReceiveStartedFaultNeverGrantsPermission(t *testing.T) {
	fault := errors.New("injected start accounting fault")
	for _, kind := range []string{"write", "file-sync", "file-close", "fence-sync", "root-sync", "replace", "hardlink", "mode"} {
		t.Run(kind, func(t *testing.T) {
			plan := journalFixture(t)
			active := false
			ops := defaultJournalIO()
			ops.write = func(f *os.File, data []byte) (int, error) {
				if active && kind == "write" {
					return 0, fault
				}
				n, err := f.Write(data)
				if active {
					name := filepath.Join(journalPath(plan), "receive-started.json")
					switch kind {
					case "replace":
						if err := os.Rename(name, name+"-retained"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(name, nil, 0600); err != nil {
							t.Fatal(err)
						}
					case "hardlink":
						if err := os.Link(name, name+"-link"); err != nil {
							t.Fatal(err)
						}
					case "mode":
						if err := f.Chmod(0644); err != nil {
							t.Fatal(err)
						}
					}
				}
				return n, err
			}
			ops.sync = func(f *os.File) error {
				if active && (kind == "file-sync" && f.Name() == "receive-started.json" || kind == "fence-sync" && f.Name() == "journal-fence" || kind == "root-sync" && f.Name() == "operation-root") {
					return fault
				}
				return f.Sync()
			}
			ops.close = func(f *os.File) error {
				err := f.Close()
				if active && kind == "file-close" && f.Name() == "receive-started.json" {
					return errors.Join(err, fault)
				}
				return err
			}
			j := journalBegin(t, plan, ops)
			active = true
			if err := j.Record(context.Background(), "receive-started.json", newJournalRecord(plan, "receive-started")); !errors.Is(err, ErrJournal) {
				t.Fatal("start permission granted after fault", err)
			}
			if err := j.Record(context.Background(), "result.json", newJournalRecord(plan, "result")); !errors.Is(err, ErrJournal) {
				t.Fatal("failed start accounting reused", err)
			}
			if _, err := os.Lstat(filepath.Join(journalPath(plan), "result.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failure created result evidence", err)
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			journalRetained(t, plan)
		})
	}
}

func TestJournalReceiptIsBoundMetadataNotObservedAck(t *testing.T) {
	plan := journalFixture(t)
	j := journalBegin(t, plan, defaultJournalIO())
	receipt := destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: plan.OperationID, WorkspaceID: plan.WorkspaceID, Incarnation: plan.Incarnation,
		PolicyDigest: plan.PolicyDigest, ManifestDigest: plan.ManifestDigest,
		DestinationPolicyDigest: plan.Capabilities.DestinationPolicyDigest, StagingPolicyDigest: plan.Capabilities.StagingPolicyDigest,
		Files: plan.Files, Bytes: plan.Bytes}
	record := newJournalRecord(plan, "result")
	record.Disposition, record.Reply, record.Receipt = "unknown", "unconfirmed", &receipt
	for _, field := range []string{"Contract", "Disposition", "OperationID", "WorkspaceID", "Incarnation", "PolicyDigest", "ManifestDigest", "DestinationPolicyDigest", "StagingPolicyDigest"} {
		bad := receipt
		reflect.ValueOf(&bad).Elem().FieldByName(field).SetString(strings.Repeat("x", MaxJournalBytes+1))
		record.Receipt = &bad
		if err := j.Record(context.Background(), "result.json", record); !errors.Is(err, ErrJournal) {
			t.Fatal("unbounded receipt field accepted", field, err)
		}
	}
	record.Receipt = &receipt
	if err := j.Record(context.Background(), "result.json", record); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(journalPath(plan), "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var observed journalRecord
	if err := json.Unmarshal(data, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.Receipt == nil || *observed.Receipt != receipt || observed.Disposition != "unknown" || observed.Process.Known {
		t.Fatal("receiver metadata promoted to observed ACK", observed)
	}
	journalRetained(t, plan)
}
