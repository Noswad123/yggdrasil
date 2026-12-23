package collect

import (
	"encoding/json"
	"reflect"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

const MaxRemotePreviewBytes = 256 << 10
const MaxRemoteReviewBytes = remotecollect.MaxIntentBytes + 512<<10

// Counts and returned collection remain unknown until capture, not zero claims.
type RemotePreview struct {
	Contract                       string                       `json:"contract"`
	Version                        int                          `json:"version"`
	Disposition                    string                       `json:"disposition"`
	OperationID                    string                       `json:"operation_id"`
	CaptureID                      string                       `json:"capture_id"`
	Profile                        start.Profile                `json:"profile"`
	ProfileDigest                  string                       `json:"profile_digest"`
	LocalReadyDigest               string                       `json:"local_ready_digest"`
	SendReviewDigest               string                       `json:"send_review_digest"`
	BaselineDigest                 string                       `json:"baseline_digest"`
	BaselineFiles                  int                          `json:"baseline_files"`
	BaselineBytes                  int64                        `json:"baseline_bytes"`
	Root                           destination.RootRef          `json:"root"`
	WorkspaceReceipt               destination.WorkspaceReceipt `json:"workspace_receipt"`
	CurrentPolicy                  Policy                       `json:"current_policy"`
	PolicyDigest                   string                       `json:"policy_digest"`
	Transport                      RemoteConfig                 `json:"transport"`
	RecoveryRoot                   string                       `json:"recovery_root"`
	RecoveryDirectory              string                       `json:"recovery_directory"`
	MaxWireBytes                   int64                        `json:"max_wire_bytes"`
	MaxDurationSeconds             int                          `json:"max_duration_seconds"`
	ReturnedCollectionKnown        bool                         `json:"returned_collection_known"`
	Files                          *int                         `json:"files"`
	Bytes                          *int64                       `json:"bytes"`
	SourceApplied                  bool                         `json:"source_applied"`
	ReadinessCurrent               bool                         `json:"readiness_current"`
	SourceRootAvailabilityVerified bool                         `json:"source_root_availability_verified"`
	ExecutionQualification         string                       `json:"execution_qualification"`
	Digest                         string                       `json:"digest"`
}

func PreviewRemote(in RemoteInputs) (RemotePreview, error) {
	if in.Transport.Validate(in.Profile, in.RecoveryRoot) != nil || !collectUUID.MatchString(in.OperationID) || !collectUUID.MatchString(in.CaptureID) || in.OperationID == in.CaptureID {
		return RemotePreview{}, ErrRequest
	}
	if err := in.Policy.Validate(in.Profile); err != nil {
		return RemotePreview{}, err
	}
	if start.ValidateLocalReady(in.Profile, in.OperationID, in.LocalReady) != nil {
		return RemotePreview{}, ErrLocalReady
	}
	if send.ValidateReview(in.SendReview) != nil {
		return RemotePreview{}, ErrStale
	}
	pd, _ := in.Profile.Digest()
	oldPolicy, _ := in.Profile.PolicyDigest()
	old := in.SendReview.Preview
	plan := in.SendReview.Plan
	receipt := in.WorkspaceReceipt
	// Reconstruct the original send selection, not a current source probe.
	expected, err := send.Preview(send.Inputs{Profile: in.Profile, OperationID: in.OperationID, AttemptID: old.AttemptID, LocalReady: in.LocalReady, Transport: old.Transport})
	if err != nil || !reflect.DeepEqual(old, expected) || plan.ProfileDigest != pd || plan.PolicyDigest != oldPolicy || plan.Root.Path != in.Profile.Remote.Root {
		return RemotePreview{}, ErrStale
	}
	if receipt.Contract != "ygg.handoff.workspace-receipt.v1" || receipt.Version != 1 || receipt.Disposition != "receiver_ready" || receipt.OperationID != in.OperationID || receipt.WorkspaceID != plan.WorkspaceID || receipt.Incarnation != plan.Incarnation || receipt.PolicyDigest != oldPolicy || receipt.ManifestDigest != plan.ManifestDigest || receipt.ManifestDigest != in.LocalReady.PayloadReceipt.ManifestDigest || receipt.Files != plan.Files || receipt.Bytes != plan.Bytes || receipt.DestinationPolicyDigest != destination.PolicyDigest() || receipt.StagingPolicyDigest != destination.StagingPolicyDigest() {
		return RemotePreview{}, ErrStale
	}
	if in.CaptureID == receipt.WorkspaceID || in.CaptureID == receipt.Incarnation {
		return RemotePreview{}, ErrRequest
	}
	// Revocation of even an unchanged/deleted historical path refuses before I/O.
	allowed := make(map[string]bool, len(in.Policy.Paths))
	for _, s := range in.Policy.Paths {
		allowed[s] = true
	}
	for _, s := range in.Profile.Policy.Paths {
		if !allowed[s] {
			return RemotePreview{}, ErrPolicy
		}
	}
	policy, _ := in.Policy.Digest(in.Profile)
	p := RemotePreview{Contract: "ygg.handoff.collect-remote-preview.v1", Version: 1, Disposition: "offline_preview", OperationID: in.OperationID, CaptureID: in.CaptureID, Profile: in.Profile, ProfileDigest: pd, LocalReadyDigest: collectDigest(in.LocalReady), SendReviewDigest: in.SendReview.Digest, BaselineDigest: plan.ManifestDigest, BaselineFiles: plan.Files, BaselineBytes: plan.Bytes, Root: plan.Root, WorkspaceReceipt: receipt, CurrentPolicy: in.Policy, PolicyDigest: policy, Transport: in.Transport, RecoveryRoot: in.RecoveryRoot, RecoveryDirectory: remoteDirectory(in.RecoveryRoot, in.CaptureID), MaxWireBytes: sshpeer.CollectMaxWireBytes, MaxDurationSeconds: 900, ExecutionQualification: "candidate_native_validation_pending"}
	b, _ := json.Marshal(p)
	if len(b)+64 > MaxRemotePreviewBytes {
		return RemotePreview{}, ErrBounds
	}
	// Own the validated policy/profile slices before any approved caller I/O.
	var owned RemotePreview
	if json.Unmarshal(b, &owned) != nil {
		return RemotePreview{}, ErrRequest
	}
	owned.Digest = collectDigest(owned)
	return owned, nil
}

func validateRemotePreview(p RemotePreview) error {
	if p.Contract != "ygg.handoff.collect-remote-preview.v1" || p.Version != 1 || p.Disposition != "offline_preview" || p.Transport.Validate(p.Profile, p.RecoveryRoot) != nil || p.CurrentPolicy.Validate(p.Profile) != nil || !collectUUID.MatchString(p.OperationID) || !collectUUID.MatchString(p.CaptureID) || p.OperationID == p.CaptureID || p.CaptureID == p.WorkspaceReceipt.WorkspaceID || p.CaptureID == p.WorkspaceReceipt.Incarnation || p.Root.Path != p.Profile.Remote.Root || !destination.ValidRootRef(p.Root) || p.RecoveryDirectory != remoteDirectory(p.RecoveryRoot, p.CaptureID) || p.SourceApplied || p.ReadinessCurrent || p.SourceRootAvailabilityVerified || p.ReturnedCollectionKnown || p.Files != nil || p.Bytes != nil || p.MaxWireBytes != sshpeer.CollectMaxWireBytes || p.MaxDurationSeconds != 900 || p.ExecutionQualification != "candidate_native_validation_pending" {
		return ErrRequest
	}
	pd, _ := p.Profile.Digest()
	policy, _ := p.CurrentPolicy.Digest(p.Profile)
	if pd != p.ProfileDigest || policy != p.PolicyDigest {
		return ErrStale
	}
	for _, d := range []string{p.LocalReadyDigest, p.SendReviewDigest, p.BaselineDigest, p.Digest} {
		if !collectHash.MatchString(d) {
			return ErrRequest
		}
	}
	d := p.Digest
	p.Digest = ""
	b, _ := json.Marshal(p)
	if len(b)+64 > MaxRemotePreviewBytes {
		return ErrBounds
	}
	if d != collectDigest(p) {
		return ErrStale
	}
	return nil
}
