package gitui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

type nativeInitializeService interface {
	PreparePrivateStoreInitialize(context.Context, worktree.DetailsSelection) (*worktree.PrivateInitializePlan, error)
	ApplyPrivateStoreInitialize(context.Context, *worktree.PrivateInitializePlan) (worktree.PrivateInitializeResult, error)
}

type initializeReview struct {
	owner   *Backend
	service nativeInitializeService
	plan    *worktree.PrivateInitializePlan
	native  worktree.PrivateInitializeSummary
	summary worktreebackend.ReviewSummary
	used    bool
}

func (r *initializeReview) Summary() worktreebackend.ReviewSummary {
	if r == nil {
		return worktreebackend.ReviewSummary{}
	}
	return worktreebackend.CloneReviewSummary(r.summary)
}

var _ worktreebackend.PrivateStoreInitializer = (*Backend)(nil)

func (b *Backend) PrepareInitialize(parent context.Context, selection worktreebackend.Selection) (result worktreebackend.Preparation, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			result = worktreebackend.Preparation{}
			resultErr = errors.New("private-store setup preview unavailable; no initialization was admitted")
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	c := selection.Checkout
	if !path(selection.SourceDir) || !path(selection.CommonDir) || !token(selection.RepoID, 128) || !token(selection.SourceReference, 256) ||
		!validCheckout(c) || !c.Available || c.Bare || c.Prunable || c.Reference == "" {
		return result, errors.New("private-store setup requires an exact available source and selected checkout")
	}
	service, ok := b.engine.(nativeInitializeService)
	if !ok {
		return result, errors.New("native reviewed private-store setup capability unavailable")
	}
	b.mu.Lock()
	busy := b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes
	b.mu.Unlock()
	if busy {
		return result, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	expected := nativeAttachSelection(selection)
	plan, err := service.PreparePrivateStoreInitialize(ctx, expected)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err != nil {
		if errors.Is(err, worktree.ErrOperationBusy) {
			return result, errors.New("private-store setup preview is busy; no initialization was admitted")
		}
		return result, errors.New("private-store setup preview refused; verify the original roots, fully absent store, safe parent layout and managed-hook restrictions. Existing or partial stores are never adopted or repaired")
	}
	if plan == nil {
		return result, errors.New("private-store setup returned no review authority")
	}
	n := plan.Summary()
	if !reflect.DeepEqual(n.Selection, expected) || !path(n.DataRoot) || !path(n.StoreRoot) || !path(n.StateRoot) ||
		n.CommonDir != selection.CommonDir || n.StoreRoot != filepath.Join(n.DataRoot, selection.RepoID) || len(n.Parents) > 1024 {
		return result, errors.New("invalid private-store setup review scope")
	}
	initialize := &worktreebackend.PrivateInitializeReviewSummary{
		CheckoutDir: c.Path, DataRoot: n.DataRoot, StoreRoot: n.StoreRoot, CommonDir: n.CommonDir,
		InitLifecycle: n.InitLifecycle, StateRoot: n.StateRoot,
	}
	for i, p := range n.Parents {
		if !path(p) || !withinRoot(n.DataRoot, p) || i > 0 && filepath.Dir(p) != n.Parents[i-1] {
			return result, errors.New("invalid private-store setup parent order")
		}
		initialize.Parents = append(initialize.Parents, p)
	}
	if len(n.Parents) != 0 && n.Parents[len(n.Parents)-1] != n.DataRoot {
		return result, errors.New("private-store setup parent plan omits the data root")
	}
	if err := json.NewEncoder(&byteLimit{remaining: worktree.MaxResponseBytes}).Encode(initialize); err != nil {
		return result, errors.New("private-store setup display summary exceeds bound")
	}
	id, err := worktree.NewOperationID()
	if err != nil {
		return result, errors.New("cannot allocate a session-local setup review reference")
	}
	warnings := []string{
		"This creates one empty repository-wide private store shared by all linked checkouts, not only the selected row.",
		"Directories are created with mode 0700 and metadata files with mode 0600. Temporary staging and coordination locks are used.",
		"Only a fully absent store can be initialized. No files are imported/attached, no checkpoint is created, and no worktree is registered.",
		"Published storage or parent/lifecycle metadata may remain on failure. There is no automatic rollback, repair, cleanup or retry.",
		"The setup reference is session-local, not a durable operation receipt. This does not add a permanent DataRoot pin.",
	}
	if n.InitLifecycle {
		warnings = append(warnings, "Apply also creates lifecycle coordination metadata and a common-Git-directory owner pin binding the selected StateRoot.")
	}
	summary := worktreebackend.ReviewSummary{
		Operation:  worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: selection.SourceDir, RepoID: selection.RepoID, CommonDir: selection.CommonDir, Reference: selection.SourceReference}},
		SessionKey: "initialize-" + id, Action: "initialize", Path: n.StoreRoot, CheckoutRef: c.Reference, Initialize: initialize, Warnings: warnings,
	}
	if c.ID != nil {
		summary.CheckoutID = *c.ID
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Review = &initializeReview{owner: b, service: service, plan: plan, native: n, summary: summary}
	return result, nil
}

func withinRoot(child, root string) bool {
	rel, err := filepath.Rel(root, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (b *Backend) applyInitialize(parent context.Context, r *initializeReview) (out worktreebackend.Outcome, resultErr error) {
	b.mu.Lock()
	if r == nil || r.owner != b || r.used || r.plan == nil || r.service == nil || r.summary.Action != "initialize" ||
		r.summary.Initialize == nil || !token(r.summary.SessionKey, 128) || r.summary.Operation.OperationID != "" {
		b.mu.Unlock()
		return out, errors.New("foreign, invalid or consumed private-store setup review")
	}
	if b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes {
		b.mu.Unlock()
		return out, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	r.used, b.applying = true, true
	b.generation++
	b.mu.Unlock()
	out = worktreebackend.Outcome{Operation: r.summary.Operation, SessionLocal: true, SessionKey: r.summary.SessionKey, TargetPath: r.summary.Path,
		Action: "initialize", Disposition: "unknown", Unconfirmed: true, ExitCode: 1,
		Diagnostic: "Session-local private-store setup outcome unconfirmed. Preserve published storage and metadata; inspect before retrying. No durable receipt or automatic repair exists."}
	defer func() {
		if recover() != nil {
			resultErr = errors.New("private-store setup failed; effects are unconfirmed")
		}
		b.mu.Lock()
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(out))
		b.applying = false
		b.mu.Unlock()
		out = worktreebackend.CloneOutcome(out)
	}()
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	raw, err := r.service.ApplyPrivateStoreInitialize(ctx, r.plan)
	if !validInitializeEnd(r.native, raw, err) {
		return out, errors.New("invalid private-store setup result; effects are unconfirmed")
	}
	out.Native, out.Disposition, out.Unconfirmed = true, raw.Disposition, raw.Disposition == "unknown"
	out.InitializeEffects = &worktreebackend.PrivateInitializeEffects{
		MetadataInitialized: raw.MetadataInitialized, MetadataUnconfirmed: raw.MetadataUnconfirmed, InitializeAttempted: raw.InitializeAttempted,
		DataRoot: raw.DataRoot, StoreRoot: raw.StoreRoot, ParentsCreated: raw.ParentsCreated,
		Parents: raw.Effects.Parents, Staging: raw.Effects.Staging, Publication: raw.Effects.Publication, Durability: raw.Effects.Durability,
		StoreReleaseHealthy: raw.StoreReleaseHealthy, CleanupHealthy: raw.CleanupHealthy, CoordinatorReleaseHealthy: raw.ReleaseHealthy,
	}
	out.Phases = &worktreebackend.Phases{Git: "not_attempted", Attachment: "not_attempted", Setup: "not_requested", Presentation: "not_attempted"}
	out.Warnings = append([]string(nil), r.summary.Warnings...)
	out.Diagnostic = "Session-local private-store setup; no import, attachment, checkpoint, adoption or durable operation receipt. No automatic retry or repair."
	if raw.Disposition == "succeeded" {
		out.ExitCode = 0
		return out, nil
	}
	out.Error = &worktreebackend.NativeError{Code: raw.ErrorCode, Message: "Private-store setup did not complete successfully; preserve any published storage and inspect the reported effects before retrying."}
	return out, fmt.Errorf("private-store setup %s", raw.Disposition)
}

func validInitializeEnd(plan worktree.PrivateInitializeSummary, r worktree.PrivateInitializeResult, err error) bool {
	if !reflect.DeepEqual(plan.Selection, r.Selection) || r.DataRoot != plan.DataRoot || r.StoreRoot != plan.StoreRoot ||
		r.ParentsCreated < 0 || r.ParentsCreated > len(plan.Parents) || r.MetadataInitialized && !plan.InitLifecycle ||
		r.MetadataUnconfirmed && !plan.InitLifecycle || r.MetadataInitialized && r.MetadataUnconfirmed {
		return false
	}
	noEffects := worktree.PrivateInitializeEffects{Parents: "not_attempted", Staging: "not_attempted", Publication: "not_attempted", Durability: "not_attempted"}
	if !r.InitializeAttempted {
		if r.InitializeOutcome != "not_attempted" || r.Effects != noEffects || r.ParentsCreated != 0 || !r.StoreReleaseHealthy || !r.CleanupHealthy {
			return false
		}
	} else {
		if plan.InitLifecycle && (!r.MetadataInitialized || r.MetadataUnconfirmed) {
			return false
		}
		for _, state := range []string{r.Effects.Parents, r.Effects.Staging, r.Effects.Durability} {
			if state != "not_attempted" && state != "confirmed" && state != "unconfirmed" {
				return false
			}
		}
		if r.Effects.Publication != "not_attempted" && r.Effects.Publication != "not_published" && r.Effects.Publication != "confirmed" && r.Effects.Publication != "unconfirmed" {
			return false
		}
		if r.Effects.Parents == "not_attempted" && r.ParentsCreated != 0 ||
			r.Effects.Staging != "not_attempted" && (r.Effects.Parents != "confirmed" || r.ParentsCreated != len(plan.Parents)) ||
			r.Effects.Publication != "not_attempted" && r.Effects.Staging != "confirmed" ||
			r.Effects.Durability != "not_attempted" && r.Effects.Publication != "confirmed" {
			return false
		}
		uncertain := r.Effects.Parents == "unconfirmed" || r.Effects.Publication == "unconfirmed" || r.Effects.Durability == "unconfirmed"
		if r.Effects.Publication == "confirmed" && r.Effects.Durability != "confirmed" {
			uncertain = true
		}
		switch r.InitializeOutcome {
		case "succeeded":
			if r.Effects.Parents != "confirmed" || r.ParentsCreated != len(plan.Parents) || r.Effects.Staging != "confirmed" || r.Effects.Publication != "confirmed" || r.Effects.Durability != "confirmed" || !r.StoreReleaseHealthy || !r.CleanupHealthy {
				return false
			}
		case "failed":
			if uncertain || r.ParentsCreated != 0 || r.Effects.Publication == "confirmed" || !r.StoreReleaseHealthy || !r.CleanupHealthy {
				return false
			}
		case "partial":
			if uncertain || r.ParentsCreated == 0 && r.Effects.Publication != "confirmed" || !r.StoreReleaseHealthy || !r.CleanupHealthy {
				return false
			}
		case "unknown":
		default:
			return false
		}
	}
	if r.Disposition == "succeeded" {
		return err == nil && r.ErrorCode == "" && r.ReleaseHealthy && !r.MetadataUnconfirmed && r.MetadataInitialized == plan.InitLifecycle && r.InitializeAttempted && r.InitializeOutcome == "succeeded"
	}
	// Healthy cleanup can make the store's scratch-only failure known, but the
	// Engine still classifies its unconfirmed staging phase as overall unknown.
	// Do not publish a confirmed refusal/partial envelope around that evidence.
	if r.InitializeAttempted && r.Effects.Staging == "unconfirmed" && r.Disposition != "unknown" {
		return false
	}
	if err == nil || r.ErrorCode != "private_initialize_blocked" {
		return false
	}
	switch r.Disposition {
	case "refused":
		return !r.MetadataInitialized && !r.MetadataUnconfirmed && r.ReleaseHealthy && (!r.InitializeAttempted || r.InitializeOutcome == "failed")
	case "partial":
		return !r.MetadataUnconfirmed && r.ReleaseHealthy && (r.MetadataInitialized && !r.InitializeAttempted || r.InitializeAttempted && (r.InitializeOutcome == "partial" || r.MetadataInitialized && r.InitializeOutcome == "failed"))
	case "unknown":
		return true
	default:
		return false
	}
}
