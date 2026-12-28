package gitui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

type nativeAttachmentService interface {
	PrepareCheckoutAttach(context.Context, worktree.DetailsSelection) (*worktree.CheckoutAttachPlan, error)
	ApplyCheckoutAttach(context.Context, *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error)
}

type attachReview struct {
	owner   *Backend
	service nativeAttachmentService
	plan    *worktree.CheckoutAttachPlan
	native  worktree.CheckoutAttachSummary
	summary worktreebackend.ReviewSummary
	used    bool // serialized by owner.mu, shared with create/remove Apply
}

func (r *attachReview) Summary() worktreebackend.ReviewSummary {
	if r == nil {
		return worktreebackend.ReviewSummary{}
	}
	return worktreebackend.CloneReviewSummary(r.summary)
}

var _ worktreebackend.AttachmentPreparer = (*Backend)(nil)

func nativeAttachSelection(s worktreebackend.Selection) worktree.DetailsSelection {
	var id *string
	if s.Checkout.ID != nil {
		value := *s.Checkout.ID
		id = &value
	}
	return worktree.DetailsSelection{
		SourceDir: s.SourceDir, RepositoryID: s.RepoID, CommonDir: s.CommonDir, SourceReference: s.SourceReference,
		Path: s.Checkout.Path, CheckoutRef: s.Checkout.Reference, CheckoutID: id,
	}
}

func (b *Backend) PrepareAttach(parent context.Context, selection worktreebackend.Selection) (result worktreebackend.Preparation, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			result = worktreebackend.Preparation{}
			resultErr = errors.New("native Attach preview unavailable; no attachment was admitted")
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	c := selection.Checkout
	if !path(selection.SourceDir) || !path(selection.CommonDir) || !token(selection.RepoID, 128) || !token(selection.SourceReference, 256) ||
		!validCheckout(c) || !c.Available || c.Bare || c.Prunable || c.Reference == "" {
		return result, errors.New("Attach requires an exact available source and target worktree")
	}
	service, ok := b.engine.(nativeAttachmentService)
	if !ok {
		return result, errors.New("native reviewed Attach capability unavailable")
	}
	b.mu.Lock()
	busy := b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes
	b.mu.Unlock()
	if busy {
		return result, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	expected := nativeAttachSelection(selection)
	plan, err := service.PrepareCheckoutAttach(ctx, expected)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err != nil {
		if errors.Is(err, worktree.ErrOperationBusy) {
			return result, errors.New("native attachment preview is busy; no attachment was admitted")
		}
		return result, errors.New("native Attach preview refused; check configured private paths, conflicts, original data/state roots and managed-hook restrictions; no attachment was admitted")
	}
	if plan == nil {
		return result, errors.New("native Attach preview returned no review authority")
	}
	native := plan.Summary()
	if !reflect.DeepEqual(native.Selection, expected) || !path(native.StateRoot) ||
		(native.ExcludeScope != "common" && native.ExcludeScope != "checkout") || native.ExcludeParent && !native.ExcludeChanged ||
		len(native.Paths) > 128 || len(native.Parents) > 1024 {
		return result, errors.New("invalid native attachment review scope")
	}
	if len(native.Paths) == 0 {
		return result, errors.New("no configured private paths to attach; configure paths through the existing private-file workflow first")
	}
	attachment := &worktreebackend.AttachReviewSummary{
		ExcludeChanged: native.ExcludeChanged, ExcludeScope: native.ExcludeScope, ExcludeParent: native.ExcludeParent,
		InitLifecycle: native.InitLifecycle, StateRoot: native.StateRoot,
	}
	seen := make(map[string]bool)
	directory := false
	warnings := []string{"Links share existing live private data; private contents are not copied or frozen.", "This attachment result is session-local, not a durable operation.inspect record."}
	for _, p := range native.Paths {
		if !detailsRelativePath(p.Path) || seen[p.Path] || (p.Kind != "file" && p.Kind != "directory") || (p.State != "linked" && p.State != "missing") {
			return result, errors.New("invalid native attachment mapping summary")
		}
		seen[p.Path] = true
		attachment.Paths = append(attachment.Paths, worktreebackend.AttachPath{Path: p.Path, Kind: p.Kind, State: p.State})
		if p.Kind == "directory" {
			directory = true
		}
	}
	if directory {
		warnings = append(warnings, "A directory link shares its entire live subtree, including future additions, renames and deletions.")
	}
	seen = make(map[string]bool)
	for _, p := range native.Parents {
		if !detailsRelativePath(p) || seen[p] {
			return result, errors.New("invalid native attachment parent summary")
		}
		ancestor := false
		for _, mapping := range native.Paths {
			if mapping.State == "missing" && strings.HasPrefix(mapping.Path, p+"/") {
				ancestor = true
			}
		}
		if !ancestor {
			return result, errors.New("attachment parent is outside reviewed missing mappings")
		}
		seen[p] = true
		attachment.Parents = append(attachment.Parents, p)
	}
	if native.InitLifecycle {
		warnings = append(warnings, "Apply also initializes lifecycle coordination metadata and a Git common-directory owner pin. Metadata may remain if attachment fails; no private store or checkout registration is created.")
	}
	if err := json.NewEncoder(&byteLimit{remaining: worktree.MaxResponseBytes}).Encode(attachment); err != nil {
		return result, errors.New("native attachment display summary exceeds bound")
	}
	id, err := worktree.NewOperationID()
	if err != nil {
		return result, errors.New("cannot allocate a session-local attachment review reference")
	}
	summary := worktreebackend.ReviewSummary{
		Operation:  worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: selection.SourceDir, RepoID: selection.RepoID, CommonDir: selection.CommonDir, Reference: selection.SourceReference}},
		SessionKey: "attach-" + id, Action: "attach", Path: c.Path, CheckoutRef: c.Reference, Warnings: warnings, Attachment: attachment,
	}
	if c.ID != nil {
		summary.CheckoutID = *c.ID
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Review = &attachReview{owner: b, service: service, plan: plan, native: native, summary: summary}
	return result, nil
}

func (b *Backend) applyAttach(parent context.Context, r *attachReview) (out worktreebackend.Outcome, resultErr error) {
	b.mu.Lock()
	if r == nil || r.owner != b || r.used || r.plan == nil || r.service == nil || r.summary.Action != "attach" ||
		r.summary.Attachment == nil || !token(r.summary.SessionKey, 128) || r.summary.Operation.OperationID != "" {
		b.mu.Unlock()
		return out, errors.New("foreign, invalid or consumed native attachment review")
	}
	if b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes {
		b.mu.Unlock()
		return out, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	r.used, b.applying = true, true
	b.generation++
	b.mu.Unlock()
	out = worktreebackend.Outcome{
		Operation: r.summary.Operation, SessionLocal: true, SessionKey: r.summary.SessionKey, TargetPath: r.summary.Path,
		Action: "attach", Disposition: "unknown", Unconfirmed: true, ExitCode: 1,
		Diagnostic: "Session-local attachment outcome unconfirmed. No automatic retry; inspect target links and lifecycle metadata. No durable operation receipt exists.",
	}
	defer func() {
		if recover() != nil {
			resultErr = errors.New("native attachment failed; effects are unconfirmed")
		}
		b.mu.Lock()
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(out))
		b.applying = false
		b.mu.Unlock()
		out = worktreebackend.CloneOutcome(out)
	}()
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	raw, err := r.service.ApplyCheckoutAttach(ctx, r.plan)
	if !validAttachEnd(r.native, raw, err) {
		return out, errors.New("invalid native attachment result; effects are unconfirmed")
	}
	// A validated typed result remains evidence after cancellation. Never discard
	// confirmed metadata/effects merely because the caller's context now expired.
	out.Native, out.Disposition, out.Unconfirmed = true, raw.Disposition, raw.Disposition == "unknown"
	out.Phases = &worktreebackend.Phases{Git: "not_attempted", Attachment: raw.AttachmentOutcome, Setup: "not_requested", Presentation: "not_attempted"}
	out.AttachmentEffects = &worktreebackend.AttachEffects{
		MetadataInitialized: raw.MetadataInitialized, MetadataUnconfirmed: raw.MetadataUnconfirmed, AttachmentAttempted: raw.AttachmentAttempted,
		Changed: raw.Attachment.Changed, LinksCreated: raw.Attachment.LinksCreated, StoreReleaseHealthy: raw.Attachment.ReleaseHealthy, CoordinatorReleaseHealthy: raw.ReleaseHealthy,
	}
	out.Diagnostic = "Session-local attachment; no durable operation receipt or automatic retry."
	out.Warnings = append([]string(nil), r.summary.Warnings...)
	if raw.Disposition == "succeeded" {
		out.ExitCode = 0
		return out, nil
	}
	out.Error = &worktreebackend.NativeError{Code: raw.ErrorCode, Message: "Attachment did not complete successfully; inspect the reported metadata and attachment effects before retrying."}
	return out, fmt.Errorf("native attachment %s", raw.Disposition)
}

func validAttachEnd(plan worktree.CheckoutAttachSummary, r worktree.CheckoutAttachResult, err error) bool {
	if !reflect.DeepEqual(plan.Selection, r.Selection) || r.Attachment.LinksCreated < 0 || r.MetadataInitialized && !plan.InitLifecycle ||
		r.MetadataUnconfirmed && !plan.InitLifecycle || r.MetadataInitialized && r.MetadataUnconfirmed {
		return false
	}
	missing := 0
	for _, p := range plan.Paths {
		if p.State == "missing" {
			missing++
		}
	}
	if r.Attachment.LinksCreated > missing || r.Attachment.LinksCreated != 0 && !r.Attachment.Changed {
		return false
	}
	expectsChanges := missing != 0 || plan.ExcludeChanged || len(plan.Parents) != 0
	if !r.AttachmentAttempted {
		if r.AttachmentOutcome != "not_attempted" || r.Attachment != (worktree.AttachmentEffects{}) {
			return false
		}
	} else {
		// Overall uncertainty can retain completed attachment facts, but cannot
		// excuse contradictory phase evidence. A coordinator-release failure is
		// independent of whether the store finished all of its reviewed effects.
		switch r.AttachmentOutcome {
		case "succeeded":
			if !expectsChanges || !r.Attachment.ReleaseHealthy || r.Attachment.LinksCreated != missing || !r.Attachment.Changed {
				return false
			}
		case "already_attached":
			if expectsChanges || !r.Attachment.ReleaseHealthy || r.Attachment.Changed || r.Attachment.LinksCreated != 0 {
				return false
			}
		case "failed":
			if !r.Attachment.ReleaseHealthy || r.Attachment.Changed || r.Attachment.LinksCreated != 0 {
				return false
			}
		case "unknown":
		default:
			return false
		}
	}
	if r.Disposition == "succeeded" {
		return err == nil && r.ErrorCode == "" && r.ReleaseHealthy && !r.MetadataUnconfirmed &&
			r.MetadataInitialized == plan.InitLifecycle && r.AttachmentAttempted && r.Attachment.ReleaseHealthy &&
			r.Attachment.LinksCreated == missing && r.Attachment.Changed == expectsChanges &&
			(r.AttachmentOutcome == "succeeded" && expectsChanges || r.AttachmentOutcome == "already_attached" && !expectsChanges)
	}
	if err == nil || r.ErrorCode != "checkout_attach_blocked" {
		return false
	}
	switch r.Disposition {
	case "refused":
		return !r.MetadataInitialized && !r.MetadataUnconfirmed && !r.Attachment.Changed && r.Attachment.LinksCreated == 0 && r.ReleaseHealthy &&
			(!r.AttachmentAttempted || r.AttachmentOutcome == "failed" && r.Attachment.ReleaseHealthy)
	case "partial":
		return r.MetadataInitialized && !r.MetadataUnconfirmed && r.ReleaseHealthy && !r.Attachment.Changed && r.Attachment.LinksCreated == 0 &&
			(!r.AttachmentAttempted || r.AttachmentOutcome == "failed" && r.Attachment.ReleaseHealthy)
	case "unknown":
		return true
	default:
		return false
	}
}
