package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strings"
	"time"

	"yggdrasil/internal/handoff/coordinator"
	handoffsend "yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

const handoffSendHelp = `Usage: ygg handoff send --profile FILE --machine SSH_ALIAS --operation-id UUID --local-ready-file LOCAL-READY.json --transport-config SSH.json [--attempt-id UUID] [--json]
Default: offline intent preview only. Reads the explicit local input files; no source/blob bytes, SSH, worktree creation or journal writes. Preserve the returned attempt_id and preview digest.
Metadata review: repeat the selection with --attempt-id UUID --acknowledge-local-ready --probe-metadata --confirm-preview DIGEST
This explicitly invokes SSH for selected-root inspection, capabilities and root reinspection. Trusted SSH configuration hooks may execute; no retained source bytes are sent.
Confirmed attempt: repeat the selection with --attempt-id UUID --acknowledge-local-ready --execute --plan-file SEND-REVIEW.json --confirm-plan REVIEW_DIGEST --quiescent
Execution uses the complete saved send review and remains qualification-blocked before remote controls, receive, journal creation or retained source reads. No flag enables qualification. Send never repeats Start or adopts uncertain local readiness.
--acknowledge-local-ready asserts that the saved successful local-ready envelope was observed with successful exit, not merely found among retained markers. All modes emit bounded JSON. Machine selection is mandatory, including for legacy profiles. Transport configuration is a separate explicit closed JSON file, not SSH options.`

const handoffSendOfflineWarning = "Offline intent preview only: reads explicit local inputs, not retained/source bytes; no SSH or creation. Digests and saved local_ready-shaped data do not establish acknowledgment or qualification."
const handoffSendProbeWarning = "Explicit SSH metadata probe: trusted SSH configuration hooks may execute. No retained source bytes are sent, receiver started or journal created. Review remains native-qualification-blocked."
const handoffSendExecuteWarning = "Reviewed send attempt: native qualification remains blocked. Existing worktrees and payloads are preserved; uncertainty is never permission to replay."

type handoffSendResponse struct {
	Contract    string                     `json:"contract"`
	Version     int                        `json:"version"`
	Disposition string                     `json:"disposition"`
	Warning     string                     `json:"warning"`
	Help        string                     `json:"help,omitempty"`
	Preview     *handoffsend.IntentPreview `json:"preview"`
	Review      *handoffsend.Review        `json:"review"`
	Result      *coordinator.Result        `json:"result"`
	Error       *handoffError              `json:"error"`
}

// Per-call parser seams are private to owned tests. No runtime backend selection
// or coordinator qualification override is exposed through the command.
type handoffSendDeps struct {
	load       func(string, string, string, string, string, string) (handoffsend.Inputs, error)
	preview    func(handoffsend.Inputs) (handoffsend.IntentPreview, error)
	probe      func(context.Context, handoffsend.Inputs, string, bool) (handoffsend.Review, error)
	loadReview func(string, handoffsend.Inputs) (handoffsend.Review, error)
	execute    func(context.Context, handoffsend.Inputs, handoffsend.Review, string, bool, bool) (coordinator.Result, error)
	newAttempt func() (string, error)
}

func handoffSendProduction() handoffSendDeps {
	return handoffSendDeps{handoffsend.LoadInputs, handoffsend.Preview, handoffsend.Probe, handoffsend.LoadReview, handoffsend.Execute, worktree.NewOperationID}
}

// flag.Parse normally permits last-value-wins. Send refuses duplicates in all
// flag spellings so none of the selected machine, files or approvals is shadowed.
func handoffSendUnique(f *flag.FlagSet, args []string) bool {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") || args[i] == "--" {
			return false
		}
		name, _, equals := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		option := f.Lookup(name)
		if option == nil || seen[name] {
			return false
		}
		seen[name] = true
		boolean, isBoolean := option.Value.(interface{ IsBoolFlag() bool })
		if !equals && (!isBoolean || !boolean.IsBoolFlag()) {
			i++
			if i == len(args) {
				return false
			}
		}
	}
	return true
}

func runHandoffSend(args []string, out, diagnostic io.Writer, deps handoffSendDeps) int {
	r := handoffSendResponse{Contract: "ygg.handoff.send-cli.v1", Version: 1, Disposition: "refused", Warning: handoffSendOfflineWarning}
	emit := func(code int) int {
		data, err := json.Marshal(r)
		if err != nil || len(data)+1 > handoffsend.MaxReviewBytes {
			attemptOutcome := r.Result != nil
			r.Preview, r.Review, r.Result = nil, nil, nil
			r.Disposition = "refused"
			if attemptOutcome {
				r.Disposition = "unknown"
			}
			r.Error = &handoffError{Code: "bounds", Message: "Send output exceeds bounds; inspect any retained operation evidence."}
			data, _ = json.Marshal(r)
			code = 1
		}
		data = append(data, '\n')
		if n, err := out.Write(data); err != nil || n != len(data) {
			_, _ = io.WriteString(diagnostic, "ygg: handoff send output unavailable\n")
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		r.Preview, r.Review = nil, nil
		problem := handoffSendClassify(err)
		r.Error = &problem
		if r.Result == nil {
			r.Disposition = "refused"
		} else {
			r.Result.Receipt = nil
			if r.Result.Disposition == "acknowledged" {
				r.Result.Disposition, r.Disposition = "unknown", "unknown"
			}
		}
		return emit(code)
	}
	usage := func() int {
		r.Error = &handoffError{Code: "usage", Message: "Invalid send arguments; use ygg handoff send help."}
		return emit(2)
	}
	if len(args) == 2 && args[0] == "send" && (args[1] == "help" || args[1] == "--help" || args[1] == "-h") {
		r.Disposition, r.Help = "offline_preview", handoffSendHelp
		return emit(0)
	}
	if len(args) == 0 || args[0] != "send" {
		return usage()
	}
	f := flags("ygg handoff send", io.Discard)
	profile := f.String("profile", "", "explicit project profile file")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact selected SSH alias")
	operation := f.String("operation-id", "", "completed local Start operation UUID")
	attempt := f.String("attempt-id", "", "original send attempt UUID")
	ready := f.String("local-ready-file", "", "saved successful local-ready CLI envelope")
	transport := f.String("transport-config", "", "explicit SSH transport configuration file")
	probe := f.Bool("probe-metadata", false, "explicit SSH metadata observation")
	confirmPreview := f.String("confirm-preview", "", "exact offline preview digest")
	execute := f.Bool("execute", false, "confirmed send attempt (qualification remains blocked)")
	plan := f.String("plan-file", "", "complete saved send review or successful review CLI envelope")
	confirmPlan := f.String("confirm-plan", "", "exact full send review digest")
	ack := f.Bool("acknowledge-local-ready", false, "assert saved LocalReady was observed successful")
	quiet := f.Bool("quiescent", false, "stable source/configuration and cooperating writers")
	f.Bool("json", false, "always emits JSON")
	if !handoffSendUnique(f, args[1:]) || f.Parse(args[1:]) != nil || f.NArg() != 0 || *profile == "" || !machine.set ||
		*ready == "" || *transport == "" || !handoffOperationID.MatchString(*operation) || (*probe && *execute) {
		return usage()
	}
	seen := map[string]bool{}
	f.Visit(func(value *flag.Flag) { seen[value.Name] = true })
	if seen["probe-metadata"] && !*probe || seen["execute"] && !*execute {
		return usage()
	}
	switch {
	case *probe:
		if !*ack || !handoffPlanDigest.MatchString(*confirmPreview) || !seen["attempt-id"] || seen["quiescent"] || seen["plan-file"] || seen["confirm-plan"] {
			return usage()
		}
		r.Warning = handoffSendProbeWarning
	case *execute:
		if !*ack || !*quiet || !handoffPlanDigest.MatchString(*confirmPlan) || *plan == "" || !seen["attempt-id"] || seen["confirm-preview"] {
			return usage()
		}
		r.Warning = handoffSendExecuteWarning
	default:
		if seen["acknowledge-local-ready"] || seen["quiescent"] || seen["confirm-preview"] || seen["plan-file"] || seen["confirm-plan"] {
			return usage()
		}
	}
	if seen["attempt-id"] {
		if !handoffOperationID.MatchString(*attempt) || *attempt == *operation {
			return usage()
		}
	} else {
		id, err := deps.newAttempt()
		if err != nil {
			return fail(err, 1)
		}
		*attempt = id
	}
	load := func() (handoffsend.Inputs, handoffsend.IntentPreview, error) {
		in, err := deps.load(*profile, machine.value, *operation, *attempt, *ready, *transport)
		if err != nil {
			return handoffsend.Inputs{}, handoffsend.IntentPreview{}, err
		}
		v, err := deps.preview(in)
		return in, v, err
	}
	in, v, err := load()
	if err != nil {
		return fail(err, 1)
	}
	recheck := func() (handoffsend.Inputs, error) {
		current, fresh, err := load()
		if err != nil || fresh.Digest != v.Digest {
			return handoffsend.Inputs{}, handoffsend.ErrStale
		}
		return current, nil
	}
	if *probe && *confirmPreview != v.Digest {
		return fail(handoffsend.ErrApproval, 1)
	}
	in, err = recheck()
	if err != nil {
		return fail(err, 1)
	}
	switch {
	case *probe:
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		review, err := deps.probe(ctx, in, *confirmPreview, *ack)
		if err != nil {
			return fail(err, 1)
		}
		if _, err := recheck(); err != nil || review.Preview.Digest != v.Digest {
			return fail(handoffsend.ErrStale, 1)
		}
		r.Disposition, r.Review = "review_only", &review
		return emit(0)
	case *execute:
		review, err := deps.loadReview(*plan, in)
		if err != nil {
			return fail(err, 1)
		}
		if *confirmPlan != review.Digest {
			return fail(handoffsend.ErrApproval, 1)
		}
		in, err = recheck()
		if err != nil {
			return fail(err, 1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), coordinator.AttemptTimeout)
		defer cancel()
		result, err := deps.execute(ctx, in, review, *confirmPlan, *ack, *quiet)
		if result.Contract != "" {
			r.Result, r.Disposition = &result, result.Disposition
		}
		if err != nil {
			return fail(err, 1)
		}
		if result.Disposition != "acknowledged" || result.Receipt == nil {
			return fail(coordinator.ErrUnknown, 1)
		}
		return emit(0)
	default:
		r.Disposition, r.Preview = "offline_preview", &v
		return emit(0)
	}
}

func handoffSendClassify(err error) handoffError {
	for _, kind := range []struct {
		err           error
		code, message string
	}{
		{coordinator.ErrQualification, "qualification_blocked", "Native/tool execution qualification is unavailable; no receiver, journal or export was started."},
		{handoffsend.ErrApproval, "approval", "Fresh exact confirmation and explicit local-ready acknowledgment are required."},
		{coordinator.ErrApproval, "approval", "Fresh exact send and source approval is required."},
		{handoffsend.ErrStale, "stale", "Send inputs or reviewed bindings changed; request a new review without replay."},
		{coordinator.ErrStale, "stale", "The reviewed peer or payload changed; request a new review."},
		{handoffsend.ErrBounds, "bounds", "Send input exceeds bounds."},
		{handoffsend.ErrConfig, "transport_config", "Explicit SSH transport configuration is invalid or does not match the selected machine."},
		{handoffsend.ErrFile, "input_file", "An explicit send input file is unavailable, unsafe or in protected storage."},
		{handoffsend.ErrLocalReady, "local_ready", "Acknowledged local readiness could not be validated; inspect the original operation without replay."},
		{context.Canceled, "canceled", "Send review or execution was canceled; preserve any operation evidence."},
		{context.DeadlineExceeded, "timeout", "Send review or execution timed out; preserve any operation evidence."},
		{sshpeer.ErrUnsupported, "unsupported", "The selected local SSH transport platform is unsupported."},
		{handoffsend.ErrPeer, "peer", "Selected SSH peer inspection refused or remains unconfirmed."},
		{coordinator.ErrUnknown, "unknown", "Transfer outcome is unconfirmed; inspect retained evidence without replay."},
		{coordinator.ErrExisting, "existing_operation", "An operation fence exists; inspect without replay."},
		{start.ErrMachine, "machine", "Select an exact machine alias declared in the profile."},
	} {
		if errors.Is(err, kind.err) {
			return handoffError{Code: kind.code, Message: kind.message}
		}
	}
	return handoffError{Code: "send", Message: "Send preparation refused or remains unconfirmed; no automatic retry is authorized."}
}
