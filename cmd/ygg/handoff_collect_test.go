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
	"runtime"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/start"
)

func handoffCollectTestDecode(t *testing.T, data []byte) handoffCollectResponse {
	t.Helper()
	if len(data) == 0 || len(data) > collect.MaxReportBytes || data[len(data)-1] != '\n' {
		t.Fatal("missing, oversized or unterminated collect JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var r handoffCollectResponse
	if err := d.Decode(&r); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatalf("expected exactly one JSON envelope: %v", err)
	}
	if r.Contract != "ygg.handoff.collect-cli.v1" || r.Version != 1 || r.Warning == "" {
		t.Fatalf("invalid collect envelope: %+v", r)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := 7
	if r.Help != "" {
		want++
	}
	if len(fields) != want {
		t.Fatalf("unexpected envelope fields: %v", fields)
	}
	for _, key := range []string{"contract", "version", "disposition", "warning", "preview", "result", "error"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing envelope member %s", key)
		}
	}
	return r
}

func TestHandoffCollectPrivacyRefusalCategory(t *testing.T) {
	problem := handoffCollectClassify(errors.Join(collect.ErrRecovery, collect.ErrRecoveryPrivacy, errors.New("private native detail")))
	if problem.Code != "recovery_privacy" || strings.Contains(problem.Message, "private native detail") {
		t.Fatal("privacy admission refusal lost its bounded category", problem)
	}
}

func handoffCollectTestDeps(t *testing.T) handoffCollectDeps {
	t.Helper()
	return handoffCollectDeps{
		load: func(string, string, string, string, string, string, string, string) (collect.Inputs, error) {
			t.Fatal("unexpected input load")
			return collect.Inputs{}, nil
		},
		preview: func(collect.Inputs) (collect.IntentPreview, error) {
			t.Fatal("unexpected preview")
			return collect.IntentPreview{}, nil
		},
		recover: func(context.Context, collect.Inputs, string, bool, bool) (collect.Result, error) {
			t.Fatal("unexpected recovery")
			return collect.Result{}, nil
		},
	}
}

func handoffCollectTestArgs() []string {
	return []string{"collect", "--profile", "/not-read/profile", "--machine", "declared-only.invalid",
		"--operation-id", handoffTestOperationID, "--local-ready-file", "/not-read/ready",
		"--policy-file", "/not-read/policy", "--collection-file", "/not-read/collection",
		"--stream-file", "/not-read/stream", "--recovery-root", "/not-read/recovery"}
}

func handoffCollectTestRecoveryArgs(digest string) []string {
	return append(handoffCollectTestArgs(), "--recover-local", "--confirm-preview", digest, "--acknowledge-local-ready", "--quiescent")
}

func handoffCollectTestRun(t *testing.T, args []string, d handoffCollectDeps) (int, handoffCollectResponse, []byte) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := runHandoffCollect(args, &out, &diagnostic, d)
	if diagnostic.Len() != 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostic)
	}
	return code, handoffCollectTestDecode(t, out.Bytes()), out.Bytes()
}

func handoffCollectTestRefused(t *testing.T, code int, r handoffCollectResponse, status int, kind string) {
	t.Helper()
	if code != status || r.Disposition != "refused" || r.Error == nil || r.Error.Code != kind || r.Preview != nil || r.Result != nil || r.Help != "" {
		t.Fatalf("code=%d response=%+v; want refusal %d/%s", code, r, status, kind)
	}
}

func TestHandoffCollectHelpAndDispatch(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	for _, help := range []string{"help", "--help", "-h"} {
		code, r, _ := handoffCollectTestRun(t, []string{"collect", help}, handoffCollectTestDeps(t))
		if code != 0 || r.Help != handoffCollectHelp || r.Disposition != "offline_preview" || r.Warning != handoffCollectOfflineWarning || r.Error != nil || r.Preview != nil || r.Result != nil {
			t.Fatalf("help: %d %+v", code, r)
		}
		var out, diagnostic bytes.Buffer
		if code := run([]string{"handoff", "collect", help}, &out, &diagnostic); code != 0 || diagnostic.Len() != 0 {
			t.Fatalf("collect help entered private storage: %d %s", code, &diagnostic)
		}
		if handoffCollectTestDecode(t, out.Bytes()).Help != handoffCollectHelp {
			t.Fatal("dispatcher lost collect help")
		}
	}
	for _, option := range []string{"--execute-local", "--execute-local=true", "--execute-local=false"} {
		var out, diagnostic bytes.Buffer
		code := run([]string{"handoff", "collect", option}, &out, &diagnostic)
		handoffCollectTestRefused(t, code, handoffCollectTestDecode(t, out.Bytes()), 2, "usage")
		if diagnostic.Len() != 0 {
			t.Fatal("collect entered old execute-local scan or private store")
		}
	}
	for _, prefix := range [][]string{{"-C", "."}, {"--data-root", "/not-read"}, {"--state-root", "/not-read"}} {
		var out, diagnostic bytes.Buffer
		code := run(append(append([]string{}, prefix...), "handoff", "collect", "help"), &out, &diagnostic)
		var r handoffResponse
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if code != 2 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "usage" || r.Plan != nil || r.Local != nil {
			t.Fatalf("global root override accepted: %d %+v", code, r)
		}
	}
	var out, diagnostic bytes.Buffer
	if code := run([]string{"help"}, &out, &diagnostic); code != 0 || out.String() != usage || diagnostic.Len() != 0 {
		t.Fatal("ordinary root help changed")
	}
}

func TestHandoffCollectUsageBeforeDependencies(t *testing.T) {
	hash := strings.Repeat("a", 64)
	cases := map[string][]string{
		"no-action": nil, "wrong-action": {"start"}, "bare": {"collect"}, "help-extra": {"collect", "help", "extra"},
		"positional": append(handoffCollectTestArgs(), "extra"), "terminator": append(handoffCollectTestArgs(), "--"),
		"invalid-bool": append(handoffCollectTestArgs(), "--json=maybe"), "missing-value": append(handoffCollectTestArgs(), "--confirm-preview"),
	}
	base := handoffCollectTestArgs()
	for i := 1; i < len(base); i += 2 {
		name := strings.TrimPrefix(base[i], "--")
		cases["missing-"+name] = append(append([]string{}, base[:i]...), base[i+2:]...)
		args := append([]string{}, base...)
		args[i+1] = ""
		cases["empty-"+name] = args
	}
	for _, value := range []string{"not-a-uuid", "12345678-1234-1123-8123-123456789abc", strings.ToUpper(handoffTestOperationID)} {
		args := handoffCollectTestArgs()
		args[6] = value
		cases["operation-"+value] = args
	}
	for _, value := range []string{"", "-oProxyCommand=unsafe", "host name", "user@host", "host;command", "host\nname"} {
		args := handoffCollectTestArgs()
		args[4] = value
		cases["machine-"+value] = args
	}
	good := handoffCollectTestRecoveryArgs(hash)
	for i := len(base); i < len(good); i++ {
		n := 1
		if good[i] == "--confirm-preview" {
			n = 2
		}
		name := good[i]
		cases["recover-missing-"+name] = append(append([]string{}, good[:i]...), good[i+n:]...)
		if n == 1 {
			args := append([]string{}, good...)
			args[i] += "=false"
			cases["recover-false-"+name] = args
		} else {
			for _, value := range []string{"", "abc", strings.Repeat("z", 64), strings.Repeat("A", 64)} {
				args := append([]string{}, good...)
				args[i+1] = value
				cases["recover-confirm-"+value] = args
			}
			i++
		}
	}
	for _, extra := range [][]string{{"--recover-local=false"}, {"--acknowledge-local-ready"}, {"--acknowledge-local-ready=false"}, {"--quiescent"}, {"--quiescent=false"}, {"--confirm-preview", hash}} {
		cases["offline-"+strings.Join(extra, "=")] = append(handoffCollectTestArgs(), extra...)
	}
	for _, name := range []string{"apply", "execute", "execute-local", "ssh", "ssh-host", "ssh-path", "options", "env", "command", "platform", "backend", "catalog", "data-root", "state-root", "C", "native-qualified", "qualification", "recover-fn", "load-fn", "observe-fn", "storage-proof", "transport-config"} {
		cases["override-"+name] = append(handoffCollectTestArgs(), "--"+name, "unsafe")
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, r, data := handoffCollectTestRun(t, args, handoffCollectTestDeps(t))
			handoffCollectTestRefused(t, code, r, 2, "usage")
			if bytes.Contains(data, []byte("/not-read")) || bytes.Contains(data, []byte("unsafe")) {
				t.Fatal("usage leaked private arguments")
			}
		})
	}
}

func TestHandoffCollectDuplicateFlagsAllSpellings(t *testing.T) {
	values := map[string]string{"confirm-preview": strings.Repeat("a", 64)}
	base := handoffCollectTestArgs()
	for i := 1; i < len(base); i += 2 {
		values[strings.TrimPrefix(base[i], "--")] = base[i+1]
	}
	for _, name := range []string{"recover-local", "acknowledge-local-ready", "quiescent", "json"} {
		values[name] = "true"
	}
	for name, value := range values {
		forms := [][]string{{"-" + name, value}, {"--" + name, value}, {"-" + name + "=" + value}, {"--" + name + "=" + value}}
		if value == "true" {
			forms[0], forms[1] = forms[0][:1], forms[1][:1]
		}
		for i, first := range forms {
			for j, second := range forms {
				t.Run(fmt.Sprintf("%s/%d-%d", name, i, j), func(t *testing.T) {
					args := handoffCollectTestArgs()
					for k := 1; k < len(args); k += 2 {
						if args[k] == "--"+name {
							args = append(append([]string{}, args[:k]...), args[k+2:]...)
							break
						}
					}
					args = append(args, first...)
					args = append(args, second...)
					code, r, _ := handoffCollectTestRun(t, args, handoffCollectTestDeps(t))
					handoffCollectTestRefused(t, code, r, 2, "usage")
				})
			}
		}
	}
}

// Pure fixtures need no source, Git, payload storage, transfer body or network.
func handoffCollectTestInputs(t *testing.T) (collect.Inputs, handoff.Export) {
	t.Helper()
	p := start.Profile{Contract: start.ProfileContract, Version: 1, ID: "collect-cli", Revision: 1,
		SourceDir: "/not-read/source", WorktreeParent: "/not-read/worktrees", OperationRoot: "/not-read/operations",
		LifecycleStateRoot: "/not-read/state", LifecycleDataRoot: "/not-read/data",
		Remote: start.Remote{SSHHost: "declared-only.invalid", AddressFamily: "auto", Root: "/declared-remote"},
		Policy: start.Policy{Paths: []string{"deleted.txt", "selected.txt", "unchanged.txt"}, Excluded: []string{}}}
	file := func(path, body string) handoff.File {
		return handoff.File{Path: path, Size: int64(len(body)), SHA256: handoffLocalTestHash([]byte(body)), Mode: handoff.Regular}
	}
	pd, err := p.PolicyDigest()
	if err != nil {
		t.Fatal(err)
	}
	base := handoff.Export{Contract: handoff.Contract, Version: 1, OperationID: handoffTestOperationID,
		WorkspaceID: "22222222-2222-4222-8222-222222222222", Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: pd,
		Files: []handoff.File{file("deleted.txt", "old"), file("selected.txt", "old"), file("unchanged.txt", "old")}}
	bd, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	op := filepath.Join(p.OperationRoot, base.OperationID)
	in := collect.Inputs{Profile: p, OperationID: base.OperationID,
		LocalReady: start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: base.OperationID,
			OperationPath: op, WorktreePath: filepath.Join(p.WorktreeParent, "handoff-"+base.OperationID), Git: "succeeded", Payload: "succeeded", LifecycleDisposition: "succeeded",
			PayloadReceipt: &payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: base.OperationID, Directory: filepath.Join(op, "payload"), ManifestDigest: bd, Files: 3, Bytes: 9}},
		Policy: collect.Policy{Contract: collect.PolicyContract, Version: 1, ProfileID: p.ID, Revision: 2,
			Paths: []string{"deleted.txt", "new.txt", "selected.txt", "unchanged.txt"}, Excluded: []string{}},
		Collection: handoff.Collection{Contract: handoff.Contract, Version: 1, OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation,
			CaptureID: "44444444-4444-4444-8444-444444444444", BaselineDigest: bd,
			Files:   []handoff.File{file("new.txt", "new"), file("selected.txt", "new"), file("unchanged.txt", "old")},
			Changes: []handoff.Change{{Path: "deleted.txt", Action: handoff.Delete}, {Path: "new.txt", Action: handoff.Add}, {Path: "selected.txt", Action: handoff.Modify}}},
		Stream: collect.StreamRef{Path: "/not-read/stream", Identity: strings.Repeat("a", 64), Size: 123}, RecoveryRoot: "/not-read/recovery"}
	if _, err := collect.Preview(in); err != nil {
		t.Fatalf("invalid pure collect fixture: %v", err)
	}
	return in, base
}

func handoffCollectTestInputDeps(t *testing.T, in collect.Inputs) handoffCollectDeps {
	t.Helper()
	d := handoffCollectTestDeps(t)
	d.load = func(p, m, o, r, policy, c, s, root string) (collect.Inputs, error) {
		got := []string{p, m, o, r, policy, c, s, root}
		args := handoffCollectTestArgs()
		var want []string
		for i := 2; i < len(args); i += 2 {
			want = append(want, args[i])
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("selection changed: %q != %q", got, want)
		}
		var copy collect.Inputs
		if err := json.Unmarshal(handoffLocalTestJSON(t, in), &copy); err != nil {
			t.Fatal(err)
		}
		return copy, nil
	}
	d.preview = collect.Preview
	return d
}

func TestHandoffCollectPolicyFixtureHasNoImplicitApproval(t *testing.T) {
	in, base := handoffCollectTestInputs(t)
	digest, err := in.Policy.Digest(in.Profile)
	if err != nil {
		t.Fatal(err)
	}
	approval := handoff.Approval{Approved: true, Digest: digest, Paths: in.Policy.Paths}
	if err := in.Collection.ValidateAgainst(base, approval); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []string{"deleted.txt", "new.txt", "unchanged.txt"} {
		t.Run(revoked, func(t *testing.T) {
			a := approval
			a.Paths = []string{}
			for _, path := range approval.Paths {
				if path != revoked {
					a.Paths = append(a.Paths, path)
				}
			}
			if err := in.Collection.ValidateAgainst(base, a); !errors.Is(err, handoff.ErrPolicyRefused) {
				t.Fatalf("baseline/returned names supplied approval for %s: %v", revoked, err)
			}
		})
	}
	if !reflect.DeepEqual(in.Profile.Policy.Paths, []string{"deleted.txt", "selected.txt", "unchanged.txt"}) {
		t.Fatal("current ingress approval mutated historical export policy")
	}
}

func TestHandoffCollectProductionDependenciesAndOfflineRecheck(t *testing.T) {
	d := handoffCollectProduction()
	for name, pair := range map[string][2]any{"load": {d.load, collect.LoadInputs}, "preview": {d.preview, collect.Preview}, "recover": {d.recover, collect.Recover}} {
		if reflect.ValueOf(pair[0]).Pointer() != reflect.ValueOf(pair[1]).Pointer() {
			t.Fatalf("production %s dependency changed", name)
		}
	}
	in, _ := handoffCollectTestInputs(t)
	for _, jsonFlag := range []bool{false, true} {
		d := handoffCollectTestInputDeps(t, in)
		loads, previews := 0, 0
		load := d.load
		d.load = func(p, m, o, r, policy, c, s, root string) (collect.Inputs, error) {
			loads++
			return load(p, m, o, r, policy, c, s, root)
		}
		d.preview = func(current collect.Inputs) (collect.IntentPreview, error) {
			previews++
			if !reflect.DeepEqual(current, in) {
				t.Fatal("preview selection changed")
			}
			return collect.Preview(current)
		}
		args := handoffCollectTestArgs()
		if jsonFlag {
			args = append(args, "--json")
		}
		code, r, _ := handoffCollectTestRun(t, args, d)
		want, err := collect.Preview(in)
		if err != nil || code != 0 || loads != 2 || previews != 2 || r.Error != nil || r.Result != nil || r.Warning != handoffCollectOfflineWarning || r.Disposition != "offline_preview" || !reflect.DeepEqual(r.Preview, &want) {
			t.Fatalf("offline recheck: code=%d loads=%d previews=%d response=%+v", code, loads, previews, r)
		}
	}
}

func TestHandoffCollectExactConfirmationAndFreshBindings(t *testing.T) {
	in, _ := handoffCollectTestInputs(t)
	v, _ := collect.Preview(in)
	for _, mode := range []string{"offline", "recover"} {
		for _, field := range []string{"profile", "policy", "collection", "stream-identity", "stream-size", "local-ready", "recovery-root", "reload-error", "preview-error", "confirmation"} {
			t.Run(mode+"/"+field, func(t *testing.T) {
				if mode == "offline" && field == "confirmation" {
					return
				}
				d := handoffCollectTestInputDeps(t, in)
				load, loads := d.load, 0
				d.load = func(p, m, o, r, policy, c, s, root string) (collect.Inputs, error) {
					loads++
					current, err := load(p, m, o, r, policy, c, s, root)
					if loads == 2 {
						switch field {
						case "profile":
							current.Profile.Revision++
						case "policy":
							current.Policy.Revision++
						case "collection":
							current.Collection.CaptureID = "55555555-5555-4555-8555-555555555555"
						case "stream-identity":
							current.Stream.Identity = strings.Repeat("b", 64)
						case "stream-size":
							current.Stream.Size++
						case "local-ready":
							current.LocalReady.PayloadReceipt.Bytes++
						case "recovery-root":
							current.RecoveryRoot += "-changed"
						case "reload-error":
							return current, errors.New("/private/reload-secret")
						}
					}
					return current, err
				}
				if field == "preview-error" {
					previews := 0
					d.preview = func(current collect.Inputs) (collect.IntentPreview, error) {
						previews++
						if previews == 2 {
							return collect.IntentPreview{}, errors.New("/private/preview-secret")
						}
						return collect.Preview(current)
					}
				}
				args := handoffCollectTestArgs()
				if mode == "recover" {
					confirm := v.Digest
					if field == "confirmation" {
						confirm = v.CollectionDigest
						if confirm == v.Digest {
							t.Fatal("fixture must distinguish preview from nested collection digest")
						}
					}
					args = handoffCollectTestRecoveryArgs(confirm)
				}
				code, r, data := handoffCollectTestRun(t, args, d)
				handoffCollectTestRefused(t, code, r, 1, "stale")
				wantLoads := 2
				if field == "confirmation" {
					wantLoads = 1
				}
				if loads != wantLoads || bytes.Contains(data, []byte("secret")) {
					t.Fatalf("wrong freshness boundary: %d loads", loads)
				}
			})
		}
	}
}

// Receipts and reports here are bounded backend outputs, not real retained evidence.
func handoffCollectTestResult(t *testing.T, in collect.Inputs) collect.Result {
	t.Helper()
	v, err := collect.Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	_, base := handoffCollectTestInputs(t)
	approval := handoff.Approval{Approved: true, Digest: v.PolicyDigest, Paths: in.Policy.Paths}
	returned, err := collect.ReturnExport(collect.RecoverySpec{Baseline: base, Collection: in.Collection, Approval: approval})
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest, err := returned.Digest()
	if err != nil {
		t.Fatal(err)
	}
	rows := []collect.Row{}
	for _, change := range in.Collection.Changes {
		row := collect.Row{Path: change.Path, Action: change.Action, LocalState: handoff.Absent, Disposition: "clean"}
		for _, f := range base.Files {
			if f.Path == change.Path {
				copy := f
				row.Baseline, row.Local, row.LocalState = &copy, &copy, handoff.Present
			}
		}
		for _, f := range in.Collection.Files {
			if f.Path == change.Path {
				copy := f
				row.Returned = &copy
			}
		}
		rows = append(rows, row)
	}
	report := &collect.Report{Contract: "ygg.handoff.collect-review.v1", Version: 1, Disposition: "clean", OperationID: in.OperationID,
		CaptureID: in.Collection.CaptureID, BaselineDigest: in.Collection.BaselineDigest, CollectionDigest: v.CollectionDigest,
		PolicyDigest: v.PolicyDigest, Rows: rows, Clean: len(rows), EvidenceScope: v.EvidenceScope}
	report.Digest = handoffLocalTestHash(handoffLocalTestJSON(t, report))
	return collect.Result{Contract: "ygg.handoff.collect-result.v1", Version: 1, Disposition: "recovery_verified_review_clean",
		OperationID: in.OperationID, CaptureID: in.Collection.CaptureID,
		Recovery: &collect.RecoveryReceipt{Contract: "ygg.handoff.recovery.v1", Disposition: "verified", OperationID: in.OperationID,
			WorkspaceID: in.Collection.WorkspaceID, Incarnation: in.Collection.Incarnation, CaptureID: in.Collection.CaptureID,
			Directory: v.RecoveryDirectory, BaselineDigest: in.Collection.BaselineDigest, CollectionDigest: v.CollectionDigest,
			PolicyDigest: v.PolicyDigest, ManifestDigest: manifestDigest, Files: v.Files, Bytes: v.Bytes}, Review: report}
}

func TestHandoffCollectRecoveryBindingAndConservativeOutcomes(t *testing.T) {
	in, _ := handoffCollectTestInputs(t)
	v, _ := collect.Preview(in)
	for _, kind := range []string{"clean", "conflict", "unknown", "partial", "publication-unknown", "clean-error", "missing-recovery", "unverified-recovery", "missing-review", "source-applied", "unconfirmed", "empty-result"} {
		t.Run(kind, func(t *testing.T) {
			d := handoffCollectTestInputDeps(t, in)
			result := handoffCollectTestResult(t, in)
			var backendErr error
			wantError := "local_unknown"
			switch kind {
			case "clean":
				wantError = ""
			case "conflict":
				result.Disposition, result.Review.Disposition = "recovery_verified_conflicts", "conflict"
				result.Review.Clean, result.Review.Conflicts = len(result.Review.Rows)-1, 1
				result.Review.Rows[0].Disposition = "conflict"
				backendErr, wantError = collect.ErrConflict, "conflict"
			case "unknown":
				result.Disposition, result.Review.Disposition = "recovery_verified_local_unknown", "unknown"
				result.Review.Clean, result.Review.Unknown = len(result.Review.Rows)-1, 1
				result.Review.Rows[0].Disposition = "unknown"
				backendErr = collect.ErrUnknown
			case "partial", "publication-unknown":
				result.Disposition = "partial"
				backendErr, wantError = collect.ErrRecovery, "recovery"
				if kind == "publication-unknown" {
					result.Disposition = "publication_unknown"
					backendErr, wantError = collect.ErrRecoveryPublication, "publication_unknown"
				}
				result.Recovery.Disposition, result.Review = result.Disposition, nil
			case "clean-error":
				backendErr, wantError = errors.New("private-backend-secret"), "collect"
			case "missing-recovery":
				result.Recovery = nil
			case "unverified-recovery":
				result.Recovery.Disposition = "partial"
			case "missing-review":
				result.Review = nil
			case "source-applied":
				result.SourceApplied = true
			case "unconfirmed":
				result.Disposition = "recovery_verified_local_unknown"
			case "empty-result":
				result = collect.Result{}
			}
			loads, recoveries := 0, 0
			load := d.load
			d.load = func(p, m, o, r, policy, c, s, root string) (collect.Inputs, error) {
				loads++
				return load(p, m, o, r, policy, c, s, root)
			}
			var captured context.Context
			d.recover = func(ctx context.Context, current collect.Inputs, confirm string, ack, quiet bool) (collect.Result, error) {
				recoveries++
				captured = ctx
				handoffSendTestDeadline(t, ctx, 15*time.Minute)
				if loads != 2 || !reflect.DeepEqual(current, in) || confirm != v.Digest || !ack || !quiet {
					t.Fatal("recovery lost exact fresh selection, confirmation, acknowledgment or quiescence")
				}
				if backendErr != nil {
					return result, fmt.Errorf("/private/native-secret: %w", backendErr)
				}
				return result, nil
			}
			code, r, data := handoffCollectTestRun(t, handoffCollectTestRecoveryArgs(v.Digest), d)
			wantCode := 1
			if kind == "clean" {
				wantCode = 0
			}
			if code != wantCode || recoveries != 1 || r.Warning != handoffCollectRecoveryWarning || r.Preview != nil || r.Help != "" || captured.Err() != context.Canceled {
				t.Fatalf("recovery boundary: %d %+v", code, r)
			}
			if wantError == "" && r.Error != nil || wantError != "" && (r.Error == nil || r.Error.Code != wantError) {
				t.Fatalf("wrong recovery error: %+v", r.Error)
			}
			if kind == "empty-result" {
				if r.Result != nil || r.Disposition != "refused" {
					t.Fatal("empty backend result became evidence")
				}
			} else {
				want := result
				if wantCode != 0 && want.Disposition == "recovery_verified_review_clean" {
					want.Disposition = "recovery_verified_local_unknown"
				}
				if !reflect.DeepEqual(r.Result, &want) || r.Disposition != want.Disposition {
					t.Fatalf("backend recovery/report lost or falsely clean: %+v; want %+v", r, want)
				}
			}
			if bytes.Contains(data, []byte("secret")) || bytes.Contains(data, []byte("/private/")) {
				t.Fatal("private backend error escaped")
			}
		})
	}
}

func TestHandoffCollectSanitizedErrorsAtEveryBoundary(t *testing.T) {
	in, _ := handoffCollectTestInputs(t)
	v, _ := collect.Preview(in)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{collect.ErrRecoveryPublication, "publication_unknown"}, {collect.ErrRecoveryExists, "existing_recovery"},
		{collect.ErrApproval, "approval"}, {collect.ErrStale, "stale"}, {collect.ErrUnsupported, "unsupported"},
		{collect.ErrBounds, "bounds"}, {collect.ErrPolicy, "policy"}, {collect.ErrStorage, "storage"},
		{collect.ErrLocalReady, "local_ready"}, {collect.ErrFile, "input_file"}, {context.Canceled, "canceled"},
		{context.DeadlineExceeded, "timeout"}, {collect.ErrUnknown, "local_unknown"}, {collect.ErrConflict, "conflict"},
		{collect.ErrLocalReview, "local_unknown"}, {collect.ErrRecovery, "recovery"},
		{handoff.ErrInvalidManifest, "collection"}, {start.ErrMachine, "machine"}, {errors.New("private-error"), "collect"},
	} {
		for _, stage := range []string{"load", "preview", "reload", "recover"} {
			t.Run(stage+"/"+tc.code, func(t *testing.T) {
				d := handoffCollectTestInputDeps(t, in)
				private := fmt.Errorf("/private/secret-input: %w", tc.err)
				args, want := handoffCollectTestArgs(), tc.code
				switch stage {
				case "load":
					d.load = func(string, string, string, string, string, string, string, string) (collect.Inputs, error) {
						return in, private
					}
				case "preview":
					d.preview = func(collect.Inputs) (collect.IntentPreview, error) { return v, private }
				case "reload":
					load, loads := d.load, 0
					d.load = func(p, m, o, r, policy, c, s, root string) (collect.Inputs, error) {
						loads++
						if loads == 2 {
							return in, private
						}
						return load(p, m, o, r, policy, c, s, root)
					}
					want = "stale"
				case "recover":
					args = handoffCollectTestRecoveryArgs(v.Digest)
					d.recover = func(context.Context, collect.Inputs, string, bool, bool) (collect.Result, error) {
						return collect.Result{}, private
					}
				}
				code, r, data := handoffCollectTestRun(t, args, d)
				handoffCollectTestRefused(t, code, r, 1, want)
				if bytes.Contains(data, []byte("secret")) || bytes.Contains(data, []byte("private-error")) || bytes.Contains(data, []byte("/not-read")) {
					t.Fatal("private error or partial input escaped")
				}
			})
		}
	}
}

func TestHandoffCollectOutputFailuresAndBounds(t *testing.T) {
	for _, short := range []bool{false, true} {
		var diagnostic bytes.Buffer
		code := runHandoffCollect([]string{"collect", "help"}, handoffSendTestWriter{short: short}, &diagnostic, handoffCollectTestDeps(t))
		if code != 1 || diagnostic.String() != "ygg: handoff collect output unavailable; inspect retained recovery without replay\n" {
			t.Fatalf("write failure: %d %q", code, diagnostic.String())
		}
	}
	in, _ := handoffCollectTestInputs(t)
	v, _ := collect.Preview(in)
	for _, short := range []bool{false, true} {
		d := handoffCollectTestInputDeps(t, in)
		calls := 0
		result := handoffCollectTestResult(t, in)
		d.recover = func(context.Context, collect.Inputs, string, bool, bool) (collect.Result, error) {
			calls++
			return result, nil
		}
		var diagnostic bytes.Buffer
		code := runHandoffCollect(handoffCollectTestRecoveryArgs(v.Digest), handoffSendTestWriter{short: short}, &diagnostic, d)
		if code != 1 || calls != 1 || diagnostic.String() != "ygg: handoff collect output unavailable; inspect retained recovery without replay\n" {
			t.Fatalf("post-recovery output failure: %d calls=%d diagnostic=%q", code, calls, diagnostic.String())
		}
	}
	for _, kind := range []string{"preview", "review-rows", "oversized-result"} {
		t.Run(kind, func(t *testing.T) {
			d := handoffCollectTestInputDeps(t, in)
			args := handoffCollectTestArgs()
			result := handoffCollectTestResult(t, in)
			huge := strings.Repeat("x", collect.MaxReportBytes)
			if kind == "preview" {
				d.preview = func(collect.Inputs) (collect.IntentPreview, error) {
					p := v
					p.Changes = []handoff.Change{{Path: huge, Action: handoff.Add}}
					return p, nil
				}
			} else {
				args = handoffCollectTestRecoveryArgs(v.Digest)
				if kind == "review-rows" {
					result.Review.Rows = []collect.Row{{Path: huge}}
				} else {
					result.OperationID = huge
				}
				d.recover = func(context.Context, collect.Inputs, string, bool, bool) (collect.Result, error) { return result, nil }
			}
			code, r, _ := handoffCollectTestRun(t, args, d)
			if code != 1 || r.Error == nil || r.Error.Code != "bounds" || r.Preview != nil {
				t.Fatalf("unbounded output: %d %+v", code, r)
			}
			switch kind {
			case "preview":
				handoffCollectTestRefused(t, code, r, 1, "bounds")
			case "review-rows":
				if r.Disposition != "recovery_verified_local_unknown" || r.Result == nil || r.Result.Review != nil || r.Result.Disposition != r.Disposition || !reflect.DeepEqual(r.Result.Recovery, result.Recovery) {
					t.Fatal("report bound erased known verified recovery or claimed clean")
				}
			case "oversized-result":
				if r.Disposition != "unknown" || r.Result != nil {
					t.Fatal("unreportable effects became a clean refusal")
				}
			}
		})
	}
}

func handoffCollectTestFiles(t *testing.T) ([]string, collect.Inputs, map[string]any) {
	t.Helper()
	// Reuse the send fixture's parent-owned, non-/tmp TMPDIR prerequisite before
	// calling handoffTestProfile (which allocates its cleanup-owned t.TempDir).
	profile, send := handoffSendTestFixture(t)
	in, _ := handoffCollectTestInputs(t)
	p := send.Profile
	p.Policy = in.Profile.Policy
	in.Profile = p
	in.Policy.ProfileID = p.ID
	op := filepath.Join(p.OperationRoot, in.OperationID)
	in.LocalReady.OperationPath = op
	in.LocalReady.WorktreePath = filepath.Join(p.WorktreeParent, "handoff-"+in.OperationID)
	in.LocalReady.PayloadReceipt.Directory = filepath.Join(op, "payload")
	base := filepath.Dir(profile)
	in.RecoveryRoot = filepath.Join(base, "absent-recovery")
	stream := filepath.Join(base, "return.stream")
	if err := os.WriteFile(stream, []byte("not a transfer; preview must inspect metadata only"), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	in.Stream, err = collect.InspectStream(stream)
	if err != nil {
		t.Fatal(err)
	}
	ready, policy, collection := filepath.Join(base, "ready.json"), filepath.Join(base, "policy.json"), filepath.Join(base, "collection.json")
	envelope := handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "local_ready", Warning: "synthetic observed successful local Start", Local: &in.LocalReady}
	files := map[string]any{profile: p, ready: envelope, policy: in.Policy, collection: in.Collection}
	for name, value := range files {
		if err := os.WriteFile(name, handoffLocalTestJSON(t, value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := handoffCollectTestArgs()
	args[2], args[8], args[10], args[12], args[14], args[16] = profile, ready, policy, collection, stream, in.RecoveryRoot
	return args, in, files
}

func handoffCollectTestAbsentStorage(t *testing.T, in collect.Inputs) {
	t.Helper()
	for _, path := range []string{in.Profile.SourceDir, in.Profile.WorktreeParent, in.Profile.OperationRoot, in.Profile.LifecycleStateRoot, in.Profile.LifecycleDataRoot, in.RecoveryRoot} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("offline/unsupported path created or required: %s: %v", path, err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(in.Stream.Path))
	if err != nil || len(entries) != 5 {
		t.Fatalf("unexpected fixture artifacts: %v %v", entries, err)
	}
}

func TestHandoffCollectProductionLoadInputsCanonicalRecheck(t *testing.T) {
	args, in, files := handoffCollectTestFiles(t)
	handoffCollectTestAbsentStorage(t, in)
	d := handoffCollectTestDeps(t)
	d.load = collect.LoadInputs
	previews := 0
	d.preview = func(current collect.Inputs) (collect.IntentPreview, error) {
		previews++
		if !reflect.DeepEqual(current, in) {
			t.Fatal("production loader changed explicit metadata selections")
		}
		if previews == 1 {
			for name, value := range files {
				data, err := json.MarshalIndent(value, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, append(data, '\n'), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return collect.Preview(current)
	}
	code, r, _ := handoffCollectTestRun(t, args, d)
	want, err := collect.Preview(in)
	if err != nil || code != 0 || previews != 2 || r.Error != nil || !reflect.DeepEqual(r.Preview, &want) || r.Result != nil || r.Warning != handoffCollectOfflineWarning {
		t.Fatalf("canonical production recheck: %d %+v", code, r)
	}
	handoffCollectTestAbsentStorage(t, in)
}

func TestHandoffCollectProductionFilesChangedBeforeRecovery(t *testing.T) {
	for _, field := range []string{"profile", "policy", "collection", "local-ready", "stream-metadata"} {
		t.Run(field, func(t *testing.T) {
			args, in, _ := handoffCollectTestFiles(t)
			v, err := collect.Preview(in)
			if err != nil {
				t.Fatal(err)
			}
			d := handoffCollectTestDeps(t)
			loads, previews := 0, 0
			d.load = func(p, m, o, r, policy, c, s, root string) (collect.Inputs, error) {
				loads++
				return collect.LoadInputs(p, m, o, r, policy, c, s, root)
			}
			d.preview = func(current collect.Inputs) (collect.IntentPreview, error) {
				previews++
				if previews == 1 {
					var path string
					var value any
					switch field {
					case "profile":
						p := in.Profile
						p.Revision++
						path, value = args[2], p
					case "policy":
						p := in.Policy
						p.Revision++
						path, value = args[10], p
					case "collection":
						c := in.Collection
						c.CaptureID = "55555555-5555-4555-8555-555555555555"
						path, value = args[12], c
					case "local-ready":
						r := in.LocalReady
						pr := *r.PayloadReceipt
						pr.Bytes++
						r.PayloadReceipt = &pr
						path = args[8]
						value = handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "local_ready", Warning: "synthetic observed success", Local: &r}
					case "stream-metadata":
						if err := os.Chmod(in.Stream.Path, 0400); err != nil {
							t.Fatal(err)
						}
					}
					if path != "" {
						if err := os.WriteFile(path, handoffLocalTestJSON(t, value), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				return collect.Preview(current)
			}
			args = append(args, "--recover-local", "--confirm-preview", v.Digest, "--acknowledge-local-ready", "--quiescent")
			code, r, _ := handoffCollectTestRun(t, args, d)
			handoffCollectTestRefused(t, code, r, 1, "stale")
			if loads != 2 || previews != 2 || r.Warning != handoffCollectRecoveryWarning {
				t.Fatalf("production freshness boundary: loads=%d previews=%d response=%+v", loads, previews, r)
			}
			handoffCollectTestAbsentStorage(t, in)
		})
	}
}

func TestHandoffCollectProductionPreviewUnreadableStreamBody(t *testing.T) {
	args, in, _ := handoffCollectTestFiles(t)
	if err := os.Chmod(in.Stream.Path, 0000); err != nil {
		t.Fatal(err)
	}
	// Changing mode changes the metadata identity, so consent must bind the new
	// identity. No chmod/platform override is supplied to the command itself.
	var err error
	in.Stream, err = collect.InspectStream(in.Stream.Path)
	if err != nil {
		t.Fatal(err)
	}
	d := handoffCollectTestDeps(t)
	d.load, d.preview = collect.LoadInputs, collect.Preview
	code, r, _ := handoffCollectTestRun(t, args, d)
	want, err := collect.Preview(in)
	if err != nil || code != 0 || r.Error != nil || !reflect.DeepEqual(r.Preview, &want) {
		t.Fatalf("preview required stream body permissions: %d %+v", code, r)
	}
	handoffCollectTestAbsentStorage(t, in)
}

func TestHandoffCollectProductionDispatcherLinuxUnsupported(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("production recovery admission test is Linux-only; never invoke native recovery")
	}
	args, in, _ := handoffCollectTestFiles(t)
	v, err := collect.Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	args = append(args, "--recover-local", "--confirm-preview", v.Digest, "--acknowledge-local-ready", "--quiescent")
	var out, diagnostic bytes.Buffer
	code := run(append([]string{"handoff"}, args...), &out, &diagnostic)
	r := handoffCollectTestDecode(t, out.Bytes())
	if code != 1 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "unsupported" || r.Warning != handoffCollectRecoveryWarning || r.Disposition != "refused" || r.Preview != nil || r.Result == nil || r.Result.Disposition != "refused" || r.Result.Recovery != nil || r.Result.Review != nil || r.Result.SourceApplied {
		t.Fatalf("unsupported production admission: %d %+v diagnostic=%s", code, r, &diagnostic)
	}
	handoffCollectTestAbsentStorage(t, in)
}
