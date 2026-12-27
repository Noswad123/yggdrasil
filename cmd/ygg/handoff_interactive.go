package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

const handoffInteractiveHelp = `Usage:
ygg handoff start --interactive --profile FILE --machine ALIAS --branch BRANCH [--base REF] --transport-config SENDCFG [--operation-id UUID] [--attempt-id UUID]
ygg handoff collect --interactive --remote --profile FILE --machine ALIAS --operation-id UUID --local-ready-file READY --policy-file POLICY --workspace-receipt-file RECEIPT --send-review-file SENDREVIEW --transport-config COLLECTCFG --recovery-root ROOT [--capture-id UUID]
Each effect requires a fresh exact reply on the controlling TTY, never stdin.
Local Start creates only reviewed operation-storage directories, a Git worktree and a private payload; private attachments are unsupported.
SSH metadata review is separate from source export/capture. Trusted SSH config hooks may execute.
V2 Start plans may create their exact reviewed missing operation-storage chain. Other storage prerequisites remain native; nothing is installed or repaired.
Send and source Apply remain qualification-blocked. No flag enables qualification.
Earlier successful results are retained on later failure, never rolled back or replayed.
One bounded metadata-only JSON result is emitted. local_ready and collect_result contain standard successful CLI envelopes for explicit extraction; no files are automatically saved.`

type handoffInteractiveConsent struct {
	Granted, AckLocal, AckWorkspace, Quiescent bool
}

type handoffInteractivePrompt struct {
	Stage, Digest, Effects            string
	Review                            any
	AckLocal, AckWorkspace, Quiescent bool
}

// Private per-call seams are for tests only. Production fixes every SDK call;
// there is no backend, qualifier, environment or stdin consent selection.
type handoffInteractiveDeps struct {
	ctx           context.Context
	prompt        func(handoffInteractivePrompt) handoffInteractiveConsent
	newID         func() (string, error)
	profile       func(string, string) (start.Profile, error)
	config        func(string, start.Profile) (send.Config, error)
	preview       func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error)
	local         func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error)
	sendPreview   func(send.Inputs) (send.IntentPreview, error)
	probe         func(context.Context, send.Inputs, string, bool) (send.Review, error)
	send          func(context.Context, send.Inputs, send.Review, string, bool, bool) (coordinator.Result, error)
	remoteLoad    func(string, string, string, string, string, string, string, string, string, string) (collect.RemoteInputs, error)
	remotePreview func(collect.RemoteInputs) (collect.RemotePreview, error)
	remoteReview  func(context.Context, collect.RemoteInputs, string, bool, bool) (collect.RemoteReview, error)
	recover       func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error)
	applyReview   func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error)
	apply         func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error)
}

func handoffInteractiveProduction() handoffInteractiveDeps {
	return handoffInteractiveDeps{
		ctx: context.Background(), prompt: handoffInteractiveTTY, newID: worktree.NewOperationID,
		profile: start.LoadSelectedProfile, config: send.LoadTransportConfig,
		preview: start.Preview, local: start.ExecuteLocal, sendPreview: send.Preview,
		probe: send.Probe, send: send.Execute, remoteLoad: collect.LoadRemoteInputs,
		remotePreview: collect.PreviewRemote, remoteReview: collect.ReviewRemote,
		recover: collect.RecoverRemote, applyReview: collect.ReviewApply, apply: collect.Apply,
	}
}

func handoffInteractiveTTY(p handoffInteractivePrompt) handoffInteractiveConsent {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return handoffInteractiveConsent{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return handoffInteractiveConsent{}
	}
	if !handoffInteractiveTerminal(f.Fd()) {
		return handoffInteractiveConsent{}
	}
	return handoffInteractiveDialog(f, f, p)
}

func handoffInteractiveDialog(in io.Reader, out io.Writer, p handoffInteractivePrompt) handoffInteractiveConsent {
	if !handoffPlanDigest.MatchString(p.Digest) {
		return handoffInteractiveConsent{}
	}
	data, err := json.MarshalIndent(p.Review, "", "  ")
	if err != nil || len(data) > collect.MaxRemoteReviewBytes {
		return handoffInteractiveConsent{}
	}
	text := fmt.Sprintf("\n%s\n%s\nComplete reviewed metadata (not source bytes):\n%s\n", p.Stage, p.Effects, data)
	if p.AckLocal {
		text += "OWNER ASSERTION: I originally observed successful LocalReady output AND successful exit, not merely saved markers.\n"
	}
	if p.AckWorkspace {
		text += "OWNER ASSERTION: This is the original sender-observed workspace receipt with known zero sender exit, not inferred from a review or receipt file.\n"
	}
	if p.Quiescent {
		text += "QUIESCENCE ASSERTION: Current source, policy, configuration and cooperating writers remain stable throughout this stage.\n"
	}
	text += "No automatic retry, rollback, installation, Git stash or repair. Qualification gates remain closed.\n"
	reader := bufio.NewReader(io.LimitReader(in, 4096))
	// Assertions have separate explicit answers; the digest reply alone is not an ACK.
	ask := func(question, answer string) bool {
		message := question + "\nReply exactly: " + answer + "\n> "
		if n, err := io.WriteString(out, message); err != nil || n != len(message) {
			return false
		}
		line, err := reader.ReadString('\n')
		return err == nil && strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r") == answer
	}
	if n, err := io.WriteString(out, text); err != nil || n != len(text) {
		return handoffInteractiveConsent{}
	}
	c := handoffInteractiveConsent{}
	if p.AckLocal {
		c.AckLocal = ask("Confirm the LocalReady owner assertion above.", "ack local-ready")
		if !c.AckLocal {
			return handoffInteractiveConsent{}
		}
	}
	if p.AckWorkspace {
		c.AckWorkspace = ask("Confirm the workspace owner assertion above.", "ack workspace")
		if !c.AckWorkspace {
			return handoffInteractiveConsent{}
		}
	}
	if p.Quiescent {
		c.Quiescent = ask("Confirm the quiescence assertion above.", "ack quiescent")
		if !c.Quiescent {
			return handoffInteractiveConsent{}
		}
	}
	c.Granted = ask("Authorize only these reviewed effects, with the assertions above.", "yes "+p.Digest)
	return c
}

type handoffInteractivePhase struct {
	Disposition string        `json:"disposition"`
	Result      any           `json:"result,omitempty"`
	Error       *handoffError `json:"error,omitempty"`
}

type finalWorkflowResult struct {
	Contract      string                        `json:"contract"`
	Version       int                           `json:"version"`
	Disposition   string                        `json:"disposition"`
	OperationID   string                        `json:"operation_id,omitempty"`
	AttemptID     string                        `json:"attempt_id,omitempty"`
	CaptureID     string                        `json:"capture_id,omitempty"`
	LocalStart    handoffInteractivePhase       `json:"localStart"`
	Send          handoffInteractivePhase       `json:"send"`
	Capture       handoffInteractivePhase       `json:"capture"`
	Apply         handoffInteractivePhase       `json:"apply"`
	LocalReady    *handoffResponse              `json:"local_ready,omitempty"`
	CollectResult *handoffCollectRemoteResponse `json:"collect_result,omitempty"`
	Warning       string                        `json:"warning"`
	Help          string                        `json:"help,omitempty"`
	Error         *handoffError                 `json:"error,omitempty"`
}

func handoffInteractiveEmit(r finalWorkflowResult, out, diagnostic io.Writer, code int) int {
	b, err := json.Marshal(r)
	if err != nil || len(b)+1 > collect.MaxRemoteReviewBytes {
		// Preserve phase dispositions/IDs, but explicitly report that complete
		// continuation envelopes could not be delivered. Never claim refusal after effects.
		r.Disposition = "unknown"
		r.LocalStart.Result, r.Send.Result, r.Capture.Result, r.Apply.Result = nil, nil, nil, nil
		r.LocalReady, r.CollectResult = nil, nil
		r.Warning = "Complete result/envelopes exceeded output bounds and are omitted. Earlier phase dispositions remain recorded; preserve retained evidence without replay."
		r.Error = &handoffError{Code: "bounds", Message: "Complete workflow output unavailable; outcome reporting is incomplete."}
		b, _ = json.Marshal(r)
		code = 1
	}
	b = append(b, '\n')
	if n, err := out.Write(b); err != nil || n != len(b) {
		_, _ = io.WriteString(diagnostic, "ygg: interactive workflow output unknown; preserve earlier work/recovery without replay\n")
		return 1
	}
	return code
}

func runHandoffInteractive(args []string, out, diagnostic io.Writer, deps handoffInteractiveDeps) int {
	r := finalWorkflowResult{Contract: "ygg.handoff.interactive-cli.v1", Version: 1, Disposition: "refused",
		Warning: "Independent phases; earlier successes are preserved. Send and source Apply qualification remain blocked. No automatic persistence, rollback or replay."}
	r.LocalStart.Disposition, r.Send.Disposition, r.Capture.Disposition, r.Apply.Disposition = "not_attempted", "not_attempted", "not_attempted", "not_attempted"
	emit := func(code int) int { return handoffInteractiveEmit(r, out, diagnostic, code) }
	usage := func() int {
		r.Error = &handoffError{Code: "usage", Message: "Invalid interactive arguments; use start --interactive help or collect --interactive help."}
		return emit(2)
	}
	if len(args) < 2 || (args[0] != "start" && args[0] != "collect") {
		return usage()
	}
	if len(args) == 3 && args[1] == "--interactive" && (args[2] == "help" || args[2] == "--help" || args[2] == "-h") {
		r.Disposition, r.Help = "help", handoffInteractiveHelp
		return emit(0)
	}
	f := flags("ygg handoff interactive", io.Discard)
	interactive := f.Bool("interactive", false, "controlling TTY consent")
	profile := f.String("profile", "", "explicit profile")
	transport := f.String("transport-config", "", "explicit transport configuration")
	operation := f.String("operation-id", "", "operation UUID")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact profile alias")
	var branch, base, attempt, capture, ready, policy, receipt, reviewFile, root *string
	var remote *bool
	if args[0] == "start" {
		branch, base, attempt = f.String("branch", "", "new branch"), f.String("base", "HEAD", "base"), f.String("attempt-id", "", "send attempt UUID")
	} else {
		remote = f.Bool("remote", false, "remote collection only")
		capture = f.String("capture-id", "", "capture UUID")
		ready, policy = f.String("local-ready-file", "", "successful local envelope"), f.String("policy-file", "", "current policy")
		receipt, reviewFile = f.String("workspace-receipt-file", "", "original receipt"), f.String("send-review-file", "", "historical send review")
		root = f.String("recovery-root", "", "existing recovery root")
	}
	if !handoffSendUnique(f, args[1:]) || f.Parse(args[1:]) != nil || f.NArg() != 0 || !*interactive || *profile == "" || *transport == "" || !machine.set {
		return usage()
	}
	seen := map[string]bool{}
	f.Visit(func(v *flag.Flag) { seen[v.Name] = true })
	if seen["operation-id"] && !handoffOperationID.MatchString(*operation) {
		return usage()
	}
	if args[0] == "start" {
		if *branch == "" || *base == "" || seen["attempt-id"] && !handoffOperationID.MatchString(*attempt) {
			return usage()
		}
	} else if !*remote || !seen["operation-id"] || *ready == "" || *policy == "" || *receipt == "" || *reviewFile == "" || *root == "" || seen["capture-id"] && !handoffOperationID.MatchString(*capture) {
		return usage()
	}
	allocate := func(id *string) bool {
		if *id == "" {
			var err error
			*id, err = deps.newID()
			if err != nil {
				return false
			}
		}
		return handoffOperationID.MatchString(*id)
	}
	if !allocate(operation) {
		return usage()
	}
	r.OperationID = *operation
	if args[0] == "start" {
		if !allocate(attempt) || *operation == *attempt {
			return usage()
		}
		r.AttemptID = *attempt
	} else {
		if !allocate(capture) || *operation == *capture {
			return usage()
		}
		r.CaptureID = *capture
	}
	pf, err := filepath.Abs(*profile)
	if err != nil {
		return usage()
	}
	ctx := deps.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// A new SDK budget starts after each human review, bounded by the caller's context.
	budget := func() (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, 15*time.Minute) }
	phase := &r.LocalStart
	if args[0] == "collect" {
		phase = &r.Capture
	}
	fail := func(err error) int {
		problem := handoffClassifyError(err)
		if args[0] == "collect" {
			problem = handoffApplyClassify(err)
		} else if phase == &r.Send {
			problem = handoffSendClassify(err)
		}
		phase.Error, r.Error = &problem, &problem
		if phase.Disposition == "not_attempted" {
			phase.Disposition = "refused"
		}
		r.Disposition = "stopped"
		return emit(1)
	}
	consent := func(p handoffInteractivePrompt) (handoffInteractiveConsent, bool) {
		if ctx.Err() != nil || !handoffPlanDigest.MatchString(p.Digest) {
			return handoffInteractiveConsent{}, false
		}
		c := deps.prompt(p)
		ok := c.Granted && (!p.AckLocal || c.AckLocal) && (!p.AckWorkspace || c.AckWorkspace) && (!p.Quiescent || c.Quiescent) && ctx.Err() == nil
		return c, ok
	}
	decline := func() int { phase.Disposition = "declined"; r.Disposition = "declined"; return emit(1) }
	if args[0] == "start" {
		load := func() (start.Profile, send.Config, error) {
			p, err := deps.profile(pf, machine.value)
			if err != nil {
				return p, send.Config{}, err
			}
			c, err := deps.config(*transport, p)
			return p, c, err
		}
		p, cfg, err := load()
		if err != nil {
			return fail(err)
		}
		recheck := func() (start.Profile, send.Config, error) {
			fresh, current, err := load()
			if err != nil || !handoffInteractiveSame(p, fresh) || !handoffInteractiveSame(cfg, current) {
				return start.Profile{}, send.Config{}, start.ErrStale
			}
			return fresh, current, nil
		}
		sdk, cancel := budget()
		plan, err := deps.preview(sdk, p, start.Args{OperationID: *operation, Branch: *branch, Base: *base})
		cancel()
		if err != nil {
			return fail(err)
		}
		if _, ok := consent(handoffInteractivePrompt{Stage: "Local Start", Digest: plan.Digest, Review: plan, Quiescent: true,
			Effects: "Create exactly the operation-storage directories listed in a v2 root_creation_effect, the reviewed Git worktree and private retained payload. Legacy v1 plans cannot create storage. Checkout processing must remain inactive; private attachments are unsupported and refused by SDK. No SSH, remote creation or permission repair; other lifecycle prerequisites remain native."}); !ok {
			return decline()
		}
		current, _, err := recheck()
		if err != nil {
			return fail(err)
		}
		pd, err := current.Digest()
		if err != nil {
			return fail(err)
		}
		qd, err := current.PolicyDigest()
		if err != nil {
			return fail(err)
		}
		sdk, cancel = budget()
		result, err := deps.local(sdk, current, plan, start.LocalApproval{Confirmed: true, Quiescent: true, PlanDigest: plan.Digest, ProfileDigest: pd, PolicyDigest: qd})
		cancel()
		r.LocalStart.Disposition, r.LocalStart.Result = "unknown", result
		if err != nil {
			return fail(err)
		}
		if result.Disposition != "local_ready" {
			return fail(start.ErrLocalUnknown)
		}
		r.LocalStart.Disposition = "local_ready"
		r.LocalReady = &handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "local_ready", Warning: "Observed successful local Start; no remote readiness implied.", Local: &result}
		phase = &r.Send
		makeInputs := func() (send.Inputs, send.IntentPreview, error) {
			fresh, c, err := recheck()
			if err != nil {
				return send.Inputs{}, send.IntentPreview{}, err
			}
			in := send.Inputs{Profile: fresh, Transport: c, OperationID: *operation, AttemptID: *attempt, LocalReady: result}
			v, err := deps.sendPreview(in)
			return in, v, err
		}
		in, v, err := makeInputs()
		if err != nil {
			return fail(err)
		}
		if _, ok := consent(handoffInteractivePrompt{Stage: "Send metadata probe", Digest: v.Digest, Review: v, Quiescent: true, Effects: handoffSendProbeWarning + " Separate source export is NOT authorized. LocalReady was observed successful by this driver in memory."}); !ok {
			return decline()
		}
		in, fresh, err := makeInputs()
		if err != nil || fresh.Digest != v.Digest {
			return fail(send.ErrStale)
		}
		sdk, cancel = budget()
		review, err := deps.probe(sdk, in, v.Digest, true)
		cancel()
		if err != nil {
			return fail(err)
		}
		if review.Preview.Digest != v.Digest {
			return fail(send.ErrStale)
		}
		if _, ok := consent(handoffInteractivePrompt{Stage: "Send source export and remote creation intent", Digest: review.Digest, Review: review, Quiescent: true, Effects: handoffSendExecuteWarning + " Reviewed intent includes source bytes, remote worktree creation, receive and journal; public gate refuses before those effects. No automatic storage creation or retry."}); !ok {
			return decline()
		}
		in, fresh, err = makeInputs()
		if err != nil || fresh.Digest != v.Digest {
			return fail(send.ErrStale)
		}
		sdk, cancel = budget()
		sent, err := deps.send(sdk, in, review, review.Digest, true, true)
		cancel()
		r.Send.Result, r.Send.Disposition = sent, "unknown"
		if errors.Is(err, coordinator.ErrQualification) {
			r.Send.Disposition = "qualification_blocked"
		}
		if err != nil {
			return fail(err)
		}
		if sent.Disposition != "acknowledged" || sent.Receipt == nil {
			return fail(coordinator.ErrUnknown)
		}
		r.Send.Disposition, r.Disposition = "acknowledged", "completed"
		return emit(0)
	}
	loadRemote := func() (collect.RemoteInputs, collect.RemotePreview, error) {
		in, err := deps.remoteLoad(pf, machine.value, *operation, *capture, *ready, *policy, *receipt, *reviewFile, *transport, *root)
		if err != nil {
			return in, collect.RemotePreview{}, err
		}
		v, err := deps.remotePreview(in)
		return in, v, err
	}
	in, v, err := loadRemote()
	if err != nil {
		return fail(err)
	}
	recheckRemote := func() (collect.RemoteInputs, error) {
		fresh, preview, err := loadRemote()
		if err != nil || preview.Digest != v.Digest || !handoffInteractiveSame(in, fresh) {
			return collect.RemoteInputs{}, collect.ErrStale
		}
		return fresh, nil
	}
	ack, ok := consent(handoffInteractivePrompt{Stage: "Collect SSH metadata review", Digest: v.Digest, Review: v, AckLocal: true, AckWorkspace: true, Quiescent: true, Effects: handoffCollectRemoteReviewWarning})
	if !ok {
		return decline()
	}
	current, err := recheckRemote()
	if err != nil {
		return fail(err)
	}
	sdk, cancel := budget()
	review, err := deps.remoteReview(sdk, current, v.Digest, ack.AckLocal, ack.AckWorkspace)
	cancel()
	if err != nil {
		return fail(err)
	}
	if review.Preview.Digest != v.Digest {
		return fail(collect.ErrStale)
	}
	captureAck, ok := consent(handoffInteractivePrompt{Stage: "Remote capture and recovery", Digest: review.Digest, Review: review, AckLocal: true, AckWorkspace: true, Quiescent: true, Effects: handoffCollectRemoteCaptureWarning + " Mac arm64/native privacy requirements are unchanged. Active capture may become unknown; never retry automatically."})
	if !ok {
		return decline()
	}
	current, err = recheckRemote()
	if err != nil {
		return fail(err)
	}
	sdk, cancel = budget()
	recovered, err := deps.recover(sdk, current, review, review.Digest, captureAck.AckLocal, captureAck.AckWorkspace, captureAck.Quiescent)
	cancel()
	r.Capture.Result, r.Capture.Disposition = recovered, "unknown"
	if recovered.Contract != "" {
		r.Capture.Disposition = recovered.Disposition
	}
	if err != nil {
		if r.Capture.Disposition == "recovery_verified_review_clean" {
			r.Capture.Disposition = "recovery_verified_local_unknown"
		}
		return fail(err)
	}
	if recovered.SourceApplied || recovered.Disposition != "recovery_verified_review_clean" || recovered.Recovery == nil || recovered.Recovery.Disposition != "verified" || recovered.Review == nil {
		return fail(collect.ErrUnknown)
	}
	r.CollectResult = &handoffCollectRemoteResponse{Contract: "ygg.handoff.collect-remote-cli.v1", Version: 1, Disposition: recovered.Disposition, Warning: handoffCollectRemoteCaptureWarning, Result: &recovered}
	phase = &r.Apply
	applyInputs := func() (collect.ApplyInputs, error) {
		fresh, err := recheckRemote()
		if err != nil {
			return collect.ApplyInputs{}, err
		}
		return collect.ApplyInputs{Profile: fresh.Profile, OperationID: fresh.OperationID, CaptureID: fresh.CaptureID, LocalReady: fresh.LocalReady, Policy: fresh.Policy, RecoveryRoot: fresh.RecoveryRoot, CollectResult: recovered}, nil
	}
	ai, err := applyInputs()
	if err != nil {
		return fail(err)
	}
	sdk, cancel = budget()
	plan, err := deps.applyReview(sdk, ai, captureAck.AckLocal, true, captureAck.Quiescent)
	cancel()
	if err != nil {
		return fail(err)
	}
	applyAck, ok := consent(handoffInteractivePrompt{Stage: "Source Apply intent", Digest: plan.Digest, Review: plan, AckLocal: true, Quiescent: true, Effects: handoffApplyExecuteWarning + " Recovery completion was observed by this driver in memory. Review includes exact per-path mode mapping, source effects and journal. Cooperative writers only, no arbitrary-writer CAS, no whole-tree atomicity or rollback."})
	if !ok {
		return decline()
	}
	ai, err = applyInputs()
	if err != nil {
		return fail(err)
	}
	sdk, cancel = budget()
	applied, err := deps.apply(sdk, ai, plan, collect.ApplyApproval{Confirmed: true, AcknowledgedLocalReady: applyAck.AckLocal, AcknowledgedRecovery: true, Quiescent: applyAck.Quiescent, PlanDigest: plan.Digest})
	cancel()
	r.Apply.Result, r.Apply.Disposition = applied, "unknown"
	if errors.Is(err, collect.ErrApplyQualification) {
		r.Apply.Disposition = "qualification_blocked"
	}
	if err != nil {
		return fail(err)
	}
	if applied.Disposition != "applied" || applied.Source != "applied" {
		return fail(collect.ErrApplyUnknown)
	}
	r.Apply.Disposition, r.Disposition = "applied", "completed"
	return emit(0)
}

func handoffInteractiveSame(a, b any) bool {
	x, e1 := json.Marshal(a)
	y, e2 := json.Marshal(b)
	return e1 == nil && e2 == nil && string(x) == string(y)
}
