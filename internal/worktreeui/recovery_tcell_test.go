package worktreeui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"yggdrasil/internal/worktree"
)

func TestRecoveryTerminalEntryAndMouseEquivalence(t *testing.T) {
	d, s := simulationDriver(t)
	for _, size := range [][2]int{{24, 8}, {40, 12}, {80, 24}, {120, 30}} {
		s.SetSize(size[0], size[1])
		for _, screen := range []Screen{Inventory, Result} {
			m := NewModel(Options{SourceDir: "/browser"})
			m.Screen = screen
			if screen == Result {
				m.OperationSourceDir = "/retained"
				m.Operation = &worktree.Response{OperationID: ptrID(recoveryParent)}
			}
			for i, c := range m.Controls() {
				if c.Action == Recovery {
					m.Focus = i
				}
			}
			drawSimulation(t, d, m)
			keyboard := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'R', tcell.ModNone))
			if keyboard != (Input{Kind: ClickAction, Action: Recovery}) {
				t.Fatal("R is not recovery", keyboard)
			}
			found := false
			for _, hit := range d.frame.hits {
				if hit.input.Action != Recovery {
					continue
				}
				mouse := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone))
				_ = pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.ButtonNone, tcell.ModNone))
				if mouse != keyboard {
					t.Fatal("mouse recovery differs", mouse, keyboard)
				}
				found = true
			}
			if !found {
				t.Fatal("recovery has no visible mouse equivalent", size, screen)
			}
			n, effects := Update(m, keyboard)
			if len(effects) != 0 || n.Screen != RecoveryForm || n.Recovery.Choice != Observe {
				t.Fatal("entry started work")
			}
			if screen == Result && (n.Recovery.SourceDir != "/retained" || n.Recovery.OperationID != recoveryParent) {
				t.Fatal("entry lost parent attribution")
			}
		}
	}
	for _, screen := range []Screen{CreateForm, RemoveForm, RecoveryForm, Review} {
		m := recoveryModel()
		m.Screen = screen
		drawSimulation(t, d, m)
		if in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'R', tcell.ModNone)); in.Kind != "" {
			t.Fatal("R active outside inventory/result", screen, in)
		}
	}
}

func TestRecoveryTerminalEditingInspectionAndPreview(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(120, 30)
	key := func(r rune) Input { return pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)) }
	m := recoveryModel()
	for _, r := range []rune{'i', 'a'} {
		drawSimulation(t, d, m)
		n, effects := Update(m, key(r))
		if len(effects) != 0 || n.InputMode != InsertMode || n.GetFocus().Field != OperationIDField {
			t.Fatal("edit key did work", r)
		}
	}
	drawSimulation(t, d, m)
	fieldFound := false
	for _, hit := range d.frame.hits {
		if hit.input.Field != OperationIDField {
			continue
		}
		mouse := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone))
		_ = pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.ButtonNone, tcell.ModNone))
		clicked, effects := Update(m, mouse)
		typed, _ := Update(m, key('i'))
		if len(effects) != 0 || !reflect.DeepEqual(clicked, typed) {
			t.Fatal("mouse and keyboard ID editing differ")
		}
		fieldFound = true
	}
	if !fieldFound {
		t.Fatal("manual operation ID field has no mouse target")
	}
	drawSimulation(t, d, m)
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyEnter))
	if m.InputMode != InsertMode || m.GetFocus().Field != OperationIDField {
		t.Fatal("Enter did not edit ID")
	}
	drawSimulation(t, d, m)
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyCtrlU))
	for _, r := range "RpyqI" {
		drawSimulation(t, d, m)
		in := key(r)
		if in != (Input{Kind: Text, Text: string(r)}) {
			t.Fatal("insert rune dispatched action", in)
		}
		var effects []Effect
		m, effects = Update(m, in)
		if len(effects) != 0 || m.Closing {
			t.Fatal("literal edit started work/quit")
		}
	}
	if m.Recovery.OperationID != "RpyqI" {
		t.Fatal("literal input lost")
	}
	m, _ = Update(m, Input{Kind: ClearField})
	drawSimulation(t, d, m)
	_ = pollSimulation(t, d, s, tcell.NewEventPaste(true))
	for _, r := range recoveryOther {
		if in := key(r); in.Kind != "" {
			t.Fatal("paste key escaped data mode")
		}
	}
	m, effects := Update(m, pollSimulation(t, d, s, tcell.NewEventPaste(false)))
	if len(effects) != 0 || m.Recovery.OperationID != recoveryOther {
		t.Fatal("UUID paste lost")
	}
	drawSimulation(t, d, m)
	bad := pollSimulation(t, d, s, tcell.NewEventClipboard([]byte(strings.Repeat("x", MaxTextBytes+1))))
	n, effects := Update(m, bad)
	if len(bad.Text) != MaxTextBytes+1 || len(effects) != 0 || n.Recovery.OperationID != m.Recovery.OperationID || n.Message == "" {
		t.Fatal("paste not bounded/rejected")
	}
	for _, badText := range []string{"p\ny", "\x1bR", string([]byte{0xff})} {
		in := pollSimulation(t, d, s, tcell.NewEventClipboard([]byte(badText)))
		n, effects = Update(m, in)
		if len(effects) != 0 || n.Recovery.OperationID != m.Recovery.OperationID {
			t.Fatal("unsafe paste accepted")
		}
	}
	m, _ = Update(m, keySimulation(t, d, s, tcell.KeyEscape))
	drawSimulation(t, d, m)
	inspect := key('I')
	if inspect != (Input{Kind: ClickAction, Action: Inspect}) {
		t.Fatal("uppercase I not inspect")
	}
	inspecting, effects := Update(m, inspect)
	if !inspecting.Busy || len(effects) != 1 || effects[0].Kind != ReadInspect || effects[0].OperationID != recoveryOther || effects[0].SourceDir != "/original" {
		t.Fatal("inspect not read-only/source-bound", effects)
	}
	for _, r := range []rune{'I', 'p', ' '} {
		for i, c := range m.Controls() {
			want := map[rune]Action{'I': Inspect, 'p': Preview, ' ': ToggleRecoveryChoice}[r]
			if c.Action != want {
				continue
			}
			m.Focus = i
			drawSimulation(t, d, m)
			keyboard := key(r)
			found := false
			for _, hit := range d.frame.hits {
				if hit.input.Action != want {
					continue
				}
				mouse := pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.Button1, tcell.ModNone))
				_ = pollSimulation(t, d, s, tcell.NewEventMouse(hit.x, hit.y, tcell.ButtonNone, tcell.ModNone))
				if mouse != keyboard {
					t.Fatal("recovery action differs", r, mouse, keyboard)
				}
				found = true
			}
			if !found {
				t.Fatal("recovery button missing", r)
			}
		}
	}
	for i := range m.Controls() {
		m.Focus = i
		drawSimulation(t, d, m)
		if in := key('y'); in.Kind != "" {
			t.Fatal("form y applies", in)
		}
		n, effects = Update(m, keySimulation(t, d, s, tcell.KeyEnter))
		if len(effects) != 0 || n.InputMode != InsertMode {
			t.Fatal("Enter previewed/applied from form")
		}
	}
	for _, choice := range []RecoveryChoice{Observe, RetryAttachment} {
		m.Recovery.Choice = choice
		drawSimulation(t, d, m)
		_, effects = Update(m, key('p'))
		want := PreviewObserveReconcile
		if choice == RetryAttachment {
			want = PreviewAttachmentRetry
		}
		if len(effects) != 1 || effects[0].Kind != want {
			t.Fatal("p did not preview chosen action", effects)
		}
	}
}

func TestRecoveryTerminalNavigationReviewAndUnavailable(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(40, 12)
	m := recoveryModel()
	for _, test := range []struct {
		key  tcell.Key
		r    rune
		kind InputKind
	}{
		{tcell.KeyRune, 'j', KeyDown}, {tcell.KeyRune, 'k', KeyUp}, {tcell.KeyRune, 'h', KeyLeft}, {tcell.KeyRune, 'l', KeyRight},
		{tcell.KeyTab, 0, KeyTab}, {tcell.KeyBacktab, 0, KeyBackTab}, {tcell.KeyCtrlD, 0, KeyDown}, {tcell.KeyCtrlU, 0, KeyUp},
	} {
		drawSimulation(t, d, m)
		in := pollSimulation(t, d, s, tcell.NewEventKey(test.key, test.r, tcell.ModNone))
		if in.Kind != test.kind {
			t.Fatal("navigation kind", test, in)
		}
		if (test.key == tcell.KeyCtrlD || test.key == tcell.KeyCtrlU) && in.Row != max(1, d.frame.BodyHeight/2) {
			t.Fatal("recovery half-page count", in)
		}
	}
	drawSimulation(t, d, m)
	for i, r := range []rune{'g', 'g', 'G'} {
		in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
		if i == 0 && in.Kind != "" || i == 1 && in.Kind != KeyFirst {
			t.Fatal("gg did not move to first control", in)
		}
		if r == 'G' && in.Kind != KeyLast {
			t.Fatal("G not last control")
		}
		if in.Kind != "" {
			m, _ = Update(m, in)
			drawSimulation(t, d, m)
		}
	}
	if m.GetFocus().Action != Preview {
		t.Fatal("G did not focus preview")
	}
	m.Screen = Review
	m.Focus = 1
	m.Frozen = &FrozenReview{ReturnScreen: RecoveryForm, SourceGeneration: m.SourceGeneration, FormRevision: m.FormRevision, Plan: worktree.Plan{Action: "operation.reconcile", SourceDir: "/original", OperationID: recoveryParent, Digest: "frozen"}}
	drawSimulation(t, d, m)
	_, effects := Update(m, keySimulation(t, d, s, tcell.KeyEnter))
	if len(effects) != 0 {
		t.Fatal("review Enter applied")
	}
	in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone))
	if in.Action != Apply {
		t.Fatal("review y lost explicit apply")
	}
	for _, event := range []*tcell.EventKey{tcell.NewEventKey(tcell.KeyRune, 'n', tcell.ModNone), tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone)} {
		n, effects := Update(m, pollSimulation(t, d, s, event))
		if n.Screen != RecoveryForm || n.Frozen != nil || len(effects) != 0 {
			t.Fatal("review Back lost return screen")
		}
	}
	m.Frozen.FormRevision++
	drawSimulation(t, d, m)
	if in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, 'y', tcell.ModNone)); in.Kind != "" {
		t.Fatal("stale review y admitted")
	}
	for _, state := range []string{"busy", "closing", "tiny", "tiny-insert"} {
		m = recoveryModel()
		s.SetSize(40, 12)
		if state == "busy" {
			m.Busy = true
		}
		if state == "closing" {
			m.Closing = true
		}
		if strings.HasPrefix(state, "tiny") {
			s.SetSize(23, 7)
		}
		if state == "tiny-insert" {
			m.InputMode = InsertMode
		}
		drawSimulation(t, d, m)
		for _, r := range "RIpy q" {
			if r == 'q' && state != "tiny-insert" {
				continue
			}
			in := pollSimulation(t, d, s, tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
			if in.Kind != "" {
				t.Fatal("unavailable recovery dispatched key", state, r, in)
			}
		}
		if len(d.frame.hits) != 0 {
			t.Fatal("unavailable recovery has hits", state)
		}
	}
}

func TestRecoveryTerminalContextResetsIndependentStageScroll(t *testing.T) {
	d, s := simulationDriver(t)
	s.SetSize(40, 12)
	base := recoveryModel()
	base.Screen = Review
	base.Frozen = &FrozenReview{Plan: worktree.Plan{Digest: "plan-one", Action: "operation.reconcile", OperationID: recoveryParent, Warnings: []string{strings.Repeat("long native warning ", 50)}}}
	base.LastStage = &StageOutcome{SourceDir: "/old-stage", OperationID: recoveryParent, AttemptID: recoveryOther, Action: "operation.retry"}
	for _, edit := range []func(*Model){
		func(m *Model) { m.Recovery.SourceDir = "/another-source" },
		func(m *Model) { m.Recovery.OperationID = recoveryOther },
		func(m *Model) { m.Recovery.Choice = RetryAttachment },
		func(m *Model) { m.Frozen.Plan.Digest = "plan-two" },
		func(m *Model) { m.LastStage.OperationID = recoveryOther },
		func(m *Model) { m.LastStage.AttemptID = recoveryParent },
		func(m *Model) { m.LastStage.Action = "operation.reconcile" },
		func(m *Model) { m.LastStage.SourceDir = "/new-stage" },
	} {
		m := clone(base)
		drawSimulation(t, d, m)
		d.scroll = d.frame.MaxScroll
		d.gPrefix = true
		oldContext := d.context
		before := clone(m)
		edit(&m)
		if reflect.DeepEqual(before, m) {
			t.Fatal("context fixture did not change")
		}
		drawSimulation(t, d, m)
		if oldContext == d.context || d.scroll != 0 || d.gPrefix {
			t.Fatal("new recovery context retained stage scroll/prefix", d.scroll)
		}
	}
}
