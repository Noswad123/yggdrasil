// Package remotecollect produces and verifies read-only returned source streams.
// It grants no SSH, publication, retention or application authority.
package remotecollect

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
)

const (
	Contract             = "ygg.handoff.collect-stream.v1"
	Version              = 1
	Magic                = "YGG-HANDOFF-COLLECT\x00\x01\n"
	VerificationContract = "ygg.handoff.collect-stream-verification.v1"
	IntentContract       = "ygg.handoff.collect-capture-intent.v1"
	MaxPolicyBytes       = 64 << 10
	MaxHeaderBytes       = handoff.MaxManifestBytes + 64<<10
	MaxIntentBytes       = handoff.MaxManifestBytes + 64<<10
)

var (
	ErrRequest     = errors.New("invalid collect request")
	ErrApproval    = errors.New("explicit current collect approval and quiescence required")
	ErrChanged     = errors.New("collect source or workspace changed or unsafe")
	ErrProtocol    = errors.New("invalid collect stream")
	ErrIO          = errors.New("collect I/O failed")
	ErrUnsupported = errors.New("collect producer unsupported on this platform")
	ErrState       = errors.New("collect decoder failed, completed or out of order")
	digestShape    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Request is trusted local input. Receipt MUST be the original sender-observed
// ACK with separately established zero exit. On-disk ready records cannot supply
// that authority. Receipts contain no historical inode proof. Inputs must not be
// mutated concurrently with a call; Produce takes its own bounded snapshot.
type Request struct {
	Root                                        destination.RootRef
	Receipt                                     destination.WorkspaceReceipt
	Baseline                                    handoff.Export
	CaptureID                                   string
	CurrentApproval                             handoff.Approval
	Excluded                                    []string
	Confirmed, AcknowledgedWorkspace, Quiescent bool
}

func (r Request) Validate() error {
	if !r.Confirmed || !r.AcknowledgedWorkspace || !r.Quiescent || !r.CurrentApproval.Approved {
		return ErrApproval
	}
	if err := validateData(r.Root, r.Receipt, r.Baseline, r.CaptureID, r.CurrentApproval.Digest, r.CurrentApproval.Paths, r.Excluded); err != nil {
		return err
	}
	c := unchanged(r.Baseline, r.CaptureID)
	if c.ValidateAgainst(r.Baseline, r.CurrentApproval) != nil {
		return ErrApproval
	}
	return nil
}

func unchanged(base handoff.Export, id string) handoff.Collection {
	d, _ := base.Digest()
	return handoff.Collection{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation,
		CaptureID: id, BaselineDigest: d, Files: base.Files, Changes: []handoff.Change{}}
}

// validateData validates intent without constructing any approval or source grant.
func validateData(root destination.RootRef, receipt destination.WorkspaceReceipt, base handoff.Export, id, policy string, paths, excluded []string) error {
	if !destination.ValidRootRef(root) || !digestShape.MatchString(policy) || destination.ValidateWorkspaceReceipt(base, receipt) != nil {
		return ErrRequest
	}
	if unchanged(base, id).Validate() != nil || policyPaths(paths, excluded) != nil {
		return ErrRequest
	}
	allowed := make(map[string]bool, len(paths))
	for _, p := range paths {
		allowed[p] = true
	}
	for _, f := range base.Files {
		if !allowed[f.Path] {
			return ErrApproval
		}
	}
	return nil
}

func policyPaths(paths, excluded []string) error {
	// Bound text before allocating tries or serializing caller-owned slices.
	if paths == nil || excluded == nil || len(paths) > handoff.MaxFiles || len(excluded) > handoff.MaxFiles {
		return ErrRequest
	}
	n := 0
	for _, list := range [][]string{paths, excluded} {
		for _, p := range list {
			n += len(p)
			if n > MaxPolicyBytes {
				return ErrRequest
			}
		}
	}
	a, _ := json.Marshal(paths)
	b, _ := json.Marshal(excluded)
	if len(a)+len(b) > MaxPolicyBytes || handoff.ValidatePaths(paths) != nil || handoff.ValidatePaths(excluded) != nil {
		return ErrRequest
	}
	deny := make(map[string]bool, len(excluded))
	for _, p := range excluded {
		k, _ := handoff.PathKey(p)
		deny[k] = true
	}
	for _, p := range paths {
		k, _ := handoff.PathKey(p)
		for {
			if deny[k] {
				return ErrApproval
			}
			i := strings.LastIndexByte(k, '/')
			if i < 0 {
				break
			}
			k = k[:i]
		}
	}
	return nil
}

func cloneRequest(r Request) Request {
	r.Baseline = cloneExport(r.Baseline)
	r.CurrentApproval.Paths = append([]string{}, r.CurrentApproval.Paths...)
	r.Excluded = append([]string{}, r.Excluded...)
	return r
}

func cloneExport(m handoff.Export) handoff.Export {
	m.Files = append([]handoff.File{}, m.Files...)
	return m
}
func cloneCollection(c handoff.Collection) handoff.Collection {
	c.Files = append([]handoff.File{}, c.Files...)
	c.Changes = append([]handoff.Change{}, c.Changes...)
	return c
}

func canonicalDigest(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
