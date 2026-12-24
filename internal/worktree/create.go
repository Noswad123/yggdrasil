package worktree

import (
	"context"
	"strings"
	"time"

	"yggdrasil/internal/hookbridge"
)

// Validate the supplied resolved plan. The policy builder receives pinned values,
// never a request to generate another name, path or HEAD on apply.
func (e Engine) validateCreatePlan(ctx context.Context, req Request, view Snapshot, params CreateParams, hash string) error {
	if req.Plan == nil || req.Expected == nil {
		return ErrPlanChanged
	}
	p := *req.Plan
	d, err := planDigest(p)
	if err != nil || d != p.Digest || p.Version != Version || p.Action != "create" || p.OperationID != req.OperationID || p.OriginalIntentDigest != hash || p.RepoID != view.Repository.ID || p.SourceDir != view.Repository.SourceDir || p.InventoryRevision != view.Revision || req.Expected.RepoID != p.RepoID || req.Expected.InventoryRevision != p.InventoryRevision || req.Expected.PlanDigest != p.Digest {
		return ErrPlanChanged
	}
	branch := params.Branch
	if branch == "" {
		branch = "worktree/" + strings.ReplaceAll(req.OperationID, "-", "")
	}
	if params.BranchMode != "new" && params.BranchMode != "existing" || p.Branch != branch || p.BranchMode != params.BranchMode {
		return ErrPlanChanged
	}
	if params.Path != "" && params.WorktreeRoot != "" || params.BranchMode == "existing" && (params.Base != "" || params.Branch == "") {
		return ErrPlanChanged
	}
	base := params.Base
	if params.BranchMode == "existing" {
		base = "refs/heads/" + branch
	} else if base == "" {
		base = "HEAD"
	}
	commit, err := ResolveBase(ctx, view.Repository, base)
	if err != nil || commit != p.BaseCommit {
		return ErrPlanChanged
	}
	path, err := e.createPlacementPath(view, params, branch)
	if err != nil || !validPathInput(path) {
		return ErrPlanChanged
	}
	path, err = CanonicalPath(path)
	if err != nil || path != p.Path {
		return ErrPlanChanged
	}
	pinned := params
	pinned.Branch = p.Branch
	pinned.Path = p.Path
	pinned.WorktreeRoot = ""
	if pinned.BranchMode == "new" {
		pinned.Base = p.BaseCommit
	}
	check := e.createPreview(ctx, req, view, pinned)
	if check.Error != nil || check.Plan == nil {
		return ErrPlanChanged
	}
	check.Plan.OriginalIntentDigest = hash
	validatedDigest, err := planDigest(*check.Plan)
	if err != nil || validatedDigest != p.Digest {
		return ErrPlanChanged
	}
	return nil
}

// Fault seams are private code, never serialized callbacks.
type createHooks struct {
	beforeAcquire      func()
	beforeGit          func()
	beforeAttachment   func()
	configureOwner     func(*Owner)
	afterSettledCreate func() error
	afterRegistry      func() error
	run                func(context.Context, Repository, Plan) gitCreateResult
}

func createStateError(req Request, err error) Response {
	code, message := "state_blocked", "Cannot safely admit this lifecycle operation"
	switch err {
	case ErrPlanChanged:
		code, message = "plan_changed", "Reviewed plan is stale or inconsistent; preview again"
	case ErrOperationBusy:
		code, message = "operation_busy", "Pending ownership or Git evidence blocks execution"
	case ErrOperationConflict:
		code, message = "operation_conflict", "Original intent or operation identity conflicts"
	case ErrCapacityExceeded:
		code, message = "capacity_exceeded", "Reserved metadata capacity is unavailable"
	case ErrAttachmentUnavailable:
		code, message = "attachment_unavailable", "Existing or unsafe store requires a bounded consent-guarded attachment adapter"
	}
	return failure(req, code, message)
}

func createReceiptReply(req Request, record Receipt, historical bool, code string) Response {
	r := success(req)
	r.Receipt = &record
	r.Historical = historical
	r.Plan = &record.Plan
	r.Phases = &record.Phases
	id, epoch := record.OperationID, record.OwnerEpoch
	r.OperationID = &id
	r.OwnerEpoch = &epoch
	if record.Status == "applying" || record.Status == "uncertain" {
		r.Disposition = "unknown"
		if code == "" {
			code = "outcome_unknown"
		}
	} else if record.Status != "complete" || record.Phases.Git.State != "succeeded" || record.Phases.Attachment.State == "failed" || record.ErrorCode != "" {
		r.Disposition = "partial"
		if code == "" {
			code = record.ErrorCode
		}
		if code == "" {
			code = "operation_incomplete"
		}
	}
	if code != "" {
		r.Error = &Error{Code: code, Message: "Recorded lifecycle evidence is incomplete or requires explicit recovery; no automatic retry"}
	}
	return r
}

func lookupOriginal(ns Namespace, id, hash string) (Receipt, error) {
	file, err := readNamespaceReceipt(ns, id)
	if err != nil {
		return Receipt{}, err
	}
	r, err := decodeReceipt(ns, id, file)
	if err != nil {
		return Receipt{}, err
	}
	if r.IntentDigest != hash {
		return Receipt{}, ErrOperationConflict
	}
	return r, nil
}

// The public saved-plan adapter validates transport evidence before calling this
// storage-plan coordinator. Owned-group cleanup is cooperative, not universal
// descendant containment or a process sandbox.
func (e Engine) createReviewed(ctx context.Context, req Request) Response {
	return e.createReviewedWithHooks(ctx, req, createHooks{})
}

func (e Engine) createReviewedWithHooks(ctx context.Context, req Request, hooks createHooks) (reply Response) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	data, err := marshalState(req)
	if err != nil || len(data) > MaxRequestBytes {
		return failure(Request{}, "invalid_request", "Invalid bounded create request")
	}
	req, err = DecodeRequest(strings.NewReader(string(data)))
	if err != nil || req.Version != Version || req.Action != "create" || !req.Apply || !uuidPattern.MatchString(req.OperationID) || !validPathInput(req.SourceDir) {
		return failure(Request{}, "invalid_request", "Expected a reviewed internal create apply request")
	}
	var params CreateParams
	if strictJSON(req.Params, &params) != nil {
		return failure(req, "invalid_request", "Invalid create params")
	}
	e, err = e.normalizedRoots()
	if err != nil {
		return createStateError(req, err)
	}
	intent, hash, err := e.originalIntent(req, params)
	if err != nil {
		return createStateError(req, err)
	}
	if record, readErr := InspectOperation(ctx, e, req.SourceDir, req.OperationID); readErr == nil {
		if record.IntentDigest != hash {
			return createStateError(req, ErrOperationConflict)
		}
		if combinedCreate(record) {
			return e.combinedCreateReply(ctx, req, record, true, "")
		}
		return createReceiptReply(req, record, true, "")
	} else if readErr != ErrOperationNotFound {
		return createStateError(req, readErr)
	}
	if params.Presentation != nil {
		return failure(req, "action_unavailable", "Host execution is retired; retained operations are inspect-only")
	}
	if _, err := mutationEnvironment(); err != nil {
		return createStateError(req, err)
	}
	raw, err := Discover(ctx, req.SourceDir)
	if err != nil {
		return createStateError(req, ErrStateBlocked)
	}
	view, err := e.registryView(ctx, raw)
	if err != nil {
		return createStateError(req, err)
	}
	if err := e.validateCreatePlan(ctx, req, view, params, hash); err != nil {
		return createStateError(req, err)
	}
	if e.createAdmission != nil {
		if err := e.createAdmission(ctx, raw.Repository, *req.Plan); err != nil {
			return createStateError(req, err)
		}
	}
	approval, err := captureAttachmentApproval(ctx, e, raw.Repository)
	if err != nil {
		return createStateError(req, err)
	}
	defer approval.session.Close()
	encodedHook, err := approval.encodeContext(ctx, req, raw.Repository)
	if err != nil {
		return createStateError(req, err)
	}
	ctx = hookbridge.Carry(ctx, encodedHook)
	if hooks.beforeAcquire != nil {
		hooks.beforeAcquire()
	}
	var replay *Receipt
	var reviewedRaw string
	var hookFence *gitHookFence
	owner, err := acquireOwnerGuarded(ctx, e, req.SourceDir, true, secureIOHooks{}, func(roots Engine, fresh Snapshot, ns Namespace) error {
		registry := emptyRegistryView(fresh.Repository.ID)
		if ns.ID != "" {
			if record, lookupErr := lookupOriginal(ns, req.OperationID, hash); lookupErr == nil {
				replay = &record
				return nil
			} else if lookupErr != ErrOperationNotFound {
				return lookupErr
			}
			current, _, records, _, readErr := readRegistryScope(ns)
			if readErr != nil {
				return readErr
			}
			registry = current
			for _, record := range records {
				if params.Presentation != nil && record.OperationID == createPresentationID(req.OperationID) {
					return ErrOperationConflict
				}
				if record.PendingPhase == "git" && !leftoverRecovered(record) {
					return ErrOperationBusy
				}
			}
		}
		if _, err := mutationEnvironment(); err != nil {
			return err
		}
		if err := roots.validateCreatePlan(ctx, req, projectRegistry(fresh, registry), params, hash); err != nil {
			return err
		}
		if err := approval.check(ctx); err != nil {
			return err
		}
		hookFence, err = acquireGitHookFence(fresh.Repository)
		if err != nil {
			return err
		}
		if err := approval.check(ctx); err != nil {
			return err
		}
		reviewedRaw = fresh.Revision
		return nil
	})
	if err != nil {
		if hookFence != nil && hookFence.Close() != nil {
			return createStateError(req, ErrStateBlocked)
		}
		return createStateError(req, err)
	}
	gitMayContinue := false
	defer func() {
		if hookFence != nil && !gitMayContinue {
			if hookFence.Close() != nil {
				blockCreationOwner(owner)
			}
		}
		if owner.Close() != nil {
			if reply.Receipt != nil {
				reply.Disposition = "unknown"
				reply.Error = &Error{"state_blocked", "Ownership release is blocked; preserve checkout and metadata for explicit recovery"}
			} else {
				reply = createStateError(req, ErrStateBlocked)
			}
		}
	}()
	if replay != nil {
		return createReceiptReply(req, *replay, true, "")
	}
	if hooks.configureOwner != nil {
		hooks.configureOwner(owner)
	}
	registry := NewRegistry(owner)
	state, registryFile, err := registry.ensureObserved()
	if err != nil {
		return createStateError(req, err)
	}
	proposed, err := NewOperationID()
	if err != nil {
		return createStateError(req, ErrStateBlocked)
	}
	if err := registry.CanReserve(proposed); err != nil {
		return createStateError(req, err)
	}
	ledger := NewLedger(owner)
	prepared, err := ledger.prepareCreateWithBridge(intent, *req.Plan, state.ID, proposed, approval.consent, approval.bindingDigest())
	if err != nil {
		return createStateError(req, err)
	}
	if prepared.Historical {
		return createReceiptReply(req, prepared.Receipt, true, "")
	}
	ticket, pending, err := ledger.BeginPhase(req.OperationID, prepared.Receipt.Revision, "git")
	if err != nil {
		return createReceiptReply(req, prepared.Receipt, false, "state_blocked")
	}
	fence, err := captureCreateFence(owner, ticket, registryFile)
	if err != nil {
		return blockedCreationReply(req, owner, pending)
	}
	if hooks.beforeGit != nil {
		hooks.beforeGit()
	}
	fresh, guardErr := Discover(ctx, req.SourceDir)
	if guardErr == nil && fresh.Revision != reviewedRaw {
		guardErr = ErrPlanChanged
	}
	if guardErr == nil {
		guardErr = approval.check(ctx)
	}
	current, registryErr := registry.Snapshot()
	if guardErr == nil && (registryErr != nil || current.ID != state.ID || current.Revision != state.Revision) {
		guardErr = ErrStateBlocked
	}
	if guardErr == nil {
		// The only allowed metadata transition since the under-fence check is
		// this owner's own namespace/registry initialization and proposal.
		checked := projectRegistry(fresh, current)
		checked.Revision = req.Plan.InventoryRevision
		guardErr = e.validateCreatePlan(ctx, req, checked, params, hash)
	}
	if err := fence.admit(owner, func() error { return nil }); err != nil {
		return blockedCreationReply(req, owner, pending)
	}
	if hookFence == nil || hookFence.Check() != nil {
		return blockedCreationReply(req, owner, pending)
	}
	if guardErr != nil || ctx.Err() != nil {
		failed, saveErr := ledger.finishPhase(ticket, "failed", nil, "pre_execution_guard_changed")
		if saveErr != nil {
			return blockedCreationReply(req, owner, pending)
		}
		return createReceiptReply(req, failed, false, "pre_execution_guard_changed")
	}
	var result gitCreateResult
	gitMayContinue = true
	if hooks.run != nil {
		result = hooks.run(ctx, owner.Repository(), *req.Plan)
	} else {
		result = runCreateGitAdmitted(ctx, owner.Repository(), *req.Plan, func(start func() error) error {
			return fence.admit(owner, func() error {
				if hookFence.Check() != nil {
					owner.poisoned = true
					return ErrStateBlocked
				}
				var admissionErr error
				if e.createAdmission != nil {
					admissionErr = e.createAdmission(ctx, owner.Repository(), *req.Plan)
				}
				// Recheck hook and durable evidence after the policy callback,
				// including on refusal; it cannot relax the existing fence.
				if err := approval.check(ctx); err != nil {
					return err
				}
				if _, err := fence.checkLocked(owner); err != nil {
					return err
				}
				if hookFence.Check() != nil {
					owner.poisoned = true
					return ErrStateBlocked
				}
				if admissionErr != nil {
					return admissionErr
				}
				return start()
			})
		})
	}
	// One cancellation observation and direct-cleanup decision govern both the
	// management-fence release and stage admission. A later context cancellation
	// belongs to that later stage; it must not retroactively contradict this fact.
	if !result.CleanupSettled {
		result.Canceled = result.Canceled || ctx.Err() != nil
	}
	gitMayContinue = result.GroupUncertain || result.Started && !result.directCleanupKnown()
	if result.ScopeUncertain {
		return blockedCreationReply(req, owner, pending)
	}
	if !result.Started && !result.GroupUncertain {
		code := "git_not_started"
		if result.AdmissionRefused {
			code = "pre_execution_guard_changed"
		}
		failed, saveErr := ledger.finishPhase(ticket, "failed", nil, code)
		if saveErr != nil {
			return blockedCreationReply(req, owner, pending)
		}
		return createReceiptReply(req, failed, false, code)
	}
	if gitMayContinue {
		uncertain, saveErr := ledger.finishPhase(ticket, "unknown", nil, "git_cleanup_unconfirmed")
		if saveErr != nil {
			return blockedCreationReply(req, owner, pending)
		}
		return createReceiptReply(req, uncertain, false, "git_cleanup_unconfirmed")
	}
	observed, err := Discover(ctx, req.SourceDir)
	var checkout Checkout
	found := false
	if err == nil {
		for _, c := range observed.Checkouts {
			if c.Path == req.Plan.Path && c.Branch == req.Plan.Branch && c.Head == req.Plan.BaseCommit && c.Available && !c.Prunable {
				checkout = c
				found = true
			}
		}
	}
	if !found {
		uncertain, saveErr := ledger.finishPhase(ticket, "unknown", nil, "git_outcome_unknown")
		if saveErr != nil {
			return blockedCreationReply(req, owner, pending)
		}
		return createReceiptReply(req, uncertain, false, "git_outcome_unknown")
	}
	if result.ExitedOK {
		updatedTicket, settled, saveErr := ledger.recordSettledCreate(ctx, fence, result, checkout)
		if saveErr != nil {
			return blockedCreationReply(req, owner, pending)
		}
		ticket, pending = updatedTicket, settled
		if hooks.afterSettledCreate != nil {
			if err := hooks.afterSettledCreate(); err != nil {
				return createReceiptReply(req, pending, false, "coordinator_interrupted")
			}
		}
	}
	entry, registeredFile, err := registry.registerCreatedObserved(ctx, proposed, req.OperationID, checkout)
	if err != nil {
		return blockedCreationReply(req, owner, pending)
	}
	if hooks.afterRegistry != nil {
		if err := hooks.afterRegistry(); err != nil {
			return createReceiptReply(req, pending, false, "coordinator_interrupted")
		}
	}
	code := ""
	if !result.ExitedOK {
		code = "git_command_failed_after_registration"
	}
	completed, err := ledger.finishCreatedCheckout(ticket, entry, code)
	if err != nil {
		return blockedCreationReply(req, owner, pending)
	}
	gitReceiptFile := owner.lastPublication
	if code != "" {
		return createReceiptReply(req, completed, false, code)
	}
	if approval.check(ctx) != nil {
		blocked, err := ledger.recordAttachmentBlocked(req.OperationID, completed.Revision)
		if err != nil {
			return blockedCreationReply(req, owner, completed)
		}
		return createReceiptReply(req, blocked, false, "attachment_consent_changed")
	}
	if approval.consent.Initialized {
		return e.attachCreated(ctx, req, owner, ledger, approval, completed, gitReceiptFile, entry, registeredFile, checkout, hooks)
	}
	final, err := ledger.RecordAttachmentObservation(req.OperationID, completed.Revision, "unconfigured")
	if err != nil {
		return blockedCreationReply(req, owner, completed)
	}
	reply = createReceiptReply(req, final, false, "")
	id := entry.ID
	checkout.CheckoutID = &id
	reply.Checkout = &checkout
	return reply
}
