package helpers

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

type nativeSettingsDraft struct {
	snapshot    worktreebackend.SettingsSnapshot
	summary     worktreebackend.SettingsSummary
	document    string
	value       string
	labelReason *types.DisabledReason
	generation  uint64
}

func (self *WorktreeHelper) NativeSettingsReason() *types.DisabledReason {
	if self.c.Embedded == nil {
		return &types.DisabledReason{Text: self.c.Tr.NativeSettingsUnavailable}
	}
	if reason := self.NativeDisabledReason(); reason != nil {
		return reason
	}
	if _, ok := self.c.Embedded.Worktrees.(worktreebackend.Settings); !ok {
		return &types.DisabledReason{Text: self.c.Tr.NativeSettingsUnavailable}
	}
	if self.c.GocuiGui().Busy() {
		return &types.DisabledReason{Text: self.c.Tr.NativeSettingsBusy}
	}
	return nil
}

func (self *WorktreeHelper) NativeSettings(row *models.Worktree) error {
	if reason := self.NativeSettingsReason(); reason != nil {
		return errors.New(reason.Text)
	}
	labelReason := self.nativeSelectedReason(row, self.c.Tr.NativeSettingsUnavailable)
	var d *nativeDraft
	var err error
	if labelReason == nil {
		d, err = self.nativeSelectedDraft(row, func(row *models.Worktree) *types.DisabledReason {
			return self.nativeSelectedReason(row, self.c.Tr.NativeSettingsUnavailable)
		})
	} else {
		d, err = self.nativeDraft()
	}
	if err != nil {
		return err
	}
	session := self.c.Embedded.Lifecycle
	generation := session.Generation()
	valid := d.valid
	d.valid = func() bool { return session.Generation() == generation && !session.Busy() && valid() }
	d.settings = &nativeSettingsDraft{labelReason: labelReason, generation: generation}
	backend := self.c.Embedded.Worktrees.(worktreebackend.Settings)
	source, version := d.source, d.version
	self.nativeMutex.Lock()
	if self.nativeStopped {
		self.nativeMutex.Unlock()
		return nil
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
		if ctx.Err() != nil || session.Generation() != generation || session.Busy() {
			return
		}
		snapshot, readErr := backend.ReadSettings(ctx, source)
		if ctx.Err() != nil || session.Generation() != generation || session.Busy() {
			return
		}
		var summary worktreebackend.SettingsSummary
		if snapshot != nil {
			summary = worktreebackend.CloneSettingsSummary(snapshot.Summary())
		}
		self.c.OnUIThreadBackground(func() error {
			self.nativeMutex.Lock()
			stale := self.nativeStopped || self.nativeRequest != request
			self.nativeMutex.Unlock()
			if stale || d.version != version || !d.valid() {
				return nil
			}
			if readErr != nil {
				return errors.New(self.c.Tr.NativeSettingsUnavailable + ": " + nativeDiagnosticText(readErr.Error()))
			}
			if snapshot == nil || summary.Source != source {
				return errors.New(self.c.Tr.NativeSettingsUnavailable)
			}
			d.settings.snapshot, d.settings.summary = snapshot, summary
			return self.nativeSettingsMenu(d)
		})
	})
	return nil
}

func (self *WorktreeHelper) nativeSettingsMenu(d *nativeDraft) error {
	if !d.valid() {
		return nil
	}
	s, tr, version := d.settings, self.c.Tr, d.version
	valid := func() bool { return d.version == version && d.valid() }
	back := func() error {
		if d.version != version {
			return nil
		}
		return d.cancel()
	}
	items := []*types.MenuItem{{Label: tr.NativeBack, OnPress: back}}
	var current []string
	field := func(document, name, title, value, diagnostic string, ready bool, reason *types.DisabledReason) {
		if !ready || diagnostic != "" {
			text := tr.NativeSettingsUnavailable
			if diagnostic != "" {
				text += ": " + nativeDiagnosticText(diagnostic)
			}
			reason = &types.DisabledReason{Text: text}
		}
		format := func(value, status string) string {
			if reason != nil {
				return utils.ResolvePlaceholderString(tr.NativeSettingsFieldError, map[string]string{"field": name, "error": reason.Text})
			}
			display := tr.NativeSettingsNoLabel
			if document == "placement" {
				display = tr.NativeSettingsSibling
				if value != "" {
					display = utils.ResolvePlaceholderString(tr.NativeSettingsCustomRoot, map[string]string{"path": nativeDisplayText(value)})
				}
			} else if value != "" {
				display = strconv.QuoteToASCII(value)
			}
			return utils.ResolvePlaceholderString(tr.NativeSettingsField, map[string]string{"field": name, "status": status, "value": display})
		}
		current = append(current, format(value, tr.NativeSettingsCurrent))
		status := tr.NativeSettingsCurrent
		if s.document == document && s.value != value {
			value, status = s.value, tr.NativeSettingsUnsaved
		}
		label := format(value, status)
		items = append(items, &types.MenuItem{Label: label, DisabledReason: reason, OnPress: func() error {
			if !valid() || reason != nil {
				return nil
			}
			initial := nativeDisplayText(value)
			self.c.Prompt(types.PromptOpts{Title: title, InitialContent: initial, AllowEmptyInput: true, PreserveWhitespace: true, HandleClose: back, HandleConfirm: func(input string) error {
				if !valid() {
					return nil
				}
				// Preserve the literal behind an unchanged escaped prefill.
				if input != initial {
					value = input
				}
				s.document, s.value = document, value
				d.version++
				return self.nativeSettingsMenu(d)
			}})
			return nil
		}})
	}
	field("placement", tr.NativeSettingsPlacementName, tr.NativeSettingsPlacement, s.summary.Placement.Root, s.summary.Placement.Error, s.summary.Placement.Ready, nil)
	label := ""
	labelReason := s.labelReason
	if d.target != nil {
		label = s.summary.Labels.Values[d.target.Checkout.Reference]
	} else if labelReason == nil {
		labelReason = &types.DisabledReason{Text: tr.NativeSettingsUnavailable}
	}
	field("labels", tr.NativeSettingsLabelName, tr.NativeSettingsLabel, label, s.summary.Labels.Error, s.summary.Labels.Ready, labelReason)
	if s.document != "" {
		items = append(items, &types.MenuItem{Label: tr.NativeSettingsSave + ": " + nativeDisplayText(s.document), OnPress: func() error {
			if !valid() {
				return nil
			}
			return self.nativePreview(d)
		}})
	}
	prompt := strings.Join(current, "\n") + "\n" + nativeDisplayText(d.source.SourceDir)
	if d.target != nil {
		prompt += "\n" + nativeDisplayText(d.target.Checkout.Path)
	}
	prompt += "\n" + tr.NativeSettingsLimits
	return self.c.Menu(types.CreateMenuOptions{Title: tr.NativeSettings, Prompt: prompt, Items: items, HideCancel: true, OnCancel: back, Skip: func() bool { return !valid() }})
}

func (self *WorktreeHelper) nativeSettingsReviewLines(summary worktreebackend.ReviewSummary) []string {
	s, tr := summary.Settings, self.c.Tr
	return []string{
		tr.NativeSessionReview + ": " + nativeDisplayText(summary.SessionKey),
		tr.NativeSettingsDocument + ": " + nativeDisplayText(s.Document),
		tr.NativeSettingsDocumentPath + ": " + nativeDisplayText(s.DocumentPath),
		tr.NativeTrackCheckout + ": " + nativeDisplayText(s.CheckoutDir),
		tr.NativeDetailsReference + ": " + nativeDisplayText(summary.CheckoutRef),
		tr.NativeSettingsPrevious + ": " + nativeDisplayText(s.Previous),
		tr.NativeSettingsValue + ": " + nativeDisplayText(s.Value),
		tr.NativeAttachStateRoot + ": " + nativeDisplayText(s.StateRoot),
		tr.NativeAttachInitLifecycle + ": " + strconv.FormatBool(s.InitLifecycle),
		tr.NativeSettingsLimits,
	}
}

func (self *WorktreeHelper) nativeSettingsEffectLines(e *worktreebackend.SettingsEffects) []string {
	tr := self.c.Tr
	if e == nil {
		return []string{tr.NativeSettingsEffectsUnknown}
	}
	return []string{
		tr.NativeSettingsDocument + ": " + nativeDisplayText(e.Document),
		tr.NativeSettingsPublication + ": " + nativeDisplayText(e.Publication),
		tr.NativeSettingsNamespace + ": " + strconv.FormatBool(e.NamespaceInitialized),
	}
}
