package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"time"

	"yggdrasil/internal/handoff/collect"
)

const handoffApplyHelp = `Usage: ygg handoff apply --profile FILE --machine SSH_ALIAS --operation-id UUID --capture-id UUID --local-ready-file LOCAL-READY.json --policy-file CURRENT-POLICY.json --recovery-root DIRECTORY --collect-result-file COLLECT-RESULT.json --acknowledge-local-ready --acknowledge-recovery --quiescent [--json]
Default: fresh local apply review only. Reads all retained returned bytes and affected source paths, plus read-only lifecycle/Git metadata. No source writes, owner lock, journal, SSH or recapture. Any conflict, unknown state, unsafe metadata or missing acknowledgment refuses the whole plan.
Confirmed attempt: repeat the same selection and acknowledgments with --execute --plan-file APPLY-PLAN.json --confirm-plan DIGEST
Apply remains qualification-blocked before backend I/O, owner acquisition, journal creation or source effects. No command flag, saved marker or peer metadata enables native mutation qualification.
--acknowledge-recovery asserts observed verified recovery completion and complete output, not necessarily zero overall Collect status: a completed verified recovery may have reported conflicts/unknown local review. Partial or publication-unknown recovery is never acceptable. A clean old report is not current truth or apply permission.
The effect engine uses cooperative quiescent writers and non-atomic guarded per-file operations, not whole-tree transactions or arbitrary-writer CAS. New files/directories are private; existing canonical privacy classes and file GID are preserved. Unsupported ACLs/xattrs/flags/modes refuse rather than silently change security metadata. No automatic merge, rollback, resume, deletion of evidence, Git stage/stash/reset/commit, or index refresh.`

const handoffApplyReviewWarning = "Read-only apply review: verifies acknowledged recovery bytes and current affected paths; no source writes, locks, journal or SSH. A plan does not reserve paths or qualify native mutation."
const handoffApplyExecuteWarning = "Explicit apply attempt: public native mutation qualification remains blocked. Once qualified, per-file effects are non-atomic; recovery and truthful partial/unknown evidence must be preserved without replay."

type handoffApplyResponse struct {
	Contract    string               `json:"contract"`
	Version     int                  `json:"version"`
	Disposition string               `json:"disposition"`
	Warning     string               `json:"warning"`
	Help        string               `json:"help,omitempty"`
	Plan        *collect.ApplyPlan   `json:"plan"`
	Result      *collect.ApplyResult `json:"result"`
	Error       *handoffError        `json:"error"`
}

type handoffApplyDeps struct {
	load     func(string, string, string, string, string, string, string, string) (collect.ApplyInputs, error)
	review   func(context.Context, collect.ApplyInputs, bool, bool, bool) (collect.ApplyPlan, error)
	loadPlan func(string, collect.ApplyInputs) (collect.ApplyPlan, error)
	apply    func(context.Context, collect.ApplyInputs, collect.ApplyPlan, collect.ApplyApproval) (collect.ApplyResult, error)
}

func handoffApplyProduction() handoffApplyDeps {
	return handoffApplyDeps{collect.LoadApplyInputs, collect.ReviewApply, collect.LoadApplyPlan, collect.Apply}
}

func runHandoffApply(args []string, out, diagnostic io.Writer, deps handoffApplyDeps) int {
	r := handoffApplyResponse{Contract: "ygg.handoff.apply-cli.v1", Version: 1, Disposition: "refused", Warning: handoffApplyReviewWarning}
	emit := func(code int) int {
		b, err := json.Marshal(r)
		if err != nil || len(b)+1 > collect.MaxApplyBytes {
			hadResult := r.Result != nil
			r.Plan, r.Result = nil, nil
			r.Disposition = "refused"
			if hadResult {
				r.Disposition = "unknown"
			}
			r.Error = &handoffError{Code: "bounds", Message: "Apply output exceeds bounds; preserve journal, staging and recovery evidence without replay."}
			b, _ = json.Marshal(r)
			code = 1
		}
		b = append(b, '\n')
		if n, err := out.Write(b); err != nil || n != len(b) {
			_, _ = io.WriteString(diagnostic, "ygg: apply output unavailable; inspect apply and recovery evidence without replay\n")
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		r.Plan = nil
		problem := handoffApplyClassify(err)
		r.Error = &problem
		if r.Result == nil {
			r.Disposition = "refused"
		} else if r.Result.Disposition == "applied" || r.Result.Source == "applied" {
			r.Result.Disposition, r.Result.Source, r.Disposition = "unknown", "unknown", "unknown"
		}
		return emit(code)
	}
	usage := func() int {
		r.Error = &handoffError{Code: "usage", Message: "Invalid apply arguments; use ygg handoff apply help."}
		return emit(2)
	}
	if len(args) == 2 && args[0] == "apply" && (args[1] == "help" || args[1] == "--help" || args[1] == "-h") {
		r.Disposition, r.Help = "review_only", handoffApplyHelp
		return emit(0)
	}
	if len(args) == 0 || args[0] != "apply" {
		return usage()
	}
	f := flags("ygg handoff apply", io.Discard)
	profile := f.String("profile", "", "unchanged historical profile")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact original destination alias; no host contacted")
	operation := f.String("operation-id", "", "original local Start UUID")
	capture := f.String("capture-id", "", "verified returned capture UUID")
	ready := f.String("local-ready-file", "", "saved observed local-ready output")
	policy := f.String("policy-file", "", "current local apply policy")
	root := f.String("recovery-root", "", "existing private recovery root")
	resultFile := f.String("collect-result-file", "", "complete observed verified Collect result")
	ackLocal := f.Bool("acknowledge-local-ready", false, "assert observed successful LocalReady")
	ackRecovery := f.Bool("acknowledge-recovery", false, "assert observed verified recovery completion/output")
	quiet := f.Bool("quiescent", false, "stable current source/configuration and cooperating writers")
	execute := f.Bool("execute", false, "exact reviewed source-apply attempt (qualification blocked)")
	planFile := f.String("plan-file", "", "complete saved apply review")
	confirm := f.String("confirm-plan", "", "exact full apply-plan digest")
	f.Bool("json", false, "always JSON")
	if !handoffSendUnique(f, args[1:]) || f.Parse(args[1:]) != nil || f.NArg() != 0 || *profile == "" || !machine.set ||
		!handoffOperationID.MatchString(*operation) || !handoffOperationID.MatchString(*capture) || *operation == *capture ||
		*ready == "" || *policy == "" || *root == "" || *resultFile == "" || !*ackLocal || !*ackRecovery || !*quiet {
		return usage()
	}
	seen := map[string]bool{}
	f.Visit(func(v *flag.Flag) { seen[v.Name] = true })
	if *execute {
		if *planFile == "" || !handoffPlanDigest.MatchString(*confirm) {
			return usage()
		}
		r.Warning = handoffApplyExecuteWarning
	} else if seen["execute"] || seen["plan-file"] || seen["confirm-plan"] {
		return usage()
	}
	load := func() (collect.ApplyInputs, error) {
		return deps.load(*profile, machine.value, *operation, *capture, *ready, *policy, *root, *resultFile)
	}
	in, err := load()
	if err != nil {
		return fail(err, 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if !*execute {
		plan, err := deps.review(ctx, in, *ackLocal, *ackRecovery, *quiet)
		if err != nil {
			return fail(err, 1)
		}
		current, err := load()
		if err != nil || !handoffApplySameInputs(in, current) {
			return fail(collect.ErrStale, 1)
		}
		r.Disposition, r.Plan = "review_only", &plan
		return emit(0)
	}
	plan, err := deps.loadPlan(*planFile, in)
	if err != nil {
		return fail(err, 1)
	}
	if plan.Digest != *confirm {
		return fail(collect.ErrApplyApproval, 1)
	}
	current, err := load()
	if err != nil || !handoffApplySameInputs(in, current) {
		return fail(collect.ErrStale, 1)
	}
	result, err := deps.apply(ctx, current, plan, collect.ApplyApproval{Confirmed: true, AcknowledgedLocalReady: *ackLocal, AcknowledgedRecovery: *ackRecovery, Quiescent: *quiet, PlanDigest: *confirm})
	if result.Contract != "" {
		r.Result, r.Disposition = &result, result.Disposition
	}
	if err != nil {
		return fail(err, 1)
	}
	if result.Disposition != "applied" || result.Source != "applied" {
		return fail(collect.ErrApplyUnknown, 1)
	}
	return emit(0)
}

func handoffApplySameInputs(a, b collect.ApplyInputs) bool {
	// Both values have passed bounded closed loading/validation. Whitespace and
	// input key order are not new intent; typed values and policy revisions are.
	x, e1 := json.Marshal(a)
	y, e2 := json.Marshal(b)
	return e1 == nil && e2 == nil && string(x) == string(y)
}

func handoffApplyClassify(err error) handoffError {
	for _, kind := range []struct {
		err           error
		code, message string
	}{
		{collect.ErrApplyQualification, "qualification_blocked", "Native source-mutation qualification is unavailable; no owner, journal or source effects were started."},
		{collect.ErrApplyApproval, "approval", "Both acknowledgments, quiescence and exact fresh plan confirmation are required."},
		{collect.ErrApplyExisting, "existing_apply", "The operation apply fence exists; inspect without replay, even with a different capture."},
		{collect.ErrApplyUnknown, "unknown", "Source effects are incomplete or unknown; preserve journal, staging and recovery without rollback or replay."},
		{collect.ErrApplyJournal, "journal", "Apply intent/outcome recording is unconfirmed; preserve all existing evidence."},
		{collect.ErrApplyMetadata, "source_metadata", "Affected source security metadata or mode is unsupported; no permission or metadata repair is performed."},
	} {
		if errors.Is(err, kind.err) {
			return handoffError{Code: kind.code, Message: kind.message}
		}
	}
	return handoffCollectClassify(err)
}
