package collect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	rc "yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/storageproof"
)

func refusedRemote(in RemoteInputs) Result {
	return refusedCollect(Inputs{OperationID: in.OperationID, Collection: handoff.Collection{CaptureID: in.CaptureID}})
}

func remoteRecoveryConsent(ctx context.Context, in RemoteInputs, r RemoteReview, confirm string, ackLocal, ackWorkspace, quiescent bool) error {
	if ctx == nil {
		return ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateRemoteReview(r); err != nil {
		return err
	}
	p, err := PreviewRemote(in)
	if err != nil {
		return err
	}
	if !ackLocal || !ackWorkspace || !quiescent || confirm == "" {
		return ErrApproval
	}
	if confirm != r.Digest || !reflect.DeepEqual(p, r.Preview) {
		return ErrStale
	}
	return nil
}

// RecoverRemote never opens the public native gate on Linux or Intel Darwin.
func RecoverRemote(ctx context.Context, in RemoteInputs, review RemoteReview, confirmReview string, ackLocal, ackWorkspace, quiescent bool) (Result, error) {
	if err := remoteRecoveryConsent(ctx, in, review, confirmReview, ackLocal, ackWorkspace, quiescent); err != nil {
		return refusedRemote(in), err
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return refusedRemote(in), ErrUnsupported
	}
	return recoverRemote(ctx, in, review, confirmReview, ackLocal, ackWorkspace, quiescent, defaultRemoteDeps())
}

func remoteStorage(ctx context.Context, in RemoteInputs, d remoteDeps) (os.FileInfo, error) {
	if d.local.checkStorage == nil || d.local.free == nil || d.preflight == nil {
		return nil, ErrRequest
	}
	if err := collectPhysicalRoots(remoteRoots(in)); err != nil {
		return nil, err
	}
	if err := privateCollectRoot(in.RecoveryRoot); err != nil {
		return nil, err
	}
	before, err := os.Lstat(in.RecoveryRoot)
	if err != nil {
		return nil, ErrStorage
	}
	info, err := d.local.checkStorage(ctx, in.RecoveryRoot)
	if err != nil || (info.Filesystem != "apfs" && info.Filesystem != "hfs") || !filepath.IsAbs(info.Mount) || len(info.PhysicalDisks) == 0 || len(info.PhysicalDisks) > storageproof.MaxStores {
		return nil, ErrStorage
	}
	free, err := d.local.free(in.RecoveryRoot)
	if err != nil || free < 2<<30 {
		return nil, ErrStorage
	}
	if err = d.preflight(ctx, in.RecoveryRoot, in.CaptureID); err != nil {
		return nil, err
	}
	if !sameCollectRoot(in.RecoveryRoot, before) {
		return nil, ErrStorage
	}
	return before, nil
}

func remoteRootStill(ctx context.Context, in RemoteInputs, before os.FileInfo, d remoteDeps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := collectPhysicalRoots(remoteRoots(in)); err != nil {
		return err
	}
	if !sameCollectRoot(in.RecoveryRoot, before) {
		return ErrStorage
	}
	return d.preflight(ctx, in.RecoveryRoot, in.CaptureID)
}

func recoverRemote(ctx context.Context, in RemoteInputs, review RemoteReview, confirm string, ackLocal, ackWorkspace, quiescent bool, d remoteDeps) (Result, error) {
	r := refusedRemote(in)
	if err := remoteRecoveryConsent(ctx, in, review, confirm, ackLocal, ackWorkspace, quiescent); err != nil {
		return r, err
	}
	// The disclosed attempt budget includes local preflight and fresh metadata
	// negotiation, not a new fifteen minutes starting only at payload capture.
	ctx, stopAttempt := context.WithTimeout(ctx, rc.MaxDuration)
	defer stopAttempt()
	var err error
	in, err = currentRemoteInputsSnapshot(in)
	if err != nil {
		return r, err
	}
	// Own the reviewed metadata before invoking dependencies.
	encoded, err := remoteReviewSnapshot(review)
	if err != nil {
		return r, err
	}
	review = encoded
	if d.newPeer == nil || d.local.retain == nil || d.preflight == nil {
		return r, ErrRequest
	}
	if err = collectPhysicalRoots(remoteRoots(in)); err != nil {
		return r, err
	}
	i, proof, err := remoteBaseline(ctx, in, review.Preview, d.local)
	if err != nil {
		return r, err
	}
	if !reflect.DeepEqual(i, review.Intent) {
		return r, ErrStale
	}
	before, err := remoteStorage(ctx, in, d)
	if err != nil {
		return r, err
	}
	p, err := d.newPeer(ctx, in.Profile, in.Transport.SSHConfig())
	if err != nil {
		return r, ErrRecovery
	}
	if p == nil {
		return r, ErrRequest
	}
	// Compare identity BEFORE controls; a changed pin must not contact a peer.
	id, err := p.Identity(ctx)
	if err != nil || id != review.Peer {
		return r, ErrStale
	}
	id, c, h, err := negotiateRemote(ctx, p, i, in.Transport.RemoteCollectHelperDigest)
	if err != nil {
		return r, err
	}
	if id != review.Peer || !reflect.DeepEqual(c, review.Capabilities) || !reflect.DeepEqual(h, review.HelperReview) {
		return r, ErrStale
	}
	if err = remoteRootStill(ctx, in, before, d); err != nil {
		return r, err
	}
	ctx, cancel := context.WithTimeout(ctx, rc.MaxDuration)
	defer cancel()
	digest, _ := i.Digest()
	raw, err := p.StartCapture(ctx, i, digest, ackWorkspace, quiescent)
	if err != nil {
		return r, errors.Join(ErrRecovery, abortRemoteSession(ctx, raw))
	}
	base := i.Baseline
	a := handoff.Approval{Approved: true, Digest: i.PolicyDigest, Paths: i.Paths}
	bd, _ := base.Digest()
	rd, err := destination.WorkspaceReceiptDigest(base, i.Receipt)
	if err != nil {
		return r, errors.Join(ErrStale, abortRemoteSession(ctx, raw))
	}
	expected := rc.Expected{OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: i.CaptureID, BaselineDigest: bd, WorkspaceReceiptDigest: rd, CurrentPolicyDigest: i.PolicyDigest}
	header, stream, err := openRemoteCapture(ctx, raw, i, expected, base, a)
	if err != nil {
		return r, err
	}
	if header.Collection.ValidateAgainst(base, a) != nil {
		cancel()
		return r, errors.Join(ErrPolicy, stream.Close())
	}
	if err = remoteRootStill(ctx, in, before, d); err != nil {
		cancel()
		return r, errors.Join(err, stream.Close())
	}
	// Retain owns Close, including failures. Its close barrier precedes readiness.
	rr, err := d.local.retain(ctx, in.RecoveryRoot, RecoverySpec{Baseline: base, Collection: header.Collection, Approval: a}, stream)
	if rr.Contract != "" {
		r.Recovery = &rr
	}
	if err != nil {
		if rr.Disposition == "partial" || rr.Disposition == "publication_unknown" {
			r.Disposition = rr.Disposition
		}
		return r, errors.Join(ErrRecovery, safeError(err))
	}
	local := Inputs{Profile: in.Profile, OperationID: in.OperationID, LocalReady: in.LocalReady, Policy: in.Policy, Collection: header.Collection, RecoveryRoot: in.RecoveryRoot}
	// Only now are returned inventory size and digest known, from validated bytes.
	preview := IntentPreview{RecoveryDirectory: review.Preview.RecoveryDirectory, CollectionDigest: header.CollectionDigest, PolicyDigest: i.PolicyDigest, Files: len(header.Collection.Files)}
	for _, f := range header.Collection.Files {
		preview.Bytes += f.Size
	}
	if !matchingRecovery(rr, preview, local, base) || rr.ManifestDigest != header.ReturnManifestDigest {
		r.Disposition = "publication_unknown"
		return r, ErrRecoveryPublication
	}
	return finishCollect(ctx, r, local, base, proof, i.PolicyDigest, d.local)
}
