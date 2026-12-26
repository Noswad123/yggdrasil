package gui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	appTypes "github.com/jesseduffield/lazygit/pkg/app/types"
	"github.com/jesseduffield/lazygit/pkg/commands/git_commands"
	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/config"
	"github.com/jesseduffield/lazygit/pkg/gocui"
	guiContext "github.com/jesseduffield/lazygit/pkg/gui/context"
	"github.com/jesseduffield/lazygit/pkg/gui/controllers/helpers"
	"github.com/jesseduffield/lazygit/pkg/gui/types"
	"github.com/jesseduffield/lazygit/pkg/updates"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stefanhaller/tcell/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type lifecycleReview struct{}

func (lifecycleReview) Summary() worktreebackend.ReviewSummary {
	return worktreebackend.ReviewSummary{Operation: worktreebackend.Operation{OperationID: "active"}}
}

type lifecycleBackend struct {
	apply func(context.Context) (worktreebackend.Outcome, error)
}

func (*lifecycleBackend) PrepareCreate(context.Context, worktreebackend.Source, worktreebackend.CreateOptions) (worktreebackend.Preparation, error) {
	panic("unexpected prepare")
}

func (*lifecycleBackend) PrepareRemove(context.Context, worktreebackend.Selection, worktreebackend.RemoveOptions) (worktreebackend.Preparation, error) {
	panic("unexpected prepare")
}

func (b *lifecycleBackend) Apply(ctx context.Context, _ worktreebackend.Review) (worktreebackend.Outcome, error) {
	return b.apply(ctx)
}

func TestNativeTerminalSetupFailureJoinsApplyWithoutCancel(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	releaseApply := sync.OnceFunc(func() { close(release) })
	s := worktreebackend.NewSession(context.Background(), &lifecycleBackend{apply: func(ctx context.Context) (worktreebackend.Outcome, error) {
		close(started)
		<-release
		assert.NoError(t, ctx.Err())
		return worktreebackend.Outcome{Unconfirmed: true}, nil
	}})
	require.NoError(t, s.Admit(lifecycleReview{}, nil))
	<-started
	cmn := common.NewDummyCommon()
	cmn.Embedded = &worktreebackend.Services{Lifecycle: s}
	gui := &Gui{Common: cmn, c: &helpers.HelperCommon{Common: cmn}}
	returned := make(chan error, 1)
	finished := make(chan struct{})
	go func() { defer close(finished); returned <- gui.Run(appTypes.StartArgs{ListenPath: "\x00"}) }()
	t.Cleanup(func() { releaseApply(); s.CloseAdmission(); s.Wait(); <-finished })
	require.Eventually(t, func() bool { return errors.Is(s.Admit(lifecycleReview{}, nil), worktreebackend.ErrSessionClosed) }, time.Second, time.Millisecond)
	select {
	case err := <-returned:
		require.Error(t, err, "terminal setup must fail")
		t.Fatal("terminal failure abandoned admitted Apply")
	default:
	}
	releaseApply()
	require.Error(t, <-returned)
	require.Len(t, s.Outcomes(), 1)
	assert.True(t, s.Outcomes()[0].Unconfirmed)
	gui.CloseNativeAdmission()
	gui.WaitNativeApply()
}

func TestPhysicalCtrlCCancelsActiveNativeApply(t *testing.T) {
	started := make(chan struct{})
	s := worktreebackend.NewSession(context.Background(), &lifecycleBackend{apply: func(ctx context.Context) (worktreebackend.Outcome, error) {
		close(started)
		<-ctx.Done()
		return worktreebackend.Outcome{Unconfirmed: true}, ctx.Err()
	}})
	t.Cleanup(func() { s.Cancel(); s.Wait() })
	require.NoError(t, s.Admit(lifecycleReview{}, nil))
	<-started
	gui := &Gui{Common: &common.Common{Embedded: &worktreebackend.Services{Lifecycle: s}}}
	handled, err := gui.interceptNativeKey(gocui.NewKeyStrMod("c", gocui.ModCtrl))
	require.ErrorIs(t, err, gocui.ErrQuit)
	assert.True(t, handled)
	s.Wait()
	require.Len(t, s.Results(), 1)
	assert.ErrorIs(t, s.Results()[0].Err, context.Canceled)
	assert.ErrorIs(t, s.Admit(lifecycleReview{}, nil), worktreebackend.ErrSessionClosed)
}

func TestWatchRootContextCapturesLocalGUIAndJoinsIdempotently(t *testing.T) {
	for _, cancelFirst := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: 80, Height: 24})
		require.NoError(t, err)
		if cancelFirst {
			cancel()
		}
		stop := WatchRootContext(ctx, g)
		cancel()
		stop()
		stop()
		g.Close()
	}
}

// Exercise the real menu creation, popup layout, rendering, physical intercept,
// and after-layout focus chain without an event loop or background refreshes.
func nativeMenuLayoutFixture(t *testing.T, width, height int) *Gui {
	t.Helper()
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_COUNT"} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	root := t.TempDir()
	source := filepath.Join(root, "source")
	output, err := exec.Command("git", "init", "--initial-branch=source", source).CombinedOutput()
	require.NoError(t, err, "%s", output)
	original, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Chdir(original)) })
	require.NoError(t, os.Chdir(source))
	cmn := common.NewDummyCommon()
	cmn.Embedded = &worktreebackend.Services{Worktrees: &transactionBackend{}}
	cfg := config.NewDummyAppConfig()
	cfg.GetUserConfig().Keybinding.Universal.ConfirmMenu = config.Keybinding{"<pgdown>", "<pgup>", "<home>", "<end>", "<ctrl+d>", "<ctrl+u>", "g", "G", "y"}
	gui, err := NewGui(cmn, cfg, &git_commands.GitVersion{Major: 2, Minor: 40}, updates.NewUpdater(cmn, cfg), false, source, nil)
	require.NoError(t, err)
	g, err := gocui.NewGui(gocui.NewGuiOpts{Headless: true, Width: width, Height: height})
	require.NoError(t, err)
	t.Cleanup(g.Close)
	gui.g = g
	g.SetManager(gocui.ManagerFunc(gui.layout))
	require.NoError(t, gui.createAllViews())
	gui.c.IGuiCommon = &transactionGUI{IGuiCommon: gui.c.IGuiCommon, completion: make(chan func() error, 8)}
	require.NoError(t, gui.onNewRepo(appTypes.StartArgs{}, guiContext.NO_CONTEXT))
	t.Cleanup(gui.StopNativeSwitches)
	// Initial application refresh orchestration is outside this layout test.
	// Skip it rather than starting unattended worker effects from the layout.
	gui.ViewsSetup, gui.State.ViewsSetup = true, true
	_, err = g.SetCurrentView(gui.defaultSideContext().GetViewName())
	require.NoError(t, err)
	require.NoError(t, g.ForceLayoutAndRedraw())
	return gui
}

func nativeMenuVisibleText(t *testing.T, gui *Gui) string {
	t.Helper()
	view := gui.Views.Menu
	lines := view.ViewBufferLines()
	start := view.OriginY()
	require.GreaterOrEqual(t, start, 0)
	require.Less(t, start, len(lines), "menu origin must never point into empty offscreen space")
	// Inspect drawn cells inside the actual menu frame, not a formula derived
	// from the prompt/item count (which missed both PTY presentation bugs).
	x0, y0, _, _ := view.Dimensions()
	var text strings.Builder
	for y := range view.InnerHeight() {
		for x := range view.InnerWidth() {
			cell, _, _ := gocui.Screen.Get(x0+1+x, y0+1+y)
			text.WriteString(cell)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func nativeMenuScrollKey(t *testing.T, gui *Gui, name gocui.KeyName) {
	t.Helper()
	handled, err := gui.interceptNativeKey(gocui.NewKeyName(name))
	require.NoError(t, err)
	require.True(t, handled, "physical scroll must win over colliding configured confirm keys")
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
}

// The headless terminfo screen has fixed mock-TTY dimensions. Override only its
// reported size so ForceLayoutAndRedraw exercises the real resize/reflow path;
// drawing still uses the original bounded headless screen.
type nativeMenuResizeScreen struct {
	tcell.Screen
	width, height int
}

func (s *nativeMenuResizeScreen) Size() (int, int) { return s.width, s.height }

func TestNativeOutcomePromptRealLayoutStartsAtTopAndScrolls(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 140, 42)
	back := 0
	prompt := "Action: attach\nSource checkout: source\nTarget path: target\nDisposition: succeeded\nMetadata initialized (confirmed): true\nAttachment attempted: true\nLinks created: 2\nStore release healthy: true\n"
	for i := range 80 {
		prompt += fmt.Sprintf("Warning %03d: %s\n", i, strings.Repeat("retained warning ", 8))
	}
	prompt += "LAST WARNING"
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: "Native outcome", Prompt: prompt, HideCancel: true, ScrollablePrompt: true,
		Items: []*types.MenuItem{{Label: "Back", OnPress: func() error { back++; return nil }}},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	menu := gui.State.Contexts.Menu
	assert.Zero(t, gui.Views.Menu.OriginY(), "reset must survive actual popup layout and all focus callbacks")
	for _, fact := range []string{"Source checkout: source", "Target path: target", "Disposition: succeeded", "Metadata initialized (confirmed): true", "Links created: 2"} {
		assert.Contains(t, nativeMenuVisibleText(t, gui), fact)
	}
	assert.Zero(t, menu.GetSelectedLineIdx())
	assert.False(t, menu.ExplicitReview())
	nativeMenuScrollKey(t, gui, gocui.KeyPgdn)
	position := gui.Views.Menu.OriginY()
	require.Positive(t, position)
	menu.HandleFocus(types.OnFocusOpts{})
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	assert.Equal(t, position, gui.Views.Menu.OriginY(), "focus must preserve reading position, not jump to Back")
	nativeMenuScrollKey(t, gui, gocui.KeyEnd)
	assert.Contains(t, nativeMenuVisibleText(t, gui), "LAST WARNING")
	assert.Contains(t, nativeMenuVisibleText(t, gui), "Back")
	// Drive actual terminal resize/reflow and after-layout focus, including a
	// height-only resize and widening that shrinks the wrapped prompt.
	originalScreen := gocui.Screen
	screen := &nativeMenuResizeScreen{Screen: originalScreen, width: 140, height: 42}
	gocui.Screen = screen
	t.Cleanup(func() { gocui.Screen = originalScreen })
	nativeMenuScrollKey(t, gui, gocui.KeyHome)
	nativeMenuScrollKey(t, gui, gocui.KeyPgdn)
	position = gui.Views.Menu.OriginY()
	for _, height := range []int{30, 42} {
		screen.height = height
		menu.HandleFocus(types.OnFocusOpts{})
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
		assert.Equal(t, position, gui.Views.Menu.OriginY(), "height-only resize and focus preserve the reading position")
	}
	nativeMenuScrollKey(t, gui, gocui.KeyEnd)
	for _, size := range [][2]int{{80, 24}, {80, 42}, {140, 42}} {
		screen.width, screen.height = size[0], size[1]
		menu.HandleFocus(types.OnFocusOpts{})
		require.NoError(t, gui.g.ForceLayoutAndRedraw())
		assert.NotEmpty(t, strings.TrimSpace(nativeMenuVisibleText(t, gui)))
		assert.Zero(t, menu.GetSelectedLineIdx())
		assert.Equal(t, menu.ModelIndexToViewIndex(0), gui.Views.Menu.OriginY()+gui.Views.Menu.CursorY())
	}
	nativeMenuScrollKey(t, gui, gocui.KeyEnd)
	assert.Contains(t, nativeMenuVisibleText(t, gui), "LAST WARNING")
	assert.Contains(t, nativeMenuVisibleText(t, gui), "Back")
	assert.Zero(t, back)
	for _, key := range []gocui.Key{gocui.NewKeyRune('y'), gocui.NewKeyRune(' '), gocui.NewKeyName(gocui.KeyEnter), gocui.NewKeyName(gocui.KeyEsc)} {
		handled, err := gui.interceptNativeKey(key)
		require.NoError(t, err)
		assert.False(t, handled, "read-only scrolling must not acquire explicit-review activation policy")
	}
	nativeMenuScrollKey(t, gui, gocui.KeyPgup)
	assert.Less(t, gui.Views.Menu.OriginY(), gui.Views.Menu.ViewLinesHeight()-gui.Views.Menu.InnerHeight())
	nativeMenuScrollKey(t, gui, gocui.KeyHome)
	assert.Contains(t, nativeMenuVisibleText(t, gui), "Source checkout: source")
	require.NoError(t, menu.OnMenuPress(menu.GetSelected()))
	assert.Equal(t, 1, back, "ordinary outcome Back activation remains available")
	// A shorter new outcome must not inherit the long report's old origin.
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: "Short outcome", Prompt: "Source checkout: short", HideCancel: true, ScrollablePrompt: true,
		Items: []*types.MenuItem{{Label: "Back", OnPress: func() error { return nil }}},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	assert.Zero(t, gui.Views.Menu.OriginY())
	assert.Contains(t, nativeMenuVisibleText(t, gui), "Source checkout: short")
	assert.Contains(t, nativeMenuVisibleText(t, gui), "Back")
	require.NoError(t, menu.OnMenuPress(menu.GetSelected()))
	// Reusing the same menu context must reset this opt-in policy.
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{Title: "Ordinary menu", Prompt: prompt, Items: []*types.MenuItem{{Label: "Ordinary", OnPress: func() error { return nil }}}}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	assert.False(t, menu.ScrollablePrompt())
	for _, name := range []gocui.KeyName{gocui.KeyHome, gocui.KeyEnd, gocui.KeyPgup, gocui.KeyPgdn} {
		handled, err := gui.interceptNativeKey(gocui.NewKeyName(name))
		require.NoError(t, err)
		assert.False(t, handled, "unrelated menus retain configurable key dispatch")
	}
}

func TestNativeReviewPromptRealLayoutEndExposesBothButtons(t *testing.T) {
	gui := nativeMenuLayoutFixture(t, 80, 24)
	apply, back := 0, 0
	var prompt strings.Builder
	for i := range 128 {
		fmt.Fprintf(&prompt, "Path %03d: %s | directory | missing (create)\nCreate target-relative parent: parent/%03d\n", i, strings.Repeat("long-relative-name/", 8), i)
	}
	require.NoError(t, gui.createMenu(types.CreateMenuOptions{
		Title: "Native review", Prompt: prompt.String(), HideCancel: true, ExplicitReview: true,
		Items: []*types.MenuItem{
			{Label: "Back", OnPress: func() error { back++; return nil }},
			{Label: "APPLY", OnPress: func() error { apply++; return nil }},
		},
	}))
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	menu := gui.State.Contexts.Menu
	menu.SetSelection(1)
	menu.HandleFocus(types.OnFocusOpts{})
	require.NoError(t, gui.g.ForceLayoutAndRedraw())
	selectedLine := gui.Views.Menu.OriginY() + gui.Views.Menu.CursorY()
	for _, name := range []gocui.KeyName{gocui.KeyHome, gocui.KeyPgdn, gocui.KeyPgup, gocui.KeyEnd, gocui.KeyEnd} {
		nativeMenuScrollKey(t, gui, name)
		assert.Equal(t, selectedLine, gui.Views.Menu.OriginY()+gui.Views.Menu.CursorY())
		assert.Equal(t, 1, menu.GetSelectedLineIdx())
		assert.Zero(t, apply)
		assert.Zero(t, back)
	}
	visible := nativeMenuVisibleText(t, gui)
	assert.Contains(t, visible, "Back", "Back must be inside the usable rendered viewport after End")
	assert.Contains(t, visible, "APPLY", "APPLY must be above the frame/footer, not one row offscreen")
	require.Len(t, menu.GetItems(), 2)
}

func TestNativePromptVimNavigationRealLayoutAndFocus(t *testing.T) {
	for _, review := range []bool{true, false} {
		t.Run(map[bool]string{true: "review", false: "outcome"}[review], func(t *testing.T) {
			gui := nativeMenuLayoutFixture(t, 80, 24)
			apply, back := 0, 0
			items := []*types.MenuItem{{Label: "Back", OnPress: func() error { back++; return nil }}}
			if review {
				items = append(items, &types.MenuItem{Label: "APPLY", OnPress: func() error { apply++; return nil }})
			}
			var prompt strings.Builder
			prompt.WriteString("FIRST FROZEN FACT\n")
			for i := range 80 {
				fmt.Fprintf(&prompt, "Path %03d: configured/private/file-%03d\n", i, i)
			}
			prompt.WriteString("LAST FROZEN FACT")
			require.NoError(t, gui.createMenu(types.CreateMenuOptions{
				Title: "Native prompt", Prompt: prompt.String(), HideCancel: true,
				ExplicitReview: review, ScrollablePrompt: !review, Items: items,
			}))
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
			menu := gui.State.Contexts.Menu
			key := func(k gocui.Key) {
				t.Helper()
				handled, err := gui.interceptNativeKey(k)
				require.NoError(t, err)
				require.True(t, handled, "Vim navigation must win over configured confirm collisions")
				require.NoError(t, gui.g.ForceLayoutAndRedraw())
				assert.Zero(t, apply)
				assert.Zero(t, back)
			}
			key(gocui.NewKeyRune('G'))
			assert.Contains(t, nativeMenuVisibleText(t, gui), "LAST FROZEN FACT")
			assert.Contains(t, nativeMenuVisibleText(t, gui), "Back")
			if review {
				assert.Contains(t, nativeMenuVisibleText(t, gui), "APPLY")
			}
			bottom := gui.Views.Menu.OriginY()
			key(gocui.NewKeyRune('g'))
			assert.Equal(t, bottom, gui.Views.Menu.OriginY(), "redrawing a prefix must not complete gg")
			key(gocui.NewKeyRune('g'))
			assert.Zero(t, gui.Views.Menu.OriginY())
			assert.Contains(t, nativeMenuVisibleText(t, gui), "FIRST FROZEN FACT")
			half := max(1, gui.Views.Menu.InnerHeight()/2)
			key(gocui.NewKeyStrMod("d", gocui.ModCtrl))
			assert.Equal(t, half, gui.Views.Menu.OriginY())
			key(gocui.NewKeyStrMod("u", gocui.ModCtrl))
			assert.Zero(t, gui.Views.Menu.OriginY())
			key(gocui.NewKeyRune('G'))
			key(gocui.NewKeyRune('g'))
			menu.HandleFocus(types.OnFocusOpts{})
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
			before := gui.Views.Menu.OriginY()
			key(gocui.NewKeyRune('g'))
			assert.Equal(t, before, gui.Views.Menu.OriginY(), "focus changes discard an incomplete gg")
			key(gocui.NewKeyRune('g'))
			assert.Zero(t, gui.Views.Menu.OriginY())
			// Exercise the exact terminal-focus callback wrapper, not menu-context
			// focus: focus-out/in must clear the prefix without scrolling/refocusing.
			key(gocui.NewKeyRune('G'))
			key(gocui.NewKeyRune('g'))
			var focusEvents []bool
			focus := gui.withNativePromptFocusReset(func(focused bool) error {
				focusEvents = append(focusEvents, focused)
				return nil
			})
			position, selection := gui.Views.Menu.OriginY(), menu.GetSelectedLineIdx()
			require.NoError(t, focus(false))
			require.NoError(t, focus(true))
			assert.Equal(t, []bool{false, true}, focusEvents, "existing focus behavior is still delegated")
			assert.Equal(t, position, gui.Views.Menu.OriginY())
			assert.Equal(t, selection, menu.GetSelectedLineIdx())
			key(gocui.NewKeyRune('g'))
			assert.Equal(t, position, gui.Views.Menu.OriginY(), "a single g after terminal focus must not complete a stale prefix")
			key(gocui.NewKeyRune('g'))
			assert.Zero(t, gui.Views.Menu.OriginY())
			// Reusing the context for a new popup must not inherit the first g.
			key(gocui.NewKeyRune('G'))
			key(gocui.NewKeyRune('g'))
			require.NoError(t, gui.createMenu(types.CreateMenuOptions{
				Title: "Replacement prompt", Prompt: prompt.String(), HideCancel: true,
				ExplicitReview: review, ScrollablePrompt: !review, Items: items,
			}))
			require.NoError(t, gui.g.ForceLayoutAndRedraw())
			line := gui.Views.Menu.OriginY() + gui.Views.Menu.CursorY()
			gui.Views.Menu.SetOriginY(10) // position the viewport without another key cancelling the prefix
			gui.Views.Menu.SetCursorY(line - 10)
			key(gocui.NewKeyRune('g'))
			assert.Equal(t, 10, gui.Views.Menu.OriginY(), "new prompt starts a new prefix")
			key(gocui.NewKeyRune('g'))
			assert.Zero(t, gui.Views.Menu.OriginY())
		})
	}
}
