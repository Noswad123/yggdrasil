package controllers

import (
	"path/filepath"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands"
	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/gui/controllers/helpers"
	"github.com/jesseduffield/lazygit/pkg/gui/filetree"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
)

func TestPathContainsWorktree(t *testing.T) {
	for _, s := range []struct {
		path, worktree string
		want           bool
	}{
		{"parent", "parent/nested/linked", true},
		{"parent/nested/linked", "parent/nested/linked", true},
		{"parent/./nested/..", "parent/nested/linked", true},
		{"parent", "parent-other/linked", false},
		{"parent/nested/linked/file", "parent/nested/linked", false},
		{"parent/nested", "parent/linked", false},
	} {
		t.Run(s.path+":"+s.worktree, func(t *testing.T) {
			assert.Equal(t, s.want, pathContainsWorktree(filepath.FromSlash(s.path), filepath.FromSlash(s.worktree)))
		})
	}
}

type protectedWorktreeGUI struct {
	types.IGuiCommon
	model *types.Model
}

func (g *protectedWorktreeGUI) Git() *commands.GitCommand {
	return &commands.GitCommand{RepoPaths: &git_commands.RepoPaths{}}
}

func (g *protectedWorktreeGUI) Model() *types.Model {
	if g.model != nil {
		return g.model
	}
	return &types.Model{Worktrees: []*models.Worktree{{Path: filepath.FromSlash("nested/linked")}}, WorktreesAvailable: true}
}

func TestEmbeddedFileRemovalRefusesUnavailableInventory(t *testing.T) {
	model := &types.Model{}
	model.SetWorktrees([]*models.Worktree{{Path: "elsewhere/linked"}}, nil)
	gui := &protectedWorktreeGUI{model: model}
	controller := &FilesController{c: &ControllerCommon{HelperCommon: &helpers.HelperCommon{
		Common: &common.Common{Embedded: &worktreebackend.Services{}}, IGuiCommon: gui,
	}}}
	tree := filetree.BuildFlatTreeFromFiles([]*models.File{{Path: "ordinary"}}, false, filetree.NodeSortComparator[models.File]("alphabetical", false))
	node := filetree.NewFileNode(tree.Children[0])
	assert.Equal(t, "ordinary", node.GetPath())
	assert.False(t, controller.protectsWorktree([]*filetree.FileNode{node}))
	model.WorktreesAvailable = false
	assert.True(t, controller.protectsWorktree([]*filetree.FileNode{node}))
	assert.ErrorIs(t, controller.remove([]*filetree.FileNode{node}), worktreebackend.ErrMutationUnavailable)
}

func TestEmbeddedFileRemovalProtectsWorktreeAncestor(t *testing.T) {
	controller := &FilesController{c: &ControllerCommon{HelperCommon: &helpers.HelperCommon{
		Common: &common.Common{Embedded: &worktreebackend.Services{}}, IGuiCommon: &protectedWorktreeGUI{},
	}}}
	// This directory has no IsWorktree leaf. Its inventory descendant must
	// still block the ordinary recursive-file-removal menu and callbacks.
	node := filetree.NewFileNode(&filetree.Node[models.File]{Children: []*filetree.Node[models.File]{{File: &models.File{Path: "ordinary"}}}})
	assert.ErrorIs(t, controller.remove([]*filetree.FileNode{node}), worktreebackend.ErrMutationUnavailable)
}
