package helpers

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

func (self *WorktreeHelper) NativeInspectReason() *types.DisabledReason {
	if self.c.Embedded == nil || self.c.Embedded.Lifecycle == nil {
		return &types.DisabledReason{Text: self.c.Tr.NativeInspectUnavailable}
	}
	if reason := self.NativeDisabledReason(); reason != nil {
		return reason
	}
	if _, ok := self.c.Embedded.Worktrees.(worktreebackend.OperationInspector); !ok {
		return &types.DisabledReason{Text: self.c.Tr.NativeInspectUnavailable}
	}
	if self.c.GocuiGui().Busy() {
		return &types.DisabledReason{Text: self.c.Tr.NativeInspectBusy}
	}
	return nil
}

// NativeInspectOperation owns only a repository-scoped read, never session
// admission or retained outcomes. The selected target is deliberately irrelevant.
func (self *WorktreeHelper) NativeInspectOperation() error {
	if reason := self.NativeInspectReason(); reason != nil {
		return errors.New(reason.Text)
	}
	d, err := self.nativeDraft()
	if err != nil {
		return err
	}
	session := self.c.Embedded.Lifecycle
	generation := session.Generation()
	d.valid = func() bool { return d.validSource() && session.Generation() == generation && !session.Busy() }
	version := d.version
	self.nativeMutex.Lock()
	promptRequest := self.nativeRequest
	self.nativeMutex.Unlock()
	self.c.Prompt(types.PromptOpts{
		Title: self.c.Tr.NativeInspectPrompt, PreserveWhitespace: true,
		HandleClose: func() error {
			if d.version != version {
				return nil
			}
			return d.cancel()
		},
		HandleConfirm: func(id string) error {
			self.nativeMutex.Lock()
			stale := self.nativeRequest != promptRequest
			self.nativeMutex.Unlock()
			if stale || d.version != version || !d.valid() {
				return nil
			}
			if !worktreebackend.ValidInspectionOperationID(id) {
				return errors.New(self.c.Tr.NativeInspectInvalidID)
			}
			if reason := self.NativeInspectReason(); reason != nil {
				return errors.New(reason.Text)
			}
			// Confirmation closes the prompt too; its old HandleClose must not
			// cancel the newly owned loading dialog and worker.
			d.version++
			return self.nativeInspect(d, id, generation)
		},
	})
	return nil
}

func (self *WorktreeHelper) nativeInspect(d *nativeDraft, id string, generation uint64) error {
	if !d.valid() {
		return nil
	}
	backend := self.c.Embedded.Worktrees.(worktreebackend.OperationInspector)
	session, source, version := self.c.Embedded.Lifecycle, d.source, d.version
	self.nativeMutex.Lock()
	if self.nativeStopped {
		self.nativeMutex.Unlock()
		return nil
	}
	if self.nativeCancel != nil {
		self.nativeCancel()
	}
	parent := self.c.Embedded.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	self.nativeCancel = cancel
	self.nativeRequest++
	request := self.nativeRequest
	self.nativeMutex.Unlock()
	owned := func() bool {
		self.nativeMutex.Lock()
		defer self.nativeMutex.Unlock()
		return !self.nativeStopped && self.nativeRequest == request
	}
	valid := func() bool { return owned() && d.version == version && d.valid() }
	var dialogItem *types.MenuItem
	show := func(lines []string, replacesLoading func() bool) error {
		dialogVersion := d.version
		back := func() error {
			if !owned() || d.version != dialogVersion {
				return nil
			}
			return d.cancel()
		}
		dialogItem = &types.MenuItem{Label: self.c.Tr.NativeBack, OnPress: back}
		return self.c.Menu(types.CreateMenuOptions{
			Title: self.c.Tr.NativeInspectTitle, Prompt: strings.Join(lines, "\n"),
			HideCancel: true, ScrollablePrompt: true, OnCancel: back,
			Skip: func() bool {
				// Menu creation itself may be queued after this UI completion.
				if replacesLoading != nil && !replacesLoading() {
					return true
				}
				stale := !owned() || d.version != dialogVersion || !d.valid()
				if stale && replacesLoading != nil {
					self.c.Context().Pop()
				}
				return stale
			},
			Items: []*types.MenuItem{dialogItem},
		})
	}
	lines := make([]string, 0, 4)
	lines = append(lines,
		self.c.Tr.NativeInspectNotice,
		self.c.Tr.NativeInspectLookup+": "+nativeDisplayText(source.SourceDir),
		self.c.Tr.NativeOperation+": "+nativeDisplayText(id),
	)
	if err := show(append(lines, self.c.Tr.NativeInspectLoading), nil); err != nil {
		_ = d.cancel()
		return err
	}
	loadingItem := dialogItem
	loadingCurrent := func() bool {
		menu, ok := self.c.Context().Current().(*guiContext.MenuContext)
		if !ok {
			return false
		}
		items := menu.GetItems()
		return len(items) == 1 && items[0] == loadingItem
	}
	self.nativeMutex.Lock()
	if self.nativeStopped || self.nativeRequest != request {
		self.nativeMutex.Unlock()
		cancel()
		return nil
	}
	self.nativeWorkers.Add(1)
	self.nativeMutex.Unlock()
	go utils.Safe(func() {
		defer self.nativeWorkers.Done()
		defer cancel()
		var inspection worktreebackend.Inspection
		var readErr error
		if ctx.Err() == nil && owned() && session.Generation() == generation && !session.Busy() {
			inspection, readErr = backend.InspectOperation(ctx, source, id)
		}
		readCurrent := ctx.Err() == nil && owned() && session.Generation() == generation && !session.Busy()
		inspection = worktreebackend.CloneInspection(inspection)
		self.c.OnUIThreadBackground(func() error {
			// Skip guards creation only. Live ownership is the loading item's
			// identity, not the request: another popup can replace this menu
			// without changing nativeRequest at all.
			if !loadingCurrent() {
				return nil
			}
			if !readCurrent || !valid() {
				self.c.Context().Pop()
				return nil
			}
			text := append([]string(nil), lines...)
			if readErr != nil {
				text = append(text, self.c.Tr.NativeInspectUnavailable+": "+nativeDiagnosticText(readErr.Error()))
			} else if inspection.Source != source || inspection.OperationID != id {
				text = append(text, self.c.Tr.NativeInspectUnavailable)
			} else {
				text = append(text, self.nativeInspectionLines(inspection)...)
			}
			d.version++
			return show(text, loadingCurrent)
		})
	})
	return nil
}

func (self *WorktreeHelper) nativeInspectionLines(value worktreebackend.Inspection) []string {
	tr := self.c.Tr
	lines := []string{tr.NativeInspectResponse + ": " + nativeDisplayText(value.Disposition)}
	if value.Error != nil {
		lines = append(lines, tr.NativeInspectError+": "+nativeDisplayText(value.Error.Code), nativeDiagnosticText(value.Error.Message))
	}
	receipt := func(title string, r *worktreebackend.InspectedReceipt) {
		if r == nil {
			return
		}
		s := r.Summary
		lines = append(lines, title,
			tr.NativeInspectRecorded+": "+nativeDisplayText(r.SourceDir),
			tr.NativeOperation+": "+nativeDisplayText(s.OperationID),
			tr.NativeAction+": "+nativeDisplayText(s.Action),
			tr.NativeInspectStatus+": "+nativeDisplayText(s.Status),
			tr.NativeInspectRevision+": "+strconv.FormatUint(s.Revision, 10),
			tr.NativeInspectPending+": "+nativeDisplayText(s.PendingPhase),
			tr.NativeInspectGit+": "+nativeDisplayText(s.Phases.Git),
			tr.NativeAttachment+": "+nativeDisplayText(s.Phases.Attachment),
			tr.NativeSetup+": "+nativeDisplayText(s.Phases.Setup),
			tr.NativePresentation+": "+nativeDisplayText(s.Phases.Presentation),
			tr.NativeInspectError+": "+nativeDisplayText(s.ErrorCode),
			tr.NativeTarget+": "+nativeDisplayText(s.Path),
			tr.NativeBranch+": "+nativeDisplayText(s.Branch),
			tr.NativeBaseCommit+": "+nativeDisplayText(s.BaseCommit))
		if s.CheckoutID != "" {
			lines = append(lines, tr.NativeInspectCheckoutID+": "+nativeDisplayText(s.CheckoutID))
		}
		if s.CheckoutRef != "" {
			lines = append(lines, tr.NativeInspectCheckoutRef+": "+nativeDisplayText(s.CheckoutRef))
		}
	}
	receipt(tr.NativeInspectReceipt, value.Receipt)
	receipt(tr.NativeInspectPresentation, value.PresentationReceipt)
	return lines
}
