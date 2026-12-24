package worktree

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type Engine struct {
	StateRoot       string
	DataRoot        string
	createAdmission func(context.Context, Repository, Plan) error
}

// WithCreateAdmission returns a copy with an additional fresh-create policy check.
// The check must be bounded, synchronous, metadata-only, and safe to repeat. It
// runs before lifecycle effects where possible and again under the existing
// admission fence immediately before native start. It receives no launch or lock
// capability; the final check must tolerate the lifecycle-owned hook lock.
// A nil check retains ordinary create behavior. Historical replays skip it.
func (e Engine) WithCreateAdmission(check func(context.Context, Repository, Plan) error) Engine {
	e.createAdmission = check
	return e
}

type pageCursor struct {
	Version  int    `json:"version"`
	Revision string `json:"revision"`
	Offset   int    `json:"offset"`
}

func capabilities() Capabilities {
	return Capabilities{
		Actions:        []string{"capabilities", "list", "open", "create", "remove", "operation.inspect", "operation.retry", "operation.reconcile"},
		PreviewActions: []string{"create", "remove", "operation.retry", "operation.reconcile"}, ApplyActions: []string{"create", "remove", "operation.retry", "operation.reconcile"},
		PresentationAdapters: []string{}, Platforms: []string{"linux", "darwin"},
		Limits: map[string]int{"request_bytes": MaxRequestBytes, "response_bytes": MaxResponseBytes,
			"path_bytes": MaxPathBytes, "page_size": MaxPageSize, "inventory_bytes": maxInventoryBytes,
			"inventory_entries": maxInventoryEntries, "read_budget_ms": 10000, "mutation_budget_ms": 120000,
			"child_stdout_bytes": 64 << 10, "child_stderr_bytes": 64 << 10, "termination_grace_ms": int(createTerminationGrace / time.Millisecond),
			"correlation_bytes": 128, "opaque_reference_bytes": 256, "active_records": MaxActiveRecords, "active_metadata_bytes": MaxActiveMetadata,
			"receipt_records": MaxReceiptRecords, "receipt_bytes": MaxReceiptBytes, "lifecycle_metadata_bytes": MaxLifecycleMetadata,
			"registry_bytes": MaxRegistryBytes, "registry_entries": MaxRegistryEntries, "preferences_bytes": maxPlacementPreferencesBytes,
			"ui_preferences_bytes": MaxUIPreferencesBytes,
			"reconciliation_bytes": maxReconciliationBytes, "host_result_bytes": maxHostResultBytes, "host_recovery_bytes": maxHostRecoveryBytes},
		Checkpoint: "reviewed_public_workflow",
	}
}

// Handle validates the closed transport before dispatching reads or reviewed effects.
func (e Engine) Handle(ctx context.Context, req Request) (reply Response) {
	defer func() {
		// Inspection is safe even when an effect outcome is unknown. Do not
		// infer that retry, closure or cleanup is authorized by an error code.
		if reply.Receipt != nil {
			id := reply.Receipt.OperationID
			if reply.OperationID != nil {
				id = *reply.OperationID
			}
			reply.NextActions = []NextAction{{Action: "operation.inspect", OperationID: id}}
		}
	}()
	if !validToken(req.RequestID, 128) || !validToken(req.Action, 128) || (req.SourceDir != "" && !validPathInput(req.SourceDir)) {
		return failure(Request{}, "invalid_request", "Invalid typed request identity or source")
	}
	encoded, err := json.Marshal(req)
	if err != nil || len(encoded) > MaxRequestBytes {
		return failure(req, "invalid_request", "Invalid bounded request")
	}
	validated, err := DecodeRequest(strings.NewReader(string(encoded)))
	if err != nil {
		return failure(Request{RequestID: req.RequestID}, "invalid_request", "Invalid closed request envelope")
	}
	req = validated
	if req.Version != Version {
		return failure(req, "unsupported_version", "Unsupported lifecycle version")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return failure(req, "unsupported_platform", "Lifecycle supports Linux and macOS only")
	}
	var list ListParams
	var open OpenParams
	var create CreateParams
	var remove RemoveParams
	var inspect InspectParams
	switch req.Action {
	case "capabilities":
		var empty struct{}
		if strictJSON(req.Params, &empty) != nil || req.Apply || req.OperationID != "" || req.AttemptID != "" || req.Plan != nil || req.Expected != nil {
			return failure(req, "invalid_request", "Capabilities requires empty params and no mutation fields")
		}
		r := success(req)
		c := capabilities()
		r.Capabilities = &c
		return r
	case "list":
		err = strictJSON(req.Params, &list)
	case "open":
		err = strictJSON(req.Params, &open)
	case "create":
		err = strictJSON(req.Params, &create)
	case "remove":
		err = strictJSON(req.Params, &remove)
	case "operation.inspect":
		err = strictJSON(req.Params, &inspect)
		if err == nil && !uuidPattern.MatchString(inspect.OperationID) {
			return failure(req, "invalid_request", "Inspection requires a canonical operation UUID")
		}
	case "operation.retry":
		var p RetryParams
		err = strictJSON(req.Params, &p)
	case "operation.reconcile":
		var p ReconcileParams
		err = strictJSON(req.Params, &p)
	default:
		return failure(req, "action_unavailable", "Action is not available at this implementation checkpoint")
	}
	if err != nil {
		return failure(req, "invalid_request", "Invalid closed action params")
	}
	if req.Action == "create" || req.Action == "remove" || req.Action == "operation.retry" || req.Action == "operation.reconcile" || req.Action == "open" && open.Presentation != nil {
		return e.publicWorkflow(ctx, req)
	}
	if req.Action == "list" || req.Action == "open" || req.Action == "operation.inspect" {
		if req.Apply || req.OperationID != "" || req.AttemptID != "" || req.Plan != nil || req.Expected != nil {
			return failure(req, "invalid_request", "Read actions accept no mutation fields")
		}
	}
	if !validPathInput(req.SourceDir) {
		return failure(req, "invalid_request", "Source must be a bounded absolute path")
	}
	e, err = e.normalizedRoots()
	if err != nil {
		return failure(req, "state_blocked", "Storage roots must be safe distinct absolute paths")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snapshot, err := Discover(ctx, req.SourceDir)
	if err != nil {
		return failure(req, "inventory_unavailable", "Cannot obtain safe bounded checkout inventory")
	}
	if req.Action == "operation.inspect" {
		record, err := InspectOperation(ctx, e, req.SourceDir, inspect.OperationID)
		if err == nil && (record.HostedOpen != nil || combinedCreate(record) || record.Intent.Action == registerExistingAction) {
			record, err = e.readHistoricalOperation(ctx, req.SourceDir, inspect.OperationID)
		}
		if err != nil {
			code := "state_blocked"
			message := "Cannot obtain a safe historical receipt observation"
			if errors.Is(err, ErrOperationBusy) {
				code = "operation_busy"
				message = "Lifecycle ownership is busy; no outcome is inferred"
			}
			if errors.Is(err, ErrOperationNotFound) {
				code = "operation_not_found"
				message = "No receipt observed; this does not prove no external effects"
			}
			return failure(req, code, message)
		}
		r := success(req)
		r.Repository = &snapshot.Repository
		r.Receipt = &record
		r.Historical = true
		if combinedCreate(record) {
			r = e.combinedCreateReply(ctx, req, record, true, "")
			r.Repository = &snapshot.Repository
		}
		if record.Intent.Action == registerExistingAction {
			inspection := req
			inspection.OperationID = record.OperationID
			r = e.registrationOpenReply(ctx, inspection, record, true, nil)
			r.Repository = &snapshot.Repository
		}
		return r
	}
	snapshot, err = e.registryView(ctx, snapshot)
	if err != nil {
		code := "state_blocked"
		if errors.Is(err, ErrOperationBusy) {
			code = "operation_busy"
		}
		return failure(req, code, "Cannot obtain a qualified registry inventory; no state was replaced")
	}
	switch req.Action {
	case "list":
		return pageResult(req, snapshot, list)
	case "open":
		checkout, code := selectCheckout(snapshot, open.CheckoutID, open.Path, open.Branch)
		if code != "" {
			return failure(req, code, "Cannot resolve one available exact checkout")
		}
		r := success(req)
		r.Repository = &snapshot.Repository
		r.Checkout = &checkout
		return r
	}
	return failure(req, "action_unavailable", "Unavailable action")
}

func (e Engine) normalizedRoots() (Engine, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return e, errors.New("home unavailable")
	}
	if e.StateRoot == "" {
		state := os.Getenv("XDG_STATE_HOME")
		if state == "" {
			state = filepath.Join(home, ".local", "state")
		}
		e.StateRoot = filepath.Join(state, "yggdrasil", "worktrees")
	}
	if e.DataRoot == "" {
		data := os.Getenv("XDG_DATA_HOME")
		if data == "" {
			data = filepath.Join(home, ".local", "share")
		}
		e.DataRoot = filepath.Join(data, "yggdrasil", "repos")
	}
	for _, root := range []*string{&e.StateRoot, &e.DataRoot} {
		if !validPathInput(*root) {
			return e, errors.New("invalid root")
		}
		*root, err = CanonicalPath(*root)
		if err != nil {
			return e, err
		}
	}
	if overlapsPath(e.StateRoot, e.DataRoot) {
		return e, errors.New("overlapping storage roots")
	}
	return e, nil
}

func overlapsPath(a, b string) bool {
	within := func(p, root string) bool {
		r, err := filepath.Rel(root, p)
		return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}
	return within(a, b) || within(b, a)
}

func pageResult(req Request, s Snapshot, params ListParams) Response {
	limit := params.Limit
	if limit == 0 {
		limit = MaxPageSize
	}
	if limit < 1 || limit > MaxPageSize {
		return failure(req, "invalid_request", "Invalid inventory page size")
	}
	offset := 0
	if params.Cursor != "" {
		if len(params.Cursor) > 512 {
			return failure(req, "invalid_request", "Invalid bounded cursor")
		}
		b, err := base64.RawURLEncoding.DecodeString(params.Cursor)
		var cursor pageCursor
		if err != nil || strictJSON(b, &cursor) != nil || cursor.Version != Version || cursor.Offset < 0 {
			return failure(req, "invalid_request", "Invalid inventory cursor")
		}
		if cursor.Revision != s.Revision {
			return failure(req, "stale_revision", "Inventory changed; begin a new listing")
		}
		if cursor.Offset >= len(s.Checkouts) {
			return failure(req, "invalid_request", "Invalid inventory cursor position")
		}
		offset = cursor.Offset
	}
	r := success(req)
	r.Repository = &s.Repository
	page := Page{Items: []Checkout{}, Total: len(s.Checkouts), Revision: s.Revision}
	r.Page = &page
	for offset < len(s.Checkouts) && len(page.Items) < limit {
		page.Items = append(page.Items, s.Checkouts[offset])
		// Leave bounded space for the continuation and full envelope, not just rows.
		b, err := json.Marshal(r)
		if err != nil || len(b) > MaxResponseBytes-2048 {
			page.Items = page.Items[:len(page.Items)-1]
			if len(page.Items) == 0 {
				return failure(req, "capacity_exceeded", "An inventory entry exceeds the response budget")
			}
			break
		}
		offset++
	}
	if offset < len(s.Checkouts) {
		b, _ := json.Marshal(pageCursor{Version, s.Revision, offset})
		page.NextCursor = base64.RawURLEncoding.EncodeToString(b)
	}
	return r
}

func selectCheckout(s Snapshot, id, path, branch string) (Checkout, string) {
	count := 0
	for _, value := range []string{id, path, branch} {
		if value != "" {
			count++
		}
	}
	if count != 1 {
		return Checkout{}, "invalid_request"
	}
	if id != "" && !uuidPattern.MatchString(id) {
		return Checkout{}, "invalid_request"
	}
	if path != "" {
		if !validPathInput(path) {
			return Checkout{}, "invalid_request"
		}
		var err error
		path, err = CanonicalPath(path)
		if err != nil {
			return Checkout{}, "identity_mismatch"
		}
	}
	if branch != "" && (len(branch) > MaxPathBytes || !branchSyntax(branch)) {
		return Checkout{}, "invalid_request"
	}
	var selected Checkout
	matches := 0
	for _, c := range s.Checkouts {
		if (path != "" && c.Path == path) || (branch != "" && c.Branch == branch) || (id != "" && c.CheckoutID != nil && *c.CheckoutID == id) {
			selected = c
			matches++
		}
	}
	if matches > 1 {
		return Checkout{}, "ambiguous_checkout"
	}
	if matches != 1 || !selected.Available || selected.Bare || selected.Prunable || selected.CheckoutRef == "" {
		return Checkout{}, "identity_mismatch"
	}
	return selected, ""
}

func (e Engine) createPreview(ctx context.Context, req Request, s Snapshot, params CreateParams) Response {
	if params.Presentation != nil {
		return failure(req, "action_unavailable", "Host execution is retired; retained operations are inspect-only")
	}
	if params.BranchMode != "new" && params.BranchMode != "existing" {
		return failure(req, "invalid_request", "Create requires new or existing branch mode")
	}
	if (params.Path != "" && params.WorktreeRoot != "") || (params.BranchMode == "existing" && (params.Base != "" || params.Branch == "")) {
		return failure(req, "invalid_request", "Contradictory branch/path choices")
	}
	branch := params.Branch
	if branch == "" {
		branch = "worktree/" + strings.ReplaceAll(req.OperationID, "-", "")
	}
	if len(branch) > MaxPathBytes || ValidateBranch(ctx, s.Repository, branch) != nil {
		return failure(req, "invalid_request", "Invalid branch")
	}
	exists, err := BranchExists(ctx, s.Repository, branch)
	if err != nil {
		return failure(req, "inventory_unavailable", "Cannot inspect branch")
	}
	if (params.BranchMode == "new" && exists) || (params.BranchMode == "existing" && !exists) {
		return failure(req, "branch_conflict", "Selected branch mode conflicts with current repository")
	}
	if params.BranchMode == "existing" {
		for _, c := range s.Checkouts {
			if c.Branch == branch {
				return failure(req, "branch_conflict", "Existing branch is already registered to a checkout")
			}
		}
	} else {
		conflict, err := branchNamespaceConflict(ctx, s.Repository, branch)
		if err != nil {
			return failure(req, "inventory_unavailable", "Cannot inspect branch namespace")
		}
		if conflict {
			return failure(req, "branch_conflict", "Branch conflicts with existing reference namespace")
		}
	}
	base := params.Base
	if params.BranchMode == "existing" {
		base = "refs/heads/" + branch
	} else if base == "" {
		base = "HEAD"
	}
	if len(base) > MaxPathBytes || !validText(base) {
		return failure(req, "invalid_request", "Invalid base")
	}
	commit, err := ResolveBase(ctx, s.Repository, base)
	if err != nil {
		return failure(req, "invalid_request", "Cannot resolve base to a commit")
	}
	path, err := e.createPlacementPath(s, params, branch)
	if err != nil {
		if err == ErrStateBlocked {
			return createStateError(req, err)
		}
		return failure(req, "invalid_request", "Invalid worktree root")
	}
	if !validPathInput(path) {
		return failure(req, "invalid_request", "Target must be a bounded absolute path")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return failure(req, "path_conflict", "Target already exists or is inaccessible")
	}
	path, err = CanonicalPath(path)
	if err != nil {
		return failure(req, "identity_mismatch", "Unsafe target path")
	}
	for _, c := range s.Checkouts {
		if overlapsPath(path, c.Path) {
			return failure(req, "path_conflict", "Target overlaps an existing checkout")
		}
	}
	for _, root := range []string{s.Repository.CommonDir, e.DataRoot, e.StateRoot} {
		if root == "" {
			continue
		}
		if !validPathInput(root) {
			return failure(req, "invalid_request", "Invalid configured storage root")
		}
		canonical, err := CanonicalPath(root)
		if err != nil || overlapsPath(path, canonical) {
			return failure(req, "path_conflict", "Target overlaps protected storage")
		}
	}
	parent := filepath.Dir(path)
	for {
		info, err := os.Stat(parent)
		if err == nil {
			if !info.IsDir() {
				return failure(req, "path_conflict", "Target parent is not a directory")
			}
			break
		}
		if !os.IsNotExist(err) || parent == filepath.Dir(parent) {
			return failure(req, "identity_mismatch", "Cannot identify target parent")
		}
		parent = filepath.Dir(parent)
	}
	parentID, err := PathIdentity(parent)
	if err != nil {
		return failure(req, "identity_mismatch", "Cannot identify target parent")
	}
	_, intentHash, intentErr := e.originalIntent(req, params)
	if intentErr != nil {
		return failure(req, "invalid_request", "Cannot encode bounded original intent")
	}
	plan := Plan{Version: Version, Action: "create", OperationID: req.OperationID,
		OriginalIntentDigest: intentHash, RepoID: s.Repository.ID,
		SourceDir: s.Repository.SourceDir, InventoryRevision: s.Revision, Path: path, BranchMode: params.BranchMode,
		Branch: branch, BaseCommit: commit, ParentPath: parent, ParentIdentity: parentID,
		Warnings: []string{"Git may execute configured hooks/filters; this is not a sandbox", "Attachment consent is validated separately before Git", "Preview reserves nothing; apply revalidates this complete plan"}}
	return planResult(req, s, plan)
}

func branchSlug(branch string) string {
	var b strings.Builder
	separator := false
	for _, c := range strings.ToLower(branch) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if separator && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(c)
			separator = false
		} else {
			separator = true
		}
	}
	if b.Len() == 0 {
		return "worktree"
	}
	return b.String()
}

func (e Engine) removePreview(req Request, s Snapshot, params RemoveParams) Response {
	checkout, code := selectCheckout(s, params.CheckoutID, params.Path, "")
	if code != "" {
		return failure(req, code, "Cannot resolve removal target")
	}
	if checkout.Main || checkout.Locked || params.CheckoutRef != checkout.CheckoutRef {
		return failure(req, "identity_mismatch", "Main, locked or changed checkout cannot be removed")
	}
	if params.Mode != "operator_quiescent" || params.QuiescenceAck == nil || !params.QuiescenceAck.Confirmed || params.QuiescenceAck.CheckoutRef != checkout.CheckoutRef {
		return failure(req, "runtime_authority_required", "Removal preview requires a fresh target-bound operator quiescence acknowledgement")
	}
	_, intentHash, intentErr := e.originalIntent(req, params)
	if intentErr != nil {
		return failure(req, "invalid_request", "Cannot encode bounded original intent")
	}
	plan := Plan{Version: Version, Action: "remove", OperationID: req.OperationID,
		OriginalIntentDigest: intentHash, RepoID: s.Repository.ID,
		SourceDir: s.Repository.SourceDir, InventoryRevision: s.Revision, Path: checkout.Path, CheckoutRef: checkout.CheckoutRef,
		Force: params.Force, Mode: params.Mode, QuiescenceAck: params.QuiescenceAck,
		Warnings: []string{"Branches and canonical private targets must be preserved", "Dirty/private-link/runtime guards are not implemented or verified by this preview", "Operator confirmation does not prove process exclusion; apply is unavailable"}}
	return planResult(req, s, plan)
}

func planResult(req Request, s Snapshot, plan Plan) Response {
	hash, err := planDigest(plan)
	if err != nil {
		return failure(req, "invalid_request", "Cannot encode reviewed plan")
	}
	plan.Digest = hash
	r := success(req)
	r.Disposition = "preview"
	r.Repository = &s.Repository
	r.Plan = &plan
	id := req.OperationID
	r.OperationID = &id
	r.Phases = &Phases{Phase{"not_attempted"}, Phase{"not_attempted"}, Phase{"not_requested"}, Phase{"not_attempted"}}
	return r
}
