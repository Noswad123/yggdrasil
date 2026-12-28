package worktree

import "path/filepath"

// PreferencesSummary is a read-only display copy, never observation authority.
type PreferencesSummary struct {
	SourceDir, RepoID, CommonDir, Reference string
	StateRoot, DocumentPath, Document       string
	InitLifecycle                           bool
	WorktreeRoot                            string
}

func preferencesSummary(s *preferencesScope, kind stateLeaf) PreferencesSummary {
	if s == nil {
		return PreferencesSummary{}
	}
	name, _, err := leafSpec(kind, "")
	if err != nil {
		return PreferencesSummary{}
	}
	document := "labels"
	if kind == placementPreferencesLeaf {
		document = "placement"
	}
	return PreferencesSummary{SourceDir: s.source, RepoID: s.repo.ID, CommonDir: s.repo.CommonDir, Reference: s.sourceRef,
		StateRoot: s.roots.StateRoot, DocumentPath: filepath.Join(s.roots.StateRoot, s.repo.ID, name), Document: document, InitLifecycle: s.ns.ID == ""}
}

func (o PlacementObservation) Summary() PreferencesSummary {
	s := preferencesSummary(o.scope, placementPreferencesLeaf)
	s.WorktreeRoot = o.root
	return s
}

func (o PreferencesObservation) Summary() PreferencesSummary {
	return preferencesSummary(o.scope, presentationPreferencesLeaf)
}

func (r PreferencesReview) Summary() PreferencesSummary {
	s := preferencesSummary(r.scope, r.kind)
	if r.kind == placementPreferencesLeaf {
		s.WorktreeRoot, _ = decodePlacementPreferences([]byte(r.proposed))
	}
	return s
}
