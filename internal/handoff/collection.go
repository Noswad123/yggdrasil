package handoff

import (
	"encoding/json"
	"sort"
)

// Validate checks only the closed declared Collection shape. It establishes no
// baseline binding, capture completeness, current source approval or write grant.
// ValidateAgainst remains mandatory before any returned payload is accepted.
func (c Collection) Validate() error { return c.validate() }

func (c Collection) validate() error {
	if !validIdentity(c.Contract, c.Version, c.OperationID, c.WorkspaceID, c.Incarnation, c.CaptureID) || !digestPattern.MatchString(c.BaselineDigest) || c.Changes == nil {
		return ErrInvalidManifest
	}
	if len(c.Changes) > MaxChanges {
		return ErrLimitExceeded
	}
	if err := validateInventory(c.Files); err != nil {
		return err
	}
	paths := make([]string, len(c.Changes))
	encoded := 0
	for i, change := range c.Changes {
		if len(change.Path) > MaxPathBytes {
			return ErrLimitExceeded
		}
		if change.Action != Add && change.Action != Modify && change.Action != Delete {
			return ErrInvalidManifest
		}
		data, err := json.Marshal(change)
		if err != nil {
			return ErrInvalidManifest
		}
		encoded += len(data) + 1
		if encoded > MaxManifestBytes {
			return ErrLimitExceeded
		}
		paths[i] = change.Path
	}
	if err := validatePaths(paths); err != nil {
		return err
	}
	return validateEncodedSize(c)
}

// ValidateAgainst binds the complete declared inventory/delta to the immutable
// Export and the CURRENT local exact-path approval. It cannot prove filesystem
// capture completeness, payload contents, freshness or approval provenance.
func (c Collection) ValidateAgainst(base Export, approval Approval) error {
	digest, err := base.Digest()
	if err != nil {
		return err
	}
	if err := c.validate(); err != nil {
		return err
	}
	if c.OperationID != base.OperationID || c.WorkspaceID != base.WorkspaceID || c.Incarnation != base.Incarnation || c.BaselineDigest != digest {
		return ErrIdentityMismatch
	}
	if err := validateApproval(approval, base.Files, c.Files); err != nil {
		return err
	}
	old := fileMap(base.Files)
	current := fileMap(c.Files)
	union := make(map[string]bool, len(old)+len(current))
	for path := range old {
		union[path] = true
	}
	for path := range current {
		union[path] = true
	}
	paths := make([]string, 0, len(union))
	for path := range union {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	// V1 refuses file/directory and portable-name transitions even if both
	// endpoint inventories are individually valid; ordering safe writes is later.
	if err := validatePaths(paths); err != nil {
		return err
	}
	expected := make([]Change, 0)
	for _, path := range paths {
		before, had := old[path]
		after, has := current[path]
		switch {
		case !had:
			expected = append(expected, Change{Path: path, Action: Add})
		case !has:
			expected = append(expected, Change{Path: path, Action: Delete})
		case before != after:
			expected = append(expected, Change{Path: path, Action: Modify})
		}
	}
	if len(expected) != len(c.Changes) {
		return ErrInvalidManifest
	}
	for i := range expected {
		if expected[i] != c.Changes[i] {
			return ErrInvalidManifest
		}
	}
	return nil
}

func fileMap(files []File) map[string]File {
	result := make(map[string]File, len(files))
	for _, file := range files {
		result[file.Path] = file
	}
	return result
}

func validateApproval(approval Approval, inventories ...[]File) error {
	if !approval.Approved || !digestPattern.MatchString(approval.Digest) || approval.Paths == nil || len(approval.Paths) > MaxChanges {
		return ErrPolicyRefused
	}
	if err := validatePaths(approval.Paths); err != nil {
		return ErrPolicyRefused
	}
	allowed := make(map[string]bool, len(approval.Paths))
	for _, path := range approval.Paths {
		allowed[path] = true
	}
	for _, inventory := range inventories {
		for _, file := range inventory {
			if !allowed[file.Path] {
				return ErrPolicyRefused
			}
		}
	}
	return nil
}

// Review checks only explicit caller-provided affected-path observations. It
// returns no write grant, acquires no lock, reserves no path and changes no input.
// Actual application must revalidate current policy and physical identity again.
func Review(base Export, c Collection, approval Approval, observations []Observation) error {
	if err := c.ValidateAgainst(base, approval); err != nil {
		return err
	}
	if observations == nil || len(observations) != len(c.Changes) {
		return ErrInvalidObservation
	}
	// Validate the whole observation shape before classifying conflicts/unknowns.
	for i, observation := range observations {
		if observation.Path != c.Changes[i].Path {
			return ErrInvalidObservation
		}
		switch observation.State {
		case Present:
			if observation.File == nil || observation.File.Path != observation.Path || validateFile(*observation.File) != nil {
				return ErrInvalidObservation
			}
		case Absent, Unknown:
			if observation.File != nil {
				return ErrInvalidObservation
			}
		default:
			return ErrInvalidObservation
		}
	}
	old := fileMap(base.Files)
	for _, observation := range observations {
		if observation.State == Unknown {
			return ErrUncertain
		}
		before, existed := old[observation.Path]
		if existed {
			if observation.State != Present || *observation.File != before {
				return ErrConflict
			}
		} else if observation.State != Absent {
			return ErrConflict
		}
	}
	return nil
}
