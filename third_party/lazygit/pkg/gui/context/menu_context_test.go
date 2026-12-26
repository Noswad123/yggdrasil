package context

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type scrollReviewGUI struct {
	*reviewGUI
	view *gocui.View
}

func (g *scrollReviewGUI) Views() types.Views { return types.Views{Menu: g.view} }

func TestLongExplicitReviewPhysicalScrollAt80x24NeverApproves(t *testing.T) {
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
	require.NoError(t, err)
	t.Cleanup(g.Close)
	view, err := g.SetView("menu", 1, 1, 78, 20, 0)
	require.ErrorIs(t, err, gocui.ErrUnknownView)
	m, manager, apply, back := reviewMenuFixture()
	m.c = &ContextCommon{Common: common.NewDummyCommon(), IGuiCommon: &scrollReviewGUI{reviewGUI: &reviewGUI{manager: manager}, view: view}}
	m.MenuViewModel.c = m.c
	var prompt strings.Builder
	for i := range 128 {
		fmt.Fprintf(&prompt, "Path %03d: %s | directory | missing (create)\nCreate target-relative parent: parent/%03d\n", i, strings.Repeat("long-relative-name/", 8), i)
	}
	prompt.WriteString("Metadata may persist on failure. LAST REVIEWED EFFECT")
	lines, _, _ := utils.WrapViewLinesToWidth(true, false, prompt.String(), 76, view.TabWidth)
	m.SetPromptLines(append(lines, ""))
	view.SetContent(strings.Join(m.GetPromptLines(), "\n") + "\nBack\nAPPLY")
	height := view.InnerHeight()
	last := view.ViewLinesHeight() - height
	view.SetOriginY(last)
	view.SetCursorY(len(m.GetPromptLines()) - last)
	key := func(name gocui.KeyName) {
		t.Helper()
		handled, err := m.HandleReviewKey(gocui.NewKeyName(name))
		require.NoError(t, err)
		assert.True(t, handled, "physical scroll must precede colliding configurable activation bindings")
		assert.Zero(t, *apply)
		assert.Zero(t, *back)
		assert.Zero(t, manager.pops)
		assert.Equal(t, len(m.GetPromptLines()), view.OriginY()+view.CursorY(), "scroll must preserve the actual Back row cursor")
		require.Len(t, m.menuItems, 2)
	}
	key(gocui.KeyHome)
	assert.Zero(t, view.OriginY())
	// Every reviewed line can be reached, with overlap between pages.
	covered := 0
	for view.OriginY() < last {
		origin := view.OriginY()
		assert.LessOrEqual(t, origin, covered)
		covered = origin + height
		key(gocui.KeyPgdn)
		require.Greater(t, view.OriginY(), origin)
	}
	assert.Equal(t, last, view.OriginY())
	assert.Contains(t, view.Buffer(), "LAST REVIEWED EFFECT")
	key(gocui.KeyPgup)
	assert.Less(t, view.OriginY(), last)
	key(gocui.KeyEnd)
	assert.Equal(t, last, view.OriginY())
	visible := view.ViewBufferLines()[view.OriginY() : view.OriginY()+view.InnerHeight()]
	assert.Contains(t, visible, "Back", "End must expose the actual rendered Back row inside the usable viewport")
	assert.Contains(t, visible, "APPLY", "End must expose the actual rendered APPLY row, not below the frame")
	key(gocui.KeyHome)
	key(gocui.KeyPgup)
	assert.Zero(t, view.OriginY())
	m.SetExplicitReview(false)
	for _, name := range []gocui.KeyName{gocui.KeyHome, gocui.KeyEnd, gocui.KeyPgup, gocui.KeyPgdn} {
		handled, err := m.HandleReviewKey(gocui.NewKeyName(name))
		require.NoError(t, err)
		assert.False(t, handled, "ordinary menus retain configurable dispatch")
	}
}

func vimPromptFixture(t *testing.T, outcome bool) (*MenuContext, *gocui.View, *reviewContextManager, *int, *int) {
	t.Helper()
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
	require.NoError(t, err)
	t.Cleanup(g.Close)
	view, err := g.SetView("menu", 1, 1, 78, 20, 0)
	require.ErrorIs(t, err, gocui.ErrUnknownView)
	m, manager, apply, back := reviewMenuFixture()
	m.c = &ContextCommon{Common: common.NewDummyCommon(), IGuiCommon: &scrollReviewGUI{reviewGUI: &reviewGUI{manager: manager}, view: view}}
	m.MenuViewModel.c = m.c
	lines := make([]string, 0, 100)
	for i := range 100 {
		lines = append(lines, fmt.Sprintf("Frozen prompt line %03d", i))
	}
	m.SetPromptLines(lines)
	view.SetContent(strings.Join(lines, "\n") + "\nBack\nAPPLY")
	m.SetSelection(1)
	view.SetOriginY(20)
	view.SetCursorY(len(lines) + 1 - view.OriginY())
	if outcome {
		m.SetExplicitReview(false)
		m.SetScrollablePrompt(true)
	}
	return m, view, manager, apply, back
}

func TestPromptVimNavigationNeverActivates(t *testing.T) {
	for _, outcome := range []bool{false, true} {
		t.Run(map[bool]string{false: "review", true: "outcome"}[outcome], func(t *testing.T) {
			m, view, manager, apply, back := vimPromptFixture(t, outcome)
			cursorLine := view.OriginY() + view.CursorY()
			key := func(k gocui.Key) {
				t.Helper()
				handled, err := m.HandleReviewKey(k)
				require.NoError(t, err)
				assert.True(t, handled, "Vim navigation must precede configurable activation")
				assert.Equal(t, cursorLine, view.OriginY()+view.CursorY())
				assert.Equal(t, 1, m.MenuViewModel.GetSelectedLineIdx())
				assert.Zero(t, *apply)
				assert.Zero(t, *back)
				assert.Zero(t, manager.pops)
			}
			half := max(1, view.InnerHeight()/2)
			key(gocui.NewKeyStrMod("d", gocui.ModCtrl))
			assert.Equal(t, 20+half, view.OriginY())
			key(gocui.NewKeyStrMod("u", gocui.ModCtrl))
			assert.Equal(t, 20, view.OriginY())
			key(gocui.NewKeyRune('g'))
			assert.Equal(t, 20, view.OriginY(), "a single g is a prefix, not a jump")
			key(gocui.NewKeyRune('g'))
			assert.Zero(t, view.OriginY())
			key(gocui.NewKeyStrMod("u", gocui.ModCtrl))
			assert.Zero(t, view.OriginY(), "half-page up clamps at the top")
			key(gocui.NewKeyRune('G'))
			last := view.ViewLinesHeight() - view.InnerHeight()
			assert.Equal(t, last, view.OriginY())
			visible := view.ViewBufferLines()[last : last+view.InnerHeight()]
			assert.Contains(t, visible, "Back")
			assert.Contains(t, visible, "APPLY")
			key(gocui.NewKeyStrMod("d", gocui.ModCtrl))
			assert.Equal(t, last, view.OriginY(), "half-page down clamps at the bottom")
			for _, modified := range []gocui.Key{
				gocui.NewKeyStrMod("d", gocui.ModCtrl|gocui.ModAlt), gocui.NewKeyStrMod("u", gocui.ModCtrl|gocui.ModAlt),
				gocui.NewKeyStrMod("g", gocui.ModAlt), gocui.NewKeyStrMod("G", gocui.ModAlt),
			} {
				handled, err := m.HandleReviewKey(modified)
				require.NoError(t, err)
				assert.False(t, handled, "modified keys are not reserved Vim navigation")
				assert.Equal(t, last, view.OriginY())
			}
		})
	}
}

func TestPromptVimPrefixIsCancelledByOtherKeysAndNewPrompts(t *testing.T) {
	for _, reset := range []string{"other key", "half-page", "bottom", "prompt", "items", "review mode", "outcome mode"} {
		t.Run(reset, func(t *testing.T) {
			m, view, _, apply, _ := vimPromptFixture(t, false)
			handled, err := m.HandleReviewKey(gocui.NewKeyRune('g'))
			require.NoError(t, err)
			require.True(t, handled)
			switch reset {
			case "other key":
				handled, err = m.HandleReviewKey(gocui.NewKeyRune('x'))
				require.NoError(t, err)
				assert.False(t, handled)
			case "half-page":
				_, err = m.HandleReviewKey(gocui.NewKeyStrMod("d", gocui.ModCtrl))
				require.NoError(t, err)
			case "bottom":
				_, err = m.HandleReviewKey(gocui.NewKeyRune('G'))
				require.NoError(t, err)
			case "prompt":
				m.SetPrompt("replacement prompt")
			case "items":
				m.SetMenuItems(m.menuItems, nil)
			case "review mode":
				m.SetExplicitReview(true)
			case "outcome mode":
				m.SetScrollablePrompt(true)
			}
			origin := view.OriginY()
			handled, err = m.HandleReviewKey(gocui.NewKeyRune('g'))
			require.NoError(t, err)
			assert.True(t, handled)
			assert.Equal(t, origin, view.OriginY(), "a stale prefix must not complete in another prompt or after a different key")
			_, err = m.HandleReviewKey(gocui.NewKeyRune('g'))
			require.NoError(t, err)
			assert.Zero(t, view.OriginY())
			assert.Zero(t, *apply)
		})
	}
}

func TestPromptVimNavigationDoesNotChangeOrdinaryMenusOrApproval(t *testing.T) {
	m, view, _, apply, back := vimPromptFixture(t, false)
	m.SetExplicitReview(false)
	for _, key := range []gocui.Key{gocui.NewKeyRune('g'), gocui.NewKeyRune('G'), gocui.NewKeyStrMod("d", gocui.ModCtrl), gocui.NewKeyStrMod("u", gocui.ModCtrl)} {
		handled, err := m.HandleReviewKey(key)
		require.NoError(t, err)
		assert.False(t, handled)
		assert.Equal(t, 20, view.OriginY())
	}
	m.SetExplicitReview(true)
	_, err := m.HandleReviewKey(gocui.NewKeyRune('g'))
	require.NoError(t, err)
	handled, err := m.HandleReviewKey(gocui.NewKeyName(gocui.KeyEsc))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, 1, *back, "a g prefix must not swallow cancellation")
	assert.Zero(t, *apply)
	_, err = m.HandleReviewKey(gocui.NewKeyRune('g'))
	require.NoError(t, err)
	handled, err = m.HandleReviewKey(gocui.NewKeyRune('y'))
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Equal(t, 1, *apply, "only the existing physical approval key approves")
}
