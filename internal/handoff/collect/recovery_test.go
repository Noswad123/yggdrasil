package collect

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func recoveryTestFile(path, data, mode string) handoff.File {
	h := sha256.Sum256([]byte(data))
	return handoff.File{Path: path, Size: int64(len(data)), SHA256: hex.EncodeToString(h[:]), Mode: mode}
}

func recoveryTestSpec(t *testing.T) RecoverySpec {
	t.Helper()
	base := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: strings.Repeat("a", 64),
		Files: []handoff.File{recoveryTestFile("src/app.ts", "old", handoff.Regular),
			recoveryTestFile("src/deleted.py", "gone", handoff.Regular), recoveryTestFile("tools/run.py", "run", handoff.Regular)}}
	digest, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	c := handoff.Collection{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation,
		CaptureID: "44444444-4444-4444-8444-444444444444", BaselineDigest: digest,
		Files: []handoff.File{recoveryTestFile("src/app.ts", "new", handoff.Regular),
			recoveryTestFile("src/new.py", "add", handoff.Regular), recoveryTestFile("tools/run.py", "run", handoff.Executable)},
		Changes: []handoff.Change{{Path: "src/app.ts", Action: handoff.Modify}, {Path: "src/deleted.py", Action: handoff.Delete},
			{Path: "src/new.py", Action: handoff.Add}, {Path: "tools/run.py", Action: handoff.Modify}}}
	return RecoverySpec{Baseline: base, Collection: c, Approval: handoff.Approval{Approved: true, Digest: strings.Repeat("b", 64),
		Paths: []string{"src/app.ts", "src/deleted.py", "src/new.py", "tools/run.py"}}}
}

func TestRecoveryReturnExport(t *testing.T) {
	spec := recoveryTestSpec(t)
	m, err := ReturnExport(spec)
	if err != nil {
		t.Fatal(err)
	}
	if m.PolicyDigest != spec.Approval.Digest || m.PolicyDigest == spec.Baseline.PolicyDigest || !reflect.DeepEqual(m.Files, spec.Collection.Files) {
		t.Fatal("lost current policy or complete returned inventory")
	}
	m.Files[0].Path = "changed"
	if spec.Collection.Files[0].Path != "src/app.ts" {
		t.Fatal("aliased caller inventory")
	}
	before, err := ReturnExport(spec)
	if err != nil {
		t.Fatal(err)
	}
	beforeDigest, err := before.Digest()
	if err != nil {
		t.Fatal(err)
	}
	spec.Approval.Digest = strings.Repeat("d", 64)
	after, err := ReturnExport(spec)
	if err != nil {
		t.Fatal(err)
	}
	afterDigest, err := after.Digest()
	if err != nil || beforeDigest == afterDigest {
		t.Fatal("current ingress policy not bound into returned fingerprint", err)
	}
	for _, mutate := range []func(*RecoverySpec){
		func(s *RecoverySpec) { s.Approval.Approved = false },
		func(s *RecoverySpec) { s.Approval.Paths = []string{} },
		func(s *RecoverySpec) { s.Collection.BaselineDigest = strings.Repeat("c", 64) },
		func(s *RecoverySpec) { s.Collection.Incarnation = s.Collection.CaptureID },
		func(s *RecoverySpec) { s.Collection.Changes = s.Collection.Changes[:1] },
		func(s *RecoverySpec) { s.Collection.Files[0].Size = handoff.MaxFileBytes + 1 },
		func(s *RecoverySpec) { s.Collection.Files[0].Path = "../escape" },
		func(s *RecoverySpec) { s.Collection.Files = make([]handoff.File, handoff.MaxFiles+1) },
	} {
		s := recoveryTestSpec(t)
		mutate(&s)
		if _, err := ReturnExport(s); !errors.Is(err, ErrRecovery) {
			t.Fatalf("invalid input: %v", err)
		}
	}
}

func TestRecoveryEmptyAndUnchanged(t *testing.T) {
	s := recoveryTestSpec(t)
	s.Collection.Files = []handoff.File{}
	s.Collection.Changes = []handoff.Change{}
	for _, f := range s.Baseline.Files {
		s.Collection.Changes = append(s.Collection.Changes, handoff.Change{Path: f.Path, Action: handoff.Delete})
	}
	m, err := ReturnExport(s)
	if err != nil || m.Files == nil || len(m.Files) != 0 {
		t.Fatalf("all-deleted: %+v %v", m, err)
	}
	s.Collection.Files = append([]handoff.File{}, s.Baseline.Files...)
	s.Collection.Changes = []handoff.Change{}
	if _, err := ReturnExport(s); err != nil {
		t.Fatal(err)
	}
}
