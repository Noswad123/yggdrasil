package start

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"unicode/utf8"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/strictjson"
	"yggdrasil/internal/worktree"
)

var readyDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ReadyInspection owns Retained; the caller must Close it, including when no send
// follows. Inspection is not source/export approval and never reads blob bytes.
type ReadyInspection struct {
	Plan     PreviewPlan
	Expected transfer.Expected
	Retained *payload.Retained
	Checkout CheckoutProof
}

// CheckoutProof is historical creation evidence, not a current checkout
// observation or write grant. Collect must revalidate this lifecycle incarnation.
type CheckoutProof struct {
	RepoID      string `json:"repo_id"`
	NamespaceID string `json:"namespace_id"`
	CheckoutID  string `json:"checkout_id"`
	CheckoutRef string `json:"checkout_ref"`
	Path        string `json:"path"`
	Branch      string `json:"branch"`
	BaseCommit  string `json:"base_commit"`
}

// DecodeLocalReady accepts only the successful saved CLI envelope, not a plain
// result. Its contents cannot establish the original command's exit/write status.
func DecodeLocalReady(reader io.Reader) (LocalResult, error) {
	if reader == nil {
		return LocalResult{}, ErrRequest
	}
	data, err := io.ReadAll(io.LimitReader(reader, MaxPreviewBytes+1))
	if err != nil || len(data) > MaxPreviewBytes {
		return LocalResult{}, ErrRequest
	}
	fields, err := readyObject(data)
	if err != nil || len(fields) != 7 || !readyNull(fields["plan"]) || !readyNull(fields["error"]) {
		return LocalResult{}, ErrRequest
	}
	delete(fields, "plan")
	delete(fields, "error")
	normalized, _ := json.Marshal(fields)
	var envelope struct {
		Contract    string      `json:"contract"`
		Version     int         `json:"version"`
		Disposition string      `json:"disposition"`
		Warning     string      `json:"warning"`
		Local       LocalResult `json:"local_start"`
	}
	if strictjson.Decode(normalized, &envelope) != nil || !profileEncodingMatches(normalized, envelope) ||
		envelope.Contract != "ygg.handoff.cli.v1" || envelope.Version != Version ||
		envelope.Disposition != "local_ready" || envelope.Warning == "" || !readySuccess(envelope.Local) {
		return LocalResult{}, ErrRequest
	}
	return envelope.Local, nil
}

func readySuccess(r LocalResult) bool {
	if r.RootCreation == nil {
		if r.OperationReservation != "" {
			return false
		}
	} else if r.OperationReservation != "created" || !readyRootReport(r.RootCreation) {
		return false
	}
	return r.Contract == "ygg.handoff.local-start.v1" && r.Disposition == "local_ready" &&
		operationID.MatchString(r.OperationID) && r.OperationPath != "" && r.WorktreePath != "" &&
		r.Git == "succeeded" && r.Payload == "succeeded" && !r.LifecycleHistorical &&
		r.LifecycleDisposition == "succeeded" && r.LifecycleErrorCode == "" && r.PayloadReceipt != nil &&
		r.PayloadReceipt.Contract == "ygg.handoff.payload.v1" && r.PayloadReceipt.OperationID == r.OperationID &&
		r.PayloadReceipt.Directory != "" && readyDigest.MatchString(r.PayloadReceipt.ManifestDigest) &&
		r.PayloadReceipt.Files > 0 && r.PayloadReceipt.Files <= handoff.MaxFiles &&
		r.PayloadReceipt.Bytes >= 0 && r.PayloadReceipt.Bytes <= handoff.MaxTotalBytes &&
		r.PayloadReceipt.Bytes <= int64(r.PayloadReceipt.Files)*handoff.MaxFileBytes
}

// readyRootReport checks success shape without inventing an unobserved plan.
func readyRootReport(r *RootCreationResult) bool {
	if r == nil || r.Contract != RootCreationResultContract || r.Created == nil || r.AttemptedPath != "" {
		return false
	}
	switch r.Disposition {
	case "existing_private":
		return len(r.Created) == 0
	case "created":
		if len(r.Created) == 0 || len(r.Created) > 16 {
			return false
		}
		for i, path := range r.Created {
			if _, err := rootPaths(path); err != nil || (i > 0 && filepath.Dir(path) != r.Created[i-1]) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func validateRetainedRootReport(plan PreviewPlan, reports ...*RootCreationResult) error {
	if len(reports) > 1 {
		return ErrRequest
	}
	var report *RootCreationResult
	if len(reports) == 1 {
		report = reports[0]
	}
	if plan.RootCreation == nil {
		if report != nil {
			return ErrStale
		}
		return nil
	}
	if !readyRootReport(report) || report.Validate(plan.RootCreation, true) != nil {
		return ErrStale
	}
	return nil
}

// ValidateLocalReady is pure: paths are derived exclusively from the current
// resolved profile and exact operation UUID, never from saved path assertions.
func ValidateLocalReady(p Profile, id string, r LocalResult) error {
	if p.Validate() != nil || !operationID.MatchString(id) || !readySuccess(r) || r.OperationID != id {
		return ErrRequest
	}
	op := filepath.Join(p.OperationRoot, id)
	if r.OperationPath != op || r.WorktreePath != filepath.Join(p.WorktreeParent, "handoff-"+id) ||
		r.PayloadReceipt.Directory != filepath.Join(op, "payload") || r.PayloadReceipt.Files != len(p.Policy.Paths) {
		return ErrStale
	}
	if report := r.RootCreation; report != nil && report.Disposition == "created" && report.Created[len(report.Created)-1] != p.OperationRoot {
		return ErrStale
	}
	return nil
}

// OpenLocalReady requires a trusted LOCAL assertion that the saved envelope was
// observed with nil error and zero exit status. Disk markers/configuration never
// supply that assertion or grant source export consent. Stable cooperating writers
// and ancestors are required; this is not a hostile-same-user writer sandbox.
func OpenLocalReady(ctx context.Context, p Profile, operationID string, acknowledged LocalResult, acknowledge bool) (*ReadyInspection, error) {
	if !acknowledge {
		return nil, ErrApproval
	}
	if ctx == nil || ctx.Err() != nil {
		return nil, ErrRequest
	}
	if err := ValidateLocalReady(p, operationID, acknowledged); err != nil {
		return nil, err
	}
	// Own the small caller-controlled values before crossing the I/O boundary.
	p.Policy.Paths = append([]string{}, p.Policy.Paths...)
	p.Policy.Excluded = append([]string{}, p.Policy.Excluded...)
	receipt := *acknowledged.PayloadReceipt
	var report *RootCreationResult
	if acknowledged.RootCreation != nil {
		owned := *acknowledged.RootCreation
		owned.Created = append([]string{}, owned.Created...)
		report = &owned
	}
	return openLocalReady(ctx, p, operationID, receipt, report)
}

func readyNull(raw []byte) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

// Split only the top object so specific legacy nullable slots can be removed
// before strict decoding. Validate the original key spelling before remarshal:
// encoding/json would otherwise silently repair malformed surrogate escapes.
func readyObject(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) || len(data) > MaxPreviewBytes {
		return nil, ErrRequest
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, ErrRequest
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		begin := d.InputOffset()
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil, ErrRequest
		}
		spelling := bytes.TrimSpace(data[begin:d.InputOffset()])
		spelling = bytes.TrimSpace(bytes.TrimPrefix(spelling, []byte(",")))
		var checked string
		if strictjson.Decode(spelling, &checked) != nil || checked != key {
			return nil, ErrRequest
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil, ErrRequest
		}
		fields[key] = raw
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return nil, ErrRequest
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrRequest
	}
	return fields, nil
}

func readyComplete(data []byte, out any) error {
	if strictjson.Decode(data, out) != nil || !profileEncodingMatches(data, out) {
		return ErrLocalUnknown
	}
	return nil
}

func readyHash(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Lifecycle's digest helper hashes JSON of its variadic string arguments, not
// the object JSON directly. Preserve that existing on-disk digest convention.
func readyLifecycleHash(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return readyHash([]string{string(data)})
}

func readyPlan(p Profile, id string, data []byte) (PreviewPlan, transfer.Expected, error) {
	var intent struct {
		Contract    string          `json:"contract"`
		Plan        json.RawMessage `json:"plan"`
		Workspace   string          `json:"workspace_id"`
		Incarnation string          `json:"incarnation"`
	}
	if readyComplete(data, &intent) != nil || intent.Contract != "ygg.handoff.local-intent.v1" ||
		!operationID.MatchString(intent.Workspace) || !operationID.MatchString(intent.Incarnation) {
		return PreviewPlan{}, transfer.Expected{}, ErrLocalUnknown
	}
	plan, err := DecodePreview(bytes.NewReader(intent.Plan))
	profileHash, _ := p.Digest()
	policyHash, _ := p.PolicyDigest()
	if err != nil || !profileEncodingMatches(intent.Plan, plan) || plan.OperationID != id || plan.ProfileID != p.ID || plan.ProfileRevision != p.Revision ||
		plan.ProfileDigest != profileHash || plan.PolicyDigest != policyHash || plan.Remote != p.Remote ||
		plan.OperationRoot != p.OperationRoot || plan.Source.SourceDir != p.SourceDir ||
		plan.Worktree.Path != filepath.Join(p.WorktreeParent, "handoff-"+id) || plan.Worktree.BranchMode != "new" ||
		len(plan.Files) != len(p.Policy.Paths) {
		return PreviewPlan{}, transfer.Expected{}, ErrStale
	}
	var total int64
	for i, file := range plan.Files {
		if file.Path != p.Policy.Paths[i] || file.Size < 0 || file.Size > handoff.MaxFileBytes ||
			(file.GitMode != "100644" && file.GitMode != "100755") || !objectID.MatchString(file.BlobOID) {
			return PreviewPlan{}, transfer.Expected{}, ErrStale
		}
		total += file.Size
		if total > handoff.MaxTotalBytes {
			return PreviewPlan{}, transfer.Expected{}, ErrStale
		}
	}
	if readyHash(plan.Files) != plan.Source.TreeDigest {
		return PreviewPlan{}, transfer.Expected{}, ErrStale
	}
	return plan, transfer.Expected{OperationID: id, WorkspaceID: intent.Workspace, Incarnation: intent.Incarnation, PolicyDigest: policyHash}, nil
}

func readyCreate(data []byte, p Profile, plan PreviewPlan) error {
	fields, err := readyObject(data)
	if err != nil {
		return ErrLocalUnknown
	}
	// The current Response writer always emits these three correlation slots.
	// Only they may be null; error and historical use canonical omitempty.
	for _, key := range []string{"operation_id", "attempt_id", "owner_epoch"} {
		if fields[key] == nil {
			return ErrLocalUnknown
		}
		if readyNull(fields[key]) {
			delete(fields, key)
		}
	}
	normalized, _ := json.Marshal(fields)
	var response worktree.Response
	if strictjson.Decode(normalized, &response) != nil || !profileEncodingMatches(data, response) ||
		response.Contract != worktree.Contract || response.Version != worktree.Version ||
		response.RequestID != "handoff-local-"+plan.OperationID || response.OperationID == nil || *response.OperationID != plan.OperationID ||
		response.AttemptID != nil || response.Historical || response.Disposition != "succeeded" || response.Error != nil ||
		response.Receipt == nil || response.Plan == nil || response.Phases == nil || response.OwnerEpoch == nil ||
		response.Repository != nil || response.Capabilities != nil || response.Page != nil || response.Checkout == nil ||
		response.PresentationReceipt != nil || response.RecoveryOriginReceipt != nil || len(response.NextActions) != 1 ||
		response.NextActions[0] != (worktree.NextAction{Action: "operation.inspect", OperationID: plan.OperationID}) {
		return ErrLocalUnknown
	}
	r := response.Receipt
	phases := worktree.Phases{Git: worktree.Phase{State: "succeeded"}, Attachment: worktree.Phase{State: "unconfigured"},
		Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}
	// Public saved plans wrap an internal lifecycle plan with evidence. Apply
	// removes that wrapper and recomputes the internal digest before recording.
	internal := plan.Worktree
	internal.Evidence = nil
	internal.Digest = ""
	internal.Digest = readyLifecycleHash(internal)
	request, err := worktree.SavedPlanRequest(plan.Worktree, plan.OperationID, response.RequestID)
	if err != nil {
		return ErrLocalUnknown
	}
	intent := worktree.OriginalIntent{Action: "create", SourceDir: p.SourceDir, Params: request.Params, DataRoot: p.LifecycleDataRoot, StateRoot: p.LifecycleStateRoot}
	if r.Version != worktree.Version || r.OperationID != plan.OperationID || r.RepoID != plan.Source.RepoID ||
		r.Status != "complete" || r.Revision == 0 || r.NamespaceID == "" || !operationID.MatchString(r.OwnerEpoch) ||
		*response.OwnerEpoch != r.OwnerEpoch || !operationID.MatchString(r.WorkerEpoch) ||
		r.PendingPhase != "" || r.ErrorCode != "" || r.CheckoutID == "" || r.CheckoutRef == "" ||
		r.Phases != phases || *response.Phases != phases || !reflect.DeepEqual(r.Plan, internal) || !reflect.DeepEqual(*response.Plan, internal) ||
		!reflect.DeepEqual(r.Intent, intent) || r.IntentDigest != readyLifecycleHash(intent) || r.IntentDigest != internal.OriginalIntentDigest {
		return ErrLocalUnknown
	}
	// Successful unconfigured create includes the registered checkout observed
	// before attachment. Bind it to both the reviewed plan and complete receipt.
	checkout := response.Checkout
	if checkout.CheckoutID == nil || *checkout.CheckoutID != r.CheckoutID || checkout.CheckoutRef != r.CheckoutRef ||
		checkout.Path != internal.Path || checkout.Branch != internal.Branch || checkout.Head != internal.BaseCommit ||
		!checkout.Available || checkout.Main || checkout.Bare || checkout.Detached || checkout.Prunable {
		return ErrLocalUnknown
	}
	return nil
}

func readyCheckoutProof(data []byte, p Profile, plan PreviewPlan) (CheckoutProof, error) {
	// Only expose identities after the existing complete record validation. The
	// second typed decode cannot reinterpret unvalidated nulls or duplicate keys.
	if err := readyCreate(data, p, plan); err != nil {
		return CheckoutProof{}, err
	}
	var response worktree.Response
	if json.Unmarshal(data, &response) != nil || response.Receipt == nil {
		return CheckoutProof{}, ErrLocalUnknown
	}
	r := response.Receipt
	return CheckoutProof{RepoID: r.RepoID, NamespaceID: r.NamespaceID, CheckoutID: r.CheckoutID,
		CheckoutRef: r.CheckoutRef, Path: plan.Worktree.Path, Branch: plan.Worktree.Branch, BaseCommit: plan.Source.BaseCommit}, nil
}
