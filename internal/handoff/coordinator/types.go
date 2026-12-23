// Package coordinator composes reviewed negotiation and conservative one-shot
// transfer accounting. It launches no process or network connection. Public effect
// execution is qualification-blocked; only private owned-fixture tests enter it.
package coordinator

import (
	"errors"
	"time"

	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
)

const (
	PlanContract   = "ygg.handoff.send-plan.v1"
	ResultContract = "ygg.handoff.send-result.v1"
	Version        = 1
	MaxPlanBytes   = 64 << 10
	ControlTimeout = 30 * time.Second
	AttemptTimeout = 15 * time.Minute
	CleanupReserve = 5 * time.Second
)

var (
	ErrRequest       = errors.New("invalid coordinator request")
	ErrApproval      = errors.New("fresh exact send approval required")
	ErrNegotiation   = errors.New("peer protocol or policy incompatible")
	ErrQualification = errors.New("native/tool execution qualification unavailable")
	ErrStale         = errors.New("negotiated peer or reviewed plan changed")
	ErrExisting      = errors.New("operation fence exists; inspect without replay")
	ErrJournal       = errors.New("attempt evidence I/O unconfirmed")
	ErrUnknown       = errors.New("transfer outcome unknown; inspect without replay")
)

// True aliases preserve existing method and serialized identities while keeping
// concrete process adapters outside this process/network-free coordinator.
type PeerIdentity = peer.Identity
type ControlRequest = peer.ControlRequest
type ControlResult = peer.ControlResult
type transport = peer.Transport
type Session = peer.Session

type Request struct {
	AttemptID     string
	ProfileDigest string
	Peer          PeerIdentity
	Root          destination.RootRef
	JournalRoot   string
	LocalRoots    []string // explicit local exclusions; remote Root is another namespace
}

type SendPlan struct {
	Contract               string                `json:"contract"`
	Version                int                   `json:"version"`
	Disposition            string                `json:"disposition"`
	AttemptID              string                `json:"attempt_id"`
	ProfileDigest          string                `json:"profile_digest"`
	Peer                   PeerIdentity          `json:"peer"`
	Root                   destination.RootRef   `json:"root"`
	JournalRoot            string                `json:"journal_root"`
	LocalRoots             []string              `json:"local_roots"`
	Source                 payload.RootRef       `json:"source"`
	OperationID            string                `json:"operation_id"`
	WorkspaceID            string                `json:"workspace_id"`
	Incarnation            string                `json:"incarnation"`
	ManifestDigest         string                `json:"manifest_digest"`
	PolicyDigest           string                `json:"policy_digest"`
	Files                  int                   `json:"files"`
	Bytes                  int64                 `json:"bytes"`
	Capabilities           helper.Capabilities   `json:"capabilities"`
	Inspection             helper.RootInspection `json:"inspection"`
	ExecutionQualification string                `json:"execution_qualification"`
	Digest                 string                `json:"digest"`
}

type ExecuteApproval struct {
	Confirmed     bool
	Quiescent     bool
	PlanDigest    string
	ProfileDigest string
	Source        payload.ExportApproval
	inspection    *payload.Retained
}

type Result struct {
	Contract    string                        `json:"contract"`
	Disposition string                        `json:"disposition"`
	OperationID string                        `json:"operation_id"`
	AttemptID   string                        `json:"attempt_id"`
	Receive     string                        `json:"receive"`
	Sender      string                        `json:"sender"`
	HalfClose   string                        `json:"half_close"`
	Reply       string                        `json:"reply"`
	Process     helper.ProcessExit            `json:"process"`
	Receipt     *destination.WorkspaceReceipt `json:"receipt,omitempty"`
}
