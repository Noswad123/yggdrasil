package helpers

import (
	"strconv"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

func (self *WorktreeHelper) NativeTrackReason(row *models.Worktree) *types.DisabledReason {
	if reason := self.nativeSelectedReason(row, self.c.Tr.NativeTrackUnavailable); reason != nil {
		return reason
	}
	if _, ok := self.c.Embedded.Worktrees.(worktreebackend.TrackPreparer); !ok {
		return &types.DisabledReason{Text: self.c.Tr.NativeTrackUnavailable}
	}
	return nil
}

func (self *WorktreeHelper) NativeTrack(row *models.Worktree) error {
	d, err := self.nativeSelectedDraft(row, self.NativeTrackReason)
	if err != nil {
		return err
	}
	d.track = true
	return self.nativeTrackPrompt(d)
}

func (self *WorktreeHelper) nativeTrackPrompt(d *nativeDraft) error {
	version := d.version
	self.c.Prompt(types.PromptOpts{
		Title: self.c.Tr.NativeTrackPathPrompt, PreserveWhitespace: true, AllowEmptyInput: true,
		HandleClose: func() error {
			if d.version != version {
				return nil
			}
			return d.cancel()
		},
		HandleConfirm: func(value string) error {
			if d.version != version || !d.valid() {
				return nil
			}
			if value == "" {
				return d.cancel()
			}
			// Literal input: no trim, cleaning, unquoting, environment, shell,
			// glob, or tilde expansion. Only the root validates the path.
			d.relativePath = value
			d.version++
			return self.nativePreview(d)
		},
	})
	return nil
}

func (self *WorktreeHelper) nativeTrackReviewLines(s worktreebackend.ReviewSummary) []string {
	t, tr := s.Track, self.c.Tr
	prior := nativeDisplayText(t.PriorCheckpoint)
	if t.PriorCheckpoint == "" {
		prior = tr.NativeTrackUnborn
	}
	lines := []string{
		tr.NativeSessionReview + ": " + nativeDisplayText(s.SessionKey),
		tr.NativeTrackCheckout + ": " + nativeDisplayText(t.CheckoutDir),
		tr.NativeDetailsReference + ": " + nativeDisplayText(s.CheckoutRef),
		tr.NativeTrackRelativePath + ": " + nativeDisplayText(t.RelativePath),
		tr.NativeTrackSize + ": " + strconv.FormatInt(t.SizeBytes, 10),
		tr.NativeTrackAcquisition,
		tr.NativeTrackCentralCopy,
		tr.NativeTrackBackup + ": " + nativeDisplayText(t.BackupRef),
		tr.NativeTrackBackupPrivacy,
		tr.NativeTrackPriorCheckpoint + ": " + prior,
		tr.NativeTrackCheckpointPolicy,
	}
	if s.CheckoutID != "" {
		lines = append(lines, tr.NativeDetailsRegistered+": "+nativeDisplayText(s.CheckoutID))
	} else {
		lines = append(lines, tr.NativeDetailsUnregistered)
	}
	for _, parent := range t.CentralParents {
		lines = append(lines, tr.NativeTrackCentralParent+": "+nativeDisplayText(parent))
	}
	lines = append(lines,
		utils.ResolvePlaceholderString(tr.NativeAttachExcludeScope, map[string]string{"scope": nativeDisplayText(t.ExcludeScope)}),
		tr.NativeAttachExcludeEdit+": "+strconv.FormatBool(t.ExcludeChanged),
		tr.NativeAttachExcludeParent+": "+strconv.FormatBool(t.ExcludeParent),
		tr.NativeTrackPublish,
		tr.NativeAttachInitLifecycle+": "+strconv.FormatBool(t.InitLifecycle),
		tr.NativeAttachStateRoot+": "+nativeDisplayText(t.StateRoot),
		tr.NativeTrackLifecycleWarning,
		tr.NativeTrackLimits,
	)
	return lines
}

func (self *WorktreeHelper) nativeTrackEffectLines(e *worktreebackend.TrackEffects) []string {
	tr := self.c.Tr
	if e == nil {
		return []string{tr.NativeTrackEffectsUnknown}
	}
	storeRelease, cleanup := tr.NativeAttachStoreNotAttempted, tr.NativeTrackCleanupNotAttempted
	if e.ImportAttempted {
		storeRelease = tr.NativeAttachStoreRelease + ": " + strconv.FormatBool(e.StoreReleaseHealthy)
		cleanup = tr.NativeTrackCleanup + ": " + strconv.FormatBool(e.CleanupHealthy)
	}
	oldCheckpoint, newCheckpoint := nativeDisplayText(e.OldCheckpoint), nativeDisplayText(e.NewCheckpoint)
	if e.OldCheckpoint == "" {
		oldCheckpoint = tr.NativeTrackUnborn
	}
	if e.NewCheckpoint == "" {
		newCheckpoint = tr.NativeTrackNoCheckpoint
	}
	lines := []string{
		tr.NativeAttachMetadataConfirmed + ": " + strconv.FormatBool(e.MetadataInitialized),
		tr.NativeAttachMetadataUnknown + ": " + strconv.FormatBool(e.MetadataUnconfirmed),
		tr.NativeTrackImportAttempted + ": " + strconv.FormatBool(e.ImportAttempted),
		tr.NativeTrackRelativePath + ": " + nativeDisplayText(e.RelativePath),
		tr.NativeTrackSize + ": " + strconv.FormatInt(e.SizeBytes, 10),
		tr.NativeTrackBytesAcquired + ": " + strconv.FormatInt(e.BytesAcquired, 10),
		tr.NativeTrackBackup + ": " + nativeDisplayText(e.BackupRef),
		tr.NativeTrackPriorCheckpoint + ": " + oldCheckpoint,
		tr.NativeTrackNewCheckpoint + ": " + newCheckpoint,
	}
	for _, phase := range []struct{ label, state string }{
		{tr.NativeTrackStaging, e.Staging},
		{tr.NativeTrackCentral, e.Central},
		{tr.NativeTrackObjects, e.Objects},
		{tr.NativeTrackCheckpoint, e.Checkpoint},
		{tr.NativeTrackExclude, e.Exclude},
		{tr.NativeTrackBackupPhase, e.Backup},
		{tr.NativeTrackSourceMoved, e.SourceMoved},
		{tr.NativeTrackSourceLink, e.SourceLink},
		{tr.NativeTrackConfig, e.Config},
	} {
		lines = append(lines, phase.label+": "+nativeDisplayText(phase.state))
	}
	return append(lines, storeRelease, cleanup, tr.NativeAttachCoordinatorRelease+": "+strconv.FormatBool(e.CoordinatorReleaseHealthy))
}
