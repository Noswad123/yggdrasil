package worktree

import (
	"context"
	"errors"
	"time"

	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/store"
)

type attachmentApproval struct {
	session          *store.AttachmentSession
	consent          store.AttachmentConsent
	source, dataRoot string
	managed          store.ManagedHookBinding
	peer             hookExecutable
	repo             Repository
}

func attachmentStateError(err error) error {
	switch {
	case errors.Is(err, store.ErrAttachmentBusy):
		return ErrOperationBusy
	case errors.Is(err, store.ErrAttachmentLimit):
		return ErrCapacityExceeded
	case errors.Is(err, store.ErrAttachmentConsentChanged):
		return ErrPlanChanged
	default:
		return ErrAttachmentUnavailable
	}
}

func captureAttachmentApproval(ctx context.Context, e Engine, repo Repository) (*attachmentApproval, error) {
	if err := checkGitHookAvailability(repo); err != nil {
		return nil, err
	}
	session := store.NewAttachmentSession(ctx)
	binding, err := session.InspectManagedHook(repo.SourceDir, e.DataRoot)
	if err != nil {
		session.Close()
		return nil, attachmentStateError(err)
	}
	var peer hookExecutable
	if binding.Present {
		if binding.Version != 2 || requireDefaultNativeHooks(ctx, repo) != nil {
			session.Close()
			return nil, ErrAttachmentUnavailable
		}
		peer, err = qualifyHookExecutable(ctx, binding.Executable, repo.SourceDir)
		if err != nil {
			session.Close()
			return nil, ErrAttachmentUnavailable
		}
		if err := session.AllowManagedHook(repo.SourceDir, e.DataRoot, binding); err != nil {
			session.Close()
			return nil, attachmentStateError(err)
		}
	}
	consent, err := session.Capture(repo.SourceDir, e.DataRoot)
	if err != nil {
		session.Close()
		return nil, attachmentStateError(err)
	}
	commonID, err := PathIdentity(repo.CommonDir)
	if err != nil || store.ValidateConsentScope(consent, repo.CommonDir, e.DataRoot, commonID) != nil {
		session.Close()
		return nil, ErrAttachmentUnavailable
	}
	return &attachmentApproval{session: session, consent: consent, source: repo.SourceDir, dataRoot: e.DataRoot, managed: binding, peer: peer, repo: repo}, nil
}

func (a *attachmentApproval) check(ctx context.Context) error {
	if a.managed.Present {
		if requireDefaultNativeHooks(ctx, a.repo) != nil {
			return ErrAttachmentUnavailable
		}
		current, err := snapshotHookExecutable(ctx, a.managed.Executable)
		if err != nil || current != a.peer {
			return ErrAttachmentUnavailable
		}
	}
	return attachmentStateErrorOrNil(a.session.Validate(a.source, a.dataRoot, a.consent))
}

func (a *attachmentApproval) bindingDigest() string {
	if !a.managed.Present {
		return ""
	}
	metadata, err := marshalState(a.managed)
	if err != nil {
		return ""
	}
	peer, err := marshalState(a.peer)
	if err != nil {
		return ""
	}
	return digest(string(metadata), string(peer))
}

func (a *attachmentApproval) encodeContext(ctx context.Context, req Request, repo Repository) (string, error) {
	if req.Plan == nil {
		return "", ErrPlanChanged
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return "", ErrStateBlocked
	}
	nonce, err := NewOperationID()
	if err != nil {
		return "", ErrStateBlocked
	}
	consent, err := marshalState(a.consent)
	if err != nil {
		return "", ErrStateBlocked
	}
	encoded, err := hookbridge.Encode(hookbridge.Context{Version: hookbridge.Version, Mode: hookbridge.Mode,
		CommonDir: repo.CommonDir, CommonIdentity: a.consent.CommonIdentity, DataRoot: a.dataRoot, Target: req.Plan.Path,
		BaseCommit: req.Plan.BaseCommit, OperationID: req.OperationID, Nonce: nonce, DeadlineUnixMS: deadline.UnixMilli(), Consent: consent}, time.Now())
	if err != nil {
		return "", ErrAttachmentUnavailable
	}
	return encoded, nil
}

func attachmentStateErrorOrNil(err error) error {
	if err == nil {
		return nil
	}
	return attachmentStateError(err)
}

// Effect observations, not private contents. Release health is independent of
// whether source links/excludes changed before an error.
type AttachmentEffects struct {
	Changed        bool `json:"changed"`
	LinksCreated   int  `json:"links_created"`
	ReleaseHealthy bool `json:"release_healthy"`
}

func attachmentCode(err error) string {
	switch {
	case errors.Is(err, store.ErrAttachmentConsentChanged):
		return "attachment_consent_changed"
	case errors.Is(err, store.ErrAttachmentLimit):
		return "attachment_limit"
	case errors.Is(err, store.ErrAttachmentBusy):
		return "attachment_busy"
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return "attachment_interrupted"
	default:
		return "attachment_blocked"
	}
}

func qualifyAttachmentTarget(ctx context.Context, source string, entry CheckoutRegistration) error {
	raw, err := Discover(ctx, source)
	if err != nil {
		return store.ErrAttachmentBlocked
	}
	for _, current := range raw.Checkouts {
		if current.Path == entry.Path && current.CheckoutRef == entry.CheckoutRef && current.Available && !current.Prunable && current.Branch == entry.Branch && current.Head == entry.Head {
			return nil
		}
	}
	return store.ErrAttachmentConsentChanged
}

func (e Engine) attachCreated(ctx context.Context, req Request, owner *Owner, ledger *Ledger, approval *attachmentApproval, gitReceipt Receipt, gitReceiptFile StateFile, entry CheckoutRegistration, registryFile StateFile, checkout Checkout, hooks createHooks) Response {
	if hooks.beforeAttachment != nil {
		hooks.beforeAttachment()
	}
	if err := owner.withOwner(func() error {
		current, err := owner.readReceiptFile(req.OperationID)
		if err != nil || !sameStateFile(current, gitReceiptFile) {
			owner.poisoned = true
			return ErrStateBlocked
		}
		return nil
	}); err != nil {
		return blockedCreationReply(req, owner, gitReceipt)
	}
	reject := func(code string) Response {
		record, err := ledger.recordAttachmentRejected(req.OperationID, gitReceipt.Revision, code)
		if err != nil {
			return blockedCreationReply(req, owner, gitReceipt)
		}
		return createReceiptReply(req, record, false, code)
	}
	if qualifyAttachmentTarget(ctx, req.SourceDir, entry) != nil {
		return reject("attachment_target_changed")
	}
	if err := approval.session.Validate(entry.Path, approval.dataRoot, approval.consent); err != nil {
		return reject(attachmentCode(err))
	}
	ticket, pending, err := ledger.beginPhaseObserved(req.OperationID, gitReceipt.Revision, "attachment", &gitReceiptFile)
	if err != nil {
		return blockedCreationReply(req, owner, gitReceipt)
	}
	fence, err := captureCreateFence(owner, ticket, registryFile)
	if err != nil {
		return blockedCreationReply(req, owner, pending)
	}
	var result store.AttachmentResult
	var attachErr, scopeErr error
	called := false
	wrappedErr := fence.admit(owner, func() error {
		called = true
		if err := qualifyAttachmentTarget(ctx, req.SourceDir, entry); err != nil {
			result = store.AttachmentResult{Outcome: "failed", ReleaseHealthy: true}
			attachErr = err
			return err
		}
		// Synchronous interval: owner mutex/common fence -> session -> short
		// private-store leases. Store code never calls back into lifecycle state.
		result, attachErr = approval.session.Attach(entry.Path, approval.dataRoot, approval.consent)
		_, scopeErr = fence.checkLocked(owner)
		if scopeErr != nil {
			return scopeErr
		}
		return attachErr
	})
	if !called || scopeErr != nil || wrappedErr != nil && !errors.Is(wrappedErr, attachErr) {
		return blockedCreationReply(req, owner, pending)
	}
	effects := AttachmentEffects{Changed: result.Changed, LinksCreated: result.LinksCreated, ReleaseHealthy: result.ReleaseHealthy}
	outcome, code := "succeeded", ""
	if attachErr != nil {
		code = attachmentCode(attachErr)
		outcome = "failed"
	}
	if result.Outcome == "unknown" || !result.ReleaseHealthy {
		outcome = "unknown"
		if code == "" {
			code = "attachment_blocked"
		}
	}
	if result.Outcome == "already_attached" && attachErr == nil {
		outcome = "already_attached"
	}
	if result.Outcome != "succeeded" && result.Outcome != "already_attached" && attachErr == nil && outcome != "unknown" {
		outcome = "unknown"
		code = "attachment_blocked"
	}
	final, err := ledger.finishAttachment(ticket, outcome, effects, code)
	if err != nil {
		return blockedCreationReply(req, owner, pending)
	}
	if !result.ReleaseHealthy {
		return blockedCreationReply(req, owner, final)
	}
	reply := createReceiptReply(req, final, false, code)
	if reply.Disposition == "succeeded" {
		id := entry.ID
		checkout.CheckoutID = &id
		reply.Checkout = &checkout
	}
	return reply
}
