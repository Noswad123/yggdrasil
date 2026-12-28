package helpers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

type nativeDetailsOwner struct {
	selection  worktreebackend.Selection
	generation int
	state      types.IRepoStateAccessor
	side       types.Context
	selected   string
	sourcePath string
	admission  uint64
}

// RenderNativeDetails uses the existing Worktrees main panel. Every read belongs
// to the captured source, selection and UI generation, never the current cwd of
// a worker or a later row. No private contents or mutation controls are rendered.
func (self *WorktreeHelper) RenderNativeDetails(row *models.Worktree) {
	name := ""
	var selection worktreebackend.Selection
	if row != nil {
		name = row.Name
		if row.Selection != nil {
			selection = cloneWorktreeSelection(row.Selection)
		}
	}
	var session *worktreebackend.Session
	if self.c.Embedded != nil {
		session = self.c.Embedded.Lifecycle
	}
	source, sourceErr := self.nativeSource()
	if sourceErr == nil {
		selection.SourceReference = source.Reference
	}
	owner := &nativeDetailsOwner{
		selection: selection, generation: self.c.State().GetRepoGeneration(), state: self.c.State().GetRepoState(),
		side: self.c.Context().CurrentSide(), sourcePath: self.c.Git().RepoPaths.WorktreePath(), admission: session.Generation(),
	}
	if list, ok := owner.side.(types.IListContext); ok {
		owner.selected = list.GetSelectedItemId()
	}
	self.nativeMutex.Lock()
	if self.nativeStopped {
		self.nativeMutex.Unlock()
		return
	}
	preserve := sameNativeDetailsOwner(self.detailsOwner, owner)
	if preserve && self.detailsPending && sameNativeDetailsCheckout(self.detailsOwner.selection.Checkout, selection.Checkout) {
		self.nativeMutex.Unlock()
		return // Repeated refreshes must not cancel an unchanged slow read.
	}
	if self.detailsCancel != nil {
		self.detailsCancel()
		self.detailsCancel = nil
	}
	self.detailsRequest++
	request := self.detailsRequest
	self.detailsOwner = owner
	self.detailsPending = false
	self.nativeMutex.Unlock()
	if !preserve {
		self.detailsBody = ""
	}
	show := func(details *worktreebackend.CheckoutDetails, message string) {
		value := self.nativeDetailsText(name, selection, details, message)
		if details != nil {
			self.detailsBody = value
		}
		self.renderNativeDetailsText(value, owner, preserve, details != nil, session)
		preserve = true
	}
	if row == nil {
		self.renderNativeDetailsText(self.c.Tr.NoWorktreesThisRepo, owner, preserve, false, session)
		return
	}
	if self.c.Embedded == nil || !self.c.Model().WorktreesAvailable || row.Selection == nil || selection.Checkout.Path != row.Path ||
		sourceErr != nil || source.SourceDir != selection.SourceDir || source.RepoID != selection.RepoID || source.CommonDir != selection.CommonDir {
		self.detailsBody = ""
		show(nil, self.c.Tr.NativeDetailsUnavailable)
		return
	}
	reader, ok := self.c.Embedded.Worktrees.(worktreebackend.DetailsReader)
	if !ok {
		self.detailsBody = ""
		show(nil, self.c.Tr.NativeDetailsUnavailable)
		return
	}
	if session.Busy() {
		self.detailsBody = ""
		show(nil, self.c.Tr.NativeDetailsBusy)
		return
	}
	// Foreground refresh tasks are not a reason to strand a read in Busy.
	// Native admission has its own generation and busy fences.
	if preserve && self.detailsBody != "" {
		self.renderNativeDetailsText(self.c.Tr.NativeDetailsRefreshing+"\n\n"+self.detailsBody, owner, true, true, session)
	} else {
		show(nil, self.c.Tr.NativeDetailsLoading)
	}
	parent := self.c.Embedded.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	self.nativeMutex.Lock()
	self.detailsCancel = cancel
	self.detailsPending = true
	self.nativeWorkers.Add(1)
	self.nativeMutex.Unlock()
	self.c.OnWorkerBackground(func(gocui.Task) error {
		defer self.nativeWorkers.Done()
		defer cancel()
		if ctx.Err() != nil {
			return nil
		}
		details, readErr := reader.ReadDetails(ctx, cloneWorktreeSelection(&selection))
		readCanceled := ctx.Err() != nil
		details.Selection = cloneWorktreeSelection(&details.Selection)
		details.PrivateFiles.Files = append([]worktreebackend.PrivateFileStatus(nil), details.PrivateFiles.Files...)
		// Service deadlines/errors must remain visible. Helper reset, source or
		// selection changes are rejected independently on the UI thread below.
		self.c.OnUIThreadBackground(func() error {
			self.nativeMutex.Lock()
			if self.detailsRequest == request {
				self.detailsPending = false
			}
			self.nativeMutex.Unlock()
			if !self.nativeDetailsOwnerCurrent(owner, session, true) {
				return nil
			}
			if readErr != nil {
				self.detailsBody = ""
				show(nil, self.c.Tr.NativeDetailsUnavailable+"\n"+nativeDiagnosticText(readErr.Error()))
				return nil
			}
			if readCanceled || !sameNativeDetailsSelection(selection, details.Selection) {
				self.detailsBody = ""
				show(nil, self.c.Tr.NativeDetailsUnavailable)
				return nil
			}
			show(&details, "")
			return nil
		})
		return nil
	})
}

func sameNativeDetailsOwner(a, b *nativeDetailsOwner) bool {
	return a != nil && b != nil && a.generation == b.generation && a.state == b.state && a.side == b.side &&
		a.selected == b.selected && a.sourcePath == b.sourcePath && a.admission == b.admission &&
		sameNativeDetailsSelection(a.selection, b.selection) && sameNativeDetailsSelection(b.selection, a.selection)
}

func sameNativeDetailsCheckout(a, b worktreebackend.Checkout) bool {
	a.ID, b.ID = nil, nil
	return a == b
}

// This fence runs at completion AND at the final UI write, after the view task's
// asynchronous boundary. It performs only UI-state checks, not filesystem reads.
func (self *WorktreeHelper) nativeDetailsOwnerCurrent(owner *nativeDetailsOwner, session *worktreebackend.Session, private bool) bool {
	self.nativeMutex.Lock()
	stale := self.nativeStopped || self.detailsOwner != owner
	self.nativeMutex.Unlock()
	if stale || self.c.State().GetRepoGeneration() != owner.generation || self.c.State().GetRepoState() != owner.state ||
		self.c.Context().CurrentSide() != owner.side || self.c.Git().RepoPaths.WorktreePath() != owner.sourcePath || session.Generation() != owner.admission {
		return false
	}
	if list, ok := owner.side.(types.IListContext); ok && list.GetSelectedItemId() != owner.selected {
		return false
	}
	if private {
		source, err := self.nativeSource()
		return err == nil && !session.Busy() && self.c.Model().WorktreesAvailable && source.Reference == owner.selection.SourceReference &&
			source.SourceDir == owner.selection.SourceDir && source.RepoID == owner.selection.RepoID && source.CommonDir == owner.selection.CommonDir &&
			self.nativeDetailsSelectionCurrent(owner.selection)
	}
	return true
}

func sameNativeDetailsSelection(expected, actual worktreebackend.Selection) bool {
	return expected.SourceDir == actual.SourceDir && expected.RepoID == actual.RepoID && expected.CommonDir == actual.CommonDir &&
		expected.SourceReference == actual.SourceReference && expected.Checkout.Path == actual.Checkout.Path &&
		expected.Checkout.Reference == actual.Checkout.Reference &&
		(expected.Checkout.ID == nil || actual.Checkout.ID != nil && *expected.Checkout.ID == *actual.Checkout.ID)
}

func (self *WorktreeHelper) nativeDetailsSelectionCurrent(selection worktreebackend.Selection) bool {
	for _, row := range self.c.Model().Worktrees {
		if row.Path == selection.Checkout.Path && row.Selection != nil {
			current := cloneWorktreeSelection(row.Selection)
			current.SourceReference = selection.SourceReference
			return sameNativeDetailsSelection(selection, current)
		}
	}
	return false
}

func (self *WorktreeHelper) renderNativeDetailsText(value string, owner *nativeDetailsOwner, preserve, private bool, session *worktreebackend.Session) {
	self.detailsPaint++
	paint := self.detailsPaint
	self.c.RenderToMainViews(types.RefreshMainOpts{
		Pair: self.c.MainViewPairs().Normal,
		Main: &types.ViewUpdateOpts{Title: self.c.Tr.NativeDetailsTitle, Task: &types.GuardedRenderStringTask{
			Str: value, Key: fmt.Sprintf("ygg-details:%d:%s:%s:%s", owner.generation, owner.sourcePath, owner.selection.Checkout.Path, owner.selection.Checkout.Reference),
			PreserveScroll: preserve,
			IsCurrent: func() bool {
				return self.detailsPaint == paint && self.nativeDetailsOwnerCurrent(owner, session, private)
			},
		}},
	})
}

func (self *WorktreeHelper) nativeDetailsText(name string, selection worktreebackend.Selection, details *worktreebackend.CheckoutDetails, message string) string {
	if details != nil {
		selection = details.Selection
	}
	c := selection.Checkout
	lines := []string{
		self.c.Tr.Name + ": " + nativeDisplayText(name),
		self.c.Tr.Path + ": " + nativeDisplayText(c.Path),
		self.c.Tr.Branch + ": " + nativeDisplayText(c.Branch),
		"HEAD: " + nativeDisplayText(c.Head),
	}
	if c.Main {
		lines = append(lines, self.c.Tr.NativeDetailsMain)
	}
	if c.ID == nil {
		lines = append(lines, self.c.Tr.NativeDetailsUnregistered)
	} else {
		lines = append(lines, self.c.Tr.NativeDetailsRegistered+": "+nativeDisplayText(*c.ID))
	}
	for _, flag := range []struct {
		set  bool
		text string
	}{
		{c.Detached, self.c.Tr.NativeDetailsDetached},
		{c.Locked, self.c.Tr.NativeDetailsLocked},
		{c.Prunable, self.c.Tr.PrunableWorktree},
		{c.Bare, self.c.Tr.BareWorktree},
		{!c.Available, self.c.Tr.MissingWorktree},
	} {
		if flag.set {
			lines = append(lines, flag.text)
		}
	}
	lines = append(lines, self.c.Tr.NativeDetailsReference+": "+nativeDisplayText(c.Reference), self.c.Tr.NativeDetailsCommon+": "+nativeDisplayText(selection.CommonDir), "")
	if details == nil {
		lines = append(lines, message)
	} else {
		lines = append(lines, self.c.Tr.NativeDetailsPrivate+": "+self.nativePrivateDetailsState(details.PrivateFiles.State))
		if details.PrivateFiles.State == "observed" {
			if len(details.PrivateFiles.Files) == 0 {
				lines = append(lines, self.c.Tr.NativeDetailsNoPaths)
			}
			for _, file := range details.PrivateFiles.Files {
				lines = append(lines, "  "+nativeDisplayText(file.State)+"  "+nativeDisplayText(file.Path))
			}
		}
	}
	lines = append(lines, "", self.c.Tr.NativeDetailsScope, self.c.Tr.NativeDetailsRuntime)
	return strings.Join(lines, "\n")
}

func (self *WorktreeHelper) nativePrivateDetailsState(state string) string {
	switch state {
	case "observed":
		return self.c.Tr.NativeDetailsObserved
	case "unconfigured":
		return self.c.Tr.NativeDetailsUnconfigured
	case "busy":
		return self.c.Tr.NativeDetailsBusy
	case "blocked":
		return self.c.Tr.NativeDetailsBlocked
	case "limit":
		return self.c.Tr.NativeDetailsLimit
	default:
		return self.c.Tr.NativeDetailsUnavailable
	}
}
