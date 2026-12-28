package context

import (
	"testing"

	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reviewContextManager struct {
	types.IContextMgr
	pops int
}

func (m *reviewContextManager) Pop() { m.pops++ }

type reviewGUI struct {
	types.IGuiCommon
	manager *reviewContextManager
}

func (g *reviewGUI) Context() types.IContextMgr { return g.manager }

func reviewMenuFixture() (*MenuContext, *reviewContextManager, *int, *int) {
	manager := &reviewContextManager{}
	apply, back := new(int), new(int)
	c := &ContextCommon{Common: common.NewDummyCommon(), IGuiCommon: &reviewGUI{manager: manager}}
	m := &MenuContext{c: c, MenuViewModel: NewMenuViewModel(c)}
	m.SetMenuItems([]*types.MenuItem{
		{Label: "Back", OnPress: func() error { *back++; return nil }},
		{Label: "APPLY", OnPress: func() error { *apply++; return nil }},
	}, nil)
	m.SetOnCancel(func() error { *back++; return nil })
	m.SetExplicitReview(true)
	return m, manager, apply, back
}

func TestReviewMenuGenericActivationNeverApproves(t *testing.T) {
	m, manager, apply, _ := reviewMenuFixture()
	// All configured confirm/select bindings and item keybindings route here.
	for _, item := range m.menuItems {
		require.NoError(t, m.OnMenuPress(item))
	}
	assert.Zero(t, *apply)
	assert.Zero(t, manager.pops)
	foreign := &types.MenuItem{OnPress: func() error { t.Fatal("foreign approval"); return nil }}
	require.NoError(t, m.ApproveReview(foreign))
	assert.Zero(t, *apply)
}

func TestReviewMenuEnterSpaceEscapeAndPhysicalApproval(t *testing.T) {
	for _, key := range []gocui.Key{gocui.NewKeyName(gocui.KeyEnter), gocui.NewKeyName(gocui.KeyEsc), gocui.NewKeyRune(' ')} {
		m, _, apply, back := reviewMenuFixture()
		m.SetSelection(1)
		handled, err := m.HandleReviewKey(key)
		require.NoError(t, err)
		assert.True(t, handled)
		assert.Zero(t, *apply)
		if key.Equals(gocui.NewKeyRune(' ')) {
			assert.Zero(t, *back)
		} else {
			assert.Equal(t, 1, *back)
		}
	}
	m, _, apply, _ := reviewMenuFixture()
	for _, key := range []gocui.Key{gocui.NewKeyStrMod("y", gocui.ModAlt), gocui.NewKeyStrMod("y", gocui.ModCtrl), gocui.NewKeyRune('Y')} {
		handled, err := m.HandleReviewKey(key)
		require.NoError(t, err)
		assert.False(t, handled)
		assert.Zero(t, *apply)
	}
	handled, err := m.HandleReviewKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, 1, *apply)
}

func TestOrdinaryMenuActivationUnchanged(t *testing.T) {
	m, manager, apply, _ := reviewMenuFixture()
	m.SetExplicitReview(false)
	handled, err := m.HandleReviewKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.False(t, handled)
	require.NoError(t, m.OnMenuPress(m.menuItems[1]))
	assert.Equal(t, 1, *apply)
	assert.Equal(t, 1, manager.pops)
}
