package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"time"
	"unicode/utf8"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/peer"
	rc "yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/strictjson"
)

type RemoteReview struct {
	Contract     string                     `json:"contract"`
	Version      int                        `json:"version"`
	Disposition  string                     `json:"disposition"`
	Preview      RemotePreview              `json:"preview"`
	Intent       rc.Intent                  `json:"intent"`
	Peer         peer.Identity              `json:"peer"`
	Capabilities collecthelper.Capabilities `json:"capabilities"`
	HelperReview collecthelper.Review       `json:"helper_review"`
	Digest       string                     `json:"digest"`
}

type remotePeer interface {
	Identity(context.Context) (peer.Identity, error)
	Capabilities(context.Context) (peer.ControlResult, error)
	Review(context.Context, rc.Intent) (peer.ControlResult, error)
	StartCapture(context.Context, rc.Intent, string, bool, bool) (peer.Session, error)
}

type remoteDeps struct {
	local     collectDeps
	newPeer   func(context.Context, start.Profile, sshpeer.CollectConfig) (remotePeer, error)
	preflight func(context.Context, string, string) error
}

func defaultRemoteDeps() remoteDeps {
	return remoteDeps{local: defaultCollectDeps(), newPeer: func(ctx context.Context, p start.Profile, c sshpeer.CollectConfig) (remotePeer, error) {
		return sshpeer.NewCollect(ctx, p, c)
	}, preflight: preflightRemoteRecovery}
}

func remoteConsent(ctx context.Context, in RemoteInputs, confirm string, ackLocal, ackWorkspace bool) (RemotePreview, error) {
	if ctx == nil {
		return RemotePreview{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return RemotePreview{}, err
	}
	p, err := PreviewRemote(in)
	if err != nil {
		return RemotePreview{}, err
	}
	if !ackLocal || !ackWorkspace || confirm == "" {
		return RemotePreview{}, ErrApproval
	}
	if confirm != p.Digest {
		return RemotePreview{}, ErrStale
	}
	return p, nil
}

// Open metadata only and consume the retained handle before peer construction.
func remoteBaseline(ctx context.Context, in RemoteInputs, p RemotePreview, d collectDeps) (rc.Intent, start.CheckoutProof, error) {
	if d.openReady == nil {
		return rc.Intent{}, start.CheckoutProof{}, ErrRequest
	}
	ready, err := d.openReady(ctx, in.Profile, in.OperationID, in.LocalReady, true)
	if err != nil || ready == nil || ready.Retained == nil {
		var ce error
		if ready != nil && ready.Retained != nil {
			ce = ready.Retained.Close()
		}
		return rc.Intent{}, start.CheckoutProof{}, errors.Join(ErrLocalReady, safeError(err), safeError(ce))
	}
	base := ready.Retained.Manifest()
	ref := ready.Retained.Ref()
	proof := ready.Checkout
	bd, be := base.Digest()
	expected := transfer.Expected{OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: base.PolicyDigest, ManifestDigest: bd}
	i := rc.Intent{Contract: rc.IntentContract, Version: 1, RootPath: in.SendReview.Plan.Root.Path, RootIdentity: in.SendReview.Plan.Root.Identity, Receipt: in.WorkspaceReceipt, Baseline: base, CaptureID: in.CaptureID, PolicyDigest: p.PolicyDigest, Paths: in.Policy.Paths, Excluded: in.Policy.Excluded}
	_, ie := i.Digest()
	oldPolicy, _ := in.Profile.PolicyDigest()
	valid := be == nil && ie == nil && bd == p.BaselineDigest && ready.Expected == expected && base.OperationID == in.OperationID && base.WorkspaceID == in.SendReview.Plan.WorkspaceID && base.Incarnation == in.SendReview.Plan.Incarnation && base.PolicyDigest == oldPolicy && ref == in.SendReview.Plan.Source && proof.Path == in.LocalReady.WorktreePath && destination.ValidateWorkspaceReceipt(base, in.WorkspaceReceipt) == nil
	ce := ready.Retained.Close()
	if !valid {
		return rc.Intent{}, start.CheckoutProof{}, ErrStale
	}
	if ce != nil {
		return rc.Intent{}, start.CheckoutProof{}, ErrLocalReady
	}
	if err = ctx.Err(); err != nil {
		return rc.Intent{}, start.CheckoutProof{}, err
	}
	return i, proof, nil
}

func expectedRemoteCapabilities(arch string) collecthelper.Capabilities {
	return collecthelper.Capabilities{Commands: []string{"capabilities", "review", "capture"}, OS: "linux", Arch: arch, CaptureSupported: true, CaptureQualification: "candidate_native_pending", SourceReadOnly: true, TransferVersion: transfer.Version, CollectStreamContract: rc.Contract, IntentContract: rc.IntentContract, MaxIntentBytes: rc.MaxIntentBytes, MaxHeaderBytes: rc.MaxHeaderBytes, MaxFileBytes: handoff.MaxFileBytes, MaxFiles: handoff.MaxFiles, MaxTotalBytes: handoff.MaxTotalBytes, MaxResponseBytes: collecthelper.MaxResponseBytes, MaxDurationSeconds: 900, ActualEOFRequired: true, PublishedWorkspaceRequired: true, ZeroExitRequired: true}
}

func validateRemoteNegotiation(i rc.Intent, id peer.Identity, c collecthelper.Capabilities, h collecthelper.Review, helperDigest string) error {
	d, err := i.Digest()
	if err != nil || !collectHash.MatchString(id.ID) || id.HelperDigest != helperDigest {
		return ErrStale
	}
	if c.Arch != "amd64" && c.Arch != "arm64" {
		return ErrUnsupported
	}
	if !reflect.DeepEqual(c, expectedRemoteCapabilities(c.Arch)) {
		return ErrStale
	}
	bd, _ := i.Baseline.Digest()
	rd, err := destination.WorkspaceReceiptDigest(i.Baseline, i.Receipt)
	if err != nil {
		return ErrStale
	}
	var total int64
	for _, f := range i.Baseline.Files {
		total += f.Size
	}
	want := collecthelper.Review{IntentDigest: d, RootPath: i.RootPath, RootIdentity: i.RootIdentity, OperationID: i.Baseline.OperationID, WorkspaceID: i.Baseline.WorkspaceID, Incarnation: i.Baseline.Incarnation, CaptureID: i.CaptureID, BaselineDigest: bd, ReceiptDigest: rd, CurrentPolicyDigest: i.PolicyDigest, ApprovedPaths: i.Paths, Excluded: i.Excluded, BaselineFiles: len(i.Baseline.Files), BaselineBytes: total, ScopeWarnings: h.ScopeWarnings}
	if !reflect.DeepEqual(h, want) || len(h.ScopeWarnings) == 0 || len(h.ScopeWarnings) > 32 {
		return ErrStale
	}
	for _, s := range h.ScopeWarnings {
		if s == "" || len(s) > 4096 {
			return ErrBounds
		}
	}
	for _, v := range []any{c, h} {
		b, err := json.Marshal(v)
		if err != nil || len(b) > collecthelper.MaxResponseBytes {
			return ErrBounds
		}
	}
	return nil
}

func remoteControl(result peer.ControlResult, kind string) (collecthelper.Response, error) {
	if !result.EOF || !result.Exit.Known || result.Exit.Code != 0 || len(result.Output) > collecthelper.MaxResponseBytes {
		return collecthelper.Response{}, ErrRecovery
	}
	var r collecthelper.Response
	if strictjson.Decode(result.Output, &r) != nil || !completeEncoding(result.Output, r) || r.Contract != collecthelper.Contract || r.Version != 1 || r.Disposition != kind || r.Usage != nil || r.Boundaries != nil {
		return collecthelper.Response{}, ErrRequest
	}
	if kind == "capabilities" {
		if r.Capabilities == nil || r.Review != nil {
			return collecthelper.Response{}, ErrRequest
		}
	} else if kind != "review" || r.Review == nil || r.Capabilities != nil {
		return collecthelper.Response{}, ErrRequest
	}
	return r, nil
}

func negotiateRemote(ctx context.Context, p remotePeer, i rc.Intent, helperDigest string) (peer.Identity, collecthelper.Capabilities, collecthelper.Review, error) {
	var id peer.Identity
	var c collecthelper.Capabilities
	var h collecthelper.Review
	if p == nil {
		return id, c, h, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	id, err := p.Identity(ctx)
	if err != nil {
		return id, c, h, ErrStale
	}
	if !collectHash.MatchString(id.ID) || id.HelperDigest != helperDigest {
		return id, c, h, ErrStale
	}
	control, stop := context.WithTimeout(ctx, 30*time.Second)
	cr, err := p.Capabilities(control)
	ce := control.Err()
	stop()
	if err != nil || ce != nil {
		return id, c, h, errors.Join(ErrRecovery, ce)
	}
	resp, err := remoteControl(cr, "capabilities")
	if err != nil {
		return id, c, h, err
	}
	c = *resp.Capabilities
	if (c.Arch != "amd64" && c.Arch != "arm64") || !reflect.DeepEqual(c, expectedRemoteCapabilities(c.Arch)) {
		return id, c, h, ErrStale
	}
	control, stop = context.WithTimeout(ctx, 30*time.Second)
	cr, err = p.Review(control, i)
	ce = control.Err()
	stop()
	if err != nil || ce != nil {
		return id, c, h, errors.Join(ErrRecovery, ce)
	}
	resp, err = remoteControl(cr, "review")
	if err != nil {
		return id, c, h, err
	}
	h = *resp.Review
	after, err := p.Identity(ctx)
	if err != nil || after != id {
		return id, c, h, ErrStale
	}
	if ctx.Err() != nil {
		return id, c, h, ctx.Err()
	}
	return id, c, h, validateRemoteNegotiation(i, id, c, h, helperDigest)
}

func ReviewRemote(ctx context.Context, in RemoteInputs, confirmPreview string, ackLocal, ackWorkspace bool) (RemoteReview, error) {
	return reviewRemote(ctx, in, confirmPreview, ackLocal, ackWorkspace, defaultRemoteDeps())
}

func reviewRemote(ctx context.Context, in RemoteInputs, confirm string, ackLocal, ackWorkspace bool, d remoteDeps) (RemoteReview, error) {
	p, err := remoteConsent(ctx, in, confirm, ackLocal, ackWorkspace)
	if err != nil {
		return RemoteReview{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	in, err = currentRemoteInputsSnapshot(in)
	if err != nil {
		return RemoteReview{}, err
	}
	if err = collectPhysicalRoots(remoteRoots(in)); err != nil {
		return RemoteReview{}, err
	}
	i, _, err := remoteBaseline(ctx, in, p, d.local)
	if err != nil {
		return RemoteReview{}, err
	}
	if d.newPeer == nil {
		return RemoteReview{}, ErrRequest
	}
	peer, err := d.newPeer(ctx, in.Profile, in.Transport.SSHConfig())
	if err != nil {
		return RemoteReview{}, ErrRecovery
	}
	id, c, h, err := negotiateRemote(ctx, peer, i, in.Transport.RemoteCollectHelperDigest)
	if err != nil {
		return RemoteReview{}, err
	}
	r := RemoteReview{Contract: "ygg.handoff.collect-remote-review.v1", Version: 1, Disposition: "review_only", Preview: p, Intent: i, Peer: id, Capabilities: c, HelperReview: h}
	r.Digest = collectDigest(r)
	if err = ValidateRemoteReview(r); err != nil {
		return RemoteReview{}, err
	}
	return r, nil
}

// ValidateRemoteReview proves correlation only, never workspace existence or ACK.
func ValidateRemoteReview(r RemoteReview) error {
	if r.Contract != "ygg.handoff.collect-remote-review.v1" || r.Version != 1 || r.Disposition != "review_only" {
		return ErrRequest
	}
	if err := validateRemotePreview(r.Preview); err != nil {
		return err
	}
	p, i := r.Preview, r.Intent
	if _, err := i.Digest(); err != nil {
		return ErrRequest
	}
	bd, _ := i.Baseline.Digest()
	var total int64
	for _, f := range i.Baseline.Files {
		total += f.Size
	}
	oldPolicy, _ := p.Profile.PolicyDigest()
	if i.RootPath != p.Root.Path || i.RootIdentity != p.Root.Identity || i.Baseline.OperationID != p.OperationID || bd != p.BaselineDigest || i.Baseline.PolicyDigest != oldPolicy || len(i.Baseline.Files) != p.BaselineFiles || total != p.BaselineBytes || i.CaptureID != p.CaptureID || i.PolicyDigest != p.PolicyDigest || i.Receipt != p.WorkspaceReceipt || !reflect.DeepEqual(i.Paths, p.CurrentPolicy.Paths) || !reflect.DeepEqual(i.Excluded, p.CurrentPolicy.Excluded) {
		return ErrStale
	}
	allowed := map[string]bool{}
	for _, s := range i.Paths {
		allowed[s] = true
	}
	for _, s := range p.Profile.Policy.Paths {
		if !allowed[s] {
			return ErrPolicy
		}
	}
	if err := validateRemoteNegotiation(i, r.Peer, r.Capabilities, r.HelperReview, p.Transport.RemoteCollectHelperDigest); err != nil {
		return err
	}
	d := r.Digest
	if !collectHash.MatchString(d) {
		return ErrRequest
	}
	r.Digest = ""
	b, _ := json.Marshal(r)
	if len(b)+64 > MaxRemoteReviewBytes {
		return ErrBounds
	}
	if d != collectDigest(r) {
		return ErrStale
	}
	return nil
}

// Raw nested bounds precede typed decoding, particularly the baseline file tree.
func DecodeRemoteReview(reader io.Reader) (RemoteReview, error) {
	if reader == nil {
		return RemoteReview{}, ErrRequest
	}
	b, err := io.ReadAll(io.LimitReader(reader, MaxRemoteReviewBytes+1))
	if err != nil || len(b) > MaxRemoteReviewBytes {
		return RemoteReview{}, ErrBounds
	}
	fields, err := remoteObject(b)
	if err != nil {
		return RemoteReview{}, err
	}
	var contract string
	if strictjson.Decode(fields["contract"], &contract) != nil {
		return RemoteReview{}, ErrRequest
	}
	if contract == "ygg.handoff.collect-remote-cli.v1" {
		if len(fields) != 8 {
			return RemoteReview{}, ErrRequest
		}
		for _, k := range []string{"preview", "result", "error"} {
			if !bytes.Equal(bytes.TrimSpace(fields[k]), []byte("null")) {
				return RemoteReview{}, ErrRequest
			}
			delete(fields, k)
		}
		selected := fields["review"]
		delete(fields, "review")
		normalized, _ := json.Marshal(fields)
		var e struct {
			Contract    string `json:"contract"`
			Version     int    `json:"version"`
			Disposition string `json:"disposition"`
			Warning     string `json:"warning"`
		}
		if strictjson.Decode(normalized, &e) != nil || !completeEncoding(normalized, e) || e.Version != 1 || e.Disposition != "review_only" || e.Warning == "" {
			return RemoteReview{}, ErrRequest
		}
		b = selected
		fields, err = remoteObject(b)
		if err != nil {
			return RemoteReview{}, err
		}
	}
	if len(fields) != 9 || len(fields["preview"]) > MaxRemotePreviewBytes || len(fields["capabilities"]) > collecthelper.MaxResponseBytes || len(fields["helper_review"]) > collecthelper.MaxResponseBytes {
		return RemoteReview{}, ErrBounds
	}
	for _, k := range []string{"contract", "version", "disposition", "preview", "intent", "peer", "capabilities", "helper_review", "digest"} {
		if fields[k] == nil {
			return RemoteReview{}, ErrRequest
		}
	}
	if _, err = rc.DecodeIntent(bytes.NewReader(fields["intent"])); err != nil {
		return RemoteReview{}, ErrRequest
	}
	// Unknown capture counts have exactly two nullable slots. Handle them here,
	// not by weakening the shared strict decoder's null prohibition.
	previewFields, err := remoteObject(fields["preview"])
	if err != nil {
		return RemoteReview{}, err
	}
	for _, k := range []string{"files", "bytes"} {
		if !bytes.Equal(bytes.TrimSpace(previewFields[k]), []byte("null")) {
			return RemoteReview{}, ErrRequest
		}
		delete(previewFields, k)
	}
	previewData, _ := json.Marshal(previewFields)
	var preview RemotePreview
	if strictjson.Decode(previewData, &preview) != nil || !completeEncoding(fields["preview"], preview) {
		return RemoteReview{}, ErrRequest
	}
	delete(fields, "preview")
	normalized, _ := json.Marshal(fields)
	var r RemoteReview
	if strictjson.Decode(normalized, &r) != nil {
		return RemoteReview{}, ErrRequest
	}
	r.Preview = preview
	if !completeEncoding(b, r) {
		return RemoteReview{}, ErrRequest
	}
	if err = ValidateRemoteReview(r); err != nil {
		return RemoteReview{}, err
	}
	return r, nil
}

func remoteReviewSnapshot(r RemoteReview) (RemoteReview, error) {
	if err := ValidateRemoteReview(r); err != nil {
		return RemoteReview{}, err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return RemoteReview{}, ErrRequest
	}
	return DecodeRemoteReview(bytes.NewReader(b))
}

// Reject duplicate keys before a map could hide a large earlier nested value.
func remoteObject(b []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(b) || len(b) > MaxRemoteReviewBytes {
		return nil, ErrRequest
	}
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, ErrRequest
	}
	m := map[string]json.RawMessage{}
	for d.More() {
		begin := d.InputOffset()
		t, err = d.Token()
		k, ok := t.(string)
		if err != nil || !ok || m[k] != nil {
			return nil, ErrRequest
		}
		spelling := bytes.TrimSpace(b[begin:d.InputOffset()])
		spelling = bytes.TrimSpace(bytes.TrimPrefix(spelling, []byte(",")))
		var key string
		if strictjson.Decode(spelling, &key) != nil || key != k {
			return nil, ErrRequest
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil, ErrRequest
		}
		m[k] = raw
	}
	if t, err = d.Token(); err != nil || t != json.Delim('}') {
		return nil, ErrRequest
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, ErrRequest
	}
	return m, nil
}
