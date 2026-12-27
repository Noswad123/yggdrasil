// Package start builds review-only previews and separately approved local Start
// creation/payload stages. It invokes no SSH or analyzed application commands.
package start

import (
	"errors"

	"yggdrasil/internal/worktree"
)

const (
	ProfileContract   = "ygg.handoff.profile.v1"
	PreviewContract   = "ygg.handoff.start-preview.v1"
	PreviewContractV2 = "ygg.handoff.start-preview.v2"
	PreviewVersionV2  = 2
	Version           = 1
	MaxProfileBytes   = 64 << 10
	MaxPreviewBytes   = 1 << 20
	MaxGitBytes       = 8 << 20
)

var (
	ErrProfile     = errors.New("invalid bounded closed handoff profile")
	ErrBounds      = errors.New("handoff planning bound exceeded")
	ErrUnsupported = errors.New("Start producer preview requires native Darwin arm64")
	ErrRequest     = errors.New("invalid Start preview request")
	ErrSource      = errors.New("source identity or committed selection unavailable")
	ErrDirty       = errors.New("Start requires a clean selected source checkout")
	ErrIndex       = errors.New("unsupported source index or replacement history")
	ErrFilters     = errors.New("source conversion filters unsupported in read-only Start preview")
	ErrStale       = errors.New("source changed during Start preview")
	ErrLifecycle   = errors.New("lifecycle create preview refused or inconsistent")
	ErrPolicy      = errors.New("source selection conflicts with declared exclusions")
)

// Profiles are local configuration/intent, never an approval or executable script.
// All fields are required. No default profile, host, root or secret lookup occurs.
type Profile struct {
	Contract           string `json:"contract"`
	Version            int    `json:"version"`
	ID                 string `json:"id"`
	Revision           uint64 `json:"revision"`
	SourceDir          string `json:"source_dir"`
	WorktreeParent     string `json:"worktree_parent"`
	OperationRoot      string `json:"operation_root"`
	LifecycleStateRoot string `json:"lifecycle_state_root"`
	LifecycleDataRoot  string `json:"lifecycle_data_root"`
	Remote             Remote `json:"remote"`
	Policy             Policy `json:"policy"`
}

type Remote struct {
	SSHHost       string `json:"ssh_host"`
	AddressFamily string `json:"address_family"`
	Root          string `json:"root"`
}

type Policy struct {
	Paths    []string `json:"paths"`
	Excluded []string `json:"excluded"`
}

type Args struct{ OperationID, Branch, Base string }

// Git provenance only. BlobOID is NOT a captured byte SHA-256 or payload grant.
type DeclaredFile struct {
	Path    string `json:"path"`
	GitMode string `json:"git_mode"`
	BlobOID string `json:"blob_oid"`
	Size    int64  `json:"committed_size"`
}

type SourceProof struct {
	RepoID            string `json:"repo_id"`
	SourceDir         string `json:"source_dir"`
	CheckoutRef       string `json:"checkout_ref"`
	InventoryRevision string `json:"inventory_revision"`
	Head              string `json:"source_head"`
	BaseCommit        string `json:"base_commit"`
	TreeDigest        string `json:"declared_tree_digest"`
}

// This local preview includes paths for operator review, not remote transport.
// Digest/reserved-looking UUIDs confer no authority or resource reservation.
type PreviewPlan struct {
	Contract        string              `json:"contract"`
	Version         int                 `json:"version"`
	Disposition     string              `json:"disposition"`
	OperationID     string              `json:"operation_id"`
	ProfileID       string              `json:"profile_id"`
	ProfileRevision uint64              `json:"profile_revision"`
	ProfileDigest   string              `json:"profile_digest"`
	PolicyDigest    string              `json:"policy_digest"`
	Source          SourceProof         `json:"source"`
	OperationRoot   string              `json:"operation_root"`
	Remote          Remote              `json:"remote"`
	Worktree        worktree.Plan       `json:"worktree_preview"`
	Files           []DeclaredFile      `json:"declared_files"`
	Warnings        []string            `json:"warnings"`
	Digest          string              `json:"digest"`
	RootCreation    *RootCreationEffect `json:"root_creation_effect,omitempty"`
}
