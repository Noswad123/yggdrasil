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
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
	handoffsend "yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/worktree"
)

const handoffSendTestAttempt = "44444444-4444-4444-8444-444444444444"

func handoffSendTestDecode(t *testing.T, data []byte) handoffSendResponse {
	t.Helper()
	if len(data) == 0 || len(data) > handoffsend.MaxReviewBytes || data[len(data)-1] != '\n' {
		t.Fatal("missing, oversized or unterminated send JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var r handoffSendResponse
	if err := d.Decode(&r); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatalf("expected exactly one JSON envelope: %v", err)
	}
	if r.Contract != "ygg.handoff.send-cli.v1" || r.Version != 1 || r.Warning == "" {
		t.Fatalf("invalid send envelope: %+v", r)
	}
	return r
}

// Every seam fails closed unless a test explicitly supplies its expected work.
func handoffSendTestDeps(t *testing.T) handoffSendDeps {
	t.Helper()
	return handoffSendDeps{
		load: func(string, string, string, string, string, string) (handoffsend.Inputs, error) {
			t.Fatal("unexpected input load")
			return handoffsend.Inputs{}, nil
		},
		preview: func(handoffsend.Inputs) (handoffsend.IntentPreview, error) {
			t.Fatal("unexpected preview")
			return handoffsend.IntentPreview{}, nil
		},
		probe: func(context.Context, handoffsend.Inputs, string, bool) (handoffsend.Review, error) {
			t.Fatal("unexpected metadata probe")
			return handoffsend.Review{}, nil
		},
		loadReview: func(string, handoffsend.Inputs) (handoffsend.Review, error) {
			t.Fatal("unexpected review load")
			return handoffsend.Review{}, nil
		},
		execute: func(context.Context, handoffsend.Inputs, handoffsend.Review, string, bool, bool) (coordinator.Result, error) {
			t.Fatal("unexpected execution")
			return coordinator.Result{}, nil
		},
		newAttempt: func() (string, error) {
			t.Fatal("unexpected attempt allocation")
			return "", nil
		},
	}
}

func handoffSendTestArgs() []string {
	return []string{"send", "--profile", "/not-read/profile", "--machine", "declared-only.invalid",
		"--operation-id", handoffTestOperationID, "--local-ready-file", "/not-read/ready",
		"--transport-config", "/not-read/transport", "--attempt-id", handoffSendTestAttempt}
}

func handoffSendTestProbeArgs(digest string) []string {
	return append(handoffSendTestArgs(), "--probe-metadata", "--confirm-preview", digest, "--acknowledge-local-ready")
}

func handoffSendTestExecuteArgs(digest string) []string {
	return append(handoffSendTestArgs(), "--execute", "--plan-file", "/not-read/review", "--confirm-plan", digest,
		"--acknowledge-local-ready", "--quiescent")
}

func handoffSendTestRun(t *testing.T, args []string, deps handoffSendDeps) (int, handoffSendResponse, []byte) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := runHandoffSend(args, &out, &diagnostic, deps)
	if diagnostic.Len() != 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostic)
	}
	return code, handoffSendTestDecode(t, out.Bytes()), out.Bytes()
}

func handoffSendTestRefused(t *testing.T, code int, r handoffSendResponse, wantCode int, want string) {
	t.Helper()
	if code != wantCode || r.Disposition != "refused" || r.Error == nil || r.Error.Code != want || r.Preview != nil || r.Review != nil || r.Result != nil {
		t.Fatalf("code=%d response=%+v; want refusal %d/%s", code, r, wantCode, want)
	}
}

func TestHandoffSendHelpAndDispatch(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	for _, help := range []string{"help", "--help", "-h"} {
		args := []string{"send", help}
		code, r, _ := handoffSendTestRun(t, args, handoffSendTestDeps(t))
		if code != 0 || r.Help != handoffSendHelp || r.Disposition != "offline_preview" || r.Error != nil || r.Preview != nil || r.Review != nil || r.Result != nil {
			t.Fatalf("help: %d %+v", code, r)
		}
		var out, diagnostic bytes.Buffer
		if code := run(append([]string{"handoff"}, args...), &out, &diagnostic); code != 0 || diagnostic.Len() != 0 {
			t.Fatalf("main help entered private storage: %d %s", code, &diagnostic)
		}
		if got := handoffSendTestDecode(t, out.Bytes()); got.Help != handoffSendHelp {
			t.Fatal("main dispatched help to Start")
		}
	}
	for _, flag := range []string{"--execute-local", "--execute-local=true", "--execute-local=false"} {
		var out, diagnostic bytes.Buffer
		code := run([]string{"handoff", "send", flag}, &out, &diagnostic)
		handoffSendTestRefused(t, code, handoffSendTestDecode(t, out.Bytes()), 2, "usage")
		if diagnostic.Len() != 0 {
			t.Fatal("send entered Start or private-store dispatch")
		}
	}
	for _, prefix := range [][]string{{"-C", "."}, {"--data-root", "/not-read"}, {"--state-root", "/not-read"}} {
		var out, diagnostic bytes.Buffer
		args := append(append([]string{}, prefix...), "handoff", "send", "help")
		code := run(args, &out, &diagnostic)
		var r handoffResponse
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if code != 2 || diagnostic.Len() != 0 || r.Error == nil || r.Error.Code != "usage" || r.Plan != nil || r.Local != nil {
			t.Fatalf("global override accepted: %d %+v", code, r)
		}
	}
}

func TestHandoffSendUsageBeforeDependencies(t *testing.T) {
	hash := strings.Repeat("a", 64)
	cases := map[string][]string{
		"no-action": nil, "wrong-action": {"start"}, "bare": {"send"}, "help-extra": {"send", "help", "extra"},
		"positional": append(handoffSendTestArgs(), "extra"), "terminator": append(handoffSendTestArgs(), "--"),
		"mutually-exclusive": append(handoffSendTestProbeArgs(hash), "--execute"),
		"probe-false":        append(handoffSendTestArgs(), "--probe-metadata=false"),
		"execute-false":      append(handoffSendTestArgs(), "--execute=false"),
		"invalid-bool":       append(handoffSendTestArgs(), "--json=maybe"),
		"missing-value":      append(handoffSendTestArgs(), "--plan-file"),
	}
	for _, flag := range []string{"profile", "machine", "operation-id", "local-ready-file", "transport-config"} {
		base := handoffSendTestArgs()
		for i := 1; i < len(base); i += 2 {
			if base[i] == "--"+flag {
				cases["missing-"+flag] = append(append([]string{}, base[:i]...), base[i+2:]...)
				base[i+1] = ""
				cases["empty-"+flag] = base
				break
			}
		}
	}
	for _, value := range []string{"bad", strings.ToUpper(handoffTestOperationID), handoffTestOperationID, ""} {
		args := handoffSendTestArgs()
		args[len(args)-1] = value
		cases["attempt-"+value] = args
	}
	for _, value := range []string{"not-a-uuid", "12345678-1234-1123-8123-123456789abc", strings.ToUpper(handoffTestOperationID)} {
		args := handoffSendTestArgs()
		args[6] = value
		cases["operation-"+value] = args
	}
	for _, value := range []string{"", "-oProxyCommand=unsafe", "host name", "user@host", "host;command"} {
		args := handoffSendTestArgs()
		args[4] = value
		cases["machine-"+value] = args
	}
	for _, mode := range []string{"probe", "execute"} {
		var good []string
		if mode == "probe" {
			good = handoffSendTestProbeArgs(hash)
		} else {
			good = handoffSendTestExecuteArgs(hash)
		}
		for _, flag := range []string{"attempt-id", "acknowledge-local-ready", "confirm-preview", "confirm-plan", "quiescent", "plan-file"} {
			for i := 1; i < len(good); i++ {
				if good[i] != "--"+flag {
					continue
				}
				n := 2
				if flag == "acknowledge-local-ready" || flag == "quiescent" {
					n = 1
				}
				cases[mode+"-missing-"+flag] = append(append([]string{}, good[:i]...), good[i+n:]...)
				if n == 1 {
					args := append([]string{}, good...)
					args[i] += "=false"
					cases[mode+"-false-"+flag] = args
				} else {
					values := []string{""}
					if strings.HasPrefix(flag, "confirm-") {
						values = append(values, "abc", strings.Repeat("z", 64), strings.Repeat("A", 64))
					}
					for _, value := range values {
						args := append([]string{}, good...)
						args[i+1] = value
						cases[mode+"-invalid-"+flag+"-"+value] = args
					}
				}
			}
		}
	}
	for _, extra := range [][]string{{"--acknowledge-local-ready"}, {"--acknowledge-local-ready=false"}, {"--quiescent=false"}, {"--confirm-preview", hash}, {"--confirm-plan", hash}, {"--plan-file", "review"}} {
		cases["offline-"+strings.Join(extra, "=")] = append(handoffSendTestArgs(), extra...)
	}
	for _, extra := range [][]string{{"--quiescent"}, {"--plan-file", "review"}, {"--confirm-plan", hash}} {
		cases["probe-forbidden-"+extra[0]] = append(handoffSendTestProbeArgs(hash), extra...)
	}
	cases["execute-preview"] = append(handoffSendTestExecuteArgs(hash), "--confirm-preview", hash)
	for _, option := range []string{"ssh", "ssh-host", "ssh-path", "options", "env", "command", "platform", "catalog", "data-root", "state-root", "C", "execute-local", "apply", "native-qualified", "qualification", "probe-fn", "execute-fn"} {
		cases["override-"+option] = append(handoffSendTestArgs(), "--"+option, "unsafe")
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, r, data := handoffSendTestRun(t, args, handoffSendTestDeps(t))
			handoffSendTestRefused(t, code, r, 2, "usage")
			if bytes.Contains(data, []byte("/not-read")) || bytes.Contains(data, []byte("unsafe")) {
				t.Fatal("usage leaked private arguments")
			}
		})
	}
}

func TestHandoffSendDuplicateFlagsAllSpellings(t *testing.T) {
	values := map[string]string{"profile": "p", "machine": "host", "operation-id": handoffTestOperationID,
		"attempt-id": handoffSendTestAttempt, "local-ready-file": "r", "transport-config": "c",
		"confirm-preview": strings.Repeat("a", 64), "plan-file": "review", "confirm-plan": strings.Repeat("a", 64)}
	for _, name := range []string{"probe-metadata", "execute", "acknowledge-local-ready", "quiescent", "json"} {
		values[name] = "true"
	}
	for name, value := range values {
		forms := [][]string{{"-" + name, value}, {"--" + name, value}, {"-" + name + "=" + value}, {"--" + name + "=" + value}}
		boolean := value == "true"
		if boolean {
			forms[0], forms[1] = forms[0][:1], forms[1][:1]
		}
		for i, first := range forms {
			for j, second := range forms {
				t.Run(fmt.Sprintf("%s/%d-%d", name, i, j), func(t *testing.T) {
					args := handoffSendTestArgs()
					for k := 1; k < len(args); k += 2 {
						if args[k] == "--"+name {
							args = append(append([]string{}, args[:k]...), args[k+2:]...)
							break
						}
					}
					args = append(args, first...)
					args = append(args, second...)
					code, r, _ := handoffSendTestRun(t, args, handoffSendTestDeps(t))
					handoffSendTestRefused(t, code, r, 2, "usage")
				})
			}
		}
	}
}

func handoffSendTestFixture(t *testing.T) (string, handoffsend.Inputs) {
	t.Helper()
	// The parent test invocation owns disk verification and TMPDIR setup. Never
	// silently fall back to the OS RAM-backed temporary directory.
	tmp, err := filepath.EvalSymlinks(os.Getenv("TMPDIR"))
	if os.Getenv("TMPDIR") == "" || err != nil || !filepath.IsAbs(tmp) {
		t.Skip("parent must supply verified disk-backed TMPDIR")
	}
	for _, blocked := range []string{"/tmp", "/dev/shm"} {
		if tmp == blocked || strings.HasPrefix(tmp, blocked+"/") {
			t.Skip("parent must supply disk-backed TMPDIR outside /tmp and /dev/shm")
		}
	}
	file, p := handoffTestProfile(t)
	base := filepath.Dir(file)
	op := filepath.Join(p.OperationRoot, handoffTestOperationID)
	r := start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: handoffTestOperationID,
		OperationPath: op, WorktreePath: filepath.Join(p.WorktreeParent, "handoff-"+handoffTestOperationID),
		Git: "succeeded", Payload: "succeeded", LifecycleDisposition: "succeeded",
		PayloadReceipt: &payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: handoffTestOperationID,
			Directory: filepath.Join(op, "payload"), ManifestDigest: strings.Repeat("e", 64), Files: len(p.Policy.Paths)}}
	in := handoffsend.Inputs{Profile: p, OperationID: handoffTestOperationID, AttemptID: handoffSendTestAttempt, LocalReady: r,
		Transport: handoffsend.Config{Contract: handoffsend.ConfigContract, Version: 1, Machine: p.Remote.SSHHost,
			SSHPath: filepath.Join(base, "absent-ssh"), SSHDigest: strings.Repeat("a", 64),
			RemoteHelperPath: "/synthetic/helper", RemoteHelperDigest: strings.Repeat("b", 64),
			WorkDir: filepath.Join(base, "absent-work"), HomeDir: base, JournalRoot: filepath.Join(base, "absent-journal")}}
	if _, err := handoffsend.Preview(in); err != nil {
		t.Fatalf("invalid synthetic LocalReady/inputs: %v", err)
	}
	return file, in
}

func handoffSendTestInputDeps(t *testing.T, in handoffsend.Inputs) handoffSendDeps {
	t.Helper()
	d := handoffSendTestDeps(t)
	d.load = func(profile, machine, operation, attempt, ready, transport string) (handoffsend.Inputs, error) {
		if profile != "/not-read/profile" || machine != in.Profile.Remote.SSHHost || operation != in.OperationID || attempt != in.AttemptID || ready != "/not-read/ready" || transport != "/not-read/transport" {
			t.Fatalf("selection changed: %q %q %q %q %q %q", profile, machine, operation, attempt, ready, transport)
		}
		return handoffsend.SnapshotInputs(in), nil
	}
	d.preview = handoffsend.Preview
	return d
}

func buildValidSendReview(t *testing.T, in handoffsend.Inputs) handoffsend.Review {
	t.Helper()
	v, err := handoffsend.Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	caps := helper.Capabilities{Commands: []string{"capabilities", "verify-stream", "inspect-root", "receive"},
		TransferVersion: transfer.Version, ManifestContract: handoff.Contract, VerificationContract: transfer.VerificationContract,
		ActualEOFRequired: true, DestinationReceive: true, MaxManifestBytes: handoff.MaxManifestBytes,
		MaxFiles: handoff.MaxFiles, MaxFileBytes: handoff.MaxFileBytes, MaxTotalBytes: handoff.MaxTotalBytes,
		MaxResponseBytes: helper.MaxResponseBytes, AttemptSeconds: 900, OS: "linux", Arch: "amd64", ReceiveContract: helper.ReceiveContract,
		ReceiveQualification: "synthetic_only_native_pending", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	p := coordinator.SendPlan{Contract: coordinator.PlanContract, Version: 1, Disposition: "review_only", AttemptID: in.AttemptID,
		ProfileDigest: v.ProfileDigest, Peer: peer.Identity{ID: "synthetic-peer", HelperDigest: in.Transport.RemoteHelperDigest},
		Root: destination.RootRef{Path: in.Profile.Remote.Root, Identity: "0:1:2"}, JournalRoot: in.Transport.JournalRoot, LocalRoots: v.LocalRoots,
		Source: payload.RootRef{Path: in.Profile.OperationRoot, Identity: strings.Repeat("c", 64)}, OperationID: in.OperationID,
		WorkspaceID: "22222222-2222-4222-8222-222222222222", Incarnation: "33333333-3333-4333-8333-333333333333",
		ManifestDigest: in.LocalReady.PayloadReceipt.ManifestDigest, PolicyDigest: v.PolicyDigest, Files: v.Files, Bytes: v.Bytes,
		Capabilities: caps, Inspection: helper.RootInspection{Identity: "0:1:2", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()},
		ExecutionQualification: "blocked_native_qualification"}
	p.Digest, err = coordinator.PlanDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	r := handoffsend.Review{Contract: handoffsend.ReviewContract, Version: 1, Disposition: "review_only", Preview: v, Plan: p}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(handoffLocalTestJSON(t, r), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "digest")
	r.Digest = handoffLocalTestHash(handoffLocalTestJSON(t, fields))
	if err := handoffsend.ValidateReview(r); err != nil {
		t.Fatalf("invalid synthetic send review: %v", err)
	}
	return r
}

func TestHandoffSendProductionDependenciesAreFixed(t *testing.T) {
	d := handoffSendProduction()
	for name, pair := range map[string][2]any{
		"load": {d.load, handoffsend.LoadInputs}, "preview": {d.preview, handoffsend.Preview},
		"probe": {d.probe, handoffsend.Probe}, "review": {d.loadReview, handoffsend.LoadReview},
		"execute": {d.execute, handoffsend.Execute}, "attempt": {d.newAttempt, worktree.NewOperationID},
	} {
		if reflect.ValueOf(pair[0]).Pointer() != reflect.ValueOf(pair[1]).Pointer() {
			t.Fatalf("production %s dependency changed", name)
		}
	}
}

func TestHandoffSendOfflinePreviewAndAttemptAllocation(t *testing.T) {
	_, in := handoffSendTestFixture(t)
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			d := handoffSendTestInputDeps(t, in)
			loads, previews, attempts := 0, 0, 0
			load := d.load
			d.load = func(p, m, o, a, r, c string) (handoffsend.Inputs, error) {
				loads++
				return load(p, m, o, a, r, c)
			}
			d.preview = func(current handoffsend.Inputs) (handoffsend.IntentPreview, error) {
				previews++
				if !reflect.DeepEqual(current, in) {
					t.Fatal("preview did not receive full selected inputs")
				}
				return handoffsend.Preview(current)
			}
			d.newAttempt = func() (string, error) { attempts++; return in.AttemptID, nil }
			args := handoffSendTestArgs()
			if !explicit {
				args = args[:len(args)-2]
			}
			code, r, _ := handoffSendTestRun(t, args, d)
			wantAttempts := 1
			if explicit {
				wantAttempts = 0
			}
			want, err := handoffsend.Preview(in)
			if err != nil || code != 0 || r.Error != nil || r.Disposition != "offline_preview" || r.Warning != handoffSendOfflineWarning || !reflect.DeepEqual(r.Preview, &want) || r.Review != nil || r.Result != nil || loads != 2 || previews != 2 || attempts != wantAttempts {
				t.Fatalf("offline preview: code=%d loads=%d previews=%d attempts=%d response=%+v", code, loads, previews, attempts, r)
			}
		})
	}
}

func TestHandoffSendProductionOfflineFilesAndCanonicalRecheck(t *testing.T) {
	file, in := handoffSendTestFixture(t)
	base := filepath.Dir(file)
	ready, config := filepath.Join(base, "ready.json"), filepath.Join(base, "ssh.json")
	envelope := handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "local_ready", Warning: "synthetic observed success", Local: &in.LocalReady}
	for name, value := range map[string]any{ready: envelope, config: in.Transport} {
		if err := os.WriteFile(name, handoffLocalTestJSON(t, value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	absent := []string{in.Profile.SourceDir, in.Profile.WorktreeParent, in.Profile.OperationRoot, in.Profile.LifecycleStateRoot,
		in.Profile.LifecycleDataRoot, in.Transport.SSHPath, in.Transport.WorkDir, in.Transport.JournalRoot}
	for _, name := range absent {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("fixture path exists: %s: %v", name, err)
		}
	}
	d := handoffSendTestDeps(t)
	d.load = handoffsend.LoadInputs
	previews := 0
	d.preview = func(current handoffsend.Inputs) (handoffsend.IntentPreview, error) {
		previews++
		if !reflect.DeepEqual(current, in) {
			t.Fatal("production loader changed selections")
		}
		if previews == 1 {
			for name, value := range map[string]any{file: in.Profile, ready: envelope, config: in.Transport} {
				data, err := json.MarshalIndent(value, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, append(data, '\n'), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return handoffsend.Preview(current)
	}
	args := handoffSendTestArgs()
	args[2], args[8], args[10] = file, ready, config
	code, r, _ := handoffSendTestRun(t, args, d)
	if code != 0 || r.Preview == nil || r.Error != nil || previews != 2 {
		t.Fatalf("canonical reload failed: %d %+v", code, r)
	}
	for _, name := range absent {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("offline preview created/probed required artifact %s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 3 {
		t.Fatalf("offline preview created artifacts: %v %v", entries, err)
	}
}

func handoffSendTestDeadline(t *testing.T, ctx context.Context, duration time.Duration) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	remaining := time.Until(deadline)
	if !ok || ctx.Err() != nil || remaining <= duration-time.Second || remaining > duration {
		t.Fatalf("expected live %s context, got %s (%v)", duration, remaining, ctx.Err())
	}
}

func TestHandoffSendProbeBindingAndSavedEnvelope(t *testing.T) {
	_, in := handoffSendTestFixture(t)
	review := buildValidSendReview(t, in)
	d := handoffSendTestInputDeps(t, in)
	loads, probes := 0, 0
	load := d.load
	d.load = func(p, m, o, a, r, c string) (handoffsend.Inputs, error) { loads++; return load(p, m, o, a, r, c) }
	var captured context.Context
	d.probe = func(ctx context.Context, current handoffsend.Inputs, confirm string, ack bool) (handoffsend.Review, error) {
		probes++
		captured = ctx
		handoffSendTestDeadline(t, ctx, 90*time.Second)
		if loads != 2 || !reflect.DeepEqual(current, in) || confirm != review.Preview.Digest || !ack || current.AttemptID != handoffSendTestAttempt {
			t.Fatal("probe ran without fresh exact selection/confirmation/acknowledgment")
		}
		return review, nil
	}
	code, r, data := handoffSendTestRun(t, handoffSendTestProbeArgs(review.Preview.Digest), d)
	if code != 0 || probes != 1 || loads != 3 || r.Disposition != "review_only" || r.Warning != handoffSendProbeWarning || !reflect.DeepEqual(r.Review, &review) || r.Preview != nil || r.Result != nil || r.Error != nil || r.Help != "" {
		t.Fatalf("probe result: %d %+v", code, r)
	}
	if captured.Err() != context.Canceled {
		t.Fatal("probe context was not canceled on return")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 8 {
		t.Fatalf("saved success must have exactly eight fields: %v", fields)
	}
	for _, name := range []string{"contract", "version", "disposition", "warning", "preview", "review", "result", "error"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("missing successful envelope member %s", name)
		}
	}
	decoded, err := handoffsend.DecodeReview(bytes.NewReader(data))
	if err != nil || !reflect.DeepEqual(decoded, review) {
		t.Fatalf("successful CLI output cannot be saved as review: %v", err)
	}
}

func TestHandoffSendFreshInputAndConfirmationRefusals(t *testing.T) {
	_, in := handoffSendTestFixture(t)
	review := buildValidSendReview(t, in)
	for _, kind := range []string{"offline-changed", "probe-confirm", "probe-pre-changed", "probe-post-changed", "probe-review-changed", "execute-confirm", "execute-pre-changed", "execute-post-changed"} {
		t.Run(kind, func(t *testing.T) {
			d := handoffSendTestInputDeps(t, in)
			loads, probes, reviews := 0, 0, 0
			load := d.load
			d.load = func(p, m, o, a, r, c string) (handoffsend.Inputs, error) {
				loads++
				current, err := load(p, m, o, a, r, c)
				at := 2
				if kind == "probe-post-changed" || kind == "execute-post-changed" {
					at = 3
				}
				if strings.HasSuffix(kind, "changed") && kind != "probe-review-changed" && loads == at {
					current.Profile.Revision++
				}
				return current, err
			}
			args := handoffSendTestArgs()
			if strings.HasPrefix(kind, "probe") {
				confirm := review.Preview.Digest
				if kind == "probe-confirm" {
					confirm = review.Digest // A valid full-review digest is not preview consent.
				}
				args = handoffSendTestProbeArgs(confirm)
			}
			if kind == "probe-post-changed" || kind == "probe-review-changed" {
				d.probe = func(context.Context, handoffsend.Inputs, string, bool) (handoffsend.Review, error) {
					probes++
					result := review
					if kind == "probe-review-changed" {
						result.Preview.Digest = strings.Repeat("f", 64)
					}
					return result, nil
				}
			}
			if strings.HasPrefix(kind, "execute") {
				confirm := review.Digest
				if kind == "execute-confirm" {
					confirm = review.Plan.Digest // Nested plan confirmation is insufficient.
				}
				args = handoffSendTestExecuteArgs(confirm)
				d.loadReview = func(path string, current handoffsend.Inputs) (handoffsend.Review, error) {
					reviews++
					return review, nil
				}
			}
			code, r, _ := handoffSendTestRun(t, args, d)
			want := "stale"
			if strings.HasSuffix(kind, "confirm") {
				want = "approval"
			}
			handoffSendTestRefused(t, code, r, 1, want)
			wantProbes, wantReviews := 0, 0
			if kind == "probe-post-changed" || kind == "probe-review-changed" {
				wantProbes = 1
			}
			if kind == "execute-confirm" || kind == "execute-post-changed" {
				wantReviews = 1
			}
			if probes != wantProbes || reviews != wantReviews {
				t.Fatalf("unexpected effects: probes=%d reviews=%d", probes, reviews)
			}
		})
	}
}

func TestHandoffSendEveryInputBindingRecheckedBeforeEffects(t *testing.T) {
	_, in := handoffSendTestFixture(t)
	review := buildValidSendReview(t, in)
	for _, field := range []string{"profile", "transport", "local-ready"} {
		for _, mode := range []string{"offline", "probe", "execute"} {
			t.Run(mode+"/"+field, func(t *testing.T) {
				d := handoffSendTestInputDeps(t, in)
				load := d.load
				loads := 0
				d.load = func(p, m, o, a, r, c string) (handoffsend.Inputs, error) {
					current, err := load(p, m, o, a, r, c)
					loads++
					if loads == 2 {
						switch field {
						case "profile":
							current.Profile.Revision++
						case "transport":
							current.Transport.SSHDigest = strings.Repeat("f", 64)
						case "local-ready":
							current.LocalReady.PayloadReceipt.ManifestDigest = strings.Repeat("f", 64)
						}
					}
					return current, err
				}
				args := handoffSendTestArgs()
				if mode == "probe" {
					args = handoffSendTestProbeArgs(review.Preview.Digest)
				} else if mode == "execute" {
					args = handoffSendTestExecuteArgs(review.Digest)
				}
				code, r, _ := handoffSendTestRun(t, args, d)
				handoffSendTestRefused(t, code, r, 1, "stale")
				if loads != 2 {
					t.Fatalf("changed inputs were not stopped at recheck: %d loads", loads)
				}
			})
		}
	}
}

func TestHandoffSendExecuteBindingAndConservativeOutcomes(t *testing.T) {
	_, in := handoffSendTestFixture(t)
	review := buildValidSendReview(t, in)
	for _, tc := range []struct {
		name, disposition, want string
		err                     error
		receipt                 bool
	}{
		{"qualification", "qualification_blocked", "qualification_blocked", coordinator.ErrQualification, false},
		{"partial", "partial", "unknown", coordinator.ErrUnknown, true},
		{"unknown", "unknown", "send", errors.New("native detail"), true},
		{"existing", "existing_operation", "existing_operation", coordinator.ErrExisting, false},
		{"unconfirmed-success", "unknown", "unknown", nil, true},
		{"missing-receipt", "acknowledged", "unknown", nil, false},
		{"acknowledged-error", "acknowledged", "unknown", coordinator.ErrUnknown, true},
		{"success", "acknowledged", "", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := handoffSendTestInputDeps(t, in)
			loads, reviews, executions := 0, 0, 0
			load := d.load
			d.load = func(p, m, o, a, r, c string) (handoffsend.Inputs, error) { loads++; return load(p, m, o, a, r, c) }
			d.loadReview = func(path string, current handoffsend.Inputs) (handoffsend.Review, error) {
				reviews++
				if path != "/not-read/review" || loads != 2 || !reflect.DeepEqual(current, in) {
					t.Fatal("saved review selection changed or was read before fresh inputs")
				}
				return review, nil
			}
			result := coordinator.Result{Contract: coordinator.ResultContract, Disposition: tc.disposition,
				OperationID: in.OperationID, AttemptID: in.AttemptID, Receive: "not_attempted", Sender: "not_attempted", Reply: "not_attempted", HalfClose: "not_attempted"}
			if tc.receipt {
				result.Receipt = &destination.WorkspaceReceipt{}
			}
			var captured context.Context
			d.execute = func(ctx context.Context, current handoffsend.Inputs, saved handoffsend.Review, confirm string, ack, quiet bool) (coordinator.Result, error) {
				executions++
				captured = ctx
				handoffSendTestDeadline(t, ctx, 15*time.Minute)
				if loads != 3 || reviews != 1 || !reflect.DeepEqual(current, in) || !reflect.DeepEqual(saved, review) || confirm != review.Digest || !ack || !quiet {
					t.Fatal("execute lost fresh inputs, full saved review or exact approvals")
				}
				if tc.err != nil {
					return result, fmt.Errorf("/private/native-secret: %w", tc.err)
				}
				return result, nil
			}
			code, r, data := handoffSendTestRun(t, handoffSendTestExecuteArgs(review.Digest), d)
			wantCode := 1
			if tc.want == "" {
				wantCode = 0
			} else {
				result.Receipt = nil
				if result.Disposition == "acknowledged" {
					result.Disposition = "unknown"
				}
			}
			if code != wantCode || executions != 1 || r.Disposition != result.Disposition || r.Warning != handoffSendExecuteWarning || !reflect.DeepEqual(r.Result, &result) || r.Preview != nil || r.Review != nil {
				t.Fatalf("outcome lost: %d %+v", code, r)
			}
			if tc.want != "" && (r.Error == nil || r.Error.Code != tc.want) || tc.want == "" && r.Error != nil {
				t.Fatalf("wrong error classification: %+v", r.Error)
			}
			if captured.Err() != context.Canceled || bytes.Contains(data, []byte("native-secret")) || bytes.Contains(data, []byte("native detail")) {
				t.Fatal("context leaked or private error escaped")
			}
		})
	}
}

func TestHandoffSendSavedReviewValidationBeforeEffects(t *testing.T) {
	file, in := handoffSendTestFixture(t)
	review := buildValidSendReview(t, in)
	for _, kind := range []string{"valid", "digest", "nested-digest", "changed-state", "incomplete", "trailing", "help-envelope"} {
		t.Run(kind, func(t *testing.T) {
			current := handoffsend.SnapshotInputs(in)
			data := handoffLocalTestJSON(t, review)
			switch kind {
			case "digest":
				data = bytes.Replace(data, []byte(review.Digest), []byte(strings.Repeat("f", 64)), 1)
			case "nested-digest":
				data = bytes.Replace(data, []byte(review.Plan.Digest), []byte(strings.Repeat("f", 64)), 1)
			case "changed-state":
				current.Profile.Revision++
			case "incomplete":
				data = bytes.Replace(data, []byte(`"source_apply":false,`), nil, 1)
			case "trailing":
				data = append(data, []byte(" {}")...)
			case "help-envelope":
				data = handoffLocalTestJSON(t, handoffSendResponse{Contract: "ygg.handoff.send-cli.v1", Version: 1, Disposition: "review_only", Warning: handoffSendProbeWarning, Help: handoffSendHelp, Review: &review})
			}
			path := filepath.Join(filepath.Dir(file), "review-"+kind+".json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			d := handoffSendTestInputDeps(t, current)
			d.loadReview = handoffsend.LoadReview
			executions := 0
			if kind == "valid" {
				d.execute = func(context.Context, handoffsend.Inputs, handoffsend.Review, string, bool, bool) (coordinator.Result, error) {
					executions++
					return coordinator.Result{}, coordinator.ErrQualification
				}
			} else if kind == "changed-state" {
				// Public Execute rejects the stale preview before opening retained
				// metadata or constructing SSH. No valid-input production execution.
				d.execute = func(ctx context.Context, input handoffsend.Inputs, saved handoffsend.Review, confirm string, ack, quiet bool) (coordinator.Result, error) {
					executions++
					fresh, err := handoffsend.Preview(input)
					if err != nil || reflect.DeepEqual(saved.Preview, fresh) {
						t.Fatal("stale fixture unexpectedly matches; refusing production execution")
					}
					return handoffsend.Execute(ctx, input, saved, confirm, ack, quiet)
				}
			}
			args := handoffSendTestExecuteArgs(review.Digest)
			for i := range args {
				if args[i] == "/not-read/review" {
					args[i] = path
				}
			}
			code, r, _ := handoffSendTestRun(t, args, d)
			if code != 1 || r.Error == nil || r.Review != nil || r.Preview != nil || r.Result != nil {
				t.Fatalf("invalid saved review admitted: %d %+v", code, r)
			}
			wantExecutions := 0
			if kind == "valid" || kind == "changed-state" {
				wantExecutions = 1
			}
			if executions != wantExecutions || kind == "changed-state" && r.Error.Code != "stale" || kind == "valid" && r.Error.Code != "qualification_blocked" {
				t.Fatalf("wrong admission boundary: executions=%d %+v", executions, r)
			}
		})
	}
}

func TestHandoffSendSanitizedDependencyErrors(t *testing.T) {
	_, in := handoffSendTestFixture(t)
	review := buildValidSendReview(t, in)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{handoffsend.ErrApproval, "approval"}, {coordinator.ErrApproval, "approval"},
		{handoffsend.ErrStale, "stale"}, {coordinator.ErrStale, "stale"},
		{handoffsend.ErrBounds, "bounds"}, {handoffsend.ErrConfig, "transport_config"},
		{handoffsend.ErrFile, "input_file"}, {handoffsend.ErrLocalReady, "local_ready"},
		{handoffsend.ErrPeer, "peer"}, {start.ErrMachine, "machine"},
		{context.Canceled, "canceled"}, {context.DeadlineExceeded, "timeout"}, {errors.New("private-error"), "send"},
	} {
		for _, stage := range []string{"attempt", "load", "preview", "recheck", "probe", "review", "execute"} {
			t.Run(stage+"/"+tc.code, func(t *testing.T) {
				d := handoffSendTestInputDeps(t, in)
				private := fmt.Errorf("/private/secret-input: %w", tc.err)
				args := handoffSendTestArgs()
				want := tc.code
				switch stage {
				case "attempt":
					args = args[:len(args)-2]
					d.newAttempt = func() (string, error) { return "", private }
				case "load":
					d.load = func(string, string, string, string, string, string) (handoffsend.Inputs, error) { return in, private }
				case "preview":
					d.preview = func(handoffsend.Inputs) (handoffsend.IntentPreview, error) { return review.Preview, private }
				case "recheck":
					loads := 0
					load := d.load
					d.load = func(p, m, o, a, r, c string) (handoffsend.Inputs, error) {
						loads++
						if loads == 2 {
							return in, private
						}
						return load(p, m, o, a, r, c)
					}
					want = "stale"
				case "probe":
					args = handoffSendTestProbeArgs(review.Preview.Digest)
					d.probe = func(context.Context, handoffsend.Inputs, string, bool) (handoffsend.Review, error) {
						return review, private
					}
				case "review", "execute":
					args = handoffSendTestExecuteArgs(review.Digest)
					d.loadReview = func(string, handoffsend.Inputs) (handoffsend.Review, error) {
						if stage == "review" {
							return review, private
						}
						return review, nil
					}
					if stage == "execute" {
						d.execute = func(context.Context, handoffsend.Inputs, handoffsend.Review, string, bool, bool) (coordinator.Result, error) {
							return coordinator.Result{}, private
						}
					}
				}
				code, r, data := handoffSendTestRun(t, args, d)
				handoffSendTestRefused(t, code, r, 1, want)
				if bytes.Contains(data, []byte("/private/")) || bytes.Contains(data, []byte("private-error")) || bytes.Contains(data, []byte("/not-read")) {
					t.Fatal("private path/error or partial review escaped refusal")
				}
			})
		}
	}
}

type handoffSendTestWriter struct{ short bool }

func (w handoffSendTestWriter) Write(data []byte) (int, error) {
	if w.short {
		return len(data) - 1, nil
	}
	return 0, errors.New("/private/writer-secret")
}

func TestHandoffSendOutputFailuresAndBounds(t *testing.T) {
	for _, short := range []bool{false, true} {
		var diagnostic bytes.Buffer
		code := runHandoffSend([]string{"send", "help"}, handoffSendTestWriter{short}, &diagnostic, handoffSendTestDeps(t))
		if code != 1 || diagnostic.String() != "ygg: handoff send output unavailable\n" {
			t.Fatalf("write failure: %d %q", code, diagnostic.String())
		}
	}
	_, in := handoffSendTestFixture(t)
	for _, mode := range []string{"preview", "review", "result"} {
		t.Run(mode, func(t *testing.T) {
			d := handoffSendTestInputDeps(t, in)
			review := buildValidSendReview(t, in)
			args := handoffSendTestArgs()
			huge := strings.Repeat("x", handoffsend.MaxReviewBytes)
			switch mode {
			case "preview":
				d.preview = func(handoffsend.Inputs) (handoffsend.IntentPreview, error) {
					v := review.Preview
					v.Paths = []string{huge}
					return v, nil
				}
			case "review":
				args = handoffSendTestProbeArgs(review.Preview.Digest)
				d.probe = func(context.Context, handoffsend.Inputs, string, bool) (handoffsend.Review, error) {
					r := review
					r.Plan.Peer.ID = huge
					return r, nil
				}
			case "result":
				args = handoffSendTestExecuteArgs(review.Digest)
				d.loadReview = func(string, handoffsend.Inputs) (handoffsend.Review, error) { return review, nil }
				d.execute = func(context.Context, handoffsend.Inputs, handoffsend.Review, string, bool, bool) (coordinator.Result, error) {
					return coordinator.Result{Contract: coordinator.ResultContract, Disposition: "acknowledged", OperationID: huge, Receipt: &destination.WorkspaceReceipt{}}, nil
				}
			}
			code, r, _ := handoffSendTestRun(t, args, d)
			if mode == "result" {
				if code != 1 || r.Disposition != "unknown" || r.Result != nil || r.Review != nil || r.Preview != nil || r.Error == nil || r.Error.Code != "bounds" {
					t.Fatal("lost attempt output became a refusal or acknowledgement", r)
				}
			} else {
				handoffSendTestRefused(t, code, r, 1, "bounds")
			}
		})
	}
}
