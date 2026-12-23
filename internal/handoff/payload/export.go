package payload

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"sync"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

var (
	ErrExport            = errors.New("retained payload unavailable, unsafe or changed")
	ErrExportApproval    = errors.New("fresh exact retained export approval required")
	ErrExportState       = errors.New("retained export handle already consumed")
	ErrExportUnsupported = errors.New("retained export unsupported on this platform")
	exportIdentity       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// RootRef binds the selected local root and all four held directory identities,
// not portable authority. Ancestors and cooperating writers must remain stable.
type RootRef struct {
	Path     string
	Identity string
}

// ExportApproval is trusted LOCAL input, never decoded from a transfer or inferred
// from retained records. AcknowledgedLocalStart asserts that the caller obtained
// the supplied Receipt from local Start returning local_ready AND a nil error.
// This package cannot establish that provenance, nor authenticate a same-user caller.
type ExportApproval struct {
	Confirmed              bool
	Quiescent              bool
	AcknowledgedLocalStart bool
	RootRef                RootRef
	Expected               transfer.Expected
	Source                 handoff.Approval
	inspection             *Retained
}

// FreshExportApproval validates and clones caller authority against the inspected
// handle without consuming it or doing I/O. Every field, including Paths, must be
// provided by current local review; this function never derives source authority.
// The returned grant is bound to this one inspection and cannot be serialized or
// transferred to a different handle. Export requires this validated grant.
func FreshExportApproval(r *Retained, requested ExportApproval) (ExportApproval, error) {
	ref, expected, source := requested.RootRef, requested.Expected, requested.Source
	if r == nil || requested.inspection != nil && requested.inspection != r || !requested.Confirmed || !requested.Quiescent || !requested.AcknowledgedLocalStart || !filepath.IsAbs(ref.Path) || filepath.Clean(ref.Path) != ref.Path || ref.Path == "/" || !exportIdentity.MatchString(ref.Identity) {
		return ExportApproval{}, ErrExportApproval
	}
	if err := expected.Validate(); err != nil {
		return ExportApproval{}, err
	}
	if ref != r.ref || expected != r.expected || !source.Approved || source.Digest != r.manifest.PolicyDigest {
		return ExportApproval{}, ErrExportApproval
	}
	if err := handoff.ValidatePaths(source.Paths); err != nil {
		return ExportApproval{}, err
	}
	if len(source.Paths) != len(r.manifest.Files) {
		return ExportApproval{}, ErrExportApproval
	}
	for i, file := range r.manifest.Files {
		if source.Paths[i] != file.Path {
			return ExportApproval{}, ErrExportApproval
		}
	}
	source.Paths = append([]string{}, source.Paths...)
	requested.Source = source
	requested.inspection = r
	return requested, nil
}

// Retained is single-use. Inspection reads only bounded, explicitly selected
// operation metadata and blob metadata, never blob bytes or original source paths.
// It is not an atomic snapshot or a hostile-same-user filesystem sandbox.
type Retained struct {
	mu       sync.Mutex
	used     bool
	ref      RootRef
	expected transfer.Expected
	manifest handoff.Export
	state    *retainedState
}

// InspectRetained requires the Receipt observed by trusted local Start's caller
// after local_ready with nil error. A ready marker or payload-result record alone
// cannot establish that acknowledgment. Expected is validated before filesystem I/O.
func InspectRetained(ctx context.Context, root string, acknowledged Receipt, expected transfer.Expected) (*Retained, error) {
	if err := expected.Validate(); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, ErrExport
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return inspectRetained(ctx, root, acknowledged, expected)
}

func (r *Retained) Ref() RootRef { return r.ref }

func (r *Retained) Manifest() handoff.Export {
	m := r.manifest
	m.Files = append([]handoff.File{}, m.Files...)
	return m
}

// Close consumes the handle even when cleanup fails. It is idempotent; owned
// descriptors are never retried after Close (a reused descriptor could be unrelated).
func (r *Retained) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.used = true
	return r.closeOwned()
}

// ValidateExport checks the one-use local grant and handle before a coordinator
// starts a potentially effectful peer. It does not consume, read bytes or reserve
// the source; ownership/cooperative stability remain caller obligations.
func (r *Retained) ValidateExport(approval ExportApproval) error {
	if r == nil {
		return ErrExportState
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used {
		return ErrExportState
	}
	if approval.inspection != r {
		return ErrExportApproval
	}
	_, err := FreshExportApproval(r, approval)
	return err
}

// Export consumes the handle on EVERY attempt, including denied grants and nil
// output. Output can be partial on failure. No ACK or new receipt is generated.
// Export does not close out; the transport owner must arrange interruption/EOF.
func (r *Retained) Export(ctx context.Context, out io.Writer, approval ExportApproval) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used {
		return ErrExportState
	}
	r.used = true
	defer func() { err = errors.Join(err, r.closeOwned()) }()
	if approval.inspection != r {
		return ErrExportApproval
	}
	_, err = FreshExportApproval(r, approval)
	if err != nil {
		return err
	}
	if ctx == nil || out == nil {
		return ErrExport
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.exportRetained(ctx, out)
}
