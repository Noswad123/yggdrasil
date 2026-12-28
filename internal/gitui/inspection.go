package gitui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

var _ worktreebackend.OperationInspector = (*Backend)(nil)

var errInspection = errors.New("native historical inspection unavailable, unsupported or changed; verify the current source and original storage roots. Inspection does not authorize mutation or recovery")

// Inspection is not session admission: neither reviews nor outcome capacity are
// consumed. The generation fence also detects an Apply that finished mid-read.
func (b *Backend) InspectOperation(parent context.Context, source worktreebackend.Source, id string) (result worktreebackend.Inspection, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			result, resultErr = worktreebackend.Inspection{}, errInspection
		}
	}()
	if !worktreebackend.ValidInspectionOperationID(id) || !path(source.SourceDir) || !path(source.CommonDir) || !token(source.RepoID, 128) || !token(source.Reference, 256) || ctx.Err() != nil {
		return result, errInspection
	}
	generation, idle := b.settingsGeneration()
	if !idle || b.engine == nil {
		return result, errInspection
	}
	capability, err := b.request(ctx, "capabilities", "", struct{}{}, &byteLimit{remaining: maxInventoryBytes})
	if err != nil || capability.Capabilities == nil || capability.Repository != nil || capability.Page != nil || capability.Checkout != nil || !slices.Contains(capability.Capabilities.Actions, "operation.inspect") {
		return result, errInspection
	}
	inv, err := b.list(ctx, source.SourceDir)
	if err != nil || !settingsSource(inv, source) || !b.settingsCurrent(generation) {
		return result, errInspection
	}
	params, err := json.Marshal(worktree.InspectParams{OperationID: id})
	if err != nil {
		return result, errInspection
	}
	req := worktree.Request{Version: worktree.Version, RequestID: fmt.Sprintf("git-ui-%d", b.sequence.Add(1)), Action: "operation.inspect", SourceDir: source.SourceDir, Params: params}
	r, err := b.inspectionRequest(ctx, req)
	if err != nil {
		return result, errInspection
	}
	result, err = inspectedResponse(source, id, r)
	if err != nil {
		return worktreebackend.Inspection{}, errInspection
	}
	fresh, err := b.list(ctx, source.SourceDir)
	if err != nil || !settingsSource(fresh, source) || !b.settingsCurrent(generation) || ctx.Err() != nil {
		return worktreebackend.Inspection{}, errInspection
	}
	return result, nil
}

// Deliberately separate from request/lifecycleRequest: historical inspection
// accepts neither the ordinary read envelope nor mutation result authority.
func (b *Backend) inspectionRequest(ctx context.Context, req worktree.Request) (worktree.Response, error) {
	if ctx.Err() != nil || b.engine == nil || req.Action != "operation.inspect" || req.Apply || req.OperationID != "" || req.AttemptID != "" || req.Plan != nil || req.Expected != nil {
		return worktree.Response{}, errInspection
	}
	if json.NewEncoder(&byteLimit{remaining: worktree.MaxRequestBytes}).Encode(req) != nil {
		return worktree.Response{}, errInspection
	}
	r := b.engine.Handle(ctx, req)
	if ctx.Err() != nil || json.NewEncoder(&byteLimit{remaining: worktree.MaxResponseBytes}).Encode(r) != nil ||
		r.Contract != worktree.Contract || r.Version != worktree.Version || r.RequestID != req.RequestID {
		return worktree.Response{}, errInspection
	}
	return r, nil
}

func inspectionMessage(code string) string {
	switch code {
	case "operation_not_found":
		return "No historical receipt observed; absence does not prove absence of external effects."
	case "operation_busy":
		return "Native lifecycle ownership is busy; no historical outcome inferred."
	case "state_blocked":
		return "Historical evidence is blocked; verify the original storage roots and metadata. No repair attempted."
	default:
		return "Native historical evidence requires inspection; recorded states are not a claim of operation success. No recovery attempted."
	}
}

func inspectedResponse(source worktreebackend.Source, id string, r worktree.Response) (worktreebackend.Inspection, error) {
	bad := func() (worktreebackend.Inspection, error) { return worktreebackend.Inspection{}, errInspection }
	if r.AttemptID != nil || r.RecoveryOriginReceipt != nil || r.Capabilities != nil || r.Page != nil || r.Checkout != nil ||
		r.Error != nil && (!readErrorCode(r.Error.Code) || !text(r.Error.Message, 2048, true)) {
		return bad()
	}
	out := worktreebackend.Inspection{Source: source, OperationID: id, Disposition: r.Disposition}
	if r.Error != nil {
		out.Error = &worktreebackend.NativeError{Code: r.Error.Code, Message: inspectionMessage(r.Error.Code)}
	}
	if r.Disposition == "refused" {
		if r.Error == nil || r.Historical || r.Receipt != nil || r.PresentationReceipt != nil || r.Repository != nil || r.Plan != nil || r.Phases != nil || r.OwnerEpoch != nil || r.OperationID != nil || len(r.NextActions) != 0 {
			return bad()
		}
		return out, nil
	}
	if !r.Historical || r.Receipt == nil || r.Repository == nil || r.Repository.SourceDir != source.SourceDir || r.Repository.ID != source.RepoID || r.Repository.CommonDir != source.CommonDir ||
		len(r.NextActions) != 1 || r.NextActions[0] != (worktree.NextAction{Action: "operation.inspect", OperationID: id}) || !validInspectedReceipt(*r.Receipt, source.RepoID) || r.Receipt.OperationID != id {
		return bad()
	}
	rc := r.Receipt
	var create worktree.CreateParams
	combined := rc.Intent.Action == "create" && strictjson.Decode(rc.Intent.Params, &create) == nil && create.Presentation != nil
	registration := rc.Intent.Action == "register_existing"
	if combined || registration {
		if !slices.Contains([]string{"succeeded", "partial", "unknown"}, r.Disposition) || (r.Disposition == "succeeded") != (r.Error == nil) ||
			r.OperationID == nil || *r.OperationID != id || r.OwnerEpoch == nil || *r.OwnerEpoch != rc.OwnerEpoch || r.Phases == nil ||
			combined && (r.Plan == nil || !reflect.DeepEqual(*r.Plan, rc.Plan)) || registration && r.Plan != nil {
			return bad()
		}
		composed := rc.Phases
		if r.PresentationReceipt == nil && r.Disposition == "succeeded" {
			return bad()
		}
		if child := r.PresentationReceipt; child != nil {
			if !validInspectedReceipt(*child, source.RepoID) || !inspectionJoin(*rc, *child) {
				return bad()
			}
			if r.Disposition == "succeeded" && (child.Status != "complete" || child.ErrorCode != "" || child.Phases.Presentation.State != "succeeded") {
				return bad()
			}
			composed.Presentation = child.Phases.Presentation
			out.PresentationReceipt = inspectedReceipt(*child)
		}
		if *r.Phases != composed {
			return bad()
		}
	} else if r.Disposition != "succeeded" || r.Error != nil || r.OperationID != nil || r.OwnerEpoch != nil || r.Phases != nil || r.Plan != nil || r.PresentationReceipt != nil {
		return bad()
	}
	out.Historical, out.Receipt = true, inspectedReceipt(*rc)
	return out, nil
}

func inspectedReceipt(r worktree.Receipt) *worktreebackend.InspectedReceipt {
	out := &worktreebackend.InspectedReceipt{SourceDir: r.Intent.SourceDir, Summary: worktreebackend.ReceiptSummary{
		OperationID: r.OperationID, Action: r.Intent.Action, Revision: r.Revision, Status: r.Status, PendingPhase: r.PendingPhase,
		Phases: phases(r.Phases), ErrorCode: r.ErrorCode, Path: r.Plan.Path, Branch: r.Plan.Branch, BaseCommit: r.Plan.BaseCommit, CheckoutID: r.CheckoutID, CheckoutRef: r.CheckoutRef}}
	if r.Intent.Action == "remove" {
		var p worktree.RemoveParams
		if strictjson.Decode(r.Intent.Params, &p) == nil {
			out.Summary.CheckoutID, out.Summary.CheckoutRef = p.CheckoutID, r.Plan.CheckoutRef
			if r.Removal != nil {
				out.Summary.CheckoutID = r.Removal.CheckoutID
			}
		}
	}
	return out
}

// Closed legacy intent envelope. Private evidence is never projected. Raw
// nested choices remain closed native data, not display text or UI authority.
type inspectionHostParams struct {
	Version                 int             `json:"version"`
	ParentOperationID       string          `json:"parent_operation_id"`
	ParentIntentDigest      string          `json:"parent_intent_digest"`
	ParentPlanDigest        string          `json:"parent_plan_digest"`
	ConsentDigest           string          `json:"consent_digest"`
	RegistryID              string          `json:"registry_id"`
	CheckoutID              string          `json:"checkout_id"`
	CheckoutRef             string          `json:"checkout_ref"`
	Destination             json.RawMessage `json:"destination"`
	Mode                    string          `json:"mode"`
	SourceHostedOperationID string          `json:"source_hosted_operation_id,omitempty"`
	ExpectedBinding         json.RawMessage `json:"expected_binding,omitempty"`
	RetryOfOperationID      string          `json:"retry_of_operation_id,omitempty"`
	RetryOfDigest           string          `json:"retry_of_digest,omitempty"`
	ReadyRetryOperationID   string          `json:"ready_retry_operation_id,omitempty"`
	ReadyRetryDigest        string          `json:"ready_retry_digest,omitempty"`
	Public                  *struct {
		Action string              `json:"action"`
		Params worktree.OpenParams `json:"params"`
	} `json:"public,omitempty"`
	CreateOrigin *struct {
		Version              int    `json:"version"`
		CreateOperationID    string `json:"create_operation_id"`
		StageOperationID     string `json:"stage_operation_id"`
		AdmissionOperationID string `json:"admission_operation_id"`
	} `json:"create_origin,omitempty"`
	ParentKind         string `json:"parent_kind,omitempty"`
	RegistrationOrigin string `json:"registration_origin,omitempty"`
}

func inspectionJoin(parent, child worktree.Receipt) bool {
	var p inspectionHostParams
	if strictjson.Decode(child.Intent.Params, &p) != nil || child.Intent.Action != "hosted_open" || child.OperationID == parent.OperationID || child.NamespaceID != parent.NamespaceID || child.RepoID != parent.RepoID ||
		child.Intent.SourceDir != parent.Intent.SourceDir || child.Intent.DataRoot != parent.Intent.DataRoot || child.Intent.StateRoot != parent.Intent.StateRoot || p.ParentOperationID != parent.OperationID ||
		p.ParentIntentDigest != parent.IntentDigest || p.ParentPlanDigest != parent.Plan.Digest || p.RegistryID != parent.RegistryID || p.CheckoutID != parent.CheckoutID || p.CheckoutRef != parent.CheckoutRef ||
		child.Plan.Path != parent.Plan.Path || child.Plan.Branch != parent.Plan.Branch || child.Plan.BaseCommit != parent.Plan.BaseCommit || !reflect.DeepEqual(child.AttachmentConsent, parent.AttachmentConsent) ||
		child.HostedOpen.ParentRevision > parent.Revision || p.Mode != "create" || p.Public != nil || parent.Status != "complete" || parent.ErrorCode != "" {
		return false
	}
	var choices worktree.CreateParams
	var registration struct {
		Version            int                 `json:"version"`
		OriginalOpen       worktree.OpenParams `json:"original_open"`
		ProposedCheckoutID string              `json:"proposed_checkout_id"`
	}
	var presentation *worktree.PresentationParams
	if parent.Intent.Action == "register_existing" {
		if strictjson.Decode(parent.Intent.Params, &registration) != nil {
			return false
		}
		presentation = registration.OriginalOpen.Presentation
	} else {
		if strictjson.Decode(parent.Intent.Params, &choices) != nil || parent.Phases.Git.State != "succeeded" || !slices.Contains([]string{"succeeded", "already_attached", "unconfigured"}, parent.Phases.Attachment.State) {
			return false
		}
		presentation = choices.Presentation
	}
	destination := child.HostedOpen.Profile.Destination
	if presentation == nil || destination.AdapterID != presentation.AdapterID || destination.EndpointID != presentation.EndpointID || destination.HostInstance != presentation.HostInstance {
		return false
	}
	if parent.Intent.Action == "register_existing" {
		return p.RegistrationOrigin == parent.OperationID && p.ParentKind == "register_existing" && p.CreateOrigin == nil &&
			(p.RetryOfOperationID != "" || child.OperationID == inspectionStageID("registration", parent.OperationID))
	}
	return p.CreateOrigin != nil && p.CreateOrigin.Version == 1 && p.CreateOrigin.CreateOperationID == parent.OperationID &&
		p.CreateOrigin.StageOperationID == inspectionStageID("create", parent.OperationID) && worktreebackend.ValidInspectionOperationID(p.CreateOrigin.AdmissionOperationID) &&
		p.CreateOrigin.AdmissionOperationID != parent.OperationID && p.RegistrationOrigin == "" && p.ParentKind == "" &&
		(p.RetryOfOperationID != "" || child.OperationID == p.CreateOrigin.AdmissionOperationID)
}

func inspectionStageID(kind, parent string) string {
	b := sha256.Sum256([]byte("ygg.worktree." + kind + ".presentation.v1\x00" + parent))
	b[6], b[8] = b[6]&0x0f|0x80, b[8]&0x3f|0x80
	s := fmt.Sprintf("%x", b[:16])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func inspectionHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

type inspectionRetryParams struct {
	Version                int    `json:"version"`
	Stage                  string `json:"stage"`
	ParentOperationID      string `json:"parent_operation_id"`
	ParentIntentDigest     string `json:"parent_intent_digest"`
	ParentPlanDigest       string `json:"parent_plan_digest"`
	ExpectedParentRevision uint64 `json:"expected_parent_revision"`
	ParentIdentityDigest   string `json:"parent_identity_digest"`
	ParentReceiptDigest    string `json:"parent_receipt_digest"`
	ReviewScopeDigest      string `json:"review_scope_digest"`
	RegistryID             string `json:"registry_id"`
	CheckoutID             string `json:"checkout_id"`
	CheckoutRef            string `json:"checkout_ref"`
	ConsentDigest          string `json:"consent_digest"`
}

// Native decoding owns private persistence proofs. This boundary validates the
// recorded facts and provenance it projects, without granting proof authority.
func validInspectedReceipt(r worktree.Receipt, repo string) bool {
	uuid := worktreebackend.ValidInspectionOperationID
	p := r.Plan
	if r.Version != worktree.Version || p.Version != worktree.Version || !uuid(r.OperationID) || !uuid(r.NamespaceID) || r.RepoID != repo || r.Revision == 0 || !uuid(r.OwnerEpoch) ||
		p.OperationID != r.OperationID || p.RepoID != r.RepoID || p.Action != r.Intent.Action || p.SourceDir != r.Intent.SourceDir || !path(r.Intent.SourceDir) || !path(r.Intent.DataRoot) || !path(r.Intent.StateRoot) ||
		!path(p.Path) || p.ParentPath != filepath.Dir(p.Path) || !token(p.ParentIdentity, 256) || !token(p.InventoryRevision, 256) || !inspectionHash(r.IntentDigest) || p.OriginalIntentDigest != r.IntentDigest || !inspectionHash(p.Digest) || len(p.Evidence) != 0 ||
		!text(p.Branch, worktree.MaxPathBytes, false) || !text(p.BaseCommit, 64, false) || !text(p.CheckoutRef, 256, false) || !validWarnings(p.Warnings) ||
		len(p.BaseCommit) != 40 && len(p.BaseCommit) != 64 ||
		!text(r.CheckoutID, 128, false) || !text(r.CheckoutRef, 256, false) || r.ErrorCode != "" && !readErrorCode(r.ErrorCode) ||
		!slices.Contains([]string{"prepared", "applying", "uncertain", "complete"}, r.Status) || r.WorkerEpoch != "" && !uuid(r.WorkerEpoch) || len(r.Intent.Params) > worktree.MaxRequestBytes ||
		r.Phases.Setup.State != "not_requested" || !slices.Contains([]string{"not_attempted", "succeeded", "failed", "unknown"}, r.Phases.Git.State) ||
		!slices.Contains([]string{"not_attempted", "succeeded", "failed", "unknown", "unconfigured", "already_attached"}, r.Phases.Attachment.State) {
		return false
	}
	for _, c := range p.BaseCommit {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	if r.CheckoutID != "" && (!uuid(r.CheckoutID) || r.CheckoutID != r.ProposedCheckoutID || !uuid(r.RegistryID) || !token(r.CheckoutRef, 256)) || r.CheckoutID == "" && r.CheckoutRef != "" {
		return false
	}
	if r.RegistryID != "" && !uuid(r.RegistryID) || r.ProposedCheckoutID != "" && !uuid(r.ProposedCheckoutID) ||
		r.SettledCreate != nil && (r.Intent.Action != "create" || r.SettledCreate.Version != 1) ||
		r.LeftoverRecovery != nil && (r.Intent.Action != "create" || r.LeftoverRecovery.Version != 1) ||
		r.Removal != nil && (r.Intent.Action != "remove" || r.Removal.Version != 1) {
		return false
	}
	if r.PreparedAbandonment != nil || r.ErrorCode == "operation_abandoned_before_effect" {
		proof := r.PreparedAbandonment
		if proof == nil || r.Status != "complete" || r.ErrorCode != "operation_abandoned_before_effect" ||
			r.WorkerEpoch != "" || r.PendingPhase != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.AttachmentEffects != nil ||
			r.Phases.Git.State != "not_attempted" || r.Phases.Attachment.State != "not_attempted" || r.Phases.Presentation.State != "not_attempted" {
			return false
		}
		v := proof.Review
		if v.Version != 1 || v.Mode != "abandon_unstarted" || v.Reason != "operator_request" || !slices.Contains([]string{"create", "remove", "attachment_retry"}, v.Kind) ||
			v.Kind != r.Intent.Action || v.NamespaceID != r.NamespaceID || v.RepoID != r.RepoID || !inspectionHash(v.RepoID) || v.OperationID != r.OperationID || v.OriginalIntentDigest != r.IntentDigest ||
			!uuid(v.AttemptID) || v.AttemptID == r.OperationID || v.ExpectedRevision == 0 || v.ExpectedRevision == ^uint64(0) ||
			proof.AppliedRevision != v.ExpectedRevision+1 || proof.AppliedRevision > r.Revision || !uuid(proof.PublishingEpoch) ||
			!inspectionHash(v.ReceiptIdentityDigest) || !inspectionHash(v.ReceiptDigest) || !inspectionHash(v.ScopeDigest) ||
			(v.Kind == "remove") != (r.Removal != nil) {
			return false
		}
		data, err := json.Marshal(proof)
		if err != nil || len(data)+len(`,"prepared_abandonment":`) > 1536 {
			return false
		}
		data, err = json.Marshal(v)
		if err != nil {
			return false
		}
		data, err = json.Marshal([]string{"ygg.worktree.abandon-unstarted.v1", string(data)})
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != proof.IntentDigest {
			return false
		}
		// Validate the unstarted kind bindings, but project the terminal receipt
		// unchanged. The proof never supplies worker or effect evidence.
		base := r
		base.PreparedAbandonment, base.Status, base.ErrorCode = nil, "prepared", ""
		return validInspectedReceipt(base, repo)
	}
	active := r.Status == "applying" || r.Status == "uncertain"
	if active && !uuid(r.WorkerEpoch) || !active && r.PendingPhase != "" {
		return false
	}
	if r.Phases.Git.State != "not_attempted" && !uuid(r.WorkerEpoch) {
		return false
	}
	if r.Intent.Action == "hosted_open" {
		var h inspectionHostParams
		if strictjson.Decode(r.Intent.Params, &h) != nil || h.Version != 1 || !uuid(h.ParentOperationID) || h.ParentOperationID == r.OperationID || !uuid(h.RegistryID) || !uuid(h.CheckoutID) || !token(h.CheckoutRef, 256) || h.CheckoutRef != p.CheckoutRef ||
			!inspectionHash(h.ParentIntentDigest) || !inspectionHash(h.ParentPlanDigest) || !inspectionHash(h.ConsentDigest) || !slices.Contains([]string{"create", "reuse"}, h.Mode) ||
			r.HostedOpen == nil || r.HostedOpen.Version != 1 || r.HostedOpen.ParentRevision == 0 || r.ExistingRegistration != nil || r.Removal != nil || r.PreparedAbandonment != nil || r.LatestReconciliation != nil ||
			r.CheckoutID != "" || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.Phases.Git.State != "not_attempted" || r.Phases.Attachment.State != "not_attempted" {
			return false
		}
		destination := r.HostedOpen.Profile.Destination
		if strictjson.Decode(h.Destination, &destination) != nil || !token(destination.AdapterID, 128) || !token(destination.EndpointID, 128) || !token(destination.HostInstance, 128) ||
			destination != r.HostedOpen.Profile.Destination || r.HostedOpen.Profile.Version != 1 ||
			r.HostedOpen.Result != nil && r.HostedOpen.Result.Version != 1 ||
			h.RetryOfOperationID != "" && (!uuid(h.RetryOfOperationID) || h.RetryOfOperationID == r.OperationID || !inspectionHash(h.RetryOfDigest)) ||
			h.SourceHostedOperationID != "" && (!uuid(h.SourceHostedOperationID) || h.SourceHostedOperationID == r.OperationID) ||
			h.ReadyRetryOperationID != "" && (!uuid(h.ReadyRetryOperationID) || !inspectionHash(h.ReadyRetryDigest)) {
			return false
		}
		if h.RetryOfOperationID == "" && h.RetryOfDigest != "" || h.ReadyRetryOperationID == "" && h.ReadyRetryDigest != "" ||
			h.ParentKind != "" && h.ParentKind != "register_existing" || h.RegistrationOrigin != "" && (h.ParentKind != "register_existing" || h.RegistrationOrigin != h.ParentOperationID || h.CreateOrigin != nil || h.Public != nil) ||
			h.CreateOrigin != nil && (h.CreateOrigin.Version != 1 || h.CreateOrigin.CreateOperationID != h.ParentOperationID || h.CreateOrigin.StageOperationID != inspectionStageID("create", h.ParentOperationID) || !uuid(h.CreateOrigin.AdmissionOperationID) || h.CreateOrigin.AdmissionOperationID == h.ParentOperationID || h.Public != nil || h.Mode != "create") {
			return false
		}
		if h.Mode == "reuse" {
			var binding struct {
				Destination struct {
					AdapterID    string `json:"adapter_id"`
					EndpointID   string `json:"endpoint_id"`
					HostInstance string `json:"host_instance"`
				} `json:"destination"`
				AssociationRevision string `json:"association_revision"`
				References          struct {
					Workspace         string `json:"workspace,omitempty"`
					Tab               string `json:"tab,omitempty"`
					Pane              string `json:"pane,omitempty"`
					Terminal          string `json:"terminal,omitempty"`
					RuntimeGeneration string `json:"runtime_generation,omitempty"`
				} `json:"references"`
			}
			if !uuid(h.SourceHostedOperationID) || strictjson.Decode(h.ExpectedBinding, &binding) != nil || !token(binding.AssociationRevision, 128) ||
				binding.Destination.AdapterID != destination.AdapterID || binding.Destination.EndpointID != destination.EndpointID || binding.Destination.HostInstance != destination.HostInstance {
				return false
			}
		} else if h.SourceHostedOperationID != "" || len(h.ExpectedBinding) != 0 {
			return false
		}
		if h.Public != nil {
			v := h.Public.Params.Presentation
			if h.Public.Action != "open" || v == nil || h.RetryOfOperationID != "" || v.AdapterID != destination.AdapterID || v.EndpointID != destination.EndpointID || v.HostInstance != destination.HostInstance || v.Mode != h.Mode || v.ReuseSourceOperationID != h.SourceHostedOperationID || v.ReadyRetryOperationID != h.ReadyRetryOperationID {
				return false
			}
			choices := h.Public.Params
			selectors := 0
			for _, s := range []string{choices.CheckoutID, choices.Path, choices.Branch} {
				if s != "" {
					selectors++
				}
			}
			if selectors != 1 || choices.CheckoutID != "" && choices.CheckoutID != h.CheckoutID || choices.Path != "" && choices.Path != p.Path || choices.Branch != "" && choices.Branch != p.Branch {
				return false
			}
		}
		if result := r.HostedOpen.Result; result != nil {
			call := result.Call
			if call.Version != 1 || call.NamespaceID != r.NamespaceID || call.RepoID != r.RepoID || call.OperationID != r.OperationID || call.CheckoutID != h.CheckoutID || call.CheckoutRef != h.CheckoutRef ||
				call.Destination != destination || call.IntentDigest != r.IntentDigest || call.RootIdentityDigest != r.HostedOpen.RootIdentityDigest {
				return false
			}
		}
		switch r.Status {
		case "prepared":
			return r.PendingPhase == "" && r.WorkerEpoch == "" && r.ErrorCode == "" && r.Phases.Presentation.State == "not_attempted" && r.HostedOpen.Result == nil
		case "applying", "uncertain":
			return r.PendingPhase == "presentation" && r.Phases.Presentation.State == "unknown" && (r.Status != "applying" || r.ErrorCode == "" && r.HostedOpen.Result == nil)
		case "complete":
			return uuid(r.WorkerEpoch) && r.HostedOpen.Result != nil && r.HostedOpen.Result.Outcome == r.Phases.Presentation.State && (r.Phases.Presentation.State == "succeeded" && r.ErrorCode == "" || r.Phases.Presentation.State == "failed" && r.ErrorCode == "host_failed")
		}
		return false
	}
	if r.HostedOpen != nil || r.Phases.Presentation.State != "not_attempted" {
		return false
	}
	switch r.Intent.Action {
	case "register_existing":
		var v struct {
			Version            int                 `json:"version"`
			OriginalOpen       worktree.OpenParams `json:"original_open"`
			ProposedCheckoutID string              `json:"proposed_checkout_id"`
		}
		return strictjson.Decode(r.Intent.Params, &v) == nil && v.Version == 1 && uuid(v.ProposedCheckoutID) && v.ProposedCheckoutID == r.ProposedCheckoutID && uuid(r.RegistryID) &&
			v.OriginalOpen.CheckoutID == "" && (v.OriginalOpen.Path == "") != (v.OriginalOpen.Branch == "") &&
			(v.OriginalOpen.Path == "" || v.OriginalOpen.Path == p.Path) && (v.OriginalOpen.Branch == "" || v.OriginalOpen.Branch == p.Branch) &&
			v.OriginalOpen.Presentation != nil && v.OriginalOpen.Presentation.Mode == "create" && v.OriginalOpen.Presentation.ReuseSourceOperationID == "" && v.OriginalOpen.Presentation.ReadyRetryOperationID == "" &&
			r.ExistingRegistration != nil && r.ExistingRegistration.Version == 1 && r.Phases.Git.State == "not_attempted" && r.Phases.Attachment.State == "not_attempted" && r.PendingPhase == "" && r.WorkerEpoch == "" && r.ErrorCode == "" &&
			r.AttachmentConsent == nil && r.AttachmentEffects == nil && r.PreparedAbandonment == nil && r.LatestReconciliation == nil &&
			p.BranchMode == "" && p.Mode == "" && !p.Force && p.QuiescenceAck == nil &&
			(r.Status == "prepared" && r.CheckoutID == "" || r.Status == "complete" && r.CheckoutID == v.ProposedCheckoutID && r.CheckoutRef == p.CheckoutRef)
	case "attachment_retry":
		var v inspectionRetryParams
		if strictjson.Decode(r.Intent.Params, &v) != nil || v.Version != 1 || v.Stage != "attachment" || !uuid(v.ParentOperationID) || v.ParentOperationID == r.OperationID || v.ExpectedParentRevision == 0 ||
			!uuid(v.RegistryID) || !uuid(v.CheckoutID) || !token(v.CheckoutRef, 256) || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" ||
			r.Phases.Git.State != "not_attempted" || r.ExistingRegistration != nil || r.Removal != nil || r.LatestReconciliation != nil || p.CheckoutRef != "" || p.Mode != "" || p.Force || p.QuiescenceAck != nil {
			return false
		}
		for _, hash := range []string{v.ParentIntentDigest, v.ParentPlanDigest, v.ParentIdentityDigest, v.ParentReceiptDigest, v.ReviewScopeDigest, v.ConsentDigest} {
			if !inspectionHash(hash) {
				return false
			}
		}
		if r.Status == "prepared" {
			return r.Phases.Attachment.State == "not_attempted" && r.WorkerEpoch == "" && r.ErrorCode == ""
		}
		if !uuid(r.WorkerEpoch) {
			return false
		}
		if active {
			return r.PendingPhase == "attachment" && r.Phases.Attachment.State == "unknown"
		}
		return slices.Contains([]string{"succeeded", "already_attached", "failed"}, r.Phases.Attachment.State)
	case "create":
		var v worktree.CreateParams
		if strictjson.Decode(r.Intent.Params, &v) != nil || v.Branch != "" && v.Branch != p.Branch || v.Branch == "" && p.Branch != "worktree/"+strings.ReplaceAll(r.OperationID, "-", "") || v.BranchMode != p.BranchMode || !slices.Contains([]string{"new", "existing"}, v.BranchMode) || p.Mode != "" || p.Force || p.QuiescenceAck != nil || r.ExistingRegistration != nil ||
			v.Presentation != nil && (v.Presentation.Mode != "create" || v.Presentation.ReuseSourceOperationID != "" || v.Presentation.ReadyRetryOperationID != "" || !token(v.Presentation.AdapterID, 128) || !token(v.Presentation.EndpointID, 128) || !token(v.Presentation.HostInstance, 128)) {
			return false
		}
	case "remove":
		var v worktree.RemoveParams
		if strictjson.Decode(r.Intent.Params, &v) != nil || v.CheckoutRef != p.CheckoutRef || v.Force != p.Force || v.Mode != p.Mode || !reflect.DeepEqual(v.QuiescenceAck, p.QuiescenceAck) || r.Phases.Attachment.State != "not_attempted" || r.ExistingRegistration != nil ||
			!slices.Contains([]string{"operator_quiescent", "recover_leftover"}, v.Mode) || v.QuiescenceAck == nil || !v.QuiescenceAck.Confirmed || v.QuiescenceAck.CheckoutRef != p.CheckoutRef || v.CheckoutID != "" && !uuid(v.CheckoutID) ||
			v.Path != "" && (!text(v.Path, worktree.MaxPathBytes, true) || !filepath.IsAbs(v.Path) || filepath.Clean(v.Path) != p.Path) {
			return false
		}
		if e := r.Removal; e != nil {
			if !uuid(e.CheckoutID) || v.CheckoutID != "" && v.CheckoutID != e.CheckoutID ||
				v.Mode == "operator_quiescent" && v.OriginOperationID != "" || v.Mode == "recover_leftover" && (!uuid(e.CreationOperationID) || v.OriginOperationID != e.CreationOperationID) {
				return false
			}
		}
	default:
		// Unknown internal action schemas must not be silently downgraded.
		return false
	}
	if r.Phases.Attachment.State != "not_attempted" && r.Phases.Git.State != "succeeded" {
		return false
	}
	if active {
		return r.PendingPhase == "git" && r.Phases.Git.State == "unknown" || r.PendingPhase == "attachment" && r.Phases.Attachment.State == "unknown"
	}
	if r.Status == "prepared" {
		return r.Phases.Attachment.State == "not_attempted" && (r.Phases.Git.State == "not_attempted" || r.Intent.Action == "create" && r.Phases.Git.State == "succeeded")
	}
	return r.Phases.Git.State != "not_attempted" && r.Phases.Git.State != "unknown" && r.Phases.Attachment.State != "unknown" &&
		(r.Intent.Action != "create" || r.Phases.Git.State != "succeeded" || r.Phases.Attachment.State != "not_attempted") && uuid(r.WorkerEpoch)
}
