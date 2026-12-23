package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/strictjson"
)

const (
	PolicyContract = "ygg.handoff.collect-policy.v1"
	MaxPolicyBytes = 64 << 10
	MaxReportBytes = 8 << 20
	maxStreamBytes = handoff.MaxTotalBytes + handoff.MaxManifestBytes + 4096
)

var (
	ErrRequest     = errors.New("invalid collect request")
	ErrPolicy      = errors.New("current collect policy refused")
	ErrApproval    = errors.New("exact collect confirmation, acknowledgment and quiescence required")
	ErrStale       = errors.New("collect selection changed")
	ErrLocalReady  = errors.New("acknowledged historical local-ready evidence unavailable")
	ErrStorage     = errors.New("private physical recovery storage and headroom required")
	ErrUnsupported = errors.New("local collect requires native Darwin arm64")
	ErrLocalReview = errors.New("local checkout review unavailable")
	ErrBounds      = errors.New("collect bound exceeded")
	ErrFile        = errors.New("unsafe or unavailable collect input")
	ErrConflict    = handoff.ErrConflict
	ErrUnknown     = handoff.ErrUncertain
	collectUUID    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	collectHash    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Policy is current local ingress authority, independent of the historical
// profile's export selection. Neither received filenames nor old approval add paths.
type Policy struct {
	Contract  string   `json:"contract"`
	Version   int      `json:"version"`
	ProfileID string   `json:"profile_id"`
	Revision  uint64   `json:"revision"`
	Paths     []string `json:"paths"`
	Excluded  []string `json:"excluded"`
}

func (p Policy) Validate(profile start.Profile) error {
	if profile.Validate() != nil || p.Contract != PolicyContract || p.Version != 1 || p.ProfileID != profile.ID || p.Revision == 0 || len(p.Paths) == 0 || p.Excluded == nil {
		return ErrPolicy
	}
	if len(p.Paths) > handoff.MaxFiles || len(p.Excluded) > handoff.MaxFiles {
		return errors.Join(ErrPolicy, ErrBounds)
	}
	budget := MaxPolicyBytes
	for _, list := range [][]string{{p.Contract, p.ProfileID}, p.Paths, p.Excluded} {
		for _, s := range list {
			if len(s) > budget {
				return errors.Join(ErrPolicy, ErrBounds)
			}
			budget -= len(s)
		}
	}
	copy := profile
	copy.Policy = start.Policy{Paths: p.Paths, Excluded: p.Excluded}
	if err := copy.Validate(); err != nil {
		return errors.Join(ErrPolicy, safeError(err))
	}
	data, err := json.Marshal(p)
	if err != nil || len(data) > MaxPolicyBytes {
		return errors.Join(ErrPolicy, ErrBounds)
	}
	return nil
}

func DecodePolicy(data []byte, profile start.Profile) (Policy, error) {
	if len(data) > MaxPolicyBytes {
		return Policy{}, errors.Join(ErrPolicy, ErrBounds)
	}
	var p Policy
	if strictjson.Decode(data, &p) != nil || !completeEncoding(data, p) {
		return Policy{}, ErrPolicy
	}
	if err := p.Validate(profile); err != nil {
		return Policy{}, err
	}
	return p, nil
}

func (p Policy) Digest(profile start.Profile) (string, error) {
	if err := p.Validate(profile); err != nil {
		return "", err
	}
	return collectDigest(p), nil
}

func completeEncoding(data []byte, value any) bool {
	canonical, err := json.Marshal(value)
	if err != nil {
		return false
	}
	decode := func(data []byte) any {
		var v any
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return nil
		}
		return v
	}
	return reflect.DeepEqual(decode(data), decode(canonical))
}

func collectDigest(v any) string {
	b, _ := json.Marshal(v)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// safeError retains only public classification, never raw filesystem diagnostics.
func safeError(err error) error {
	var out error
	for _, known := range []error{ErrRequest, ErrPolicy, ErrApproval, ErrStale, ErrLocalReady, ErrStorage, ErrUnsupported, ErrLocalReview, ErrBounds, ErrFile, handoff.ErrInvalidManifest, handoff.ErrInvalidPath, handoff.ErrLimitExceeded, handoff.ErrIdentityMismatch, handoff.ErrPolicyRefused, handoff.ErrInvalidObservation, handoff.ErrConflict, handoff.ErrUncertain, handoff.ErrContentMismatch, start.ErrRequest, start.ErrStale, start.ErrApproval, start.ErrBounds, start.ErrProfile, start.ErrPolicy, start.ErrLocalUnknown, payload.ErrExport, payload.ErrExportApproval, payload.ErrExportState, payload.ErrExportUnsupported, ErrRecovery, ErrRecoveryExists, ErrRecoveryPublication, ErrRecoveryPrivacy, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			out = errors.Join(out, known)
		}
	}
	return out
}

type StreamRef struct {
	Path     string `json:"path"`
	Identity string `json:"identity"`
	Size     int64  `json:"size"`
}

type Inputs struct {
	Profile      start.Profile
	OperationID  string
	LocalReady   start.LocalResult
	Policy       Policy
	Collection   handoff.Collection
	Stream       StreamRef
	RecoveryRoot string
}

type IntentPreview struct {
	Contract               string           `json:"contract"`
	Version                int              `json:"version"`
	Disposition            string           `json:"disposition"`
	OperationID            string           `json:"operation_id"`
	CaptureID              string           `json:"capture_id"`
	ProfileID              string           `json:"profile_id"`
	ProfileDigest          string           `json:"profile_digest"`
	PolicyDigest           string           `json:"policy_digest"`
	CollectionDigest       string           `json:"collection_digest"`
	LocalReadyDigest       string           `json:"local_ready_digest"`
	SelectedMachine        string           `json:"selected_machine"`
	RecoveryRoot           string           `json:"recovery_root"`
	RecoveryDirectory      string           `json:"recovery_directory"`
	Stream                 StreamRef        `json:"stream"`
	Files                  int              `json:"files"`
	Bytes                  int64            `json:"bytes"`
	Changes                []handoff.Change `json:"changes"`
	SourceApplied          bool             `json:"source_applied"`
	NoSourceApplied        bool             `json:"no_source_applied"`
	UnverifiedLineage      bool             `json:"unverified_lineage"`
	EvidenceScope          string           `json:"evidence_scope"`
	ExecutionQualification string           `json:"execution_qualification"`
	Digest                 string           `json:"digest"`
}

func validCollectPath(p string) bool {
	if len(p) == 0 || len(p) > 4096 || !utf8.ValidString(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" || strings.ContainsRune(p, '\\') {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func collectWithin(p, root string) bool {
	fold := cases.Fold()
	p = norm.NFC.String(fold.String(norm.NFC.String(p)))
	root = norm.NFC.String(fold.String(norm.NFC.String(root)))
	return p == root || strings.HasPrefix(p, root+"/")
}

func collectRoots(p start.Profile) []string {
	return []string{p.SourceDir, p.WorktreeParent, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot}
}
func collectExternal(p string, roots []string) bool {
	for _, root := range roots {
		if collectWithin(p, root) {
			return false
		}
	}
	return true
}

// Preview is pure and offline. Historical workspace/incarnation and checkout
// lineage remain unverified until the acknowledged OpenLocalReady boundary.
func Preview(in Inputs) (IntentPreview, error) {
	if !collectUUID.MatchString(in.OperationID) || in.Profile.Validate() != nil {
		return IntentPreview{}, ErrRequest
	}
	if err := in.Policy.Validate(in.Profile); err != nil {
		return IntentPreview{}, err
	}
	if err := start.ValidateLocalReady(in.Profile, in.OperationID, in.LocalReady); err != nil {
		return IntentPreview{}, errors.Join(ErrLocalReady, safeError(err))
	}
	if err := in.Collection.Validate(); err != nil {
		return IntentPreview{}, errors.Join(ErrRequest, safeError(err))
	}
	if in.Collection.OperationID != in.OperationID || in.Collection.BaselineDigest != in.LocalReady.PayloadReceipt.ManifestDigest {
		return IntentPreview{}, ErrStale
	}
	if !validCollectPath(in.RecoveryRoot) || !validCollectPath(in.Stream.Path) || !collectHash.MatchString(in.Stream.Identity) || in.Stream.Size < 0 || in.Stream.Size > maxStreamBytes {
		return IntentPreview{}, ErrRequest
	}
	roots := collectRoots(in.Profile)
	for _, root := range roots {
		if collectWithin(in.RecoveryRoot, root) || collectWithin(root, in.RecoveryRoot) {
			return IntentPreview{}, ErrRequest
		}
	}
	roots = append(roots, in.RecoveryRoot)
	if !collectExternal(in.Stream.Path, roots) {
		return IntentPreview{}, ErrFile
	}
	// Bound strings not already covered by profile/collection validation before hashing.
	r := in.LocalReady
	for _, s := range []string{r.Contract, r.Disposition, r.OperationID, r.OperationPath, r.WorktreePath, r.Git, r.Payload, r.LifecycleDisposition, r.LifecycleErrorCode, r.PayloadReceipt.Contract, r.PayloadReceipt.OperationID, r.PayloadReceipt.Directory, r.PayloadReceipt.ManifestDigest} {
		if len(s) > 4096 {
			return IntentPreview{}, ErrBounds
		}
	}
	pd, _ := in.Profile.Digest()
	policy, _ := in.Policy.Digest(in.Profile)
	p := IntentPreview{Contract: "ygg.handoff.collect-preview.v1", Version: 1, Disposition: "offline_preview", OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, ProfileID: in.Profile.ID, ProfileDigest: pd, PolicyDigest: policy, CollectionDigest: collectDigest(in.Collection), LocalReadyDigest: collectDigest(in.LocalReady), SelectedMachine: in.Profile.Remote.SSHHost, RecoveryRoot: in.RecoveryRoot, RecoveryDirectory: filepath.Join(in.RecoveryRoot, "collect-"+in.Collection.CaptureID), Stream: in.Stream, Files: len(in.Collection.Files), Changes: append([]handoff.Change{}, in.Collection.Changes...), NoSourceApplied: true, UnverifiedLineage: true, EvidenceScope: "local fixture inventory consistency; not remote completeness or authenticity", ExecutionQualification: "local_fixture_only_native_observe_unqualified"}
	for _, f := range in.Collection.Files {
		p.Bytes += f.Size
	}
	b, _ := json.Marshal(p)
	if len(b)+64 > MaxReportBytes {
		return IntentPreview{}, ErrBounds
	}
	p.Digest = collectDigest(p)
	return p, nil
}
