package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"yggdrasil/internal/handoff"
)

// ValidateWorkspaceReceipt is pure: it checks the complete receipt against the
// baseline and current destination policies, without inspecting source or granting
// ACK authority. The caller must separately retain trusted historical evidence
// that the sender observed this exact receipt and a successful zero exit status.
func ValidateWorkspaceReceipt(baseline handoff.Export, expected WorkspaceReceipt) error {
	if err := baseline.Validate(); err != nil {
		return errors.Join(ErrManifest, err)
	}
	digest, err := baseline.Digest()
	if err != nil {
		return errors.Join(ErrManifest, err)
	}
	var total int64
	for _, file := range baseline.Files {
		total += file.Size
	}
	want := WorkspaceReceipt{
		Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: baseline.OperationID, WorkspaceID: baseline.WorkspaceID, Incarnation: baseline.Incarnation,
		PolicyDigest: baseline.PolicyDigest, ManifestDigest: digest,
		DestinationPolicyDigest: PolicyDigest(), StagingPolicyDigest: StagingPolicyDigest(),
		Files: len(baseline.Files), Bytes: total,
	}
	if expected != want {
		return ErrManifest
	}
	return nil
}

// WorkspaceReceiptDigest strictly validates against baseline, then hashes the
// fixed typed JSON encoding. It is pure correlation metadata, not ACK evidence.
func WorkspaceReceiptDigest(baseline handoff.Export, expected WorkspaceReceipt) (string, error) {
	if err := ValidateWorkspaceReceipt(baseline, expected); err != nil {
		return "", err
	}
	data, err := json.Marshal(expected)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// OpenPublished consumes inspection on EVERY attempt, including invalid contexts.
// expected MUST be the exact caller-trusted historically sender-observed receipt,
// with successful zero exit separately established by the caller, never inferred
// from ready.json. This API cannot establish that provenance. It opens only the
// exact baseline workspace, read-only, without admission, replay or source scans.
// A receipt contains no inode history: this does not detect malicious same-user
// reconstruction before opening. Calls on inspections and views are nonconcurrent.
func OpenPublished(ctx context.Context, inspection *Inspection, baseline handoff.Export, expected WorkspaceReceipt) (*PublishedWorkspace, error) {
	return openPublishedPlatform(ctx, inspection, baseline, expected)
}
