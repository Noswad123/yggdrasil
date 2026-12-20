package worktreeui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gdamore/tcell/v2/terminfo"

	"yggdrasil/internal/worktree"
)

func simulationDriver(t *testing.T) (*screenDriver, tcell.SimulationScreen) {
	t.Helper()
	s := tcell.NewSimulationScreen("UTF-8")
	d := NewScreenDriver(s).(*screenDriver)
	if err := d.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Fini)
	return d, s
}

func drawSimulation(t *testing.T, d *screenDriver, m Model) {
	t.Helper()
	if err := d.Draw(m); err != nil {
		t.Fatal(err)
	}
}

func pollSimulation(t *testing.T, d *screenDriver, s tcell.Screen, e tcell.Event) Input {
	t.Helper()
	if err := s.PostEvent(e); err != nil {
		t.Fatal(err)
	}
	in, err := d.Poll()
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func keySimulation(t *testing.T, d *screenDriver, s tcell.Screen, key tcell.Key) Input {
	t.Helper()
	return pollSimulation(t, d, s, tcell.NewEventKey(key, 0, tcell.ModNone))
}

func terminalReviewModel() Model {
	m := NewModel(Options{SourceDir: "/repo"})
	m.Screen = Review
	m.Frozen = &FrozenReview{SourceGeneration: m.SourceGeneration, FormRevision: m.FormRevision, Plan: worktree.Plan{Action: "remove", Path: "/target", Digest: "frozen"}}
	return m
}

func TestScreenDriverReviewConfirmation(t *testing.T) {
	d, s := simulationDriver(t)
	m := terminalReviewModel()
	drawSimulation(t, d, m)
	if in := keySimulation(t, d, s, tcell.KeyCtrlY); in.Kind != "" {
		t.Fatal("retired Ctrl+Y applied", in)
	}
	in := keySimulation(t, d, s, tcell.KeyTab)
	m, _ = Update(m, in)
	drawSimulation(t, d, m)
	if m.GetFocus().Action != Apply {
		t.Fatal("tab did not focus Apply")
	}
	in = keySimulation(t, d, s, tcell.KeyEnter)
	noApply, effects := Update(m, in)
	if len(effects) != 0 || noApply.Frozen == nil {
		t.Fatal("Enter applied mutation")
	}
	in = pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone))
	if in.Kind != ClickAction || in.Action != Apply {
		t.Fatal("Normal y not semantic apply", in)
	}
	_, effects = Update(m, in)
	if len(effects) != 1 || effects[0].Kind != ApplyPlan {
		t.Fatal("Normal y did not apply frozen plan")
	}
	var applyHit *hitRegion
	for i := range d.frame.hits {
		if d.frame.hits[i].input.Action == Apply {
			applyHit = &d.frame.hits[i]
			break
		}
	}
	if applyHit == nil {
		t.Fatal("focused Apply not auto-scrolled into view")
	}
	mouse := pollSimulation(t, d, s, tcell.NewEventMouse(applyHit.x, applyHit.y, tcell.Button1, tcell.ModNone))
	if mouse != in {
		t.Fatal("mouse and keyboard Apply differ", mouse, in)
	}
	if held := pollSimulation(t, d, s, tcell.NewEventMouse(applyHit.x+1, applyHit.y, tcell.Button1, tcell.ModNone)); held.Kind != "" {
		t.Fatal("mouse drag retriggered", held)
	}
	_ = pollSimulation(t, d, s, tcell.NewEventMouse(0, 0, tcell.ButtonNone, tcell.ModNone))
	if outside := pollSimulation(t, d, s, tcell.NewEventMouse(79, 0, tcell.Button1, tcell.ModNone)); outside.Kind != "" {
		t.Fatal("outside visible hit activated", outside)
	}
	m.Screen = Inventory
	m.Focus = 0
	drawSimulation(t, d, m)
	if in := keySimulation(t, d, s, tcell.KeyCtrlY); in.Kind != "" {
		t.Fatal("global Apply shortcut")
	}
}

func TestScreenDriverPasteNeverCommands(t *testing.T) {
	d, s := simulationDriver(t)
	m := terminalReviewModel()
	m.Focus = 1
	drawSimulation(t, d, m)
	if in := pollSimulation(t, d, s, tcell.NewEventPaste(true)); in.Kind != "" {
		t.Fatal(in)
	}
	for _, key := range []tcell.Key{tcell.KeyEnter, tcell.KeyEscape, tcell.KeyCtrlY, tcell.KeyCtrlQ, tcell.KeyCtrlC, tcell.KeyF4, tcell.KeyTab, tcell.KeyBackspace} {
		if in := keySimulation(t, d, s, key); in.Kind != "" {
			t.Fatal("paste dispatched command", key, in)
		}
	}
	in := pollSimulation(t, d, s, tcell.NewEventPaste(false))
	if in.Kind != Paste || !strings.ContainsRune(in.Text, '\x19') {
		t.Fatal("paste did not retain control data", in)
	}
	after, effects := Update(m, in)
	if len(effects) != 0 || after.Frozen == nil {
		t.Fatal("pasted commands applied")
	}
	m = NewModel(Options{SourceDir: "/repo"})
	m, _ = Update(m, Input{Kind: EnterInsert})
	drawSimulation(t, d, m)
	_ = pollSimulation(t, d, s, tcell.NewEventPaste(true))
	for _, r := range "界branch" {
		if in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)); in.Kind != "" {
			t.Fatal(in)
		}
	}
	in = pollSimulation(t, d, s, tcell.NewEventPaste(false))
	m, effects = Update(m, in)
	if m.SourceInput != "/repo界branch" || len(effects) != 0 {
		t.Fatal("Unicode paste lost", m.SourceInput)
	}
	drawSimulation(t, d, m)
	bad := pollSimulation(t, d, s, tcell.NewEventClipboard([]byte("bad\ntext")))
	after, _ = Update(m, bad)
	if after.SourceInput != m.SourceInput || after.Message == "" {
		t.Fatal("multiline paste accepted")
	}
	bad = pollSimulation(t, d, s, tcell.NewEventClipboard([]byte{0xff}))
	after, _ = Update(m, bad)
	if after.SourceInput != m.SourceInput || after.Message == "" {
		t.Fatal("invalid UTF-8 paste accepted")
	}
	_ = pollSimulation(t, d, s, tcell.NewEventPaste(true))
	for i := 0; i < MaxTextBytes+1; i++ {
		_ = pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone))
	}
	in = pollSimulation(t, d, s, tcell.NewEventPaste(false))
	if in.Kind != Paste || len(in.Text) != MaxTextBytes+1 {
		t.Fatal("paste overflow not bounded/rejected")
	}
	after, _ = Update(m, in)
	if after.SourceInput != m.SourceInput || after.Message == "" {
		t.Fatal("overflow paste accepted")
	}
	m = NewModel(Options{})
	m, _ = Update(m, Input{Kind: EnterInsert})
	drawSimulation(t, d, m)
	in = pollSimulation(t, d, s, tcell.NewEventClipboard([]byte(strings.Repeat("x", MaxTextBytes))))
	after, effects = Update(m, in)
	if len(after.SourceInput) != MaxTextBytes || len(effects) != 0 {
		t.Fatal("4096-byte paste boundary not accepted as data")
	}
}

func TestScreenDriverKeyboardEditingResizeAndScroll(t *testing.T) {
	d, s := simulationDriver(t)
	m := NewModel(Options{SourceDir: ""})
	m, _ = Update(m, Input{Kind: EnterInsert})
	drawSimulation(t, d, m)
	for _, r := range "界e" {
		in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
		m, _ = Update(m, in)
		drawSimulation(t, d, m)
	}
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyBackspace2))
	drawSimulation(t, d, m)
	if m.SourceInput != "界" {
		t.Fatal("backspace split UTF-8", m.SourceInput)
	}
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyCtrlU))
	drawSimulation(t, d, m)
	if m.SourceInput != "" {
		t.Fatal("Ctrl+U failed")
	}
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyEscape))
	drawSimulation(t, d, m)
	m, _ = Update(m, pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, '/', tcell.ModNone)))
	drawSimulation(t, d, m)
	if m.GetFocus().Field != SearchField {
		t.Fatal("/ failed")
	}
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyEscape))
	drawSimulation(t, d, m)
	m, _ = Update(m, pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 's', tcell.ModNone)))
	drawSimulation(t, d, m)
	if m.GetFocus().Field != SourceField {
		t.Fatal("s failed")
	}
	s.SetSize(24, 8)
	in := pollSimulation(t, d, s, tcell.NewEventResize(24, 8))
	if in.Kind != Resize || in.Width != 24 || len(d.frame.hits) != 0 {
		t.Fatal("resize did not invalidate hits", in)
	}
	m, _ = Update(m, in)
	drawSimulation(t, d, m)
	for _, screen := range []Screen{Inventory, CreateForm, RemoveForm, RecoveryForm, Review, Result} {
		m.Screen, m.Focus = screen, 0
		m.InputMode = NormalMode
		drawSimulation(t, d, m)
		for range m.Controls() {
			m, _ = Update(m, keySimulation(t, d, s, tcell.KeyTab))
			drawSimulation(t, d, m)
			found := false
			for _, hit := range d.frame.hits {
				if hit.input.Field == m.GetFocus().Field && hit.input.Action == m.GetFocus().Action {
					found = true
				}
			}
			if !found {
				t.Fatal("small-screen focused control inaccessible", screen, m.GetFocus())
			}
		}
	}
	m = terminalReviewModel()
	m.Focus = 1
	drawSimulation(t, d, m)
	_ = pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'G', tcell.ModNone))
	drawSimulation(t, d, m)
	start := d.scroll
	if in := keySimulation(t, d, s, tcell.KeyPgUp); in.Kind != "" || d.scroll >= start {
		t.Fatal("review PgUp did not scroll", in, start, d.scroll)
	}
	drawSimulation(t, d, m)
	if in := pollSimulation(t, d, s, tcell.NewEventMouse(0, 3, tcell.WheelDown, tcell.ModNone)); in.Kind != "" {
		t.Fatal("review wheel emitted domain action", in)
	}
	m.Screen = CreateForm
	m.Focus = 0
	drawSimulation(t, d, m)
	if d.context == "" || d.frame.FocusLine < d.scroll || d.frame.FocusLine >= d.scroll+d.frame.BodyHeight {
		t.Fatal("new form did not reveal its own safe default focus")
	}
	s.SetSize(1, 1)
	drawSimulation(t, d, m)
	for _, key := range []tcell.Key{tcell.KeyF4, tcell.KeyEnter, tcell.KeyCtrlY} {
		if in := keySimulation(t, d, s, key); in.Kind != "" {
			t.Fatal("hidden action in tiny terminal", in)
		}
	}
}

func TestScreenDriverInventoryMouseSelectionAndShortcuts(t *testing.T) {
	d, s := simulationDriver(t)
	m := NewModel(Options{})
	m.Page.Items = []worktree.Checkout{{Path: "/one"}, {Path: "/two"}}
	drawSimulation(t, d, m)
	var rowHit *hitRegion
	for i := range d.frame.hits {
		if d.frame.hits[i].input.Kind == ClickRow {
			rowHit = &d.frame.hits[i]
			break
		}
	}
	if rowHit == nil {
		t.Fatal("no visible inventory row")
	}
	in := pollSimulation(t, d, s, tcell.NewEventMouse(rowHit.x, rowHit.y, tcell.Button1, tcell.ModNone))
	if in.Kind != ClickRow {
		t.Fatal("row click opened checkout", in)
	}
	_, effects := Update(m, in)
	if len(effects) != 0 {
		t.Fatal("row click submitted backend effect")
	}
	if in := pollSimulation(t, d, s, tcell.NewEventMouse(0, 3, tcell.WheelDown, tcell.ModNone)); in.Kind != KeyDown {
		t.Fatal("inventory wheel did not navigate", in)
	}
	for key, want := range map[tcell.Key]Input{
		tcell.KeyF2: {Kind: ClickAction, Action: Create}, tcell.KeyF3: {Kind: ClickAction, Action: Open},
		tcell.KeyF4: {Kind: ClickAction, Action: Remove}, tcell.KeyF5: {Kind: ClickAction, Action: Refresh},
		tcell.KeyCtrlQ: {Kind: Close}, tcell.KeyCtrlC: {Kind: Interrupt},
		tcell.KeyPgUp: {Kind: KeyPageUp}, tcell.KeyPgDn: {Kind: KeyPageDown},
		tcell.KeyBacktab: {Kind: KeyBackTab}, tcell.KeyLeft: {Kind: KeyLeft}, tcell.KeyRight: {Kind: KeyRight},
	} {
		if got := keySimulation(t, d, s, key); got != want {
			t.Errorf("key %v: got %+v, want %+v", key, got, want)
		}
	}
	m.Screen = Review
	m.Focus = 0
	drawSimulation(t, d, m)
	if in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone)); in.Kind != "" {
		t.Fatal("y applied without a frozen review")
	}
}

type lifecycleScreen struct {
	tcell.Screen
	initError                    error
	finis                        int
	disabledMouse, disabledPaste bool
}

func (s *lifecycleScreen) Init() error {
	if err := s.Screen.Init(); err != nil {
		return err
	}
	return s.initError
}
func (s *lifecycleScreen) Fini()         { s.finis++; s.Screen.Fini() }
func (s *lifecycleScreen) DisableMouse() { s.disabledMouse = true; s.Screen.DisableMouse() }
func (s *lifecycleScreen) DisablePaste() { s.disabledPaste = true; s.Screen.DisablePaste() }

func TestScreenDriverLifecycleAndWake(t *testing.T) {
	s := &lifecycleScreen{Screen: tcell.NewSimulationScreen("UTF-8")}
	d := NewScreenDriver(s)
	d.Wake() // Safe before Init, without posting to an uninitialized screen.
	if err := d.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Fini)
	d.Wake()
	if in, err := d.Poll(); err != nil || in.Kind != "" {
		t.Fatal("wake must be empty input", in, err)
	}
	for i := 0; i < 100; i++ {
		if err := s.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone)); err != nil {
			break
		}
	}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			d.Wake()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Wake blocked on full event queue")
	}
	for s.HasPendingEvent() {
		if _, err := d.Poll(); err != nil {
			t.Fatal(err)
		}
	}
	d.Fini()
	d.Fini()
	d.Wake()
	if s.finis != 1 || !s.disabledMouse || !s.disabledPaste {
		t.Fatal("terminal cleanup not exclusively owned", s.finis)
	}
	if _, err := d.Poll(); err == nil {
		t.Fatal("Poll after Fini did not fail")
	}
	if err := d.Draw(NewModel(Options{})); err == nil {
		t.Fatal("Draw after Fini succeeded")
	}
	if err := d.Init(); err == nil {
		t.Fatal("reinitialized finalized driver")
	}
	if w, h := s.Size(); w != 0 || h != 0 {
		t.Fatal("simulation screen was not restored/closed", w, h)
	}
}

func TestScreenDriverInitFailureRestoresPartialScreen(t *testing.T) {
	s := &lifecycleScreen{Screen: tcell.NewSimulationScreen("UTF-8"), initError: errors.New("partial init")}
	d := NewScreenDriver(s)
	if err := d.Init(); err == nil || !strings.Contains(err.Error(), "partial init") {
		t.Fatal("missing Init error", err)
	}
	d.Fini()
	d.Wake()
	if s.finis != 1 {
		t.Fatal("partial screen not restored exactly once", s.finis)
	}
	if w, h := s.Size(); w != 0 || h != 0 {
		t.Fatal("partial screen still active")
	}
	if err := NewScreenDriver(nil).Init(); err == nil {
		t.Fatal("nil screen accepted")
	}
}

// Model the pinned TTY precondition: Stop before a successful Start panics
// because its stop channel does not exist. Close is independently necessary.
type partialTTY struct {
	started, closed bool
	startError      error
	panicOn         map[string]bool
	calls           []string
}

func (t *partialTTY) call(name string) {
	t.calls = append(t.calls, name)
	if t.panicOn[name] {
		panic("TTY " + name + " failure")
	}
}
func (t *partialTTY) Start() error {
	t.call("start")
	if t.startError != nil {
		return t.startError
	}
	t.started = true
	return nil
}
func (t *partialTTY) Stop() error {
	t.call("stop")
	if !t.started {
		panic("close of nil stop channel")
	}
	t.started = false
	return nil
}
func (t *partialTTY) Drain() error {
	t.call("drain")
	if !t.started {
		panic("drain before Start")
	}
	return nil
}
func (t *partialTTY) Close() error {
	t.closed = true
	t.call("close")
	return nil
}
func (t *partialTTY) NotifyResize(cb func()) {
	if cb == nil {
		t.call("unregister")
	}
}
func (t *partialTTY) WindowSize() (tcell.WindowSize, error) { return tcell.WindowSize{}, nil }
func (t *partialTTY) Read([]byte) (int, error)              { return 0, io.EOF }
func (t *partialTTY) Write(b []byte) (int, error)           { return len(b), nil }

type earlyFailureScreen struct {
	tcell.Screen
	tty       tcell.Tty
	finis     int
	start     bool
	initError error
}

func (s *earlyFailureScreen) Init() error {
	if s.start {
		if err := s.tty.Start(); err != nil {
			return err
		}
	}
	return s.initError
}
func (s *earlyFailureScreen) Fini()                  { s.finis++; panic("close of nil channel") }
func (s *earlyFailureScreen) Tty() (tcell.Tty, bool) { return s.tty, true }

func TestScreenDriverEarlyFailureRestoresTTYWithoutDoubleFini(t *testing.T) {
	for _, stage := range []string{"before Start", "after Start", "failed Start"} {
		t.Run(stage, func(t *testing.T) {
			cause := errors.New("early init failure")
			raw := &partialTTY{}
			if stage == "failed Start" {
				raw.startError = cause
			}
			s := &earlyFailureScreen{tty: &ownedTTY{Tty: raw}, start: stage != "before Start", initError: cause}
			d := NewScreenDriver(s)
			if err := d.Init(); !errors.Is(err, cause) {
				t.Fatal("lost original initialization error", err)
			}
			d.Fini()
			d.Wake()
			want := []string{"unregister", "close"}
			if stage == "after Start" {
				want = []string{"start", "unregister", "drain", "stop", "close"}
			}
			if stage == "failed Start" {
				want = []string{"start", "unregister", "close"}
			}
			if s.finis != 1 || !raw.closed || !reflect.DeepEqual(raw.calls, want) {
				t.Fatal("incorrect partial TTY cleanup", s.finis, raw.calls, want)
			}
		})
	}
}

// This is the actual pinned terminfo Init/Fini path with fake I/O, not an
// emulation of its unsupported-encoding failure. No user terminal is opened.
func TestScreenDriverPinnedUnsupportedEncodingBeforeStart(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.WORKTREEUI-UNSUPPORTED-ENCODING")
	raw := &partialTTY{}
	owned := &ownedTTY{Tty: raw}
	s, err := tcell.NewTerminfoScreenFromTtyTerminfo(owned, &terminfo.Terminfo{Name: "worktreeui-test", Columns: 80, Lines: 25})
	if err != nil {
		t.Fatal(err)
	}
	d := NewScreenDriver(s)
	if err := d.Init(); !errors.Is(err, tcell.ErrNoCharset) {
		t.Fatal("lost original encoding error", err)
	}
	d.Fini()
	d.Wake()
	if raw.started || !raw.closed || !reflect.DeepEqual(raw.calls, []string{"unregister", "close"}) {
		t.Fatal("pre-Start cleanup called Drain/Stop or leaked TTY", raw.calls)
	}
}

func TestScreenDriverPartialCleanupPanicsDoNotSkipClose(t *testing.T) {
	for _, step := range []string{"unregister", "drain", "stop", "close", "all"} {
		t.Run(step, func(t *testing.T) {
			cause := errors.New("original init error")
			raw := &partialTTY{panicOn: map[string]bool{step: true}}
			if step == "all" {
				raw.panicOn = map[string]bool{"unregister": true, "drain": true, "stop": true, "close": true}
			}
			s := &earlyFailureScreen{tty: &ownedTTY{Tty: raw}, start: true, initError: cause}
			d := NewScreenDriver(s)
			err := d.Init()
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), "panicked") {
				t.Fatal("cleanup panic replaced original Init error", err)
			}
			d.Fini()
			want := []string{"start", "unregister", "drain", "stop", "close"}
			if !raw.closed || !reflect.DeepEqual(raw.calls, want) || s.finis != 1 {
				t.Fatal("cleanup operation skipped or repeated", raw.calls)
			}
		})
	}
}

func TestScreenDriverForeignTTYDoesNotGuessStartState(t *testing.T) {
	cause := errors.New("foreign init failure")
	raw := &partialTTY{}
	s := &earlyFailureScreen{tty: raw, initError: cause}
	d := NewScreenDriver(s)
	err := d.Init()
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "Start state unknown") {
		t.Fatal("untracked TTY limit not reported", err)
	}
	if !raw.closed || !reflect.DeepEqual(raw.calls, []string{"unregister", "close"}) {
		t.Fatal("foreign unstarted TTY was drained/stopped or leaked", raw.calls)
	}
	d.Fini()
}

func TestScreenDriverPollReturnsEventError(t *testing.T) {
	d, s := simulationDriver(t)
	event := tcell.NewEventError(io.EOF)
	if err := s.PostEvent(event); err != nil {
		t.Fatal(err)
	}
	in, err := d.Poll()
	if in != (Input{}) || err != event || err.Error() != io.EOF.Error() {
		t.Fatal("terminal read failure swallowed", in, err)
	}
	// EventError does not close tcell's queue. Poll must report it immediately,
	// rather than silently returning an empty input and waiting on that queue.
	if err := s.PostEvent(tcell.NewEventInterrupt(nil)); err != nil {
		t.Fatal("event queue unexpectedly closed", err)
	}
	if in, err := d.Poll(); err != nil || in != (Input{}) {
		t.Fatal(in, err)
	}
}

type closedInputScreen struct{ tcell.Screen }

func (s *closedInputScreen) PollEvent() tcell.Event { return nil }

func TestScreenDriverClosedPoll(t *testing.T) {
	s := &closedInputScreen{Screen: tcell.NewSimulationScreen("UTF-8")}
	d := NewScreenDriver(s)
	if err := d.Init(); err != nil {
		t.Fatal(err)
	}
	defer d.Fini()
	if _, err := d.Poll(); err == nil {
		t.Fatal("closed screen Poll returned no error")
	}
}

func TestScreenDriverFormActionsMouseKeyboardEquivalent(t *testing.T) {
	for _, tc := range []struct {
		action Action
		key    tcell.Key
		screen Screen
	}{{Create, tcell.KeyF2, CreateForm}, {Remove, tcell.KeyF4, RemoveForm}} {
		t.Run(string(tc.action), func(t *testing.T) {
			d, s := simulationDriver(t)
			id := "registered"
			m := NewModel(Options{SourceDir: "/repo"})
			m.Page.Items = []worktree.Checkout{{Path: "/target", CheckoutID: &id, CheckoutRef: "exact-ref", Available: true}}
			for i, c := range m.Controls() {
				if c.Action == tc.action {
					m.Focus = i
				}
			}
			drawSimulation(t, d, m)
			// First draw defaults to the selected row. A focus change then exposes
			// the chosen footer control, exactly as Tab navigation would.
			d.focus = Control{}
			drawSimulation(t, d, m)
			var hit *hitRegion
			for i := range d.frame.hits {
				if d.frame.hits[i].input.Action == tc.action {
					hit = &d.frame.hits[i]
					break
				}
			}
			if hit == nil {
				t.Fatal("form action not visible")
			}
			mouse := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone))
			key := keySimulation(t, d, s, tc.key)
			if mouse != key {
				t.Fatal("mouse/keyboard actions differ", mouse, key)
			}
			mouseModel, mouseEffects := Update(m, mouse)
			keyModel, keyEffects := Update(m, key)
			if !reflect.DeepEqual(mouseModel, keyModel) || !reflect.DeepEqual(mouseEffects, keyEffects) || mouseModel.Screen != tc.screen || len(mouseEffects) != 0 {
				t.Fatal("form action bypassed preview or differs by input source")
			}
		})
	}
}

type quitWhenLoadedDriver struct {
	Driver
	screen tcell.Screen
	filled <-chan struct{}
}

func (d *quitWhenLoadedDriver) Draw(m Model) error {
	if d.filled != nil {
		<-d.filled
		d.filled = nil
	}
	if err := d.Driver.Draw(m); err != nil {
		return err
	}
	if !m.Busy && m.Page.Total == 7 {
		_ = d.screen.PostEvent(tcell.NewEventKey(tcell.KeyCtrlQ, 0, tcell.ModNone))
	}
	return nil
}

func TestScreenDriverRunnerDeliversCompletionWithFullQueue(t *testing.T) {
	s := tcell.NewSimulationScreen("UTF-8")
	filled := make(chan struct{})
	d := &quitWhenLoadedDriver{Driver: NewScreenDriver(s), screen: s, filled: filled}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	calls := 0
	backend := backendFunc(func(_ context.Context, req worktree.Request) worktree.Response {
		mu.Lock()
		calls++
		mu.Unlock()
		// The worker publishes after this queue is full; Wake must not block.
		for i := 0; i < 100; i++ {
			if err := s.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone)); err != nil {
				break
			}
		}
		if req.Action == "capabilities" {
			close(filled) // First Draw cannot Poll until the queue has filled.
			return worktree.Response{Capabilities: &worktree.Capabilities{}}
		}
		return worktree.Response{Repository: &worktree.Repository{SourceDir: "/repo"}, Page: &worktree.Page{Total: 7}}
	})
	done := make(chan error, 1)
	go func() { _, err := Run(ctx, d, backend, Options{SourceDir: "/repo"}); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("controller did not join after timeout")
		}
		t.Fatal("full event queue lost completion delivery")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatal("completion-driven first page not delivered", calls)
	}
}

func TestScreenDriverVimModesAndPreviewKeys(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(100, 32)
	m, _ := click(inventoryModel(), Create)
	m.Focus = 2
	drawSimulation(t, d, m)
	runeInput := func(r rune) Input { return d.key(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)) }
	for _, r := range "jyq" {
		in := runeInput(r)
		if in.Kind == Text || in.Kind == Paste {
			t.Fatal("Normal command became text", r, in)
		}
		n, _ := Update(m, in)
		if n.Form.Branch != "" {
			t.Fatal("Normal command edited field", r)
		}
	}
	m, _ = Update(m, runeInput('i'))
	drawSimulation(t, d, m)
	for _, r := range "jyqypf" {
		in := runeInput(r)
		if in.Kind != Text || in.Text != string(r) {
			t.Fatal("Insert printable key was a command", r, in)
		}
		m, _ = Update(m, in)
		drawSimulation(t, d, m)
	}
	m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone)))
	drawSimulation(t, d, m)
	if m.Screen != CreateForm || m.InputMode != NormalMode || m.Form.Branch != "jyqypf" {
		t.Fatal("Escape left editing incorrectly")
	}
	m, effects := Update(m, runeInput('p'))
	if len(effects) != 1 || effects[0].Kind != PreviewCreate || effects[0].Plan != nil {
		t.Fatal("Normal p was not preview-only")
	}
	drawSimulation(t, d, m)
	if in := runeInput('i'); in.Kind != "" {
		t.Fatal("busy mode changed", in)
	}
	if in := runeInput('q'); in.Kind != Close {
		t.Fatal("busy q did not request waiting close", in)
	}
	m = inventoryModel()
	drawSimulation(t, d, m)
	if in := runeInput('y'); in.Kind != "" {
		t.Fatal("y outside Review was Apply", in)
	}
	m = terminalReviewModel()
	drawSimulation(t, d, m)
	// y is explicit confirmation even with the safe default Back focus.
	m.FormRevision++
	drawSimulation(t, d, m)
	if in := runeInput('y'); in.Kind != "" {
		t.Fatal("stale Review produced Apply", in)
	}
	m.FormRevision--
	drawSimulation(t, d, m)
	if in := runeInput('y'); in.Kind != ClickAction || in.Action != Apply {
		t.Fatal("Review y not explicit confirmation", in)
	}
	m, _ = Update(m, runeInput('y'))
	drawSimulation(t, d, m)
	m, effects = Update(m, runeInput('q'))
	if !m.Closing || !m.Busy || m.Cancelled || len(effects) != 0 {
		t.Fatal("q interrupted Apply instead of waiting")
	}
}

func TestScreenDriverVimPagingAndPrefix(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(100, 32)
	m := inventoryModel()
	for i := 0; i < 100; i++ {
		m.Page.Items = append(m.Page.Items, worktree.Checkout{Path: "/row"})
	}
	drawSimulation(t, d, m)
	runeInput := func(r rune) Input { return d.key(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)) }
	if in := runeInput('g'); in.Kind != "" || !d.gPrefix {
		t.Fatal("first g was not bounded local prefix", in)
	}
	drawSimulation(t, d, m)
	m, effects := Update(m, runeInput('g'))
	if m.Selected != 0 || len(effects) != 0 || d.gPrefix {
		t.Fatal("gg did not stay local")
	}
	m, effects = Update(m, runeInput('G'))
	if m.Selected != len(m.VisibleRows())-1 || len(effects) != 0 {
		t.Fatal("G did not select last loaded row")
	}
	drawSimulation(t, d, m)
	in := d.key(tcell.NewEventKey(tcell.KeyCtrlU, 0, tcell.ModNone))
	if in.Kind != KeyUp || in.Row != max(1, d.frame.BodyHeight/2) {
		t.Fatal("Normal Ctrl+U was not half viewport", in)
	}
	n, effects := Update(m, in)
	if n.Selected != m.Selected-max(1, d.frame.BodyHeight/2) || len(effects) != 0 || n.SourceInput != m.SourceInput {
		t.Fatal("half viewport cleared text or requested native page")
	}
	in = d.key(tcell.NewEventKey(tcell.KeyCtrlD, 0, tcell.ModNone))
	if in.Kind != KeyDown || in.Row != max(1, d.frame.BodyHeight/2) {
		t.Fatal("Ctrl+D was not half viewport", in)
	}
	if in := runeInput(']'); in.Kind != KeyPageDown {
		t.Fatal("] was not native paging", in)
	}
	if in := runeInput('['); in.Kind != KeyPageUp {
		t.Fatal("[ was not native paging", in)
	}
	_ = runeInput('g')
	_ = runeInput('h')
	if in := runeInput('g'); in.Kind != "" {
		t.Fatal("unrelated key did not reset g prefix", in)
	}
	m, _ = click(m, Create)
	drawSimulation(t, d, m)
	if d.gPrefix {
		t.Fatal("screen transition retained g prefix")
	}
	m = terminalReviewModel()
	s.SetSize(24, 8)
	drawSimulation(t, d, m)
	_ = runeInput('G')
	if d.scroll != d.frame.MaxScroll || d.scroll == 0 {
		t.Fatal("Review G did not scroll to end")
	}
	_ = runeInput('g')
	_ = runeInput('g')
	if d.scroll != 0 {
		t.Fatal("Review gg did not scroll to top")
	}
	_ = runeInput('g')
	m.Busy = true
	drawSimulation(t, d, m)
	if d.gPrefix {
		t.Fatal("native work transition retained prefix")
	}
	_ = runeInput('G')
	if d.scroll != d.frame.MaxScroll {
		t.Fatal("busy state blocked view scrolling")
	}
	s.SetSize(1, 1)
	drawSimulation(t, d, m)
	for _, r := range "ynpodrfvisgG/[] " {
		if in := runeInput(r); in.Kind != "" {
			t.Fatal("tiny frame exposed hidden key", r, in)
		}
	}
	if in := runeInput('q'); in.Kind != Close {
		t.Fatal("tiny frame blocked q", in)
	}
}

func TestScreenDriverVimRemovePreviewsKeepAcknowledgementsIndependent(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(100, 32)
	m := inventoryModel()
	m.Selected = 1
	m, _ = click(m, Remove)
	drawSimulation(t, d, m)
	key := func(r rune) Input { return d.key(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)) }
	for _, r := range "pf" {
		n, effects := Update(m, key(r))
		if len(effects) != 0 || n.Frozen != nil || n.Form.Quiescence || n.Form.ForceLoss {
			t.Fatal("preview shortcut supplied acknowledgements", r)
		}
	}
	m, _ = click(m, ToggleQuiescence)
	drawSimulation(t, d, m)
	if _, effects := Update(m, key('f')); len(effects) != 0 {
		t.Fatal("force shortcut substituted quiescence for loss acknowledgement")
	}
	n, effects := Update(m, key('p'))
	if len(effects) != 1 || effects[0].Kind != PreviewRemove || effects[0].Remove.Force || n.Frozen != nil {
		t.Fatal("p was not protected preview-only")
	}
	m, _ = click(m, ToggleForceLoss)
	drawSimulation(t, d, m)
	n, effects = Update(m, key('f'))
	if len(effects) != 1 || effects[0].Kind != PreviewRemove || !effects[0].Remove.Force || !effects[0].Remove.QuiescenceAck.Confirmed || n.Frozen != nil {
		t.Fatal("f was not force preview-only")
	}
}

func TestScreenDriverInsertEnterKeepsFieldSemantics(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(100, 32)
	for _, field := range []Field{SourceField, SearchField, PathField} {
		t.Run(string(field), func(t *testing.T) {
			m := inventoryModel()
			if field == PathField {
				m, _ = click(m, Create)
			}
			m = focus(m, field)
			m, _ = Update(m, Input{Kind: ClearField})
			m, _ = Update(m, Input{Kind: Text, Text: "/edited"})
			drawSimulation(t, d, m)
			if in := keySimulation(t, d, s, tcell.KeyEscape); in.Kind != ExitInsert {
				t.Fatal("Insert Escape did not leave editing", in)
			}
			_ = pollSimulation(t, d, s, tcell.NewEventPaste(true))
			if in := keySimulation(t, d, s, tcell.KeyEnter); in.Kind != "" {
				t.Fatal("pasted Enter dispatched a command", in)
			}
			paste := pollSimulation(t, d, s, tcell.NewEventPaste(false))
			after, effects := Update(m, paste)
			if paste.Kind != Paste || len(effects) != 0 || after.InputMode != InsertMode || after.SourceGeneration != m.SourceGeneration || after.ControlText(field) != m.ControlText(field) {
				t.Fatal("pasted Enter submitted or exited editing", paste)
			}
			in := keySimulation(t, d, s, tcell.KeyEnter)
			if in.Kind != KeyEnter {
				t.Fatal("Insert Enter lost reducer semantics", in)
			}
			after, effects = Update(m, in)
			if after.InputMode != NormalMode {
				t.Fatal("Insert Enter did not return to Normal")
			}
			if field == SourceField {
				if len(effects) != 1 || effects[0].Kind != LoadPage || effects[0].SourceDir != "/edited" || after.SourceGeneration != m.SourceGeneration+1 {
					t.Fatal("source Enter did not commit via read-only load", effects)
				}
			} else if len(effects) != 0 || after.Screen != m.Screen || after.ControlText(field) != m.ControlText(field) {
				t.Fatal("search/form Enter submitted or lost edits", effects)
			}
		})
	}
}

func viewportInventory() Model {
	m := inventoryModel()
	for i := 0; i < 40; i++ {
		row := m.Page.Items[1]
		row.Path = fmt.Sprintf("/checkout-%02d", i)
		row.CheckoutRef = fmt.Sprintf("exact-ref-%02d", i)
		m.Page.Items = append(m.Page.Items, row)
	}
	return m
}

func TestScreenDriverSearchTypingKeepsTinyEditorVisible(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(24, 8)
	m := inventoryModel()
	drawSimulation(t, d, m)
	m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, '/', tcell.ModNone)))
	drawSimulation(t, d, m)
	for _, r := range "topic" {
		in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
		var effects []Effect
		m, effects = Update(m, in)
		drawSimulation(t, d, m)
		if len(effects) != 0 || m.InputMode != InsertMode || len(m.VisibleRows()) != 1 {
			t.Fatal("matching search key did not stay in local Insert editing", in)
		}
		visible := false
		for _, hit := range d.frame.hits {
			if hit.input.Kind == ClickField && hit.input.Field == SearchField && hit.y == d.frame.CursorY {
				visible = true
			}
		}
		x, y, cursor := s.GetCursor()
		if !visible || !cursor || x != d.frame.CursorX || y != d.frame.CursorY || y < 3 || y >= 3+d.frame.BodyHeight {
			t.Fatal("typing search scrolled its active editor/cursor offscreen", m.Search, d.frame)
		}
	}
}

func TestScreenDriverResizeKeepsBrowsedCheckoutAndActionBinding(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(100, 32)
	m := viewportInventory()
	drawSimulation(t, d, m)
	for i := 0; i < 35; i++ {
		m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'j', tcell.ModNone)))
		drawSimulation(t, d, m)
	}
	selected := m.Selected
	s.SetSize(40, 12)
	m, _ = Update(m, pollSimulation(t, d, s, tcell.NewEventResize(40, 12)))
	drawSimulation(t, d, m)
	if m.Selected != selected || d.frame.SelectedLine < d.scroll || d.frame.SelectedLine >= d.scroll+d.frame.BodyHeight {
		t.Fatal("resize abandoned the browsed checkout for default Source focus", selected, d.frame)
	}
	var selectedHit *hitRegion
	for i := range d.frame.hits {
		hit := &d.frame.hits[i]
		if hit.input.Kind == ClickRow && hit.input.Row == selected {
			selectedHit = hit
			break
		}
	}
	if selectedHit == nil {
		t.Fatal("resized selected checkout has no visible row hit")
	}
	row, _ := m.SelectedCheckout()
	in := pollSimulation(t, d, s, tcell.NewEventMouse(selectedHit.x, selectedHit.y, tcell.Button1, tcell.ModNone))
	m, effects := Update(m, in)
	if in.Kind != ClickRow || in.Row != selected || len(effects) != 0 {
		t.Fatal("resized row hit no longer denotes the visible selected checkout", in)
	}
	_, effects = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'o', tcell.ModNone)))
	if len(effects) != 1 || effects[0].Kind != ReadOpen || effects[0].Open.Path != row.Path || effects[0].ExpectedCheckoutRef != row.CheckoutRef {
		t.Fatal("Open lost its binding to the visible selected checkout", effects)
	}
	n, effects := Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'd', tcell.ModNone)))
	if len(effects) != 0 || n.Screen != RemoveForm || n.Form.Target == nil || n.Form.Target.Path != row.Path || n.Form.Target.CheckoutRef != row.CheckoutRef {
		t.Fatal("removal review lost its binding to the visible selected checkout")
	}
}

func TestScreenDriverResizeKeepsActiveEditorOrControl(t *testing.T) {
	for _, editing := range []bool{true, false} {
		t.Run(fmt.Sprintf("editing=%t", editing), func(t *testing.T) {
			d, s := simulationDriver(t)
			s.SetSize(100, 32)
			m := viewportInventory()
			drawSimulation(t, d, m)
			for i := 0; i < 35; i++ {
				m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'j', tcell.ModNone)))
				drawSimulation(t, d, m)
			}
			if editing {
				m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 's', tcell.ModNone)))
				drawSimulation(t, d, m)
				m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModNone)))
			} else {
				m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'l', tcell.ModNone)))
				if m.GetFocus().Action != UseSource {
					t.Fatal("control navigation did not focus UseSource")
				}
			}
			drawSimulation(t, d, m)
			s.SetSize(40, 12)
			m, _ = Update(m, pollSimulation(t, d, s, tcell.NewEventResize(40, 12)))
			drawSimulation(t, d, m)
			visible := false
			for _, hit := range d.frame.hits {
				if hit.input.Field == m.GetFocus().Field && hit.input.Action == m.GetFocus().Action {
					visible = true
				}
			}
			if !visible || editing && (d.frame.FocusLine < d.scroll || d.frame.FocusLine >= d.scroll+d.frame.BodyHeight) || !editing && d.frame.FocusLine != -1 {
				t.Fatal("resize abandoned active editor/control focus", m.GetFocus(), d.frame)
			}
			if editing {
				_, y, cursor := s.GetCursor()
				if !cursor || y != d.frame.CursorY || y < 3 || y >= 3+d.frame.BodyHeight {
					t.Fatal("resized Source editor lost its cursor")
				}
			} else {
				// Row navigation takes back the anchor even if a button stays focused.
				m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'j', tcell.ModNone)))
				drawSimulation(t, d, m)
				s.SetSize(40, 13)
				drawSimulation(t, d, m)
				if d.frame.SelectedLine < d.scroll || d.frame.SelectedLine >= d.scroll+d.frame.BodyHeight {
					t.Fatal("inactive button stole the row anchor after browsing resumed")
				}
			}
		})
	}
}

func TestScreenDriverClampedNavigationRevealsSelectedRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys string
		last bool
	}{
		{name: "first k", keys: "k"},
		{name: "last j", keys: "j", last: true},
		{name: "first gg", keys: "gg"},
		{name: "last G", keys: "G", last: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, s := simulationDriver(t)
			s.SetSize(40, 12)
			m := viewportInventory()
			m.ShowDetails = true
			if tc.last {
				m.Selected = len(m.VisibleRows()) - 1
			}
			drawSimulation(t, d, m)
			m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'l', tcell.ModNone)))
			drawSimulation(t, d, m)
			// Header controls no longer scroll the body. Deliberately move the
			// viewport away while keeping header focus to exercise clamped moves.
			d.scroll = d.frame.MaxScroll
			if tc.last {
				d.scroll = 0
			}
			drawSimulation(t, d, m)
			if m.GetFocus().Action != UseSource || d.frame.SelectedLine >= d.scroll && d.frame.SelectedLine < d.scroll+d.frame.BodyHeight {
				t.Fatal("test did not hide the selected row behind control focus")
			}
			before := clone(m)
			row, _ := m.SelectedCheckout()
			for _, r := range tc.keys {
				previous := m
				original := clone(previous)
				var effects []Effect
				m, effects = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)))
				if len(effects) != 0 || !reflect.DeepEqual(previous, original) {
					t.Fatal("local navigation did backend work or mutated its input")
				}
				drawSimulation(t, d, m)
			}
			selected, ok := m.SelectedCheckout()
			if !ok || m.Selected != before.Selected || !reflect.DeepEqual(selected, row) || !reflect.DeepEqual(m.Page, before.Page) {
				t.Fatal("clamped navigation changed the selected checkout/reference")
			}
			visible := false
			for _, hit := range d.frame.hits {
				if hit.input.Kind == ClickRow && hit.input.Row == m.Selected {
					visible = true
				}
			}
			if !visible || d.frame.SelectedLine < d.scroll || d.frame.SelectedLine >= d.scroll+d.frame.BodyHeight || d.pendingRowAnchor {
				t.Fatal("clamped navigation did not consume its intent and reveal a selected-row hit")
			}
			// A later explicit focus move must not inherit the consumed row intent.
			m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'l', tcell.ModNone)))
			drawSimulation(t, d, m)
			if m.GetFocus().Field != "" && (d.frame.FocusLine < d.scroll || d.frame.FocusLine >= d.scroll+d.frame.BodyHeight) || m.GetFocus().Action != "" && d.frame.FocusLine != -1 {
				t.Fatal("consumed row intent overrode later control focus")
			}
		})
	}
}

func TestScreenDriverPendingRowAnchorCannotHideInsertEditor(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(24, 8)
	m := viewportInventory()
	drawSimulation(t, d, m)
	m, _ = Update(m, d.key(tcell.NewEventKey(tcell.KeyRune, 'k', tcell.ModNone)))
	if !d.pendingRowAnchor {
		t.Fatal("clamped navigation did not record pending row intent")
	}
	m = focus(m, SearchField)
	drawSimulation(t, d, m)
	_, y, cursor := s.GetCursor()
	if d.pendingRowAnchor || !cursor || y != d.frame.CursorY || d.frame.FocusLine < d.scroll || d.frame.FocusLine >= d.scroll+d.frame.BodyHeight {
		t.Fatal("pending row intent hid Insert editor or was not consumed")
	}
}
