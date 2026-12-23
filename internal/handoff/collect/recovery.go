// Package collect retains returned source evidence without applying it to source.
package collect

import (
	"errors"

	"yggdrasil/internal/handoff"
)

var (
	ErrRecovery            = errors.New("returned-source recovery unavailable, unsafe or incomplete")
	ErrRecoveryExists      = errors.New("recovery namespace already exists; inspect without replay")
	ErrRecoveryPublication = errors.New("recovery readiness may be visible; publication unconfirmed")
	ErrRecoveryPrivacy     = errors.New("private recovery ACL authority could not be established")
)

type RecoverySpec struct {
	Baseline   handoff.Export
	Collection handoff.Collection
	Approval   handoff.Approval
}

// RecoveryReceipt describes local evidence, not permission to apply it. Only a
// nil Retain error establishes verified disposition; publication_unknown is never
// a claim that ready.json is absent. There is no implicit expiration or cleanup.
type RecoveryReceipt struct {
	Contract         string `json:"contract"`
	Disposition      string `json:"disposition"`
	OperationID      string `json:"operation_id"`
	WorkspaceID      string `json:"workspace_id"`
	Incarnation      string `json:"incarnation"`
	CaptureID        string `json:"capture_id"`
	Directory        string `json:"directory"`
	BaselineDigest   string `json:"baseline_digest"`
	CollectionDigest string `json:"collection_digest"`
	PolicyDigest     string `json:"policy_digest"`
	ManifestDigest   string `json:"manifest_digest"`
	Files            int    `json:"files"`
	Bytes            int64  `json:"bytes"`
}

// ReturnExport is pure. Approval must be CURRENT trusted local ingress approval,
// not authority inferred from the baseline or received stream. Capture identity
// is bound separately in the receipt because Export has no capture field.
func ReturnExport(spec RecoverySpec) (handoff.Export, error) {
	// Keep the mapping in the pure contract package so the Git-free remote
	// producer need not import local Collect/lifecycle orchestration.
	m, err := handoff.ReturnedExport(spec.Baseline, spec.Collection, spec.Approval)
	if err != nil {
		return handoff.Export{}, errors.Join(ErrRecovery, err)
	}
	return m, nil
}
