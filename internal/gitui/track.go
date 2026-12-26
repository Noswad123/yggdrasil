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

const maxTrackBytes = 8 << 20

type nativeTrackService interface {
	PrepareCheckoutTrack(context.Context, worktree.DetailsSelection, string) (*worktree.CheckoutTrackPlan, error)
	ApplyCheckoutTrack(context.Context, *worktree.CheckoutTrackPlan) (worktree.CheckoutTrackResult, error)
}

type trackReview struct {
	owner   *Backend
	service nativeTrackService
	plan    *worktree.CheckoutTrackPlan
	native  worktree.CheckoutTrackSummary
	summary worktreebackend.ReviewSummary
	used    bool
}

func (r *trackReview) Summary() worktreebackend.ReviewSummary {
	if r == nil {
		return worktreebackend.ReviewSummary{}
	}
	return worktreebackend.CloneReviewSummary(r.summary)
}

var _ worktreebackend.TrackPreparer = (*Backend)(nil)

func importOID(value string) bool {
	if len(value) != 40 || value == strings.Repeat("0", 40) {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func importBackupRef(value string) bool {
	parts := strings.Split(value, "/")
	if len(parts) != 3 || parts[0] != "imports" || parts[2] != "original" || !strings.HasPrefix(parts[1], "track-") || len(parts[1]) != 38 {
		return false
	}
	for _, c := range parts[1][6:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (b *Backend) PrepareTrack(parent context.Context, selection worktreebackend.Selection, relative string) (result worktreebackend.Preparation, resultErr error) {
	ctx, cancel := context.WithTimeout(parent, readBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			result = worktreebackend.Preparation{}
			resultErr = errors.New("native Track preview unavailable; no import was admitted")
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	c := selection.Checkout
	if !path(selection.SourceDir) || !path(selection.CommonDir) || !token(selection.RepoID, 128) || !token(selection.SourceReference, 256) ||
		!validCheckout(c) || !c.Available || c.Bare || c.Prunable || c.Reference == "" || !detailsRelativePath(relative) {
		return result, errors.New("Track requires an exact available checkout and a literal checkout-relative regular-file path")
	}
	service, ok := b.engine.(nativeTrackService)
	if !ok {
		return result, errors.New("native reviewed Track capability unavailable")
	}
	b.mu.Lock()
	busy := b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes
	b.mu.Unlock()
	if busy {
		return result, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	expected := nativeAttachSelection(selection)
	plan, err := service.PrepareCheckoutTrack(ctx, expected, relative)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err != nil {
		if errors.Is(err, worktree.ErrOperationBusy) {
			return result, errors.New("native Track preview is busy; no import was admitted")
		}
		return result, errors.New("native Track preview refused; verify an existing supported private store/history, an untracked regular file, original roots, ignore rules and managed-hook restrictions; no import was admitted")
	}
	if plan == nil {
		return result, errors.New("native Track preview returned no review authority")
	}
	n := plan.Summary()
	if !reflect.DeepEqual(n.Selection, expected) || n.Path != relative || n.SizeBytes < 0 || n.SizeBytes > maxTrackBytes ||
		!importBackupRef(n.BackupRef) || !path(n.StateRoot) || n.PriorCheckpoint != "" && !importOID(n.PriorCheckpoint) ||
		(n.ExcludeScope != "common" && n.ExcludeScope != "checkout") || n.ExcludeParent && !n.ExcludeChanged || len(n.CentralParents) > 1024 {
		return result, errors.New("invalid native Track review scope")
	}
	track := &worktreebackend.TrackReviewSummary{
		CheckoutDir: c.Path, RelativePath: relative, SizeBytes: n.SizeBytes, BackupRef: n.BackupRef,
		ExcludeChanged: n.ExcludeChanged, ExcludeScope: n.ExcludeScope, ExcludeParent: n.ExcludeParent,
		PriorCheckpoint: n.PriorCheckpoint, InitLifecycle: n.InitLifecycle, StateRoot: n.StateRoot,
	}
	seen := make(map[string]bool)
	for _, p := range n.CentralParents {
		if !detailsRelativePath(p) || seen[p] || !strings.HasPrefix(relative, p+"/") {
			return result, errors.New("invalid native Track central-parent summary")
		}
		seen[p] = true
		track.CentralParents = append(track.CentralParents, p)
	}
	if err := json.NewEncoder(&byteLimit{remaining: worktree.MaxResponseBytes}).Encode(track); err != nil {
		return result, errors.New("native Track display summary exceeds bound")
	}
	id, err := worktree.NewOperationID()
	if err != nil {
		return result, errors.New("cannot allocate a session-local Track review reference")
	}
	warnings := []string{
		"Contents are acquired only after approval under cooperative metadata-version checks, not an immutable preview-time byte snapshot.",
		"The checkpoint imports only this file. Other mappings retain their previous committed versions, not their unsnapshotted live contents.",
		"The original is retained as a private 0600 backup before installing the shared link. Partial copies/checkpoints may remain on failure; no automatic retry or rollback.",
		"This is a session-local import, not a durable operation receipt. Native checkpoint publication does not add a reflog entry.",
	}
	if n.InitLifecycle {
		warnings = append(warnings, "Apply also initializes lifecycle coordination metadata and a Git common-directory owner pin. Metadata may remain on failure; no private store or checkout registration is created.")
	}
	summary := worktreebackend.ReviewSummary{
		Operation:  worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: selection.SourceDir, RepoID: selection.RepoID, CommonDir: selection.CommonDir, Reference: selection.SourceReference}},
		SessionKey: "track-" + id, Action: "track", Path: filepath.Join(c.Path, relative), CheckoutRef: c.Reference, Track: track, Warnings: warnings,
	}
	if c.ID != nil {
		summary.CheckoutID = *c.ID
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Review = &trackReview{owner: b, service: service, plan: plan, native: n, summary: summary}
	return result, nil
}

func (b *Backend) applyTrack(parent context.Context, r *trackReview) (out worktreebackend.Outcome, resultErr error) {
	b.mu.Lock()
	if r == nil || r.owner != b || r.used || r.plan == nil || r.service == nil || r.summary.Action != "track" ||
		r.summary.Track == nil || !token(r.summary.SessionKey, 128) || r.summary.Operation.OperationID != "" {
		b.mu.Unlock()
		return out, errors.New("foreign, invalid or consumed native Track review")
	}
	if b.applying || len(b.outcomes) >= worktreebackend.MaxSessionOutcomes {
		b.mu.Unlock()
		return out, errors.New("native lifecycle session busy or outcome capacity exhausted")
	}
	r.used, b.applying = true, true
	b.generation++
	b.mu.Unlock()
	out = worktreebackend.Outcome{Operation: r.summary.Operation, SessionLocal: true, SessionKey: r.summary.SessionKey, TargetPath: r.summary.Path,
		Action: "track", Disposition: "unknown", Unconfirmed: true, ExitCode: 1,
		Diagnostic: "Session-local import outcome unconfirmed. Preserve originals, central copies and checkpoints; inspect before retrying. No durable operation receipt or automatic rollback exists."}
	defer func() {
		if recover() != nil {
			resultErr = errors.New("native Track failed; effects are unconfirmed")
		}
		b.mu.Lock()
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(out))
		b.applying = false
		b.mu.Unlock()
		out = worktreebackend.CloneOutcome(out)
	}()
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	raw, err := r.service.ApplyCheckoutTrack(ctx, r.plan)
	if !validTrackEnd(r.native, raw, err) {
		return out, errors.New("invalid native import result; effects are unconfirmed")
	}
	out.Native, out.Disposition, out.Unconfirmed = true, raw.Disposition, raw.Disposition == "unknown"
	out.TrackEffects = &worktreebackend.TrackEffects{
		MetadataInitialized: raw.MetadataInitialized, MetadataUnconfirmed: raw.MetadataUnconfirmed, ImportAttempted: raw.ImportAttempted,
		RelativePath: r.native.Path, BackupRef: raw.BackupRef, SizeBytes: r.native.SizeBytes, BytesAcquired: raw.BytesAcquired,
		Staging: raw.Effects.Staging, Central: raw.Effects.Central, Objects: raw.Effects.Objects, Checkpoint: raw.Effects.Checkpoint,
		Exclude: raw.Effects.Exclude, Backup: raw.Effects.Backup, SourceMoved: raw.Effects.SourceMoved, SourceLink: raw.Effects.SourceLink, Config: raw.Effects.Config,
		OldCheckpoint: raw.OldCheckpoint, NewCheckpoint: raw.NewCheckpoint,
		StoreReleaseHealthy: raw.StoreReleaseHealthy, CleanupHealthy: raw.CleanupHealthy, CoordinatorReleaseHealthy: raw.ReleaseHealthy,
	}
	// These phases refer to worktree lifecycle operations, not private Git. The
	// private checkpoint and import states are reported only in TrackEffects.
	out.Phases = &worktreebackend.Phases{Git: "not_attempted", Attachment: "not_attempted", Setup: "not_requested", Presentation: "not_attempted"}
	out.Diagnostic = "Session-local import; inspect the retained backup and private checkpoint with the original roots if incomplete. No automatic retry or rollback."
	out.Warnings = append([]string(nil), r.summary.Warnings...)
	if raw.Disposition == "succeeded" {
		out.ExitCode = 0
		return out, nil
	}
	out.Error = &worktreebackend.NativeError{Code: raw.ErrorCode, Message: "Import did not complete successfully; preserve retained data and inspect the reported confirmed/unconfirmed effects before retrying."}
	return out, fmt.Errorf("native Track %s", raw.Disposition)
}

func validTrackEnd(plan worktree.CheckoutTrackSummary, r worktree.CheckoutTrackResult, err error) bool {
	if !reflect.DeepEqual(plan.Selection, r.Selection) || r.Path != plan.Path || r.BackupRef != plan.BackupRef || r.OldCheckpoint != plan.PriorCheckpoint ||
		r.BytesAcquired < 0 || r.BytesAcquired > maxTrackBytes+1 || r.NewCheckpoint != "" && (!importOID(r.NewCheckpoint) || r.NewCheckpoint == r.OldCheckpoint) ||
		r.MetadataInitialized && !plan.InitLifecycle || r.MetadataUnconfirmed && !plan.InitLifecycle || r.MetadataInitialized && r.MetadataUnconfirmed {
		return false
	}
	if !r.ImportAttempted {
		if r.ImportOutcome != "not_attempted" || !trackEffectsNotAttempted(r.Effects) || r.BytesAcquired != 0 || r.NewCheckpoint != "" || !r.StoreReleaseHealthy || !r.CleanupHealthy {
			return false
		}
	} else {
		// The coordinator cannot enter the store interval until an authorized
		// namespace initialization has completed and been qualified.
		if plan.InitLifecycle && (!r.MetadataInitialized || r.MetadataUnconfirmed) {
			return false
		}
		states := []string{r.Effects.Staging, r.Effects.Central, r.Effects.Objects, r.Effects.Checkpoint, r.Effects.Exclude, r.Effects.Backup, r.Effects.SourceMoved, r.Effects.SourceLink, r.Effects.Config}
		confirmed, uncertain, complete := false, false, true
		for i, state := range states {
			if state != "not_attempted" && state != "confirmed" && state != "unconfirmed" {
				return false
			}
			if i != 0 {
				confirmed = confirmed || state == "confirmed"
				uncertain = uncertain || state == "unconfirmed"
			}
			complete = complete && state == "confirmed"
		}
		// Confirmed staging follows exact-size acquisition, even if a later
		// publication/closure leaves the overall import unknown or partial.
		if r.Effects.Staging == "confirmed" && r.BytesAcquired != plan.SizeBytes || r.Effects.Staging == "not_attempted" && r.BytesAcquired != 0 {
			return false
		}
		// Stage ordering remains evidence even if a later coordinator failure
		// leaves the overall disposition unknown.
		if r.Effects.Central != "not_attempted" && r.Effects.Staging != "confirmed" ||
			r.Effects.Objects != "not_attempted" && r.Effects.Central != "confirmed" ||
			r.Effects.Checkpoint != "not_attempted" && r.Effects.Objects != "confirmed" ||
			r.Effects.Exclude != "not_attempted" && r.Effects.Checkpoint != "confirmed" ||
			(r.Effects.Backup != "not_attempted" || r.Effects.SourceMoved != "not_attempted") && r.Effects.Exclude != "confirmed" ||
			r.Effects.SourceLink != "not_attempted" && (r.Effects.Backup != "confirmed" || r.Effects.SourceMoved != "confirmed") ||
			r.Effects.Config != "not_attempted" && r.Effects.SourceLink != "confirmed" {
			return false
		}
		if r.Effects.Checkpoint != "not_attempted" && r.NewCheckpoint == "" ||
			(r.Effects.Backup == "confirmed") != (r.Effects.SourceMoved == "confirmed") ||
			r.Effects.SourceMoved == "unconfirmed" && r.Effects.Backup != "unconfirmed" {
			return false
		}
		// Backup parent creation can be unconfirmed before the original rename
		// is even attempted. Do not turn that legitimate state into a claim that
		// the source moved; rename entry/confirmation sets both phases together.
		switch r.ImportOutcome {
		case "succeeded":
			if !complete || !r.StoreReleaseHealthy || !r.CleanupHealthy || r.BytesAcquired != plan.SizeBytes {
				return false
			}
		case "failed":
			if confirmed || uncertain || !r.StoreReleaseHealthy || !r.CleanupHealthy {
				return false
			}
		case "partial":
			if !confirmed || uncertain || !r.StoreReleaseHealthy || !r.CleanupHealthy {
				return false
			}
		case "unknown":
		default:
			return false
		}
	}
	if r.Disposition == "succeeded" {
		return err == nil && r.ErrorCode == "" && r.ReleaseHealthy && !r.MetadataUnconfirmed && r.MetadataInitialized == plan.InitLifecycle && r.ImportAttempted && r.ImportOutcome == "succeeded"
	}
	if err == nil || r.ErrorCode != "checkout_track_blocked" {
		return false
	}
	switch r.Disposition {
	case "refused":
		return !r.MetadataInitialized && !r.MetadataUnconfirmed && r.ReleaseHealthy && (!r.ImportAttempted || r.ImportOutcome == "failed")
	case "partial":
		return !r.MetadataUnconfirmed && r.ReleaseHealthy && (r.MetadataInitialized && !r.ImportAttempted || r.ImportAttempted && (r.ImportOutcome == "partial" || r.MetadataInitialized && r.ImportOutcome == "failed"))
	case "unknown":
		return true
	default:
		return false
	}
}

func trackEffectsNotAttempted(e worktree.CheckoutTrackEffects) bool {
	for _, state := range []string{e.Staging, e.Central, e.Objects, e.Checkpoint, e.Exclude, e.Backup, e.SourceMoved, e.SourceLink, e.Config} {
		if state != "not_attempted" {
			return false
		}
	}
	return true
}
