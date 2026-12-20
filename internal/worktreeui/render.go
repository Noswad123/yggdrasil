package worktreeui

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"unicode"

	"github.com/mattn/go-runewidth"

	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

const (
	maxCanvasWidth  = 512
	maxCanvasHeight = 256
	minCanvasWidth  = 24
	minCanvasHeight = 8
)

// Frame owns a fresh, deterministic canvas. Its private cells and hit regions
// are never shared with a model or a later frame. Coordinates are terminal cells.
type Frame struct {
	Width, Height           int
	BodyHeight              int
	Scroll, MaxScroll       int
	FocusLine, SelectedLine int
	CursorX, CursorY        int
	cells                   []frameCell
	hits                    []hitRegion
}

type frameCell struct {
	r         rune
	combining []rune
	width     int
	focused   bool
	tone      semanticTone
}

type hitRegion struct {
	x, y, width int
	input       Input
}

type renderLine struct {
	text     string
	input    Input
	focused  bool
	selected bool
	field    bool
	tone     semanticTone
	parts    []renderPart
}

type renderPart struct {
	text    string
	input   Input
	focused bool
	tone    semanticTone
}

// Render is pure: Model + physical dimensions + requested body scroll -> Frame.
// It neither constructs requests nor mutates domain/presentation state. Oversized
// canvases are capped at 512x256; undersized canvases have no actionable regions.
// Native JSON is limited to the protocol's response budget before serialization.
func Render(m Model, width, height, scroll int) Frame {
	f := Frame{Width: min(max(width, 0), maxCanvasWidth), Height: min(max(height, 0), maxCanvasHeight), CursorX: -1, CursorY: -1, FocusLine: -1, SelectedLine: -1}
	f.cells = make([]frameCell, f.Width*f.Height)
	if f.Width < minCanvasWidth || f.Height < minCanvasHeight {
		f.put(0, 0, "Resize terminal: need 24x8", false)
		return f
	}
	f.BodyHeight = f.Height - 5
	if m.Screen == Inventory || m.Screen == ScreenSettingsForm || m.Screen == SettingsReview {
		f.actionHeader(m)
	} else {
		source := m.SourceDir
		if m.Screen == RecoveryForm {
			source = m.Recovery.SourceDir
		} else if m.Screen == Review && m.Frozen != nil {
			source = m.Frozen.Plan.SourceDir
		} else if m.Screen == Result {
			source = "" // Each retained outcome has its own source attribution below.
		}
		f.paint(0, 0, f.Width, " YGGDRASIL / "+screenTitle(m.Screen)+"  |  "+safeText(source, MaxTextBytes), toneHeader, false)
	}
	mode := "NORMAL"
	if m.InputMode == InsertMode {
		mode = "INSERT"
	}
	status := mode + "  |  standalone directory workflow"
	if m.LatestWasPreferences && m.PreferenceOutcome != nil {
		status = mode + "  |  settings unconfirmed | Git unchanged"
		if m.PreferenceOutcome.Err == nil && m.PreferenceOutcome.Result.Publication == worktree.PublishedSynced {
			status = mode + "  |  settings saved | Git unchanged"
		}
	}
	if m.Busy {
		status = mode + "  |  working"
	}
	if m.Closing {
		status = "Closing: waiting for owned work"
	}
	if width > maxCanvasWidth || height > maxCanvasHeight {
		status += " | canvas capped at 512x256"
	}
	f.paint(0, 1, f.Width, status, toneStatus, false)
	f.paint(0, 2, f.Width, strings.Repeat("-", f.Width), toneBorder, false)
	leftWidth := f.Width
	var lines []renderLine
	metadataStart := -1
	addTo := func(dst *[]renderLine, s string, w int, tone semanticTone) {
		for _, text := range wrapText(s, w) {
			*dst = append(*dst, renderLine{text: text, tone: tone})
		}
	}
	add := func(s string, tone semanticTone) { addTo(&lines, s, leftWidth, tone) }
	text := func(s string) string { return safeText(s, MaxTextBytes) }
	// Human summaries use the full native budget, not the small editable-field limit.
	// Refusal is explicit; valid 64 KiB plans and their warnings are never shortened.
	native := func(s string) string {
		if len(s) > worktree.MaxResponseBytes {
			return "[Out-of-contract text exceeds 1 MiB display limit]"
		}
		return safeText(s, worktree.MaxResponseBytes)
	}
	field := func(c Control) {
		focused := m.GetFocus() == c
		label := string(c.Field) + ": "
		if c.Field == OperationIDField {
			label = "Original ID: "
		} else if c.Field == PreferencesRootField {
			label = "Draft root: "
		} else if c.Field == LabelField {
			label = "Draft label: "
		}
		value := text(m.ControlText(c.Field))
		if runewidth.StringWidth(value) > leftWidth-len(label)-4 {
			value = ".." + tailText(value, max(1, leftWidth-len(label)-6))
		}
		prefix := "  "
		tone := toneField
		if focused {
			prefix = "> "
			if m.InputMode == InsertMode {
				tone = toneEditor
			}
		}
		lines = append(lines, renderLine{text: prefix + label + value, input: Input{Kind: ClickField, Field: c.Field}, focused: focused, field: true, tone: tone})
	}
	buttons := func(controls []Control) {
		var line renderLine
		used := 0
		for _, c := range controls {
			if c.Field != "" {
				continue
			}
			label := actionLabel(m, c.Action)
			w := runewidth.StringWidth(label)
			if w > leftWidth {
				continue
			} // Never make a clipped destructive button actionable.
			if used+w > leftWidth {
				lines = append(lines, line)
				line = renderLine{}
				used = 0
			}
			tone := toneControl
			if c.Action == Remove || c.Action == Apply || c.Action == ForceReview {
				tone = toneDanger
			}
			line.parts = append(line.parts, renderPart{label, Input{Kind: ClickAction, Action: c.Action}, m.GetFocus() == c, tone})
			used += w + 1
		}
		if len(line.parts) > 0 {
			lines = append(lines, line)
		}
	}
	if m.Message != "" {
		add("Notice: "+native(m.Message), toneWarning)
	}
	if m.Screen != Result && m.LastResponse != nil && m.LastResponse.Error != nil {
		add("Error "+native(m.LastResponse.Error.Code)+": "+native(m.LastResponse.Error.Message), toneDanger)
	}
	checkout := func(row worktree.Checkout, dst *[]renderLine, w int) {
		a := func(s string, tone semanticTone) { addTo(dst, s, w, tone) }
		pair := func(first, second string, tone semanticTone) {
			if runewidth.StringWidth(first+" | "+second) <= w {
				a(first+" | "+second, tone)
			} else {
				a(first, tone)
				a(second, tone)
			}
		}
		kind := "linked"
		if row.Main {
			kind = "main / protected"
		}
		a("SELECTED  "+kind, toneHeader)
		if label := m.DisplayLabel(row); label != "" {
			a("Label: "+text(label), toneText)
		}
		a("Path: "+text(row.Path), toneText)
		pair("Branch: "+text(row.Branch), "HEAD (short): "+shortIdentity(row.Head), toneText)
		ref := "Ref (short): " + shortIdentity(row.CheckoutRef)
		if row.CheckoutID != nil {
			pair(ref, "ID (short): "+shortIdentity(*row.CheckoutID), toneMuted)
		} else {
			a(ref, toneMuted)
		}
		attachment, host := text(row.Attachment), text(row.Host)
		if attachment == "" {
			attachment = "unknown"
		}
		if host == "" {
			host = "unknown"
		}
		a("Attach: "+attachment+" | host: "+host, toneMuted)
		var flags []string
		if row.Detached {
			flags = append(flags, "detached")
		}
		if row.Locked {
			flags = append(flags, "locked")
		}
		if row.Prunable {
			flags = append(flags, "prunable")
		}
		if row.Bare {
			flags = append(flags, "bare")
		}
		if !row.Available {
			flags = append(flags, "unavailable")
		}
		if len(flags) > 0 {
			a(strings.Join(flags, " / "), toneWarning)
		}
	}
	plan := func(p worktree.Plan) {
		switch p.Action {
		case "operation.retry", "operation.reconcile":
			if p.Action == "operation.retry" {
				add("ATTACHMENT RETRY / operation.retry", toneHeader)
				add("Revalidates original consent; only known clean eligible attachment failure. Does not rerun Git/hooks/create/delete.", toneWarning)
			} else {
				add("OBSERVE / operation.reconcile", toneHeader)
				add("Records observations only; never resolves or resumes Git/attachment/removal. Unknown stays unknown", toneWarning)
			}
			add("Original operation ID: "+native(p.OperationID), toneText)
			// Decode only through the public saved-plan contract, never private evidence.
			if len(p.Evidence) <= worktree.MaxResponseBytes {
				if req, err := worktree.SavedPlanRequest(p, p.OperationID, "ui-display"); err == nil {
					add("Fresh attempt ID: "+native(req.AttemptID), toneText)
				} else {
					add("Fresh attempt ID: unavailable in saved plan", toneWarning)
				}
			} else {
				add("Fresh attempt ID: evidence exceeds display limit", toneWarning)
			}
			if p.Path != "" {
				add("Resolved target: "+native(p.Path), toneText)
			}
			if p.CheckoutRef != "" {
				add("Exact checkout ref: "+native(p.CheckoutRef), toneText)
			}
			add("Native preview/apply may refuse; UI choice is not eligibility.", toneWarning)
		case "remove":
			add("REMOVE / frozen target", toneDanger)
			add("Path: "+native(p.Path), toneText)
			add("Exact checkout ref: "+native(p.CheckoutRef), toneText)
			add("Branch preserved. Main/shared targets protected.", toneWarning)
			add("Quiescence: operator acknowledgement, not process proof.", toneWarning)
			if p.Force {
				add("FORCE: acknowledged local data may be lost; no automatic escalation.", toneDanger)
			}
		case "create":
			add("CREATE / resolved native plan", toneHeader)
			add("Branch: "+native(p.Branch)+" ("+native(p.BranchMode)+")", toneText)
			add("Base: "+native(p.BaseCommit), toneText)
			add("Path: "+native(p.Path), toneText)
		default:
			add("NATIVE PLAN / "+native(p.Action), toneHeader)
			if p.Path != "" {
				add("Path: "+native(p.Path), toneText)
			}
		}
		add("Source: "+native(p.SourceDir), toneMuted)
		add("Operation: "+native(p.OperationID), toneMuted)
		budget := worktree.MaxResponseBytes
		for _, warning := range p.Warnings {
			budget -= len(warning) + 1
			if budget < 0 {
				add("[Out-of-contract warnings exceed 1 MiB display budget]", toneDanger)
				break
			}
			add("Warning: "+native(warning), toneWarning)
		}
	}
	phases := func(label string, p worktree.Phases) {
		for _, phase := range []struct {
			name  string
			value worktree.Phase
		}{{"git", p.Git}, {"attachment", p.Attachment}, {"setup", p.Setup}, {"presentation", p.Presentation}} {
			if phase.value.State != "" {
				add(label+"["+phase.name+": "+native(phase.value.State)+"]", toneMuted)
			}
		}
	}
	response := func(label string, r *worktree.Response) {
		if r == nil {
			return
		}
		tone := toneWarning
		if r.Disposition == "succeeded" {
			tone = toneSuccess
		}
		add(label+": "+native(r.Disposition), tone)
		if r.Historical {
			add("HISTORICAL / retained native evidence", toneWarning)
		}
		if r.OperationID != nil {
			add("Operation: "+native(*r.OperationID), toneMuted)
		}
		if r.AttemptID != nil {
			add("Response attempt ID: "+native(*r.AttemptID), toneMuted)
		}
		if r.Phases != nil {
			phases("", *r.Phases)
		}
		for _, receipt := range []struct {
			label string
			r     *worktree.Receipt
		}{{"Receipt", r.Receipt}, {"Presentation receipt", r.PresentationReceipt}, {"Recovery origin receipt", r.RecoveryOriginReceipt}} {
			if receipt.r == nil {
				continue
			}
			add(receipt.label+" own ID: "+native(receipt.r.OperationID), toneMuted)
			add(receipt.label+" status: "+native(receipt.r.Status), toneMuted)
			phases(receipt.label+" ", receipt.r.Phases)
			if receipt.r.ErrorCode != "" {
				add(receipt.label+" error: "+native(receipt.r.ErrorCode), toneDanger)
			}
		}
		if r.Error != nil {
			add("Error "+native(r.Error.Code)+": "+native(r.Error.Message), toneDanger)
		}
		if r.Plan != nil {
			plan(*r.Plan)
		}
	}
	preferencesOutcome := func() {
		o := m.PreferenceOutcome
		if o == nil {
			return
		}
		add("SETTINGS OUTCOME / independent metadata write", toneHeader)
		add("Source: "+native(o.SourceDir)+" | document: "+text(string(o.DocumentKind)), toneMuted)
		publication := "unknown"
		switch o.Result.Publication {
		case worktree.NotPublished:
			publication = "not published"
		case worktree.PublishedUnconfirmed:
			publication = "published, durability unconfirmed"
		case worktree.PublishedSynced:
			publication = "published and synced"
		}
		add("Publication: "+publication, toneWarning)
		add(fmt.Sprintf("Namespace initialized: %t (independent of document success)", o.Result.NamespaceInitialized), toneWarning)
		if o.Err != nil {
			add("Save error: "+native(o.Err.Error()), toneDanger)
		} else if o.Result.Publication == worktree.PublishedSynced {
			add("Saved only "+text(string(o.DocumentKind))+" preferences; native Git unchanged.", toneSuccess)
		} else {
			add("Save unconfirmed. Do not retry this review.", toneWarning)
		}
		add("Observations retired after Save; reopen Settings before further edits.", toneMuted)
	}
	switch m.Screen {
	case Inventory:
		field(Control{Field: SourceField})
		field(Control{Field: SearchField})
		rows := renderRows(m)
		add(fmt.Sprintf("Page %d | %d/%d loaded matches | total %d | next %t", len(m.CursorHistory)+1, len(rows), len(m.Page.Items), m.Page.Total, m.Page.NextCursor != ""), toneMuted)
		add("Search: this loaded page only", toneMuted)
		if rows == nil && len(m.Page.Items) > 0 {
			add("[Out-of-contract page text not rendered]", toneWarning)
		}
		branchWidth := max(8, leftWidth/2-2)
		pathWidth := leftWidth - branchWidth - 4
		if len(rows) > 0 && leftWidth >= 40 && f.BodyHeight >= 10 {
			add("  LABEL/BRANCH"+strings.Repeat(" ", max(0, branchWidth-len("LABEL/BRANCH")))+"  PATH", toneMuted)
		}
		for i, row := range rows {
			branch := text(row.Branch)
			if branch == "" {
				branch = "(detached)"
			}
			if label := m.DisplayLabel(row); label != "" {
				branch = text(label)
			}
			markers := ""
			if row.Main {
				markers += " [main]"
			}
			if row.Detached {
				markers += " [detached]"
			}
			if row.Locked {
				markers += " [locked]"
			}
			prefix, tone := "  ", toneText
			if i == m.Selected {
				prefix, tone = "> ", toneSelection
			}
			branch = clipLabel(branch, max(2, branchWidth-runewidth.StringWidth(markers)))
			label := clipLabel(branch+markers, branchWidth)
			padding := strings.Repeat(" ", branchWidth-runewidth.StringWidth(label))
			path := clipLabel(text(row.Path), pathWidth)
			lines = append(lines, renderLine{text: prefix + label + padding + "  " + path, input: Input{Kind: ClickRow, Row: i}, selected: i == m.Selected, tone: tone})
		}
		if len(rows) == 0 {
			add("No matching checkouts on this page.", toneMuted)
		}
		if m.Selected >= 0 && m.Selected < len(rows) {
			row := rows[m.Selected]
			var details []renderLine
			if !m.ShowDetails {
				checkout(row, &details, leftWidth)
			}
			// Only spare body space is padding; long lists keep natural scroll anchors.
			gap := max(2, f.BodyHeight-len(lines)-len(details))
			if m.ShowDetails {
				gap = 2
			}
			lines = append(lines, make([]renderLine, gap)...)
			if m.ShowDetails {
				add("CHECKOUT / complete native evidence", toneHeader)
				add(safeJSON(row), toneEvidence)
			} else {
				lines = append(lines, details...)
			}
		}
		if m.ShowDetails && m.LastResponse != nil {
			add("LATEST RESPONSE / complete native evidence", toneHeader)
			add(safeJSON(m.LastResponse), toneEvidence)
		}
	case ScreenSettingsForm:
		add("SETTINGS / local repository preferences DRAFT", toneHeader)
		for _, c := range m.Controls() {
			if c.Field != "" {
				field(c)
			}
		}
		current := "unknown; reload Settings"
		if m.PlacementRootKnown {
			current = preferenceRootLabel(m.PlacementRoot)
		}
		add("Current root: "+native(current), toneText)
		add("Blank root uses sibling default. Future creations ONLY; moves nothing.", toneWarning)
		if m.Settings.PlacementError != "" {
			add("Placement error: "+native(m.Settings.PlacementError), toneDanger)
		}
		if m.Settings.PresentationError != "" {
			add("Labels/order error: "+native(m.Settings.PresentationError), toneDanger)
		}
		if UISelectionIndexByRef(m.Settings.NativePage.Items, m.Settings.SelectedRef) < 0 {
			add("No eligible exact Git ref selected; label editing unavailable.", toneWarning)
		}
		add("PAGE-LOCAL ORDER / draft only", toneHeader)
		if m.Settings.Search != "" {
			add("Order disabled: clear Inventory search first. Search: "+text(m.Settings.Search), toneWarning)
		}
		draft := m
		draft.Page, draft.Search, draft.UIPreferences = m.Settings.NativePage, m.Settings.Search, m.Settings.UIPreferences
		for i, row := range renderRows(draft) {
			prefix, tone := "  ", toneText
			if row.CheckoutRef == m.Settings.SelectedRef {
				prefix, tone = "> ", toneSelection
			}
			label := draft.DisplayLabel(row)
			if label == "" {
				label = row.Branch
			}
			add(fmt.Sprintf("%s%d. %s", prefix, i+1, text(label)), tone)
		}
		add("Discard selected changes only its draft label/order, never Git deletion.", toneWarning)
		metadataStart = len(lines)
		add("METADATA", toneHeader)
		add("Bound to CURRENT repository source: "+native(m.Settings.SourceDir), toneMuted)
		add("State root/document paths are backend-managed; not exposed by this API.", toneMuted)
		add(fmt.Sprintf("Placement ready: %t | labels/order ready: %t", m.Settings.PlacementReady, m.Settings.PresentationReady), toneMuted)
		if i := UISelectionIndexByRef(m.Settings.NativePage.Items, m.Settings.SelectedRef); i >= 0 {
			row := m.Settings.NativePage.Items[i]
			add("SELECTED", toneHeader)
			add("Exact ref: "+native(row.CheckoutRef), toneMuted)
			add("Git path: "+native(row.Path), toneMuted)
			add("Git branch: "+text(row.Branch), toneMuted)
		}
		add("Off-page entries preserved, not inferred stale or listed as deletions.", toneMuted)
		add("Review placement and Review labels/order each review ONE file. No Save all transaction.", toneText)
		add("Read/review write no metadata. Save may initialize lifecycle namespace/root-pin metadata; private config/store and Git untouched.", toneWarning)
		preferencesOutcome()
		if m.ShowDetails {
			add("NATIVE PAGE / complete native evidence", toneHeader)
			add(safeJSON(m.Settings.NativePage), toneEvidence)
			add("DRAFT PREFERENCES / public data", toneHeader)
			add(safeJSON(m.Settings.UIPreferences), toneEvidence)
			if m.LastResponse != nil {
				add("LATEST RESPONSE / complete native evidence", toneHeader)
				add(safeJSON(m.LastResponse), toneEvidence)
			}
		}
	case SettingsReview:
		add("SETTINGS REVIEW / Back is the safe default", toneHeader)
		frozen := m.FrozenPreferences
		var changedRefs []string
		if frozen == nil {
			add("No frozen preferences review; go Back and review again.", toneWarning)
		} else {
			if !settingsReviewCurrent(m) {
				add("Review no longer matches this source/draft; Back and review again.", toneDanger)
			}
			if frozen.DocumentKind == PlacementPreferences {
				old := "unknown; no current root observation"
				if m.PlacementRootKnown {
					old = preferenceRootLabel(m.PlacementRoot)
				}
				add("Old root: "+native(old), toneText)
				add("Root choice: "+native(preferenceRootLabel(frozen.RootChoice)), toneText)
				if root, ok := previewPlacementRoot(frozen.ProposedBytes); ok {
					add("New root: "+native(preferenceRootLabel(root)), toneControl)
				} else {
					add("Placement preview unavailable: invalid public document.", toneWarning)
				}
				add("Future creations ONLY; moves nothing. Blank means sibling default.", toneWarning)
			} else if frozen.DocumentKind == PresentationPreferences {
				old := DefaultUIPreferences()
				var oldErr error
				if !frozen.Expected.Absent {
					old, oldErr = DecodeUIPreferences(frozen.Expected.State.Data)
				}
				next, err := DecodeUIPreferences(frozen.ProposedBytes)
				if oldErr != nil || err != nil {
					add("Labels/order preview unavailable: invalid public document.", toneWarning)
				} else {
					entry := func(p UIPreferences, ref string) UIPreferenceEntry {
						for _, e := range p.Entries {
							if e.CheckoutRef == ref {
								return e
							}
						}
						return UIPreferenceEntry{}
					}
					rank := func(p UIPreferences, ref string) string {
						for i, r := range p.Order {
							if r == ref {
								return fmt.Sprint(i + 1)
							}
						}
						return "native fallback"
					}
					for _, ref := range frozen.TouchedRefs[:min(len(frozen.TouchedRefs), MaxUIPreferenceEntries)] {
						if entry(old, ref) != entry(next, ref) || rank(old, ref) != rank(next, ref) {
							changedRefs = append(changedRefs, ref)
						}
					}
					add(fmt.Sprintf("Entries: %d -> %d | order slots: %d -> %d | changed refs: %d", len(old.Entries), len(next.Entries), len(old.Order), len(next.Order), len(changedRefs)), toneText)
					for _, ref := range changedRefs {
						label := func(p UIPreferences) string {
							if e := entry(p, ref); e.CheckoutRef != "" {
								return e.Label
							}
							return "(no preference)"
						}
						add("Label: "+text(label(old))+" -> "+text(label(next)), toneText)
						add("Order slot: "+rank(old, ref)+" -> "+rank(next, ref), toneText)
					}
				}
				add("Off-page preferences preserved; Git branch/path/identity unchanged.", toneMuted)
			}
			metadataStart = len(lines)
			add("METADATA", toneHeader)
			add("Bound source: "+native(frozen.SourceDir), toneMuted)
			add("Selected exact ref: "+native(frozen.SelectedRef), toneMuted)
			if frozen.Expected.Absent {
				add("Expected document: absent", toneMuted)
			} else {
				add("Expected document identity: "+native(frozen.Expected.State.Identity), toneMuted)
			}
			for i, ref := range changedRefs {
				add(fmt.Sprintf("Change %d exact ref: %s", i+1, native(ref)), toneMuted)
			}
			add("Save scope: ONE "+text(string(frozen.DocumentKind))+" document; not Save all or a cross-file transaction.", toneMuted)
			add("Read/review write nothing. Save may initialize lifecycle namespace/root-pin metadata on first Save, even on failure. Private config/store untouched; no native Git Apply.", toneWarning)
			if m.ShowDetails {
				add("ORIGINAL DOCUMENT / public bytes", toneHeader)
				if frozen.Expected.Absent {
					add("(absent)", toneEvidence)
				} else if len(frozen.Expected.State.Data) <= MaxUIPreferencesBytes {
					add(native(string(frozen.Expected.State.Data)), toneEvidence)
				} else {
					add("[Document exceeds display limit]", toneWarning)
				}
				add("PROPOSED DOCUMENT / public bytes", toneHeader)
				if len(frozen.ProposedBytes) <= MaxUIPreferencesBytes {
					add(native(string(frozen.ProposedBytes)), toneEvidence)
				} else {
					add("[Document exceeds display limit]", toneWarning)
				}
			}
		}
	case CreateForm:
		add("CREATE / choose branch and placement", toneHeader)
		add("Path or root, not both. Existing mode preserves branch.", toneMuted)
		for _, c := range m.Controls() {
			if c.Field != "" {
				field(c)
			}
		}
		buttons(m.Controls())
		if m.ShowDetails && m.LastResponse != nil {
			add("LATEST RESPONSE / complete native evidence", toneHeader)
			add(safeJSON(m.LastResponse), toneEvidence)
		}
	case RemoveForm:
		add("REMOVE / review before changing anything", toneDanger)
		if m.Form.Target != nil {
			add("Exact path: "+native(m.Form.Target.Path), toneText)
			add("Exact checkout ref: "+native(m.Form.Target.CheckoutRef), toneText)
			if m.ShowDetails {
				add(safeJSON(m.Form.Target), toneEvidence)
			}
		}
		add("Branch preserved. Main/shared targets protected.", toneWarning)
		add("Quiescence is unverified acknowledgement, not process proof.", toneWarning)
		add("Force Review only previews; force may discard local data.", toneDanger)
		buttons(m.Controls())
		if m.ShowDetails && m.LastResponse != nil {
			add("LATEST RESPONSE / complete native evidence", toneHeader)
			add(safeJSON(m.LastResponse), toneEvidence)
		}
	case RecoveryForm:
		add("RECOVERY / explicit terminal-only decision", toneHeader)
		add("Source: "+native(m.Recovery.SourceDir), toneText)
		for _, c := range m.Controls() {
			if c.Field != "" {
				field(c)
			}
		}
		buttons(m.Controls())
		add("Inspect is read-only. Preview does not apply. No work runs on entry.", toneMuted)
		if m.Recovery.Choice == RetryAttachment {
			add("Revalidates original consent; only known clean eligible attachment failure. Does not rerun Git/hooks/create/delete.", toneWarning)
		} else {
			add("Records observations only; never resolves or resumes Git/attachment/removal. Unknown stays unknown", toneWarning)
		}
		add("Every native preview may refuse; no eligibility is implied by this form.", toneWarning)
		if m.Inspection != nil {
			add("Inspection requested ID: "+native(m.InspectionOperationID), toneMuted)
			add("Inspection source: "+native(m.InspectionSourceDir), toneMuted)
			response("Read-only inspection", m.Inspection)
		}
		if m.ShowDetails {
			for _, r := range []*worktree.Response{m.Inspection, m.LastResponse} {
				if r != nil {
					add("READ / complete native evidence", toneHeader)
					add(safeJSON(r), toneEvidence)
				}
			}
		}
	case Review:
		add("FROZEN REVIEW / Back is the safe default", toneHeader)
		if m.Frozen == nil {
			add("No frozen plan; go Back and preview again.", toneWarning)
		} else {
			plan(m.Frozen.Plan)
			if m.ShowDetails {
				add("PLAN / complete native evidence", toneHeader)
				add(safeJSON(m.Frozen.Plan), toneEvidence)
			}
		}
	case Result:
		preferencesOutcome()
		if m.ResultKind == ReadOpen {
			if m.OpenDirectory != "" {
				add("Open / validated directory: "+native(m.OpenDirectory), toneSuccess)
			} else {
				add("Open / no validated directory", toneWarning)
			}
			add("Directory only; host launch is not integrated.", toneMuted)
		}
		latestMutation := m.LatestMutation
		showLatestMutation := latestMutation != nil && !reflect.DeepEqual(latestMutation, m.LastStage)
		if showLatestMutation && latestMutation.Err == "" && latestMutation.AttemptID == "" && (latestMutation.Action == "create" || latestMutation.Action == "remove") &&
			latestMutation.SourceDir == m.OperationSourceDir && m.Operation != nil && m.Operation.OperationID != nil &&
			latestMutation.OperationID == *m.Operation.OperationID && sameResponseSummary(&latestMutation.Response, m.Operation) {
			showLatestMutation = false
		}
		if showLatestMutation {
			add("LATEST ADMITTED MUTATION / independent retained outcome", toneHeader)
			add("Mutation source: "+native(latestMutation.SourceDir), toneMuted)
			add("Operation ID: "+native(latestMutation.OperationID), toneMuted)
			if latestMutation.AttemptID != "" {
				add("Attempt ID: "+native(latestMutation.AttemptID), toneMuted)
			}
			add("Action: "+native(latestMutation.Action), toneText)
			if latestMutation.Err != "" {
				add("Preparation/transport error: "+native(latestMutation.Err), toneDanger)
			}
			if reflect.DeepEqual(latestMutation.Response, worktree.Response{}) {
				add("Native response: unavailable", toneWarning)
			} else {
				response("Mutation response", &latestMutation.Response)
			}
		}
		if m.Operation != nil {
			add("ORIGINAL CREATE/REMOVE OUTCOME / retained independently", toneHeader)
			add("Source: "+native(m.OperationSourceDir), toneMuted)
		}
		response("Operation receipt", m.Operation)
		if b := m.RecoveryBaseline; b != nil {
			add("RECOVERY BASELINE", toneHeader)
			if b.FromInspection {
				add("Manual read / inspection evidence; not apply authority", toneWarning)
			}
			add("Baseline source: "+native(b.SourceDir), toneMuted)
			add("Original operation ID: "+native(b.OperationID), toneMuted)
			response("Baseline response", &b.Response)
		}
		if stage := m.LastStage; stage != nil {
			add("LAST RECOVERY ATTEMPT / independent of original outcome", toneHeader)
			add("Attempt source: "+native(stage.SourceDir), toneMuted)
			add("Original operation ID: "+native(stage.OperationID), toneMuted)
			add("Attempt ID: "+native(stage.AttemptID), toneMuted)
			add("Action: "+native(stage.Action), toneText)
			if stage.Err != "" {
				add("Preparation/transport error: "+native(stage.Err), toneDanger)
			}
			response("Attempt response", &stage.Response)
			if stage.Err == "" && stage.Response.Error == nil && stage.Response.Disposition == "succeeded" {
				switch stage.Action {
				case "operation.reconcile":
					add("Observation recorded. Execution outcomes were not resolved or resumed.", toneSuccess)
				case "operation.retry":
					add("Attachment attempt succeeded. Original parent receipt remains unchanged.", toneSuccess)
				}
			}
		}
		if m.Inspection != nil {
			add("LATEST INSPECTION / read-only", toneHeader)
			add("Inspection requested ID: "+native(m.InspectionOperationID), toneMuted)
			add("Inspection source: "+native(m.InspectionSourceDir), toneMuted)
		}
		response("Inspection", m.Inspection)
		if m.Inspection == nil {
			add("Inspection: not requested", toneMuted)
		}
		latestShown := sameResponseSummary(m.LastResponse, m.Inspection) || sameResponseSummary(m.LastResponse, m.Operation)
		if m.LastStage != nil {
			latestShown = latestShown || sameResponseSummary(m.LastResponse, &m.LastStage.Response)
		}
		if m.RecoveryBaseline != nil {
			latestShown = latestShown || sameResponseSummary(m.LastResponse, &m.RecoveryBaseline.Response)
		}
		if showLatestMutation {
			latestShown = latestShown || sameResponseSummary(m.LastResponse, &latestMutation.Response)
		}
		if !latestShown {
			response("Latest response", m.LastResponse)
		}
		if m.ShowDetails {
			for _, receipt := range []struct {
				label string
				r     *worktree.Response
			}{{"ORIGINAL OPERATION", m.Operation}, {"INSPECTION", m.Inspection}, {"LATEST RESPONSE", m.LastResponse}} {
				if receipt.r != nil {
					add(receipt.label+" / complete native evidence", toneHeader)
					add(safeJSON(receipt.r), toneEvidence)
				}
			}
			if m.RecoveryBaseline != nil {
				add("RECOVERY BASELINE / complete native evidence", toneHeader)
				add(safeJSON(m.RecoveryBaseline.Response), toneEvidence)
			}
			if m.LastStage != nil {
				add("LAST RECOVERY ATTEMPT / complete native evidence", toneHeader)
				add(safeJSON(m.LastStage.Response), toneEvidence)
			}
			if showLatestMutation {
				add("LATEST ADMITTED MUTATION / complete retained outcome", toneHeader)
				add(safeJSON(latestMutation), toneEvidence)
			}
			if m.OpenJSON != "" {
				add("VALIDATED OPEN / complete native response", toneHeader)
				if len(m.OpenJSON) <= worktree.MaxResponseBytes && json.Valid([]byte(m.OpenJSON)) {
					add(m.OpenJSON, toneEvidence)
				} else {
					add("[Open JSON unavailable or exceeds 1 MiB display limit]", toneWarning)
				}
			}
		}
		buttons(m.Controls())
	}
	if metadataStart >= 0 {
		// Use spare body space only; long metadata remains ordinary scrollable text.
		gap := max(2, f.BodyHeight-len(lines))
		metadata := append([]renderLine(nil), lines[metadataStart:]...)
		lines = append(lines[:metadataStart], make([]renderLine, gap)...)
		lines = append(lines, metadata...)
	}
	f.MaxScroll = max(0, len(lines)-f.BodyHeight)
	f.Scroll = min(max(scroll, 0), f.MaxScroll)
	paintLines := func(ls []renderLine, x, w, viewportScroll int) {
		for i, line := range ls {
			focused := line.focused
			for _, part := range line.parts {
				focused = focused || part.focused
			}
			if focused && f.FocusLine < 0 {
				f.FocusLine = i
			}
			if line.selected {
				f.SelectedLine = i
			}
			if i < viewportScroll || i >= viewportScroll+f.BodyHeight {
				continue
			}
			y := 3 + i - viewportScroll
			used := f.paint(x, y, w, line.text, line.tone, line.focused)
			if line.input.Kind != "" {
				hitWidth := used
				if line.input.Kind == ClickRow || line.field {
					hitWidth = w
				}
				f.hit(m, x, y, hitWidth, line.input)
			}
			if line.focused && line.field && m.InputMode == InsertMode && !m.Busy && !m.Closing {
				f.CursorX, f.CursorY = min(x+used, x+w-1), y
			}
			px := x
			for _, part := range line.parts {
				n := f.paint(px, y, runewidth.StringWidth(part.text), part.text, part.tone, part.focused)
				f.hit(m, px, y, n, part.input)
				px += n + 1
			}
		}
	}
	paintLines(lines, 0, leftWidth, f.Scroll)
	help := "j/k move  h/l controls  / search  s source  v details  q quit"
	if f.Width < 70 {
		help = "j/k move  v details  q quit"
	}
	switch m.Screen {
	case Inventory:
		if f.Width >= 120 {
			help = "j/k move  h/l controls  / search  s source  S Settings  L label  J/K order  n create  o open  d remove  v details  q quit"
		} else if f.Width >= 80 {
			help = "j/k move  S Settings  L label  J/K draft order  / search  v details  q quit"
		} else {
			help = "j/k move  S Settings  v details  q quit"
		}
	case RecoveryForm:
		help = "i/a/Enter edit  I Inspect  space choice  p Preview  v details  Esc back"
		if f.Width < 70 {
			help = "i edit I inspect p preview Esc back"
		}
	case ScreenSettingsForm:
		help = "i edit  J/K draft order  x discard  p placement  P labels/order  Esc back"
		if f.Width < 70 {
			help = "i edit J/K order p/P review Esc back"
		}
		if f.Width < 40 {
			help = "i edit p/P review Esc"
		}
	case SettingsReview:
		help = "y Save | n/Esc Back"
		if f.Width >= 32 {
			help += " | v bytes"
		}
	case CreateForm, RemoveForm:
		help = "i/a/Enter edit  p preview  space toggle  v details  Esc back"
		if m.Screen == RemoveForm {
			help = "p preview  f force review  space check  v details  Esc back"
		}
		if f.Width < 70 {
			help = "i edit p preview v details Esc back"
			if m.Screen == RemoveForm {
				help = "p preview f force v details Esc back"
			}
		}
	case Review:
		help = "y Apply | n/Esc Back"
		if f.Width >= 32 {
			help += " | v details"
		}
	case Result:
		help = "R Recovery  i inspect  v details  Esc back  q quit"
	}
	if f.Width < 40 {
		switch m.Screen {
		case Inventory:
			help = "j/k  v details  q quit"
		case CreateForm:
			help = "i edit p preview Esc back"
		case RemoveForm:
			help = "p preview f force Esc"
		case Result:
			help = "R Recovery i inspect Esc"
		case RecoveryForm:
			help = "i edit I inspect p preview"
		}
	}
	if m.InputMode == InsertMode {
		help = "Enter finish / Esc normal"
		if m.GetFocus().Field == SourceField {
			help = "Enter load source / Esc normal"
		}
		if f.Width < 40 {
			help = "Enter done / Esc normal"
		}
	}
	if m.Busy && m.Screen != Review && m.Screen != SettingsReview {
		help = "Ctrl+C cancel"
	}
	f.paint(0, f.Height-2, f.Width, help, toneStatus, false)
	if m.Screen == Review {
		// The short explicit safety legend survives every supported resize.
		f.paint(0, f.Height-2, f.Width, help, toneDanger, false)
		f.paint(0, f.Height-2, 7, "y Apply", toneDanger, m.GetFocus().Action == Apply)
		f.paint(10, f.Height-2, 10, "n/Esc Back", toneControl, m.GetFocus().Action == Back)
		f.hit(m, 0, f.Height-2, 7, Input{Kind: ClickAction, Action: Apply})
		f.hit(m, 10, f.Height-2, 10, Input{Kind: ClickAction, Action: Back})
	}
	foot := fmt.Sprintf("Scroll %d/%d", f.Scroll, f.MaxScroll)
	if m.Screen == Review {
		foot = "Enter NEVER applies | " + foot
	} else if m.Screen == SettingsReview {
		foot = "Enter NEVER saves | " + foot
	}
	f.paint(0, f.Height-1, f.Width, foot, toneStatus, false)
	return f
}

func screenTitle(s Screen) string {
	switch s {
	case Inventory:
		return "WORKTREES"
	case CreateForm:
		return "CREATE"
	case RemoveForm:
		return "REMOVE"
	case RecoveryForm:
		return "RECOVERY"
	case Review:
		return "REVIEW"
	case ScreenSettingsForm:
		return "SETTINGS"
	case SettingsReview:
		return "SETTINGS REVIEW"
	case Result:
		return "RESULT"
	}
	return "WORKTREES"
}

func shortIdentity(s string) string {
	s = safeText(s, MaxTextBytes)
	if s == "" {
		return "unknown"
	}
	if runewidth.StringWidth(s) > 12 {
		return strings.Join(wrapText(s, 12)[:1], "") + ".."
	}
	return s
}

// Snapshots may clone the same receipt into separate pointers. Do not repeat
// its summary just because its storage differs; full receipts remain under v.
func sameResponseSummary(a, b *worktree.Response) bool {
	if a == nil || b == nil {
		return a == b
	}
	return reflect.DeepEqual(a, b)
}

func clipLabel(s string, w int) string {
	if runewidth.StringWidth(s) <= w {
		return s
	}
	if w <= 3 {
		return strings.Repeat(".", max(0, w))
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		n := runewidth.RuneWidth(r)
		if col+n > w-3 {
			break
		}
		b.WriteRune(r)
		col += n
	}
	return b.String() + "..."
}

func (f *Frame) hit(m Model, x, y, w int, in Input) {
	if in.Action == SavePreferences && !settingsReviewCurrent(m) {
		return
	}
	if !m.Busy && !m.Closing && w > 0 && x >= 0 && x+w <= f.Width && y >= 0 && y < f.Height {
		f.hits = append(f.hits, hitRegion{x, y, w, in})
	}
}

// Paint the entire semantic surface, including row-selection padding. Text is
// clipped in cell coordinates before put, so it cannot spill across a split.
func (f *Frame) paint(x, y, w int, text string, tone semanticTone, focused bool) int {
	w = min(w, f.Width-x)
	if x < 0 || y < 0 || y >= f.Height || w <= 0 {
		return 0
	}
	for col := x; col < x+w; col++ {
		f.cells[y*f.Width+col] = frameCell{r: ' ', width: 1, tone: tone, focused: focused}
	}
	var b strings.Builder
	cols := 0
	for _, r := range text {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			r = '?'
		}
		rw := runewidth.RuneWidth(r)
		if cols+rw > w {
			break
		}
		b.WriteRune(r)
		cols += rw
	}
	used := f.put(x, y, b.String(), focused)
	for col := x; col < x+w; col++ {
		f.cells[y*f.Width+col].tone = tone
	}
	return used
}

// Native pages have at most 128 bounded paths. Refuse out-of-contract text
// before filtering instead of copying/lowercasing a malicious huge label.
func renderRows(m Model) []worktree.Checkout {
	if len(m.Page.Items) > worktree.MaxPageSize || len(m.Search) > MaxSearchBytes {
		return nil
	}
	for _, row := range m.Page.Items {
		if len(row.Path) > MaxTextBytes || len(row.Branch) > MaxTextBytes || len(row.CheckoutRef) > MaxTextBytes {
			return nil
		}
	}
	return m.VisibleRows()
}

func actionLabel(m Model, a Action) string {
	switch a {
	case ActionSettings:
		return "[Settings]"
	case ActionLabel:
		return "[Label]"
	case MovePreferenceUp:
		return "[Order up]"
	case MovePreferenceDown:
		return "[Order down]"
	case DiscardSelectedPreference:
		return "[Discard selected]"
	case ReviewPlacement:
		return "[Review placement]"
	case ReviewPresentation:
		return "[Review labels/order]"
	case SavePreferences:
		return "[Save]"
	case Recovery:
		return "[Recovery]"
	case ToggleRecoveryChoice:
		if m.Recovery.Choice == RetryAttachment {
			return "[Retry attachment]"
		}
		return "[Observe]"
	case ToggleMode:
		return "[Mode: " + safeText(m.Form.BranchMode, 64) + "]"
	case ToggleQuiescence:
		return fmt.Sprintf("[%s Quiescence]", checkMark(m.Form.Quiescence))
	case ToggleForceLoss:
		return fmt.Sprintf("[%s force data loss]", checkMark(m.Form.ForceLoss))
	case Apply:
		return "[Apply]"
	case ForceReview:
		return "[Force Review]"
	case Create:
		return "[Create]"
	case Open:
		return "[Open]"
	case Remove:
		return "[Remove]"
	case Refresh:
		return "[Refresh]"
	case NextPage:
		return "[Next]"
	case PreviousPage:
		return "[Prev]"
	case UseSource:
		return "[Use source]"
	case Preview:
		return "[Preview]"
	case Back:
		return "[Back]"
	case Inspect:
		return "[Inspect]"
	case Quit:
		return "[Quit]"
	default:
		return "[" + string(a) + "]"
	}
}

func preferenceRootLabel(root string) string {
	if root == "" {
		return "(sibling default)"
	}
	return root
}

// Preview public bytes only; never inspect or serialize an opaque capability.
func previewPlacementRoot(data []byte) (string, bool) {
	var p struct {
		Version int     `json:"version"`
		Root    *string `json:"worktree_root"`
	}
	if len(data) > MaxUIPreferencesBytes || strictjson.Decode(data, &p) != nil || p.Version != 1 {
		return "", false
	}
	if p.Root == nil {
		return "", true
	}
	root := *p.Root
	return root, root != "" && len(root) <= worktree.MaxPathBytes && filepath.IsAbs(root) && filepath.Clean(root) == root && safeText(root, worktree.MaxPathBytes) == root
}

// This only gates presentation/input. The reducer/worker retain Save authority.
func settingsReviewCurrent(m Model) bool {
	f := m.FrozenPreferences
	return m.Screen == SettingsReview && f != nil && f.SourceDir != "" &&
		f.SourceDir == m.SourceDir && f.SourceDir == m.Settings.SourceDir &&
		f.SourceGeneration == m.SourceGeneration && f.SourceGeneration == m.Settings.SourceGeneration &&
		f.DraftRevision == m.FormRevision && f.SelectedRef == m.Settings.SelectedRef &&
		len(f.ProposedBytes) > 0 && len(f.ProposedBytes) <= MaxUIPreferencesBytes &&
		(f.DocumentKind == PlacementPreferences || f.DocumentKind == PresentationPreferences) && m.settingsDraftCurrent()
}

func checkMark(checked bool) string {
	if checked {
		return "x"
	}
	return " "
}

// Replace controls and Unicode format characters, including bidi overrides,
// rather than letting terminal text change interpretation or inject escapes.
func safeText(s string, limit int) string {
	truncated := len(s) > limit
	if truncated {
		s = s[:limit]
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			r = '?'
		}
		b.WriteRune(r)
	}
	if truncated {
		b.WriteString(" [truncated]")
	}
	return b.String()
}

func wrapText(s string, width int) []string {
	if width <= 0 {
		return nil
	}
	var out []string
	var b strings.Builder
	col := 0
	flush := func() { out = append(out, b.String()); b.Reset(); col = 0 }
	for _, r := range s {
		if r == '\n' {
			flush()
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = '?'
		}
		w := runewidth.RuneWidth(r)
		if w > 0 && col+w > width {
			flush()
		}
		b.WriteRune(r)
		col += w
	}
	if b.Len() > 0 {
		flush()
	}
	return out
}

func tailText(s string, width int) string {
	runes := []rune(s)
	col, start := 0, len(runes)
	for start > 0 {
		w := runewidth.RuneWidth(runes[start-1])
		if col+w > width {
			break
		}
		col += w
		start--
	}
	return string(runes[start:])
}

func (f *Frame) put(x, y int, text string, focused bool) int {
	if y < 0 || y >= f.Height {
		return 0
	}
	start, previous := x, -1
	for _, r := range text {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			r = '?'
		}
		w := runewidth.RuneWidth(r)
		if w == 0 {
			if previous >= 0 && len(f.cells[previous].combining) < 8 {
				f.cells[previous].combining = append(f.cells[previous].combining, r)
			}
			continue
		}
		if x+w > f.Width {
			break
		}
		idx := y*f.Width + x
		f.cells[idx] = frameCell{r: r, width: w, focused: focused}
		for n := 1; n < w; n++ {
			f.cells[idx+n] = frameCell{}
		}
		previous = idx
		x += w
	}
	return x - start
}

// Bound traversal as well as output before asking encoding/json to allocate.
// Input bytes, nodes and depth are bounded independently of canvas dimensions.
func safeJSON(value any) string {
	budget := 2 * worktree.MaxResponseBytes
	var fits func(reflect.Value, int) bool
	fits = func(v reflect.Value, depth int) bool {
		budget -= 32
		if budget < 0 || depth > 64 {
			return false
		}
		if !v.IsValid() {
			return true
		}
		switch v.Kind() {
		case reflect.Pointer, reflect.Interface:
			return v.IsNil() || fits(v.Elem(), depth+1)
		case reflect.String:
			if v.Len() > budget {
				return false
			}
			budget -= v.Len()
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if !fits(v.Field(i), depth+1) {
					return false
				}
			}
		case reflect.Slice, reflect.Array:
			// RawMessage is already native JSON; account for bytes without walking each byte.
			if v.Type().Elem().Kind() == reflect.Uint8 {
				if v.Len() > budget {
					return false
				}
				budget -= v.Len()
				return true
			}
			for i := 0; i < v.Len(); i++ {
				if !fits(v.Index(i), depth+1) {
					return false
				}
			}
		case reflect.Map:
			it := v.MapRange()
			for it.Next() {
				if !fits(it.Key(), depth+1) || !fits(it.Value(), depth+1) {
					return false
				}
			}
		}
		return budget >= 0
	}
	if !fits(reflect.ValueOf(value), 0) {
		return "[Native JSON exceeds safe display budget; not rendered]"
	}
	// Compact native JSON avoids indentation amplification for deeply nested
	// evidence. The renderer wraps it into terminal-width lines without loss.
	b, err := json.Marshal(value)
	if err != nil || len(b) > worktree.MaxResponseBytes {
		return "[Native JSON unavailable or exceeds 1 MiB display limit]"
	}
	return string(b)
}
