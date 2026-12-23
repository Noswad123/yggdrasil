package send

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

// Per-call private dependencies permit owned-fixture tests, never runtime backend
// selection. In particular Execute and its qualification policy are not injected.
type dependencies struct {
	openReady func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error)
	newPeer   func(context.Context, start.Profile, sshpeer.Config) (peer.Transport, error)
}

func productionDeps() dependencies {
	return dependencies{openReady: start.OpenLocalReady, newPeer: func(ctx context.Context, p start.Profile, c sshpeer.Config) (peer.Transport, error) {
		return sshpeer.New(ctx, p, c)
	}}
}

// Probe requires fresh exact offline-intent confirmation and explicit local-ready
// acknowledgment BEFORE inspecting retained metadata or constructing a peer. Real
// controls invoke SSH and may run trusted SSH configuration hooks. No payload
// bytes are read, export approved, journal created, or receiver started.
func Probe(ctx context.Context, in Inputs, confirmPreview string, acknowledge bool) (Review, error) {
	return probe(ctx, in, confirmPreview, acknowledge, productionDeps())
}

func probe(ctx context.Context, in Inputs, confirmPreview string, acknowledge bool, deps dependencies) (review Review, err error) {
	v, err := Preview(in)
	if err != nil {
		return Review{}, err
	}
	if !acknowledge || confirmPreview != v.Digest {
		return Review{}, ErrApproval
	}
	if ctx == nil || deps.openReady == nil || deps.newPeer == nil {
		return Review{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return Review{}, err
	}
	in = SnapshotInputs(in)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ready, openErr := deps.openReady(ctx, in.Profile, in.OperationID, in.LocalReady, true)
	if ready != nil && ready.Retained != nil {
		defer func() {
			if e := ready.Retained.Close(); e != nil {
				review = Review{}
				err = errors.Join(err, classified(ErrLocalReady, e))
			}
		}()
	}
	if openErr != nil {
		return Review{}, classified(ErrLocalReady, openErr)
	}
	if err := checkReady(in, ready); err != nil {
		return Review{}, err
	}
	transport, e := deps.newPeer(ctx, in.Profile, in.Transport.SSHConfig())
	if e != nil {
		return Review{}, classified(ErrPeer, e)
	}
	if transport == nil {
		return Review{}, ErrPeer
	}
	identity, e := transport.Identity(ctx)
	if e != nil {
		return Review{}, classified(ErrPeer, e)
	}
	if identity.HelperDigest != in.Transport.RemoteHelperDigest {
		return Review{}, ErrStale
	}
	child, stop := context.WithTimeout(ctx, coordinator.ControlTimeout)
	observed, e := transport.Control(child, peer.ControlRequest{Kind: "inspect-root", Root: in.Profile.Remote.Root})
	childErr := child.Err()
	stop()
	if childErr != nil {
		return Review{}, childErr
	}
	if e != nil {
		return Review{}, classified(ErrPeer, e)
	}
	if len(observed.Output) > helper.MaxResponseBytes || !observed.EOF || !observed.Exit.Known || observed.Exit.Code != 0 {
		return Review{}, ErrPeer
	}
	response, e := helper.DecodeReceiveResponse(bytes.NewReader(observed.Output))
	if e != nil || response.Disposition != "root_inspected" || response.Inspection == nil {
		return Review{}, ErrPeer
	}
	i := response.Inspection
	root := destination.RootRef{Path: in.Profile.Remote.Root, Identity: i.Identity}
	if !destination.ValidRootRef(root) || i.BackingQualified || i.DestinationPolicyDigest != destination.PolicyDigest() || i.StagingPolicyDigest != destination.StagingPolicyDigest() {
		return Review{}, ErrPeer
	}
	plan, e := coordinator.Preview(ctx, coordinator.Request{AttemptID: in.AttemptID, ProfileDigest: v.ProfileDigest, Peer: identity, Root: root,
		JournalRoot: in.Transport.JournalRoot, LocalRoots: localRoots(in)}, ready.Retained, transport)
	if e != nil {
		return Review{}, classified(ErrPeer, e)
	}
	review = Review{Contract: ReviewContract, Version: Version, Disposition: "review_only", Preview: v, Plan: plan}
	review.Digest, e = hashValue(review, MaxReviewBytes, true)
	if e != nil {
		return Review{}, e
	}
	if e := ValidateReview(review); e != nil {
		return Review{}, e
	}
	if e := ctx.Err(); e != nil {
		return Review{}, e
	}
	return review, nil
}

// checkReady binds metadata inspection to current local selections. The explicit
// acknowledgment was checked by the caller, never inferred from these records.
func checkReady(in Inputs, r *start.ReadyInspection) error {
	if r == nil || r.Retained == nil {
		return ErrLocalReady
	}
	e := r.Expected
	policy, _ := in.Profile.PolicyDigest()
	if e.Validate() != nil || e.OperationID != in.OperationID || e.PolicyDigest != policy || e.ManifestDigest != in.LocalReady.PayloadReceipt.ManifestDigest ||
		in.AttemptID == e.WorkspaceID || in.AttemptID == e.Incarnation || r.Retained.Ref().Path != in.Profile.OperationRoot {
		return ErrStale
	}
	m := r.Retained.Manifest()
	digest, err := m.Digest()
	if err != nil || digest != e.ManifestDigest || m.OperationID != e.OperationID || m.WorkspaceID != e.WorkspaceID || m.Incarnation != e.Incarnation || m.PolicyDigest != policy || len(m.Files) != len(in.Profile.Policy.Paths) {
		return ErrStale
	}
	var total int64
	for i, file := range m.Files {
		if file.Path != in.Profile.Policy.Paths[i] {
			return ErrStale
		}
		total += file.Size
	}
	if total != in.LocalReady.PayloadReceipt.Bytes {
		return ErrStale
	}
	return nil
}

// Execute validates current values and exact review confirmation before any I/O.
// It reopens metadata and verifies the pinned peer identity without controls, then
// calls only the public coordinator.Execute. Its fixed qualification gate remains
// closed before controls, journal creation, receive, and retained blob reads.
func Execute(ctx context.Context, in Inputs, review Review, confirmReview string, acknowledge, quiescent bool) (coordinator.Result, error) {
	return execute(ctx, in, review, confirmReview, acknowledge, quiescent, productionDeps())
}

func execute(ctx context.Context, in Inputs, review Review, confirmReview string, acknowledge, quiescent bool, deps dependencies) (result coordinator.Result, err error) {
	v, err := Preview(in)
	if err != nil {
		return result, err
	}
	review, err = snapshotReview(review)
	if err != nil {
		return result, err
	}
	if !acknowledge || !quiescent || confirmReview != review.Digest {
		return result, ErrApproval
	}
	if !reflect.DeepEqual(v, review.Preview) {
		return result, ErrStale
	}
	if ctx == nil || deps.openReady == nil || deps.newPeer == nil {
		return result, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	in = SnapshotInputs(in)
	ready, openErr := deps.openReady(ctx, in.Profile, in.OperationID, in.LocalReady, true)
	if ready != nil && ready.Retained != nil {
		defer func() {
			if e := ready.Retained.Close(); e != nil {
				err = errors.Join(err, classified(ErrLocalReady, e))
				result.Receipt = nil
				if result.Disposition == "acknowledged" {
					result.Disposition = "unknown"
				}
			}
		}()
	}
	if openErr != nil {
		return result, classified(ErrLocalReady, openErr)
	}
	if e := checkReady(in, ready); e != nil {
		return result, e
	}
	if ready.Retained.Ref() != review.Plan.Source {
		return result, ErrStale
	}
	// Bind all newly observed manifest metadata before even local peer creation.
	m := ready.Retained.Manifest()
	md, e := m.Digest()
	if e != nil || md != review.Plan.ManifestDigest || m.WorkspaceID != review.Plan.WorkspaceID || m.Incarnation != review.Plan.Incarnation {
		return result, ErrStale
	}
	transport, e := deps.newPeer(ctx, in.Profile, in.Transport.SSHConfig())
	if e != nil {
		return result, classified(ErrPeer, e)
	}
	if transport == nil {
		return result, ErrPeer
	}
	identity, e := transport.Identity(ctx)
	if e != nil {
		return result, classified(ErrPeer, e)
	}
	if identity != review.Plan.Peer {
		return result, ErrStale
	}
	policy, _ := in.Profile.PolicyDigest()
	approval, e := coordinator.NewFreshExecuteApproval(review.Plan, ready.Retained, coordinator.ExecuteApproval{
		Confirmed: true, Quiescent: quiescent, PlanDigest: review.Plan.Digest, ProfileDigest: v.ProfileDigest,
		Source: payload.ExportApproval{Confirmed: true, Quiescent: quiescent, AcknowledgedLocalStart: acknowledge,
			RootRef: ready.Retained.Ref(), Expected: ready.Expected, Source: handoff.Approval{Approved: true, Digest: policy, Paths: append([]string{}, in.Profile.Policy.Paths...)}}})
	if e != nil {
		return result, classified(ErrApproval, e)
	}
	result, e = coordinator.Execute(ctx, review.Plan, approval, ready.Retained, transport)
	if e != nil {
		return result, classified(nil, e)
	}
	return result, nil
}

// Strip OS errors/diagnostics while retaining public errors.Is classifications.
func classified(category, err error) error {
	known := []error{context.Canceled, context.DeadlineExceeded,
		start.ErrProfile, start.ErrBounds, start.ErrUnsupported, start.ErrRequest, start.ErrSource, start.ErrDirty, start.ErrIndex, start.ErrFilters, start.ErrStale, start.ErrLifecycle, start.ErrPolicy,
		start.ErrMachine, start.ErrApproval, start.ErrHelpers, start.ErrOperation, start.ErrStorage, start.ErrLocalUnknown,
		coordinator.ErrRequest, coordinator.ErrApproval, coordinator.ErrNegotiation, coordinator.ErrQualification, coordinator.ErrStale, coordinator.ErrExisting, coordinator.ErrJournal, coordinator.ErrUnknown,
		sshpeer.ErrRequest, sshpeer.ErrArtifact, sshpeer.ErrBusy, sshpeer.ErrUnsupported, sshpeer.ErrProcess, sshpeer.ErrDiagnostics,
		payload.ErrExport, payload.ErrExportApproval, payload.ErrExportState, payload.ErrExportUnsupported}
	var out []error
	if category != nil {
		out = append(out, category)
	}
	for _, candidate := range known {
		if errors.Is(err, candidate) {
			out = append(out, candidate)
		}
	}
	if len(out) == 0 {
		return ErrRequest
	}
	return errors.Join(out...)
}
