package worktree

import (
	"context"
	"encoding/json"
)

type placementPreferencesDocument struct {
	Version      int     `json:"version"`
	WorktreeRoot *string `json:"worktree_root,omitempty"`
}

func decodePlacementPreferences(data []byte) (string, error) {
	var p placementPreferencesDocument
	if len(data) > maxPlacementPreferencesBytes || strictJSON(data, &p) != nil || p.Version != 1 {
		return "", ErrStateBlocked
	}
	if p.WorktreeRoot == nil {
		return "", nil
	}
	if !validPathInput(*p.WorktreeRoot) {
		return "", ErrStateBlocked
	}
	return *p.WorktreeRoot, nil
}

type PlacementObservation struct {
	scope *preferencesScope
	root  string
}

func (o PlacementObservation) WorktreeRoot() string { return o.root }
func (o PlacementObservation) Expected() PreferencesExpected {
	if o.scope == nil {
		return PreferencesExpected{}
	}
	return clonePreferencesExpected(o.scope.placement)
}

func (e Engine) ReadPlacementPreferences(ctx context.Context, source string) (PlacementObservation, error) {
	s, err := e.observePreferences(ctx, source)
	if err != nil {
		return PlacementObservation{}, err
	}
	root := ""
	if !s.placement.Absent {
		root, err = decodePlacementPreferences(s.placement.State.Data)
		if err != nil {
			return PlacementObservation{}, err
		}
	}
	return PlacementObservation{scope: s, root: root}, nil
}

func validatePlacementChoice(e Engine, s Snapshot, choice string) (string, error) {
	if choice == "" {
		return "", nil
	}
	if !validPathInput(choice) {
		return "", ErrPlanChanged
	}
	root, err := CanonicalPath(choice)
	if err != nil || !validPathInput(root) {
		return "", ErrPlanChanged
	}
	for _, protected := range []string{e.StateRoot, e.DataRoot, s.Repository.CommonDir} {
		if overlapsPath(root, protected) {
			return "", ErrPlanChanged
		}
	}
	for _, c := range s.Checkouts {
		if overlapsPath(root, c.Path) {
			return "", ErrPlanChanged
		}
	}
	if _, err := captureAncestors(root); err != nil {
		return "", ErrPlanChanged
	}
	return root, nil
}

// An empty choice writes the explicit version-1 sibling default. It never
// deletes a preferences file or changes any existing checkout placement.
func (e Engine) ReviewPlacementPreferences(ctx context.Context, observation PlacementObservation, rootChoice string) (PreferencesReview, error) {
	if observation.scope == nil {
		return PreferencesReview{}, ErrPlanChanged
	}
	s := observation.scope
	root, err := validatePlacementChoice(s.roots, Snapshot{Repository: s.repo, Checkouts: s.checkouts}, rootChoice)
	if err != nil {
		return PreferencesReview{}, err
	}
	p := placementPreferencesDocument{Version: 1}
	if root != "" {
		p.WorktreeRoot = &root
	}
	data, err := json.Marshal(p)
	if err != nil || len(data)+1 > maxPlacementPreferencesBytes {
		return PreferencesReview{}, ErrStateBlocked
	}
	r := PreferencesReview{scope: s, kind: placementPreferencesLeaf, proposed: string(append(data, '\n')), rootChoice: rootChoice}
	if rootChoice != "" {
		// Fence the canonical target's ancestors. The original spelling must also
		// keep resolving to the serialized proposed root at every later fence.
		r.ancestors, err = captureAncestors(root)
		if err != nil {
			return PreferencesReview{}, ErrPlanChanged
		}
	}
	if err := e.checkPreferencesReview(ctx, r, false); err != nil {
		return PreferencesReview{}, err
	}
	return r, nil
}
