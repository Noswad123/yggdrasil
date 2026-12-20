package worktreeui

import (
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

func click(m Model, a Action) (Model, []Effect) {
	return Update(m, Input{Kind: ClickAction, Action: a})
}

func focus(m Model, f Field) Model {
	m, _ = Update(m, Input{Kind: ClickField, Field: f})
	return m
}

func inventoryModel() Model {
	m := NewModel(Options{SourceDir: "/repo"})
	id := "registered"
	m.Page = worktree.Page{Items: []worktree.Checkout{
		{Path: "/repo", Branch: "main", Main: true, Available: true},
		{Path: "/topic", Branch: "topic", CheckoutID: &id, CheckoutRef: "exact-ref", Available: true},
	}, NextCursor: "page2"}
	return m
}

func fakePreview(e Effect) Completion {
	action := "create"
	if e.Kind == PreviewRemove {
		action = "remove"
	}
	e.OperationID = "12345678-1234-4234-8234-123456789abc"
	id := e.OperationID
	return Completion{Effect: e, Response: worktree.Response{Disposition: "preview", OperationID: &id, Plan: &worktree.Plan{
		Version: worktree.Version, Action: action, OperationID: "12345678-1234-4234-8234-123456789abc", SourceDir: e.SourceDir, Path: "/topic",
		RepoID: "repo", InventoryRevision: "revision", Digest: "digest", Evidence: []byte(`{}`),
	}}}
}

func reviewed(t *testing.T) Model {
	t.Helper()
	m, _ := click(inventoryModel(), Create)
	m, effects := click(m, Preview)
	if !m.Busy || len(effects) != 1 {
		t.Fatal("preview not admitted")
	}
	// Synthetic state exercises navigation only, not saved-plan acceptance. Real
	// engine previews and binding are covered by the owned integration fixtures.
	m.Busy, m.Pending = false, nil
	m.Frozen = &FrozenReview{Plan: *fakePreview(effects[0]).Response.Plan, SourceGeneration: m.SourceGeneration, FormRevision: m.FormRevision}
	m.Screen, m.Focus = Review, 0
	return m
}

func TestPureReviewInvalidationAndDoubleApply(t *testing.T) {
	m := reviewed(t)
	original := clone(m)
	next, effects := Update(m, Input{Kind: KeyEnter})
	if next.Screen != CreateForm || next.Frozen != nil || len(effects) != 0 {
		t.Fatal("review defaults to something other than Back")
	}
	if !reflect.DeepEqual(original, m) {
		t.Fatal("Update changed its input")
	}
	m.Focus = 1
	m, effects = Update(m, Input{Kind: KeyEnter})
	if len(effects) != 0 || m.Busy {
		t.Fatal("ordinary Enter applied mutation")
	}
	// Mouse activation and deliberate Normal y share this semantic input.
	m, effects = Update(m, Input{Kind: ClickAction, Action: Apply})
	if !m.Busy || m.Frozen != nil || len(effects) != 1 || effects[0].Kind != ApplyPlan {
		t.Fatal("explicit apply not consumed")
	}
	again, effects := click(m, Apply)
	if !again.Busy || len(effects) != 0 {
		t.Fatal("double apply queued work")
	}
	before := clone(again)
	again, effects = Update(again, Input{Kind: Text, Text: "edit"})
	if !reflect.DeepEqual(before, again) || len(effects) != 0 {
		t.Fatal("busy input mutated state")
	}

	for _, field := range []Field{BranchField, BaseField, PathField, RootField} {
		n := reviewed(t)
		n, _ = click(n, Back)
		n = focus(n, field)
		rev := n.FormRevision
		n, _ = Update(n, Input{Kind: Text, Text: "changed"})
		if n.Frozen != nil || n.FormRevision <= rev {
			t.Fatal("edit did not invalidate", field)
		}
	}
}

func TestStaleCompletionCannotAuthorizeButMutationIsRetained(t *testing.T) {
	m, _ := click(inventoryModel(), Create)
	m, effects := click(m, Preview)
	c := fakePreview(effects[0])
	n := clone(m)
	n.FormRevision++
	n, _ = Complete(n, c)
	if n.Frozen != nil || n.Busy {
		t.Fatal("stale form preview authorized")
	}
	n = clone(m)
	n.SourceGeneration++
	n, _ = Complete(n, c)
	if n.Frozen != nil {
		t.Fatal("stale source preview authorized")
	}
	n = clone(m)
	c.Effect.CallID++
	n, _ = Complete(n, c)
	if !n.Busy || n.Frozen != nil {
		t.Fatal("wrong call consumed pending work")
	}
	id := "mutation-id"
	r := worktree.Response{Disposition: "partial", OperationID: &id, Historical: true, Phases: &worktree.Phases{Git: worktree.Phase{State: "succeeded"}}}
	n, _ = Complete(n, Completion{Effect: Effect{Kind: ApplyPlan, CallID: 999}, Response: r})
	if n.Operation != nil {
		t.Fatal("unmatched mutation overwrote retained outcome")
	}
	n = reviewed(t)
	n, effects = click(n, Apply)
	n.SourceGeneration++
	n, _ = Complete(n, Completion{Effect: effects[0], Response: r})
	if n.Operation == nil || !reflect.DeepEqual(*n.Operation, r) {
		t.Fatal("admitted stale mutation outcome lost")
	}
}

func TestBoundedPageSearchAndHistory(t *testing.T) {
	m := inventoryModel()
	m = focus(m, SearchField)
	m, effects := Update(m, Input{Kind: Text, Text: "TOPIC"})
	if len(effects) != 0 || len(m.VisibleRows()) != 1 {
		t.Fatal("search is not loaded-page-only")
	}
	m, _ = Update(m, Input{Kind: Paste, Text: strings.Repeat("a", MaxSearchBytes)})
	if m.Search != "TOPIC" {
		t.Fatal("oversized search accepted")
	}
	m.CursorHistory = make([]string, MaxCursorHistory)
	m, effects = click(m, NextPage)
	if len(effects) != 0 {
		t.Fatal("unbounded cursor history")
	}
	m.CursorHistory = nil
	m, effects = click(m, NextPage)
	r := worktree.Response{Repository: &worktree.Repository{SourceDir: "/canonical"}, Page: &worktree.Page{NextCursor: "page3"}}
	m, _ = Complete(m, Completion{Effect: effects[0], Response: r})
	if m.Cursor != "page2" || len(m.CursorHistory) != 1 || m.CursorHistory[0] != "" || m.SourceDir != "/canonical" {
		t.Fatal("page transition lost canonical source/history")
	}
	m, effects = click(m, PreviousPage)
	if len(effects) != 1 || effects[0].Cursor != "" {
		t.Fatal("previous did not request first page")
	}
	m, _ = Complete(m, Completion{Effect: effects[0], Response: r})
	if len(m.CursorHistory) != 0 {
		t.Fatal("previous did not pop history")
	}
	m, effects = click(m, Refresh)
	if effects[0].Cursor != "" || m.Cursor != "" {
		t.Fatal("refresh did not reset cursor")
	}
}

func TestRemovalAcknowledgementsIndependent(t *testing.T) {
	m := inventoryModel()
	m.Selected = 1
	m, _ = click(m, Remove)
	if m.Form.Quiescence || m.Form.ForceLoss {
		t.Fatal("acknowledgements preselected")
	}
	m, _ = click(m, ToggleForceLoss)
	m, effects := click(m, ForceReview)
	if len(effects) != 0 {
		t.Fatal("force bypassed quiescence")
	}
	m, _ = click(m, ToggleQuiescence)
	m, _ = click(m, ToggleForceLoss)
	m, effects = click(m, ForceReview)
	if len(effects) != 0 {
		t.Fatal("quiescence substituted for loss ack")
	}
	m, effects = click(m, Preview)
	if len(effects) != 1 || effects[0].Remove.Force || effects[0].Remove.CheckoutID != "registered" || effects[0].Remove.Path != "" || effects[0].Remove.CheckoutRef != "exact-ref" || !effects[0].Remove.QuiescenceAck.Confirmed {
		t.Fatal("protected preview changed selection or force")
	}
	m, _ = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Error: &worktree.Error{Code: "dirty", Message: "dirty"}}})
	if m.Form.Force || m.Frozen != nil {
		t.Fatal("refusal silently escalated")
	}
	m, _ = click(m, ToggleForceLoss)
	m, effects = click(m, ForceReview)
	if len(effects) != 1 || !effects[0].Remove.Force {
		t.Fatal("explicit force review did not request force")
	}
	m, _ = Complete(m, fakePreview(effects[0]))
	if m.Frozen != nil {
		t.Fatal("malformed saved preview was frozen")
	}
	m, _ = click(m, ToggleQuiescence)
	if m.Frozen != nil || m.Form.Quiescence {
		t.Fatal("ack edit did not invalidate")
	}
}

func TestMalformedAndRefusedPreviewNeverAuthorizeApply(t *testing.T) {
	for _, refused := range []bool{false, true} {
		m, _ := click(inventoryModel(), Create)
		m, effects := click(m, Preview)
		c := fakePreview(effects[0])
		if refused {
			c.Response.Disposition = "refused"
			c.Response.Error = &worktree.Error{Code: "native_refusal", Message: "unchanged evidence"}
		}
		m, _ = Complete(m, c)
		if m.Frozen != nil || m.Busy || m.LastResponse == nil || !reflect.DeepEqual(*m.LastResponse, c.Response) {
			t.Fatal("invalid preview authorized or lost native evidence")
		}
		if refused && m.Message != "native_refusal: unchanged evidence" {
			t.Fatal("native refusal was overwritten")
		}
		m, effects = click(m, Apply)
		if m.Busy || len(effects) != 0 {
			t.Fatal("invalid preview could apply")
		}
	}
}

func TestPasteIsOnlyBoundedSingleLineText(t *testing.T) {
	m := reviewed(t)
	m.Focus = 1
	m, effects := Update(m, Input{Kind: Paste, Text: "apply"})
	if m.Busy || len(effects) != 0 {
		t.Fatal("paste activated apply")
	}
	m, _ = click(m, Back)
	m = focus(m, PathField)
	for _, text := range []string{"a\nb", "a\rb", "a\tb", "\x15", "\x19", "\x1b[31m", string([]byte{0xff}), strings.Repeat("x", MaxTextBytes+1)} {
		n, effects := Update(m, Input{Kind: Paste, Text: text})
		if n.Form.Path != "" || len(effects) != 0 {
			t.Fatal("unsafe paste accepted")
		}
	}
	m, _ = Update(m, Input{Kind: Paste, Text: "/checkout"})
	m = focus(m, RootField)
	m, _ = Update(m, Input{Kind: Text, Text: "/root"})
	if m.Form.Path != "" || m.Form.Root != "/root" {
		t.Fatal("path and root not exclusive")
	}
}

func TestInspectionFailurePreservesNativeOperation(t *testing.T) {
	m := NewModel(Options{})
	id := "12345678-1234-4234-8234-123456789abc"
	m.Screen = Result
	m.Operation = &worktree.Response{OperationID: &id, Disposition: "partial", Historical: true, Phases: &worktree.Phases{Git: worktree.Phase{State: "succeeded"}}}
	before := clone(*m.Operation)
	m, effects := click(m, Inspect)
	m, _ = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Disposition: "refused", Error: &worktree.Error{Code: "operation_busy"}}})
	if !reflect.DeepEqual(*m.Operation, before) || m.Inspection == nil || m.Inspection.Error == nil {
		t.Fatal("inspection destroyed operation outcome")
	}
}

func TestDiscoveryFailureAllowsManualSourceAndSourceInvalidates(t *testing.T) {
	m, effects := Start(NewModel(Options{SourceDir: "/missing"}))
	m, effects = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Capabilities: &worktree.Capabilities{}}})
	m, _ = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Error: &worktree.Error{Code: "inventory_unavailable"}}})
	if m.Busy || m.Screen != Inventory || m.Message == "" || m.GetFocus().Field != SourceField {
		t.Fatal("discovery failure left no recovery surface")
	}
	m = focus(m, SourceField)
	m, effects = Update(m, Input{Kind: ClearField})
	if len(effects) != 0 || m.SourceInput != "" || m.SourceDir != "/missing" {
		t.Fatal("clear source submitted or changed the committed source")
	}
	m, effects = Update(m, Input{Kind: Paste, Text: "/replacement"})
	if len(effects) != 0 {
		t.Fatal("source paste started discovery")
	}
	before := m.SourceGeneration
	m, effects = click(m, UseSource)
	if len(effects) != 1 || effects[0].SourceDir != "/replacement" || m.SourceGeneration <= before || m.Frozen != nil {
		t.Fatal("manual source did not invalidate and explicitly discover")
	}
}

func TestClearFieldFocusedFieldsInvalidateWithoutEffects(t *testing.T) {
	for _, field := range []Field{SourceField, SearchField, BranchField, BaseField, PathField, RootField} {
		t.Run(string(field), func(t *testing.T) {
			m := inventoryModel()
			if field != SourceField && field != SearchField {
				m, _ = click(m, Create)
			}
			m = focus(m, field)
			m, _ = Update(m, Input{Kind: Text, Text: "value"})
			m.Frozen = &FrozenReview{FormRevision: m.FormRevision, SourceGeneration: m.SourceGeneration}
			before := clone(m)
			n, effects := Update(m, Input{Kind: ClearField})
			if len(effects) != 0 || n.ControlText(field) != "" || n.Frozen != nil || n.FormRevision != m.FormRevision+1 {
				t.Fatal("clear did not invalidate the focused field without work")
			}
			if n.SourceDir != m.SourceDir || !reflect.DeepEqual(m, before) {
				t.Fatal("clear mutated its input or committed source")
			}
			n, effects = Update(n, Input{Kind: ClearField})
			if len(effects) != 0 || n.FormRevision != m.FormRevision+1 {
				t.Fatal("clearing an empty field changed state")
			}
		})
	}
	m := inventoryModel()
	m.Search = "topic"
	m.Selected = 1
	m = focus(m, SearchField)
	m, effects := Update(m, Input{Kind: ClearField})
	if len(effects) != 0 || m.Selected != 0 || len(m.VisibleRows()) != 2 {
		t.Fatal("clear search did not reset loaded-page selection")
	}
	for _, state := range []string{"busy", "closing", "review_back", "review_apply"} {
		t.Run(state, func(t *testing.T) {
			m := reviewed(t)
			switch state {
			case "busy":
				m.Screen = Inventory
				m.Focus = 0
				m.Busy = true
			case "closing":
				m.Screen = Inventory
				m.Focus = 0
				m.Closing = true
			case "review_apply":
				m.Focus = 1
			}
			n, effects := Update(m, Input{Kind: ClearField})
			if len(effects) != 0 || !reflect.DeepEqual(n, m) {
				t.Fatal("clear changed busy/closing state or activated a review control")
			}
		})
	}
}

func TestOpenBindsReturnedIdentityAndRetainsNativeEvidence(t *testing.T) {
	for _, test := range []struct {
		name            string
		change          func(*worktree.Checkout)
		unregistered    bool
		missingCheckout bool
		missingRef      bool
		accept          bool
	}{
		{name: "exact_registered", accept: true},
		{name: "different_ref", change: func(c *worktree.Checkout) { c.CheckoutRef = "replacement" }},
		{name: "different_path", change: func(c *worktree.Checkout) { c.Path = "/replacement" }},
		{name: "different_uuid", change: func(c *worktree.Checkout) { id := "different"; c.CheckoutID = &id }},
		{name: "missing_uuid", change: func(c *worktree.Checkout) { c.CheckoutID = nil }},
		{name: "missing_checkout", missingCheckout: true},
		{name: "missing_selected_ref", missingRef: true},
		{name: "exact_unregistered", unregistered: true, accept: true},
		{name: "new_registration", unregistered: true, change: func(c *worktree.Checkout) { id := "new-registration"; c.CheckoutID = &id }, accept: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := inventoryModel()
			m.Selected = 1
			if test.unregistered {
				m.Page.Items[1].CheckoutID = nil
			}
			if test.missingRef {
				m.Page.Items[1].CheckoutRef = ""
			}
			row, _ := m.SelectedCheckout()
			m.OpenDirectory, m.OpenJSON = "/old-result", "old-json"
			m, effects := click(m, Open)
			if len(effects) != 1 || effects[0].ExpectedCheckoutRef != row.CheckoutRef || !reflect.DeepEqual(effects[0].ExpectedCheckoutID, row.CheckoutID) {
				t.Fatal("open effect lost selected identity")
			}
			req, err := PrepareEffect(effects[0])
			if err != nil || string(req.Params) != `{"path":"/topic"}` || req.Expected != nil || req.Apply {
				t.Fatal("UI expectations leaked into API guards", err)
			}
			if test.change != nil {
				test.change(&row)
			}
			r := worktree.Response{Disposition: "succeeded", Checkout: &row}
			if test.missingCheckout {
				r.Checkout = nil
			}
			m, effects = Complete(m, Completion{Effect: effects[0], Response: r})
			if len(effects) != 0 || m.Screen != Result || m.ResultKind != ReadOpen || m.LastResponse == nil || !reflect.DeepEqual(*m.LastResponse, r) {
				t.Fatal("open discarded or rewrote native evidence")
			}
			if test.accept {
				if m.OpenDirectory != row.Path || m.OpenJSON == "" || len(m.OpenJSON) > worktree.MaxResponseBytes || m.Message != "" {
					t.Fatal("matching checkout was not made available")
				}
			} else if m.OpenDirectory != "" || m.OpenJSON != "" || !strings.Contains(m.Message, "Selected checkout changed") {
				t.Fatal("stale selected row was made available without an error")
			}
		})
	}
}

func TestSnapshotPreservesNativeNonWireRepositoryFields(t *testing.T) {
	m := NewModel(Options{})
	m.Operation = &worktree.Response{Repository: &worktree.Repository{GitDir: "/private-git-dir"}}
	n, _ := Update(m, Input{Kind: Resize, Width: 80, Height: 24})
	if n.Operation.Repository.GitDir != "/private-git-dir" || n.Operation == m.Operation || n.Operation.Repository == m.Operation.Repository {
		t.Fatal("snapshot lost or aliased native data")
	}
}

func TestVimModesKeepCommandsOutOfFields(t *testing.T) {
	m, _ := click(inventoryModel(), Create)
	// Keyboard focus is not permission to edit.
	m.Focus = 2
	if m.InputMode != NormalMode {
		t.Fatal("new form is not Normal")
	}
	for _, kind := range []InputKind{Text, Paste, ClearField} {
		n, effects := Update(m, Input{Kind: kind, Text: "jyq"})
		if !reflect.DeepEqual(n, m) || len(effects) != 0 {
			t.Fatal("Normal input edited a field", kind)
		}
	}
	m, _ = Update(m, Input{Kind: EnterInsert})
	m, effects := Update(m, Input{Kind: Text, Text: "jyq"})
	if m.Form.Branch != "jyq" || m.Closing || len(effects) != 0 {
		t.Fatal("Insert input was interpreted as commands")
	}
	m, _ = Update(m, Input{Kind: KeyEscape})
	if m.Screen != CreateForm || m.InputMode != NormalMode || m.Form.Branch != "jyq" {
		t.Fatal("Insert Escape discarded or left the form")
	}
	m, effects = click(m, Preview)
	if len(effects) != 1 || effects[0].Kind != PreviewCreate || effects[0].Plan != nil || m.InputMode != NormalMode {
		t.Fatal("preview mutated or retained Insert")
	}
	before := clone(m)
	for _, in := range []Input{{Kind: EnterInsert}, {Kind: ExitInsert}, {Kind: ClickField, Field: PathField}, {Kind: ClickAction, Action: ToggleDetails}} {
		n, effects := Update(m, in)
		if !reflect.DeepEqual(n, before) || len(effects) != 0 {
			t.Fatal("busy state accepted editing/modes", in)
		}
	}
	m, _ = Complete(m, Completion{Effect: effects[0], Response: worktree.Response{Error: &worktree.Error{Code: "refused"}}})
	if m.InputMode != NormalMode || m.LastResponse == nil || m.LastResponse.Error.Code != "refused" {
		t.Fatal("native completion lost mode reset or evidence")
	}
}

func TestVimLocalNavigationAndReviewSafety(t *testing.T) {
	m := inventoryModel()
	for _, kind := range []InputKind{KeyLast, KeyFirst, KeyDown, KeyUp} {
		var effects []Effect
		m, effects = Update(m, Input{Kind: kind, Row: 100})
		if len(effects) != 0 || m.Selected < 0 || m.Selected >= len(m.VisibleRows()) {
			t.Fatal("local navigation did discovery or escaped bounds", kind)
		}
	}
	m, effects := Update(m, Input{Kind: KeyPageDown})
	if len(effects) != 1 || effects[0].Kind != LoadPage || effects[0].Cursor != "page2" {
		t.Fatal("native page key stopped requesting cursors")
	}
	m = reviewed(t)
	m.Focus = 1
	for _, in := range []Input{{Kind: KeyEnter}, {Kind: Paste, Text: "y"}, {Kind: Text, Text: "y"}} {
		n, effects := Update(m, in)
		if len(effects) != 0 || n.Frozen == nil || n.Busy {
			t.Fatal("non-explicit input applied", in)
		}
	}
	m, effects = click(m, Apply)
	if len(effects) != 1 || effects[0].Kind != ApplyPlan {
		t.Fatal("explicit Apply not admitted")
	}
	m, effects = Update(m, Input{Kind: Close})
	if !m.Closing || !m.Busy || m.Pending.Kind != ApplyPlan || m.Cancelled || len(effects) != 0 {
		t.Fatal("normal close cancelled or lost pending Apply")
	}
}

func TestVimTinyFrameRejectsHiddenActions(t *testing.T) {
	m := reviewed(t)
	m, _ = Update(m, Input{Kind: Resize, Width: 1, Height: 1})
	for _, in := range []Input{{Kind: ClickAction, Action: Apply}, {Kind: ClickAction, Action: Create}, {Kind: EnterInsert}, {Kind: KeyEnter}, {Kind: KeyBackspace}, {Kind: Paste, Text: "y"}} {
		n, effects := Update(m, in)
		if !reflect.DeepEqual(n, m) || len(effects) != 0 {
			t.Fatal("hidden action accepted in tiny frame", in)
		}
	}
	m, _ = Update(m, Input{Kind: KeyEscape})
	if m.Screen != CreateForm || m.Frozen != nil {
		t.Fatal("tiny frame prevented safe Back")
	}
}

func TestInsertSourceEnterCommitsButEscapeDoesNot(t *testing.T) {
	m := inventoryModel()
	m.Cursor = "old-cursor"
	m.CursorHistory = []string{"", "older-cursor"}
	m.Search = "topic"
	m.Selected = 1
	m.Form = Form{BranchMode: "existing", Branch: "old-branch", Quiescence: true, ForceLoss: true}
	m = focus(m, SourceField)
	m, _ = Update(m, Input{Kind: ClearField})
	m, _ = Update(m, Input{Kind: Paste, Text: "/exact/new source"})
	m.Frozen = &FrozenReview{SourceGeneration: m.SourceGeneration, FormRevision: m.FormRevision}
	before := clone(m)
	n, effects := Update(m, Input{Kind: KeyEnter})
	if len(effects) != 1 || effects[0].Kind != LoadPage || effects[0].SourceDir != "/exact/new source" || effects[0].Cursor != "" || effects[0].Plan != nil {
		t.Fatal("source Enter did not load the exact edited source", effects)
	}
	if n.SourceDir != "/exact/new source" || n.SourceGeneration != m.SourceGeneration+1 || effects[0].SourceGeneration != n.SourceGeneration || n.InputMode != NormalMode || !n.Busy {
		t.Fatal("source Enter lost committed source, generation, or mode reset")
	}
	if n.Cursor != "" || len(n.CursorHistory) != 0 || len(n.Page.Items) != 0 || n.Search != "" || n.Selected != 0 || n.Frozen != nil || !reflect.DeepEqual(n.Form, Form{BranchMode: "new"}) {
		t.Fatal("source Enter retained stale inventory or form choices")
	}
	if !reflect.DeepEqual(m, before) {
		t.Fatal("source Enter mutated its input")
	}
	for _, kind := range []InputKind{KeyEscape, ExitInsert} {
		n, effects = Update(m, Input{Kind: kind})
		want := clone(m)
		want.InputMode = NormalMode
		if len(effects) != 0 || !reflect.DeepEqual(n, want) {
			t.Fatal("source Escape committed or discarded the edited source", kind)
		}
	}
	for _, text := range []string{"\n", "\r", "/other\n"} {
		n, effects = Update(m, Input{Kind: Paste, Text: text})
		if len(effects) != 0 || n.Busy || n.InputMode != InsertMode || n.SourceGeneration != m.SourceGeneration || n.SourceDir != m.SourceDir || n.SourceInput != m.SourceInput {
			t.Fatal("pasted Enter committed the source", text)
		}
	}
}

func TestInsertEnterOnlyLeavesSearchAndFormEditing(t *testing.T) {
	for _, field := range []Field{SearchField, BranchField, BaseField, PathField, RootField} {
		t.Run(string(field), func(t *testing.T) {
			m := inventoryModel()
			if field != SearchField {
				m, _ = click(m, Create)
			}
			m = focus(m, field)
			m, _ = Update(m, Input{Kind: Text, Text: "typed-value"})
			want := clone(m)
			want.InputMode = NormalMode
			n, effects := Update(m, Input{Kind: KeyEnter})
			if len(effects) != 0 || !reflect.DeepEqual(n, want) {
				t.Fatal("Insert Enter submitted search/form or lost edits")
			}
		})
	}
}
