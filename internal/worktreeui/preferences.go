package worktreeui

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

const (
	UIPreferencesVersion      = 1
	MaxUIPreferencesBytes     = 32 << 10 // Includes the encoded trailing newline.
	MaxUIPreferenceEntries    = 256
	MaxUIPreferenceLabelBytes = 128
)

// ErrUIPreferencesVersion means the document must be preserved, not replaced
// with defaults or normalized by this version of the client.
var ErrUIPreferencesVersion = errors.New("unsupported UI preferences version")

// UIPreferences is presentation-only data keyed by exact native physical refs.
// It conveys no lifecycle, Git, deletion, or persistence authority.
type UIPreferences struct {
	Version int                 `json:"version"`
	Entries []UIPreferenceEntry `json:"entries"`
	Order   []string            `json:"order"`
}

// UIPreferenceEntry retains an empty label when a ref is used only for order.
type UIPreferenceEntry struct {
	CheckoutRef string `json:"checkout_ref"`
	Label       string `json:"label"`
}

// DefaultUIPreferences returns a fresh, empty v1 document (not JSON null arrays).
func DefaultUIPreferences() UIPreferences {
	return UIPreferences{Version: UIPreferencesVersion, Entries: []UIPreferenceEntry{}, Order: []string{}}
}

// DecodeUIPreferences accepts only the complete, closed v1 shape. Missing files
// are a caller concern; empty, malformed, or future documents are never defaults.
func DecodeUIPreferences(data []byte) (UIPreferences, error) {
	if len(data) > MaxUIPreferencesBytes {
		return UIPreferences{}, errors.New("UI preferences exceed byte limit")
	}
	var wire struct {
		Version *int `json:"version"`
		Entries *[]struct {
			CheckoutRef *string `json:"checkout_ref"`
			Label       *string `json:"label"`
		} `json:"entries"`
		Order *[]string `json:"order"`
	}
	if err := strictjson.Decode(data, &wire); err != nil {
		return UIPreferences{}, err
	}
	if wire.Version == nil {
		return UIPreferences{}, errors.New("missing UI preferences version")
	}
	if *wire.Version != UIPreferencesVersion {
		return UIPreferences{}, fmt.Errorf("%w: %d", ErrUIPreferencesVersion, *wire.Version)
	}
	if wire.Entries == nil || wire.Order == nil {
		return UIPreferences{}, errors.New("missing UI preferences arrays")
	}
	p := DefaultUIPreferences()
	for _, entry := range *wire.Entries {
		if entry.CheckoutRef == nil || entry.Label == nil {
			return UIPreferences{}, errors.New("missing UI preference entry field")
		}
		p.Entries = append(p.Entries, UIPreferenceEntry{CheckoutRef: *entry.CheckoutRef, Label: *entry.Label})
	}
	p.Order = append(p.Order, (*wire.Order)...)
	if _, err := EncodeUIPreferences(p); err != nil {
		return UIPreferences{}, err
	}
	return p, nil
}

// EncodeUIPreferences validates without normalization and includes one newline.
// A nil array is invalid; use DefaultUIPreferences for a new document.
func EncodeUIPreferences(p UIPreferences) ([]byte, error) {
	if p.Version != UIPreferencesVersion {
		return nil, fmt.Errorf("%w: %d", ErrUIPreferencesVersion, p.Version)
	}
	if p.Entries == nil || p.Order == nil || len(p.Entries) > MaxUIPreferenceEntries || len(p.Order) > MaxUIPreferenceEntries {
		return nil, errors.New("invalid UI preferences arrays")
	}
	entries := make(map[string]bool, len(p.Entries))
	for _, entry := range p.Entries {
		if !validUIPreferenceRef(entry.CheckoutRef) || entries[entry.CheckoutRef] || !validUIPreferenceLabel(entry.Label) {
			return nil, errors.New("invalid or duplicate UI preference entry")
		}
		entries[entry.CheckoutRef] = true
	}
	ordered := make(map[string]bool, len(p.Order))
	for _, ref := range p.Order {
		if !entries[ref] || ordered[ref] {
			return nil, errors.New("invalid, duplicate, or unrepresented UI order ref")
		}
		ordered[ref] = true
	}
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	if len(data)+1 > MaxUIPreferencesBytes {
		return nil, errors.New("UI preferences exceed byte limit")
	}
	return append(data, '\n'), nil
}

func validUIPreferenceRef(ref string) bool {
	if len(ref) != 64 {
		return false
	}
	for _, c := range ref {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validUIPreferenceLabel(label string) bool {
	if len(label) > MaxUIPreferenceLabelBytes || !utf8.ValidString(label) {
		return false
	}
	for _, c := range label {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029' {
			return false
		}
	}
	return true
}

// UIPreferenceEligible applies only to current Git inventory rows. CheckoutID
// may be nil for ordinary Git main/linked checkouts; it is not a preference key.
func UIPreferenceEligible(row worktree.Checkout) bool {
	return row.Available && !row.Bare && !row.Prunable && validUIPreferenceRef(row.CheckoutRef)
}

// LabelFor returns only an exact, currently eligible row's display label. It
// never adopts labels by branch, path, or lifecycle UUID after replacement.
func (p UIPreferences) LabelFor(row worktree.Checkout) string {
	if p.Version == UIPreferencesVersion && UIPreferenceEligible(row) {
		for _, entry := range p.Entries {
			if entry.CheckoutRef == row.CheckoutRef && validUIPreferenceLabel(entry.Label) {
				return entry.Label
			}
		}
	}
	return ""
}

// ProjectUIRows sorts and searches only this loaded page, leaving Page.Items,
// revision, total, and cursor untouched. Unranked rows retain native order.
// Returned rows, including CheckoutID pointers, are detached snapshots.
func ProjectUIRows(p UIPreferences, page worktree.Page, search string) ([]worktree.Checkout, error) {
	if _, err := EncodeUIPreferences(p); err != nil {
		return nil, err
	}
	ranks := make(map[string]int, len(p.Order))
	for i, ref := range p.Order {
		ranks[ref] = i
	}
	rank := func(row worktree.Checkout) int {
		if UIPreferenceEligible(row) {
			if i, ok := ranks[row.CheckoutRef]; ok {
				return i
			}
		}
		return len(p.Order)
	}
	rows := make([]worktree.Checkout, 0, len(page.Items))
	query := strings.ToLower(search)
	for _, row := range page.Items {
		if !strings.Contains(strings.ToLower(p.LabelFor(row)+" "+row.Branch+" "+row.Path+" "+row.CheckoutRef), query) {
			continue
		}
		if row.CheckoutID != nil {
			id := *row.CheckoutID
			row.CheckoutID = &id
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rank(rows[i]) < rank(rows[j]) })
	return rows, nil
}

// UISelectionIndexByRef maps a saved exact selection after sort/filter. -1
// means absent or ambiguous; callers must not reuse the previous numeric index.
func UISelectionIndexByRef(rows []worktree.Checkout, ref string) int {
	if !validUIPreferenceRef(ref) {
		return -1
	}
	index := -1
	for i, row := range rows {
		if row.CheckoutRef == ref {
			if index != -1 {
				return -1
			}
			index = i
		}
	}
	return index
}

func detachedUIPreferences(p UIPreferences) UIPreferences {
	if p.Entries != nil {
		p.Entries = append([]UIPreferenceEntry{}, p.Entries...)
	}
	if p.Order != nil {
		p.Order = append([]string{}, p.Order...)
	}
	return p
}

func editableUIRef(rows []worktree.Checkout, ref string) bool {
	i := UISelectionIndexByRef(rows, ref)
	return i >= 0 && UIPreferenceEligible(rows[i])
}

// SetUILabel edits only an exact eligible ref in the supplied loaded rows.
// Empty labels are retained, including entries needed solely for custom order.
// All editing helpers return detached snapshots even on failure.
func SetUILabel(p UIPreferences, rows []worktree.Checkout, ref, label string) (UIPreferences, error) {
	out := detachedUIPreferences(p)
	if _, err := EncodeUIPreferences(p); err != nil {
		return out, err
	}
	if !editableUIRef(rows, ref) || !validUIPreferenceLabel(label) {
		return out, errors.New("invalid label or ineligible selected checkout ref")
	}
	i := len(out.Entries)
	for j, entry := range out.Entries {
		if entry.CheckoutRef == ref {
			i = j
			break
		}
	}
	if i == len(out.Entries) {
		out.Entries = append(out.Entries, UIPreferenceEntry{CheckoutRef: ref})
	}
	out.Entries[i].Label = label
	if _, err := EncodeUIPreferences(out); err != nil {
		return detachedUIPreferences(p), err
	}
	return out, nil
}

// MoveUIOrder moves the selected ref one editable row up (-1) or down (+1)
// in the unfiltered projected loaded page. Pass the original native Page and
// actual search text; any nonempty search is refused. Only loaded editable
// slots in Order change; off-page/stale slots and all labels remain intact.
// Missing loaded refs are appended with empty entries as needed, never evicted.
func MoveUIOrder(p UIPreferences, page worktree.Page, search, ref string, direction int) (UIPreferences, error) {
	out := detachedUIPreferences(p)
	rows, err := ProjectUIRows(p, page, "")
	if err != nil {
		return out, err
	}
	if search != "" || direction != -1 && direction != 1 || !editableUIRef(page.Items, ref) {
		return out, errors.New("order move requires an unfiltered page and eligible exact ref")
	}
	refs := []string{}
	loaded := map[string]bool{}
	for _, row := range rows {
		if editableUIRef(page.Items, row.CheckoutRef) {
			refs = append(refs, row.CheckoutRef)
			loaded[row.CheckoutRef] = true
		}
	}
	selected := -1
	for i, current := range refs {
		if current == ref {
			selected = i
		}
	}
	target := selected + direction
	if target < 0 || target >= len(refs) {
		return out, nil
	}
	refs[selected], refs[target] = refs[target], refs[selected]
	entries, ordered := map[string]bool{}, map[string]bool{}
	for _, entry := range out.Entries {
		entries[entry.CheckoutRef] = true
	}
	for _, current := range out.Order {
		ordered[current] = true
	}
	// Rank only the prefix needed to express this move. Appending unrelated
	// native-fallback rows could needlessly exhaust the bounded document.
	end := max(selected, target) + 1
	for i, current := range refs {
		if ordered[current] {
			end = max(end, i+1)
		}
	}
	for _, current := range refs[:end] {
		if !entries[current] {
			out.Entries = append(out.Entries, UIPreferenceEntry{CheckoutRef: current})
		}
		if !ordered[current] {
			out.Order = append(out.Order, current)
		}
	}
	i := 0
	for j, current := range out.Order {
		if loaded[current] {
			out.Order[j] = refs[i]
			i++
		}
	}
	if _, err := EncodeUIPreferences(out); err != nil {
		return detachedUIPreferences(p), err
	}
	return out, nil
}

// DiscardUIPreference explicitly removes only this exact ref's label and order
// slot, even if stale/off-page. It neither discovers nor mutates checkouts.
func DiscardUIPreference(p UIPreferences, ref string) (UIPreferences, error) {
	out := detachedUIPreferences(p)
	if _, err := EncodeUIPreferences(p); err != nil {
		return out, err
	}
	if !validUIPreferenceRef(ref) {
		return out, errors.New("invalid checkout ref")
	}
	entries := out.Entries[:0]
	for _, entry := range out.Entries {
		if entry.CheckoutRef != ref {
			entries = append(entries, entry)
		}
	}
	out.Entries = entries
	order := out.Order[:0]
	for _, current := range out.Order {
		if current != ref {
			order = append(order, current)
		}
	}
	out.Order = order
	return out, nil
}
