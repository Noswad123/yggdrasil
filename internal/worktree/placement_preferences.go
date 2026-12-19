package worktree

import (
	"os"
	"path/filepath"
)

const maxPlacementPreferencesBytes = 32 << 10

// Placement preferences are domain state, not private-store configuration or a
// namespace pin. Reading them must never initialize either kind of state.
func (e Engine) placementWorktreeRoot(repo Repository) (string, error) {
	if !validPathInput(e.StateRoot) || repo.ID != digestRepositoryPath(repo.CommonDir) {
		return "", ErrStateBlocked
	}
	root := filepath.Join(e.StateRoot, repo.ID)
	ancestors, err := captureAncestors(root)
	if err != nil {
		return "", ErrStateBlocked
	}
	owned := map[string]string{}
	for _, dir := range []string{e.StateRoot, root} {
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			return "", validateAncestors(ancestors)
		}
		id, err := privateDirectory(dir)
		if err != nil {
			return "", ErrStateBlocked
		}
		owned[dir] = id
	}
	file, readErr := readPrivateFile(filepath.Join(root, "preferences.json"), maxPlacementPreferencesBytes)
	if validateAncestors(ancestors) != nil {
		return "", ErrStateBlocked
	}
	for dir, before := range owned {
		if after, err := privateDirectory(dir); err != nil || after != before {
			return "", ErrStateBlocked
		}
	}
	if readErr == ErrOperationNotFound {
		return "", nil
	}
	var preferences struct {
		Version      int     `json:"version"`
		WorktreeRoot *string `json:"worktree_root"`
	}
	if readErr != nil || strictJSON(file.Data, &preferences) != nil || preferences.Version != 1 {
		return "", ErrStateBlocked
	}
	if preferences.WorktreeRoot == nil {
		return "", nil
	}
	if !validPathInput(*preferences.WorktreeRoot) {
		return "", ErrStateBlocked
	}
	return *preferences.WorktreeRoot, nil
}

func (e Engine) createPlacementPath(s Snapshot, params CreateParams, branch string) (string, error) {
	if params.Path != "" {
		return params.Path, nil
	}
	root := params.WorktreeRoot
	if root != "" {
		if !validPathInput(root) {
			return "", ErrPlanChanged
		}
	} else {
		var err error
		root, err = e.placementWorktreeRoot(s.Repository)
		if err != nil {
			return "", err
		}
	}
	name := filepath.Base(s.Repository.SourceDir)
	for _, c := range s.Checkouts {
		if c.Main {
			name = filepath.Base(c.Path)
			break
		}
	}
	if root == "" {
		return filepath.Join(filepath.Dir(s.Repository.SourceDir), name+"-"+branchSlug(branch)), nil
	}
	return filepath.Join(root, name, branchSlug(branch)), nil
}
