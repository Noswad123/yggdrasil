package helpers

import (
	"strconv"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

func (self *WorktreeHelper) NativeAttachReason(row *models.Worktree) *types.DisabledReason {
	if reason := self.nativeSelectedReason(row, self.c.Tr.NativeAttachUnavailable); reason != nil {
		return reason
	}
	refused := &types.DisabledReason{Text: self.c.Tr.NativeAttachUnavailable}
	if self.c.Embedded == nil {
		return refused
	}
	if _, ok := self.c.Embedded.Worktrees.(worktreebackend.AttachmentPreparer); !ok {
		return refused
	}
	return nil
}

// NativeAttach previews only the exact inventory selection. There is no picker,
// registration, private-store initialization, or adoption fallback.
func (self *WorktreeHelper) NativeAttach(row *models.Worktree) error {
	d, err := self.nativeSelectedDraft(row, self.NativeAttachReason)
	if err != nil {
		return err
	}
	d.attach = true
	return self.nativePreview(d)
}

func (self *WorktreeHelper) nativeAttachReviewLines(s worktreebackend.ReviewSummary) []string {
	a := s.Attachment
	tr := self.c.Tr
	lines := []string{tr.NativeSessionReview + ": " + nativeDisplayText(s.SessionKey)}
	for _, p := range a.Paths {
		state := nativeDisplayText(p.State)
		if state == "linked" {
			state = tr.NativeAttachLinked
		} else if state == "missing" {
			state = tr.NativeAttachMissing
		}
		lines = append(lines, utils.ResolvePlaceholderString(tr.NativeAttachPath, map[string]string{
			"path": nativeDisplayText(p.Path), "kind": nativeDisplayText(p.Kind), "state": state,
		}))
		if p.Kind == "directory" {
			lines = append(lines, tr.NativeAttachDirectory)
		}
	}
	for _, parent := range a.Parents {
		lines = append(lines, tr.NativeAttachParent+": "+nativeDisplayText(parent))
	}
	lines = append(lines, utils.ResolvePlaceholderString(tr.NativeAttachExcludeScope, map[string]string{"scope": nativeDisplayText(a.ExcludeScope)}),
		tr.NativeAttachExcludeEdit+": "+strconv.FormatBool(a.ExcludeChanged),
		tr.NativeAttachExcludeParent+": "+strconv.FormatBool(a.ExcludeParent),
		tr.NativeAttachInitLifecycle+": "+strconv.FormatBool(a.InitLifecycle),
		tr.NativeAttachStateRoot+": "+nativeDisplayText(a.StateRoot),
		tr.NativeAttachMetadataWarning)
	return lines
}

func (self *WorktreeHelper) nativeAttachEffectLines(e *worktreebackend.AttachEffects) []string {
	tr := self.c.Tr
	if e == nil {
		return []string{tr.NativeAttachEffectsUnknown}
	}
	storeRelease := tr.NativeAttachStoreNotAttempted
	if e.AttachmentAttempted {
		storeRelease = tr.NativeAttachStoreRelease + ": " + strconv.FormatBool(e.StoreReleaseHealthy)
	}
	return []string{
		tr.NativeAttachMetadataConfirmed + ": " + strconv.FormatBool(e.MetadataInitialized),
		tr.NativeAttachMetadataUnknown + ": " + strconv.FormatBool(e.MetadataUnconfirmed),
		tr.NativeAttachAttempted + ": " + strconv.FormatBool(e.AttachmentAttempted),
		tr.NativeAttachChanged + ": " + strconv.FormatBool(e.Changed),
		tr.NativeAttachLinksCreated + ": " + strconv.Itoa(e.LinksCreated),
		storeRelease,
		tr.NativeAttachCoordinatorRelease + ": " + strconv.FormatBool(e.CoordinatorReleaseHealthy),
	}
}
