package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"yggdrasil/internal/handoff"
)

var ErrPublication = errors.New("workspace publication occurred; acknowledgement unconfirmed")

const stagingPolicy = "ygg.destination-staging.v1;create-only-workspace/source;fresh-explicit-write-grant;exact-controls-intent-manifest-verified;identity-pinned-regular-files;0600-0700;full-tree-hash-eof-metadata-sweep;bottom-up-sync;ready-staged-link-unlink-sync;full-envelope-pre-post;no-replay-rollback"

func StagingPolicyDigest() string {
	sum := sha256.Sum256([]byte(stagingPolicy))
	return hex.EncodeToString(sum[:])
}

// StageApproval is a separate current LOCAL write grant. Read-only admission,
// matching stream metadata or a historical marker is not permission to stage.
// Caller must establish consent/configuration freshness and remain quiescent.
type StageApproval struct {
	Confirmed               bool
	Quiescent               bool
	Root                    RootRef
	ManifestDigest          string
	DestinationPolicyDigest string
	StagingPolicyDigest     string
}

// WorkspaceReceipt records the receiver's local completion, never proof that a
// sender observed an ACK. It contains no absolute local/remote root paths.
type WorkspaceReceipt struct {
	Contract                string `json:"contract"`
	Version                 int    `json:"version"`
	Disposition             string `json:"disposition"`
	OperationID             string `json:"operation_id"`
	WorkspaceID             string `json:"workspace_id"`
	Incarnation             string `json:"incarnation"`
	PolicyDigest            string `json:"policy_digest"`
	ManifestDigest          string `json:"manifest_digest"`
	DestinationPolicyDigest string `json:"destination_policy_digest"`
	StagingPolicyDigest     string `json:"staging_policy_digest"`
	Files                   int    `json:"files"`
	Bytes                   int64  `json:"bytes"`
}

type StageResult struct {
	Contract    string            `json:"contract"`
	Disposition string            `json:"disposition"`
	Namespace   string            `json:"namespace"`
	Creation    string            `json:"creation"`
	Transfer    string            `json:"transfer"`
	Publication string            `json:"publication"`
	Receipt     *WorkspaceReceipt `json:"receipt,omitempty"`
}

// Stage consumes admission on every attempt. It stages one exact admitted stream,
// never overwrites/adopts/resumes/deletes a namespace, and retains partial evidence.
// Caller owns interruption of blocked I/O; context is not an arbitrary-I/O sandbox.
func Stage(ctx context.Context, a *Admission, m handoff.Export, approval StageApproval, in io.Reader) (StageResult, error) {
	return stagePlatform(ctx, a, m, approval, in)
}
