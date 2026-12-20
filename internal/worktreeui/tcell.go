package worktreeui

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gdamore/tcell/v2"
)

// screenDriver has one Draw/Poll owner. Wake reads only the atomic lifecycle
// flag and the immutable screen reference; it never waits on a lock or queue.
type screenDriver struct {
	screen           tcell.Screen
	mu               sync.Mutex
	active           atomic.Bool
	finished         bool
	model            Model
	frame            Frame
	scroll           int
	context          string
	focus            Control
	selected         int
	inventoryFocus   bool
	pendingRowAnchor bool
	first            bool
	mouseDown        bool
	pasting          bool
	paste            strings.Builder
	pasteOverflow    bool
	gPrefix          bool
}

// NewTerminal constructs, but does not initialize, the user's terminal screen.
// The CLI must reject non-interactive stdin/TTY use before calling Init.
func NewTerminal() (Driver, error) {
	// Yggdrasil supports macOS/Linux. Stdio avoids tcell 2.8.1's devTty:
	// before Start, devTty.Close dereferences f while the open file is in of.
	// Stdio owns no extra file descriptors and Close never closes the CLI streams.
	tty, err := tcell.NewStdIoTty()
	if err != nil {
		return nil, err
	}
	owned := &ownedTTY{Tty: tty}
	s, err := tcell.NewTerminfoScreenFromTty(owned)
	if err != nil {
		return nil, errors.Join(err, cleanupCall("close TTY", owned.Close))
	}
	return NewScreenDriver(s), nil
}

// NewScreenDriver accepts a real or simulation screen; this driver owns its
// Init/Fini lifecycle exclusively. A nil screen fails Init without side effects.
// If a foreign screen's Fini panics, recovery cannot infer its TTY's Start state;
// only tracked native TTYs can safely receive fallback Drain/Stop calls.
func NewScreenDriver(screen tcell.Screen) Driver {
	return &screenDriver{screen: screen, first: true}
}

func (d *screenDriver) Init() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return errors.New("terminal driver already finalized")
	}
	if d.active.Load() {
		return nil
	}
	if d.screen == nil {
		return errors.New("terminal screen is required")
	}
	if err := d.screen.Init(); err != nil {
		// tcell implementations can acquire a TTY before Init fails. Fini is
		// best-effort restoration and remains exclusively owned by this driver.
		d.finished = true
		cleanupErr := restorePartialScreen(d.screen)
		if cleanupErr != nil {
			return fmt.Errorf("initialize terminal: %w (restoration: %v)", err, cleanupErr)
		}
		return fmt.Errorf("initialize terminal: %w", err)
	}
	d.screen.EnableMouse(tcell.MouseButtonEvents)
	d.screen.EnablePaste()
	d.active.Store(true)
	return nil
}

// ownedTTY tracks successful Start, not merely entry into Screen.Init. In the
// pinned stdIoTty.Start, all returned failures precede raw-mode activation;
// after MakeRaw succeeds it allocates stopQ and returns success. Failed or
// panicking Stop is not retried: it may already have closed that channel.
type ownedTTY struct {
	tcell.Tty
	mu              sync.Mutex
	started, closed bool
}

func (t *ownedTTY) Start() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errors.New("TTY already closed")
	}
	if t.started {
		return errors.New("TTY already started")
	}
	if err := t.Tty.Start(); err != nil {
		return err
	}
	t.started = true
	return nil
}

func (t *ownedTTY) Drain() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		return nil
	}
	return t.Tty.Drain()
}

func (t *ownedTTY) Stop() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		return nil
	}
	t.started = false
	return t.Tty.Stop()
}

func (t *ownedTTY) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	return t.Tty.Close()
}

// Each cleanup operation has its own recovery boundary: even a panic in Stop
// must not prevent Close or replace the original initialization error.
func cleanupCall(label string, fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%s panicked: %v", label, p)
		}
	}()
	if err := fn(); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

// tcell 2.8.1 closes quit in Fini even when Init failed before allocating it.
// Recovery is failure-only; ordinary Fini still belongs to the screen owner.
func restorePartialScreen(screen tcell.Screen) error {
	err := cleanupCall("partial screen Fini", func() error { screen.Fini(); return nil })
	if err == nil {
		return nil
	}
	var tty tcell.Tty
	err = errors.Join(err, cleanupCall("get TTY", func() error { tty, _ = screen.Tty(); return nil }))
	if tty == nil {
		return err
	}
	err = errors.Join(err, cleanupCall("unregister resize", func() error { tty.NotifyResize(nil); return nil }))
	if _, tracked := tty.(*ownedTTY); tracked {
		err = errors.Join(err, cleanupCall("drain TTY", tty.Drain))
		err = errors.Join(err, cleanupCall("stop TTY", tty.Stop))
	} else {
		err = errors.Join(err, errors.New("TTY Start state unknown; fallback Drain/Stop skipped"))
	}
	return errors.Join(err, cleanupCall("close TTY", tty.Close))
}

func (d *screenDriver) Fini() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		return
	}
	d.finished = true
	if d.active.Swap(false) {
		d.screen.DisablePaste()
		d.screen.DisableMouse()
		d.screen.Fini()
	}
}

func (d *screenDriver) Wake() {
	if d.active.Load() {
		// A full queue already guarantees Poll can return. The controller drains
		// completions before each Poll, so dropping this wake cannot lose work.
		_ = d.screen.PostEvent(tcell.NewEventInterrupt(nil))
	}
}

func (d *screenDriver) Draw(m Model) error {
	if !d.active.Load() {
		return errors.New("terminal screen is not active")
	}
	w, h := d.screen.Size()
	context := fmt.Sprintf("%s/%d/%s/%s/%s", m.Screen, m.SourceGeneration, safeText(m.Cursor, MaxTextBytes), m.ResultKind, safeText(m.OpenDirectory, MaxTextBytes))
	context += fmt.Sprintf("/%q/%q/%q", safeText(m.Recovery.SourceDir, MaxTextBytes), safeText(m.Recovery.OperationID, MaxTextBytes), m.Recovery.Choice)
	if m.LastStage != nil {
		context += fmt.Sprintf("/%q/%q/%q/%q", safeText(m.LastStage.SourceDir, MaxTextBytes), safeText(m.LastStage.OperationID, MaxTextBytes), safeText(m.LastStage.AttemptID, MaxTextBytes), safeText(m.LastStage.Action, MaxTextBytes))
	}
	if m.Frozen != nil {
		context += "/" + safeText(m.Frozen.Plan.Digest, MaxTextBytes)
	}
	if m.Screen == ScreenSettingsForm || m.Screen == SettingsReview {
		context += fmt.Sprintf("/settings/%q/%d/%q/%q", safeText(m.Settings.SourceDir, MaxTextBytes), m.Settings.SourceGeneration, safeText(m.Settings.SelectedRef, MaxTextBytes), safeText(m.Settings.NativePage.Revision, MaxTextBytes))
	}
	if f := m.FrozenPreferences; f != nil {
		// Hash only bounded public documents, never the opaque backend review.
		if len(f.ProposedBytes) <= MaxUIPreferencesBytes && len(f.Expected.State.Data) <= MaxUIPreferencesBytes {
			context += fmt.Sprintf("/prefs/%q/%d/%d/%s/%x/%x", safeText(f.SourceDir, MaxTextBytes), f.SourceGeneration, f.DraftRevision, f.DocumentKind, sha256.Sum256(f.ProposedBytes), sha256.Sum256(f.Expected.State.Data))
		}
	}
	if m.PreferenceOutcome != nil && (m.Screen == ScreenSettingsForm || m.Screen == Result) {
		context += fmt.Sprintf("/preferences-outcome/%d", m.PreferenceOutcome.CallID)
	}
	if m.Form.Target != nil {
		context += "/" + safeText(m.Form.Target.CheckoutRef, MaxTextBytes)
	}
	if m.Operation != nil && m.Operation.OperationID != nil {
		context += "/" + safeText(*m.Operation.OperationID, MaxTextBytes)
	}
	if m.Screen == Result && m.LastResponse != nil {
		context += "/" + safeText(m.LastResponse.RequestID, MaxTextBytes)
	}
	changed := d.first || context != d.context
	if changed || m.InputMode != d.model.InputMode || m.Busy != d.model.Busy || m.NextCallID != d.model.NextCallID || m.FormRevision != d.model.FormRevision {
		d.gPrefix = false
	}
	if changed {
		d.scroll = 0
	}
	f := Render(m, w, h, d.scroll)
	target := -1
	focusChanged := d.focus != m.GetFocus()
	resized := d.frame.Width != f.Width || d.frame.Height != f.Height
	if changed || focusChanged || resized {
		target = f.FocusLine
	}
	if m.Screen == Inventory {
		selectionChanged := d.selected != m.Selected
		if focusChanged {
			d.inventoryFocus = true
		}
		if changed || selectionChanged || d.pendingRowAnchor {
			d.inventoryFocus = false
		}
		editing := m.InputMode == InsertMode && m.GetFocus().Field != ""
		if editing || changed || focusChanged || resized || selectionChanged || d.pendingRowAnchor || m.Search != d.model.Search || m.Page.Revision != d.model.Page.Revision {
			// The default Source focus is not an active control while browsing rows.
			target = f.SelectedLine
			if editing || d.inventoryFocus && (focusChanged || m.GetFocus().Action != "") {
				target = f.FocusLine
			}
		}
	}
	d.pendingRowAnchor = false
	body := f.BodyHeight
	if target >= 0 && body > 0 {
		next := f.Scroll
		if target < next {
			next = target
		}
		if target >= next+body {
			next = target - body + 1
		}
		if next != f.Scroll {
			f = Render(m, w, h, next)
		}
	}
	d.model, d.frame, d.scroll = m, f, f.Scroll
	d.context, d.focus, d.selected, d.first = context, m.GetFocus(), m.Selected, false
	d.screen.SetStyle(themeBaseStyle())
	d.screen.Clear()
	for y := 0; y < f.Height; y++ {
		for x := 0; x < f.Width; x++ {
			c := f.cells[y*f.Width+x]
			if c.width == 0 {
				continue
			}
			d.screen.SetContent(x, y, c.r, c.combining, styleForCell(c))
		}
	}
	d.screen.HideCursor()
	if f.CursorX >= 0 {
		d.screen.ShowCursor(f.CursorX, f.CursorY)
	}
	d.screen.Show()
	return nil
}

func (d *screenDriver) Poll() (Input, error) {
	if !d.active.Load() {
		return Input{}, errors.New("terminal screen is not active")
	}
	event := d.screen.PollEvent()
	if event == nil {
		return Input{}, errors.New("terminal input closed")
	}
	switch e := event.(type) {
	case *tcell.EventError:
		return Input{}, e
	case *tcell.EventInterrupt:
		return Input{}, nil
	case *tcell.EventResize:
		d.gPrefix = false
		w, h := e.Size()
		// Invalidate stale coordinates immediately, before the next Draw.
		d.frame.hits = nil
		d.frame.Width, d.frame.Height = 0, 0
		return Input{Kind: Resize, Width: w, Height: h}, nil
	case *tcell.EventPaste:
		d.gPrefix = false
		if e.Start() {
			if !d.pasting {
				d.paste.Reset()
				d.pasteOverflow = false
				d.pasting = true
			}
			return Input{}, nil
		}
		if !d.pasting {
			return Input{}, nil
		}
		d.pasting = false
		text := d.paste.String()
		if d.pasteOverflow {
			text = strings.Repeat("x", MaxTextBytes+1)
		}
		d.paste.Reset()
		return Input{Kind: Paste, Text: text}, nil
	case *tcell.EventClipboard:
		d.gPrefix = false
		// Clipboard content is data, even if it contains terminal key codes.
		text := e.Data()
		if len(text) > MaxTextBytes {
			return Input{Kind: Paste, Text: strings.Repeat("x", MaxTextBytes+1)}, nil
		}
		return Input{Kind: Paste, Text: string(text)}, nil
	case *tcell.EventKey:
		if d.pasting {
			text := "\x00" // Unrepresentable special keys poison, never dispatch, a paste.
			if e.Key() == tcell.KeyRune {
				text = string(e.Rune())
			} else if e.Key() >= 0 && e.Key() < 32 {
				text = string(rune(e.Key()))
			}
			if d.paste.Len()+len(text) > MaxTextBytes {
				d.pasteOverflow = true
			} else if !d.pasteOverflow {
				d.paste.WriteString(text)
			}
			return Input{}, nil
		}
		return d.key(e), nil
	case *tcell.EventMouse:
		d.gPrefix = false
		if d.pasting {
			return Input{}, nil
		}
		if d.frame.Width < minCanvasWidth || d.frame.Height < minCanvasHeight {
			return Input{}, nil
		}
		buttons := e.Buttons()
		if d.model.Screen == ScreenSettingsForm && buttons&(tcell.WheelUp|tcell.WheelDown) != 0 {
			// Settings has read-only explanations below its editable controls.
			// Wheel scrolls that body; normal j/k still follows model focus.
			delta := 1
			if buttons&tcell.WheelUp != 0 {
				delta = -1
			}
			d.scroll = min(max(d.scroll+delta, 0), d.frame.MaxScroll)
			return Input{}, nil
		}
		if buttons&tcell.WheelUp != 0 {
			return d.navigate(-1, false), nil
		}
		if buttons&tcell.WheelDown != 0 {
			return d.navigate(1, false), nil
		}
		down := buttons&tcell.Button1 != 0
		pressed := down && !d.mouseDown
		d.mouseDown = down
		if !pressed {
			return Input{}, nil
		}
		x, y := e.Position()
		for _, hit := range d.frame.hits {
			if y == hit.y && x >= hit.x && x < hit.x+hit.width {
				if hit.input.Kind == ClickRow {
					d.inventoryFocus = false
				}
				return hit.input, nil
			}
		}
	}
	return Input{}, nil
}

func (d *screenDriver) navigate(delta int, page bool) Input {
	if d.model.Screen == Inventory && d.model.InputMode == NormalMode && !d.model.Busy && !d.model.Closing {
		d.inventoryFocus = false
		d.pendingRowAnchor = true
	}
	if d.model.Screen == Inventory || d.model.Screen == CreateForm || d.model.Screen == RemoveForm || d.model.Screen == RecoveryForm || d.model.Screen == ScreenSettingsForm {
		if page {
			delta *= max(1, d.frame.BodyHeight/2)
		}
		if delta < 0 {
			if delta == -1 {
				return Input{Kind: KeyUp}
			}
			return Input{Kind: KeyUp, Row: -delta}
		}
		if delta == 1 {
			return Input{Kind: KeyDown}
		}
		return Input{Kind: KeyDown, Row: delta}
	}
	if page {
		delta *= max(1, d.frame.BodyHeight/2)
	}
	d.scroll = min(max(d.scroll+delta, 0), d.frame.MaxScroll)
	return Input{}
}

func (d *screenDriver) key(e *tcell.EventKey) Input {
	prefix := d.gPrefix
	d.gPrefix = false
	// Extreme dimensions expose only exit/back, never invisible action keys.
	if d.frame.Width < minCanvasWidth || d.frame.Height < minCanvasHeight {
		switch e.Key() {
		case tcell.KeyCtrlQ:
			return Input{Kind: Close}
		case tcell.KeyCtrlC:
			return Input{Kind: Interrupt}
		case tcell.KeyEscape:
			return Input{Kind: KeyEscape}
		case tcell.KeyRune:
			if e.Rune() == 'q' && e.Modifiers() == tcell.ModNone && d.model.InputMode != InsertMode {
				return Input{Kind: Close}
			}
		}
		return Input{}
	}
	if e.Key() == tcell.KeyCtrlQ {
		return Input{Kind: Close}
	}
	if e.Key() == tcell.KeyCtrlC {
		return Input{Kind: Interrupt}
	}
	if e.Key() == tcell.KeyRune && e.Rune() == 'q' && e.Modifiers() == tcell.ModNone && d.model.InputMode != InsertMode {
		return Input{Kind: Close}
	}
	if (e.Key() == tcell.KeyUp || e.Key() == tcell.KeyDown) && e.Modifiers()&tcell.ModAlt != 0 {
		delta := 1
		if e.Key() == tcell.KeyUp {
			delta = -1
		}
		d.scroll = min(max(0, d.scroll+delta), d.frame.MaxScroll)
		return Input{}
	}
	if d.model.Busy || d.model.Closing {
		if d.model.Screen == Review || d.model.Screen == SettingsReview || d.model.Screen == Result {
			switch e.Key() {
			case tcell.KeyCtrlD, tcell.KeyPgDn:
				return d.navigate(1, true)
			case tcell.KeyCtrlU, tcell.KeyPgUp:
				return d.navigate(-1, true)
			case tcell.KeyRune:
				if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) != 0 {
					return Input{}
				}
				if e.Rune() == 'j' {
					return d.navigate(1, false)
				}
				if e.Rune() == 'k' {
					return d.navigate(-1, false)
				}
				if e.Rune() == 'G' {
					d.scroll = d.frame.MaxScroll
				}
				if e.Rune() == 'g' {
					if prefix {
						d.scroll = 0
					} else {
						d.gPrefix = true
					}
				}
			case tcell.KeyUp:
				return d.navigate(-1, false)
			case tcell.KeyDown:
				return d.navigate(1, false)
			}
		}
		return Input{}
	}
	if d.model.InputMode == InsertMode {
		switch e.Key() {
		case tcell.KeyRune:
			if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
				return Input{Kind: Text, Text: string(e.Rune())}
			}
		case tcell.KeyEscape:
			return Input{Kind: ExitInsert}
		case tcell.KeyEnter:
			return Input{Kind: KeyEnter}
		case tcell.KeyCtrlU:
			return Input{Kind: ClearField}
		case tcell.KeyBackspace, tcell.KeyBackspace2:
			return Input{Kind: KeyBackspace}
		case tcell.KeyTab:
			return Input{Kind: KeyTab}
		case tcell.KeyBacktab:
			return Input{Kind: KeyBackTab}
		}
		return Input{}
	}
	switch e.Key() {
	case tcell.KeyCtrlL:
		return Input{Kind: ClickField, Field: SourceField}
	case tcell.KeyCtrlF:
		return Input{Kind: ClickField, Field: SearchField}
	case tcell.KeyCtrlU:
		return d.navigate(-1, true)
	case tcell.KeyCtrlD:
		return d.navigate(1, true)
	case tcell.KeyTab:
		return Input{Kind: KeyTab}
	case tcell.KeyBacktab:
		return Input{Kind: KeyBackTab}
	case tcell.KeyLeft:
		return Input{Kind: KeyLeft}
	case tcell.KeyRight:
		return Input{Kind: KeyRight}
	case tcell.KeyUp:
		return d.navigate(-1, false)
	case tcell.KeyDown:
		return d.navigate(1, false)
	case tcell.KeyPgUp:
		if d.model.Screen == Inventory {
			return Input{Kind: KeyPageUp}
		}
		return d.navigate(-1, true)
	case tcell.KeyPgDn:
		if d.model.Screen == Inventory {
			return Input{Kind: KeyPageDown}
		}
		return d.navigate(1, true)
	case tcell.KeyEnter:
		return Input{Kind: KeyEnter}
	case tcell.KeyEscape:
		return Input{Kind: KeyEscape}
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		return Input{Kind: KeyBackspace}
	case tcell.KeyF2:
		return Input{Kind: ClickAction, Action: Create}
	case tcell.KeyF3:
		return Input{Kind: ClickAction, Action: Open}
	case tcell.KeyF4:
		return Input{Kind: ClickAction, Action: Remove}
	case tcell.KeyF5:
		return Input{Kind: ClickAction, Action: Refresh}
	case tcell.KeyRune:
		if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) != 0 {
			return Input{}
		}
		switch e.Rune() {
		case 'j':
			return d.navigate(1, false)
		case 'k':
			return d.navigate(-1, false)
		case 'S':
			if d.model.Screen == Inventory {
				return Input{Kind: ClickAction, Action: ActionSettings}
			}
		case 'L':
			if row, ok := d.model.SelectedCheckout(); d.model.Screen == Inventory && ok && UIPreferenceEligible(row) {
				return Input{Kind: ClickAction, Action: ActionLabel}
			}
		case 'J', 'K':
			if d.model.Screen == Inventory || d.model.Screen == ScreenSettingsForm {
				a := MovePreferenceDown
				if e.Rune() == 'K' {
					a = MovePreferenceUp
				}
				if d.model.Screen == ScreenSettingsForm {
					for _, c := range d.model.Controls() {
						if c.Action == a {
							return Input{Kind: ClickAction, Action: a}
						}
					}
				} else if row, ok := d.model.SelectedCheckout(); ok && UIPreferenceEligible(row) && d.model.Search == "" {
					return Input{Kind: ClickAction, Action: a}
				}
			}
		case 'x', 'P':
			if d.model.Screen == ScreenSettingsForm {
				a := ReviewPresentation
				if e.Rune() == 'x' {
					a = DiscardSelectedPreference
				}
				for _, c := range d.model.Controls() {
					if c.Action == a {
						return Input{Kind: ClickAction, Action: a}
					}
				}
			}
		case 'h':
			return Input{Kind: KeyLeft}
		case 'l':
			return Input{Kind: KeyRight}
		case 'g', 'G':
			if e.Rune() == 'g' && !prefix {
				d.gPrefix = true
				return Input{}
			}
			kind := KeyFirst
			if e.Rune() == 'G' {
				kind = KeyLast
			}
			if d.model.Screen == Inventory {
				d.inventoryFocus = false
				d.pendingRowAnchor = true
			}
			if d.model.Screen == Review || d.model.Screen == SettingsReview || d.model.Screen == Result {
				d.scroll = 0
				if kind == KeyLast {
					d.scroll = d.frame.MaxScroll
				}
				return Input{}
			}
			return Input{Kind: kind}
		case 'v':
			return Input{Kind: ClickAction, Action: ToggleDetails}
		case 'i', 'a':
			if d.model.Screen == Result && e.Rune() == 'i' {
				return Input{Kind: ClickAction, Action: Inspect}
			}
			if d.model.Screen == RecoveryForm || d.model.GetFocus().Field != "" {
				return Input{Kind: EnterInsert}
			}
		case 'I':
			if d.model.Screen == RecoveryForm {
				return Input{Kind: ClickAction, Action: Inspect}
			}
		case 'R':
			if d.model.Screen == Inventory || d.model.Screen == Result {
				return Input{Kind: ClickAction, Action: Recovery}
			}
		case '/':
			if d.model.Screen == Inventory {
				return Input{Kind: ClickField, Field: SearchField}
			}
		case 's':
			if d.model.Screen == Inventory {
				return Input{Kind: ClickField, Field: SourceField}
			}
		case '[', ']':
			if d.model.Screen == Inventory {
				if e.Rune() == '[' {
					return Input{Kind: KeyPageUp}
				}
				return Input{Kind: KeyPageDown}
			}
		case 'n':
			if d.model.Screen == Review || d.model.Screen == SettingsReview {
				return Input{Kind: ClickAction, Action: Back}
			}
			if d.model.Screen == Inventory {
				return Input{Kind: ClickAction, Action: Create}
			}
		case 'o':
			if d.model.Screen == Inventory {
				return Input{Kind: ClickAction, Action: Open}
			}
		case 'd':
			if d.model.Screen == Inventory {
				return Input{Kind: ClickAction, Action: Remove}
			}
		case 'r':
			if d.model.Screen == Inventory {
				return Input{Kind: ClickAction, Action: Refresh}
			}
		case 'p':
			if d.model.Screen == ScreenSettingsForm && d.model.Settings.PlacementReady {
				return Input{Kind: ClickAction, Action: ReviewPlacement}
			}
			if d.model.Screen == CreateForm || d.model.Screen == RemoveForm || d.model.Screen == RecoveryForm {
				return Input{Kind: ClickAction, Action: Preview}
			}
		case 'f':
			if d.model.Screen == RemoveForm {
				return Input{Kind: ClickAction, Action: ForceReview}
			}
		case 'y':
			if settingsReviewCurrent(d.model) && d.frame.BodyHeight > 0 {
				return Input{Kind: ClickAction, Action: SavePreferences}
			}
			if frozen := d.model.Frozen; d.model.Screen == Review && frozen != nil && frozen.SourceGeneration == d.model.SourceGeneration && frozen.FormRevision == d.model.FormRevision && d.frame.BodyHeight > 0 {
				return Input{Kind: ClickAction, Action: Apply}
			}
		case ' ':
			if d.model.Screen == RecoveryForm {
				return Input{Kind: ClickAction, Action: ToggleRecoveryChoice}
			}
			a := d.model.GetFocus().Action
			if a == ToggleMode || a == ToggleQuiescence || a == ToggleForceLoss {
				return Input{Kind: ClickAction, Action: a}
			}
		}
	}
	return Input{}
}
