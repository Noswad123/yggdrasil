package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/collect"
)

func TestHandoffApplyLoadPlanExternalPhysicalNoFollow(t *testing.T) {
	args, in, _ := handoffApplyTestFiles(t, false)
	p := handoffApplyTestPlan(t, in)
	base := filepath.Dir(args[2])
	name := filepath.Join(base, "plan.json")
	if err := os.WriteFile(name, handoffLocalTestJSON(t, p), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := collect.LoadApplyPlan(name, in)
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("plain external plan: %v", err)
	}
	for _, root := range []string{in.Profile.SourceDir, in.Profile.WorktreeParent, in.Profile.OperationRoot, in.Profile.LifecycleStateRoot, in.Profile.LifecycleDataRoot, in.RecoveryRoot} {
		if _, err := collect.LoadApplyPlan(filepath.Join(root, "plan.json"), in); !errors.Is(err, collect.ErrFile) {
			t.Fatalf("plan under protected root admitted: %s: %v", root, err)
		}
	}
	alias := filepath.Join(base, "plan-alias.json")
	if err := os.Symlink(name, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := collect.LoadApplyPlan(alias, in); !errors.Is(err, collect.ErrFile) {
		t.Fatalf("symlink plan admitted: %v", err)
	}
	link := filepath.Join(base, "plan-hardlink.json")
	if err := os.Link(name, link); err != nil {
		t.Fatal(err)
	}
	if _, err := collect.LoadApplyPlan(link, in); !errors.Is(err, collect.ErrFile) {
		t.Fatalf("multiply-linked plan admitted: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := collect.LoadApplyPlan(name, in); !errors.Is(err, collect.ErrFile) {
		t.Fatalf("writable plan admitted: %v", err)
	}
	if err := os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
	// An aliased ancestor invalidates even absent protected roots. The link is
	// external fixture metadata; no source/lifecycle/recovery directory is made.
	directoryAlias := filepath.Join(base, "directory-alias")
	if err := os.Symlink(base, directoryAlias); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"source", "operation", "state", "data", "recovery"} {
		current := in
		switch field {
		case "source":
			current.Profile.SourceDir = filepath.Join(directoryAlias, "source")
		case "operation":
			current.Profile.OperationRoot = filepath.Join(directoryAlias, "operations")
			current.LocalReady.OperationPath = filepath.Join(current.Profile.OperationRoot, current.OperationID)
			receipt := *current.LocalReady.PayloadReceipt
			receipt.Directory = filepath.Join(current.LocalReady.OperationPath, "payload")
			current.LocalReady.PayloadReceipt = &receipt
		case "state":
			current.Profile.LifecycleStateRoot = filepath.Join(directoryAlias, "state")
		case "data":
			current.Profile.LifecycleDataRoot = filepath.Join(directoryAlias, "data")
		case "recovery":
			current.RecoveryRoot = filepath.Join(directoryAlias, "absent-recovery")
			receipt := *current.CollectResult.Recovery
			receipt.Directory = filepath.Join(current.RecoveryRoot, "collect-"+current.CaptureID)
			current.CollectResult.Recovery = &receipt
		}
		if err := collect.ValidateApplyInputs(current); err != nil {
			t.Fatalf("%s alias fixture invalid before physical check: %v", field, err)
		}
		if _, err := collect.LoadApplyPlan(name, current); !errors.Is(err, collect.ErrFile) {
			t.Fatalf("%s physical alias admitted: %v", field, err)
		}
	}
	handoffApplyTestAbsentRoots(t, in)
}

func TestHandoffApplyProductionLoaderClosedObservedDocuments(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, kind := range []string{"nullable-rows", "nil-report", "old-start-unknown", "old-start-duplicate", "old-start-not-ready", "result-unknown", "result-missing-false", "result-partial", "result-source-applied", "result-plain", "result-symlink", "policy-writable", "oversized-result"} {
			t.Run(fmt.Sprintf("remote=%v/%s", remote, kind), func(t *testing.T) {
				args, in, files := handoffApplyTestFiles(t, remote)
				name, data := args[16], handoffLocalTestJSON(t, files[args[16]])
				switch kind {
				case "nullable-rows":
					if !bytes.Contains(data, []byte(`"baseline":null`)) || !bytes.Contains(data, []byte(`"returned":null`)) {
						t.Fatal("fixture must cover nullable add/delete report rows")
					}
				case "nil-report":
					r := in.CollectResult
					r.Disposition, r.Review = "recovery_verified_local_unknown", nil
					envelope := files[name].(map[string]any)
					envelope["result"], envelope["disposition"] = r, r.Disposition
					envelope["error"] = handoffError{Code: "local_unknown", Message: "observed local review unavailable"}
					data, in.CollectResult = handoffLocalTestJSON(t, envelope), r
				case "old-start-unknown":
					name = args[10]
					data = bytes.Replace(handoffLocalTestJSON(t, files[name]), []byte(`"version":1`), []byte(`"version":1,"extra":0`), 1)
				case "old-start-duplicate":
					name = args[10]
					data = bytes.Replace(handoffLocalTestJSON(t, files[name]), []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)
				case "old-start-not-ready":
					name = args[10]
					data = bytes.ReplaceAll(handoffLocalTestJSON(t, files[name]), []byte(`"local_ready"`), []byte(`"partial"`))
				case "result-unknown":
					data = bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"extra":0`), 1)
				case "result-missing-false":
					data = bytes.Replace(data, []byte(`"source_applied":false,`), nil, 1)
				case "result-partial":
					data = bytes.ReplaceAll(data, []byte(`"recovery_verified_review_clean"`), []byte(`"partial"`))
				case "result-source-applied":
					data = bytes.Replace(data, []byte(`"source_applied":false`), []byte(`"source_applied":true`), 1)
				case "result-plain":
					data = handoffLocalTestJSON(t, in.CollectResult)
				case "result-symlink":
					alias := filepath.Join(filepath.Dir(name), "result-alias.json")
					if err := os.Symlink(name, alias); err != nil {
						t.Fatal(err)
					}
					args[16] = alias
				case "policy-writable":
					if err := os.Chmod(args[12], 0666); err != nil {
						t.Fatal(err)
					}
				case "oversized-result":
					data = bytes.Repeat([]byte(" "), collect.MaxApplyBytes+1)
				}
				if err := os.WriteFile(name, data, 0600); err != nil {
					t.Fatal(err)
				}
				d := handoffApplyTestDeps(t)
				d.load = collect.LoadApplyInputs
				valid, reviews := kind == "nullable-rows" || kind == "nil-report", 0
				if valid {
					d.review = func(_ context.Context, current collect.ApplyInputs, l, r, q bool) (collect.ApplyPlan, error) {
						reviews++
						if !reflect.DeepEqual(current, in) || !l || !r || !q {
							t.Fatal("closed loader changed observed metadata/consent")
						}
						// Missing retained evidence is not replaced with old clean rows.
						return collect.ApplyPlan{}, collect.ErrRecovery
					}
				}
				code, response, output := handoffApplyTestRun(t, args, d)
				if code != 1 || response.Disposition != "refused" || response.Error == nil || response.Plan != nil || response.Result != nil {
					t.Fatalf("document admission: %d %+v", code, response)
				}
				if valid && (reviews != 1 || response.Error.Code != "recovery") {
					t.Fatal("valid nullable evidence failed before read-only review")
				}
				if bytes.Contains(output, []byte(filepath.Dir(args[2]))) {
					t.Fatal("loader leaked raw OS paths/root names")
				}
				handoffApplyTestAbsentRoots(t, in)
			})
		}
	}
}

func TestHandoffApplyProductionExecuteRejectsStaleSavedPlan(t *testing.T) {
	for _, changed := range []string{"policy", "result", "plan"} {
		t.Run(changed, func(t *testing.T) {
			args, in, files := handoffApplyTestFiles(t, false)
			p := handoffApplyTestPlan(t, in)
			switch changed {
			case "policy":
				policy := in.Policy
				policy.Revision++
				files[args[12]] = policy
			case "result":
				r := in.CollectResult
				r.Disposition, r.Review = "recovery_verified_local_unknown", nil
				envelope := files[args[16]].(map[string]any)
				envelope["result"], envelope["disposition"] = r, r.Disposition
				envelope["error"] = handoffError{Code: "local_unknown", Message: "observed unknown review"}
			case "plan":
				p.PolicyDigest = strings.Repeat("0", 64)
				var err error
				p.Digest, err = collect.ApplyPlanDigest(p)
				if err != nil {
					t.Fatal(err)
				}
			}
			for name, value := range files {
				if err := os.WriteFile(name, handoffLocalTestJSON(t, value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			name := filepath.Join(filepath.Dir(args[2]), "stale-plan.json")
			if err := os.WriteFile(name, handoffLocalTestJSON(t, p), 0600); err != nil {
				t.Fatal(err)
			}
			execute := handoffApplyTestExecute(args, p.Digest)
			execute[len(execute)-3] = name
			var out, diagnostic bytes.Buffer
			code := run(append([]string{"handoff"}, execute...), &out, &diagnostic)
			r := handoffApplyTestDecode(t, out.Bytes())
			if code != 1 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "stale" || r.Result == nil || r.Result.Source != "not_attempted" || r.Result.JournalDirectory != "" || r.Plan != nil {
				t.Fatalf("stale saved plan reached qualification/effects: %d %+v", code, r)
			}
			handoffApplyTestAbsentRoots(t, in)
		})
	}
}

func TestHandoffApplyErrorsBoundedAndRedactedAtEveryBoundary(t *testing.T) {
	in := handoffApplyTestInputs(t)
	p := handoffApplyTestPlan(t, in)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{collect.ErrApplyQualification, "qualification_blocked"}, {collect.ErrApplyApproval, "approval"},
		{collect.ErrApplyExisting, "existing_apply"}, {collect.ErrApplyUnknown, "unknown"},
		{collect.ErrApplyJournal, "journal"}, {collect.ErrApplyMetadata, "source_metadata"},
		{collect.ErrStale, "stale"}, {collect.ErrBounds, "bounds"}, {collect.ErrFile, "input_file"},
		{collect.ErrRecovery, "recovery"}, {collect.ErrPolicy, "policy"},
		{context.Canceled, "canceled"}, {context.DeadlineExceeded, "timeout"}, {errors.New("private-OS-message"), "collect"},
	} {
		for _, stage := range []string{"load", "review", "reload", "load-plan", "apply"} {
			t.Run(stage+"/"+tc.code, func(t *testing.T) {
				d := handoffApplyTestInputDeps(t, in)
				private := fmt.Errorf("%s /secret-native-root/owner: %w", in.Profile.OperationRoot, tc.err)
				args, want := handoffApplyTestArgs(), tc.code
				switch stage {
				case "load":
					d.load = func(string, string, string, string, string, string, string, string) (collect.ApplyInputs, error) {
						return in, private
					}
				case "review":
					d.review = func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error) {
						return p, private
					}
				case "reload":
					load, loads := d.load, 0
					d.load = func(p, m, o, c, r, policy, root, result string) (collect.ApplyInputs, error) {
						loads++
						if loads == 2 {
							return in, private
						}
						return load(p, m, o, c, r, policy, root, result)
					}
					d.review = func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error) { return p, nil }
					want = "stale"
				case "load-plan":
					args = handoffApplyTestExecute(args, p.Digest)
					d.loadPlan = func(string, collect.ApplyInputs) (collect.ApplyPlan, error) { return p, private }
				case "apply":
					args = handoffApplyTestExecute(args, p.Digest)
					d.loadPlan = func(string, collect.ApplyInputs) (collect.ApplyPlan, error) { return p, nil }
					d.apply = func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error) {
						return collect.ApplyResult{}, private
					}
				}
				code, r, data := handoffApplyTestRun(t, args, d)
				handoffApplyTestRefused(t, code, r, 1, want)
				for _, secret := range []string{"/not-read", "secret-native-root", "private-OS-message"} {
					if bytes.Contains(data, []byte(secret)) {
						t.Fatalf("private native detail escaped: %q", secret)
					}
				}
			})
		}
	}
}
