package gocui_test

import (
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/controllers"
	"github.com/jesseduffield/lazygit/pkg/gui/controllers/helpers"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/stefanhaller/tcell/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mouseReviewManager struct{ types.IContextMgr }

func (*mouseReviewManager) Pop() {}

type mouseReviewGUI struct {
	types.IGuiCommon
	views types.Views
	tree  *guiContext.ContextTree
}

func (g *mouseReviewGUI) Views() types.Views                { return g.views }
func (g *mouseReviewGUI) Context() types.IContextMgr        { return &mouseReviewManager{} }
func (g *mouseReviewGUI) Contexts() *guiContext.ContextTree { return g.tree }

// Exercise actual tcell press/release/double-click decoding, not just the
// controller's callback. No repository, process cwd, or user configuration.
func TestNativeReviewActualDoubleClickOnlyAppliesOnApplyRow(t *testing.T) {
	gocui.ResetMouseStateForTest()
	t.Cleanup(gocui.ResetMouseStateForTest)
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
	require.NoError(t, err)
	defer g.Close()
	g.SetManager(gocui.ManagerFunc(func(*gocui.Gui) error { return nil }))
	view, _ := g.SetView("review", 0, 0, 40, 10, 0)
	filter, _ := g.SetView("filter", 45, 0, 60, 10, 0)
	_, err = g.SetCurrentView("review")
	require.NoError(t, err)
	driver := &mouseReviewGUI{views: types.Views{Menu: view, MenuFilter: filter}}
	cmn := common.NewDummyCommon()
	menu := guiContext.NewMenuContext(&guiContext.ContextCommon{Common: cmn, IGuiCommon: driver})
	driver.tree = &guiContext.ContextTree{Menu: menu}
	approved := 0
	menu.SetMenuItems([]*types.MenuItem{
		{Label: "Back", OnPress: func() error { return nil }},
		{Label: "APPLY", OnPress: func() error { approved++; return nil }},
	}, nil)
	menu.SetExplicitReview(true)
	c := &controllers.ControllerCommon{HelperCommon: &helpers.HelperCommon{Common: cmn, IGuiCommon: driver, IGetContexts: driver}}
	controller := controllers.NewMenuController(c, nil)
	g.InterceptKey = menu.HandleReviewKey
	menu.SetSelection(1)
	// Deliberately collide generic confirm/navigation bindings with physical
	// Enter/Space. None may approve the selected APPLY row.
	for _, key := range []gocui.Key{gocui.NewKeyName(gocui.KeyEnter), gocui.NewKeyRune(' '), gocui.NewKeyRune('a'), gocui.NewKeyName(gocui.KeyArrowDown)} {
		g.SetKeybinding("review", key, func(*gocui.Gui, *gocui.View) error { return menu.OnMenuPress(menu.GetSelected()) })
	}
	for _, event := range []tcell.Event{
		tcell.NewEventPaste(true),
		tcell.NewEventKey(tcell.KeyRune, "y", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone),
		tcell.NewEventPaste(false),
		tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone),
	} {
		require.NoError(t, gocui.DispatchTcellEventForTest(g, event))
	}
	assert.Zero(t, approved)
	g.SetViewClickBinding(&gocui.ViewMouseBinding{ViewName: "review", Key: gocui.MouseLeft, Handler: func(opts gocui.ViewMouseBindingOpts) error {
		menu.SetSelection(opts.Y)
		if opts.IsDoubleClick {
			if err := controller.GetOnDoubleClick()(); err != nil {
				return err
			}
		}
		return nil
	}})
	// First click selects APPLY only. Clicking Back twice also cannot apply.
	for i, row := range []int{1, 0, 0, 1, 1} {
		for _, button := range []tcell.ButtonMask{tcell.ButtonPrimary, tcell.ButtonNone} {
			ev := tcell.NewEventMouse(1, row+1, button, tcell.ModNone)
			ev.SetEventTime(time.Unix(100, int64(i)*int64(20*time.Millisecond)))
			require.NoError(t, gocui.DispatchTcellEventForTest(g, ev))
		}
		if i < 4 {
			assert.Zero(t, approved)
		} else {
			assert.Equal(t, 1, approved)
		}
	}
	assert.Equal(t, 1, approved)
}
