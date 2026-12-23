package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/start"
)

const interactiveOperation = "11111111-1111-4111-8111-111111111111"
const interactiveAttempt = "22222222-2222-4222-8222-222222222222"
const interactiveCapture = "33333333-3333-4333-8333-333333333333"

func interactiveArgs(kind string) []string {
	args := []string{kind, "--interactive", "--profile", "/metadata/profile", "--machine", "selected-host", "--transport-config", "/metadata/transport", "--operation-id", interactiveOperation}
	if kind == "start" {
		return append(args, "--branch", "topic", "--attempt-id", interactiveAttempt)
	}
	return append(args, "--remote", "--capture-id", interactiveCapture, "--local-ready-file", "/metadata/ready", "--policy-file", "/metadata/policy", "--workspace-receipt-file", "/metadata/receipt", "--send-review-file", "/metadata/send", "--recovery-root", "/metadata/recovery")
}

func interactiveMetadata() (start.Profile, start.LocalResult) {
	p := start.Profile{Contract: start.ProfileContract, Version: 1, ID: "synthetic", Revision: 1,
		SourceDir: "/synthetic/source", WorktreeParent: "/synthetic/worktrees", OperationRoot: "/synthetic/operations", LifecycleStateRoot: "/synthetic/state", LifecycleDataRoot: "/synthetic/data",
		Remote: start.Remote{SSHHost: "selected-host", AddressFamily: "auto", Root: "/remote/root"}, Policy: start.Policy{Paths: []string{"file.txt"}, Excluded: []string{}}}
	op := filepath.Join(p.OperationRoot, interactiveOperation)
	r := start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: interactiveOperation,
		OperationPath: op, WorktreePath: filepath.Join(p.WorktreeParent, "handoff-"+interactiveOperation), Git: "succeeded", Payload: "succeeded", LifecycleDisposition: "succeeded",
		PayloadReceipt: &payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: interactiveOperation, Directory: filepath.Join(op, "payload"), ManifestDigest: strings.Repeat("a", 64), Files: 1}}
	return p, r
}

func interactiveRecovery() collect.Result {
	h := strings.Repeat("a", 64)
	report := collect.Report{Contract: "ygg.handoff.collect-review.v1", Version: 1, Disposition: "clean", OperationID: interactiveOperation, CaptureID: interactiveCapture,
		BaselineDigest: h, CollectionDigest: h, PolicyDigest: h, Rows: []collect.Row{}, EvidenceScope: "synthetic metadata only"}
	b, _ := json.Marshal(report)
	sum := sha256.Sum256(b)
	report.Digest = hex.EncodeToString(sum[:])
	return collect.Result{Contract: "ygg.handoff.collect-result.v1", Version: 1, Disposition: "recovery_verified_review_clean", OperationID: interactiveOperation, CaptureID: interactiveCapture,
		Review: &report, Recovery: &collect.RecoveryReceipt{Contract: "ygg.handoff.recovery.v1", Disposition: "verified", OperationID: interactiveOperation, CaptureID: interactiveCapture,
			WorkspaceID: "44444444-4444-4444-8444-444444444444", Incarnation: "55555555-5555-4555-8555-555555555555", Directory: "/metadata/recovery/collect-" + interactiveCapture,
			BaselineDigest: h, CollectionDigest: h, PolicyDigest: h, ManifestDigest: h}}
}

// No fixture performs disk, Git, operation creation or network I/O.
func interactiveDeps(t *testing.T, calls *[]string) handoffInteractiveDeps {
	t.Helper()
	p, ready := interactiveMetadata()
	digest := strings.Repeat("a", 64)
	check := func(ctx context.Context, name string) {
		t.Helper()
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 15*time.Minute {
			t.Fatal("missing fixed SDK stage budget")
		}
		*calls = append(*calls, name)
	}
	return handoffInteractiveDeps{
		ctx: context.Background(),
		prompt: func(p handoffInteractivePrompt) handoffInteractiveConsent {
			*calls = append(*calls, "prompt")
			return handoffInteractiveConsent{Granted: true, AckLocal: p.AckLocal, AckWorkspace: p.AckWorkspace, Quiescent: p.Quiescent}
		},
		newID: func() (string, error) { t.Fatal("unexpected allocation"); return "", nil },
		profile: func(file, alias string) (start.Profile, error) {
			if file != "/metadata/profile" || alias != "selected-host" {
				t.Fatal("profile alias overridden")
			}
			return p, nil
		},
		config: func(string, start.Profile) (send.Config, error) { return send.Config{}, nil },
		preview: func(ctx context.Context, p start.Profile, a start.Args) (start.PreviewPlan, error) {
			check(ctx, "preview")
			if a.OperationID != interactiveOperation {
				t.Fatal("changed operation")
			}
			return start.PreviewPlan{Digest: digest}, nil
		},
		local: func(ctx context.Context, p start.Profile, plan start.PreviewPlan, a start.LocalApproval) (start.LocalResult, error) {
			check(ctx, "local")
			if !a.Confirmed || !a.Quiescent || a.PlanDigest != digest || a.ProfileDigest == "" || a.PolicyDigest == "" {
				t.Fatal("missing exact local approval")
			}
			return ready, nil
		},
		sendPreview: func(in send.Inputs) (send.IntentPreview, error) {
			if in.OperationID != interactiveOperation || in.AttemptID != interactiveAttempt || !reflect.DeepEqual(in.LocalReady, ready) {
				t.Fatal("unobserved ready or changed IDs")
			}
			return send.IntentPreview{Digest: digest}, nil
		},
		probe: func(ctx context.Context, in send.Inputs, approval string, ack bool) (send.Review, error) {
			check(ctx, "probe")
			if !ack || approval != digest {
				t.Fatal("missing trusted ack")
			}
			return send.Review{Digest: digest, Preview: send.IntentPreview{Digest: digest}}, nil
		},
		send: func(ctx context.Context, in send.Inputs, r send.Review, approval string, ack, q bool) (coordinator.Result, error) {
			check(ctx, "send")
			if !ack || !q || approval != r.Digest {
				t.Fatal("missing send consent")
			}
			return coordinator.Result{}, coordinator.ErrQualification
		},
		remoteLoad: func(pf, alias, op, cap, readyFile, policy, receipt, review, transport, root string) (collect.RemoteInputs, error) {
			if alias != "selected-host" || op != interactiveOperation || cap != interactiveCapture {
				t.Fatal("changed remote selection")
			}
			return collect.RemoteInputs{Profile: p, LocalReady: ready, OperationID: op, CaptureID: cap, RecoveryRoot: root}, nil
		},
		remotePreview: func(collect.RemoteInputs) (collect.RemotePreview, error) {
			return collect.RemotePreview{Digest: digest}, nil
		},
		remoteReview: func(ctx context.Context, in collect.RemoteInputs, approval string, local, workspace bool) (collect.RemoteReview, error) {
			check(ctx, "remote-review")
			if !local || !workspace || approval != digest {
				t.Fatal("missing dual ack")
			}
			return collect.RemoteReview{Digest: digest, Preview: collect.RemotePreview{Digest: digest}}, nil
		},
		recover: func(ctx context.Context, in collect.RemoteInputs, review collect.RemoteReview, approval string, local, workspace, quiet bool) (collect.Result, error) {
			check(ctx, "recover")
			if !local || !workspace || !quiet || approval != digest {
				t.Fatal("missing capture approvals")
			}
			return interactiveRecovery(), nil
		},
		applyReview: func(ctx context.Context, in collect.ApplyInputs, local, recovery, quiet bool) (collect.ApplyPlan, error) {
			check(ctx, "apply-review")
			if !local || !recovery || !quiet || !reflect.DeepEqual(in.CollectResult, interactiveRecovery()) {
				t.Fatal("missing observed recovery")
			}
			return collect.ApplyPlan{Digest: digest}, nil
		},
		apply: func(ctx context.Context, in collect.ApplyInputs, p collect.ApplyPlan, a collect.ApplyApproval) (collect.ApplyResult, error) {
			check(ctx, "apply")
			if !a.Confirmed || !a.AcknowledgedLocalReady || !a.AcknowledgedRecovery || !a.Quiescent || a.PlanDigest != digest {
				t.Fatal("missing apply approval")
			}
			return collect.ApplyResult{}, collect.ErrApplyQualification
		},
	}
}

func interactiveRun(t *testing.T, kind string, d handoffInteractiveDeps) (finalWorkflowResult, []byte) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	if code := runHandoffInteractive(interactiveArgs(kind), &out, &diagnostic, d); code != 1 {
		t.Fatalf("want nonzero closed workflow, got %d", code)
	}
	if diagnostic.Len() != 0 {
		t.Fatal("unexpected diagnostics", diagnostic.String())
	}
	var r finalWorkflowResult
	decoder := json.NewDecoder(&out)
	b := append([]byte{}, out.Bytes()...)
	if err := decoder.Decode(&r); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatal("not one JSON document")
	}
	return r, b
}

func TestInteractiveStartPreservesObservedReady(t *testing.T) {
	var calls []string
	d := interactiveDeps(t, &calls)
	r, _ := interactiveRun(t, "start", d)
	if r.LocalStart.Disposition != "local_ready" || r.Send.Disposition != "qualification_blocked" || r.LocalReady == nil {
		t.Fatalf("lost earlier success: %+v", r)
	}
	b, _ := json.Marshal(r.LocalReady)
	decoded, err := start.DecodeLocalReady(bytes.NewReader(b))
	_, want := interactiveMetadata()
	if err != nil || !reflect.DeepEqual(decoded, want) {
		t.Fatalf("not a continuation envelope: %s %v", b, err)
	}
	if !reflect.DeepEqual(calls, []string{"preview", "prompt", "local", "prompt", "probe", "prompt", "send"}) {
		t.Fatal(calls)
	}
}

func TestInteractiveCollectPreservesObservedRecovery(t *testing.T) {
	var calls []string
	r, _ := interactiveRun(t, "collect", interactiveDeps(t, &calls))
	if r.Capture.Disposition != "recovery_verified_review_clean" || r.Apply.Disposition != "qualification_blocked" || r.CollectResult == nil {
		t.Fatalf("lost recovery: %+v", r)
	}
	b, _ := json.Marshal(r.CollectResult)
	decoded, err := collect.DecodeCollectResult(bytes.NewReader(b))
	if err != nil || !reflect.DeepEqual(decoded, interactiveRecovery()) {
		t.Fatalf("not a continuation envelope: %s %v", b, err)
	}
	if !reflect.DeepEqual(calls, []string{"prompt", "remote-review", "prompt", "recover", "apply-review", "prompt", "apply"}) {
		t.Fatal(calls)
	}
}

func TestInteractivePromptStrictCurrentConsent(t *testing.T) {
	digest := strings.Repeat("a", 64)
	p := handoffInteractivePrompt{Stage: "test", Digest: digest, Effects: "FULL EFFECTS AND WARNINGS", Review: map[string]string{"path": "metadata only"}, AckLocal: true, AckWorkspace: true, Quiescent: true}
	for _, input := range []string{"", "no\n", "yes " + digest + "\n", "ack local-ready\nack workspace\nack quiescent\nyes " + strings.Repeat("b", 64) + "\n", "ack local-ready\nack workspace\nack quiescent\nyes " + digest} {
		var tty bytes.Buffer
		c := handoffInteractiveDialog(strings.NewReader(input), &tty, p)
		if c.Granted {
			t.Fatal("granted absent/EOF/wrong consent")
		}
		if !strings.Contains(tty.String(), p.Effects) || !strings.Contains(tty.String(), "OWNER ASSERTION") {
			t.Fatal("missing complete disclosure")
		}
	}
	var tty bytes.Buffer
	c := handoffInteractiveDialog(strings.NewReader("ack local-ready\nack workspace\nack quiescent\nyes "+digest+"\n"), &tty, p)
	if !c.Granted || !c.AckLocal || !c.AckWorkspace || !c.Quiescent {
		t.Fatal("explicit consent not recognized")
	}
}

func TestInteractiveDeclineNeverAdvances(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		for stop := 1; stop <= 3; stop++ {
			var calls []string
			d := interactiveDeps(t, &calls)
			prompt := d.prompt
			n := 0
			d.prompt = func(p handoffInteractivePrompt) handoffInteractiveConsent {
				n++
				if n == stop {
					return handoffInteractiveConsent{}
				}
				return prompt(p)
			}
			r, _ := interactiveRun(t, kind, d)
			if r.Disposition != "declined" || n != stop {
				t.Fatalf("advanced after decline: %s %d %+v %v", kind, stop, r, calls)
			}
			if stop == 1 && (r.LocalReady != nil || r.CollectResult != nil) {
				t.Fatal("invented success")
			}
		}
	}
}

func TestInteractiveRequiresEveryExplicitAssertion(t *testing.T) {
	for _, field := range []string{"local", "workspace", "quiet"} {
		var calls []string
		d := interactiveDeps(t, &calls)
		d.prompt = func(handoffInteractivePrompt) handoffInteractiveConsent {
			c := handoffInteractiveConsent{Granted: true, AckLocal: true, AckWorkspace: true, Quiescent: true}
			switch field {
			case "local":
				c.AckLocal = false
			case "workspace":
				c.AckWorkspace = false
			case "quiet":
				c.Quiescent = false
			}
			return c
		}
		r, _ := interactiveRun(t, "collect", d)
		if r.Capture.Disposition != "declined" || len(calls) != 0 {
			t.Fatal("inferred missing ACK", calls)
		}
	}
}

func TestInteractiveUnavailableTTYRefusesEffects(t *testing.T) {
	// Never prompt a developer running the suite from a real terminal.
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		f.Close()
		t.Skip("controlling terminal available; absence case requires detached test runner")
	}
	for _, kind := range []string{"start", "collect"} {
		var calls []string
		d := interactiveDeps(t, &calls)
		d.prompt = handoffInteractiveTTY
		r, _ := interactiveRun(t, kind, d)
		if r.Disposition != "declined" || r.LocalReady != nil || r.CollectResult != nil {
			t.Fatal("TTY absence granted effects", r)
		}
		want := []string(nil)
		if kind == "start" {
			want = []string{"preview"}
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatal("advanced without controlling TTY", calls)
		}
	}
}

func TestInteractiveEOFAndWrongDigestNeverReachEffects(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		for _, reply := range []string{"", "no\n", "yes " + strings.Repeat("b", 64) + "\n"} {
			var calls []string
			d := interactiveDeps(t, &calls)
			d.prompt = func(p handoffInteractivePrompt) handoffInteractiveConsent {
				return handoffInteractiveDialog(strings.NewReader(reply), io.Discard, p)
			}
			r, b := interactiveRun(t, kind, d)
			if r.Disposition != "declined" || bytes.Contains(b, []byte("Reply exactly")) {
				t.Fatal("prompt reached stdout or granted")
			}
			if kind == "start" && !reflect.DeepEqual(calls, []string{"preview"}) || kind == "collect" && len(calls) != 0 {
				t.Fatal("effects after bad consent", calls)
			}
		}
	}
}

func TestInteractiveProfileChangeRefusesLocalCreation(t *testing.T) {
	var calls []string
	d := interactiveDeps(t, &calls)
	load, n := d.profile, 0
	d.profile = func(file, alias string) (start.Profile, error) {
		p, err := load(file, alias)
		n++
		if n > 1 {
			p.Revision++
		}
		return p, err
	}
	r, _ := interactiveRun(t, "start", d)
	if r.LocalStart.Disposition != "refused" || r.LocalReady != nil || !reflect.DeepEqual(calls, []string{"preview", "prompt"}) {
		t.Fatal("created with changed profile", r, calls)
	}
}

func TestInteractiveCanceledCallerNeverPromptsOrCreates(t *testing.T) {
	var calls []string
	d := interactiveDeps(t, &calls)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.ctx = ctx
	// The real SDK checks the canceled context during its read-only preview.
	d.preview = func(ctx context.Context, _ start.Profile, _ start.Args) (start.PreviewPlan, error) {
		return start.PreviewPlan{}, ctx.Err()
	}
	r, _ := interactiveRun(t, "start", d)
	if r.LocalReady != nil || len(calls) != 0 || r.Error == nil || r.Error.Code != "canceled" {
		t.Fatal("canceled caller advanced", r, calls)
	}
}

func TestInteractiveRejectsMixedDuplicateUnknownBeforeIO(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		for _, extra := range [][]string{{"--yes"}, {"--native-qualified"}, {"--execute-local"}, {"--plan-file", "saved"}, {"--profile", "other"}, {"--interactive=false"}, {"--execute"}, {"--json"}, {"--unknown"}, {"operand"}} {
			var out bytes.Buffer
			if code := runHandoffInteractive(append(interactiveArgs(kind), extra...), &out, io.Discard, handoffInteractiveDeps{}); code != 2 {
				t.Fatalf("accepted %s %v: %d %s", kind, extra, code, &out)
			}
		}
	}
}

func TestInteractiveStaleBeforeEveryStage(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		for stage := 1; stage <= 3; stage++ {
			var calls []string
			d := interactiveDeps(t, &calls)
			changed := false
			prompt, n := d.prompt, 0
			d.prompt = func(p handoffInteractivePrompt) handoffInteractiveConsent {
				n++
				c := prompt(p)
				if n == stage {
					changed = true
				}
				return c
			}
			if kind == "start" {
				original := d.config
				d.config = func(file string, p start.Profile) (send.Config, error) {
					c, err := original(file, p)
					if changed {
						c.SSHDigest = "changed"
					}
					return c, err
				}
			} else {
				original := d.remoteLoad
				d.remoteLoad = func(a, b, c, e, f, g, h, i, j, k string) (collect.RemoteInputs, error) {
					in, err := original(a, b, c, e, f, g, h, i, j, k)
					if changed {
						in.Transport.SSHDigest = "changed"
					}
					return in, err
				}
			}
			r, _ := interactiveRun(t, kind, d)
			if n != stage || r.Disposition != "stopped" {
				t.Fatalf("advanced on stale %s/%d: %v %+v", kind, stage, calls, r)
			}
			if stage > 1 && kind == "start" && r.LocalReady == nil {
				t.Fatal("lost local ready")
			}
			if stage == 3 && kind == "collect" && r.CollectResult == nil {
				t.Fatal("lost recovery")
			}
		}
	}
}

func TestInteractiveSDKFailureStopsAndRedacts(t *testing.T) {
	secret := errors.New("secret raw path /private/secret and source bytes")
	for _, stage := range []string{"local", "probe", "send", "recover", "apply-review", "apply"} {
		var calls []string
		d := interactiveDeps(t, &calls)
		kind := "start"
		switch stage {
		case "local":
			d.local = func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
				_, r := interactiveMetadata()
				return r, secret
			}
		case "probe":
			d.probe = func(context.Context, send.Inputs, string, bool) (send.Review, error) { return send.Review{}, secret }
		case "send":
			d.send = func(context.Context, send.Inputs, send.Review, string, bool, bool) (coordinator.Result, error) {
				return coordinator.Result{}, secret
			}
		case "recover":
			kind = "collect"
			d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
				return interactiveRecovery(), secret
			}
		case "apply-review":
			kind = "collect"
			d.applyReview = func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error) {
				return collect.ApplyPlan{}, secret
			}
		case "apply":
			kind = "collect"
			d.apply = func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error) {
				return collect.ApplyResult{}, secret
			}
		}
		r, b := interactiveRun(t, kind, d)
		if bytes.Contains(b, []byte("secret")) || bytes.Contains(b, []byte("Reply exactly")) {
			t.Fatal("raw diagnostic or human prompt leaked")
		}
		if stage == "local" && (r.LocalReady != nil || r.Send.Disposition != "not_attempted") {
			t.Fatal("adopted error result as trusted success")
		}
		if stage == "recover" && (r.CollectResult != nil || r.Apply.Disposition != "not_attempted") {
			t.Fatal("advanced on uncertain capture")
		}
		if stage != "local" && kind == "start" && r.LocalReady == nil {
			t.Fatal("lost known local success")
		}
	}
}

func TestInteractiveSuccessShapedSDKResultWithErrorIsNotAcknowledgment(t *testing.T) {
	for _, stage := range []string{"local", "capture", "send", "apply"} {
		t.Run(stage, func(t *testing.T) {
			var calls []string
			d := interactiveDeps(t, &calls)
			kind, attempts := "start", 0
			secret := errors.New("private raw SDK diagnostic /secret/source must not escape")
			var raw any
			switch stage {
			case "local":
				_, ready := interactiveMetadata()
				raw = ready
				d.local = func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
					attempts++
					return ready, errors.Join(start.ErrLocalUnknown, secret)
				}
			case "capture":
				kind = "collect"
				recovered := interactiveRecovery()
				raw = recovered
				d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
					attempts++
					return recovered, errors.Join(collect.ErrUnknown, secret)
				}
			case "send":
				sent := coordinator.Result{Contract: coordinator.ResultContract, Disposition: "acknowledged", OperationID: interactiveOperation, AttemptID: interactiveAttempt, Receipt: &destination.WorkspaceReceipt{}}
				raw = sent
				d.send = func(context.Context, send.Inputs, send.Review, string, bool, bool) (coordinator.Result, error) {
					attempts++
					return sent, errors.Join(coordinator.ErrUnknown, secret)
				}
			case "apply":
				kind = "collect"
				applied := collect.ApplyResult{Contract: collect.ApplyResultContract, Version: 1, Disposition: "applied", Source: "applied", OperationID: interactiveOperation, CaptureID: interactiveCapture}
				raw = applied
				d.apply = func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error) {
					attempts++
					return applied, errors.Join(collect.ErrApplyUnknown, secret)
				}
			}
			r, b := interactiveRun(t, kind, d)
			phase := r.LocalStart
			switch stage {
			case "local":
				if r.LocalReady != nil || r.Send.Disposition != "not_attempted" {
					t.Fatal("trusted errored LocalReady or advanced", r)
				}
			case "capture":
				phase = r.Capture
				if r.CollectResult != nil || r.Apply.Disposition != "not_attempted" {
					t.Fatal("trusted errored recovery or advanced", r)
				}
			case "send":
				phase = r.Send
				if r.LocalReady == nil || r.LocalStart.Disposition != "local_ready" {
					t.Fatal("lost earlier nil-error LocalReady", r)
				}
			case "apply":
				phase = r.Apply
				if r.CollectResult == nil || r.Capture.Disposition != "recovery_verified_review_clean" {
					t.Fatal("lost earlier nil-error recovery", r)
				}
			}
			if attempts != 1 || r.Disposition != "stopped" || (phase.Disposition != "unknown" && !(stage == "capture" && phase.Disposition == "recovery_verified_local_unknown")) {
				t.Fatal("success-shaped error became success or retry", r, attempts)
			}
			wantError := "unknown"
			if stage == "capture" {
				wantError = "local_unknown"
			}
			if r.Error == nil || phase.Error == nil || r.Error.Code != wantError || !reflect.DeepEqual(r.Error, phase.Error) || r.Error.Message == "" {
				t.Fatal("missing generic unknown classification", r)
			}
			// Raw SDK metadata is diagnostic evidence only. Retaining it must not
			// create a trusted envelope or change the outer phase to success.
			want, _ := json.Marshal(raw)
			var decoded any
			if err := json.Unmarshal(want, &decoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(phase.Result, decoded) {
				t.Fatalf("raw diagnostic result lost: %+v != %+v", phase.Result, decoded)
			}
			for _, forbidden := range []string{"private raw SDK", "/secret/source", "--native-qualified", "--yes", "\"completed\"", "Reply exactly"} {
				if bytes.Contains(b, []byte(forbidden)) {
					t.Fatalf("leaked diagnostic/permission/completion claim %q", forbidden)
				}
			}
		})
	}
}

func TestInteractiveConflictStopsBeforeApply(t *testing.T) {
	var calls []string
	d := interactiveDeps(t, &calls)
	d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
		r := interactiveRecovery()
		r.Disposition = "recovery_verified_conflicts"
		return r, collect.ErrConflict
	}
	r, _ := interactiveRun(t, "collect", d)
	if r.Capture.Disposition != "recovery_verified_conflicts" || r.Capture.Result == nil || r.Apply.Disposition != "not_attempted" {
		t.Fatal("lost conflict recovery or advanced", r)
	}
}

func TestInteractiveUnknownCreationNeverRetriesOrAdvances(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		var calls []string
		d := interactiveDeps(t, &calls)
		attempts := 0
		if kind == "start" {
			d.local = func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
				attempts++
				_, r := interactiveMetadata()
				r.Disposition = "unknown"
				return r, nil
			}
		} else {
			d.recover = func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error) {
				attempts++
				r := interactiveRecovery()
				r.Disposition = "recovery_verified_local_unknown"
				return r, nil
			}
		}
		r, _ := interactiveRun(t, kind, d)
		if attempts != 1 || r.Send.Disposition != "not_attempted" || r.Apply.Disposition != "not_attempted" || r.LocalReady != nil || r.CollectResult != nil {
			t.Fatal("unknown creation replayed or treated as success", r, calls)
		}
	}
}

func TestInteractiveConsentAssertionsAreNotCarriedToNextPrompt(t *testing.T) {
	for stop := 2; stop <= 3; stop++ {
		var calls []string
		d := interactiveDeps(t, &calls)
		prompt, n := d.prompt, 0
		d.prompt = func(p handoffInteractivePrompt) handoffInteractiveConsent {
			n++
			if n == stop {
				return handoffInteractiveConsent{Granted: true}
			}
			return prompt(p)
		}
		r, _ := interactiveRun(t, "collect", d)
		if n != stop || r.Disposition != "declined" || r.Apply.Result != nil {
			t.Fatal("used previous prompt assertions", r, calls)
		}
	}
}

func TestInteractiveIDsAllocateOnceAndRemainStable(t *testing.T) {
	var calls []string
	d := interactiveDeps(t, &calls)
	ids := []string{interactiveOperation, interactiveAttempt}
	n := 0
	d.newID = func() (string, error) {
		if n >= len(ids) {
			t.Fatal("reallocated UUID")
		}
		id := ids[n]
		n++
		return id, nil
	}
	args := interactiveArgs("start")
	args = args[:len(args)-2] // omit attempt-id
	for i, s := range args {
		if s == "--operation-id" {
			args = append(args[:i], args[i+2:]...)
			break
		}
	}
	var out bytes.Buffer
	if code := runHandoffInteractive(args, &out, io.Discard, d); code != 1 || n != 2 {
		t.Fatal("allocation count", code, n)
	}
	var r finalWorkflowResult
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.OperationID != ids[0] || r.AttemptID != ids[1] {
		t.Fatal("unstable selection", r, err)
	}
}

type interactiveShortWriter struct{}

func (interactiveShortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestInteractiveOutputBoundsAndShortWrite(t *testing.T) {
	r := finalWorkflowResult{Disposition: "stopped", Warning: "metadata", LocalStart: handoffInteractivePhase{Disposition: "local_ready", Result: strings.Repeat("x", collect.MaxRemoteReviewBytes+1)}}
	var out, diagnostic bytes.Buffer
	if code := handoffInteractiveEmit(r, &out, &diagnostic, 0); code != 1 || out.Len() > collect.MaxRemoteReviewBytes {
		t.Fatal("unbounded output")
	}
	var decoded finalWorkflowResult
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded.Disposition != "unknown" || decoded.LocalStart.Disposition != "local_ready" || !strings.Contains(decoded.Warning, "omitted") {
		t.Fatal("lost post-effect truth", decoded, err)
	}
	if code := handoffInteractiveEmit(r, interactiveShortWriter{}, &diagnostic, 0); code != 1 || !strings.Contains(diagnostic.String(), "unknown") {
		t.Fatal("short write not reported unknown")
	}
}

func TestInteractiveProductionPinsPublicGates(t *testing.T) {
	d := handoffInteractiveProduction()
	for _, pair := range [][2]any{{d.preview, start.Preview}, {d.local, start.ExecuteLocal}, {d.probe, send.Probe}, {d.send, send.Execute}, {d.remoteReview, collect.ReviewRemote}, {d.recover, collect.RecoverRemote}, {d.applyReview, collect.ReviewApply}, {d.apply, collect.Apply}, {d.prompt, handoffInteractiveTTY}} {
		if reflect.ValueOf(pair[0]).Pointer() != reflect.ValueOf(pair[1]).Pointer() {
			t.Fatal("production SDK replaced")
		}
	}
	// Invalid selections must refuse in pure admission, before even reaching the
	// qualification gate. Pointer identity above pins the actual public gates.
	if _, err := d.send(context.Background(), send.Inputs{}, send.Review{}, "", false, false); err == nil {
		t.Fatal("public send admitted invalid inputs")
	}
	if _, err := d.apply(context.Background(), collect.ApplyInputs{}, collect.ApplyPlan{}, collect.ApplyApproval{}); err == nil {
		t.Fatal("public apply admitted invalid inputs")
	}
}

func TestInteractiveHelpNeedsNoDependencies(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		var out bytes.Buffer
		if code := runHandoffInteractive([]string{kind, "--interactive", "help"}, &out, io.Discard, handoffInteractiveDeps{}); code != 0 || !strings.Contains(out.String(), "qualification-blocked") {
			t.Fatal("help mutated or hid gate", code, &out)
		}
	}
}

func TestInteractiveSelectedOnlyActualOptionPositions(t *testing.T) {
	for _, kind := range []string{"start", "collect"} {
		for _, spelling := range []string{"--interactive", "-interactive", "--interactive=true", "--interactive=false"} {
			for _, prefix := range [][]string{nil, {"--profile", "/metadata/profile"}, {"--profile", "--interactive"}, {"--remote"}, {"--execute-local"}} {
				args := append([]string{kind}, prefix...)
				args = append(args, spelling)
				if !handoffInteractiveSelected(args) {
					t.Fatalf("actual option not selected: %v", args)
				}
			}
		}
		for _, flag := range []string{"profile", "transport-config", "local-ready-file", "policy-file", "workspace-receipt-file", "send-review-file", "recovery-root", "plan-file", "branch", "base", "machine", "operation-id", "attempt-id", "capture-id"} {
			for _, args := range [][]string{{kind, "--" + flag, "--interactive"}, {kind, "--" + flag + "=--interactive"}} {
				if handoffInteractiveSelected(args) {
					t.Fatalf("file/value operand selected interactive mode: %v", args)
				}
			}
		}
	}
	for _, args := range [][]string{nil, {"start"}, {"collect"}, {"send", "--interactive"}, {"apply", "--interactive"}, {"start", "--", "--interactive"}, {"start", "operand", "--interactive"}} {
		if handoffInteractiveSelected(args) {
			t.Fatalf("unselected workflow selected: %v", args)
		}
	}
}

type interactiveForbiddenInput struct{ t *testing.T }

func (r interactiveForbiddenInput) Read([]byte) (int, error) {
	r.t.Fatal("interactive main dispatch read stdin")
	return 0, io.EOF
}

func TestInteractiveMainDispatchBeforeLegacyAndRootFallback(t *testing.T) {
	// A fallback through default root selection must not be needed for help or
	// parser refusal. No real profile, storage, native operation or SSH is used.
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	t.Setenv("XDG_STATE_HOME", "relative-invalid-state-root")
	for _, kind := range []string{"start", "collect"} {
		for _, help := range []string{"help", "--help", "-h"} {
			var out, diagnostic bytes.Buffer
			code := runWithInput([]string{"handoff", kind, "--interactive", help}, interactiveForbiddenInput{t}, &out, &diagnostic)
			var r finalWorkflowResult
			if err := json.Unmarshal(out.Bytes(), &r); err != nil || code != 0 || diagnostic.Len() != 0 || r.Contract != "ygg.handoff.interactive-cli.v1" || r.Disposition != "help" || r.Help != handoffInteractiveHelp || r.Error != nil {
				t.Fatalf("main help dispatch: code=%d result=%+v diagnostic=%s error=%v", code, r, &diagnostic, err)
			}
		}
		for _, legacy := range []string{"--execute-local", "--execute-local=true", "--execute-local=false"} {
			for _, options := range [][]string{{legacy, "--interactive"}, {"--interactive", legacy}} {
				args := append([]string{"handoff", kind}, options...)
				var out, diagnostic bytes.Buffer
				code := runWithInput(args, interactiveForbiddenInput{t}, &out, &diagnostic)
				var r finalWorkflowResult
				if err := json.Unmarshal(out.Bytes(), &r); err != nil || code != 2 || diagnostic.Len() != 0 || r.Contract != "ygg.handoff.interactive-cli.v1" || r.Error == nil || r.Error.Code != "usage" || r.LocalReady != nil || r.CollectResult != nil {
					t.Fatalf("legacy flag took precedence: args=%v code=%d result=%+v diagnostic=%s error=%v", args, code, r, &diagnostic, err)
				}
			}
		}
	}
}
