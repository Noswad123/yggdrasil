package collect

import (
	"errors"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/start"
)

const (
	ApplyPlanContract   = "ygg.handoff.apply-plan.v1"
	ApplyResultContract = "ygg.handoff.apply-result.v1"
	MaxApplyBytes       = 8 << 20
)

var (
	ErrApplyApproval      = errors.New("fresh exact apply consent and acknowledgments required")
	ErrApplyQualification = errors.New("native source-mutation qualification unavailable")
	ErrApplyExisting      = errors.New("operation apply fence exists; inspect without replay")
	ErrApplyMetadata      = errors.New("source security metadata or mode unsupported")
	ErrApplyJournal       = errors.New("apply intent or outcome recording unconfirmed")
	ErrApplyUnknown       = errors.New("source application incomplete or unknown; inspect without replay")
)

// ApplyInputs are current local selections. CollectResult is caller-observed
// recovery evidence, not current source truth or permission inferred from a marker.
type ApplyInputs struct {
	Profile                start.Profile
	OperationID, CaptureID string
	LocalReady             start.LocalResult
	Policy                 Policy
	RecoveryRoot           string
	CollectResult          Result
}

type RecoveryRef struct {
	Path     string `json:"path"`
	Identity string `json:"identity"`
}

type ApplyStep struct {
	Path   string        `json:"path"`
	Action string        `json:"action"`
	Before *handoff.File `json:"before"`
	After  *handoff.File `json:"after"`
}

// Bindings are sampled native preconditions, not transferable authority or CAS.
// Directories use stable authority/identity; leaf bindings include full state.
type ApplyBinding struct {
	Path        string `json:"path"`
	State       string `json:"state"`
	Identity    string `json:"identity"`
	Permissions uint32 `json:"permissions"`
	Group       uint32 `json:"group"`
}

type ApplyPlan struct {
	Contract               string              `json:"contract"`
	Version                int                 `json:"version"`
	Disposition            string              `json:"disposition"`
	OperationID            string              `json:"operation_id"`
	CaptureID              string              `json:"capture_id"`
	ProfileDigest          string              `json:"profile_digest"`
	PolicyDigest           string              `json:"policy_digest"`
	LocalReadyDigest       string              `json:"local_ready_digest"`
	CollectResultDigest    string              `json:"collect_result_digest"`
	Recovery               RecoveryRef         `json:"recovery"`
	Receipt                RecoveryReceipt     `json:"receipt"`
	Checkout               start.CheckoutProof `json:"checkout"`
	Source                 capture.RootRef     `json:"source"`
	Steps                  []ApplyStep         `json:"steps"`
	Bindings               []ApplyBinding      `json:"bindings"`
	Directories            []string            `json:"directories"`
	JournalDirectory       string              `json:"journal_directory"`
	ModePolicy             string              `json:"mode_policy"`
	ExecutionQualification string              `json:"execution_qualification"`
	Warnings               []string            `json:"warnings"`
	Digest                 string              `json:"digest"`
}

type ApplyApproval struct {
	Confirmed              bool
	AcknowledgedLocalReady bool
	AcknowledgedRecovery   bool
	Quiescent              bool
	PlanDigest             string
}

// A source-tree staging file or newly created directory is already an effect.
// Unknown effects are never made into not_attempted by automatic rollback.
type ApplyPathResult struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	State  string `json:"state"`
	Stage  string `json:"stage"`
}

type ApplyEvent struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Action string `json:"action"`
	State  string `json:"state"`
	Stage  string `json:"stage"`
}

type ApplyResult struct {
	Contract         string            `json:"contract"`
	Version          int               `json:"version"`
	Disposition      string            `json:"disposition"`
	OperationID      string            `json:"operation_id"`
	CaptureID        string            `json:"capture_id"`
	Source           string            `json:"source"`
	JournalDirectory string            `json:"journal_directory"`
	Recovery         RecoveryReceipt   `json:"recovery"`
	Paths            []ApplyPathResult `json:"paths"`
	Directories      []ApplyPathResult `json:"directories"`
}
