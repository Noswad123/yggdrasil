package worktreebackend

import "context"

// Settings is an optional, process-local preference capability. Neither reads
// nor preparation may write. Apply uses the existing Lifecycle and Session.
type Settings interface {
	ReadSettings(context.Context, Source) (SettingsSnapshot, error)
	PreparePlacement(context.Context, SettingsSnapshot, string) (Preparation, error)
	PrepareLabel(context.Context, SettingsSnapshot, Selection, string) (Preparation, error)
}

// SettingsSnapshot owns the original observations. Summary is a detached display
// copy, not authority to reconstruct or rebase a preference edit.
type SettingsSnapshot interface {
	Summary() SettingsSummary
}

type PlacementSetting struct {
	Ready  bool
	Absent bool
	Root   string // empty means the explicit sibling default, only when Ready
	Error  string
}

type LabelSettings struct {
	Ready  bool
	Absent bool
	Values map[string]string // exact physical checkout refs; never path aliases
	Error  string
}

type SettingsSummary struct {
	Source    Source
	Placement PlacementSetting
	Labels    LabelSettings
}

func CloneSettingsSummary(value SettingsSummary) SettingsSummary {
	if value.Labels.Values != nil {
		labels := make(map[string]string, len(value.Labels.Values))
		for ref, label := range value.Labels.Values {
			labels[ref] = label
		}
		value.Labels.Values = labels
	}
	return value
}

// SettingsReviewSummary describes exactly one document. Value is the canonical
// future-create root or the literal selected label, never raw JSON.
type SettingsReviewSummary struct {
	Document      string // placement or labels
	DocumentPath  string
	StateRoot     string
	InitLifecycle bool
	Previous      string
	Value         string
	CheckoutDir   string // labels only
}

type SettingsEffects struct {
	Document             string
	Publication          string // not_published, unconfirmed, synced
	NamespaceInitialized bool   // independent of document publication
}
