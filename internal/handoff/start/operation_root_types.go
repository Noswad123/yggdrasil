package start

import (
	"path/filepath"
	"strings"
)

const (
	RootCreationPlanContract   = "ygg.handoff.operation-root-plan.v1"
	RootCreationResultContract = "ygg.handoff.operation-root-result.v1"
	rootDirectoryMode          = uint32(0040000)
)

// RootCreationEffect is review evidence, not authority to write. Identities omit
// timestamps and capacity: neither is a stable part of the reviewed intent.
type RootCreationEffect struct {
	Contract      string                  `json:"contract"`
	Disposition   string                  `json:"disposition"`
	OperationRoot string                  `json:"operation_root"`
	Ancestors     []RootDirectoryIdentity `json:"ancestors"`
	Create        []RootDirectoryCreation `json:"create"`
}

type RootDirectoryIdentity struct {
	Path   string `json:"path"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	UID    uint32 `json:"uid"`
	Mode   uint32 `json:"mode"`
}

type RootDirectoryCreation struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

type RootCreationResult struct {
	Contract      string   `json:"contract"`
	Disposition   string   `json:"disposition"`
	Created       []string `json:"created"`
	AttemptedPath string   `json:"attempted_path,omitempty"`
}

func rootPaths(root string) ([]string, error) {
	if validateProfileRoot(root) != nil {
		return nil, ErrRequest
	}
	parts := strings.Split(strings.TrimPrefix(root, "/"), "/")
	if len(parts) > 64 {
		return nil, ErrBounds
	}
	paths := []string{"/"}
	for _, part := range parts {
		if len(part) == 0 || len(part) > 255 {
			return nil, ErrBounds
		}
		paths = append(paths, filepath.Join(paths[len(paths)-1], part))
	}
	return paths, nil
}

// Validate is pure structural validation. Codecs must additionally reject
// unknown/missing JSON fields (including null arrays); this method does no I/O.
func (e *RootCreationEffect) Validate(root string) error {
	if e == nil || e.Contract != RootCreationPlanContract || e.OperationRoot != root || e.Ancestors == nil || e.Create == nil {
		return ErrRequest
	}
	paths, err := rootPaths(root)
	if err != nil {
		return err
	}
	if len(e.Ancestors) == 0 || len(e.Ancestors)+len(e.Create) != len(paths) || len(e.Create) > 16 {
		return ErrRequest
	}
	for i, a := range e.Ancestors {
		if a.Path != paths[i] || a.Inode == 0 || a.Mode & ^uint32(0777) != rootDirectoryMode || a.Mode&0022 != 0 {
			return ErrRequest
		}
	}
	for i, c := range e.Create {
		if c.Path != paths[len(e.Ancestors)+i] || c.Mode != 0700 {
			return ErrRequest
		}
	}
	last := e.Ancestors[len(e.Ancestors)-1]
	if len(e.Create) == 0 {
		if e.Disposition != "existing_private" || last.Mode != rootDirectoryMode|0700 {
			return ErrRequest
		}
	} else if e.Disposition != "will_create" || last.Mode&0300 != 0300 {
		return ErrRequest
	}
	return nil
}

// Validate checks an exact created prefix, including conservative unknown
// outcomes. It cannot establish durability or successful execution from history.
func (r RootCreationResult) Validate(e *RootCreationEffect, requireSuccess bool) error {
	if e == nil || e.Validate(e.OperationRoot) != nil || r.Contract != RootCreationResultContract || r.Created == nil || len(r.Created) > len(e.Create) {
		return ErrRequest
	}
	for i, p := range r.Created {
		if p != e.Create[i].Path {
			return ErrRequest
		}
	}
	if r.AttemptedPath != "" {
		n := len(r.Created)
		if !(n < len(e.Create) && r.AttemptedPath == e.Create[n].Path) && !(n > 0 && r.AttemptedPath == e.Create[n-1].Path) {
			return ErrRequest
		}
	}
	switch r.Disposition {
	case "existing_private":
		if e.Disposition != "existing_private" || len(r.Created) != 0 || r.AttemptedPath != "" {
			return ErrRequest
		}
	case "created":
		if e.Disposition != "will_create" || len(r.Created) != len(e.Create) || r.AttemptedPath != "" {
			return ErrRequest
		}
	case "partial":
		if requireSuccess || e.Disposition != "will_create" || len(r.Created) == len(e.Create) {
			return ErrRequest
		}
		if r.AttemptedPath != "" && r.AttemptedPath != e.Create[len(r.Created)].Path {
			return ErrRequest
		}
	case "unknown":
		if requireSuccess {
			return ErrRequest
		}
	default:
		return ErrRequest
	}
	return nil
}
