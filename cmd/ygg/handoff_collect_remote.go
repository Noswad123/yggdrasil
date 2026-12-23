package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"strings"
	"time"

	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/worktree"
)

const handoffCollectRemoteHelp = `Usage: ygg handoff collect --remote --profile FILE --machine SSH_ALIAS --operation-id UUID --local-ready-file LOCAL-READY.json --policy-file CURRENT-POLICY.json --workspace-receipt-file RECEIPT.json --send-review-file SEND-REVIEW.json --transport-config COLLECT-SSH.json --recovery-root DIRECTORY [--capture-id UUID] [--json]
Default: offline preview of explicit local evidence and current approved scope. No retained/source bytes, peer construction, SSH, or recovery creation. Preserve the returned capture_id and preview digest.
Remote helper review: repeat selections with --capture-id UUID --review-remote --confirm-preview DIGEST --acknowledge-local-ready --acknowledge-workspace
This invokes the selected machine's collect-helper capabilities and intent review. Trusted SSH configuration hooks may execute. Helper review echoes validated intent; it does not establish current workspace availability, native qualification or sender acknowledgment.
Capture and recovery: repeat selections with --capture-id UUID --capture-remote --review-file REMOTE-REVIEW.json --confirm-review DIGEST --acknowledge-local-ready --acknowledge-workspace --quiescent
Uses the full saved remote review, fresh inputs and negotiation, and local storage/privacy preflight before capture. Recovery requires Mac arm64; native validation remains pending. Readiness requires complete approved bytes, actual EOF, intent upload/half-close, known zero helper exit and successful cleanup. Conflicts/unknown local state preserve verified recovery. No source/index writes or source apply.
Workspace receipt must be the exact original sender-observed receipt with known successful exit, separately asserted by --acknowledge-workspace. A send review or ready.json is not completion evidence. Expected root identity comes from the historical Send review, never the capture header. Public Send remains qualification-blocked; these inputs do not bypass it.
Collect transport configuration is a separate closed ygg.handoff.collect-ssh-config.v1 file naming the collect helper, not the legacy Send helper. No installation, host trust repair, arbitrary SSH options, retries, namespace adoption or permission overrides. Local-file collection/stream flags cannot be mixed with remote mode.`

const handoffCollectRemoteOfflineWarning = "Offline remote-Collect preview only: explicit local evidence, not current remote/source observations. No SSH or recovery creation. Receipt data and review digests are not sender acknowledgment or native qualification."
const handoffCollectRemoteReviewWarning = "Explicit SSH helper metadata review: trusted SSH configuration hooks may execute. The helper echoes intent without opening source; workspace availability and returned inventory remain unknown. No recovery or source writes."
const handoffCollectRemoteCaptureWarning = "Explicit SSH capture and private local recovery: approved source paths may be read. Readiness requires stream and producer completion. Verified recovery is preserved on conflicts/unknown state; no source/index writes or automatic replay."

type handoffCollectRemoteResponse struct {
	Contract    string                 `json:"contract"`
	Version     int                    `json:"version"`
	Disposition string                 `json:"disposition"`
	Warning     string                 `json:"warning"`
	Help        string                 `json:"help,omitempty"`
	Preview     *collect.RemotePreview `json:"preview"`
	Review      *collect.RemoteReview  `json:"review"`
	Result      *collect.Result        `json:"result"`
	Error       *handoffError          `json:"error"`
}

type handoffCollectRemoteDeps struct {
	load       func(string, string, string, string, string, string, string, string, string, string) (collect.RemoteInputs, error)
	preview    func(collect.RemoteInputs) (collect.RemotePreview, error)
	review     func(context.Context, collect.RemoteInputs, string, bool, bool) (collect.RemoteReview, error)
	loadReview func(string, collect.RemoteInputs) (collect.RemoteReview, error)
	recover    func(context.Context, collect.RemoteInputs, collect.RemoteReview, string, bool, bool, bool) (collect.Result, error)
	newCapture func() (string, error)
}

func handoffCollectRemoteProduction() handoffCollectRemoteDeps {
	return handoffCollectRemoteDeps{collect.LoadRemoteInputs, collect.PreviewRemote, collect.ReviewRemote, collect.LoadRemoteReview, collect.RecoverRemote, worktree.NewOperationID}
}

// Inspect option positions, not arbitrary argument values: a file operand named
// "--remote" must not select a different workflow. The real parser still refuses
// unknown, duplicate and mixed-mode options before opening input files.
func handoffCollectRemoteSelected(args []string) bool {
	booleans := map[string]bool{"json": true, "remote": true, "review-remote": true, "capture-remote": true,
		"recover-local": true, "acknowledge-local-ready": true, "acknowledge-workspace": true, "quiescent": true}
	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") || args[i] == "--" {
			return false
		}
		name, _, equals := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if name == "remote" {
			return true
		}
		if !equals && !booleans[name] {
			i++
		}
	}
	return false
}

func runHandoffCollectRemote(args []string, out, diagnostic io.Writer, deps handoffCollectRemoteDeps) int {
	r := handoffCollectRemoteResponse{Contract: "ygg.handoff.collect-remote-cli.v1", Version: 1, Disposition: "refused", Warning: handoffCollectRemoteOfflineWarning}
	emit := func(code int) int {
		b, err := json.Marshal(r)
		if err != nil || len(b)+1 > collect.MaxRemoteReviewBytes {
			r.Preview, r.Review = nil, nil
			r.Disposition = "refused"
			if r.Result != nil {
				r.Result.Review = nil
				r.Result.Disposition, r.Disposition = "unknown", "unknown"
				if r.Result.Recovery != nil && r.Result.Recovery.Disposition == "verified" {
					r.Result.Disposition, r.Disposition = "recovery_verified_local_unknown", "recovery_verified_local_unknown"
				}
			}
			r.Error = &handoffError{Code: "bounds", Message: "Remote Collect output exceeds bounds; preserve any recovery evidence without replay."}
			b, _ = json.Marshal(r)
			if len(b)+1 > collect.MaxRemoteReviewBytes {
				r.Result = nil
				r.Disposition = "unknown"
				b, _ = json.Marshal(r)
			}
			code = 1
		}
		b = append(b, '\n')
		if n, err := out.Write(b); err != nil || n != len(b) {
			_, _ = io.WriteString(diagnostic, "ygg: remote Collect output unavailable; preserve recovery evidence without replay\n")
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		r.Preview, r.Review = nil, nil
		problem := handoffCollectClassify(err)
		r.Error = &problem
		if r.Result == nil {
			r.Disposition = "refused"
		} else if r.Result.Disposition == "recovery_verified_review_clean" {
			r.Result.Disposition, r.Disposition = "recovery_verified_local_unknown", "recovery_verified_local_unknown"
		}
		return emit(code)
	}
	usage := func() int {
		r.Error = &handoffError{Code: "usage", Message: "Invalid remote Collect arguments; use ygg handoff collect --remote help."}
		return emit(2)
	}
	if len(args) == 3 && args[0] == "collect" && (args[1] == "--remote" || args[1] == "--remote=true" || args[1] == "-remote") &&
		(args[2] == "help" || args[2] == "--help" || args[2] == "-h") {
		r.Disposition, r.Help = "offline_preview", handoffCollectRemoteHelp
		return emit(0)
	}
	if len(args) == 0 || args[0] != "collect" {
		return usage()
	}
	f := flags("ygg handoff collect --remote", io.Discard)
	remote := f.Bool("remote", false, "explicit remote mode")
	profile := f.String("profile", "", "unchanged historical project profile")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact selected SSH alias")
	operation := f.String("operation-id", "", "original local Start operation UUID")
	capture := f.String("capture-id", "", "original reviewed capture UUID")
	ready := f.String("local-ready-file", "", "saved successful local-ready envelope")
	policy := f.String("policy-file", "", "explicit current ingress/read policy")
	receipt := f.String("workspace-receipt-file", "", "original sender-observed workspace receipt")
	sendReview := f.String("send-review-file", "", "historical complete Send review carrying the expected root")
	transport := f.String("transport-config", "", "separate Collect SSH configuration")
	root := f.String("recovery-root", "", "pre-existing private physical recovery root")
	review := f.Bool("review-remote", false, "explicit helper metadata review")
	confirmPreview := f.String("confirm-preview", "", "exact offline remote preview digest")
	captureRemote := f.Bool("capture-remote", false, "explicit capture and recovery")
	reviewFile := f.String("review-file", "", "complete saved remote review")
	confirmReview := f.String("confirm-review", "", "exact full remote review digest")
	ackLocal := f.Bool("acknowledge-local-ready", false, "assert successful local-ready output/exit")
	ackWorkspace := f.Bool("acknowledge-workspace", false, "assert original workspace receipt and sender zero exit")
	quiet := f.Bool("quiescent", false, "stable source/configuration and cooperating writers")
	f.Bool("json", false, "always JSON")
	if !handoffSendUnique(f, args[1:]) || f.Parse(args[1:]) != nil || f.NArg() != 0 || !*remote || *profile == "" || !machine.set ||
		!handoffOperationID.MatchString(*operation) || *ready == "" || *policy == "" || *receipt == "" || *sendReview == "" || *transport == "" || *root == "" || (*review && *captureRemote) {
		return usage()
	}
	seen := map[string]bool{}
	f.Visit(func(v *flag.Flag) { seen[v.Name] = true })
	if seen["review-remote"] && !*review || seen["capture-remote"] && !*captureRemote {
		return usage()
	}
	switch {
	case *review:
		if !*ackLocal || !*ackWorkspace || !handoffPlanDigest.MatchString(*confirmPreview) || !seen["capture-id"] || seen["quiescent"] || seen["review-file"] || seen["confirm-review"] {
			return usage()
		}
		r.Warning = handoffCollectRemoteReviewWarning
	case *captureRemote:
		if !*ackLocal || !*ackWorkspace || !*quiet || !seen["capture-id"] || *reviewFile == "" || !handoffPlanDigest.MatchString(*confirmReview) || seen["confirm-preview"] {
			return usage()
		}
		r.Warning = handoffCollectRemoteCaptureWarning
	default:
		if seen["confirm-preview"] || seen["confirm-review"] || seen["review-file"] || seen["acknowledge-local-ready"] || seen["acknowledge-workspace"] || seen["quiescent"] {
			return usage()
		}
	}
	if seen["capture-id"] {
		if !handoffOperationID.MatchString(*capture) || *capture == *operation {
			return usage()
		}
	} else {
		id, err := deps.newCapture()
		if err != nil {
			return fail(err, 1)
		}
		*capture = id
	}
	load := func() (collect.RemoteInputs, collect.RemotePreview, error) {
		in, err := deps.load(*profile, machine.value, *operation, *capture, *ready, *policy, *receipt, *sendReview, *transport, *root)
		if err != nil {
			return collect.RemoteInputs{}, collect.RemotePreview{}, err
		}
		p, err := deps.preview(in)
		return in, p, err
	}
	in, p, err := load()
	if err != nil {
		return fail(err, 1)
	}
	if *review && *confirmPreview != p.Digest {
		return fail(collect.ErrStale, 1)
	}
	recheck := func() (collect.RemoteInputs, error) {
		fresh, preview, err := load()
		if err != nil || preview.Digest != p.Digest {
			return collect.RemoteInputs{}, collect.ErrStale
		}
		return fresh, nil
	}
	in, err = recheck()
	if err != nil {
		return fail(err, 1)
	}
	switch {
	case *review:
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		review, err := deps.review(ctx, in, *confirmPreview, *ackLocal, *ackWorkspace)
		if err != nil {
			return fail(err, 1)
		}
		if _, err := recheck(); err != nil || review.Preview.Digest != p.Digest {
			return fail(collect.ErrStale, 1)
		}
		r.Disposition, r.Review = "review_only", &review
		return emit(0)
	case *captureRemote:
		review, err := deps.loadReview(*reviewFile, in)
		if err != nil {
			return fail(err, 1)
		}
		if review.Digest != *confirmReview {
			return fail(collect.ErrStale, 1)
		}
		in, err = recheck()
		if err != nil {
			return fail(err, 1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		result, err := deps.recover(ctx, in, review, *confirmReview, *ackLocal, *ackWorkspace, *quiet)
		if result.Contract != "" {
			r.Result, r.Disposition = &result, result.Disposition
		}
		if err != nil {
			return fail(err, 1)
		}
		if result.SourceApplied || result.Disposition != "recovery_verified_review_clean" || result.Recovery == nil || result.Recovery.Disposition != "verified" || result.Review == nil {
			return fail(collect.ErrUnknown, 1)
		}
		return emit(0)
	default:
		r.Disposition, r.Preview = "offline_preview", &p
		return emit(0)
	}
}
