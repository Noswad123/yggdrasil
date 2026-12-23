package send

import (
	"encoding/json"
	"errors"
	"reflect"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/start"
)

type Inputs struct {
	Profile                start.Profile
	OperationID, AttemptID string
	LocalReady             start.LocalResult
	Transport              Config
}

// IntentPreview discloses selected paths and effects without duplicating the full
// policy. Digests bind current values, not consent or remote authentication.
type IntentPreview struct {
	Contract               string            `json:"contract"`
	Version                int               `json:"version"`
	Disposition            string            `json:"disposition"`
	ExecutionQualification string            `json:"execution_qualification"`
	OperationID            string            `json:"operation_id"`
	AttemptID              string            `json:"attempt_id"`
	ProfileDigest          string            `json:"profile_digest"`
	PolicyDigest           string            `json:"policy_digest"`
	ConfigDigest           string            `json:"config_digest"`
	LocalReadyDigest       string            `json:"local_ready_digest"`
	Remote                 start.Remote      `json:"remote"`
	Transport              Config            `json:"transport"`
	LocalRoots             []string          `json:"local_roots"`
	Paths                  []string          `json:"paths"`
	Files                  int               `json:"files"`
	Bytes                  int64             `json:"bytes"`
	LocalReady             start.LocalResult `json:"local_ready"`
	Digest                 string            `json:"digest"`
}

type Review struct {
	Contract    string               `json:"contract"`
	Version     int                  `json:"version"`
	Disposition string               `json:"disposition"`
	Preview     IntentPreview        `json:"preview"`
	Plan        coordinator.SendPlan `json:"plan"`
	Digest      string               `json:"digest"`
}

// SnapshotInputs owns the slices and receipt before crossing an I/O boundary.
// Concurrent mutation during the copy itself is not supported.
func SnapshotInputs(in Inputs) Inputs {
	in.Profile.Policy.Paths = append([]string{}, in.Profile.Policy.Paths...)
	if in.Profile.Policy.Excluded != nil {
		in.Profile.Policy.Excluded = append([]string{}, in.Profile.Policy.Excluded...)
	}
	if in.LocalReady.PayloadReceipt != nil {
		r := *in.LocalReady.PayloadReceipt
		in.LocalReady.PayloadReceipt = &r
	}
	return in
}

// Preview is entirely offline, including on platforms without native support. A
// local_ready-shaped value is evidence for review, never inferred acknowledgment.
func Preview(in Inputs) (IntentPreview, error) {
	if err := in.Transport.Validate(in.Profile); err != nil {
		return IntentPreview{}, err
	}
	if !uuid.MatchString(in.OperationID) || !uuid.MatchString(in.AttemptID) || in.OperationID == in.AttemptID {
		return IntentPreview{}, ErrRequest
	}
	if err := start.ValidateLocalReady(in.Profile, in.OperationID, in.LocalReady); err != nil {
		return IntentPreview{}, errors.Join(ErrLocalReady, err)
	}
	in = SnapshotInputs(in)
	pd, _ := in.Profile.Digest()
	policy, _ := in.Profile.PolicyDigest()
	cd, err := hashValue(in.Transport, MaxConfigBytes, false)
	if err != nil {
		return IntentPreview{}, err
	}
	ld, err := hashValue(in.LocalReady, start.MaxPreviewBytes, false)
	if err != nil {
		return IntentPreview{}, err
	}
	r := in.LocalReady.PayloadReceipt
	v := IntentPreview{Contract: PreviewContract, Version: Version, Disposition: "offline_preview", ExecutionQualification: "blocked_native_qualification",
		OperationID: in.OperationID, AttemptID: in.AttemptID, ProfileDigest: pd, PolicyDigest: policy, ConfigDigest: cd, LocalReadyDigest: ld,
		Remote: in.Profile.Remote, Transport: in.Transport, LocalRoots: localRoots(in), Paths: append([]string{}, in.Profile.Policy.Paths...),
		Files: r.Files, Bytes: r.Bytes, LocalReady: in.LocalReady}
	v.Digest, err = hashValue(v, MaxReviewBytes, true)
	if err != nil {
		return IntentPreview{}, err
	}
	return v, nil
}

func validateIntent(v IntentPreview) error {
	if v.Contract != PreviewContract || v.Version != Version || v.Disposition != "offline_preview" || v.ExecutionQualification != "blocked_native_qualification" ||
		!uuid.MatchString(v.OperationID) || !uuid.MatchString(v.AttemptID) || v.OperationID == v.AttemptID ||
		!hexDigest.MatchString(v.ProfileDigest) || !hexDigest.MatchString(v.PolicyDigest) || len(v.LocalRoots) != 6 ||
		len(v.Paths) == 0 || len(v.Paths) > handoff.MaxFiles || v.LocalRoots[5] != v.Transport.WorkDir {
		return ErrRequest
	}
	// Reconstruct only the shape constraints; the real profile digest is checked
	// against current Inputs before any approved inspection.
	p := start.Profile{Contract: start.ProfileContract, Version: start.Version, ID: "a", Revision: 1,
		SourceDir: v.LocalRoots[0], WorktreeParent: v.LocalRoots[1], OperationRoot: v.LocalRoots[2], LifecycleStateRoot: v.LocalRoots[3], LifecycleDataRoot: v.LocalRoots[4],
		Remote: v.Remote, Policy: start.Policy{Paths: v.Paths, Excluded: []string{}}}
	if v.Transport.Validate(p) != nil || start.ValidateLocalReady(p, v.OperationID, v.LocalReady) != nil {
		return ErrRequest
	}
	if v.Files != v.LocalReady.PayloadReceipt.Files || v.Bytes != v.LocalReady.PayloadReceipt.Bytes {
		return ErrRequest
	}
	cd, e1 := hashValue(v.Transport, MaxConfigBytes, false)
	ld, e2 := hashValue(v.LocalReady, start.MaxPreviewBytes, false)
	d, e3 := hashValue(v, MaxReviewBytes, true)
	if e1 != nil || e2 != nil || e3 != nil || cd != v.ConfigDigest || ld != v.LocalReadyDigest || !hexDigest.MatchString(v.Digest) || d != v.Digest {
		return ErrStale
	}
	return nil
}

// ValidateReview checks bounded shape, canonical digests and cross-bindings only.
// It performs no I/O and grants no approval.
func ValidateReview(r Review) error {
	if r.Contract != ReviewContract || r.Version != Version || r.Disposition != "review_only" {
		return ErrRequest
	}
	if err := validateIntent(r.Preview); err != nil {
		return err
	}
	if err := coordinator.ValidatePlan(r.Plan); err != nil {
		return errors.Join(ErrStale, err)
	}
	v, p := r.Preview, r.Plan
	if p.AttemptID != v.AttemptID || p.OperationID != v.OperationID || p.ProfileDigest != v.ProfileDigest || p.PolicyDigest != v.PolicyDigest ||
		p.JournalRoot != v.Transport.JournalRoot || !reflect.DeepEqual(p.LocalRoots, v.LocalRoots) || p.Root.Path != v.Remote.Root ||
		p.Peer.HelperDigest != v.Transport.RemoteHelperDigest || p.Source.Path != v.LocalRoots[2] ||
		p.ManifestDigest != v.LocalReady.PayloadReceipt.ManifestDigest || p.Files != v.Files || p.Bytes != v.Bytes {
		return ErrStale
	}
	d, err := hashValue(r, MaxReviewBytes, true)
	if err != nil || !hexDigest.MatchString(r.Digest) || d != r.Digest {
		return ErrStale
	}
	return nil
}

func snapshotReview(r Review) (Review, error) {
	// Validate before cloning so unbounded caller values are not marshaled first.
	if err := ValidateReview(r); err != nil {
		return Review{}, err
	}
	data, err := json.Marshal(r)
	if err != nil || len(data) > MaxReviewBytes {
		return Review{}, ErrBounds
	}
	var owned Review
	if json.Unmarshal(data, &owned) != nil {
		return Review{}, ErrRequest
	}
	return owned, nil
}
