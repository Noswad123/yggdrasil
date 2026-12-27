package start

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRootCodecV1EncodingGolden(t *testing.T) {
	// Captured v1 field order, including the nested lifecycle zero-value encoding.
	const encoded = `{"contract":"ygg.handoff.start-preview.v1","version":1,"disposition":"preview_only","operation_id":"","profile_id":"","profile_revision":0,"profile_digest":"","policy_digest":"","source":{"repo_id":"","source_dir":"","checkout_ref":"","inventory_revision":"","source_head":"","base_commit":"","declared_tree_digest":""},"operation_root":"","remote":{"ssh_host":"","address_family":"","root":""},"worktree_preview":{"version":0,"action":"","operation_id":"","original_intent_digest":"","repo_id":"","source_dir":"","inventory_revision":"","path":"","warnings":null,"digest":""},"declared_files":null,"warnings":null,"digest":""}`
	plan := PreviewPlan{Contract: PreviewContract, Version: Version, Disposition: "preview_only"}
	data, err := json.Marshal(plan)
	if err != nil || string(data) != encoded {
		t.Fatalf("v1 bytes changed: %s %v", data, err)
	}
	const digest = "b04586b73b48d84b9bf780ddc478033d9efe2a2b86fce39c5e522732c33a1221"
	if got, err := planDigest(plan); err != nil || got != digest {
		t.Fatalf("v1 digest changed: %s %v", got, err)
	}
	plan.RootCreation = codecRootEffect()
	plan.RootCreation = nil
	if got, _ := json.Marshal(plan); string(got) != encoded {
		t.Fatal("cleared optional effect changed v1 encoding")
	}
	if Version != 1 || PreviewContract != "ygg.handoff.start-preview.v1" || ProfileContract != "ygg.handoff.profile.v1" {
		t.Fatal("global/profile/v1 contracts changed")
	}
}

func codecRootEffect() *RootCreationEffect {
	return &RootCreationEffect{Contract: RootCreationPlanContract, Disposition: "will_create", OperationRoot: "/fixture/operations",
		Ancestors: []RootDirectoryIdentity{{Path: "/", Device: 1, Inode: 1, UID: 0, Mode: rootDirectoryMode | 0755},
			{Path: "/fixture", Device: 1, Inode: 2, UID: 0, Mode: rootDirectoryMode | 0755}},
		Create: []RootDirectoryCreation{{Path: "/fixture/operations", Mode: 0700}}}
}

func TestRootCodecPreviewVersionsAndClosedShapes(t *testing.T) {
	_, plan, _, _ := localFixture(t, false)
	plan.Contract, plan.Version, plan.RootCreation = PreviewContract, Version, nil
	plan.Digest, _ = planDigest(plan)
	v1 := profileTestJSON(t, plan)
	if got, err := DecodePreview(bytes.NewReader(v1)); err != nil || !reflect.DeepEqual(got, plan) {
		t.Fatalf("historical v1: %v", err)
	}
	explicitNull := append(append([]byte{}, v1[:len(v1)-1]...), []byte(`,"root_creation_effect":null}`)...)
	if _, err := DecodePreview(bytes.NewReader(explicitNull)); err == nil {
		t.Fatal("explicit null v1 effect accepted")
	}
	plan.Contract, plan.Version = PreviewContractV2, PreviewVersionV2
	plan.RootCreation = codecRootEffect()
	plan.OperationRoot = plan.RootCreation.OperationRoot
	plan.Digest, _ = planDigest(plan)
	data := profileTestJSON(t, plan)
	if got, err := DecodePreview(bytes.NewReader(data)); err != nil || !reflect.DeepEqual(got, plan) {
		t.Fatalf("v2 round trip: %v", err)
	}
	for _, wrapped := range []bool{false, true} {
		var root map[string]any
		if err := json.Unmarshal(data, &root); err != nil {
			t.Fatal(err)
		}
		check := func(t *testing.T) {
			t.Helper()
			// Rehash mutations so rejection does not merely depend on a stale digest.
			var changed PreviewPlan
			if err := json.Unmarshal(profileTestJSON(t, root), &changed); err == nil {
				root["digest"], _ = planDigest(changed)
			}
			var value any = root
			if wrapped {
				value = map[string]any{"contract": "ygg.handoff.cli.v1", "version": 1, "disposition": "preview_only", "warning": "review only", "plan": root, "error": nil}
			}
			if _, err := DecodePreview(bytes.NewReader(profileTestJSON(t, value))); err == nil {
				t.Fatal("incomplete or unknown v2 shape accepted")
			}
		}
		var walk func(map[string]any, string)
		walk = func(object map[string]any, prefix string) {
			for key, original := range object {
				for _, kind := range []string{"missing", "null", "unknown"} {
					t.Run(prefix+key+"/"+kind+map[bool]string{false: "/plain", true: "/cli"}[wrapped], func(t *testing.T) {
						switch kind {
						case "missing":
							delete(object, key)
						case "null":
							object[key] = nil
						case "unknown":
							object["unknown_field"] = 0
						}
						check(t)
						delete(object, "unknown_field")
						object[key] = original
					})
				}
				if array, ok := original.([]any); ok {
					for _, entry := range array {
						if nested, ok := entry.(map[string]any); ok {
							walk(nested, prefix+key+"/")
						}
					}
				}
			}
		}
		walk(root["root_creation_effect"].(map[string]any), "effect/")
		for _, kind := range []string{"missing effect", "null effect", "v1 version", "v1 contract"} {
			t.Run(kind, func(t *testing.T) {
				copyRoot := make(map[string]any, len(root))
				for key, value := range root {
					copyRoot[key] = value
				}
				switch kind {
				case "missing effect":
					delete(root, "root_creation_effect")
				case "null effect":
					root["root_creation_effect"] = nil
				case "v1 version":
					root["version"] = 1
				case "v1 contract":
					root["contract"] = PreviewContract
				}
				check(t)
				root = copyRoot
			})
		}
	}
}

func TestRootCodecHistoricalReadyAndReports(t *testing.T) {
	const historical = `{"contract":"ygg.handoff.cli.v1","version":1,"disposition":"local_ready","warning":"local only","plan":null,"local_start":{"contract":"ygg.handoff.local-start.v1","disposition":"local_ready","operation_id":"12345678-1234-4234-8234-123456789abc","operation_path":"/fixture/operations/12345678-1234-4234-8234-123456789abc","worktree_path":"/fixture/worktrees/handoff-12345678-1234-4234-8234-123456789abc","git":"succeeded","payload":"succeeded","lifecycle_historical":false,"lifecycle_disposition":"succeeded","payload_receipt":{"contract":"ygg.handoff.payload.v1","operation_id":"12345678-1234-4234-8234-123456789abc","directory":"/fixture/operations/12345678-1234-4234-8234-123456789abc/payload","manifest_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","files":2,"bytes":0}},"error":null}`
	r, err := DecodeLocalReady(strings.NewReader(historical))
	if err != nil || r.RootCreation != nil || r.OperationReservation != "" || ValidateLocalReady(testProfile(), r.OperationID, r) != nil {
		t.Fatalf("historical success rejected: %+v %v", r, err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(historical), &envelope); err != nil {
		t.Fatal(err)
	}
	if got := profileTestJSON(t, r); !bytes.Equal(got, envelope["local_start"]) {
		t.Fatal("historical local result bytes changed")
	}
	effect := codecRootEffect()
	plan := PreviewPlan{RootCreation: effect}
	if validateRetainedRootReport(plan) == nil {
		t.Fatal("v2 intent accepted without acknowledged report")
	}
	if validateRetainedRootReport(PreviewPlan{}) != nil {
		t.Fatal("historical intent required new report")
	}
	for _, state := range []string{"created", "existing_private"} {
		r := r
		r.OperationReservation = "created"
		r.RootCreation = &RootCreationResult{Contract: RootCreationResultContract, Disposition: state, Created: []string{}}
		if state == "created" {
			r.RootCreation.Created = []string{effect.OperationRoot}
		}
		if !readySuccess(r) || ValidateLocalReady(testProfile(), r.OperationID, r) != nil {
			t.Fatalf("valid success shape rejected: %+v", r)
		}
		if state == "created" && validateRetainedRootReport(plan, r.RootCreation) != nil {
			t.Fatal("matching v2 report rejected")
		}
		if state == "existing_private" {
			if validateRetainedRootReport(plan, r.RootCreation) == nil {
				t.Fatal("mismatched historical effect accepted")
			}
			existing := codecRootEffect()
			existing.Disposition = "existing_private"
			existing.Ancestors = append(existing.Ancestors, RootDirectoryIdentity{Path: existing.OperationRoot, Device: 1, Inode: 3, Mode: rootDirectoryMode | 0700})
			existing.Create = []RootDirectoryCreation{}
			if validateRetainedRootReport(PreviewPlan{RootCreation: existing}, r.RootCreation) != nil {
				t.Fatal("matching existing-private report rejected")
			}
		}
		if validateRetainedRootReport(PreviewPlan{}, r.RootCreation) == nil {
			t.Fatal("v1 intent accepted fabricated new report")
		}
	}
	for name, mutate := range map[string]func(*LocalResult){
		"unknown":            func(r *LocalResult) { r.RootCreation.Disposition = "unknown" },
		"partial":            func(r *LocalResult) { r.RootCreation.Disposition = "partial" },
		"contract":           func(r *LocalResult) { r.RootCreation.Contract = "other" },
		"null created":       func(r *LocalResult) { r.RootCreation.Created = nil },
		"empty created":      func(r *LocalResult) { r.RootCreation.Created = []string{} },
		"attempted":          func(r *LocalResult) { r.RootCreation.AttemptedPath = effect.OperationRoot },
		"reservation":        func(r *LocalResult) { r.OperationReservation = "" },
		"orphan reservation": func(r *LocalResult) { r.RootCreation = nil },
		"arbitrary path":     func(r *LocalResult) { r.RootCreation.Created = []string{"/other"} },
		"gap":                func(r *LocalResult) { r.RootCreation.Created = []string{"/unrelated", effect.OperationRoot} },
		"traversal": func(r *LocalResult) {
			r.RootCreation.Created = []string{filepath.Join(effect.OperationRoot, "..") + "/../other"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := r
			bad.RootCreation = &RootCreationResult{Contract: RootCreationResultContract, Disposition: "created", Created: []string{effect.OperationRoot}}
			bad.OperationReservation = "created"
			mutate(&bad)
			if ValidateLocalReady(testProfile(), bad.OperationID, bad) == nil {
				t.Fatal("invalid success report accepted")
			}
		})
	}
	valid := r
	valid.RootCreation = &RootCreationResult{Contract: RootCreationResultContract, Disposition: "created", Created: []string{effect.OperationRoot}}
	valid.OperationReservation = "created"
	envelope["local_start"] = profileTestJSON(t, valid)
	if _, err := DecodeLocalReady(bytes.NewReader(profileTestJSON(t, envelope))); err != nil {
		t.Fatalf("new successful result rejected: %v", err)
	}
	for name, replace := range map[string][2]string{
		"missing created":          {`,"created":["/fixture/operations"]`, ``},
		"null created":             {`"created":["/fixture/operations"]`, `"created":null`},
		"null report":              {string(profileTestJSON(t, valid.RootCreation)), `null`},
		"missing reservation":      {`,"operation_reservation":"created"`, ``},
		"unknown field":            {`"created":["/fixture/operations"]`, `"created":["/fixture/operations"],"unknown":0`},
		"empty optional attempted": {`"created":["/fixture/operations"]`, `"created":["/fixture/operations"],"attempted_path":""`},
	} {
		t.Run(name, func(t *testing.T) {
			data := bytes.Replace(profileTestJSON(t, envelope), []byte(replace[0]), []byte(replace[1]), 1)
			if _, err := DecodeLocalReady(bytes.NewReader(data)); err == nil {
				t.Fatal("noncanonical successful root report accepted")
			}
		})
	}
}
