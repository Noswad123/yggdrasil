package controllers

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/style"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
)

type WorktreesController struct {
	baseController
	*ListControllerTrait[*models.Worktree]
	c *ControllerCommon
}

var _ types.IController = &WorktreesController{}

func NewWorktreesController(
	c *ControllerCommon,
) *WorktreesController {
	return &WorktreesController{
		baseController: baseController{},
		ListControllerTrait: NewListControllerTrait(
			c,
			c.Contexts().Worktrees,
			c.Contexts().Worktrees.GetSelected,
			c.Contexts().Worktrees.GetSelectedItems,
		),
		c: c,
	}
}

func (self *WorktreesController) GetKeybindings(opts types.KeybindingsOpts) []*types.Binding {
	bindings := []*types.Binding{
		{
			Keys:              opts.GetKeys(opts.Config.Universal.New),
			Handler:           self.add,
			GetDisabledReason: self.c.Helpers().Worktree.NativeDisabledReason,
			Description:       self.c.Tr.NewWorktree,
			DisplayOnScreen:   true,
		},
		{
			Keys:              opts.GetKeys(opts.Config.Universal.Select),
			Handler:           self.withItem(self.enter),
			GetDisabledReason: self.require(self.singleItemSelected(), self.canSwitch),
			Description:       self.c.Tr.Switch,
			Tooltip:           self.c.Tr.SwitchToWorktreeTooltip,
			DisplayOnScreen:   true,
		},
		{
			Keys:              opts.GetKeys(opts.Config.Universal.GoInto),
			Handler:           self.withItem(self.enter),
			GetDisabledReason: self.require(self.singleItemSelected(), self.canSwitch),
		},
		{
			Keys:              opts.GetKeys(opts.Config.Universal.OpenFile),
			Handler:           self.withItem(self.open),
			GetDisabledReason: self.require(self.singleItemSelected()),
			Description:       self.c.Tr.OpenInEditor,
		},
		{
			Keys:    opts.GetKeys(opts.Config.Universal.Remove),
			Handler: self.withItem(self.remove),
			GetDisabledReason: self.require(self.singleItemSelected(), func() *types.DisabledReason {
				return self.c.Helpers().Worktree.NativeRemoveReason(self.context().GetSelected())
			}),
			Description:     self.c.Tr.Remove,
			Tooltip:         self.c.Tr.RemoveWorktreeTooltip,
			DisplayOnScreen: true,
		},
	}

	if self.c.Embedded != nil {
		bindings = append(bindings, &types.Binding{
			Keys:              opts.GetKeys(opts.Config.Worktrees.Settings),
			Handler:           func() error { return self.c.Helpers().Worktree.NativeSettings(self.context().GetSelected()) },
			GetDisabledReason: self.c.Helpers().Worktree.NativeSettingsReason,
			Description:       self.c.Tr.NativeSettings,
			DisplayOnScreen:   true,
		})
		bindings = append(bindings, &types.Binding{
			Keys:    opts.GetKeys(opts.Config.Worktrees.Attach),
			Handler: self.withItem(self.c.Helpers().Worktree.NativeAttach),
			GetDisabledReason: self.require(self.singleItemSelected(), func() *types.DisabledReason {
				return self.c.Helpers().Worktree.NativeAttachReason(self.context().GetSelected())
			}),
			Description:     self.c.Tr.NativeAttach,
			DisplayOnScreen: true,
		})
		bindings = append(bindings, &types.Binding{
			Keys:    opts.GetKeys(opts.Config.Worktrees.Track),
			Handler: self.withItem(self.c.Helpers().Worktree.NativeTrack),
			GetDisabledReason: self.require(self.singleItemSelected(), func() *types.DisabledReason {
				return self.c.Helpers().Worktree.NativeTrackReason(self.context().GetSelected())
			}),
			Description:     self.c.Tr.NativeTrack,
			Tooltip:         self.c.Tr.NativeTrackLimits,
			DisplayOnScreen: true,
		})
		bindings = append(bindings, &types.Binding{
			Keys:    opts.GetKeys(opts.Config.Worktrees.Initialize),
			Handler: self.withItem(self.c.Helpers().Worktree.NativeInitialize),
			GetDisabledReason: self.require(self.singleItemSelected(), func() *types.DisabledReason {
				return self.c.Helpers().Worktree.NativeInitializeReason(self.context().GetSelected())
			}),
			Description:     self.c.Tr.NativeInitialize,
			Tooltip:         self.c.Tr.NativeInitializeLimits,
			DisplayOnScreen: true,
		})
		bindings = append(bindings, &types.Binding{
			Keys:              opts.GetKeys(opts.Config.Worktrees.Inspect),
			Handler:           self.c.Helpers().Worktree.NativeInspectOperation,
			GetDisabledReason: self.c.Helpers().Worktree.NativeInspectReason,
			Description:       self.c.Tr.NativeInspectTitle,
			DisplayOnScreen:   true,
		})
	}
	return bindings
}

func (self *WorktreesController) GetOnRenderToMain() func() {
	return func() {
		var task types.UpdateTask
		worktree := self.context().GetSelected()
		if self.c.Embedded != nil {
			self.c.Helpers().Worktree.RenderNativeDetails(worktree)
			return
		}
		if worktree == nil {
			task = types.NewRenderStringTask(self.c.Tr.NoWorktreesThisRepo)
		} else {
			main := ""
			if worktree.IsMain {
				main = style.FgDefault.Sprintf(" %s", self.c.Tr.MainWorktree)
			}

			missing := ""
			if worktree.IsPathMissing {
				missing = style.FgRed.Sprintf(" %s", self.c.Tr.MissingWorktree)
			}
			if worktree.IsBare {
				missing += style.FgRed.Sprint(" " + self.c.Tr.BareWorktree)
			}
			if worktree.IsPrunable {
				missing += style.FgRed.Sprint(" " + self.c.Tr.PrunableWorktree)
			}

			var builder strings.Builder
			w := tabwriter.NewWriter(&builder, 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintf(w, "%s:\t%s%s\n", self.c.Tr.Name, style.FgGreen.Sprint(worktree.Name), main)
			branch := style.FgYellow.Sprint(worktree.Branch)
			if worktree.Branch == "" && worktree.Head != "" {
				branch = style.FgYellow.Sprintf("HEAD detached at %s", utils.ShortHash(worktree.Head))
			}
			_, _ = fmt.Fprintf(w, "%s:\t%s\n", self.c.Tr.Branch, branch)
			_, _ = fmt.Fprintf(w, "%s:\t%s%s\n", self.c.Tr.Path, style.FgCyan.Sprint(worktree.Path), missing)
			_ = w.Flush()

			task = types.NewRenderStringTask(builder.String())
		}

		self.c.RenderToMainViews(types.RefreshMainOpts{
			Pair: self.c.MainViewPairs().Normal,
			Main: &types.ViewUpdateOpts{
				Title: self.c.Tr.WorktreeTitle,
				Task:  task,
			},
		})
	}
}

func (self *WorktreesController) add() error {
	if self.c.Embedded != nil {
		return self.c.Helpers().Worktree.NativeNewWorktree()
	}
	return self.c.Helpers().Worktree.NewWorktree()
}

func (self *WorktreesController) canSwitch() *types.DisabledReason {
	worktree := self.context().GetSelected()
	if worktree == nil {
		return nil
	}
	return self.c.Helpers().Worktree.SwitchDisabledReason(worktree)
}

func (self *WorktreesController) remove(worktree *models.Worktree) error {
	if self.c.Embedded != nil {
		return self.c.Helpers().Worktree.NativeRemoveWorktree(worktree)
	}
	return self.c.Helpers().BranchesHelper.RemoveWorktreeMenu(worktree)
}

func (self *WorktreesController) GetOnDoubleClick() func() error {
	return self.withItemGraceful(self.enter)
}

func (self *WorktreesController) enter(worktree *models.Worktree) error {
	return self.c.Helpers().Worktree.Switch(worktree, context.WORKTREES_CONTEXT_KEY)
}

func (self *WorktreesController) open(worktree *models.Worktree) error {
	return self.c.Helpers().Files.OpenDirInEditor(worktree.Path)
}

func (self *WorktreesController) context() *context.WorktreesContext {
	return self.c.Contexts().Worktrees
}
