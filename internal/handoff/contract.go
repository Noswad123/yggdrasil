// Package handoff validates portable source manifests and caller-supplied review
// observations. It performs no filesystem, Git, SSH, approval discovery or writes.
// Syntactic validation and content digests are not authentication or write grants.
package handoff

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"

	"yggdrasil/internal/strictjson"
)

const (
	Contract         = "ygg.handoff.v1"
	Version          = 1
	MaxManifestBytes = 8 << 20
	MaxFiles         = 20_000
	MaxChanges       = 2 * MaxFiles
	MaxPathBytes     = 4096
	MaxFileBytes     = 64 << 20
	MaxTotalBytes    = 1 << 30
	Regular          = "regular"
	Executable       = "executable"
	Add              = "add"
	Modify           = "modify"
	Delete           = "delete"
	Present          = "present"
	Absent           = "absent"
	Unknown          = "unknown"
)

var (
	ErrInvalidManifest    = errors.New("invalid handoff manifest")
	ErrInvalidPath        = errors.New("unsafe or colliding handoff path")
	ErrLimitExceeded      = errors.New("handoff limit exceeded")
	ErrIdentityMismatch   = errors.New("handoff identity mismatch")
	ErrPolicyRefused      = errors.New("current local source approval required")
	ErrInvalidObservation = errors.New("incomplete or invalid local observations")
	ErrUncertain          = errors.New("local state is unknown")
	ErrConflict           = errors.New("local source conflicts with baseline")
	ErrContentMismatch    = errors.New("handoff content mismatch")
	uuidPattern           = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	digestPattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// File describes approved regular-file bytes, not a filesystem observation or
// proof of path ownership. Mode records executable intent, not arbitrary chmod.
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   string `json:"mode"`
}

// Export is a closed draft v1 wire model. Its canonical digest identifies the
// actual selected inventory; local Git provenance and authority stay elsewhere.
type Export struct {
	Contract     string `json:"contract"`
	Version      int    `json:"version"`
	OperationID  string `json:"operation_id"`
	WorkspaceID  string `json:"workspace_id"`
	Incarnation  string `json:"incarnation"`
	PolicyDigest string `json:"policy_digest"`
	Files        []File `json:"files"`
}

// Change explicitly names a baseline-relative effect. Old/new metadata is derived
// from the bound Export/Collection inventories, never from an absolute target path.
type Change struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

type Collection struct {
	Contract       string   `json:"contract"`
	Version        int      `json:"version"`
	OperationID    string   `json:"operation_id"`
	WorkspaceID    string   `json:"workspace_id"`
	Incarnation    string   `json:"incarnation"`
	CaptureID      string   `json:"capture_id"`
	BaselineDigest string   `json:"baseline_digest"`
	Files          []File   `json:"files"`
	Changes        []Change `json:"changes"`
}

// Approval MUST come from current trusted local review/configuration, never a
// received manifest. A historical policy digest does not grant continuing access.
// This pure package cannot establish how the caller obtained that authority.
type Approval struct {
	Approved bool
	Digest   string
	Paths    []string
}

// Observation is trusted caller-supplied metadata for exactly one affected path.
// Present requires a matching File; Absent/Unknown require nil. Missing entries
// are not absence. Review does not inspect a filesystem or reserve an apply.
type Observation struct {
	Path  string
	State string
	File  *File
}

// decodeComplete bounds input and rejects missing fields, including zero-valued
// required size fields. Strict decoding additionally rejects duplicates, aliases,
// nulls, invalid Unicode, unknown fields, trailing values and excessive nesting.
func decodeComplete(data []byte, out any) error {
	if len(data) > MaxManifestBytes {
		return ErrLimitExceeded
	}
	// Count arrays before the existing strict decoder constructs typed slices or
	// exact-field trees. Tiny incomplete objects must not amplify into millions
	// of fully materialized default-valued File/Change objects.
	if err := preflightCounts(data); err != nil {
		return err
	}
	if err := strictjson.Decode(data, out); err != nil {
		return ErrInvalidManifest
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return ErrInvalidManifest
	}
	if len(encoded) > MaxManifestBytes {
		return ErrLimitExceeded
	}
	decode := func(b []byte) (any, error) {
		var value any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		err := d.Decode(&value)
		return value, err
	}
	original, err := decode(data)
	if err != nil {
		return ErrInvalidManifest
	}
	canonical, err := decode(encoded)
	if err != nil || !reflect.DeepEqual(original, canonical) {
		return ErrInvalidManifest
	}
	return nil
}

// preflightCounts retains no per-entry maps or slices. The token/depth budget also
// covers malformed/unknown arrays before strict exact-field validation rejects
// them. Array limits are applied to exact decoded root keys, including escapes.
func preflightCounts(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	tokens := 0
	next := func() (json.Token, error) {
		tokens++
		if tokens > 32+12*MaxFiles+8*MaxChanges {
			return nil, ErrLimitExceeded
		}
		token, err := d.Token()
		if err != nil || token == nil {
			return nil, ErrInvalidManifest
		}
		return token, nil
	}
	var value func(int, int) error
	value = func(depth, arrayLimit int) error {
		if depth > 32 {
			return ErrInvalidManifest
		}
		token, err := next()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			for d.More() {
				key, err := next()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return ErrInvalidManifest
				}
				limit := 0
				if depth == 0 {
					if name == "files" {
						limit = MaxFiles
					} else if name == "changes" {
						limit = MaxChanges
					}
				}
				if err := value(depth+1, limit); err != nil {
					return err
				}
			}
			end, err := next()
			if err != nil || end != json.Delim('}') {
				return ErrInvalidManifest
			}
		case json.Delim('['):
			count := 0
			for d.More() {
				count++
				if arrayLimit > 0 && count > arrayLimit {
					return ErrLimitExceeded
				}
				if err := value(depth+1, 0); err != nil {
					return err
				}
			}
			end, err := next()
			if err != nil || end != json.Delim(']') {
				return ErrInvalidManifest
			}
		case json.Delim('}'), json.Delim(']'):
			return ErrInvalidManifest
		}
		return nil
	}
	if err := value(0, 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrInvalidManifest
	}
	return nil
}

func DecodeExport(data []byte) (Export, error) {
	var result Export
	if err := decodeComplete(data, &result); err != nil {
		return Export{}, err
	}
	if err := result.Validate(); err != nil {
		return Export{}, err
	}
	return result, nil
}

// DecodeCollection checks structure only, not baseline identity or current
// authority. ValidateAgainst and fresh caller-side checks remain mandatory.
func DecodeCollection(data []byte) (Collection, error) {
	var result Collection
	if err := decodeComplete(data, &result); err != nil {
		return Collection{}, err
	}
	if err := result.validate(); err != nil {
		return Collection{}, err
	}
	return result, nil
}

func validIdentity(contract string, version int, ids ...string) bool {
	if contract != Contract || version != Version {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !uuidPattern.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (m Export) Validate() error {
	if !validIdentity(m.Contract, m.Version, m.OperationID, m.WorkspaceID, m.Incarnation) || !digestPattern.MatchString(m.PolicyDigest) {
		return ErrInvalidManifest
	}
	if err := validateInventory(m.Files); err != nil {
		return err
	}
	return validateEncodedSize(m)
}

func validateEncodedSize(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return ErrInvalidManifest
	}
	if len(data) > MaxManifestBytes {
		return ErrLimitExceeded
	}
	return nil
}

// Digest uses validated, sorted inventories and fixed typed JSON field order.
// It is a byte-identity check, not a signature, secret, ownership or source grant.
func (m Export) Digest() (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return "", ErrInvalidManifest
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// VerifyContent checks only provided bytes. No file is opened or source approved.
func VerifyContent(file File, data []byte) error {
	if err := validateInventory([]File{file}); err != nil {
		return err
	}
	if int64(len(data)) != file.Size {
		return ErrContentMismatch
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != file.SHA256 {
		return ErrContentMismatch
	}
	return nil
}
