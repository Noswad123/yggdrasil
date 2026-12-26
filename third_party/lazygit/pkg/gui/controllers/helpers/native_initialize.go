package helpers

import (
	"strconv"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

func (self *WorktreeHelper) NativeInitializeReason(row *models.Worktree) *types.DisabledReason {
	if reason := self.nativeSelectedReason(row, self.c.Tr.NativeInitializeUnavailable); reason != nil {
		return reason
	}
	if _, ok := self.c.Embedded.Worktrees.(worktreebackend.PrivateStoreInitializer); !ok {
		return &types.DisabledReason{Text: self.c.Tr.NativeInitializeUnavailable}
	}
	return nil
}

// NativeInitialize is explicit repository-wide setup. It is never called by
// startup, read-only details, Track, or Attach, even when their store is absent.
func (self *WorktreeHelper) NativeInitialize(row *models.Worktree) error {
	d, err := self.nativeSelectedDraft(row, self.NativeInitializeReason)
	if err != nil {
		return err
	}
	d.initialize = true
	return self.nativePreview(d)
}

func (self *WorktreeHelper) nativeInitializeReviewLines(s worktreebackend.ReviewSummary) []string {
	i, tr := s.Initialize, self.c.Tr
	lines := []string{
		tr.NativeSessionReview + ": " + nativeDisplayText(s.SessionKey),
		tr.NativeInitializeScope,
		tr.NativeTrackCheckout + ": " + nativeDisplayText(i.CheckoutDir),
		tr.NativeDetailsReference + ": " + nativeDisplayText(s.CheckoutRef),
		tr.NativeDetailsCommon + ": " + nativeDisplayText(i.CommonDir),
		tr.NativeInitializeDataRoot + ": " + nativeDisplayText(i.DataRoot),
		tr.NativeInitializeStoreRoot + ": " + nativeDisplayText(i.StoreRoot),
		tr.NativeInitializeLimits,
	}
	if s.CheckoutID != "" {
		lines = append(lines, tr.NativeDetailsRegistered+": "+nativeDisplayText(s.CheckoutID))
	} else {
		lines = append(lines, tr.NativeDetailsUnregistered)
	}
	for order, parent := range i.Parents {
		lines = append(lines, utils.ResolvePlaceholderString(tr.NativeInitializeParent, map[string]string{
			"order": strconv.Itoa(order + 1), "path": nativeDisplayText(parent),
		}))
	}
	// This is the finite empty-store layout, not a directory browser. Only
	// reviewed public metadata names are displayed; no file bodies are read.
	for _, path := range []string{
		".", "private", "private/files", "private/.git", "private/.git/objects",
		"private/.git/objects/info", "private/.git/objects/pack", "private/.git/refs",
		"private/.git/refs/heads", "private/.git/refs/tags",
	} {
		lines = append(lines, utils.ResolvePlaceholderString(tr.NativeInitializeDirectory, map[string]string{"path": nativeDisplayText(path)}))
	}
	for _, file := range []struct{ path, purpose string }{
		{"config.json", tr.NativeInitializeEmptyConfig},
		{"private/.git/HEAD", tr.NativeInitializeHead},
		{"private/.git/config", tr.NativeInitializeGitConfig},
	} {
		lines = append(lines, utils.ResolvePlaceholderString(tr.NativeInitializeFile, map[string]string{
			"path": nativeDisplayText(file.path), "purpose": file.purpose,
		}))
	}
	return append(lines,
		tr.NativeInitializeEmpty,
		tr.NativeInitializePublication,
		tr.NativeAttachInitLifecycle+": "+strconv.FormatBool(i.InitLifecycle),
		tr.NativeAttachStateRoot+": "+nativeDisplayText(i.StateRoot),
		tr.NativeInitializeBinding,
		tr.NativeInitializeFailure,
		tr.NativeInitializeSafeParents,
	)
}

func (self *WorktreeHelper) nativeInitializeEffectLines(e *worktreebackend.PrivateInitializeEffects) []string {
	tr := self.c.Tr
	if e == nil {
		return []string{tr.NativeInitializeEffectsUnknown}
	}
	storeRelease, cleanup := tr.NativeAttachStoreNotAttempted, tr.NativeInitializeCleanupNotAttempted
	if e.InitializeAttempted {
		storeRelease = tr.NativeAttachStoreRelease + ": " + strconv.FormatBool(e.StoreReleaseHealthy)
		cleanup = tr.NativeInitializeCleanup + ": " + strconv.FormatBool(e.CleanupHealthy)
	}
	lines := []string{
		tr.NativeAttachMetadataConfirmed + ": " + strconv.FormatBool(e.MetadataInitialized),
		tr.NativeAttachMetadataUnknown + ": " + strconv.FormatBool(e.MetadataUnconfirmed),
		tr.NativeInitializeAttempted + ": " + strconv.FormatBool(e.InitializeAttempted),
		tr.NativeInitializeDataRoot + ": " + nativeDisplayText(e.DataRoot),
		tr.NativeInitializeStoreRoot + ": " + nativeDisplayText(e.StoreRoot),
		tr.NativeInitializeParentsCreated + ": " + strconv.Itoa(e.ParentsCreated),
	}
	for _, phase := range []struct{ label, state string }{
		{tr.NativeInitializeParents, e.Parents},
		{tr.NativeInitializeStaging, e.Staging},
		{tr.NativeInitializePublicationPhase, e.Publication},
		{tr.NativeInitializeDurability, e.Durability},
	} {
		lines = append(lines, phase.label+": "+nativeDisplayText(phase.state))
	}
	return append(lines, storeRelease, cleanup, tr.NativeAttachCoordinatorRelease+": "+strconv.FormatBool(e.CoordinatorReleaseHealthy))
}
