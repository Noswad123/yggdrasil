package helper

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strings"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

type receiveBackend struct {
	inspect func(context.Context, string) (RootInspection, error)
	receive func(context.Context, destination.ReceiveApproval, io.Reader) (destination.StageResult, error)
}

func nativeInspectRoot(ctx context.Context, path string) (result RootInspection, err error) {
	i, err := destination.InspectRoot(ctx, path)
	if err != nil {
		return RootInspection{}, err
	}
	defer func() {
		if closeErr := i.Close(); closeErr != nil && err == nil {
			result = RootInspection{}
			err = closeErr
		}
		if err == nil {
			err = ctx.Err()
			if err != nil {
				result = RootInspection{}
			}
		}
	}()
	return RootInspection{Identity: i.Ref().Identity, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), BackingQualified: false}, nil
}

func uniqueReceiveFlags(args []string) bool {
	seen := map[string]bool{}
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		name, _, _ = strings.Cut(name, "=")
		if name == "" || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func runReceive(ctx context.Context, args []string, in io.Reader, out io.Writer, backend receiveBackend) int {
	if out == nil {
		return 1
	}
	response := ReceiveResponse{Contract: ReceiveContract, Version: 1, Disposition: "refused"}
	emit := func(code int) int {
		if code == 0 && ctx != nil && ctx.Err() != nil {
			problem := receiveProblem(ctx.Err())
			response.Error = &problem
			response.Inspection = nil
			code = 1
			if response.Staging != nil {
				response.Staging.Receipt = nil
				response.Staging.Disposition = "publication_unknown"
				response.Staging.Publication = "visible_unconfirmed"
				response.Disposition = "publication_unknown"
			} else {
				response.Disposition = "refused"
			}
		}
		data, err := json.Marshal(response)
		if err != nil || len(data)+1 > MaxResponseBytes {
			return 1
		}
		data = append(data, '\n')
		if n, err := out.Write(data); err != nil || n != len(data) {
			return 1
		}
		// A complete-looking receipt is insufficient if cancellation occurs while
		// writing it. Return failure once; never attempt replacement JSON.
		if ctx != nil && ctx.Err() != nil {
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		problem := receiveProblem(err)
		response.Error = &problem
		return emit(code)
	}
	if ctx == nil {
		return fail(destination.ErrApproval, 2)
	}
	ctx, cancel := context.WithTimeout(ctx, AttemptTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return fail(err, 1)
	}
	if len(args) == 0 || !uniqueReceiveFlags(args[1:]) {
		return fail(transfer.ErrProtocol, 2)
	}
	f := flag.NewFlagSet("ygg-handoff-helper "+args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "", "explicit absolute physical destination root")
	if args[0] == "inspect-root" {
		if f.Parse(args[1:]) != nil || f.NArg() != 0 || !destination.ValidRootRef(destination.RootRef{Path: *root, Identity: "0:1:1"}) {
			return fail(destination.ErrApproval, 2)
		}
		if !destination.SupportedPlatform() {
			return fail(destination.ErrUnsupported, 1)
		}
		inspection, err := backend.inspect(ctx, *root)
		if err != nil {
			return fail(err, 1)
		}
		if err := ctx.Err(); err != nil {
			return fail(err, 1)
		}
		if !receiveRootIdentity(inspection.Identity) || inspection.DestinationPolicyDigest != destination.PolicyDigest() || inspection.StagingPolicyDigest != destination.StagingPolicyDigest() || inspection.BackingQualified {
			return fail(destination.ErrChanged, 1)
		}
		response.Disposition = "root_inspected"
		response.Inspection = &inspection
		return emit(0)
	}
	if args[0] != "receive" {
		return fail(transfer.ErrProtocol, 2)
	}
	a := destination.ReceiveApproval{}
	f.StringVar(&a.Root.Identity, "confirm-root", "", "exact reviewed root identity")
	f.StringVar(&a.Expected.OperationID, "expect-operation", "", "exact operation UUID")
	f.StringVar(&a.Expected.WorkspaceID, "expect-workspace", "", "exact workspace UUID")
	f.StringVar(&a.Expected.Incarnation, "expect-incarnation", "", "exact incarnation UUID")
	f.StringVar(&a.Expected.PolicyDigest, "expect-policy", "", "exact source policy digest")
	f.StringVar(&a.Expected.ManifestDigest, "expect-manifest", "", "exact canonical export digest")
	f.StringVar(&a.DestinationPolicyDigest, "confirm-destination-policy", "", "exact reviewed destination policy")
	f.StringVar(&a.StagingPolicyDigest, "confirm-staging-policy", "", "exact reviewed staging policy")
	f.BoolVar(&a.Confirmed, "confirm-create", false, "explicit create-only write grant")
	f.BoolVar(&a.Quiescent, "quiescent", false, "stable source, root, configuration and administrative writers")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return fail(transfer.ErrProtocol, 2)
	}
	a.Root.Path = *root
	if err := a.Validate(); err != nil {
		return fail(err, 2)
	}
	if !destination.SupportedPlatform() {
		return fail(destination.ErrUnsupported, 1)
	}
	result, err := backend.receive(ctx, a, in)
	if result.Contract != "" {
		if canceled := ctx.Err(); canceled != nil && err == nil {
			err = canceled
		}
		if err != nil && result.Receipt != nil {
			result.Receipt = nil
			result.Disposition = "publication_unknown"
			result.Publication = "visible_unconfirmed"
			err = errors.Join(destination.ErrPublication, err)
		}
		response.Staging = &StageWire{Contract: result.Contract, Disposition: result.Disposition, Namespace: result.Namespace, Creation: result.Creation, Transfer: result.Transfer, Publication: result.Publication, Receipt: result.Receipt}
		response.Disposition = result.Disposition
	}
	if err != nil {
		return fail(err, 1)
	}
	if response.Staging == nil || result.Disposition != "receiver_ready" || result.Receipt == nil {
		return fail(destination.ErrPublication, 1)
	}
	return emit(0)
}

func receiveProblem(err error) Problem {
	for _, entry := range []struct {
		err           error
		code, message string
	}{
		{destination.ErrPublication, "publication_unknown", "Publication may exist; acknowledgement unconfirmed. Inspect without replay."},
		{destination.ErrApproval, "approval", "Exact current root, source, destination and staging confirmation plus quiescence required."},
		{destination.ErrUnsupported, "unsupported", "Receive requires the supported Linux candidate and filesystem profile; native qualification remains outstanding."},
		{destination.ErrNamespace, "existing_workspace", "Workspace exists; inspect without adoption or replay."},
		{destination.ErrChanged, "changed", "Destination identities or metadata changed."},
		{destination.ErrBacking, "backing", "Required kernel-local backing evidence unavailable."},
		{destination.ErrResources, "resources", "Destination resource envelope refused."},
		{destination.ErrLimit, "bounds", "Destination limits exceeded."},
		{destination.ErrManifest, "manifest", "Destination manifest invalid."},
		{destination.ErrUnsafe, "root", "Destination root unavailable or unsafe."},
		{destination.ErrIO, "io", "Destination I/O or acknowledgement unconfirmed."},
	} {
		if errors.Is(err, entry.err) {
			return Problem{entry.code, entry.message}
		}
	}
	p := classify(err)
	if p.Code == "verification" {
		return Problem{"receive", "Receive unavailable; inspect any retained evidence without replay."}
	}
	return p
}
