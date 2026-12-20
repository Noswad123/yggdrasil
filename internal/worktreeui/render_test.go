package worktreeui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/mattn/go-runewidth"

	"yggdrasil/internal/worktree"
)

func frameText(f Frame) string {
	var b strings.Builder
	for y := 0; y < f.Height; y++ {
		for x := 0; x < f.Width; x++ {
			c := f.cells[y*f.Width+x]
			if c.width > 0 {
				b.WriteRune(c.r)
				for _, r := range c.combining {
					b.WriteRune(r)
				}
				x += c.width - 1
			} else {
				b.WriteByte(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestRenderDimensionsAndPurity(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	before := clone(m)
	for _, size := range [][2]int{{0, 0}, {-1, -2}, {1, 1}, {23, 7}, {24, 8}, {40, 12}, {80, 24}, {120, 30}, {int(^uint(0) >> 1), int(^uint(0) >> 1)}} {
		f := Render(m, size[0], size[1], int(^uint(0)>>1))
		if f.Width > 512 || f.Height > 256 || len(f.cells) > 512*256 {
			t.Fatal("unbounded canvas", f.Width, f.Height)
		}
		if f.Width < 24 || f.Height < 8 {
			if len(f.hits) != 0 || f.CursorX != -1 {
				t.Fatal("tiny canvas contains actions/cursor")
			}
		} else if f.BodyHeight != f.Height-5 {
			t.Fatal("body viewport contract", f.BodyHeight)
		}
		if !reflect.DeepEqual(f, Render(m, size[0], size[1], int(^uint(0)>>1))) {
			t.Fatal("render is nondeterministic")
		}
	}
	if !reflect.DeepEqual(m, before) {
		t.Fatal("render mutated model")
	}
	f := Render(m, 80, 25, 0)
	old := frameText(f)
	_ = Render(Model{Screen: Review}, 80, 25, 100)
	if frameText(f) != old {
		t.Fatal("later frame changed previous canvas")
	}
	if !strings.Contains(frameText(Render(m, 1000, 1000, 0)), "canvas capped at 512x256") {
		t.Fatal("canvas cap not disclosed")
	}
}

func TestRenderSanitizesAndClipsUnicode(t *testing.T) {
	m := NewModel(Options{SourceDir: "bad\x1b[31m\t\r\n\u202e\u2066界e\u0301"})
	m.Message = m.SourceDir
	m.SourceInput = m.SourceDir
	f := Render(m, 24, 8, 0)
	for y := 0; y < f.Height; y++ {
		for x := 0; x < f.Width; x++ {
			c := f.cells[y*f.Width+x]
			if c.width == 0 {
				continue
			}
			if unicode.IsControl(c.r) || unicode.Is(unicode.Cf, c.r) {
				t.Fatalf("unsafe rune %U", c.r)
			}
			if c.width != runewidth.RuneWidth(c.r) || x+c.width > f.Width {
				t.Fatal("wide character spilled")
			}
		}
	}
	g := Frame{Width: 4, Height: 1, cells: make([]frameCell, 4)}
	g.put(0, 0, "界e\u0301界", false)
	if g.cells[0].width != 2 || g.cells[2].r != 'e' || len(g.cells[2].combining) != 1 || g.cells[3].width != 0 {
		t.Fatal("CJK/combining clipping incorrect", g.cells)
	}
	g = Frame{Width: 4, Height: 1, cells: make([]frameCell, 4)}
	g.put(0, 0, "e"+strings.Repeat("\u0301", 1000), false)
	if len(g.cells[0].combining) != 8 {
		t.Fatal("unbounded combining cluster")
	}
	if !strings.Contains(safeText(strings.Repeat("x", MaxTextBytes+10), MaxTextBytes), "truncated") {
		t.Fatal("text truncation not disclosed")
	}
	g = Frame{Width: 8, Height: 1, cells: make([]frameCell, 8)}
	g.paint(0, 0, 4, "界e\u0301界", toneSelection, false)
	if g.cells[1].width != 0 || g.cells[2].r != 'e' || len(g.cells[2].combining) != 1 || g.cells[4].width != 0 {
		t.Fatal("semantic paint spills a split or overwrites a wide glyph", g.cells)
	}
	if got := safeText("invalid\xff\u202e\x1b", 64); strings.ContainsAny(got, "\u202e\x1b") || !strings.ContainsRune(got, '\ufffd') {
		t.Fatal("invalid UTF-8/control sanitization", got)
	}
}

func TestRenderMaliciousLabelsAndJSONBound(t *testing.T) {
	m := NewModel(Options{SourceDir: strings.Repeat("x", 1<<20)})
	m.Page.Items = []worktree.Checkout{{Path: strings.Repeat("p", 1<<20)}}
	f := Render(m, 80, 25, 0)
	if len(f.cells) != 2000 || strings.Contains(frameText(f), strings.Repeat("p", 80)) {
		t.Fatal("oversized path was rendered")
	}
	if got := safeJSON(worktree.Response{RequestID: strings.Repeat("x", 3*worktree.MaxResponseBytes)}); !strings.Contains(got, "budget") {
		t.Fatal("oversized response not refused")
	}
	// Native JSON below 1 MiB remains available in full, not a shortened summary.
	r := worktree.Response{RequestID: strings.Repeat("x", 200000), Disposition: "succeeded"}
	text := safeJSON(r)
	if !json.Valid([]byte(text)) || !strings.Contains(text, r.RequestID) {
		t.Fatal("bounded native JSON lost")
	}
}

func TestRenderFrozenReviewAndRetainedReceipts(t *testing.T) {
	id := "operation-identity"
	m := NewModel(Options{SourceDir: "/source"})
	m.Screen = Review
	m.Frozen = &FrozenReview{Plan: worktree.Plan{Action: "remove", OperationID: id, SourceDir: "/frozen-source", Path: "/target", CheckoutRef: "exact-ref", Warnings: []string{"native warning"}, Evidence: json.RawMessage(`{"attachment":"managed","host":"unknown"}`)}}
	var all strings.Builder
	bodyText := func(f Frame) string {
		rows := strings.Split(frameText(f), "\n")
		return strings.Join(rows[3:f.Height-2], "")
	}
	first := Render(m, 120, 12, 0)
	for offset := 0; offset <= first.MaxScroll; offset += 6 {
		all.WriteString(bodyText(Render(m, 120, 12, offset)))
	}
	all.WriteString(bodyText(Render(m, 120, 12, first.MaxScroll)))
	unspace := func(s string) string { return strings.NewReplacer(" ", "", "\n", "").Replace(s) }
	for _, text := range []string{"native warning", "/frozen-source", "exact-ref", "Branch preserved", "process proof"} {
		if !strings.Contains(unspace(all.String()), unspace(text)) {
			t.Errorf("review missing %q", text)
		}
	}
	if strings.Contains(all.String(), `"evidence"`) || strings.Contains(all.String(), `"attachment"`) {
		t.Fatal("raw plan leaked into primary review")
	}
	if text := frameText(first); !strings.Contains(text, "y Apply") || !strings.Contains(text, "Enter NEVER") {
		t.Fatal("persistent safe review legend missing", text)
	}
	m.ShowDetails = true
	if !strings.Contains(allFrameBody(m, 120, 12), `"attachment":"managed"`) {
		t.Fatal("full plan evidence unavailable under v")
	}
	m.ShowDetails = false
	m.Screen = Result
	m.ResultKind = ReadOpen
	m.OpenDirectory = "/validated-directory"
	m.OpenJSON = `{"request_id":"validated-open-receipt"}`
	m.OperationSourceDir = "/old-source"
	m.Operation = &worktree.Response{OperationID: &id, Disposition: "partial", Historical: true, Phases: &worktree.Phases{Git: worktree.Phase{State: "succeeded"}}}
	m.Inspection = &worktree.Response{Error: &worktree.Error{Code: "inspection_failed", Message: "cannot inspect"}}
	m.LastResponse = m.Inspection
	all.Reset()
	first = Render(m, 120, 12, 0)
	for offset := 0; offset <= first.MaxScroll; offset += 6 {
		all.WriteString(bodyText(Render(m, 120, 12, offset)))
	}
	all.WriteString(bodyText(Render(m, 120, 12, first.MaxScroll)))
	for _, text := range []string{"Operation receipt", id, "/old-source", "HISTORICAL", "git: succeeded", "inspection_failed", "cannot inspect", "/validated-directory"} {
		if !strings.Contains(unspace(all.String()), unspace(text)) {
			t.Errorf("result missing %q", text)
		}
	}
	if strings.Contains(all.String(), "validated-open-receipt") {
		t.Fatal("Open JSON visible without v")
	}
	m.ShowDetails = true
	full := allFrameBody(m, 120, 12)
	for _, want := range []string{"ORIGINAL OPERATION", "validated-open-receipt", `"phases"`, `"inspection_failed"`} {
		if !strings.Contains(full, want) {
			t.Errorf("details missing %q", want)
		}
	}
}

func TestRenderVisibleHitsOnlyAndHonestPagination(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	m.Page = worktree.Page{Items: []worktree.Checkout{{Path: "/one", Branch: "topic", Available: true}}, Total: 99, NextCursor: "next"}
	m.Search = "topic"
	f := Render(m, 80, 10, 0)
	text := frameText(f)
	if !strings.Contains(text, "this loaded page only") || !strings.Contains(text, "total 99") {
		t.Fatal("misleading page summary", text)
	}
	for scroll := 0; scroll <= f.MaxScroll; scroll++ {
		g := Render(m, 24, 8, scroll)
		for _, hit := range g.hits {
			if hit.x < 0 || (hit.y != 0 && hit.y < 3) || hit.y >= g.Height-2 || hit.x+hit.width > g.Width || hit.y == 0 && hit.input.Kind != ClickAction {
				t.Fatal("offscreen hit", hit)
			}
		}
	}
	m.Busy = true
	if len(Render(m, 80, 25, 0).hits) != 0 {
		t.Fatal("busy UI has active mouse targets")
	}
}

// Collect the body without the fixed chrome, walking every viewport exactly.
func allFrameBody(m Model, w, h int) string {
	f := Render(m, w, h, 0)
	var b strings.Builder
	seen := 0
	for offset := 0; ; offset = min(offset+max(1, f.BodyHeight), f.MaxScroll) {
		g := Render(m, w, h, offset)
		rows := strings.Split(frameText(g), "\n")
		for i, row := range rows[3 : g.Height-2] {
			if offset+i < seen {
				continue
			}
			b.WriteString(strings.TrimRight(row, " "))
			seen = offset + i + 1
		}
		if offset == f.MaxScroll {
			break
		}
	}
	return b.String()
}

func TestCompactBrowserLayoutsAndSnapshot(t *testing.T) {
	id := "a-long-checkout-identity-123456789"
	m := NewModel(Options{SourceDir: "/home/jd/projects/yggdrasil"})
	m.Page = worktree.Page{Items: []worktree.Checkout{
		{Branch: "main", Path: "/home/jd/projects/yggdrasil", Main: true, Available: true, Head: "abcdef1234567890", CheckoutRef: "full-ref-12345678901234567890", CheckoutID: &id},
		{Branch: "feature/mocha", Path: "/worktrees/mocha", Available: true, Locked: true},
		{Path: "/worktrees/fix", Detached: true, Available: true},
	}, Total: 3}
	before := clone(m)
	for _, size := range [][2]int{{80, 24}, {120, 30}, {40, 12}, {24, 8}} {
		f := Render(m, size[0], size[1], 0)
		if !reflect.DeepEqual(f, Render(m, size[0], size[1], 0)) {
			t.Fatal("populated browser render is nondeterministic", size)
		}
		if f.SelectedLine < 0 || f.FocusLine < 0 {
			t.Fatal("lost body-relative anchors", f.SelectedLine, f.FocusLine)
		}
		selectedFrame := Render(m, size[0], size[1], f.SelectedLine)
		foundRow := false
		for _, hit := range selectedFrame.hits {
			foundRow = foundRow || (hit.input.Kind == ClickRow && hit.input.Row == m.Selected)
		}
		if !foundRow {
			t.Fatal("selected body coordinate does not reveal selected row")
		}
		for _, hit := range f.hits {
			if hit.input.Kind == ClickRow {
				if hit.width != f.Width {
					t.Fatal("row not full display width", hit)
				}
				if hit.input.Row == m.Selected && f.cells[hit.y*f.Width+hit.x+hit.width-1].tone != toneSelection {
					t.Fatal("selection padding loses semantic background")
				}
				if hit.y < 3 || hit.y >= f.Height-2 {
					t.Fatal("row hit outside body", hit)
				}
			}
		}
		if size[0] >= 80 {
			rows := strings.Split(frameText(f), "\n")
			heading := -1
			for y, row := range rows {
				if strings.HasPrefix(row, "SELECTED  main / protected") {
					heading = y
				}
			}
			if heading < 3+f.BodyHeight/2 || f.MaxScroll != 0 {
				t.Fatal("short inventory metadata not at bottom", heading, f.MaxScroll)
			}
			if strings.TrimSpace(rows[heading-1]) != "" || strings.TrimSpace(rows[heading-2]) != "" {
				t.Fatal("metadata needs two blank separator rows")
			}
			if !strings.Contains(rows[f.Height-3], "Attach:") {
				t.Fatal("metadata not bottom-aligned above footers")
			}
			for _, hit := range f.hits {
				if hit.y >= heading {
					t.Fatal("metadata has an editable hit region", hit)
				}
			}
		}
		if size[0] == 80 {
			t.Log("Representative 80x24 browser:\n" + frameText(f))
		}
	}
	primary := allFrameBody(m, 80, 24)
	for _, want := range []string{"[main]", "[locked]", "[detached]", "HEAD (short)", "Ref (short)", "ID (short)", "host: unknown"} {
		if !strings.Contains(primary, want) {
			t.Errorf("compact browser missing %q", want)
		}
	}
	if strings.Contains(primary, `"checkout_ref"`) || strings.Contains(primary, id) {
		t.Fatal("primary is a raw checkout dump")
	}
	m.ShowDetails = true
	if !strings.Contains(allFrameBody(m, 80, 24), safeJSON(m.Page.Items[m.Selected])) {
		t.Fatal("v lost or changed the selected native record")
	}
	m.ShowDetails = false
	if !reflect.DeepEqual(m, before) {
		t.Fatal("layout mutated model")
	}
}

func TestReviewWarningsRemainFullyScrollable(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	m.Screen = Review
	warning := strings.Repeat("native warning text ", 300) + "FINAL WARNING SENTINEL"
	m.Frozen = &FrozenReview{Plan: worktree.Plan{Action: "create", Branch: "topic", BranchMode: "new", BaseCommit: "resolved-base", Path: "/resolved/path", SourceDir: "/resolved/source", Warnings: []string{warning, "LAST OF ALL WARNINGS"}, Evidence: json.RawMessage(`{"native":"` + strings.Repeat("e", 64000) + `"}`)}}
	for _, size := range [][2]int{{80, 24}, {120, 30}, {40, 12}, {24, 8}} {
		body := allFrameBody(m, size[0], size[1])
		compact := strings.ReplaceAll(body, " ", "")
		for _, want := range []string{"FINALWARNINGSENTINEL", "LASTOFALLWARNINGS", "resolved-base", "/resolved/path", "/resolved/source"} {
			if !strings.Contains(compact, want) {
				t.Errorf("%v missing %s", size, want)
			}
		}
		f := Render(m, size[0], size[1], 1<<20)
		if f.Scroll != f.MaxScroll || f.MaxScroll == 0 {
			t.Fatal("warnings not scrollable")
		}
		if !strings.Contains(frameText(f), "y Apply | n/Esc Back") {
			t.Fatal("apply legend hidden at end")
		}
		for _, hit := range f.hits {
			if hit.input.Action == Apply && (hit.y != f.Height-2 || hit.width != 7) {
				t.Fatal("apply not attached to visible button", hit)
			}
		}
	}
	for _, size := range [][2]int{{23, 8}, {80, 7}, {0, 0}} {
		f := Render(m, size[0], size[1], 0)
		if len(f.hits) != 0 || f.BodyHeight != 0 {
			t.Fatal("tiny review contains hidden actions")
		}
	}
	m.ShowDetails = true
	if !strings.Contains(allFrameBody(m, 120, 30), strings.Repeat("e", 500)) {
		t.Fatal("64k native plan unavailable")
	}
}

func TestBottomMetadataRetainsNaturalListScroll(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	for i := 0; i < 100; i++ {
		m.Page.Items = append(m.Page.Items, worktree.Checkout{Branch: "topic", Path: "/checkout", Available: true})
	}
	m.Selected = 90
	f := Render(m, 120, 30, 0)
	f = Render(m, 120, 30, f.SelectedLine-f.BodyHeight+1)
	if strings.Contains(frameText(f), "SELECTED  linked") {
		t.Fatal("metadata anchored over a long list")
	}
	if f.SelectedLine < f.Scroll || f.SelectedLine >= f.Scroll+f.BodyHeight {
		t.Fatal("selected row not visible")
	}
	last := Render(m, 120, 30, f.MaxScroll)
	if !strings.Contains(frameText(last), "SELECTED  linked") || last.Scroll != last.MaxScroll {
		t.Fatal("long-list metadata not reachable by bounded scroll")
	}
}

func TestBrowserControlsAndMetadataAtEverySize(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	id := "native-checkout-identity-with-an-exact-tail"
	path := "/full/" + strings.Repeat("long-path-segment/", 12) + "tail"
	m.Page.Items = []worktree.Checkout{{Path: path, Branch: strings.Repeat("topic/", 12), Head: "123456789abcdef", CheckoutRef: "exact-native-ref-with-tail", CheckoutID: &id, Attachment: "managed", Host: "local", Detached: true, Locked: true, Prunable: true, Bare: true}}
	for _, size := range [][2]int{{24, 8}, {40, 12}, {80, 24}, {120, 30}} {
		body := allFrameBody(m, size[0], size[1])
		for _, want := range []string{path, m.Page.Items[0].Branch, "123456789abc..", "exact-native..", "native-check..", "Attach: managed | host: local", "detached / locked / prunable / bare / unavailable"} {
			// A terminal-width wrap may put separator whitespace at a row edge;
			// assert every metadata character remains reachable across viewports.
			if !strings.Contains(strings.Join(strings.Fields(body), ""), strings.Join(strings.Fields(want), "")) {
				t.Errorf("%v lost wrapped metadata %q", size, want)
			}
		}
		for i, control := range m.Controls() {
			m.Focus = i
			m.InputMode = NormalMode
			if control.Field != "" {
				m.InputMode = InsertMode
			}
			f := Render(m, size[0], size[1], 0)
			g := Render(m, size[0], size[1], f.FocusLine)
			found := false
			for _, hit := range g.hits {
				if hit.x < 0 || hit.x+hit.width > g.Width || (hit.y != 0 && hit.y < 3) || hit.y >= g.Height-2 || hit.y == 0 && hit.input.Kind != ClickAction {
					t.Fatal("hit outside body", size, hit)
				}
				if hit.input.Field == control.Field && hit.input.Action == control.Action {
					found = true
					if control.Action != "" {
						row := strings.Split(frameText(g), "\n")[hit.y]
						if !strings.Contains(row, actionLabel(m, control.Action)) {
							t.Fatal("hidden or clipped toolbar action", hit)
						}
					}
				}
			}
			if !found || (control.Field != "" && g.CursorY < 3) {
				t.Fatal("focus anchor did not reveal control/editor", size, control)
			}
		}
		m.ShowDetails = true
		if !strings.Contains(allFrameBody(m, size[0], size[1]), safeJSON(m.Page.Items[0])) {
			t.Fatal("native selected record changed at narrow width", size)
		}
		m.ShowDetails = false
	}
}

func TestRenderLegendsDoNotRepeatBindings(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	for _, screen := range []Screen{Inventory, CreateForm, RemoveForm, RecoveryForm, Review, Result} {
		m.Screen = screen
		for _, size := range [][2]int{{24, 8}, {80, 24}, {120, 30}} {
			f := Render(m, size[0], size[1], 0)
			rows := strings.Split(frameText(f), "\n")
			text := frameText(f)
			for _, hint := range []string{"v details", "j/k", "h/l"} {
				if strings.Count(text, hint) > 1 || strings.Contains(rows[f.Height-1], hint) {
					t.Fatal("duplicated binding or binding in status line", screen, size, hint)
				}
			}
			if screen == Inventory && strings.Count(text, "v details") != 1 {
				t.Fatal("inventory details hint missing", size)
			}
			for _, repeated := range []string{"source [s]", "search [/]", "[n Create]", "[o Open]", "[d Remove]", "[r Refresh]", "[Esc Back]", "[p Preview]", "[f Force Review]"} {
				if strings.Contains(text, repeated) {
					t.Fatal("inline key decoration remains", repeated)
				}
			}
			if strings.Contains(rows[f.Height-1], "NORMAL") || strings.Contains(rows[f.Height-1], "INSERT") {
				t.Fatal("mode repeated in bottom status")
			}
		}
	}
}

func TestFormEditorModesAndVisibleControls(t *testing.T) {
	m := NewModel(Options{SourceDir: "/repo"})
	m.Screen = CreateForm
	for i, c := range m.Controls() {
		if c.Field == BranchField {
			m.Focus = i
		}
	}
	m.Form.Branch = "topic"
	f := Render(m, 80, 24, 0)
	if f.CursorX != -1 || !strings.Contains(frameText(f), "NORMAL") {
		t.Fatal("normal mode looks editable")
	}
	m.InputMode = InsertMode
	f = Render(m, 80, 24, 0)
	if f.CursorX < 0 || !strings.Contains(frameText(f), "INSERT") {
		t.Fatal("insert editor not obvious")
	}
	found := false
	for _, c := range f.cells {
		found = found || c.tone == toneEditor
	}
	if !found {
		t.Fatal("insert editor surface missing")
	}
	m.Screen = RemoveForm
	m.InputMode = NormalMode
	m.Form.Target = &worktree.Checkout{Path: "/exact/target", CheckoutRef: "exact-ref"}
	body := allFrameBody(m, 40, 12)
	for _, want := range []string{"/exact/target", "exact-ref", "Branch preserved", "not process proof", "discard local data"} {
		if !strings.Contains(body, want) {
			t.Errorf("remove missing %q", want)
		}
	}
	for offset := 0; offset <= Render(m, 40, 12, 0).MaxScroll; offset++ {
		g := Render(m, 40, 12, offset)
		for _, hit := range g.hits {
			if hit.x < 0 || hit.y < 3 || hit.y >= g.Height-2 || hit.x+hit.width > g.Width {
				t.Fatal("invalid hit", hit)
			}
			if hit.input.Kind == ClickAction {
				row := strings.Split(frameText(g), "\n")[hit.y]
				if !strings.Contains(row, actionLabel(m, hit.input.Action)) {
					t.Fatal("invisible or clipped action", hit, row)
				}
			}
		}
	}
}
