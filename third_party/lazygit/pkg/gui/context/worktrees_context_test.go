package context

import (
	"testing"

	"github.com/jesseduffield/lazygit/pkg/commands/models"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type worktreeSearchGUI struct {
	types.IGuiCommon
	model *types.Model
}

func (g *worktreeSearchGUI) Model() *types.Model { return g.model }
func (g *worktreeSearchGUI) Views() types.Views  { return types.Views{} }

func TestWorktreeLabelSearchPreservesSelectionIdentity(t *testing.T) {
	for _, fuzzy := range []bool{false, true} {
		t.Run(map[bool]string{false: "substring", true: "fuzzy"}[fuzzy], func(t *testing.T) {
			checkout := worktreebackend.Checkout{Path: "/linked/topic", Reference: "physical"}
			row := &models.Worktree{
				Path: checkout.Path, Name: "topic", Branch: "feature", NativeLabel: "Release candidate",
				Selection: &worktreebackend.Selection{SourceDir: "/main", RepoID: "repo", Checkout: checkout},
			}
			other := &models.Worktree{Path: "/main", Name: "main", Branch: "master"}
			gui := &worktreeSearchGUI{model: &types.Model{Worktrees: []*models.Worktree{other, row}}}
			ctx := NewWorktreesContext(&ContextCommon{IGuiCommon: gui})
			ctx.SetFilter("Release", fuzzy)
			require.Equal(t, []*models.Worktree{row}, ctx.GetFilteredList())
			ctx.SetSelection(0)
			assert.Same(t, row, ctx.GetSelected())
			assert.Equal(t, checkout.Path, ctx.GetSelectedItemId())
			assert.Equal(t, checkout, ctx.GetSelected().Selection.Checkout)
			row.NativeLabel = "Renamed label"
			ctx.SetFilter("Renamed", fuzzy)
			assert.Equal(t, checkout.Path, ctx.GetSelectedItemId())
			assert.Equal(t, checkout, ctx.GetSelected().Selection.Checkout)
			ctx.ClearFilter()
			assert.Same(t, row, ctx.GetSelected())
			assert.Equal(t, 1, ctx.GetSelectedLineIdx())
			for _, term := range []string{"topic", "feature"} {
				ctx.SetFilter(term, fuzzy)
				assert.Equal(t, []*models.Worktree{row}, ctx.GetFilteredList())
				ctx.SetSelection(0)
				ctx.ClearFilter()
			}
		})
	}
}
