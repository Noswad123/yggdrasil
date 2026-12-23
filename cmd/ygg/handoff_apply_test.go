package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/handoff/start"
)

func handoffApplyTestArgs() []string {
	return []string{"apply", "--profile", "/not-read/profile", "--machine", "declared-only.invalid",
		"--operation-id", handoffTestOperationID, "--capture-id", "44444444-4444-4444-8444-444444444444",
		"--local-ready-file", "/not-read/ready", "--policy-file", "/not-read/policy",
		"--recovery-root", "/not-read/recovery", "--collect-result-file", "/not-read/result",
		"--acknowledge-local-ready", "--acknowledge-recovery", "--quiescent"}
}

func handoffApplyTestExecute(args []string, digest string) []string {
	return append(append([]string{}, args...), "--execute", "--plan-file", "/not-read/plan", "--confirm-plan", digest)
}

func handoffApplyTestDeps(t *testing.T) handoffApplyDeps {
	t.Helper()
	return handoffApplyDeps{
		load: func(string, string, string, string, string, string, string, string) (collect.ApplyInputs, error) {
			t.Fatal("unexpected input load")
			return collect.ApplyInputs{}, nil
		},
		review: func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error) {
			t.Fatal("unexpected local review")
			return collect.ApplyPlan{}, nil
		},
		loadPlan: func(string, collect.ApplyInputs) (collect.ApplyPlan, error) {
			t.Fatal("unexpected plan load")
			return collect.ApplyPlan{}, nil
		},
		apply: func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error) {
			t.Fatal("unexpected apply")
			return collect.ApplyResult{}, nil
		},
	}
}

func handoffApplyTestDecode(t *testing.T, data []byte) handoffApplyResponse {
	t.Helper()
	if len(data) == 0 || len(data) > collect.MaxApplyBytes || data[len(data)-1] != '\n' {
		t.Fatal("missing, oversized or unterminated apply JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var r handoffApplyResponse
	if err := d.Decode(&r); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatalf("expected one envelope: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := 7
	if r.Help != "" {
		want++
	} else if _, ok := fields["help"]; ok {
		t.Fatal("empty help polluted saved-plan envelope")
	}
	if len(fields) != want || r.Contract != "ygg.handoff.apply-cli.v1" || r.Version != 1 || r.Warning == "" {
		t.Fatalf("invalid apply envelope: %s", data)
	}
	for _, key := range []string{"contract", "version", "disposition", "warning", "plan", "result", "error"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing %s", key)
		}
	}
	return r
}

func handoffApplyTestRun(t *testing.T, args []string, d handoffApplyDeps) (int, handoffApplyResponse, []byte) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := runHandoffApply(args, &out, &diagnostic, d)
	if diagnostic.Len() != 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostic)
	}
	return code, handoffApplyTestDecode(t, out.Bytes()), out.Bytes()
}

func handoffApplyTestRefused(t *testing.T, code int, r handoffApplyResponse, status int, kind string) {
	t.Helper()
	if code != status || r.Disposition != "refused" || r.Error == nil || r.Error.Code != kind || r.Plan != nil || r.Result != nil || r.Help != "" {
		t.Fatalf("code=%d response=%+v; want %d/%s", code, r, status, kind)
	}
}

func TestHandoffApplyHelpAndMainDispatch(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	for _, help := range []string{"help", "--help", "-h"} {
		code, r, _ := handoffApplyTestRun(t, []string{"apply", help}, handoffApplyTestDeps(t))
		if code != 0 || r.Disposition != "review_only" || r.Help != handoffApplyHelp || r.Warning != handoffApplyReviewWarning || r.Plan != nil || r.Result != nil || r.Error != nil {
			t.Fatalf("help: %d %+v", code, r)
		}
		var out, diagnostic bytes.Buffer
		if code := run([]string{"handoff", "apply", help}, &out, &diagnostic); code != 0 || diagnostic.Len() != 0 || handoffApplyTestDecode(t, out.Bytes()).Help != handoffApplyHelp {
			t.Fatalf("main help entered private storage: %d %s", code, &diagnostic)
		}
	}
	for _, flag := range []string{"--execute-local", "--execute-local=true", "--execute-local=false"} {
		var out, diagnostic bytes.Buffer
		code := run([]string{"handoff", "apply", flag}, &out, &diagnostic)
		handoffApplyTestRefused(t, code, handoffApplyTestDecode(t, out.Bytes()), 2, "usage")
		if diagnostic.Len() != 0 {
			t.Fatal("apply entered old local-execution scan")
		}
	}
	for _, prefix := range [][]string{{"-C", "."}, {"--data-root", "/not-read"}, {"--state-root", "/not-read"}} {
		var out, diagnostic bytes.Buffer
		code := run(append(append([]string{}, prefix...), "handoff", "apply", "help"), &out, &diagnostic)
		var r handoffResponse
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if code != 2 || diagnostic.Len() != 0 || r.Contract != "ygg.handoff.cli.v1" || r.Error == nil || r.Error.Code != "usage" || r.Plan != nil || r.Local != nil {
			t.Fatalf("global override: %d %+v", code, r)
		}
	}
	var out, diagnostic bytes.Buffer
	if code := run([]string{"help"}, &out, &diagnostic); code != 0 || out.String() != usage || diagnostic.Len() != 0 {
		t.Fatal("ordinary main help changed")
	}
}

func TestHandoffApplyStrictConsentBeforeMetadata(t *testing.T) {
	hash := strings.Repeat("a", 64)
	cases := map[string][]string{
		"no-action": nil, "wrong-action": {"start"}, "bare": {"apply"}, "help-extra": {"apply", "help", "extra"},
		"positional": append(handoffApplyTestArgs(), "extra"), "terminator": append(handoffApplyTestArgs(), "--"),
		"bad-bool": append(handoffApplyTestArgs(), "--json=maybe"), "missing-value": append(handoffApplyTestArgs(), "--plan-file"),
	}
	for _, mode := range []string{"review", "execute"} {
		base := handoffApplyTestArgs()
		if mode == "execute" {
			base = handoffApplyTestExecute(base, hash)
		}
		for i := 1; i < len(base); i++ {
			n := 1
			if i <= 15 || base[i] == "--plan-file" || base[i] == "--confirm-plan" {
				n = 2
			}
			name := base[i]
			cases[mode+"/missing/"+name] = append(append([]string{}, base[:i]...), base[i+n:]...)
			bad := append([]string{}, base...)
			if n == 2 {
				bad[i+1] = ""
			} else {
				bad[i] += "=false"
			}
			cases[mode+"/empty-or-false/"+name] = bad
			i += n - 1
		}
	}
	for _, extra := range [][]string{{"--execute=false"}, {"--plan-file", "/not-read/plan"}, {"--confirm-plan", hash}, {"--plan-file", "p", "--confirm-plan", hash}} {
		cases["mixed/"+strings.Join(extra, "=")] = append(handoffApplyTestArgs(), extra...)
	}
	for _, name := range []string{"ssh", "ssh-host", "ssh-path", "options", "env", "command", "backend", "platform", "native-qualified", "qualification", "storage-proof", "metadata-override", "mode-policy", "data-root", "state-root", "C", "load-fn", "apply-fn", "transport-config", "execute-local"} {
		cases["override/"+name] = append(handoffApplyTestArgs(), "--"+name, "private-override")
	}
	for _, index := range []int{6, 8} {
		for _, value := range []string{"not-a-uuid", "12345678-1234-1123-8123-123456789abc", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", handoffTestOperationID} {
			if index == 6 && value == handoffTestOperationID {
				continue
			}
			args := handoffApplyTestArgs()
			args[index] = value
			cases[fmt.Sprintf("uuid/%d/%s", index, value)] = args
		}
	}
	for _, machine := range []string{"", "host name", "user@host", "-oProxyCommand=unsafe", "host;command", "host\nname"} {
		args := handoffApplyTestArgs()
		args[4] = machine
		cases["machine/"+machine] = args
	}
	for _, digest := range []string{"abc", strings.Repeat("A", 64), strings.Repeat("z", 64)} {
		cases["confirm/"+digest] = handoffApplyTestExecute(handoffApplyTestArgs(), digest)
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, r, data := handoffApplyTestRun(t, args, handoffApplyTestDeps(t))
			handoffApplyTestRefused(t, code, r, 2, "usage")
			if bytes.Contains(data, []byte("/not-read")) || bytes.Contains(data, []byte("private-override")) {
				t.Fatal("usage leaked selections")
			}
		})
	}
}

func TestHandoffApplyDuplicateFlagForms(t *testing.T) {
	base := handoffApplyTestExecute(handoffApplyTestArgs(), strings.Repeat("a", 64))
	base = append(base, "--json")
	for i := 1; i < len(base); i++ {
		name, value, n := strings.TrimPrefix(base[i], "--"), "true", 1
		if i <= 15 || name == "plan-file" || name == "confirm-plan" {
			value, n = base[i+1], 2
		}
		forms := [][]string{{"-" + name}, {"--" + name}, {"-" + name + "=" + value}, {"--" + name + "=" + value}}
		if n == 2 {
			forms[0], forms[1] = append(forms[0], value), append(forms[1], value)
		}
		for a, first := range forms {
			for b, second := range forms {
				t.Run(fmt.Sprintf("%s/%d-%d", name, a, b), func(t *testing.T) {
					args := append(append([]string{}, base[:i]...), base[i+n:]...)
					args = append(args, first...)
					args = append(args, second...)
					code, r, _ := handoffApplyTestRun(t, args, handoffApplyTestDeps(t))
					handoffApplyTestRefused(t, code, r, 2, "usage")
				})
			}
		}
		i += n - 1
	}
}

// Pure metadata only: no Git, native roots, retained bodies or source writes.
func handoffApplyTestInputs(t *testing.T) collect.ApplyInputs {
	t.Helper()
	in, _ := handoffCollectTestInputs(t)
	a := collect.ApplyInputs{Profile: in.Profile, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID,
		LocalReady: in.LocalReady, Policy: in.Policy, RecoveryRoot: in.RecoveryRoot, CollectResult: handoffCollectTestResult(t, in)}
	if err := collect.ValidateApplyInputs(a); err != nil {
		t.Fatalf("invalid apply inputs: %v", err)
	}
	return a
}

func handoffApplyTestPlan(t *testing.T, in collect.ApplyInputs) collect.ApplyPlan {
	t.Helper()
	profile, err := in.Profile.Digest()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := in.Policy.Digest(in.Profile)
	if err != nil {
		t.Fatal(err)
	}
	p := collect.ApplyPlan{Contract: collect.ApplyPlanContract, Version: 1, Disposition: "review_only",
		OperationID: in.OperationID, CaptureID: in.CaptureID, ProfileDigest: profile, PolicyDigest: policy,
		LocalReadyDigest:    handoffLocalTestHash(handoffLocalTestJSON(t, in.LocalReady)),
		CollectResultDigest: handoffLocalTestHash(handoffLocalTestJSON(t, in.CollectResult)),
		Recovery:            collect.RecoveryRef{Path: in.CollectResult.Recovery.Directory, Identity: strings.Repeat("a", 64)}, Receipt: *in.CollectResult.Recovery,
		Checkout: start.CheckoutProof{RepoID: "fixture-repo", NamespaceID: "55555555-5555-4555-8555-555555555555",
			CheckoutID: "66666666-6666-4666-8666-666666666666", CheckoutRef: "fixture-checkout", Path: in.LocalReady.WorktreePath, Branch: "fixture-branch", BaseCommit: strings.Repeat("b", 40)},
		Source: capture.RootRef{Path: in.LocalReady.WorktreePath, Identity: "1:2"}, Steps: []collect.ApplyStep{},
		Bindings:    []collect.ApplyBinding{{Path: in.LocalReady.WorktreePath, State: "root", Identity: strings.Repeat("c", 64), Permissions: 0700}},
		Directories: []string{}, JournalDirectory: filepath.Join(in.Profile.OperationRoot, "apply-"+in.OperationID),
		// Fixed v1 contract text from collect/apply_plan.go, not execution authority.
		ModePolicy:             "preserve-private-or-public-class-and-gid;new-files-0600-or-0700;new-directories-0700",
		ExecutionQualification: "blocked_native_qualification",
		Warnings:               []string{"Non-atomic per-file source effects; cooperating writers must remain quiescent. Native source-mutation qualification is pending."}}
	if p.Source.Path == in.Profile.SourceDir || p.Source.Path != p.Checkout.Path {
		t.Fatal("apply fixture must target the exact checkout, not original source")
	}
	for _, row := range in.CollectResult.Review.Rows {
		p.Steps = append(p.Steps, collect.ApplyStep{Path: row.Path, Action: row.Action, Before: row.Baseline, After: row.Returned})
		p.Bindings = append(p.Bindings, collect.ApplyBinding{Path: row.Path, State: row.LocalState, Identity: strings.Repeat("d", 64), Permissions: 0600})
	}
	sort.Slice(p.Bindings, func(i, j int) bool { return p.Bindings[i].Path < p.Bindings[j].Path })
	p.Digest, err = collect.ApplyPlanDigest(p)
	if err != nil {
		t.Fatalf("plan shape: %v", err)
	}
	if err := collect.ValidateApplyPlan(p); err != nil {
		t.Fatalf("full SDK validation: %v", err)
	}
	return p
}

func handoffApplyTestInputDeps(t *testing.T, in collect.ApplyInputs) handoffApplyDeps {
	t.Helper()
	d := handoffApplyTestDeps(t)
	d.load = func(p, m, o, c, r, policy, root, result string) (collect.ApplyInputs, error) {
		args := handoffApplyTestArgs()
		var want []string
		for i := 2; i <= 16; i += 2 {
			want = append(want, args[i])
		}
		if got := []string{p, m, o, c, r, policy, root, result}; !reflect.DeepEqual(got, want) {
			t.Fatalf("eight loader arguments/order changed: %q != %q", got, want)
		}
		var copy collect.ApplyInputs
		if err := json.Unmarshal(handoffLocalTestJSON(t, in), &copy); err != nil {
			t.Fatal(err)
		}
		return copy, nil
	}
	return d
}

func TestHandoffApplyDefaultReviewAndProductionWiring(t *testing.T) {
	d := handoffApplyProduction()
	for name, pair := range map[string][2]any{"load": {d.load, collect.LoadApplyInputs}, "review": {d.review, collect.ReviewApply}, "loadPlan": {d.loadPlan, collect.LoadApplyPlan}, "apply": {d.apply, collect.Apply}} {
		if reflect.ValueOf(pair[0]).Pointer() != reflect.ValueOf(pair[1]).Pointer() {
			t.Fatalf("production %s changed", name)
		}
	}
	in := handoffApplyTestInputs(t)
	p := handoffApplyTestPlan(t, in)
	for _, jsonFlag := range []bool{false, true} {
		d := handoffApplyTestInputDeps(t, in)
		load, loads, reviews := d.load, 0, 0
		d.load = func(p, m, o, c, r, policy, root, result string) (collect.ApplyInputs, error) {
			loads++
			return load(p, m, o, c, r, policy, root, result)
		}
		var captured context.Context
		d.review = func(ctx context.Context, current collect.ApplyInputs, local, recovery, quiet bool) (collect.ApplyPlan, error) {
			captured, reviews = ctx, reviews+1
			handoffSendTestDeadline(t, ctx, 15*time.Minute)
			if loads != 1 || !reflect.DeepEqual(current, in) || !local || !recovery || !quiet {
				t.Fatal("review lost fresh selections/explicit local-read consent")
			}
			return p, nil
		}
		args := handoffApplyTestArgs()
		if jsonFlag {
			args = append(args, "--json")
		}
		code, r, data := handoffApplyTestRun(t, args, d)
		if code != 0 || loads != 2 || reviews != 1 || r.Disposition != "review_only" || r.Warning != handoffApplyReviewWarning || !reflect.DeepEqual(r.Plan, &p) || r.Result != nil || r.Error != nil || captured.Err() != context.Canceled {
			t.Fatalf("default review: code=%d loads=%d reviews=%d %+v", code, loads, reviews, r)
		}
		for _, encoded := range [][]byte{data, handoffLocalTestJSON(t, p)} {
			got, err := collect.DecodeApplyPlan(bytes.NewReader(encoded))
			if err != nil || !reflect.DeepEqual(got, p) {
				t.Fatalf("saved envelope/plain plan not SDK-decodable: %v", err)
			}
		}
	}
}

func TestHandoffApplyFreshBindingsAndExactConfirmation(t *testing.T) {
	in := handoffApplyTestInputs(t)
	p := handoffApplyTestPlan(t, in)
	for _, mode := range []string{"review", "execute"} {
		for _, field := range []string{"profile", "policy", "result", "ready", "recovery-root", "reload-error", "confirmation"} {
			if mode == "review" && field == "confirmation" {
				continue
			}
			t.Run(mode+"/"+field, func(t *testing.T) {
				d := handoffApplyTestInputDeps(t, in)
				load, loads := d.load, 0
				d.load = func(p, m, o, c, r, policy, root, result string) (collect.ApplyInputs, error) {
					loads++
					current, err := load(p, m, o, c, r, policy, root, result)
					if loads == 2 {
						switch field {
						case "profile":
							current.Profile.Revision++
						case "policy":
							current.Policy.Revision++
						case "result":
							current.CollectResult.Recovery.ManifestDigest = strings.Repeat("e", 64)
						case "ready":
							current.LocalReady.PayloadReceipt.Bytes++
						case "recovery-root":
							current.RecoveryRoot += "-changed"
						case "reload-error":
							return current, errors.New("/private/secret-root/reload")
						}
					}
					return current, err
				}
				d.review = func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error) { return p, nil }
				args, want, wantLoads := handoffApplyTestArgs(), "stale", 2
				if mode == "execute" {
					d.review = handoffApplyTestDeps(t).review
					d.loadPlan = func(name string, current collect.ApplyInputs) (collect.ApplyPlan, error) {
						if name != "/not-read/plan" || loads != 1 || !reflect.DeepEqual(current, in) {
							t.Fatal("plan not loaded against first fresh inputs")
						}
						return p, nil
					}
					digest := p.Digest
					if field == "confirmation" {
						digest, want, wantLoads = strings.Repeat("0", 64), "approval", 1
					}
					args = handoffApplyTestExecute(args, digest)
				}
				code, r, data := handoffApplyTestRun(t, args, d)
				handoffApplyTestRefused(t, code, r, 1, want)
				if loads != wantLoads || bytes.Contains(data, []byte("secret-root")) {
					t.Fatal("freshness boundary or error redaction lost")
				}
			})
		}
	}
}

func handoffApplyTestResult(p collect.ApplyPlan) collect.ApplyResult {
	return collect.ApplyResult{Contract: collect.ApplyResultContract, Version: 1, Disposition: "applied", Source: "applied",
		OperationID: p.OperationID, CaptureID: p.CaptureID, Recovery: p.Receipt, JournalDirectory: p.JournalDirectory,
		Paths: []collect.ApplyPathResult{{Path: "deleted.txt", Action: handoff.Delete, State: "applied"},
			{Path: "new.txt", Action: handoff.Add, State: "applied", Stage: ".ygg-apply-fixture-stage"}},
		Directories: []collect.ApplyPathResult{{Path: "nested", Action: "mkdir", State: "applied"}}}
}

func TestHandoffApplyExecuteApprovalAndTruthfulOutcomes(t *testing.T) {
	in := handoffApplyTestInputs(t)
	p := handoffApplyTestPlan(t, in)
	for _, kind := range []string{"applied", "partial", "unknown", "unknown-no-error", "false-applied", "empty", "qualification"} {
		t.Run(kind, func(t *testing.T) {
			d := handoffApplyTestInputDeps(t, in)
			load, loads, calls := d.load, 0, 0
			d.load = func(p, m, o, c, r, policy, root, result string) (collect.ApplyInputs, error) {
				loads++
				return load(p, m, o, c, r, policy, root, result)
			}
			d.loadPlan = func(name string, current collect.ApplyInputs) (collect.ApplyPlan, error) {
				if loads != 1 || name != "/not-read/plan" || !reflect.DeepEqual(current, in) {
					t.Fatal("wrong plan selection/order")
				}
				return p, nil
			}
			result, backendErr := handoffApplyTestResult(p), error(nil)
			switch kind {
			case "partial", "unknown":
				result.Disposition, result.Source, backendErr = kind, kind, collect.ErrApplyUnknown
				result.Paths[1].State = "unknown"
			case "unknown-no-error":
				result.Disposition, result.Source, result.Paths[1].State = "unknown", "unknown", "unknown"
			case "false-applied":
				backendErr = collect.ErrApplyJournal
			case "empty":
				result, backendErr = collect.ApplyResult{}, collect.ErrApplyUnknown
			}
			var captured context.Context
			d.apply = func(ctx context.Context, current collect.ApplyInputs, plan collect.ApplyPlan, approval collect.ApplyApproval) (collect.ApplyResult, error) {
				calls++
				captured = ctx
				handoffSendTestDeadline(t, ctx, 15*time.Minute)
				want := collect.ApplyApproval{Confirmed: true, AcknowledgedLocalReady: true, AcknowledgedRecovery: true, Quiescent: true, PlanDigest: p.Digest}
				if loads != 2 || !reflect.DeepEqual(current, in) || !reflect.DeepEqual(plan, p) || approval != want {
					t.Fatal("apply lost full fresh plan/inputs/exact approval")
				}
				if kind == "qualification" {
					return handoffApplyProduction().apply(ctx, current, plan, approval)
				}
				if backendErr != nil {
					return result, fmt.Errorf("/private/secret-native-root: %w", backendErr)
				}
				return result, nil
			}
			code, r, data := handoffApplyTestRun(t, handoffApplyTestExecute(handoffApplyTestArgs(), p.Digest), d)
			if calls != 1 || captured.Err() != context.Canceled || r.Plan != nil || r.Warning != handoffApplyExecuteWarning || bytes.Contains(data, []byte("secret-native-root")) {
				t.Fatalf("execution boundary: %d %+v calls=%d", code, r, calls)
			}
			if kind == "qualification" {
				if code != 1 || r.Error == nil || r.Error.Code != "qualification_blocked" || r.Disposition != "qualification_blocked" || r.Result == nil || r.Result.Source != "not_attempted" || r.Result.JournalDirectory != "" {
					t.Fatalf("public qualification gate: %d %+v", code, r)
				}
				for _, path := range r.Result.Paths {
					if path.State != "not_attempted" || path.Stage != "" {
						t.Fatal("public gate reported effects")
					}
				}
				return
			}
			if kind == "empty" {
				handoffApplyTestRefused(t, code, r, 1, "unknown")
				return
			}
			wantCode := 1
			if kind == "applied" {
				wantCode = 0
			} else if kind == "false-applied" {
				result.Disposition, result.Source = "unknown", "unknown"
			}
			if code != wantCode || !reflect.DeepEqual(r.Result, &result) || r.Disposition != result.Disposition || (r.Error == nil) != (wantCode == 0) {
				t.Fatalf("completed/unknown paths, stage or evidence lost: %d %+v", code, r)
			}
		})
	}
}

// The existing fixture checks parent-supplied physical, non-/tmp TMPDIR before
// t.TempDir. All documents live outside absent protected roots; no fallback.
func handoffApplyTestFiles(t *testing.T, remote bool) ([]string, collect.ApplyInputs, map[string]any) {
	t.Helper()
	profile, send := handoffSendTestFixture(t)
	in := handoffApplyTestInputs(t)
	p := send.Profile
	p.Policy = in.Profile.Policy
	in.Profile, in.Policy.ProfileID = p, p.ID
	in.LocalReady.OperationPath = filepath.Join(p.OperationRoot, in.OperationID)
	in.LocalReady.WorktreePath = filepath.Join(p.WorktreeParent, "handoff-"+in.OperationID)
	in.LocalReady.PayloadReceipt.Directory = filepath.Join(in.LocalReady.OperationPath, "payload")
	base := filepath.Dir(profile)
	in.RecoveryRoot = filepath.Join(base, "absent-recovery")
	in.CollectResult.Recovery.Directory = filepath.Join(in.RecoveryRoot, "collect-"+in.CaptureID)
	if err := collect.ValidateApplyInputs(in); err != nil {
		t.Fatal(err)
	}
	ready, policy, result := filepath.Join(base, "ready.json"), filepath.Join(base, "policy.json"), filepath.Join(base, "result.json")
	envelope := map[string]any{"contract": "ygg.handoff.collect-cli.v1", "version": 1, "disposition": in.CollectResult.Disposition,
		"warning": "observed fixture evidence only", "preview": nil, "result": in.CollectResult, "error": nil}
	if remote {
		envelope["contract"], envelope["review"] = "ygg.handoff.collect-remote-cli.v1", nil
	}
	files := map[string]any{profile: p, ready: handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "local_ready", Warning: "observed fixture Start", Local: &in.LocalReady}, policy: in.Policy, result: envelope}
	for name, value := range files {
		if err := os.WriteFile(name, handoffLocalTestJSON(t, value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := handoffApplyTestArgs()
	args[2], args[4], args[10], args[12], args[14], args[16] = profile, p.Remote.SSHHost, ready, policy, in.RecoveryRoot, result
	return args, in, files
}

func handoffApplyTestAbsentRoots(t *testing.T, in collect.ApplyInputs) {
	t.Helper()
	for _, root := range []string{in.Profile.SourceDir, in.Profile.WorktreeParent, in.Profile.OperationRoot, in.Profile.LifecycleStateRoot, in.Profile.LifecycleDataRoot, in.RecoveryRoot} {
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatalf("protected root created/required: %s: %v", root, err)
		}
	}
}

func TestHandoffApplyProductionDocumentsCanonicalReload(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, changed := range []string{"whitespace", "profile", "policy", "result"} {
			t.Run(fmt.Sprintf("remote=%v/%s", remote, changed), func(t *testing.T) {
				args, in, files := handoffApplyTestFiles(t, remote)
				handoffApplyTestAbsentRoots(t, in)
				p := handoffApplyTestPlan(t, in)
				d := handoffApplyTestDeps(t)
				d.load = collect.LoadApplyInputs
				reviews := 0
				d.review = func(ctx context.Context, current collect.ApplyInputs, local, recovery, quiet bool) (collect.ApplyPlan, error) {
					reviews++
					handoffSendTestDeadline(t, ctx, 15*time.Minute)
					if !reflect.DeepEqual(current, in) || !local || !recovery || !quiet {
						t.Fatal("production loader changed explicit selections")
					}
					switch changed {
					case "profile":
						v := in.Profile
						v.Revision++
						files[args[2]] = v
					case "policy":
						v := in.Policy
						v.Revision++
						files[args[12]] = v
					case "result":
						v := files[args[16]].(map[string]any)
						r := in.CollectResult
						r.Disposition, r.Review = "recovery_verified_local_unknown", nil
						v["result"], v["disposition"] = r, r.Disposition
						v["error"] = handoffError{Code: "local_unknown", Message: "observed unknown local review"}
					}
					for name, value := range files {
						var object map[string]json.RawMessage
						if err := json.Unmarshal(handoffLocalTestJSON(t, value), &object); err != nil {
							t.Fatal(err)
						}
						// Map encoding also reorders keys, not just whitespace.
						data, err := json.MarshalIndent(object, "", "  ")
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(name, append(data, '\n'), 0600); err != nil {
							t.Fatal(err)
						}
					}
					return p, nil
				}
				code, r, data := handoffApplyTestRun(t, args, d)
				if changed == "whitespace" {
					if code != 0 || r.Error != nil || !reflect.DeepEqual(r.Plan, &p) {
						t.Fatalf("canonical reload: %d %+v", code, r)
					}
					name := filepath.Join(filepath.Dir(args[2]), "apply-plan.json")
					if err := os.WriteFile(name, data, 0600); err != nil {
						t.Fatal(err)
					}
					got, err := collect.LoadApplyPlan(name, in)
					if err != nil || !reflect.DeepEqual(got, p) {
						t.Fatalf("external envelope LoadApplyPlan: %v", err)
					}
				} else {
					handoffApplyTestRefused(t, code, r, 1, "stale")
				}
				if reviews != 1 {
					t.Fatal("review replayed")
				}
				handoffApplyTestAbsentRoots(t, in)
			})
		}
	}
}

func TestHandoffApplyProductionReviewAbsentEvidenceAndExecuteGate(t *testing.T) {
	args, in, _ := handoffApplyTestFiles(t, false)
	handoffApplyTestAbsentRoots(t, in)
	var out, diagnostic bytes.Buffer
	code := run(append([]string{"handoff"}, args...), &out, &diagnostic)
	r := handoffApplyTestDecode(t, out.Bytes())
	if code != 1 || diagnostic.Len() != 0 || r.Error == nil || r.Disposition != "refused" || r.Plan != nil || r.Result != nil {
		t.Fatalf("default review accepted absent retained evidence: %d %+v", code, r)
	}
	handoffApplyTestAbsentRoots(t, in)
	p := handoffApplyTestPlan(t, in)
	name := filepath.Join(filepath.Dir(args[2]), "plan.json")
	if err := os.WriteFile(name, handoffLocalTestJSON(t, p), 0600); err != nil {
		t.Fatal(err)
	}
	execute := handoffApplyTestExecute(args, p.Digest)
	execute[len(execute)-3] = name
	out.Reset()
	diagnostic.Reset()
	code = run(append([]string{"handoff"}, execute...), &out, &diagnostic)
	r = handoffApplyTestDecode(t, out.Bytes())
	if code != 1 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "qualification_blocked" || r.Result == nil || r.Result.Source != "not_attempted" || r.Result.JournalDirectory != "" {
		t.Fatalf("valid production execute did not reach pure qualification gate: %d %+v", code, r)
	}
	handoffApplyTestAbsentRoots(t, in)
}

func TestHandoffApplyPlanNullClosednessAndDigest(t *testing.T) {
	p := handoffApplyTestPlan(t, handoffApplyTestInputs(t))
	plain := handoffLocalTestJSON(t, p)
	if !bytes.Contains(plain, []byte(`"before":null`)) || !bytes.Contains(plain, []byte(`"after":null`)) {
		t.Fatal("fixture does not exercise add/delete nullable pointers")
	}
	for name, bad := range map[string][]byte{
		"missing-before": bytes.Replace(plain, []byte(`"before":null,`), nil, 1),
		"missing-after":  bytes.Replace(plain, []byte(`,"after":null`), nil, 1),
		"object-before":  bytes.Replace(plain, []byte(`"before":null`), []byte(`"before":{}`), 1),
		"object-after":   bytes.Replace(plain, []byte(`"after":null`), []byte(`"after":{}`), 1),
		"nested-extra":   bytes.Replace(plain, []byte(`"before":null`), []byte(`"extra":0,"before":null`), 1),
		"null-steps":     bytes.Replace(plain, []byte(`"steps":`), []byte(`"steps":null,"extra":`), 1),
		"case":           bytes.Replace(plain, []byte(`"steps":`), []byte(`"Steps":`), 1),
		"duplicate":      bytes.Replace(plain, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
		"digest":         bytes.Replace(plain, []byte(p.Digest), []byte(strings.Repeat("0", 64)), 1),
		"trailing":       append(append([]byte{}, plain...), []byte(` {}`)...),
	} {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(plain, bad) {
				t.Fatal("malformation did not change fixture")
			}
			if _, err := collect.DecodeApplyPlan(bytes.NewReader(bad)); err == nil {
				t.Fatal("malformed plan accepted")
			}
		})
	}
}

func TestHandoffApplyOutputFailureAndBounds(t *testing.T) {
	in := handoffApplyTestInputs(t)
	p := handoffApplyTestPlan(t, in)
	for _, short := range []bool{false, true} {
		d := handoffApplyTestInputDeps(t, in)
		d.loadPlan = func(string, collect.ApplyInputs) (collect.ApplyPlan, error) { return p, nil }
		calls := 0
		d.apply = func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error) {
			calls++
			return handoffApplyTestResult(p), nil
		}
		var diagnostic bytes.Buffer
		code := runHandoffApply(handoffApplyTestExecute(handoffApplyTestArgs(), p.Digest), handoffSendTestWriter{short: short}, &diagnostic, d)
		if code != 1 || calls != 1 || diagnostic.String() != "ygg: apply output unavailable; inspect apply and recovery evidence without replay\n" {
			t.Fatalf("output failure retried or leaked: code=%d calls=%d diagnostic=%q", code, calls, diagnostic.String())
		}
	}
	for _, resultOutput := range []bool{false, true} {
		d := handoffApplyTestInputDeps(t, in)
		args := handoffApplyTestArgs()
		if resultOutput {
			args = handoffApplyTestExecute(args, p.Digest)
			d.loadPlan = func(string, collect.ApplyInputs) (collect.ApplyPlan, error) { return p, nil }
			d.apply = func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error) {
				r := handoffApplyTestResult(p)
				r.Paths[0].Stage = strings.Repeat("x", collect.MaxApplyBytes)
				return r, nil
			}
		} else {
			d.review = func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error) {
				p := p
				p.Warnings = []string{strings.Repeat("x", collect.MaxApplyBytes)}
				return p, nil
			}
		}
		code, r, _ := handoffApplyTestRun(t, args, d)
		want := "refused"
		if resultOutput {
			want = "unknown"
		}
		if code != 1 || r.Disposition != want || r.Plan != nil || r.Result != nil || r.Error == nil || r.Error.Code != "bounds" {
			t.Fatalf("oversized effect output became false refusal/success: %d %+v", code, r)
		}
	}
}
