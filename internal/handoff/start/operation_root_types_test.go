package start

import (
	"encoding/json"
	"strings"
	"testing"
)

func rootTestEffect() *RootCreationEffect {
	return &RootCreationEffect{Contract: RootCreationPlanContract, Disposition: "will_create", OperationRoot: "/home/owner/operations", Ancestors: []RootDirectoryIdentity{
		{Path: "/", Device: 1, Inode: 1, UID: 0, Mode: rootDirectoryMode | 0755},
		{Path: "/home", Device: 1, Inode: 2, UID: 0, Mode: rootDirectoryMode | 0755},
		{Path: "/home/owner", Device: 2, Inode: 3, UID: 1000, Mode: rootDirectoryMode | 0755},
	}, Create: []RootDirectoryCreation{{Path: "/home/owner/operations", Mode: 0700}}}
}

func TestOperationRootEffectStructure(t *testing.T) {
	e := rootTestEffect()
	if err := e.Validate(e.OperationRoot); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*RootCreationEffect){
		"contract":          func(e *RootCreationEffect) { e.Contract = "other" },
		"order":             func(e *RootCreationEffect) { e.Ancestors[0], e.Ancestors[1] = e.Ancestors[1], e.Ancestors[0] },
		"gap":               func(e *RootCreationEffect) { e.Ancestors = e.Ancestors[:2] },
		"suffix":            func(e *RootCreationEffect) { e.Create[0].Path = "/home/owner/other" },
		"create_mode":       func(e *RootCreationEffect) { e.Create[0].Mode = 0755 },
		"special_mode":      func(e *RootCreationEffect) { e.Ancestors[1].Mode |= 01000 },
		"shared":            func(e *RootCreationEffect) { e.Ancestors[1].Mode |= 0020 },
		"inode":             func(e *RootCreationEffect) { e.Ancestors[0].Inode = 0 },
		"anchor_unwritable": func(e *RootCreationEffect) { e.Ancestors[2].Mode = rootDirectoryMode | 0500 },
		"null_create":       func(e *RootCreationEffect) { e.Create = nil },
		"wrong_disposition": func(e *RootCreationEffect) { e.Disposition = "unknown" },
	} {
		t.Run(name, func(t *testing.T) {
			e := rootTestEffect()
			mutate(e)
			if e.Validate(e.OperationRoot) == nil {
				t.Fatal("accepted invalid effect")
			}
		})
	}
	data, err := json.Marshal(e)
	if err != nil || strings.Contains(string(data), "timestamp") || strings.Contains(string(data), "capacity") {
		t.Fatalf("unstable fields: %s %v", data, err)
	}
	if _, err := rootPaths("/" + strings.Repeat("a/", 64) + "a"); err == nil {
		t.Fatal("accepted >64 components")
	}
}

func TestOperationRootResultStructure(t *testing.T) {
	e := rootTestEffect()
	for _, tc := range []struct {
		r              RootCreationResult
		success, valid bool
	}{
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "created", Created: []string{e.OperationRoot}}, true, true},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "partial", Created: []string{}, AttemptedPath: e.OperationRoot}, false, true},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "partial", Created: []string{}, AttemptedPath: e.OperationRoot}, true, false},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "unknown", Created: []string{e.OperationRoot}, AttemptedPath: e.OperationRoot}, false, true},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "unknown", Created: []string{e.OperationRoot}}, true, false},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "created", Created: nil}, false, false},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "created", Created: []string{"/other"}}, false, false},
		{RootCreationResult{Contract: RootCreationResultContract, Disposition: "existing_private", Created: []string{}}, true, false},
	} {
		if got := tc.r.Validate(e, tc.success) == nil; got != tc.valid {
			t.Errorf("%+v success=%v valid=%v", tc.r, tc.success, got)
		}
	}
}
