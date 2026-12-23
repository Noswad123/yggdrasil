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
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/peer"
	rc "yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/worktree"
)

const handoffCollectRemoteTestCapture = "55555555-5555-4555-8555-555555555555"

func handoffCollectRemoteTestArgs() []string {
	return []string{"collect", "--remote", "--profile", "/not-read/profile", "--machine", "declared-only.invalid",
		"--operation-id", handoffTestOperationID, "--capture-id", handoffCollectRemoteTestCapture,
		"--local-ready-file", "/not-read/ready", "--policy-file", "/not-read/policy",
		"--workspace-receipt-file", "/not-read/receipt", "--send-review-file", "/not-read/send",
		"--transport-config", "/not-read/transport", "--recovery-root", "/not-read/recovery"}
}

func handoffCollectRemoteTestReviewArgs(digest string) []string {
	return append(handoffCollectRemoteTestArgs(), "--review-remote", "--confirm-preview", digest,
		"--acknowledge-local-ready", "--acknowledge-workspace")
}

func handoffCollectRemoteTestCaptureArgs(digest string) []string {
	return append(handoffCollectRemoteTestArgs(), "--capture-remote", "--review-file", "/not-read/review",
		"--confirm-review", digest, "--acknowledge-local-ready", "--acknowledge-workspace", "--quiescent")
}

func handoffCollectRemoteTestOption(args []string, name string, value *string) []string {
	args = append([]string{}, args...)
	for i, s := range args {
		if s == "--"+name {
			n := 2
			if name == "remote" || name == "review-remote" || name == "capture-remote" || name == "acknowledge-local-ready" || name == "acknowledge-workspace" || name == "quiescent" {
				n = 1
			}
			if value == nil {
				return append(args[:i], args[i+n:]...)
			}
			if n == 1 {
				args[i] += "=" + *value
			} else {
				args[i+1] = *value
			}
			return args
		}
	}
	panic("missing test option: " + name)
}

// Every unselected dependency is a tripwire, including UUID allocation.
func handoffCollectRemoteTestDeps(t *testing.T) handoffCollectRemoteDeps {
	t.Helper()
	return handoffCollectRemoteDeps{
		load: func(string, string, string, string, string, string, string, string, string, string) (collect.RemoteInputs, error) {
			t.Fatal("unexpected remote input load")
			return collect.RemoteInputs{}, nil
		},
		preview: func(collect.RemoteInputs) (collect.RemotePreview, error) {
			t.Fatal("unexpected remote preview")
			return collect.RemotePreview{}, nil
		},
		review: func(context.Context, collect.RemoteInputs, string, bool, bool) (collect.RemoteReview, error) {
			t.Fatal("unexpected helper review")
			return collect.RemoteReview{}, nil
		},
		loadReview: func(string, collect.RemoteInputs) (collect.RemoteReview, error) {
			t.Fatal("unexpected saved review load")
			return collect.RemoteReview{}, nil
		},
		recover: func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
			t.Fatal("unexpected remote capture/recovery")
			return collect.Result{}, nil
		},
		newCapture: func() (string, error) { t.Fatal("unexpected capture allocation"); return "", nil },
	}
}

func handoffCollectRemoteTestRun(t *testing.T, args []string, d handoffCollectRemoteDeps) (int, handoffCollectRemoteResponse, []byte) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := runHandoffCollectRemote(args, &out, &diagnostic, d)
	if diagnostic.Len() != 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostic)
	}
	return code, handoffCollectRemoteTestDecode(t, out.Bytes()), out.Bytes()
}

func handoffCollectRemoteTestDecode(t *testing.T, data []byte) handoffCollectRemoteResponse {
	t.Helper()
	if len(data) == 0 || len(data) > collect.MaxRemoteReviewBytes || data[len(data)-1] != '\n' {
		t.Fatal("missing, oversized or unterminated remote envelope")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var r handoffCollectRemoteResponse
	if err := d.Decode(&r); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatalf("multiple output documents: %v", err)
	}
	if r.Contract != "ygg.handoff.collect-remote-cli.v1" || r.Version != 1 || r.Warning == "" {
		t.Fatal("invalid remote envelope", r)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := 8
	if r.Help != "" {
		want++
	}
	if len(fields) != want {
		t.Fatalf("expected %d envelope fields, got %d", want, len(fields))
	}
	for _, key := range []string{"contract", "version", "disposition", "warning", "preview", "review", "result", "error"} {
		if _, ok := fields[key]; !ok {
			t.Fatal("missing envelope key", key)
		}
	}
	return r
}

func handoffCollectRemoteTestRefused(t *testing.T, code int, r handoffCollectRemoteResponse, status int, kind string) {
	t.Helper()
	if code != status || r.Disposition != "refused" || r.Error == nil || r.Error.Code != kind || r.Preview != nil || r.Review != nil || r.Result != nil || r.Help != "" {
		t.Fatalf("expected %d/%s refusal, got %d %+v", status, kind, code, r)
	}
}

func handoffCollectRemoteTestInputs(t *testing.T, local collect.Inputs, base handoff.Export) collect.RemoteInputs {
	t.Helper()
	root := filepath.Dir(local.RecoveryRoot)
	bd, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	local.LocalReady.PayloadReceipt.ManifestDigest = bd
	local.LocalReady.PayloadReceipt.Files = len(base.Files)
	local.LocalReady.PayloadReceipt.Bytes = 0
	for _, f := range base.Files {
		local.LocalReady.PayloadReceipt.Bytes += f.Size
	}
	s := send.Inputs{Profile: local.Profile, OperationID: local.OperationID, AttemptID: handoffSendTestAttempt, LocalReady: local.LocalReady,
		Transport: send.Config{Contract: send.ConfigContract, Version: 1, Machine: local.Profile.Remote.SSHHost,
			SSHPath: filepath.Join(root, "absent-ssh"), SSHDigest: strings.Repeat("a", 64), RemoteHelperPath: "/synthetic/send-helper",
			RemoteHelperDigest: strings.Repeat("b", 64), WorkDir: filepath.Join(root, "absent-send-work"), HomeDir: root, JournalRoot: filepath.Join(root, "absent-journal")}}
	saved := buildValidSendReview(t, s)
	in := collect.RemoteInputs{Profile: local.Profile, OperationID: local.OperationID, CaptureID: handoffCollectRemoteTestCapture,
		LocalReady: local.LocalReady, Policy: local.Policy, SendReview: saved, RecoveryRoot: local.RecoveryRoot,
		WorkspaceReceipt: destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
			OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: base.PolicyDigest,
			ManifestDigest: bd, Files: len(base.Files), Bytes: local.LocalReady.PayloadReceipt.Bytes,
			DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()},
		Transport: collect.RemoteConfig{Contract: collect.RemoteConfigContract, Version: 1, Machine: local.Profile.Remote.SSHHost,
			SSHPath: s.Transport.SSHPath, SSHDigest: s.Transport.SSHDigest, RemoteCollectHelperPath: "/synthetic/collect-helper",
			RemoteCollectHelperDigest: strings.Repeat("c", 64), WorkDir: filepath.Join(root, "absent-collect-work"), HomeDir: root}}
	if _, err := collect.PreviewRemote(in); err != nil {
		t.Fatalf("invalid remote fixture: %v", err)
	}
	return in
}

func handoffCollectRemoteTestFixture(t *testing.T) (collect.RemoteInputs, handoff.Export) {
	t.Helper()
	local, base := handoffCollectTestInputs(t)
	return handoffCollectRemoteTestInputs(t, local, base), base
}

func buildValidRemoteReview(t *testing.T, in collect.RemoteInputs, base handoff.Export) collect.RemoteReview {
	t.Helper()
	p, err := collect.PreviewRemote(in)
	if err != nil {
		t.Fatal(err)
	}
	i := rc.Intent{Contract: rc.IntentContract, Version: 1, RootPath: in.SendReview.Plan.Root.Path, RootIdentity: in.SendReview.Plan.Root.Identity,
		Receipt: in.WorkspaceReceipt, Baseline: base, CaptureID: in.CaptureID, PolicyDigest: p.PolicyDigest, Paths: in.Policy.Paths, Excluded: in.Policy.Excluded}
	id, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	bd, _ := base.Digest()
	rd, err := destination.WorkspaceReceiptDigest(base, in.WorkspaceReceipt)
	if err != nil {
		t.Fatal(err)
	}
	caps := collecthelper.Capabilities{Commands: []string{"capabilities", "review", "capture"}, OS: "linux", Arch: "amd64",
		CaptureSupported: true, CaptureQualification: "candidate_native_pending", SourceReadOnly: true, TransferVersion: transfer.Version,
		CollectStreamContract: rc.Contract, IntentContract: rc.IntentContract, MaxIntentBytes: rc.MaxIntentBytes, MaxHeaderBytes: rc.MaxHeaderBytes,
		MaxFileBytes: handoff.MaxFileBytes, MaxFiles: handoff.MaxFiles, MaxTotalBytes: handoff.MaxTotalBytes,
		MaxResponseBytes: collecthelper.MaxResponseBytes, MaxDurationSeconds: 900, ActualEOFRequired: true, PublishedWorkspaceRequired: true, ZeroExitRequired: true}
	h := collecthelper.Review{IntentDigest: id, RootPath: i.RootPath, RootIdentity: i.RootIdentity, OperationID: base.OperationID,
		WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: i.CaptureID, BaselineDigest: bd, ReceiptDigest: rd,
		CurrentPolicyDigest: i.PolicyDigest, ApprovedPaths: i.Paths, Excluded: i.Excluded, BaselineFiles: len(base.Files), BaselineBytes: in.WorkspaceReceipt.Bytes,
		ScopeWarnings: []string{"Intent echo only; workspace availability unknown."}}
	r := collect.RemoteReview{Contract: "ygg.handoff.collect-remote-review.v1", Version: 1, Disposition: "review_only", Preview: p, Intent: i,
		Peer: peer.Identity{ID: strings.Repeat("d", 64), HelperDigest: in.Transport.RemoteCollectHelperDigest}, Capabilities: caps, HelperReview: h}
	r.Digest = handoffLocalTestHash(handoffLocalTestJSON(t, r))
	if err := collect.ValidateRemoteReview(r); err != nil {
		t.Fatalf("invalid remote review fixture: %v", err)
	}
	return r
}

func handoffCollectRemoteTestInputDeps(t *testing.T, in collect.RemoteInputs) handoffCollectRemoteDeps {
	t.Helper()
	d := handoffCollectRemoteTestDeps(t)
	d.load = func(p, m, o, c, ready, policy, receipt, saved, transport, root string) (collect.RemoteInputs, error) {
		got := []string{p, m, o, c, ready, policy, receipt, saved, transport, root}
		want := []string{"/not-read/profile", in.Profile.Remote.SSHHost, in.OperationID, in.CaptureID, "/not-read/ready", "/not-read/policy", "/not-read/receipt", "/not-read/send", "/not-read/transport", "/not-read/recovery"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ten-string remote selection changed: %q != %q", got, want)
		}
		var owned collect.RemoteInputs
		if err := json.Unmarshal(handoffLocalTestJSON(t, in), &owned); err != nil {
			t.Fatal(err)
		}
		return owned, nil
	}
	d.preview = collect.PreviewRemote
	return d
}

func TestHandoffCollectRemoteRoutingAndHelp(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	for _, tc := range []struct {
		args   []string
		remote bool
	}{
		{[]string{"collect", "--remote"}, true}, {[]string{"collect", "-remote=true"}, true},
		{[]string{"collect", "--remote=false"}, true}, {[]string{"collect", "--json", "--remote"}, true},
		{[]string{"collect", "--profile", "--remote"}, false}, {[]string{"collect", "--profile=--remote"}, false},
		{[]string{"collect", "--machine", "--remote", "--json"}, false},
		{[]string{"collect", "--", "--remote"}, false}, {[]string{"collect", "help", "--remote"}, false},
		{[]string{"collect", "--profile", "--remote", "--remote"}, true},
	} {
		if got := handoffCollectRemoteSelected(tc.args); got != tc.remote {
			t.Fatalf("route %q: %v != %v", tc.args, got, tc.remote)
		}
		var out, diagnostic bytes.Buffer
		code := run(append([]string{"handoff"}, tc.args...), &out, &diagnostic)
		if code != 2 || diagnostic.Len() != 0 {
			t.Fatalf("routing entered metadata/storage: %d %s", code, &diagnostic)
		}
		if tc.remote {
			handoffCollectRemoteTestRefused(t, code, handoffCollectRemoteTestDecode(t, out.Bytes()), 2, "usage")
		} else {
			handoffCollectTestRefused(t, code, handoffCollectTestDecode(t, out.Bytes()), 2, "usage")
		}
	}
	for _, remote := range []string{"--remote", "--remote=true", "-remote"} {
		for _, help := range []string{"help", "--help", "-h"} {
			args := []string{"collect", remote, help}
			code, r, _ := handoffCollectRemoteTestRun(t, args, handoffCollectRemoteTestDeps(t))
			if code != 0 || r.Help != handoffCollectRemoteHelp || r.Disposition != "offline_preview" || r.Error != nil || r.Preview != nil || r.Review != nil || r.Result != nil {
				t.Fatalf("remote help: %d %+v", code, r)
			}
			var out, diagnostic bytes.Buffer
			if code := run(append([]string{"handoff"}, args...), &out, &diagnostic); code != 0 || diagnostic.Len() != 0 || handoffCollectRemoteTestDecode(t, out.Bytes()).Help != handoffCollectRemoteHelp {
				t.Fatal("main lost remote help route")
			}
		}
	}
	for _, prefix := range [][]string{{"-C", "."}, {"--data-root", "/private/override"}, {"--state-root", "/private/override"}} {
		var out, diagnostic bytes.Buffer
		code := run(append(append([]string{}, prefix...), "handoff", "collect", "--remote", "help"), &out, &diagnostic)
		var r handoffResponse
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if code != 2 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "usage" || r.Plan != nil || r.Local != nil {
			t.Fatal("global root override bypassed main refusal", r)
		}
	}
}

func TestHandoffCollectRemoteUsageBeforeDependencies(t *testing.T) {
	hash := strings.Repeat("a", 64)
	cases := map[string][]string{"nil": nil, "wrong": {"send"}, "bare": {"collect"},
		"positional":               append(handoffCollectRemoteTestArgs(), "private-operand"),
		"terminator-operand":       append(handoffCollectRemoteTestArgs(), "--", "private-operand"),
		"missing-value":            append(handoffCollectRemoteTestArgs(), "--review-file"),
		"mixed-phases":             append(handoffCollectRemoteTestReviewArgs(hash), "--capture-remote"),
		"both-acks-missing-review": {"collect", "--remote", "--review-remote"},
		"invalid-bool":             append(handoffCollectRemoteTestArgs(), "--json=invalid")}
	base := handoffCollectRemoteTestArgs()
	for i := 2; i < len(base); i += 2 {
		name := strings.TrimPrefix(base[i], "--")
		if name != "capture-id" {
			cases["missing-"+name] = handoffCollectRemoteTestOption(base, name, nil)
		}
		empty := ""
		cases["empty-"+name] = handoffCollectRemoteTestOption(base, name, &empty)
	}
	for _, name := range []string{"remote", "review-remote", "capture-remote"} {
		args := base
		if name != "remote" {
			args = append(handoffCollectRemoteTestArgs(), "--"+name)
		}
		v := "false"
		cases["false-phase-"+name] = handoffCollectRemoteTestOption(args, name, &v)
	}
	for _, name := range []string{"operation-id", "capture-id"} {
		for _, value := range []string{"bad", "12345678-1234-1123-8123-123456789abc", strings.ToUpper(handoffTestOperationID)} {
			cases[name+value] = handoffCollectRemoteTestOption(base, name, &value)
		}
	}
	value := handoffTestOperationID
	cases["capture-is-operation"] = handoffCollectRemoteTestOption(base, "capture-id", &value)
	for _, value := range []string{"", "user@host", "host name", "-oProxyCommand=private", "host;private", "host\nprivate"} {
		cases["machine-"+value] = handoffCollectRemoteTestOption(base, "machine", &value)
	}
	for _, mode := range []string{"review", "capture"} {
		good := handoffCollectRemoteTestReviewArgs(hash)
		required := []string{"capture-id", "confirm-preview", "acknowledge-local-ready", "acknowledge-workspace"}
		if mode == "capture" {
			good = handoffCollectRemoteTestCaptureArgs(hash)
			required = []string{"capture-id", "review-file", "confirm-review", "acknowledge-local-ready", "acknowledge-workspace", "quiescent"}
		}
		for _, name := range required {
			cases[mode+"-missing-"+name] = handoffCollectRemoteTestOption(good, name, nil)
			values := []string{""}
			if strings.HasPrefix(name, "acknowledge") || name == "quiescent" {
				values = []string{"false"}
			} else if strings.HasPrefix(name, "confirm-") {
				values = append(values, "bad", strings.Repeat("A", 64), strings.Repeat("z", 64))
			}
			for _, value := range values {
				cases[mode+"-invalid-"+name+value] = handoffCollectRemoteTestOption(good, name, &value)
			}
		}
		cases[mode+"-both-acks-missing"] = handoffCollectRemoteTestOption(handoffCollectRemoteTestOption(good, "acknowledge-local-ready", nil), "acknowledge-workspace", nil)
	}
	for _, extra := range [][]string{{"--confirm-preview", hash}, {"--confirm-review", hash}, {"--review-file", "private"}, {"--acknowledge-local-ready"}, {"--acknowledge-workspace=false"}, {"--quiescent=false"}} {
		cases["offline-"+extra[0]] = append(handoffCollectRemoteTestArgs(), extra...)
	}
	for _, extra := range [][]string{{"--quiescent=false"}, {"--review-file", "private"}, {"--confirm-review", hash}} {
		cases["review-forbidden-"+extra[0]] = append(handoffCollectRemoteTestReviewArgs(hash), extra...)
	}
	cases["capture-preview"] = append(handoffCollectRemoteTestCaptureArgs(hash), "--confirm-preview", hash)
	for _, name := range []string{"collection-file", "stream-file", "recover-local", "backend", "platform", "ssh", "ssh-host", "ssh-path", "command", "options", "env", "data-root", "state-root", "C", "execute-local", "apply", "native-qualified", "qualification", "load-fn", "review-fn", "recover-fn", "storage-proof"} {
		cases["override-"+name] = append(handoffCollectRemoteTestArgs(), "--"+name, "private-operand")
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, r, data := handoffCollectRemoteTestRun(t, args, handoffCollectRemoteTestDeps(t))
			handoffCollectRemoteTestRefused(t, code, r, 2, "usage")
			if bytes.Contains(data, []byte("/not-read")) || bytes.Contains(data, []byte("private-operand")) {
				t.Fatal("usage echoed private selections")
			}
		})
	}
}

func TestHandoffCollectRemoteDuplicateSpellings(t *testing.T) {
	values := map[string]string{"confirm-preview": strings.Repeat("a", 64), "confirm-review": strings.Repeat("b", 64), "review-file": "private"}
	base := handoffCollectRemoteTestArgs()
	for i := 2; i < len(base); i += 2 {
		values[strings.TrimPrefix(base[i], "--")] = base[i+1]
	}
	for _, name := range []string{"remote", "review-remote", "capture-remote", "acknowledge-local-ready", "acknowledge-workspace", "quiescent", "json"} {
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
					args := handoffCollectRemoteTestArgs()
					switch name {
					case "review-remote", "confirm-preview", "acknowledge-local-ready", "acknowledge-workspace":
						args = handoffCollectRemoteTestReviewArgs(strings.Repeat("a", 64))
					case "capture-remote", "confirm-review", "review-file", "quiescent":
						args = handoffCollectRemoteTestCaptureArgs(strings.Repeat("b", 64))
					}
					for _, s := range args {
						if s == "--"+name {
							args = handoffCollectRemoteTestOption(args, name, nil)
							break
						}
					}
					args = append(append(args, first...), second...)
					code, r, _ := handoffCollectRemoteTestRun(t, args, handoffCollectRemoteTestDeps(t))
					handoffCollectRemoteTestRefused(t, code, r, 2, "usage")
				})
			}
		}
	}
}

func TestHandoffCollectRemoteProductionDependenciesAndOfflineAllocation(t *testing.T) {
	d := handoffCollectRemoteProduction()
	for name, pair := range map[string][2]any{"load": {d.load, collect.LoadRemoteInputs}, "preview": {d.preview, collect.PreviewRemote},
		"review": {d.review, collect.ReviewRemote}, "load-review": {d.loadReview, collect.LoadRemoteReview},
		"recover": {d.recover, collect.RecoverRemote}, "capture": {d.newCapture, worktree.NewOperationID}} {
		if reflect.ValueOf(pair[0]).Pointer() != reflect.ValueOf(pair[1]).Pointer() {
			t.Fatal("production dependency changed", name)
		}
	}
	in, _ := handoffCollectRemoteTestFixture(t)
	for _, explicit := range []bool{false, true} {
		for _, jsonFlag := range []bool{false, true} {
			d := handoffCollectRemoteTestInputDeps(t, in)
			load, loads, allocations := d.load, 0, 0
			d.load = func(p, m, o, c, r, policy, receipt, saved, config, root string) (collect.RemoteInputs, error) {
				loads++
				return load(p, m, o, c, r, policy, receipt, saved, config, root)
			}
			d.newCapture = func() (string, error) { allocations++; return in.CaptureID, nil }
			args := handoffCollectRemoteTestArgs()
			if !explicit {
				args = handoffCollectRemoteTestOption(args, "capture-id", nil)
			}
			if jsonFlag {
				args = append(args, "--json")
			}
			code, r, _ := handoffCollectRemoteTestRun(t, args, d)
			want, err := collect.PreviewRemote(in)
			wantAllocations := 1
			if explicit {
				wantAllocations = 0
			}
			if err != nil || code != 0 || loads != 2 || allocations != wantAllocations || !reflect.DeepEqual(r.Preview, &want) || r.Error != nil || r.Review != nil || r.Result != nil || r.Warning != handoffCollectRemoteOfflineWarning {
				t.Fatalf("offline capture reuse: %d loads=%d allocations=%d %+v", code, loads, allocations, r)
			}
			if r.Preview.Files != nil || r.Preview.Bytes != nil || r.Preview.ReadinessCurrent || r.Preview.SourceApplied || r.Preview.ReturnedCollectionKnown || r.Preview.SourceRootAvailabilityVerified {
				t.Fatal("offline preview invented observations")
			}
		}
	}
}

func TestHandoffCollectRemoteReviewBindingAndEightFieldSave(t *testing.T) {
	in, base := handoffCollectRemoteTestFixture(t)
	review := buildValidRemoteReview(t, in, base)
	d := handoffCollectRemoteTestInputDeps(t, in)
	load, loads, reviews := d.load, 0, 0
	d.load = func(p, m, o, c, r, policy, receipt, saved, config, root string) (collect.RemoteInputs, error) {
		loads++
		return load(p, m, o, c, r, policy, receipt, saved, config, root)
	}
	var captured context.Context
	d.review = func(ctx context.Context, current collect.RemoteInputs, confirm string, ackLocal, ackWorkspace bool) (collect.RemoteReview, error) {
		captured, reviews = ctx, reviews+1
		handoffSendTestDeadline(t, ctx, 90*time.Second)
		if loads != 2 || !reflect.DeepEqual(current, in) || confirm != review.Preview.Digest || !ackLocal || !ackWorkspace || current.CaptureID != in.CaptureID {
			t.Fatal("review lost full fresh selection or explicit consent")
		}
		return review, nil
	}
	code, r, data := handoffCollectRemoteTestRun(t, handoffCollectRemoteTestReviewArgs(review.Preview.Digest), d)
	if code != 0 || loads != 3 || reviews != 1 || captured.Err() != context.Canceled || r.Disposition != "review_only" || r.Warning != handoffCollectRemoteReviewWarning || !reflect.DeepEqual(r.Review, &review) || r.Preview != nil || r.Result != nil || r.Error != nil || r.Help != "" {
		t.Fatalf("review output: %d %+v", code, r)
	}
	decoded, err := collect.DecodeRemoteReview(bytes.NewReader(data))
	if err != nil || !reflect.DeepEqual(decoded, review) {
		t.Fatalf("eight-field CLI save does not roundtrip: %v", err)
	}
	if decoded.Preview.Files != nil || decoded.Preview.Bytes != nil || decoded.Intent.RootIdentity != in.SendReview.Plan.Root.Identity {
		t.Fatal("roundtrip invented counts or changed historical root identity")
	}
}

func TestHandoffCollectRemoteFreshnessAndConfirmations(t *testing.T) {
	in, base := handoffCollectRemoteTestFixture(t)
	review := buildValidRemoteReview(t, in, base)
	for _, mode := range []string{"offline", "review", "capture"} {
		for _, field := range []string{"policy", "transport", "receipt", "local-ready", "profile", "reload-error", "preview-error", "confirmation", "returned-preview"} {
			for _, at := range []int{2, 3} {
				if at == 3 && mode == "offline" || field == "confirmation" && (mode == "offline" || at == 3) || field == "returned-preview" && (mode != "review" || at != 3) {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%d", mode, field, at), func(t *testing.T) {
					d := handoffCollectRemoteTestInputDeps(t, in)
					load, loads, reviews := d.load, 0, 0
					d.load = func(p, m, o, c, r, policy, receipt, saved, config, root string) (collect.RemoteInputs, error) {
						loads++
						current, err := load(p, m, o, c, r, policy, receipt, saved, config, root)
						if loads == at {
							switch field {
							case "policy":
								current.Policy.Revision++
							case "transport":
								current.Transport.SSHDigest = strings.Repeat("f", 64)
							case "receipt":
								current.WorkspaceReceipt.Bytes++
							case "local-ready":
								current.LocalReady.PayloadReceipt.Bytes++
							case "profile":
								current.Profile.Revision++
							case "reload-error":
								return current, errors.New("/private/reload-secret")
							}
						}
						return current, err
					}
					if field == "preview-error" {
						d.preview = func(current collect.RemoteInputs) (collect.RemotePreview, error) {
							if loads == at {
								return collect.RemotePreview{}, errors.New("/private/preview-secret")
							}
							return collect.PreviewRemote(current)
						}
					}
					args := handoffCollectRemoteTestArgs()
					if mode == "review" {
						confirm := review.Preview.Digest
						if field == "confirmation" {
							confirm = review.Digest
						}
						args = handoffCollectRemoteTestReviewArgs(confirm)
						if at == 3 {
							d.review = func(context.Context, collect.RemoteInputs, string, bool, bool) (collect.RemoteReview, error) {
								reviews++
								out := review
								if field == "returned-preview" {
									out.Preview.Digest = strings.Repeat("f", 64)
								}
								return out, nil
							}
						}
					} else if mode == "capture" {
						confirm := review.Digest
						if field == "confirmation" {
							confirm, _ = review.Intent.Digest()
						}
						args = handoffCollectRemoteTestCaptureArgs(confirm)
						if at == 3 || field == "confirmation" {
							d.loadReview = func(string, collect.RemoteInputs) (collect.RemoteReview, error) { return review, nil }
						}
					}
					code, r, data := handoffCollectRemoteTestRun(t, args, d)
					handoffCollectRemoteTestRefused(t, code, r, 1, "stale")
					wantReviews := 0
					if mode == "review" && at == 3 {
						wantReviews = 1
					}
					if reviews != wantReviews || bytes.Contains(data, []byte("secret")) {
						t.Fatal("freshness leaked review or error details")
					}
				})
			}
		}
	}
}

func TestHandoffCollectRemoteCaptureBindingAndOutcomes(t *testing.T) {
	in, base := handoffCollectRemoteTestFixture(t)
	review := buildValidRemoteReview(t, in, base)
	for _, kind := range []string{"clean", "conflict", "unknown", "partial", "publication_unknown", "clean-error", "missing-recovery", "unverified-recovery", "missing-report", "source-applied", "empty"} {
		t.Run(kind, func(t *testing.T) {
			d := handoffCollectRemoteTestInputDeps(t, in)
			local, _ := handoffCollectTestInputs(t)
			result := handoffCollectTestResult(t, local)
			result.CaptureID, result.Recovery.CaptureID, result.Review.CaptureID = in.CaptureID, in.CaptureID, in.CaptureID
			result.Recovery.Directory = review.Preview.RecoveryDirectory
			var backendErr error
			wantError := "local_unknown"
			switch kind {
			case "clean":
				wantError = ""
			case "conflict":
				result.Disposition, result.Review.Disposition = "recovery_verified_conflicts", "conflict"
				backendErr, wantError = collect.ErrConflict, "conflict"
			case "unknown":
				result.Disposition, result.Review.Disposition = "recovery_verified_local_unknown", "unknown"
				backendErr = collect.ErrUnknown
			case "partial", "publication_unknown":
				result.Disposition, result.Recovery.Disposition, result.Review = kind, kind, nil
				backendErr, wantError = collect.ErrRecovery, "recovery"
				if kind == "publication_unknown" {
					backendErr, wantError = collect.ErrRecoveryPublication, "publication_unknown"
				}
			case "clean-error":
				backendErr, wantError = errors.New("private-backend-secret"), "collect"
			case "missing-recovery":
				result.Recovery = nil
			case "unverified-recovery":
				result.Recovery.Disposition = "partial"
			case "missing-report":
				result.Review = nil
			case "source-applied":
				result.SourceApplied = true
			case "empty":
				result = collect.Result{}
			}
			load, loads, savedLoads, captures := d.load, 0, 0, 0
			d.load = func(p, m, o, c, r, policy, receipt, saved, config, root string) (collect.RemoteInputs, error) {
				loads++
				return load(p, m, o, c, r, policy, receipt, saved, config, root)
			}
			d.loadReview = func(path string, current collect.RemoteInputs) (collect.RemoteReview, error) {
				savedLoads++
				if path != "/not-read/review" || loads != 2 || !reflect.DeepEqual(current, in) {
					t.Fatal("saved review read without fresh full selection")
				}
				return review, nil
			}
			var captured context.Context
			d.recover = func(ctx context.Context, current collect.RemoteInputs, saved collect.RemoteReview, confirm string, localAck, workspaceAck, quiet bool) (collect.Result, error) {
				captured, captures = ctx, captures+1
				handoffSendTestDeadline(t, ctx, 15*time.Minute)
				if loads != 3 || savedLoads != 1 || !reflect.DeepEqual(current, in) || !reflect.DeepEqual(saved, review) || confirm != review.Digest || !localAck || !workspaceAck || !quiet {
					t.Fatal("capture lost fresh inputs/full-review consent/both ACKs/quiescence")
				}
				if backendErr != nil {
					return result, fmt.Errorf("/private/native-secret: %w", backendErr)
				}
				return result, nil
			}
			code, r, data := handoffCollectRemoteTestRun(t, handoffCollectRemoteTestCaptureArgs(review.Digest), d)
			wantCode := 1
			if kind == "clean" {
				wantCode = 0
			}
			if code != wantCode || captures != 1 || captured.Err() != context.Canceled || r.Warning != handoffCollectRemoteCaptureWarning || r.Preview != nil || r.Review != nil || r.Help != "" {
				t.Fatalf("capture boundary: %d %+v", code, r)
			}
			if wantError == "" && r.Error != nil || wantError != "" && (r.Error == nil || r.Error.Code != wantError) {
				t.Fatalf("wrong error: %+v", r.Error)
			}
			if kind == "empty" {
				if r.Result != nil || r.Disposition != "refused" {
					t.Fatal("empty result became evidence")
				}
			} else {
				want := result
				if wantCode != 0 && want.Disposition == "recovery_verified_review_clean" {
					want.Disposition = "recovery_verified_local_unknown"
				}
				if !reflect.DeepEqual(r.Result, &want) || r.Disposition != want.Disposition {
					t.Fatal("result/verified recovery lost or falsely clean", r)
				}
			}
			if bytes.Contains(data, []byte("secret")) || bytes.Contains(data, []byte("/private/")) {
				t.Fatal("private backend details escaped")
			}
		})
	}
}

// handoffSendTestFixture checks the parent's disk-backed TMPDIR before the first
// t.TempDir. All documents are siblings of, never within, protected root leaves.
func handoffCollectRemoteTestFiles(t *testing.T) ([]string, collect.RemoteInputs, handoff.Export, map[string]any) {
	t.Helper()
	profile, s := handoffSendTestFixture(t)
	local, base := handoffCollectTestInputs(t)
	p := s.Profile
	p.Policy = local.Profile.Policy
	local.Profile, local.Policy.ProfileID = p, p.ID
	local.LocalReady.OperationPath = filepath.Join(p.OperationRoot, local.OperationID)
	local.LocalReady.WorktreePath = filepath.Join(p.WorktreeParent, "handoff-"+local.OperationID)
	local.LocalReady.PayloadReceipt.Directory = filepath.Join(local.LocalReady.OperationPath, "payload")
	root := filepath.Dir(profile)
	local.RecoveryRoot = filepath.Join(root, "absent-recovery")
	var err error
	base.PolicyDigest, err = p.PolicyDigest()
	if err != nil {
		t.Fatal(err)
	}
	in := handoffCollectRemoteTestInputs(t, local, base)
	values := map[string]any{
		"profile":          in.Profile,
		"local-ready-file": handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "local_ready", Warning: "separately observed successful original command", Local: &in.LocalReady},
		"policy-file":      in.Policy, "workspace-receipt-file": in.WorkspaceReceipt,
		"send-review-file": in.SendReview, "transport-config": in.Transport,
	}
	args, files := handoffCollectRemoteTestArgs(), map[string]any{}
	for flag, value := range values {
		path := filepath.Join(root, "remote-"+flag+".json")
		if flag == "profile" {
			path = profile
		}
		files[path] = value
		if err := os.WriteFile(path, handoffLocalTestJSON(t, value), 0600); err != nil {
			t.Fatal(err)
		}
		args = handoffCollectRemoteTestOption(args, flag, &path)
	}
	args = handoffCollectRemoteTestOption(args, "recovery-root", &in.RecoveryRoot)
	return args, in, base, files
}

func handoffCollectRemoteTestAbsent(t *testing.T, in collect.RemoteInputs, documents int) {
	t.Helper()
	for _, name := range []string{in.Profile.SourceDir, in.Profile.WorktreeParent, in.Profile.OperationRoot, in.Profile.LifecycleStateRoot,
		in.Profile.LifecycleDataRoot, in.RecoveryRoot, in.Transport.SSHPath, in.Transport.WorkDir, in.SendReview.Preview.Transport.WorkDir, in.SendReview.Preview.Transport.JournalRoot} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("offline/unsupported operation required or created %s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(in.RecoveryRoot))
	if err != nil || len(entries) != documents {
		t.Fatalf("unexpected fixture artifacts: %v %v", entries, err)
	}
}

func TestHandoffCollectRemoteProductionLoadCanonicalRecheck(t *testing.T) {
	args, in, _, files := handoffCollectRemoteTestFiles(t)
	handoffCollectRemoteTestAbsent(t, in, 6)
	d := handoffCollectRemoteTestDeps(t)
	d.load = collect.LoadRemoteInputs
	previews := 0
	d.preview = func(current collect.RemoteInputs) (collect.RemotePreview, error) {
		previews++
		if !reflect.DeepEqual(current, in) {
			t.Fatal("production loader changed ten selections")
		}
		if previews == 1 {
			for path, value := range files {
				data, err := json.MarshalIndent(value, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return collect.PreviewRemote(current)
	}
	code, r, _ := handoffCollectRemoteTestRun(t, args, d)
	want, err := collect.PreviewRemote(in)
	if err != nil || code != 0 || previews != 2 || !reflect.DeepEqual(r.Preview, &want) || r.Error != nil {
		t.Fatalf("canonical recheck: %d %+v", code, r)
	}
	handoffCollectRemoteTestAbsent(t, in, 6)
}

func TestHandoffCollectRemoteProductionEvidenceIsNotImplicitAcknowledgment(t *testing.T) {
	args, in, _, files := handoffCollectRemoteTestFiles(t)
	preview, err := collect.PreviewRemote(in)
	if err != nil {
		t.Fatal(err)
	}
	// A bare original workspace receipt is accepted as metadata, never as the
	// separately asserted sender completion or either CLI acknowledgment.
	for _, ack := range []string{"acknowledge-local-ready", "acknowledge-workspace"} {
		d := handoffCollectRemoteTestDeps(t)
		selected := append(append([]string{}, args...), "--review-remote", "--confirm-preview", preview.Digest, "--acknowledge-local-ready", "--acknowledge-workspace")
		selected = handoffCollectRemoteTestOption(selected, ack, nil)
		code, r, _ := handoffCollectRemoteTestRun(t, selected, d)
		handoffCollectRemoteTestRefused(t, code, r, 2, "usage")
	}
	for path, original := range files {
		if filepath.Base(path) != "remote-workspace-receipt-file.json" {
			continue
		}
		for _, replacement := range []any{in.SendReview, in.LocalReady, map[string]any{"receipt": in.WorkspaceReceipt}} {
			if err := os.WriteFile(path, handoffLocalTestJSON(t, replacement), 0600); err != nil {
				t.Fatal(err)
			}
			d := handoffCollectRemoteTestDeps(t)
			d.load, d.preview = collect.LoadRemoteInputs, collect.PreviewRemote
			code, r, _ := handoffCollectRemoteTestRun(t, args, d)
			if code != 1 || r.Error == nil || r.Preview != nil || r.Result != nil || r.Review != nil {
				t.Fatal("noncompletion document replaced original receipt", r)
			}
		}
		if err := os.WriteFile(path, handoffLocalTestJSON(t, original), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, oldPath := range in.Profile.Policy.Paths {
		current := in
		current.Policy.Paths = []string{}
		for _, name := range in.Policy.Paths {
			if name != oldPath {
				current.Policy.Paths = append(current.Policy.Paths, name)
			}
		}
		if _, err := collect.PreviewRemote(current); !errors.Is(err, collect.ErrPolicy) {
			t.Fatalf("historical path %s not explicitly required: %v", oldPath, err)
		}
	}
	if reflect.DeepEqual(in.Profile.Policy.Paths, in.Policy.Paths) || !strings.Contains(strings.Join(in.Policy.Paths, ","), "new.txt") {
		t.Fatal("fixture lacks explicit new-path approval")
	}
	local, base := handoffCollectTestInputs(t)
	digest, err := in.Policy.Digest(in.Profile)
	if err != nil {
		t.Fatal(err)
	}
	approval := handoff.Approval{Approved: true, Digest: digest, Paths: in.Profile.Policy.Paths}
	if err := local.Collection.ValidateAgainst(base, approval); !errors.Is(err, handoff.ErrPolicyRefused) {
		t.Fatalf("historical paths or returned names implicitly approved new.txt: %v", err)
	}
	handoffCollectRemoteTestAbsent(t, in, 6)
}

func TestHandoffCollectRemoteProductionClosedDocumentsAndFences(t *testing.T) {
	args, in, _, files := handoffCollectRemoteTestFiles(t)
	for path, value := range files {
		original := handoffLocalTestJSON(t, value)
		for _, kind := range []string{"unknown", "duplicate", "null", "trailing", "writable"} {
			t.Run(filepath.Base(path)+"/"+kind, func(t *testing.T) {
				data := append([]byte{}, original...)
				switch kind {
				case "unknown":
					data = append([]byte(`{"private_unknown":false,`), data[1:]...)
				case "duplicate":
					data = append([]byte(`{"contract":"private-duplicate",`), data[1:]...)
				case "null":
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(data, &fields); err != nil {
						t.Fatal(err)
					}
					fields["contract"] = json.RawMessage("null")
					data = handoffLocalTestJSON(t, fields)
				case "trailing":
					data = append(data, []byte(" {}")...)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if kind == "writable" {
					if err := os.Chmod(path, 0666); err != nil {
						t.Fatal(err)
					}
				}
				d := handoffCollectRemoteTestDeps(t)
				d.load, d.preview = collect.LoadRemoteInputs, collect.PreviewRemote
				code, r, output := handoffCollectRemoteTestRun(t, args, d)
				if code != 1 || r.Error == nil || r.Preview != nil || r.Review != nil || r.Result != nil || bytes.Contains(output, []byte("private-duplicate")) {
					t.Fatalf("unsafe document admitted or echoed: %d %+v", code, r)
				}
			})
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, root := range []string{in.Profile.SourceDir, in.Profile.WorktreeParent, in.Profile.OperationRoot,
		in.Profile.LifecycleStateRoot, in.Profile.LifecycleDataRoot, in.RecoveryRoot, in.Transport.WorkDir} {
		for _, flag := range []string{"local-ready-file", "workspace-receipt-file", "send-review-file", "policy-file"} {
			t.Run(filepath.Base(root)+"/"+flag, func(t *testing.T) {
				// Nested cfg/prof spellings do not make protected storage external.
				path := filepath.Join(root, "cfg", "prof", "private-input.json")
				selected := handoffCollectRemoteTestOption(args, flag, &path)
				d := handoffCollectRemoteTestDeps(t)
				d.load, d.preview = collect.LoadRemoteInputs, collect.PreviewRemote
				code, r, _ := handoffCollectRemoteTestRun(t, selected, d)
				handoffCollectRemoteTestRefused(t, code, r, 1, "input_file")
			})
		}
	}
	handoffCollectRemoteTestAbsent(t, in, 6)
}

func TestHandoffCollectRemoteSavedReviewAndLinuxPublicAdmission(t *testing.T) {
	args, in, base, _ := handoffCollectRemoteTestFiles(t)
	review := buildValidRemoteReview(t, in, base)
	for _, kind := range []string{"plain", "envelope", "stale-policy", "stale-config", "stale-receipt", "wrong-root", "intent-confirm"} {
		t.Run(kind, func(t *testing.T) {
			current := in
			data := handoffLocalTestJSON(t, review)
			switch kind {
			case "envelope":
				data = handoffLocalTestJSON(t, handoffCollectRemoteResponse{Contract: "ygg.handoff.collect-remote-cli.v1", Version: 1, Disposition: "review_only", Warning: handoffCollectRemoteReviewWarning, Review: &review})
			case "stale-policy":
				current.Policy.Revision++
			case "stale-config":
				current.Transport.SSHDigest = strings.Repeat("f", 64)
			case "stale-receipt":
				current.WorkspaceReceipt.Bytes++
			case "wrong-root":
				changed := review
				changed.Intent.RootIdentity = "9:9:9"
				data = handoffLocalTestJSON(t, changed)
			}
			path := filepath.Join(filepath.Dir(in.RecoveryRoot), "saved-remote-review.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			d := handoffCollectRemoteTestInputDeps(t, current)
			d.loadReview = collect.LoadRemoteReview
			calls := 0
			if kind == "plain" || kind == "envelope" {
				d.recover = func(ctx context.Context, fresh collect.RemoteInputs, saved collect.RemoteReview, confirm string, a, b, q bool) (collect.Result, error) {
					calls++
					if !reflect.DeepEqual(fresh, in) || !reflect.DeepEqual(saved, review) || confirm != review.Digest || !a || !b || !q {
						t.Fatal("loaded review lost expected historical root/full consent")
					}
					return collect.Result{}, collect.ErrUnsupported
				}
			}
			confirm := review.Digest
			if kind == "intent-confirm" {
				confirm, _ = review.Intent.Digest()
			}
			selected := handoffCollectRemoteTestCaptureArgs(confirm)
			selected = handoffCollectRemoteTestOption(selected, "review-file", &path)
			code, r, _ := handoffCollectRemoteTestRun(t, selected, d)
			if code != 1 || r.Error == nil || r.Preview != nil || r.Review != nil || r.Result != nil {
				t.Fatalf("saved-review boundary: %d %+v", code, r)
			}
			wantCalls := 0
			if kind == "plain" || kind == "envelope" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatal("stale review reached capture")
			}
		})
	}
	if runtime.GOOS != "linux" {
		return
	}
	path := filepath.Join(filepath.Dir(in.RecoveryRoot), "saved-remote-review.json")
	if err := os.WriteFile(path, handoffLocalTestJSON(t, review), 0600); err != nil {
		t.Fatal(err)
	}
	selected := append(append([]string{}, args...), "--capture-remote", "--review-file", path, "--confirm-review", review.Digest,
		"--acknowledge-local-ready", "--acknowledge-workspace", "--quiescent")
	var out, diagnostic bytes.Buffer
	code := run(append([]string{"handoff"}, selected...), &out, &diagnostic)
	r := handoffCollectRemoteTestDecode(t, out.Bytes())
	if code != 1 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "unsupported" || r.Disposition != "refused" || r.Preview != nil || r.Review != nil || r.Result == nil || r.Result.Disposition != "refused" || r.Result.Recovery != nil || r.Result.Review != nil || r.Result.SourceApplied {
		t.Fatalf("public Linux admission: %d %+v", code, r)
	}
	handoffCollectRemoteTestAbsent(t, in, 7)
}

func TestHandoffCollectRemoteSanitizedBoundaryErrors(t *testing.T) {
	in, base := handoffCollectRemoteTestFixture(t)
	review := buildValidRemoteReview(t, in, base)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{collect.ErrApproval, "approval"}, {collect.ErrStale, "stale"}, {collect.ErrBounds, "bounds"},
		{collect.ErrUnsupported, "unsupported"}, {collect.ErrFile, "input_file"}, {collect.ErrPolicy, "policy"},
		{collect.ErrLocalReady, "local_ready"}, {collect.ErrRecovery, "recovery"}, {collect.ErrRecoveryPrivacy, "recovery_privacy"},
		{collect.ErrRecoveryPublication, "publication_unknown"}, {collect.ErrRecoveryExists, "existing_recovery"},
		{collect.ErrStorage, "storage"}, {collect.ErrConflict, "conflict"}, {collect.ErrUnknown, "local_unknown"},
		{context.Canceled, "canceled"}, {context.DeadlineExceeded, "timeout"}, {errors.New("private-error"), "collect"},
	} {
		for _, stage := range []string{"allocation", "load", "preview", "reload", "review", "load-review", "recover"} {
			t.Run(stage+"/"+tc.code, func(t *testing.T) {
				d := handoffCollectRemoteTestInputDeps(t, in)
				private := fmt.Errorf("/private/secret-input: %w", tc.err)
				args, want := handoffCollectRemoteTestArgs(), tc.code
				switch stage {
				case "allocation":
					args = handoffCollectRemoteTestOption(args, "capture-id", nil)
					d.newCapture = func() (string, error) { return "", private }
				case "load":
					d.load = func(string, string, string, string, string, string, string, string, string, string) (collect.RemoteInputs, error) {
						return in, private
					}
				case "preview":
					d.preview = func(collect.RemoteInputs) (collect.RemotePreview, error) { return review.Preview, private }
				case "reload":
					load, loads := d.load, 0
					d.load = func(p, m, o, c, r, policy, receipt, saved, config, root string) (collect.RemoteInputs, error) {
						loads++
						if loads == 2 {
							return in, private
						}
						return load(p, m, o, c, r, policy, receipt, saved, config, root)
					}
					want = "stale"
				case "review":
					args = handoffCollectRemoteTestReviewArgs(review.Preview.Digest)
					d.review = func(context.Context, collect.RemoteInputs, string, bool, bool) (collect.RemoteReview, error) {
						return review, private
					}
				case "load-review", "recover":
					args = handoffCollectRemoteTestCaptureArgs(review.Digest)
					d.loadReview = func(string, collect.RemoteInputs) (collect.RemoteReview, error) {
						if stage == "load-review" {
							return review, private
						}
						return review, nil
					}
					if stage == "recover" {
						d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
							return collect.Result{}, private
						}
					}
				}
				code, r, data := handoffCollectRemoteTestRun(t, args, d)
				handoffCollectRemoteTestRefused(t, code, r, 1, want)
				if bytes.Contains(data, []byte("secret")) || bytes.Contains(data, []byte("private-error")) || bytes.Contains(data, []byte("/not-read")) {
					t.Fatal("private arguments/errors echoed")
				}
			})
		}
	}
}

func TestHandoffCollectRemoteOutputFailureAndBounds(t *testing.T) {
	in, base := handoffCollectRemoteTestFixture(t)
	review := buildValidRemoteReview(t, in, base)
	for _, phase := range []string{"help", "capture"} {
		for _, short := range []bool{false, true} {
			d := handoffCollectRemoteTestDeps(t)
			args, calls := []string{"collect", "--remote", "help"}, 0
			if phase == "capture" {
				d = handoffCollectRemoteTestInputDeps(t, in)
				args = handoffCollectRemoteTestCaptureArgs(review.Digest)
				d.loadReview = func(string, collect.RemoteInputs) (collect.RemoteReview, error) { return review, nil }
				d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
					calls++
					local, _ := handoffCollectTestInputs(t)
					return handoffCollectTestResult(t, local), nil
				}
			}
			var diagnostic bytes.Buffer
			code := runHandoffCollectRemote(args, handoffSendTestWriter{short: short}, &diagnostic, d)
			wantCalls := 0
			if phase == "capture" {
				wantCalls = 1
			}
			if code != 1 || calls != wantCalls || diagnostic.String() != "ygg: remote Collect output unavailable; preserve recovery evidence without replay\n" {
				t.Fatalf("output failure claimed success/ACK: %d %s", code, &diagnostic)
			}
		}
	}
	for _, kind := range []string{"preview", "review", "result-rows", "result-metadata"} {
		t.Run(kind, func(t *testing.T) {
			d := handoffCollectRemoteTestInputDeps(t, in)
			args := handoffCollectRemoteTestArgs()
			huge := strings.Repeat("x", collect.MaxRemoteReviewBytes)
			local, _ := handoffCollectTestInputs(t)
			result := handoffCollectTestResult(t, local)
			switch kind {
			case "preview":
				d.preview = func(collect.RemoteInputs) (collect.RemotePreview, error) {
					p := review.Preview
					p.CurrentPolicy.Paths = []string{huge}
					return p, nil
				}
			case "review":
				args = handoffCollectRemoteTestReviewArgs(review.Preview.Digest)
				d.review = func(context.Context, collect.RemoteInputs, string, bool, bool) (collect.RemoteReview, error) {
					r := review
					r.HelperReview.ScopeWarnings = []string{huge}
					return r, nil
				}
			default:
				args = handoffCollectRemoteTestCaptureArgs(review.Digest)
				d.loadReview = func(string, collect.RemoteInputs) (collect.RemoteReview, error) { return review, nil }
				if kind == "result-rows" {
					result.Review.Rows = []collect.Row{{Path: huge}}
				} else {
					result.OperationID = huge
				}
				d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
					return result, nil
				}
			}
			code, r, _ := handoffCollectRemoteTestRun(t, args, d)
			if code != 1 || r.Error == nil || r.Error.Code != "bounds" || r.Preview != nil || r.Review != nil {
				t.Fatalf("unbounded response: %d %+v", code, r)
			}
			switch kind {
			case "preview", "review":
				handoffCollectRemoteTestRefused(t, code, r, 1, "bounds")
			case "result-rows":
				if r.Disposition != "recovery_verified_local_unknown" || r.Result == nil || r.Result.Review != nil || !reflect.DeepEqual(r.Result.Recovery, result.Recovery) {
					t.Fatal("bounds erased verified receipt or claimed clean")
				}
			case "result-metadata":
				if r.Disposition != "unknown" || r.Result != nil {
					t.Fatal("unreportable effects became refusal/success")
				}
			}
		})
	}
}
