package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collect"
	"yggdrasil/internal/handoff/start"
)

const handoffCollectHelp = `Usage: ygg handoff collect --profile FILE --machine SSH_ALIAS --operation-id UUID --local-ready-file LOCAL-READY.json --policy-file CURRENT-POLICY.json --collection-file COLLECTION.json --stream-file RETURN.stream --recovery-root DIRECTORY [--json]
Default: offline local-fixture preview. Reads explicit metadata files and the stream file's metadata only. No stream/source/blob bytes, Git, SSH, recovery creation or source writes.
Confirmed local recovery/review: repeat the selection with --recover-local --confirm-preview DIGEST --acknowledge-local-ready --quiescent
This may retain a complete verified returned inventory in a new private recovery directory and read affected paths in the matching lifecycle checkout. Source and index are never written. Local recovery requires Mac arm64, pre-existing private physical storage and sampled headroom; native ObserveAffected behavior remains unqualified.
Native ACL privacy proof remains fail-closed and not runtime-qualified. Explicit absence requires a completed native query; present ACLs still require strict empty-ACL proof. There is no permission/ACL repair or override.
The historical profile must still match local Start. Current ingress policy is separate: all baseline and returned paths, including deleted/unchanged paths and explicit additions, require current local approval. Received names never approve themselves.
Requires a saved local_ready envelope originally observed with successful exit. Existing recovery namespaces are never adopted, resumed, overwritten, expired or deleted automatically. Conflicts/unknown local state preserve verified recovery and return nonzero status. This local-file mode is not live remote capture, remote completeness/authenticity evidence, source apply, or end-to-end handoff acceptance.
For separately reviewed SSH capture and recovery, use ygg handoff collect --remote help. Remote mode does not accept local collection/stream file flags.`

const handoffCollectOfflineWarning = "Offline local-fixture preview: explicit metadata only; no stream/source/blob bytes, SSH or recovery creation. Baseline lineage and returned bytes are not yet verified."
const handoffCollectRecoveryWarning = "Explicit local recovery and affected-path review: may create private recovery evidence and read approved local files. No source/index writes or SSH. Verified recovery is preserved on conflicts or unknown local state."

type handoffCollectResponse struct {
	Contract    string                 `json:"contract"`
	Version     int                    `json:"version"`
	Disposition string                 `json:"disposition"`
	Warning     string                 `json:"warning"`
	Help        string                 `json:"help,omitempty"`
	Preview     *collect.IntentPreview `json:"preview"`
	Result      *collect.Result        `json:"result"`
	Error       *handoffError          `json:"error"`
}

type handoffCollectDeps struct {
	load    func(string, string, string, string, string, string, string, string) (collect.Inputs, error)
	preview func(collect.Inputs) (collect.IntentPreview, error)
	recover func(context.Context, collect.Inputs, string, bool, bool) (collect.Result, error)
}

func handoffCollectProduction() handoffCollectDeps {
	return handoffCollectDeps{collect.LoadInputs, collect.Preview, collect.Recover}
}

func runHandoffCollect(args []string, out, diagnostic io.Writer, deps handoffCollectDeps) int {
	if handoffCollectRemoteSelected(args) {
		return runHandoffCollectRemote(args, out, diagnostic, handoffCollectRemoteProduction())
	}
	r := handoffCollectResponse{Contract: "ygg.handoff.collect-cli.v1", Version: 1, Disposition: "refused", Warning: handoffCollectOfflineWarning}
	emit := func(code int) int {
		data, err := json.Marshal(r)
		if err != nil || len(data)+1 > collect.MaxReportBytes {
			r.Preview = nil
			r.Disposition = "refused"
			if r.Result != nil {
				// A result-output failure cannot erase a verified recovery or turn
				// an uncertain local effect into a clean pre-effect refusal.
				r.Result.Review = nil
				r.Result.Disposition = "unknown"
				r.Disposition = "unknown"
				if r.Result.Recovery != nil && r.Result.Recovery.Disposition == "verified" {
					r.Result.Disposition = "recovery_verified_local_unknown"
					r.Disposition = r.Result.Disposition
				}
			}
			r.Error = &handoffError{Code: "bounds", Message: "Collect output exceeds bounds; inspect retained recovery evidence without replay."}
			data, _ = json.Marshal(r)
			if len(data)+1 > collect.MaxReportBytes {
				r.Result = nil
				r.Disposition = "unknown"
				data, _ = json.Marshal(r)
			}
			code = 1
		}
		data = append(data, '\n')
		if n, err := out.Write(data); err != nil || n != len(data) {
			_, _ = io.WriteString(diagnostic, "ygg: handoff collect output unavailable; inspect retained recovery without replay\n")
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		r.Preview = nil
		problem := handoffCollectClassify(err)
		r.Error = &problem
		if r.Result == nil {
			r.Disposition = "refused"
		} else if r.Result.Disposition == "recovery_verified_review_clean" {
			r.Result.Disposition = "recovery_verified_local_unknown"
			r.Disposition = r.Result.Disposition
		}
		return emit(code)
	}
	usage := func() int {
		r.Error = &handoffError{Code: "usage", Message: "Invalid collect arguments; use ygg handoff collect help."}
		return emit(2)
	}
	if len(args) == 2 && args[0] == "collect" && (args[1] == "help" || args[1] == "--help" || args[1] == "-h") {
		r.Disposition, r.Help = "offline_preview", handoffCollectHelp
		return emit(0)
	}
	if len(args) == 0 || args[0] != "collect" {
		return usage()
	}
	f := flags("ygg handoff collect", io.Discard)
	profile := f.String("profile", "", "unchanged historical profile file")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact historical destination alias; no machine is contacted")
	operation := f.String("operation-id", "", "original local Start operation UUID")
	ready := f.String("local-ready-file", "", "saved successful local-ready envelope")
	policy := f.String("policy-file", "", "explicit current local ingress policy")
	collection := f.String("collection-file", "", "complete declared Collection manifest")
	stream := f.String("stream-file", "", "explicit full returned-inventory transfer file")
	root := f.String("recovery-root", "", "existing private physical recovery root")
	recover := f.Bool("recover-local", false, "explicit recovery writes and affected local reads")
	confirm := f.String("confirm-preview", "", "exact current collect preview digest")
	ack := f.Bool("acknowledge-local-ready", false, "assert saved local Start was observed successful")
	quiet := f.Bool("quiescent", false, "stable source/configuration and cooperating writers")
	f.Bool("json", false, "always JSON")
	if !handoffSendUnique(f, args[1:]) || f.Parse(args[1:]) != nil || f.NArg() != 0 || *profile == "" || !machine.set || !handoffOperationID.MatchString(*operation) ||
		*ready == "" || *policy == "" || *collection == "" || *stream == "" || *root == "" {
		return usage()
	}
	if *recover {
		if !*ack || !*quiet || !handoffPlanDigest.MatchString(*confirm) {
			return usage()
		}
		r.Warning = handoffCollectRecoveryWarning
	} else {
		unwanted := false
		f.Visit(func(v *flag.Flag) {
			if v.Name == "recover-local" || v.Name == "confirm-preview" || v.Name == "acknowledge-local-ready" || v.Name == "quiescent" {
				unwanted = true
			}
		})
		if unwanted {
			return usage()
		}
	}
	load := func() (collect.Inputs, collect.IntentPreview, error) {
		in, err := deps.load(*profile, machine.value, *operation, *ready, *policy, *collection, *stream, *root)
		if err != nil {
			return collect.Inputs{}, collect.IntentPreview{}, err
		}
		v, err := deps.preview(in)
		return in, v, err
	}
	in, preview, err := load()
	if err != nil {
		return fail(err, 1)
	}
	if *recover && *confirm != preview.Digest {
		return fail(collect.ErrStale, 1)
	}
	current, fresh, err := load()
	if err != nil || fresh.Digest != preview.Digest {
		return fail(collect.ErrStale, 1)
	}
	in = current
	if !*recover {
		r.Disposition, r.Preview = "offline_preview", &fresh
		return emit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	result, err := deps.recover(ctx, in, *confirm, *ack, *quiet)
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
}

func handoffCollectClassify(err error) handoffError {
	for _, kind := range []struct {
		err           error
		code, message string
	}{
		{collect.ErrRecoveryPublication, "publication_unknown", "Recovery readiness may be visible; preserve evidence and inspect without replay."},
		{collect.ErrRecoveryExists, "existing_recovery", "The capture recovery namespace exists; never overwrite, adopt or replay it."},
		{collect.ErrRecoveryPrivacy, "recovery_privacy", "Private recovery ACL authority could not be established. Native privacy proof failed or is unavailable; preserve evidence and do not bypass refusal."},
		{collect.ErrApproval, "approval", "Fresh exact preview confirmation, acknowledgment and quiescence are required."},
		{collect.ErrStale, "stale", "Collect inputs or identity changed; request a new preview without replay."},
		{collect.ErrUnsupported, "unsupported", "Local recovery requires native Mac arm64; no platform override is available."},
		{collect.ErrBounds, "bounds", "Collect input or report exceeds bounds."},
		{collect.ErrPolicy, "policy", "Current local ingress policy must explicitly cover all baseline and returned paths."},
		{collect.ErrStorage, "storage", "Pre-existing private physical recovery storage and sufficient headroom are required."},
		{collect.ErrLocalReady, "local_ready", "Acknowledged historical local-ready evidence could not be validated."},
		{collect.ErrFile, "input_file", "An explicit Collect input is unsafe, unavailable or in protected storage."},
		{context.Canceled, "canceled", "Collect canceled; preserve any recovery evidence without replay."},
		{context.DeadlineExceeded, "timeout", "Collect timed out; preserve any recovery evidence without replay."},
		{collect.ErrUnknown, "local_unknown", "Local state is unknown; any verified recovery is retained and no source was applied."},
		{collect.ErrConflict, "conflict", "Local affected paths diverged from baseline; verified recovery is retained and no source was applied."},
		{collect.ErrLocalReview, "local_unknown", "Matching checkout review is unavailable; preserve verified recovery without applying source."},
		{collect.ErrRecovery, "recovery", "Returned recovery is incomplete or unsafe; inspect any retained evidence without replay."},
		{handoff.ErrInvalidManifest, "collection", "The returned Collection manifest or declared changes are invalid."},
		{start.ErrMachine, "machine", "Select an exact machine alias declared in the historical profile."},
	} {
		if errors.Is(err, kind.err) {
			return handoffError{Code: kind.code, Message: kind.message}
		}
	}
	return handoffError{Code: "collect", Message: "Collect refused or remains unconfirmed; inspect any retained recovery without replay."}
}
