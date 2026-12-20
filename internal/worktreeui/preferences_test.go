package worktreeui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/worktree"
)

func preferenceTestRef(n int) string { return fmt.Sprintf("%064x", n) }

func preferenceTestRow(n int) worktree.Checkout {
	return worktree.Checkout{CheckoutRef: preferenceTestRef(n), Path: fmt.Sprintf("/checkout/%d", n), Branch: "topic", Available: true}
}

func preferenceTestPageSnapshot(page worktree.Page) worktree.Page {
	page.Items = append([]worktree.Checkout{}, page.Items...)
	for i := range page.Items {
		if page.Items[i].CheckoutID != nil {
			id := *page.Items[i].CheckoutID
			page.Items[i].CheckoutID = &id
		}
	}
	return page
}

func preferenceTestDocument(t *testing.T, p UIPreferences) string {
	t.Helper()
	data, err := EncodeUIPreferences(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestUIPreferencesClosedShape(t *testing.T) {
	ref := preferenceTestRef(1)
	entry := `{"checkout_ref":"` + ref + `","label":"name"}`
	valid := `{"version":1,"entries":[` + entry + `],"order":["` + ref + `"]}`
	decoded, err := DecodeUIPreferences([]byte(valid))
	if err != nil || decoded.Entries[0].Label != "name" {
		t.Fatalf("valid document: %+v, %v", decoded, err)
	}
	cases := map[string]string{
		"empty":               "",
		"root array":          `[]`,
		"root null":           `null`,
		"missing version":     `{"entries":[],"order":[]}`,
		"missing entries":     `{"version":1,"order":[]}`,
		"missing order":       `{"version":1,"entries":[]}`,
		"missing label":       strings.Replace(valid, `,"label":"name"`, "", 1),
		"missing ref":         strings.Replace(valid, `"checkout_ref":"`+ref+`",`, "", 1),
		"unknown":             strings.Replace(valid, `"version":1`, `"extra":0,"version":1`, 1),
		"nested unknown":      strings.Replace(valid, `"label":"name"`, `"label":"name","extra":0`, 1),
		"case alias":          strings.Replace(valid, `"version":1`, `"Version":1`, 1),
		"nested alias":        strings.Replace(valid, `"label":`, `"Label":`, 1),
		"duplicate":           strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1),
		"nested duplicate":    strings.Replace(valid, `"label":"name"`, `"label":"name","label":"name"`, 1),
		"escaped duplicate":   strings.Replace(valid, `"label":"name"`, `"label":"name","\u006cabel":"name"`, 1),
		"version null":        strings.Replace(valid, `"version":1`, `"version":null`, 1),
		"entries null":        `{"version":1,"entries":null,"order":[]}`,
		"order null":          `{"version":1,"entries":[],"order":null}`,
		"entry null":          `{"version":1,"entries":[null],"order":[]}`,
		"label null":          strings.Replace(valid, `"label":"name"`, `"label":null`, 1),
		"ref null":            strings.Replace(valid, `"checkout_ref":"`+ref+`"`, `"checkout_ref":null`, 1),
		"order member null":   strings.Replace(valid, `"order":["`+ref+`"]`, `"order":[null]`, 1),
		"version string":      strings.Replace(valid, `"version":1`, `"version":"1"`, 1),
		"version float":       strings.Replace(valid, `"version":1`, `"version":1.0`, 1),
		"entries object":      `{"version":1,"entries":{},"order":[]}`,
		"order string":        `{"version":1,"entries":[],"order":""}`,
		"label number":        strings.Replace(valid, `"label":"name"`, `"label":42`, 1),
		"ref number":          strings.Replace(valid, `"checkout_ref":"`+ref+`"`, `"checkout_ref":42`, 1),
		"order number":        strings.Replace(valid, `"order":["`+ref+`"]`, `"order":[42]`, 1),
		"duplicate entries":   strings.Replace(valid, entry, entry+","+entry, 1),
		"duplicate order":     strings.Replace(valid, `"order":["`+ref+`"]`, `"order":["`+ref+`","`+ref+`"]`, 1),
		"unrepresented order": `{"version":1,"entries":[],"order":["` + ref + `"]}`,
		"trailing value":      valid + `{}`,
		"invalid utf8":        strings.Replace(valid, "name", string([]byte{0xff}), 1),
		"unpaired surrogate":  strings.Replace(valid, "name", `\ud800`, 1),
		"control":             strings.Replace(valid, "name", `a\nb`, 1),
		"bidi":                strings.Replace(valid, "name", `a\u202eb`, 1),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeUIPreferences([]byte(data)); err == nil {
				t.Fatalf("accepted %q", data)
			}
		})
	}
	for _, version := range []int{0, 2, 100} {
		data := strings.Replace(valid, `"version":1`, fmt.Sprintf(`"version":%d`, version), 1)
		if _, err := DecodeUIPreferences([]byte(data)); !errors.Is(err, ErrUIPreferencesVersion) {
			t.Fatalf("future/unsupported version was not distinguished: %v", err)
		}
		p := DefaultUIPreferences()
		p.Version = version
		if _, err := EncodeUIPreferences(p); !errors.Is(err, ErrUIPreferencesVersion) {
			t.Fatalf("encoder normalized unsupported version: %v", err)
		}
	}
}

func TestUIPreferencesDefaultsLabelsAndRefs(t *testing.T) {
	p := DefaultUIPreferences()
	if got := preferenceTestDocument(t, p); got != "{\"version\":1,\"entries\":[],\"order\":[]}\n" {
		t.Fatalf("default: %q", got)
	}
	p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: preferenceTestRef(1)})
	p.Order = append(p.Order, preferenceTestRef(1))
	if got := DefaultUIPreferences(); len(got.Entries) != 0 || len(got.Order) != 0 {
		t.Fatal("defaults share state")
	}
	for _, label := range []string{"", "ordinary", strings.Repeat("a", 128), strings.Repeat("é", 64), "🌲"} {
		p.Entries[0].Label = label
		data := preferenceTestDocument(t, p)
		got, err := DecodeUIPreferences([]byte(data))
		if err != nil || !reflect.DeepEqual(got, p) {
			t.Fatalf("label round trip %q: %+v %v", label, got, err)
		}
	}
	for _, label := range []string{strings.Repeat("a", 129), strings.Repeat("é", 65), "a\nb", "a\rb", "a\tb", "\x00", "\x7f", "\u0085", "\u2028", "\u2029", "\u202e", "\u2066", "\u200d", string([]byte{0xff})} {
		p.Entries[0].Label = label
		if _, err := EncodeUIPreferences(p); err == nil {
			t.Fatalf("accepted invalid label %q", label)
		}
	}
	p.Entries[0].Label = ""
	for _, ref := range []string{"", "old-uuid", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("é", 32)} {
		p.Entries[0].CheckoutRef = ref
		p.Order = []string{}
		if _, err := EncodeUIPreferences(p); err == nil {
			t.Fatalf("accepted invalid physical ref %q", ref)
		}
	}
	if _, err := EncodeUIPreferences(UIPreferences{Version: 1}); err == nil {
		t.Fatal("accepted null arrays")
	}
}

func TestUIPreferencesBoundsIncludeNewline(t *testing.T) {
	p := DefaultUIPreferences()
	for i := 0; i < 200; i++ {
		p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: preferenceTestRef(i)})
	}
	base, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	remaining := MaxUIPreferencesBytes - len(base) - 1
	for i := range p.Entries {
		n := min(remaining, MaxUIPreferenceLabelBytes)
		p.Entries[i].Label = strings.Repeat("a", n)
		remaining -= n
	}
	if remaining != 0 {
		t.Fatal("boundary fixture cannot reach limit")
	}
	encoded := []byte(preferenceTestDocument(t, p))
	if len(encoded) != MaxUIPreferencesBytes || encoded[len(encoded)-1] != '\n' {
		t.Fatalf("wrong encoded boundary: %d", len(encoded))
	}
	if _, err := DecodeUIPreferences(encoded); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeUIPreferences(append(encoded, ' ')); err == nil {
		t.Fatal("accepted oversized acquisition")
	}
	last := len(p.Entries) - 1
	row := worktree.Checkout{CheckoutRef: p.Entries[last].CheckoutRef, Available: true}
	got, err := SetUILabel(p, []worktree.Checkout{row}, row.CheckoutRef, p.Entries[last].Label+"a")
	if err == nil || !reflect.DeepEqual(got, p) {
		t.Fatal("byte-limit edit was not rejected atomically")
	}
	p.Entries[len(p.Entries)-1].Label += "a"
	if _, err := EncodeUIPreferences(p); err == nil {
		t.Fatal("ignored newline in encoded bound")
	}
	withoutNewline, err := json.Marshal(p)
	if err != nil || len(withoutNewline) != MaxUIPreferencesBytes {
		t.Fatal("invalid newline boundary fixture")
	}
	if _, err := DecodeUIPreferences(withoutNewline); err == nil {
		t.Fatal("accepted document whose canonical encoding plus newline exceeds limit")
	}
	p = DefaultUIPreferences()
	for i := 0; i < MaxUIPreferenceEntries; i++ {
		ref := preferenceTestRef(i)
		p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: ref})
	}
	preferenceTestDocument(t, p)
	p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: preferenceTestRef(999)})
	if _, err := EncodeUIPreferences(p); err == nil {
		t.Fatal("accepted 257 entries")
	}
	p = DefaultUIPreferences()
	p.Entries = []UIPreferenceEntry{{CheckoutRef: preferenceTestRef(1)}}
	p.Order = make([]string, MaxUIPreferenceEntries+1)
	for i := range p.Order {
		p.Order[i] = preferenceTestRef(1)
	}
	if _, err := EncodeUIPreferences(p); err == nil {
		t.Fatal("accepted oversized order")
	}
	// JSON escaping, not just label source bytes, counts toward the file bound.
	p = DefaultUIPreferences()
	for i := 0; i < 60; i++ {
		p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: preferenceTestRef(i), Label: strings.Repeat("<", 128)})
	}
	if _, err := EncodeUIPreferences(p); err == nil {
		t.Fatal("ignored JSON escape expansion")
	}
}

func TestUIPreferencesProjectionIdentityAndSelection(t *testing.T) {
	a, b, c := preferenceTestRow(1), preferenceTestRow(2), preferenceTestRow(3)
	a.Main = true // Ordinary Git main checkout, no lifecycle registration.
	id := "lifecycle-id"
	c.CheckoutID = &id
	page := worktree.Page{Items: []worktree.Checkout{a, b, c}, Total: 900, Revision: "native-revision", NextCursor: "opaque-cursor"}
	before := preferenceTestPageSnapshot(page)
	p := DefaultUIPreferences()
	p.Entries = []UIPreferenceEntry{{CheckoutRef: a.CheckoutRef, Label: "Main Display"}, {CheckoutRef: b.CheckoutRef, Label: "Linked Display"}, {CheckoutRef: c.CheckoutRef}}
	p.Order = []string{c.CheckoutRef}
	nativeRows, err := ProjectUIRows(DefaultUIPreferences(), page, "")
	if err != nil || !reflect.DeepEqual(nativeRows, page.Items) {
		t.Fatal("empty preferences changed native order")
	}
	rows, err := ProjectUIRows(p, page, "")
	if err != nil || rows[0].CheckoutRef != c.CheckoutRef || rows[1].CheckoutRef != a.CheckoutRef || rows[2].CheckoutRef != b.CheckoutRef {
		t.Fatalf("rank/native fallback: %+v %v", rows, err)
	}
	if !reflect.DeepEqual(page, before) || UISelectionIndexByRef(rows, b.CheckoutRef) != 2 {
		t.Fatal("page changed or selection retargeted")
	}
	*rows[0].CheckoutID = "changed"
	rows[1].Path = "changed"
	if !reflect.DeepEqual(page, before) {
		t.Fatal("projection aliases input")
	}
	for _, row := range []worktree.Checkout{a, b} {
		if !UIPreferenceEligible(row) || p.LabelFor(row) == "" {
			t.Fatal("ordinary Git checkout requires lifecycle ID")
		}
		if _, err := SetUILabel(p, page.Items, row.CheckoutRef, "edited"); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{"LINKED DISPLAY", b.Path, b.CheckoutRef} {
		filtered, err := ProjectUIRows(p, page, query)
		if err != nil || len(filtered) != 1 || filtered[0].CheckoutRef != b.CheckoutRef || UISelectionIndexByRef(filtered, a.CheckoutRef) != -1 || UISelectionIndexByRef(filtered, b.CheckoutRef) != 0 {
			t.Fatalf("search/selection %q: %+v %v", query, filtered, err)
		}
	}
	branchRows, err := ProjectUIRows(p, page, "topic")
	if err != nil || len(branchRows) != 3 {
		t.Fatal("branch no longer searchable")
	}
	replacement := a
	replacement.CheckoutRef = preferenceTestRef(99)
	replacement.CheckoutID = &id
	if p.LabelFor(replacement) != "" {
		t.Fatal("adopted label by branch/path/UUID after replacement")
	}
	for _, change := range []func(*worktree.Checkout){
		func(row *worktree.Checkout) { row.Available = false },
		func(row *worktree.Checkout) { row.Bare = true },
		func(row *worktree.Checkout) { row.Prunable = true },
		func(row *worktree.Checkout) { row.CheckoutRef = "old-uuid" },
	} {
		row := a
		change(&row)
		if UIPreferenceEligible(row) || p.LabelFor(row) != "" {
			t.Fatal("inactive row applied preference")
		}
		if _, err := SetUILabel(p, []worktree.Checkout{row}, row.CheckoutRef, "bad"); err == nil {
			t.Fatal("edited inactive row")
		}
	}
	if UISelectionIndexByRef([]worktree.Checkout{a, a}, a.CheckoutRef) != -1 || UISelectionIndexByRef(page.Items, "") != -1 {
		t.Fatal("ambiguous/empty selection accepted")
	}
	if _, err := SetUILabel(p, []worktree.Checkout{a, a}, a.CheckoutRef, "bad"); err == nil {
		t.Fatal("ambiguous edit accepted")
	}
}

func TestUIPreferencesEditingPreservesOffPageAndStale(t *testing.T) {
	a, b, c := preferenceTestRow(1), preferenceTestRow(2), preferenceTestRow(3)
	off, stale := preferenceTestRef(80), preferenceTestRef(90)
	p := DefaultUIPreferences()
	p.Entries = []UIPreferenceEntry{{CheckoutRef: off, Label: "off-page"}, {CheckoutRef: a.CheckoutRef, Label: "a"}, {CheckoutRef: stale, Label: "stale"}, {CheckoutRef: b.CheckoutRef, Label: "b"}}
	p.Order = []string{off, a.CheckoutRef, stale, b.CheckoutRef}
	before := preferenceTestDocument(t, p)
	page := worktree.Page{Items: []worktree.Checkout{a, b, c}, Total: 500, Revision: "r", NextCursor: "next"}
	pageBefore := preferenceTestPageSnapshot(page)
	moved, err := MoveUIOrder(p, page, "", b.CheckoutRef, -1)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{off, b.CheckoutRef, stale, a.CheckoutRef}
	if !reflect.DeepEqual(moved.Order, want) || len(moved.Entries) != 4 {
		t.Fatalf("offpage/stale slots or unnecessary order-only entries: %+v", moved)
	}
	if !reflect.DeepEqual(moved.Entries[:4], p.Entries) || preferenceTestDocument(t, p) != before || !reflect.DeepEqual(page, pageBefore) {
		t.Fatal("move mutated labels, preferences, or native page")
	}
	rows, err := ProjectUIRows(moved, page, "")
	if err != nil || UISelectionIndexByRef(rows, b.CheckoutRef) != 0 {
		t.Fatal("selection did not follow exact ref")
	}
	down, err := MoveUIOrder(moved, page, "", b.CheckoutRef, 1)
	if err != nil || !reflect.DeepEqual(down.Order, p.Order) {
		t.Fatalf("down move: %+v %v", down, err)
	}
	for _, search := range []string{"topic", " "} {
		got, err := MoveUIOrder(p, page, search, b.CheckoutRef, -1)
		if err == nil || !reflect.DeepEqual(got, p) {
			t.Fatal("search reorder was not refused atomically")
		}
		got.Entries[0].Label = "detached failure"
		got.Order[0] = c.CheckoutRef
		if preferenceTestDocument(t, p) != before {
			t.Fatal("error snapshot aliases input")
		}
	}
	for _, direction := range []int{0, 2} {
		if _, err := MoveUIOrder(p, page, "", a.CheckoutRef, direction); err == nil {
			t.Fatal("invalid direction accepted")
		}
	}
	if _, err := MoveUIOrder(p, page, "", off, 1); err == nil {
		t.Fatal("offpage move accepted")
	}
	noop, err := MoveUIOrder(p, page, "", a.CheckoutRef, -1)
	if err != nil || !reflect.DeepEqual(noop, p) {
		t.Fatal("boundary move should be a detached no-op")
	}
	noop.Order[0] = c.CheckoutRef
	if preferenceTestDocument(t, p) != before {
		t.Fatal("no-op snapshot aliases input")
	}
	edited, err := SetUILabel(p, page.Items, a.CheckoutRef, "new label")
	if err != nil || edited.Entries[1].Label != "new label" || !reflect.DeepEqual(edited.Order, p.Order) || edited.Entries[0] != p.Entries[0] || edited.Entries[2] != p.Entries[2] {
		t.Fatalf("label edit changed unrelated data: %+v %v", edited, err)
	}
	if _, err := SetUILabel(p, page.Items, off, "no"); err == nil {
		t.Fatal("offpage label edit accepted")
	}
	cleared, err := DiscardUIPreference(p, stale)
	if err != nil || len(cleared.Entries) != 3 || !reflect.DeepEqual(cleared.Order, []string{off, a.CheckoutRef, b.CheckoutRef}) || preferenceTestDocument(t, p) != before {
		t.Fatalf("discard changed more than exact ref: %+v %v", cleared, err)
	}
	cleared.Entries[0].Label = "detached clear"
	cleared.Order[0] = c.CheckoutRef
	if preferenceTestDocument(t, p) != before {
		t.Fatal("discard aliases input")
	}
	missing, err := DiscardUIPreference(p, preferenceTestRef(100))
	if err != nil || !reflect.DeepEqual(missing, p) {
		t.Fatal("discard absent ref removed stale data")
	}
	if _, err := DiscardUIPreference(p, "old-uuid"); err == nil {
		t.Fatal("invalid discard ref accepted")
	}
}

func TestUIPreferencesMoveAddsOnlyRequiredNativePrefix(t *testing.T) {
	a, b, c, d := preferenceTestRow(1), preferenceTestRow(2), preferenceTestRow(3), preferenceTestRow(4)
	page := worktree.Page{Items: []worktree.Checkout{a, b, c, d}}
	p, err := MoveUIOrder(DefaultUIPreferences(), page, "", b.CheckoutRef, 1)
	if err != nil || !reflect.DeepEqual(p.Order, []string{a.CheckoutRef, c.CheckoutRef, b.CheckoutRef}) || len(p.Entries) != 3 {
		t.Fatalf("native-prefix move: %+v %v", p, err)
	}
	for _, entry := range p.Entries {
		if entry.Label != "" {
			t.Fatal("order-only entry has a label")
		}
	}
	rows, err := ProjectUIRows(p, page, "")
	if err != nil || !reflect.DeepEqual(rows, []worktree.Checkout{a, c, b, d}) {
		t.Fatalf("unranked native fallback changed: %+v %v", rows, err)
	}
	// Swapping existing ranks must not allocate entries for unrelated fallback
	// rows when the preference document is already at its entry limit.
	for i := len(p.Entries); i < MaxUIPreferenceEntries; i++ {
		p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: preferenceTestRef(i + 100)})
	}
	got, err := MoveUIOrder(p, page, "", c.CheckoutRef, -1)
	if err != nil || len(got.Entries) != MaxUIPreferenceEntries || !reflect.DeepEqual(got.Order, []string{c.CheckoutRef, a.CheckoutRef, b.CheckoutRef}) {
		t.Fatalf("unnecessary allocation blocked existing-rank move: %+v %v", got, err)
	}
}

func TestUIPreferencesEditingNeverEvictsToFit(t *testing.T) {
	p := DefaultUIPreferences()
	for i := 0; i < MaxUIPreferenceEntries; i++ {
		p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: preferenceTestRef(i), Label: "retained"})
	}
	before := []byte(preferenceTestDocument(t, p))
	a, b := preferenceTestRow(999), preferenceTestRow(1000)
	page := worktree.Page{Items: []worktree.Checkout{a, b}}
	for _, edit := range []func() (UIPreferences, error){
		func() (UIPreferences, error) { return SetUILabel(p, page.Items, a.CheckoutRef, "new") },
		func() (UIPreferences, error) { return MoveUIOrder(p, page, "", a.CheckoutRef, 1) },
	} {
		got, err := edit()
		if err == nil || !reflect.DeepEqual(got, p) || !bytes.Equal([]byte(preferenceTestDocument(t, p)), before) {
			t.Fatal("over-limit edit evicted or partially changed data")
		}
		got.Entries[0].Label = "detached failure"
		if !bytes.Equal([]byte(preferenceTestDocument(t, p)), before) {
			t.Fatal("over-limit error snapshot aliases input")
		}
	}
}
