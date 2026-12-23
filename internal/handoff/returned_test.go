package handoff

import (
	"errors"
	"strings"
	"testing"
)

func TestReturnedExportUsesCurrentPolicyAndOwnsFiles(t *testing.T) {
	base := Export{Contract: Contract, Version: Version,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: strings.Repeat("d", 64),
		Files: []File{{Path: "one.txt", Size: 1, SHA256: strings.Repeat("a", 64), Mode: Regular}}}
	digest, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	c := Collection{Contract: Contract, Version: Version, OperationID: base.OperationID,
		WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: "44444444-4444-4444-8444-444444444444", BaselineDigest: digest,
		Files:   []File{{Path: "one.txt", Size: 1, SHA256: strings.Repeat("b", 64), Mode: Executable}},
		Changes: []Change{{Path: "one.txt", Action: Modify}}}
	approval := Approval{Approved: true, Digest: strings.Repeat("e", 64), Paths: []string{"one.txt"}}
	m, err := ReturnedExport(base, c, approval)
	if err != nil || m.PolicyDigest != approval.Digest || m.OperationID != base.OperationID || len(m.Files) != 1 || m.Files[0] != c.Files[0] {
		t.Fatalf("returned mapping: %+v %v", m, err)
	}
	m.Files[0].Path = "mutated"
	if c.Files[0].Path != "one.txt" {
		t.Fatal("mapping shared the received inventory slice")
	}
	approval.Paths = []string{}
	if _, err := ReturnedExport(base, c, approval); !errors.Is(err, ErrPolicyRefused) {
		t.Fatal("historical permission adopted despite current revocation", err)
	}
}
