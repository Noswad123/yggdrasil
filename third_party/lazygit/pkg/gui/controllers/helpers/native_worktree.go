package helpers

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

type nativeDraft struct {
	settings     *nativeSettingsDraft
	attach       bool
	track        bool
	initialize   bool
	relativePath string
	source       worktreebackend.Source
	target       *worktreebackend.Selection
	create       worktreebackend.CreateOptions
	remove       worktreebackend.RemoveOptions
	version      uint64
	valid        func() bool
	validSource  func() bool
	cancel       func() error
}

func (self *WorktreeHelper) NativeDisabledReason() *types.DisabledReason {
	if self.c.Embedded == nil {
		return nil
	}
	if self.c.Embedded.Lifecycle == nil {
		return &types.DisabledReason{Text: self.c.Tr.WorktreeMutationUnavailable}
	}
	if self.c.Embedded.Lifecycle.Busy() {
		return &types.DisabledReason{Text: self.c.Tr.CantSwitchWhileOperationInProgress}
	}
	if _, err := self.nativeSource(); err != nil {
		return &types.DisabledReason{Text: self.c.Tr.WorktreeBackendUnavailable}
	}
	return nil
}

func (self *WorktreeHelper) nativeSource() (worktreebackend.Source, error) {
	if !self.c.Model().WorktreesAvailable {
		return worktreebackend.Source{}, errors.New(self.c.Tr.WorktreeBackendUnavailable)
	}
	for _, row := range self.c.Model().Worktrees {
		if !row.IsCurrent || row.Selection == nil {
			continue
		}
		s := row.Selection
		if row.IsBare || row.IsPrunable || row.IsPathMissing || s.Checkout.Bare || s.Checkout.Prunable ||
			!s.Checkout.Available || s.Checkout.Reference == "" || s.SourceDir == "" || s.RepoID == "" || s.CommonDir == "" ||
			filepath.Clean(s.SourceDir) != filepath.Clean(self.c.Git().RepoPaths.WorktreePath()) ||
			filepath.Clean(s.Checkout.Path) != filepath.Clean(self.c.Git().RepoPaths.WorktreePath()) {
			break
		}
		return worktreebackend.Source{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, Reference: s.Checkout.Reference}, nil
	}
	return worktreebackend.Source{}, errors.New(self.c.Tr.WorktreeBackendUnavailable)
}

func (self *WorktreeHelper) nativeDraft() (*nativeDraft, error) {
	if self.c.Embedded == nil || self.c.Embedded.Lifecycle == nil {
		return nil, worktreebackend.ErrMutationUnavailable
	}
	self.nativeMutex.Lock()
	stopped := self.nativeStopped
	self.nativeMutex.Unlock()
	if stopped {
		return nil, worktreebackend.ErrSessionClosed
	}
	if self.reposHelper.switchRefusedBecauseBusy() {
		return nil, worktreebackend.ErrSessionBusy
	}
	source, err := self.nativeSource()
	if err != nil {
		return nil, err
	}
	generation, state := self.c.State().GetRepoGeneration(), self.c.State().GetRepoState()
	static := self.c.Context().CurrentStatic()
	list, _ := static.(types.IListContext)
	selected := ""
	if list != nil {
		selected = list.GetSelectedItemId()
	}
	self.nativeMutex.Lock()
	self.nativeDraftID++
	draftID := self.nativeDraftID
	self.nativeRequest++
	if self.nativeCancel != nil {
		self.nativeCancel()
		self.nativeCancel = nil
	}
	self.nativeMutex.Unlock()
	draft := &nativeDraft{source: source, create: worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew}}
	draft.validSource = func() bool {
		self.nativeMutex.Lock()
		stopped := self.nativeStopped || self.nativeDraftID != draftID
		self.nativeMutex.Unlock()
		if stopped || self.c.State().GetRepoGeneration() != generation || self.c.State().GetRepoState() != state ||
			self.c.Context().CurrentStatic() != static || self.c.Git().RepoPaths.WorktreePath() != source.SourceDir {
			return false
		}
		current, err := self.nativeSource()
		return err == nil && current == source
	}
	draft.valid = func() bool {
		return draft.validSource() && (list == nil || list.GetSelectedItemId() == selected)
	}
	draft.cancel = func() error {
		draft.version++
		self.nativeMutex.Lock()
		if self.nativeDraftID == draftID {
			self.nativeDraftID++
			self.nativeRequest++
			if self.nativeCancel != nil {
				self.nativeCancel()
				self.nativeCancel = nil
			}
		}
		self.nativeMutex.Unlock()
		return nil
	}
	return draft, nil
}

// Attachment/import share exact inventory guards, without remove's registered,
// non-main, unlocked, or quiescence restrictions. Capabilities are checked by
// their callers; neither operation falls back to a raw mutator.
func (self *WorktreeHelper) nativeSelectedReason(row *models.Worktree, unavailable string) *types.DisabledReason {
	if reason := self.NativeDisabledReason(); reason != nil {
		return reason
	}
	refused := &types.DisabledReason{Text: unavailable}
	if self.c.Embedded == nil || row == nil || row.IsBare || row.IsPrunable || row.IsPathMissing || row.Selection == nil {
		return refused
	}
	s := row.Selection
	source, err := self.nativeSource()
	if err != nil || s.SourceDir != source.SourceDir || s.RepoID != source.RepoID || s.CommonDir != source.CommonDir ||
		s.Checkout.Path != row.Path || s.Checkout.Path == "" || s.Checkout.Reference == "" || !s.Checkout.Available || s.Checkout.Bare || s.Checkout.Prunable {
		return refused
	}
	return nil
}

func (self *WorktreeHelper) nativeSelectedDraft(row *models.Worktree, reason func(*models.Worktree) *types.DisabledReason) (*nativeDraft, error) {
	if disabled := reason(row); disabled != nil {
		return nil, errors.New(disabled.Text)
	}
	d, err := self.nativeDraft()
	if err != nil {
		return nil, err
	}
	target := cloneWorktreeSelection(row.Selection)
	target.SourceReference = d.source.Reference
	d.target = &target
	valid := d.valid
	d.valid = func() bool {
		if !valid() {
			return false
		}
		for _, current := range self.c.Model().Worktrees {
			if current.Path != target.Checkout.Path || reason(current) != nil {
				continue
			}
			s := cloneWorktreeSelection(current.Selection)
			s.SourceReference = target.SourceReference
			if (s.Checkout.ID == nil) != (target.Checkout.ID == nil) ||
				(s.Checkout.ID != nil && *s.Checkout.ID != *target.Checkout.ID) {
				return false
			}
			s.Checkout.ID = target.Checkout.ID
			return s == target
		}
		return false
	}
	return d, nil
}

// NativeNewWorktree is deliberately separate from the retained raw Git picker.
func (self *WorktreeHelper) NativeNewWorktree() error {
	draft, err := self.nativeDraft()
	if err != nil {
		return err
	}
	version := draft.version
	self.c.Prompt(types.PromptOpts{Title: self.c.Tr.NativeBranch, HandleClose: func() error {
		if draft.version != version {
			return nil
		}
		return draft.cancel()
	}, HandleConfirm: func(value string) error {
		if draft.version != version || !draft.valid() {
			return nil
		}
		draft.create.Branch = value
		draft.version++
		return self.nativeDraftMenu(draft)
	}})
	return nil
}

func (self *WorktreeHelper) NativeRemoveReason(row *models.Worktree) *types.DisabledReason {
	if reason := self.NativeDisabledReason(); reason != nil {
		return reason
	}
	if self.c.Embedded == nil {
		return nil
	}
	if row == nil || row.IsMain || row.IsCurrent || row.IsBare || row.IsPrunable || row.IsPathMissing || row.Selection == nil {
		return &types.DisabledReason{Text: self.c.Tr.NativeRemoveUnavailable}
	}
	s := row.Selection.Checkout
	if s.ID == nil || *s.ID == "" || s.Main || s.Bare || s.Prunable || s.Locked || !s.Available || s.Reference == "" {
		return &types.DisabledReason{Text: self.c.Tr.NativeRemoveUnavailable}
	}
	source, err := self.nativeSource()
	if err != nil || row.Selection.SourceDir != source.SourceDir || row.Selection.RepoID != source.RepoID ||
		row.Selection.CommonDir != source.CommonDir || s.Reference == source.Reference || s.Path != row.Path {
		return &types.DisabledReason{Text: self.c.Tr.NativeRemoveUnavailable}
	}
	return nil
}

func (self *WorktreeHelper) NativeRemoveWorktree(row *models.Worktree) error {
	if self.c.Embedded == nil {
		return worktreebackend.ErrMutationUnavailable
	}
	if reason := self.NativeRemoveReason(row); reason != nil {
		return errors.New(reason.Text)
	}
	draft, err := self.nativeDraft()
	if err != nil {
		return err
	}
	target := cloneWorktreeSelection(row.Selection)
	if target.SourceDir != draft.source.SourceDir || target.RepoID != draft.source.RepoID || target.CommonDir != draft.source.CommonDir ||
		target.Checkout.Reference == draft.source.Reference || target.Checkout.Path != row.Path {
		return errors.New(self.c.Tr.WorktreeSwitchSourceChanged)
	}
	target.SourceReference = draft.source.Reference
	draft.target = &target
	valid := draft.valid
	expected := target
	id := *target.Checkout.ID
	expected.Checkout.ID = nil
	draft.valid = func() bool {
		if !valid() {
			return false
		}
		for _, row := range self.c.Model().Worktrees {
			if row.Path != expected.Checkout.Path || row.Selection == nil {
				continue
			}
			current := *row.Selection
			if current.Checkout.ID == nil || *current.Checkout.ID != id {
				return false
			}
			current.Checkout.ID = nil
			current.SourceReference = expected.SourceReference
			return current == expected
		}
		return false
	}
	return self.nativeDraftMenu(draft)
}

func (self *WorktreeHelper) nativeDraftMenu(d *nativeDraft) error {
	if !d.valid() {
		return nil
	}
	version := d.version
	valid := func() bool { return d.version == version && d.valid() }
	back := func() error {
		if d.version != version {
			return nil
		}
		return d.cancel()
	}
	items := []*types.MenuItem{{Label: self.c.Tr.NativeBack, OnPress: back}}
	if d.target == nil {
		items = append(items, &types.MenuItem{Label: self.c.Tr.NativeMode + ": " + nativeDisplayText(string(d.create.Mode)), OnPress: func() error {
			if !valid() {
				return nil
			}
			d.version++
			if d.create.Mode == worktreebackend.BranchNew {
				d.create.Mode = worktreebackend.BranchExisting
				d.create.Base = ""
			} else {
				d.create.Mode = worktreebackend.BranchNew
			}
			return self.nativeDraftMenu(d)
		}})
		prompt := func(title string, field *string) *types.MenuItem {
			return &types.MenuItem{Label: title + ": " + nativeDisplayText(*field), OnPress: func() error {
				if !valid() {
					return nil
				}
				initial := nativeDisplayText(*field)
				self.c.Prompt(types.PromptOpts{Title: title, InitialContent: initial, AllowEmptyInput: true, HandleClose: back, HandleConfirm: func(value string) error {
					if !valid() {
						return nil
					}
					// An unchanged escaped prefill is still the original literal
					// value. Edited input is literal, never implicitly unquoted.
					if value != initial {
						*field = value
					}
					d.version++
					return self.nativeDraftMenu(d)
				}})
				return nil
			}}
		}
		items = append(items, prompt(self.c.Tr.NativeBranch, &d.create.Branch))
		if d.create.Mode == worktreebackend.BranchNew {
			items = append(items, prompt(self.c.Tr.NativeBase, &d.create.Base))
		}
		items = append(items, prompt(self.c.Tr.NativePath, &d.create.Path))
	} else {
		checkbox := func(label string, value bool, toggle func()) *types.MenuItem {
			widget := types.MenuWidgetCheckboxUnselected
			if value {
				widget = types.MenuWidgetCheckboxSelected
			}
			return &types.MenuItem{Label: label, Widget: widget, OnPress: func() error {
				if !valid() {
					return nil
				}
				toggle()
				d.version++
				return self.nativeDraftMenu(d)
			}}
		}
		items = append(items, checkbox(self.c.Tr.NativeQuiescent, d.remove.Quiescent, func() { d.remove.Quiescent = !d.remove.Quiescent }))
		items = append(items, checkbox(self.c.Tr.NativeForce, d.remove.Force, func() {
			d.remove.Force = !d.remove.Force
			d.remove.Quiescent = false
			d.remove.ForceLoss = false
		}))
		if d.remove.Force {
			items = append(items, checkbox(self.c.Tr.NativeForceLoss, d.remove.ForceLoss, func() { d.remove.ForceLoss = !d.remove.ForceLoss }))
		}
	}
	items = append(items, &types.MenuItem{Label: self.c.Tr.NativePreview, Keys: menuKey('p'), OnPress: func() error {
		if !valid() {
			return nil
		}
		return self.nativePreview(d)
	}})
	prompt := nativeDisplayText(d.source.SourceDir)
	if d.target != nil {
		prompt += "\n" + nativeDisplayText(d.target.Checkout.Path)
	}
	return self.c.Menu(types.CreateMenuOptions{
		Title: self.c.Tr.NativeWorktree, Prompt: prompt, Items: items, HideCancel: true, OnCancel: back,
		Skip: func() bool { return !valid() },
	})
}

func (self *WorktreeHelper) nativePreview(d *nativeDraft) error {
	if !d.valid() {
		return nil
	}
	if self.reposHelper.switchRefusedBecauseBusy() {
		return nil
	}
	if d.settings == nil && !d.attach && !d.track && !d.initialize && d.target != nil && (!d.remove.Quiescent || (d.remove.Force && !d.remove.ForceLoss)) {
		return errors.New(self.c.Tr.NativeAcknowledgements)
	}
	backend, ok := self.c.Embedded.Worktrees.(worktreebackend.Lifecycle)
	if !ok {
		return worktreebackend.ErrMutationUnavailable
	}
	source, create, remove, version := d.source, d.create, d.remove, d.version
	attach, track, relativePath := d.attach, d.track, d.relativePath
	initialize := d.initialize
	isSettings := d.settings != nil
	var settings nativeSettingsDraft
	if isSettings {
		settings = *d.settings
	}
	var target worktreebackend.Selection
	hasTarget := d.target != nil
	if hasTarget {
		target = cloneWorktreeSelection(d.target)
	}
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
	self.nativeWorkers.Add(1)
	self.nativeMutex.Unlock()
	go utils.Safe(func() {
		defer self.nativeWorkers.Done()
		defer cancel()
		var preparation worktreebackend.Preparation
		var err error
		if ctx.Err() != nil {
			return
		}
		if isSettings && self.c.Embedded.Lifecycle.Generation() != settings.generation {
			return
		}
		if settings.snapshot != nil {
			if preparer, ok := self.c.Embedded.Worktrees.(worktreebackend.Settings); ok {
				if settings.document == "placement" {
					preparation, err = preparer.PreparePlacement(ctx, settings.snapshot, settings.value)
				} else if settings.document == "labels" && hasTarget {
					preparation, err = preparer.PrepareLabel(ctx, settings.snapshot, target, settings.value)
				} else {
					err = worktreebackend.ErrMutationUnavailable
				}
			} else {
				err = worktreebackend.ErrMutationUnavailable
			}
		} else if isSettings {
			err = worktreebackend.ErrMutationUnavailable
		} else if initialize {
			if preparer, ok := self.c.Embedded.Worktrees.(worktreebackend.PrivateStoreInitializer); ok {
				preparation, err = preparer.PrepareInitialize(ctx, target)
			} else {
				err = worktreebackend.ErrMutationUnavailable
			}
		} else if track {
			if preparer, ok := self.c.Embedded.Worktrees.(worktreebackend.TrackPreparer); ok {
				preparation, err = preparer.PrepareTrack(ctx, target, relativePath)
			} else {
				err = worktreebackend.ErrMutationUnavailable
			}
		} else if attach {
			if preparer, ok := self.c.Embedded.Worktrees.(worktreebackend.AttachmentPreparer); ok {
				preparation, err = preparer.PrepareAttach(ctx, target)
			} else {
				err = worktreebackend.ErrMutationUnavailable
			}
		} else if hasTarget {
			preparation, err = backend.PrepareRemove(ctx, target, remove)
		} else {
			preparation, err = backend.PrepareCreate(ctx, source, create)
		}
		if ctx.Err() != nil {
			return
		}
		if isSettings && self.c.Embedded.Lifecycle.Generation() != settings.generation {
			return
		}
		self.c.OnUIThreadBackground(func() error {
			self.nativeMutex.Lock()
			stale := self.nativeStopped || self.nativeRequest != request
			self.nativeMutex.Unlock()
			if stale || d.version != version || !d.valid() || self.c.Embedded.Lifecycle.Busy() {
				return nil
			}
			if err != nil {
				message := self.c.Tr.NativePreviewError + ": " + nativeDiagnosticText(err.Error())
				if track {
					message += "\n" + self.c.Tr.NativeTrackLimits
				} else if initialize {
					message += "\n" + self.c.Tr.NativeInitializeLimits
				}
				return errors.New(message)
			}
			if preparation.Outcome != nil {
				return self.nativeOutcome(*preparation.Outcome, nil)
			}
			if preparation.Review == nil {
				return errors.New(self.c.Tr.WorktreeBackendUnavailable)
			}
			return self.nativeReview(d, preparation.Review)
		})
	})
	return nil
}

func (self *WorktreeHelper) nativeReview(d *nativeDraft, review worktreebackend.Review) error {
	summary := worktreebackend.CloneReviewSummary(review.Summary())
	version := d.version
	consumed := false
	back := func() error {
		if consumed {
			return nil
		}
		consumed = true
		if d.version != version {
			return nil
		}
		if d.attach || d.track || d.initialize {
			return d.cancel()
		}
		d.version++
		if d.settings != nil {
			return self.nativeSettingsMenu(d)
		}
		return self.nativeDraftMenu(d)
	}
	lines := []string{
		self.c.Tr.NativeAction + ": " + nativeDisplayText(summary.Action),
		self.c.Tr.NativeSource + ": " + nativeDisplayText(summary.Operation.Source.SourceDir),
		self.c.Tr.NativeTarget + ": " + nativeDisplayText(summary.Path),
	}
	if summary.Action == "create" {
		lines = append(lines, self.c.Tr.NativeBranchMode+": "+nativeDisplayText(string(summary.BranchMode)), self.c.Tr.NativeBranch+": "+nativeDisplayText(summary.Branch))
		if summary.BranchMode == worktreebackend.BranchNew {
			lines = append(lines, self.c.Tr.NativeBaseCommit+": "+nativeDisplayText(summary.BaseCommit))
		}
	}
	if summary.Action == "remove" {
		lines = append(lines, self.c.Tr.NativeForceState+": "+strconv.FormatBool(summary.Force), self.c.Tr.NativeQuietState+": "+strconv.FormatBool(summary.Quiescent))
	}
	for _, warning := range summary.Warnings {
		lines = append(lines, self.c.Tr.NativeWarnings+": "+nativeDisplayText(warning))
	}
	if summary.Settings != nil {
		lines = append(lines, self.nativeSettingsReviewLines(summary)...)
	} else if summary.Initialize != nil {
		lines = append(lines, self.nativeInitializeReviewLines(summary)...)
	} else if summary.Track != nil {
		lines = append(lines, self.nativeTrackReviewLines(summary)...)
	} else if summary.Attachment != nil {
		lines = append(lines, self.nativeAttachReviewLines(summary)...)
	} else {
		lines = append(lines, self.c.Tr.NativeOperation+": "+nativeDisplayText(summary.Operation.OperationID))
	}
	lines = append(lines, self.c.Tr.NativeReviewKeys)
	return self.c.Menu(types.CreateMenuOptions{
		Title: self.c.Tr.NativeReview, HideCancel: true, ExplicitReview: true,
		Skip:     func() bool { return consumed || d.version != version || !d.valid() },
		Prompt:   strings.Join(lines, "\n"),
		OnCancel: back,
		Items: []*types.MenuItem{
			{Label: self.c.Tr.NativeBack, OnPress: back},
			{Label: self.c.Tr.NativeApply, OnPress: func() error {
				if consumed {
					return worktreebackend.ErrReviewConsumed
				}
				consumed = true
				if d.version != version || !d.valid() {
					return nil
				}
				if self.reposHelper.switchRefusedBecauseBusy() {
					return nil
				}
				notify := make(chan worktreebackend.Result, 1)
				session := self.c.Embedded.Lifecycle
				// Pause synchronously before admission: Apply can run immediately.
				self.c.PauseBackgroundRefreshes(true)
				message := self.c.Tr.AddingWorktree
				if d.settings != nil {
					message = self.c.Tr.NativeSettingsSaving
				} else if summary.Action == "remove" {
					message = self.c.Tr.RemovingWorktree
				} else if d.attach {
					message = self.c.Tr.NativeAttaching
				} else if d.track {
					message = self.c.Tr.NativeTracking
				} else if d.initialize {
					message = self.c.Tr.NativeInitializing
				}
				hide := self.c.ShowWaitingStatus(message)
				if err := session.Admit(review, notify); err != nil {
					hide()
					self.c.PauseBackgroundRefreshes(false)
					return err
				}
				if d.settings != nil {
					d.version++
				}
				done := session.Done()
				// The session owns Apply. This joinable observer owns only the pause
				// and status, which must survive helper reset and ordinary quit.
				self.nativeMutex.Lock()
				self.nativeWorkers.Add(1)
				self.nativeMutex.Unlock()
				go utils.Safe(func() {
					defer self.nativeWorkers.Done()
					<-done
					result := <-notify
					hide()
					self.c.PauseBackgroundRefreshes(false)
					self.c.OnUIThreadBackground(func() error {
						if !d.validSource() {
							return nil
						}
						self.c.Refresh(types.RefreshOptions{Scope: []types.RefreshableView{types.WORKTREES, types.BRANCHES, types.FILES}})
						return self.nativeOutcome(result.Outcome, result.Err)
					})
				})
				return nil
			}},
		},
	})
}

func (self *WorktreeHelper) nativeOutcome(outcome worktreebackend.Outcome, err error) error {
	lines := []string{
		self.c.Tr.NativeAction + ": " + nativeDisplayText(outcome.Action), self.c.Tr.NativeSource + ": " + nativeDisplayText(outcome.Operation.Source.SourceDir),
		self.c.Tr.NativeOperation + ": " + nativeDisplayText(outcome.Operation.OperationID), self.c.Tr.NativeDisposition + ": " + nativeDisplayText(outcome.Disposition),
	}
	if outcome.SessionLocal {
		lines = []string{self.c.Tr.NativeAction + ": " + nativeDisplayText(outcome.Action), self.c.Tr.NativeSessionReview + ": " + nativeDisplayText(outcome.SessionKey), self.c.Tr.NativeSource + ": " + nativeDisplayText(outcome.Operation.Source.SourceDir), self.c.Tr.NativeTarget + ": " + nativeDisplayText(outcome.TargetPath), self.c.Tr.NativeDisposition + ": " + nativeDisplayText(outcome.Disposition)}
		if outcome.Action == "settings" || outcome.SettingsEffects != nil {
			lines = append(lines, self.nativeSettingsEffectLines(outcome.SettingsEffects)...)
		} else if outcome.Action == "initialize" || outcome.InitializeEffects != nil {
			lines = append(lines, self.nativeInitializeEffectLines(outcome.InitializeEffects)...)
		} else if outcome.Action == "track" || outcome.TrackEffects != nil {
			lines = append(lines, self.nativeTrackEffectLines(outcome.TrackEffects)...)
		} else {
			lines = append(lines, self.nativeAttachEffectLines(outcome.AttachmentEffects)...)
		}
	}
	if outcome.Receipt != nil && outcome.Receipt.Path != "" {
		lines = append(lines, self.c.Tr.NativeTarget+": "+nativeDisplayText(outcome.Receipt.Path))
	}
	if outcome.Unconfirmed {
		lines = append(lines, self.c.Tr.NativeUnknown)
	}
	if outcome.Phases != nil {
		p := outcome.Phases
		lines = append(lines, "Git: "+nativeDisplayText(p.Git), self.c.Tr.NativeAttachment+": "+nativeDisplayText(p.Attachment), self.c.Tr.NativeSetup+": "+nativeDisplayText(p.Setup), self.c.Tr.NativePresentation+": "+nativeDisplayText(p.Presentation))
	}
	if outcome.Error != nil {
		lines = append(lines, nativeDiagnosticText(outcome.Error.Code+": "+outcome.Error.Message))
	}
	if outcome.Diagnostic != "" {
		lines = append(lines, nativeDiagnosticText(outcome.Diagnostic))
	}
	if err != nil {
		lines = append(lines, self.c.Tr.NativeApplyError)
	}
	for _, warning := range outcome.Warnings {
		lines = append(lines, self.c.Tr.NativeWarnings+": "+nativeDisplayText(warning))
	}
	lines = append([]string{self.c.Tr.NativeOutcomeKeys}, lines...)
	return self.c.Menu(types.CreateMenuOptions{
		Title: self.c.Tr.NativeOutcome, Prompt: strings.Join(lines, "\n"), HideCancel: true, ScrollablePrompt: true,
		Items: []*types.MenuItem{{Label: self.c.Tr.NativeBack, OnPress: func() error { return nil }}},
	})
}

// Only the root's human-readable error/diagnostic is rendered, never its response
// envelope or private evidence. Bound input before escaping terminal controls.
func nativeDiagnosticText(value string) string {
	const maxBytes = 2048
	suffix := ""
	if len(value) > maxBytes {
		value = value[:maxBytes]
		suffix = "..."
	}
	return nativeDisplayText(value) + suffix
}

// Identities are escaped in full, never shortened like diagnostic prose.
func nativeDisplayText(value string) string {
	quoted := strconv.QuoteToASCII(value)
	return quoted[1 : len(quoted)-1]
}
