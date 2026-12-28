package gitui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

var _ worktreebackend.Lifecycle = (*Backend)(nil)
var _ worktreebackend.OutcomeReporter = (*Backend)(nil)

// Only this capability owns the complete native evidence. Display copies cannot
// change intent, and consumption is serialized with session admission by owner.mu.
type review struct {
	owner   *Backend
	plan    worktree.Plan
	summary worktreebackend.ReviewSummary
	used    bool
}

func (r *review) Summary() worktreebackend.ReviewSummary {
	if r == nil {
		return worktreebackend.ReviewSummary{}
	}
	return worktreebackend.CloneReviewSummary(r.summary)
}

func (b *Backend) Outcomes() []worktreebackend.Outcome {
	b.mu.Lock()
	defer b.mu.Unlock()
	result := make([]worktreebackend.Outcome, len(b.outcomes))
	for i, o := range b.outcomes {
		result[i] = worktreebackend.CloneOutcome(o)
	}
	return result
}

// Unlike the read helper, a valid reply remains evidence after cancellation.
// A panic or invalid reply after dispatch cannot establish absence of effects.
func (b *Backend) lifecycleRequest(ctx context.Context, req worktree.Request) (r worktree.Response, err error) {
	defer func() {
		if recover() != nil {
			r = worktree.Response{}
			err = errors.New("native lifecycle handler failed; outcome unconfirmed")
		}
	}()
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if b.engine == nil {
		return r, errors.New("native lifecycle engine unavailable")
	}
	limit := &byteLimit{remaining: worktree.MaxRequestBytes + 1}
	if err := json.NewEncoder(limit).Encode(req); err != nil {
		return r, errors.New("native lifecycle request exceeds bound")
	}
	r = b.engine.Handle(ctx, req)
	limit = &byteLimit{remaining: worktree.MaxResponseBytes}
	if err := json.NewEncoder(limit).Encode(r); err != nil {
		return worktree.Response{}, errors.New("native lifecycle response exceeds bound")
	}
	if r.Contract != worktree.Contract || r.Version != worktree.Version || r.RequestID != req.RequestID ||
		r.OperationID == nil || *r.OperationID != req.OperationID || r.AttemptID != nil ||
		r.Repository != nil || r.Page != nil || r.Capabilities != nil || r.PresentationReceipt != nil || r.RecoveryOriginReceipt != nil {
		return worktree.Response{}, errors.New("invalid native lifecycle correlation or envelope")
	}
	return r, nil
}

func (b *Backend) lifecycleSource(ctx context.Context, s worktreebackend.Source, action string) error {
	if !path(s.SourceDir) || !path(s.CommonDir) || !token(s.RepoID, 128) || !token(s.Reference, 256) {
		return errors.New("invalid native source identity")
	}
	budget := &byteLimit{remaining: maxInventoryBytes}
	r, err := b.request(ctx, "capabilities", "", struct{}{}, budget)
	if err != nil {
		return err
	}
	if r.Repository != nil || r.Page != nil || r.Checkout != nil || r.Capabilities == nil || !slices.Contains(r.Capabilities.PreviewActions, action) || !slices.Contains(r.Capabilities.ApplyActions, action) ||
		r.Capabilities.Limits["request_bytes"] <= 0 || r.Capabilities.Limits["request_bytes"] > worktree.MaxRequestBytes ||
		r.Capabilities.Limits["mutation_budget_ms"] <= 0 || r.Capabilities.Limits["mutation_budget_ms"] > 120000 {
		return errors.New("native reviewed lifecycle capability unavailable")
	}
	inv, err := b.list(ctx, s.SourceDir)
	if err != nil {
		return err
	}
	if inv.SourceDir != s.SourceDir || inv.RepoID != s.RepoID || inv.CommonDir != s.CommonDir {
		return errors.New("native source repository changed")
	}
	for _, c := range inv.Checkouts {
		if c.Path == s.SourceDir && c.Reference == s.Reference && c.Available && !c.Bare && !c.Prunable {
			return nil
		}
	}
	return errors.New("native physical source reference changed")
}

func (b *Backend) PrepareCreate(parent context.Context, s worktreebackend.Source, options worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	if (options.Mode != worktreebackend.BranchNew && options.Mode != worktreebackend.BranchExisting) ||
		!text(options.Branch, worktree.MaxPathBytes, true) || !text(options.Base, worktree.MaxPathBytes, false) ||
		options.Mode == worktreebackend.BranchExisting && options.Base != "" || options.Path != "" && (!text(options.Path, worktree.MaxPathBytes, true) || !filepath.IsAbs(options.Path)) {
		return worktreebackend.Preparation{}, errors.New("native create requires a new/existing local branch, optional new-branch base and optional absolute path")
	}
	if err := b.lifecycleSource(ctx, s, "create"); err != nil {
		return worktreebackend.Preparation{}, err
	}
	params := worktree.CreateParams{BranchMode: string(options.Mode), Branch: options.Branch, Base: options.Base, Path: options.Path}
	return b.prepareLifecycle(ctx, s, "create", params, "", "")
}

func (b *Backend) PrepareRemove(parent context.Context, selection worktreebackend.Selection, options worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	c := selection.Checkout
	if !validCheckout(c) || c.ID == nil || !token(c.Reference, 256) || c.Main || c.Path == selection.SourceDir || c.Locked || c.Bare || c.Prunable || !c.Available ||
		!options.Quiescent || options.Force && !options.ForceLoss {
		return worktreebackend.Preparation{}, errors.New("native removal requires an available registered non-main/non-current unlocked target, target quiescence and separate force-loss acknowledgement")
	}
	s := worktreebackend.Source{SourceDir: selection.SourceDir, RepoID: selection.RepoID, CommonDir: selection.CommonDir, Reference: selection.SourceReference}
	if err := b.lifecycleSource(ctx, s, "remove"); err != nil {
		return worktreebackend.Preparation{}, err
	}
	fresh, err := b.ResolveSwitch(ctx, selection)
	if err != nil {
		return worktreebackend.Preparation{}, err
	}
	if fresh.ID == nil || *fresh.ID != *c.ID || fresh.Reference != c.Reference || fresh.Main || fresh.Locked || fresh.Path == s.SourceDir {
		return worktreebackend.Preparation{}, errors.New("native removal target changed")
	}
	params := worktree.RemoveParams{CheckoutID: *c.ID, CheckoutRef: c.Reference, Force: options.Force, Mode: "operator_quiescent", QuiescenceAck: &worktree.QuiescenceAck{CheckoutRef: c.Reference, Confirmed: true}}
	return b.prepareLifecycle(ctx, s, "remove", params, *c.ID, c.Path)
}

func equalJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func (b *Backend) prepareLifecycle(ctx context.Context, source worktreebackend.Source, action string, params any, checkoutID, targetPath string) (worktreebackend.Preparation, error) {
	var result worktreebackend.Preparation
	id, err := worktree.NewOperationID()
	if err != nil {
		return result, err
	}
	data, err := json.Marshal(params)
	if err != nil {
		return result, err
	}
	req := worktree.Request{Version: worktree.Version, RequestID: fmt.Sprintf("git-ui-%d", b.sequence.Add(1)), Action: action, SourceDir: source.SourceDir, OperationID: id, Params: data}
	r, err := b.lifecycleRequest(ctx, req)
	if err != nil {
		return result, err
	}
	operation := worktreebackend.Operation{Source: source, OperationID: id}
	if r.Disposition != "preview" {
		o, err := nativeEnd(req, operation, r)
		if err != nil {
			return result, err
		}
		if r.Disposition != "refused" && !r.Historical {
			return result, errors.New("non-historical lifecycle preparation returned an execution result")
		}
		result.Outcome = &o
		return result, nil
	}
	previewPhases := worktree.Phases{Git: worktree.Phase{State: "not_attempted"}, Attachment: worktree.Phase{State: "not_attempted"}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}
	if r.Plan == nil || r.Phases == nil || *r.Phases != previewPhases || r.Checkout != nil || r.Error != nil || r.Historical || r.Receipt != nil || r.OwnerEpoch != nil || len(r.NextActions) != 0 {
		return result, errors.New("invalid native preview shape")
	}
	encoded, err := json.Marshal(r.Plan)
	if err != nil {
		return result, err
	}
	plan, err := worktree.DecodeSavedPlan(bytes.NewReader(encoded))
	if err != nil {
		return result, errors.New("invalid complete native public plan")
	}
	saved, err := worktree.SavedPlanRequest(plan, id, req.RequestID)
	if err != nil || saved.Action != action || saved.SourceDir != source.SourceDir || saved.AttemptID != "" || plan.RepoID != source.RepoID || !path(plan.Path) || !token(plan.InventoryRevision, 256) || !equalJSON(saved.Params, req.Params) {
		return result, errors.New("native preview changed original intent or source")
	}
	if action == "create" {
		p := params.(worktree.CreateParams)
		if plan.BranchMode != p.BranchMode || plan.Branch != p.Branch || !token(plan.BaseCommit, 64) || plan.Force || plan.Mode != "" || plan.QuiescenceAck != nil {
			return result, errors.New("native create preview changed choices")
		}
		for _, root := range b.protectedUIRoots {
			if overlaps(root, plan.Path) {
				return result, errors.New("native checkout path overlaps protected Git UI roots")
			}
		}
	} else {
		p := params.(worktree.RemoveParams)
		if plan.Path != targetPath || plan.CheckoutRef != p.CheckoutRef || plan.Force != p.Force || plan.Mode != p.Mode || !reflect.DeepEqual(plan.QuiescenceAck, p.QuiescenceAck) {
			return result, errors.New("native remove preview changed acknowledgement or target")
		}
	}
	if !validWarnings(plan.Warnings) {
		return result, errors.New("invalid native preview warnings")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	summary := worktreebackend.ReviewSummary{Operation: operation, Action: action, Path: plan.Path, BranchMode: worktreebackend.BranchMode(plan.BranchMode), Branch: plan.Branch, BaseCommit: plan.BaseCommit, CheckoutID: checkoutID, CheckoutRef: plan.CheckoutRef, Force: plan.Force, Quiescent: plan.QuiescenceAck != nil && plan.QuiescenceAck.Confirmed, Warnings: append([]string(nil), plan.Warnings...)}
	result.Review = &review{owner: b, plan: plan, summary: summary}
	return result, nil
}

func (b *Backend) Apply(parent context.Context, capability worktreebackend.Review) (worktreebackend.Outcome, error) {
	if r, ok := capability.(*settingsReview); ok {
		return b.applySettings(parent, r)
	}
	if r, ok := capability.(*initializeReview); ok {
		return b.applyInitialize(parent, r)
	}
	if r, ok := capability.(*trackReview); ok {
		return b.applyTrack(parent, r)
	}
	if r, ok := capability.(*attachReview); ok {
		return b.applyAttach(parent, r)
	}
	b.mu.Lock()
	r, ok := capability.(*review)
	if !ok || r == nil || r.owner != b || r.used || (r.plan.Action != "create" && r.plan.Action != "remove") || r.summary.Action != r.plan.Action {
		b.mu.Unlock()
		return worktreebackend.Outcome{}, errors.New("foreign, invalid or consumed native review")
	}
	if b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes {
		b.mu.Unlock()
		return worktreebackend.Outcome{}, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	r.used, b.applying = true, true
	b.generation++
	b.mu.Unlock()
	o := worktreebackend.Outcome{Operation: r.summary.Operation, Action: r.summary.Action, Disposition: "unknown", Unconfirmed: true, ExitCode: 1, Diagnostic: "Native outcome unconfirmed; no automatic retry. Inspect the original operation."}
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	req, err := worktree.SavedPlanRequest(r.plan, r.plan.OperationID, fmt.Sprintf("git-ui-%d", b.sequence.Add(1)))
	if err == nil {
		var reply worktree.Response
		reply, err = b.lifecycleRequest(ctx, req)
		if err == nil {
			var native worktreebackend.Outcome
			native, err = nativeEnd(req, r.summary.Operation, reply)
			if err == nil {
				o = native
			}
		}
	}
	if err != nil {
		o.Diagnostic = "Native outcome unconfirmed: " + err.Error() + "; inspect the original operation. No automatic retry."
	}
	b.mu.Lock()
	b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(o))
	b.applying = false
	b.mu.Unlock()
	return worktreebackend.CloneOutcome(o), err
}

func validWarnings(warnings []string) bool {
	if len(warnings) > 128 {
		return false
	}
	for _, warning := range warnings {
		if !text(warning, 4096, true) {
			return false
		}
	}
	return true
}

func phases(p worktree.Phases) worktreebackend.Phases {
	return worktreebackend.Phases{Git: p.Git.State, Attachment: p.Attachment.State, Setup: p.Setup.State, Presentation: p.Presentation.State}
}

func validPhases(p worktree.Phases) bool {
	return slices.Contains([]string{"not_attempted", "succeeded", "failed", "unknown"}, p.Git.State) &&
		slices.Contains([]string{"not_attempted", "succeeded", "failed", "unknown", "unconfigured", "already_attached"}, p.Attachment.State) &&
		p.Setup.State == "not_requested" && p.Presentation.State == "not_attempted"
}

// Project only allowlisted receipt fields. Private consent, native evidence and
// storage paths never cross the neutral bridge or terminal reporting surface.
func nativeEnd(req worktree.Request, operation worktreebackend.Operation, r worktree.Response) (worktreebackend.Outcome, error) {
	bad := func() (worktreebackend.Outcome, error) {
		return worktreebackend.Outcome{}, errors.New("invalid native lifecycle result")
	}
	if !slices.Contains([]string{"succeeded", "refused", "partial", "unknown"}, r.Disposition) ||
		r.Error != nil && (!readErrorCode(r.Error.Code) || !text(r.Error.Message, 2048, true)) ||
		r.Disposition == "succeeded" && r.Error != nil || r.Disposition != "succeeded" && r.Error == nil ||
		r.Phases != nil && !validPhases(*r.Phases) {
		return bad()
	}
	if r.Plan != nil && (r.Plan.Action != req.Action || r.Plan.OperationID != req.OperationID || r.Plan.SourceDir != req.SourceDir || r.Plan.RepoID != operation.Source.RepoID) {
		return bad()
	}
	if r.Receipt == nil {
		if r.Disposition != "refused" || r.Historical || r.OwnerEpoch != nil || r.Plan != nil || r.Phases != nil || r.Checkout != nil || len(r.NextActions) != 0 {
			return bad()
		}
	} else {
		rc := r.Receipt
		if rc.Version != worktree.Version || rc.Plan.Version != worktree.Version || rc.OperationID != req.OperationID || rc.RepoID != operation.Source.RepoID || rc.Intent.Action != req.Action || rc.Intent.SourceDir != req.SourceDir || !equalJSON(rc.Intent.Params, req.Params) ||
			rc.Plan.OperationID != req.OperationID || rc.Plan.Action != req.Action || rc.Plan.SourceDir != req.SourceDir || rc.Plan.RepoID != operation.Source.RepoID ||
			rc.Revision == 0 || !slices.Contains([]string{"prepared", "applying", "uncertain", "complete"}, rc.Status) || !path(rc.Plan.Path) || !validPhases(rc.Phases) ||
			r.Phases == nil || *r.Phases != rc.Phases || r.OwnerEpoch == nil || *r.OwnerEpoch != rc.OwnerEpoch || !token(rc.OwnerEpoch, 128) ||
			!text(rc.Plan.Branch, worktree.MaxPathBytes, false) || !text(rc.Plan.BaseCommit, 64, false) || !text(rc.CheckoutID, 128, false) || !text(rc.CheckoutRef, 256, false) || !text(rc.ErrorCode, 64, false) || !text(rc.PendingPhase, 64, false) || !validWarnings(rc.Plan.Warnings) {
			return bad()
		}
		// A success envelope must agree with completed action evidence. Do not
		// invert this rule for unknown: publication/owner-close errors can retain
		// completed successful phases without establishing a successful outcome.
		if r.Disposition == "succeeded" {
			attachmentOK := req.Action == "create" && slices.Contains([]string{"succeeded", "unconfigured", "already_attached"}, rc.Phases.Attachment.State) ||
				req.Action == "remove" && rc.Phases.Attachment.State == "not_attempted"
			if rc.Status != "complete" || rc.PendingPhase != "" || rc.ErrorCode != "" || rc.Phases.Git.State != "succeeded" || !attachmentOK {
				return bad()
			}
		}
		if r.Plan != nil && !reflect.DeepEqual(*r.Plan, rc.Plan) {
			return bad()
		}
		for _, next := range r.NextActions {
			if next.Action != "operation.inspect" || next.OperationID != req.OperationID {
				return bad()
			}
		}
		if c := r.Checkout; c != nil {
			if req.Action != "create" || (r.Disposition != "succeeded" && r.Disposition != "unknown") || !validCheckout(checkout(*c)) || c.Path != rc.Plan.Path || c.Branch != rc.Plan.Branch || c.Head != rc.Plan.BaseCommit || c.CheckoutID == nil || *c.CheckoutID != rc.CheckoutID || c.CheckoutRef != rc.CheckoutRef {
				return bad()
			}
		}
	}
	o := worktreebackend.Outcome{Operation: operation, Action: req.Action, Disposition: r.Disposition, Historical: r.Historical, Native: true, ExitCode: worktree.ExitCode(r)}
	if r.Error != nil {
		o.Error = &worktreebackend.NativeError{Code: r.Error.Code, Message: r.Error.Message}
	}
	if r.Phases != nil {
		p := phases(*r.Phases)
		o.Phases = &p
	}
	if rc := r.Receipt; rc != nil {
		o.Receipt = &worktreebackend.ReceiptSummary{OperationID: rc.OperationID, Action: rc.Intent.Action, Revision: rc.Revision, Status: rc.Status, PendingPhase: rc.PendingPhase, Phases: phases(rc.Phases), ErrorCode: rc.ErrorCode, Path: rc.Plan.Path, Branch: rc.Plan.Branch, BaseCommit: rc.Plan.BaseCommit, CheckoutID: rc.CheckoutID, CheckoutRef: rc.CheckoutRef}
		if req.Action == "remove" {
			var p worktree.RemoveParams
			if json.Unmarshal(req.Params, &p) != nil {
				return bad()
			}
			o.Receipt.CheckoutID, o.Receipt.CheckoutRef = p.CheckoutID, rc.Plan.CheckoutRef
		}
		o.Warnings = append([]string(nil), rc.Plan.Warnings...)
	}
	return o, nil
}
