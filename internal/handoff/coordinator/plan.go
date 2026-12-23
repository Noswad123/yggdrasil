package coordinator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/transfer"
)

var planUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
var planHex = regexp.MustCompile(`^[0-9a-f]{64}$`)
var planSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func planPath(s string) bool {
	return len(s) <= handoff.MaxPathBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.HasPrefix(s, "/") && s != "/" && path.Clean(s) == s && handoff.ValidatePaths([]string{strings.TrimPrefix(s, "/")}) == nil
}

func requestShape(req Request, source payload.RootRef, operation, workspace, incarnation string) error {
	if !planUUID.MatchString(req.AttemptID) || !planHex.MatchString(req.ProfileDigest) || !planSlug.MatchString(req.Peer.ID) || !planHex.MatchString(req.Peer.HelperDigest) ||
		len(req.Root.Path) > handoff.MaxPathBytes || len(req.Root.Identity) > 50 || !destination.ValidRootRef(req.Root) || !planPath(req.JournalRoot) || req.LocalRoots == nil || len(req.LocalRoots) > 8 || !planPath(source.Path) || !planHex.MatchString(source.Identity) {
		return ErrRequest
	}
	seen := map[string]bool{req.AttemptID: true}
	for _, id := range []string{operation, workspace, incarnation} {
		if !planUUID.MatchString(id) || seen[id] {
			return ErrRequest
		}
		seen[id] = true
	}
	for _, root := range req.LocalRoots {
		if !planPath(root) || handoff.ValidatePaths([]string{strings.TrimPrefix(root, "/")}) != nil {
			return ErrRequest
		}
	}
	return nil
}

func compatibleCapabilities(c helper.Capabilities) bool {
	if c.TransferVersion != transfer.Version || c.ManifestContract != handoff.Contract || c.VerificationContract != transfer.VerificationContract || c.ReceiveContract != helper.ReceiveContract ||
		!c.ActualEOFRequired || !c.DestinationReceive || c.SourceApply || c.OS != "linux" || (c.Arch != "amd64" && c.Arch != "arm64") || c.ReceiveQualification != "synthetic_only_native_pending" ||
		c.DestinationPolicyDigest != destination.PolicyDigest() || c.StagingPolicyDigest != destination.StagingPolicyDigest() ||
		c.MaxManifestBytes <= 0 || c.MaxManifestBytes > handoff.MaxManifestBytes || c.MaxFiles <= 0 || c.MaxFiles > handoff.MaxFiles ||
		c.MaxFileBytes <= 0 || c.MaxFileBytes > handoff.MaxFileBytes || c.MaxTotalBytes <= 0 || c.MaxTotalBytes > handoff.MaxTotalBytes ||
		c.MaxResponseBytes <= 0 || c.MaxResponseBytes > helper.MaxResponseBytes || c.AttemptSeconds <= 0 || c.AttemptSeconds > int(AttemptTimeout/time.Second) || len(c.Commands) != 4 {
		return false
	}
	seen := make(map[string]bool, 4)
	for _, command := range c.Commands {
		switch command {
		case "capabilities", "verify-stream", "inspect-root", "receive":
		default:
			return false
		}
		if seen[command] {
			return false
		}
		seen[command] = true
	}
	return true
}

// Preview negotiates metadata only. No retained bytes, journal, or execution
// authority are touched. Transport implementations must honor cancellation.
func Preview(ctx context.Context, req Request, source *payload.Retained, peer transport) (SendPlan, error) {
	fail := func(err error) (SendPlan, error) { return SendPlan{}, err }
	if ctx == nil || source == nil || peer == nil {
		return fail(ErrRequest)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*ControlTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	m := source.Manifest()
	if m.Validate() != nil || requestShape(req, source.Ref(), m.OperationID, m.WorkspaceID, m.Incarnation) != nil {
		return fail(ErrRequest)
	}
	req.LocalRoots = append([]string{}, req.LocalRoots...)
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	identity, err := peer.Identity(ctx)
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err != nil || identity != req.Peer {
		return fail(ErrStale)
	}
	control := func(request ControlRequest) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		child, stop := context.WithTimeout(ctx, ControlTimeout)
		defer stop()
		result, err := peer.Control(child, request)
		if err := child.Err(); err != nil {
			return nil, err
		}
		if err != nil {
			return nil, ErrNegotiation
		}
		if len(result.Output) > helper.MaxResponseBytes || !result.EOF || !result.Exit.Known || result.Exit.Code != 0 {
			return nil, ErrNegotiation
		}
		return result.Output, nil
	}
	data, err := control(ControlRequest{Kind: "capabilities"})
	if err != nil {
		return fail(err)
	}
	caps, err := helper.DecodeCapabilities(bytes.NewReader(data))
	if err != nil || !compatibleCapabilities(caps) || len(data) > caps.MaxResponseBytes {
		return fail(ErrNegotiation)
	}
	manifestBytes, err := json.Marshal(m)
	if err != nil || len(manifestBytes) > caps.MaxManifestBytes || len(m.Files) > caps.MaxFiles {
		return fail(ErrNegotiation)
	}
	var total int64
	for _, file := range m.Files {
		if file.Size > caps.MaxFileBytes {
			return fail(ErrNegotiation)
		}
		total += file.Size
	}
	if total > caps.MaxTotalBytes {
		return fail(ErrNegotiation)
	}
	data, err = control(ControlRequest{Kind: "inspect-root", Root: req.Root.Path})
	if err != nil {
		return fail(err)
	}
	if len(data) > caps.MaxResponseBytes {
		return fail(ErrNegotiation)
	}
	response, err := helper.DecodeReceiveResponse(bytes.NewReader(data))
	if err != nil || response.Disposition != "root_inspected" || response.Inspection == nil {
		return fail(ErrNegotiation)
	}
	i := *response.Inspection
	if i.Identity != req.Root.Identity || i.BackingQualified || i.DestinationPolicyDigest != caps.DestinationPolicyDigest || i.StagingPolicyDigest != caps.StagingPolicyDigest {
		return fail(ErrStale)
	}
	identity, err = peer.Identity(ctx)
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err != nil || identity != req.Peer {
		return fail(ErrStale)
	}
	digest, err := m.Digest()
	if err != nil {
		return fail(ErrRequest)
	}
	caps.Commands = append([]string{}, caps.Commands...)
	plan := SendPlan{Contract: PlanContract, Version: Version, Disposition: "review_only", AttemptID: req.AttemptID, ProfileDigest: req.ProfileDigest,
		Peer: req.Peer, Root: req.Root, JournalRoot: req.JournalRoot, LocalRoots: req.LocalRoots, Source: source.Ref(), OperationID: m.OperationID,
		WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, ManifestDigest: digest, PolicyDigest: m.PolicyDigest, Files: len(m.Files), Bytes: total,
		Capabilities: caps, Inspection: i, ExecutionQualification: "blocked_native_qualification"}
	plan.Digest, err = PlanDigest(plan)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return plan, nil
}

func planShape(plan SendPlan) error {
	req := Request{AttemptID: plan.AttemptID, ProfileDigest: plan.ProfileDigest, Peer: plan.Peer, Root: plan.Root, JournalRoot: plan.JournalRoot, LocalRoots: plan.LocalRoots}
	if plan.Contract != PlanContract || plan.Version != Version || plan.Disposition != "review_only" || plan.ExecutionQualification != "blocked_native_qualification" ||
		requestShape(req, plan.Source, plan.OperationID, plan.WorkspaceID, plan.Incarnation) != nil || !planHex.MatchString(plan.ManifestDigest) || !planHex.MatchString(plan.PolicyDigest) ||
		!compatibleCapabilities(plan.Capabilities) || plan.Files < 0 || plan.Files > plan.Capabilities.MaxFiles || plan.Bytes < 0 || plan.Bytes > plan.Capabilities.MaxTotalBytes ||
		(plan.Files == 0 && plan.Bytes != 0) || plan.Bytes > int64(plan.Files)*plan.Capabilities.MaxFileBytes ||
		plan.Inspection.Identity != plan.Root.Identity || plan.Inspection.BackingQualified || plan.Inspection.DestinationPolicyDigest != plan.Capabilities.DestinationPolicyDigest || plan.Inspection.StagingPolicyDigest != plan.Capabilities.StagingPolicyDigest {
		return ErrRequest
	}
	return nil
}

// PlanDigest hashes fixed-field canonical JSON with Digest empty. It validates
// semantic shape but does not require an existing digest or grant authority.
func PlanDigest(plan SendPlan) (string, error) {
	if err := planShape(plan); err != nil {
		return "", err
	}
	plan.Digest = ""
	data, err := json.Marshal(plan)
	if err != nil || len(data)+64 > MaxPlanBytes {
		return "", ErrRequest
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// ValidatePlan is a pure shape/digest check, not authentication or fresh consent.
func ValidatePlan(plan SendPlan) error {
	digest, err := PlanDigest(plan)
	if err != nil || !planHex.MatchString(plan.Digest) || digest != plan.Digest {
		return ErrStale
	}
	return nil
}

// PlanRequest returns an independent request for a fresh negotiation.
func PlanRequest(plan SendPlan) Request {
	var roots []string
	if plan.LocalRoots != nil {
		roots = append([]string{}, plan.LocalRoots...)
	}
	return Request{AttemptID: plan.AttemptID, ProfileDigest: plan.ProfileDigest, Peer: plan.Peer, Root: plan.Root, JournalRoot: plan.JournalRoot, LocalRoots: roots}
}

// NewFreshExecuteApproval binds current explicit consent to this exact review and
// retained inspection. Even a valid approval does not qualify native execution.
func NewFreshExecuteApproval(plan SendPlan, source *payload.Retained, requested ExecuteApproval) (ExecuteApproval, error) {
	if ValidatePlan(plan) != nil || source == nil || requested.inspection != nil && requested.inspection != source || !requested.Confirmed || !requested.Quiescent ||
		requested.PlanDigest != plan.Digest || requested.ProfileDigest != plan.ProfileDigest || source.Ref() != plan.Source {
		return ExecuteApproval{}, ErrApproval
	}
	m := source.Manifest()
	digest, err := m.Digest()
	var total int64
	for _, file := range m.Files {
		total += file.Size
	}
	encoded, marshalErr := json.Marshal(m)
	if err != nil || marshalErr != nil || len(encoded) > plan.Capabilities.MaxManifestBytes || digest != plan.ManifestDigest || m.OperationID != plan.OperationID || m.WorkspaceID != plan.WorkspaceID || m.Incarnation != plan.Incarnation || m.PolicyDigest != plan.PolicyDigest || len(m.Files) != plan.Files || total != plan.Bytes {
		return ExecuteApproval{}, ErrApproval
	}
	for _, file := range m.Files {
		if file.Size > plan.Capabilities.MaxFileBytes {
			return ExecuteApproval{}, ErrApproval
		}
	}
	grant, err := payload.FreshExportApproval(source, requested.Source)
	if err != nil {
		return ExecuteApproval{}, ErrApproval
	}
	requested.Source = grant
	requested.inspection = source
	return requested, nil
}
