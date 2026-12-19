package worktree

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/strictjson"
)

const (
	Contract         = "ygg.worktree.v1"
	Version          = 1
	MaxRequestBytes  = 64 << 10
	MaxResponseBytes = 1 << 20
	MaxPathBytes     = 4096
	MaxPageSize      = 128
)

// Capabilities describe exposed implementation, not merely internal writers.
type Capabilities struct {
	Actions              []string       `json:"actions"`
	PreviewActions       []string       `json:"preview_actions"`
	ApplyActions         []string       `json:"apply_actions"`
	PresentationAdapters []string       `json:"presentation_adapters"`
	Platforms            []string       `json:"platforms"`
	Limits               map[string]int `json:"limits"`
	Checkpoint           string         `json:"checkpoint"`
}

type Request struct {
	Version     int             `json:"version"`
	RequestID   string          `json:"request_id"`
	Action      string          `json:"action"`
	SourceDir   string          `json:"source_dir,omitempty"`
	Params      json.RawMessage `json:"params"`
	OperationID string          `json:"operation_id,omitempty"`
	AttemptID   string          `json:"attempt_id,omitempty"`
	Apply       bool            `json:"apply,omitempty"`
	Plan        *Plan           `json:"plan,omitempty"`
	Expected    *Expected       `json:"expected,omitempty"`
}

type Expected struct {
	RepoID            string `json:"repo_id"`
	InventoryRevision string `json:"inventory_revision"`
	PlanDigest        string `json:"plan_digest"`
}

type ListParams struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type InspectParams struct {
	OperationID string `json:"operation_id"`
}

type OpenParams struct {
	CheckoutID   string              `json:"checkout_id,omitempty"`
	Path         string              `json:"path,omitempty"`
	Branch       string              `json:"branch,omitempty"`
	Presentation *PresentationParams `json:"presentation,omitempty"`
}

type PresentationParams struct {
	AdapterID              string `json:"adapter_id"`
	EndpointID             string `json:"endpoint_id"`
	HostInstance           string `json:"host_instance"`
	Mode                   string `json:"mode"`
	ReuseSourceOperationID string `json:"reuse_source_operation_id,omitempty"`
	ReadyRetryOperationID  string `json:"ready_retry_operation_id,omitempty"`
}

type RetryParams struct {
	Stage string `json:"stage"`
}
type ReconcileParams struct {
	Mode string `json:"mode"`
}

type CreateParams struct {
	BranchMode   string              `json:"branch_mode"`
	Branch       string              `json:"branch,omitempty"`
	Base         string              `json:"base,omitempty"`
	Path         string              `json:"path,omitempty"`
	WorktreeRoot string              `json:"worktree_root,omitempty"`
	Presentation *PresentationParams `json:"presentation,omitempty"`
}

type QuiescenceAck struct {
	CheckoutRef string `json:"checkout_ref"`
	Confirmed   bool   `json:"confirmed"`
}

type RemoveParams struct {
	OriginOperationID string         `json:"origin_operation_id,omitempty"`
	CheckoutID        string         `json:"checkout_id,omitempty"`
	Path              string         `json:"path,omitempty"`
	CheckoutRef       string         `json:"checkout_ref"`
	Force             bool           `json:"force,omitempty"`
	Mode              string         `json:"mode"`
	QuiescenceAck     *QuiescenceAck `json:"quiescence_ack,omitempty"`
}

// Plan is self-contained: a later writer must validate these observations, not
// regenerate a branch/path/HEAD from the digest. No plan reserves any resource.
type Plan struct {
	Version              int             `json:"version"`
	Action               string          `json:"action"`
	OperationID          string          `json:"operation_id"`
	OriginalIntentDigest string          `json:"original_intent_digest"`
	RepoID               string          `json:"repo_id"`
	SourceDir            string          `json:"source_dir"`
	InventoryRevision    string          `json:"inventory_revision"`
	Path                 string          `json:"path"`
	BranchMode           string          `json:"branch_mode,omitempty"`
	Branch               string          `json:"branch,omitempty"`
	BaseCommit           string          `json:"base_commit,omitempty"`
	CheckoutRef          string          `json:"checkout_ref,omitempty"`
	ParentPath           string          `json:"parent_path,omitempty"`
	ParentIdentity       string          `json:"parent_identity,omitempty"`
	Force                bool            `json:"force,omitempty"`
	Mode                 string          `json:"mode,omitempty"`
	QuiescenceAck        *QuiescenceAck  `json:"quiescence_ack,omitempty"`
	Warnings             []string        `json:"warnings"`
	Digest               string          `json:"digest"`
	Evidence             json.RawMessage `json:"evidence,omitempty"`
}

type Phase struct {
	State string `json:"state"`
}
type Phases struct {
	Git          Phase `json:"git"`
	Attachment   Phase `json:"attachment"`
	Setup        Phase `json:"setup"`
	Presentation Phase `json:"presentation"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Page struct {
	Items      []Checkout `json:"items"`
	Total      int        `json:"total"`
	Revision   string     `json:"revision"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// NextAction is a navigation hint, never effect authority. Mutating recovery
// still requires a fresh reviewed plan and explicit apply.
type NextAction struct {
	Action      string `json:"action"`
	OperationID string `json:"operation_id"`
}

type Response struct {
	Contract              string        `json:"contract"`
	Version               int           `json:"version"`
	RequestID             string        `json:"request_id"`
	OperationID           *string       `json:"operation_id"`
	AttemptID             *string       `json:"attempt_id"`
	OwnerEpoch            *string       `json:"owner_epoch"`
	Disposition           string        `json:"disposition"`
	Repository            *Repository   `json:"repository,omitempty"`
	Capabilities          *Capabilities `json:"capabilities,omitempty"`
	Page                  *Page         `json:"page,omitempty"`
	Checkout              *Checkout     `json:"checkout,omitempty"`
	Plan                  *Plan         `json:"plan,omitempty"`
	Phases                *Phases       `json:"phases,omitempty"`
	Receipt               *Receipt      `json:"receipt,omitempty"`
	PresentationReceipt   *Receipt      `json:"presentation_receipt,omitempty"`
	RecoveryOriginReceipt *Receipt      `json:"recovery_origin_receipt,omitempty"`
	Historical            bool          `json:"historical,omitempty"`
	Error                 *Error        `json:"error,omitempty"`
	NextActions           []NextAction  `json:"next_actions,omitempty"`
}

func failure(req Request, code, message string) Response {
	r := Response{Contract: Contract, Version: Version, RequestID: req.RequestID, Disposition: "refused", Error: &Error{code, message}}
	if req.OperationID != "" {
		id := req.OperationID
		r.OperationID = &id
	}
	if req.AttemptID != "" {
		id := req.AttemptID
		r.AttemptID = &id
	}
	return r
}

func success(req Request) Response {
	return Response{Contract: Contract, Version: Version, RequestID: req.RequestID, Disposition: "succeeded"}
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func NewOperationID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("cannot allocate operation identity")
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}

func validToken(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) })
}

func validPathInput(s string) bool {
	return s != "" && len(s) <= MaxPathBytes && validText(s) && filepath.IsAbs(s)
}

// encoding/json alone accepts duplicate keys, null scalar fields and invalid
// UTF-8. Reject them before decoding the closed typed envelopes/params.
func strictJSON(data []byte, out any) error {
	return strictjson.Decode(data, out)
}

func DecodeRequest(reader io.Reader) (Request, error) {
	var req Request
	b, err := io.ReadAll(io.LimitReader(reader, MaxRequestBytes+1))
	if err != nil || len(b) > MaxRequestBytes {
		return req, errors.New("request read/size limit failed")
	}
	if err := strictJSON(b, &req); err != nil {
		return Request{}, err
	}
	// Check raw guards too: typed decoding turns omitted evidence into zeros.
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil {
		return Request{}, errors.New("invalid request object")
	}
	if req.Plan != nil && completePublicJSON(fields["plan"], &Plan{}) != nil {
		return Request{}, errors.New("incomplete plan")
	}
	if req.Expected != nil && completePublicJSON(fields["expected"], &Expected{}) != nil {
		return Request{}, errors.New("incomplete expected guards")
	}
	if req.Version == 0 || !validToken(req.RequestID, 128) || !validToken(req.Action, 128) || len(req.Params) == 0 || bytes.TrimSpace(req.Params)[0] != '{' {
		return Request{}, errors.New("invalid version, request identity or params")
	}
	if req.SourceDir != "" && !validPathInput(req.SourceDir) {
		return Request{}, errors.New("source must be a bounded absolute path")
	}
	if req.OperationID != "" && !uuidPattern.MatchString(req.OperationID) {
		return Request{}, errors.New("invalid operation identity")
	}
	if req.AttemptID != "" && !uuidPattern.MatchString(req.AttemptID) {
		return Request{}, errors.New("invalid attempt identity")
	}
	if req.Plan != nil && len(req.Plan.Evidence) != 0 {
		if _, err := decodePublicEvidence(*req.Plan); err != nil {
			return Request{}, errors.New("invalid closed plan evidence")
		}
	}
	return req, nil
}

func EncodeResponse(writer io.Writer, result Response) error {
	b, err := json.Marshal(result)
	if err != nil || len(b)+1 > MaxResponseBytes {
		return errors.New("response size/encoding failed")
	}
	b = append(b, '\n')
	n, err := writer.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func ExitCode(result Response) int {
	if result.Error != nil && result.Error.Code == "invalid_request" {
		return 2
	}
	if result.Disposition == "succeeded" || result.Disposition == "preview" {
		return 0
	}
	return 1
}
