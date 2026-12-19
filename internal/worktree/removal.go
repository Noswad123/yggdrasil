package worktree

import (
	"context"
	"math"
	"os"
	"os/exec"
	"reflect"
	"time"

	"yggdrasil/internal/store"
)

type protectedRemovalResult struct {
	Receipt         *Receipt // Last confirmed publication, not a speculative ACK.
	Historical      bool
	ObservedGit     *gitCreateResult
	TargetAbsent    bool
	RegistryRetired bool
	OriginReceipt   *Receipt
}

type removalHooks struct {
	newSession     func(context.Context) removalGuardSession
	afterPrepared  func()
	beforeGit      func()
	afterGit       func()
	beforeRetire   func()
	afterRetire    func()
	afterTombstone func() error
	afterACK       func() error
	run            func(context.Context, Repository, Plan, func(func() error) error) gitCreateResult
}

func runRemovalGit(ctx context.Context, repo Repository, plan Plan, admit func(func() error) error) gitCreateResult {
	if ctx.Err() != nil {
		return gitCreateResult{Canceled: true}
	}
	env, err := mutationEnvironment()
	if err != nil {
		return gitCreateResult{}
	}
	args := []string{"-c", "core.bare=false", "--git-dir=" + repo.GitDir, "--work-tree=" + repo.SourceDir, "worktree", "remove"}
	if plan.Force {
		args = append(args, "--force")
	}
	args = append(args, "--", plan.Path)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = repo.SourceDir, env
	g, err := startProcessGroup(ctx, repo.SourceDir)
	if err != nil {
		return gitCreateResult{Canceled: ctx.Err() != nil, GroupUncertain: true, CleanupSettled: true}
	}
	return runCreateCommandInGroup(ctx, cmd, admit, nil, g)
}

func (l *Ledger) applyProtectedRemoval(ctx context.Context, review protectedRemovalReview, host removalHostChecker) (protectedRemovalResult, error) {
	return l.applyProtectedRemovalWithHooks(ctx, review, host, removalHooks{})
}

// Internal only. No automatic resume, branch deletion, recursive-delete fallback,
// lock breaking or runtime stop exists on this path.
func (l *Ledger) applyProtectedRemovalWithHooks(ctx context.Context, review protectedRemovalReview, host removalHostChecker, hooks removalHooks) (protectedRemovalResult, error) {
	var result protectedRemovalResult
	if l == nil || l.owner == nil {
		return result, ErrStateBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	canonical, intentHash, err := canonicalIntent(review.Intent)
	if err != nil || canonical.Action != "remove" || !uuidPattern.MatchString(review.Plan.OperationID) {
		return result, ErrOperationConflict
	}
	review.Intent = canonical
	err = l.owner.withOwner(func() error {
		existing, _, lookupErr := l.load(review.Plan.OperationID)
		if lookupErr == nil {
			if existing.Removal == nil || existing.IntentDigest != intentHash {
				return ErrOperationConflict
			}
			registry, _, _, _, err := readRegistryScope(l.owner.ns)
			if err != nil {
				return err
			}
			if _, err := readPrivateFile(l.owner.repo.CommonDir+string(os.PathSeparator)+managedHookLockName, 64); err != nil && err != ErrOperationNotFound {
				return err
			}
			result.Receipt, result.Historical = &existing, true
			if existing.Removal.SettledCreateDigest != "" {
				origin, _, err := l.load(existing.Removal.CreationOperationID)
				if err != nil {
					return err
				}
				result.OriginReceipt = &origin
			}
			for _, entry := range registry.Entries {
				if registry.ID == existing.Removal.RegistryID && entry.ID == existing.Removal.CheckoutID && entry.OperationID == existing.Removal.CreationOperationID && entry.Path == existing.Plan.Path && entry.CheckoutRef == existing.Plan.CheckoutRef {
					result.RegistryRetired = entry.Retired
				}
			}
			return nil // Before target/store/host/defaults/capacity. Never resume.
		}
		if lookupErr != ErrOperationNotFound {
			return lookupErr
		}
		if _, err := removalEvidenceFromReview(review); err != nil {
			return err
		}
		if _, err := mutationEnvironment(); err != nil {
			return err
		}
		var params RemoveParams
		if strictJSON(canonical.Params, &params) != nil {
			return ErrOperationConflict
		}
		factory := hooks.newSession
		if factory == nil {
			factory = func(ctx context.Context) removalGuardSession { return store.NewAttachmentSession(ctx) }
		}
		session := factory(ctx)
		if session == nil {
			return ErrStateBlocked
		}
		defer session.Close()
		freshReview, err := l.collectProtectedRemovalLocked(ctx, review.Plan.OperationID, params, host, session, false)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(freshReview, review) {
			return ErrPlanChanged
		}
		scope, err := readRemovalScope(l.owner, review.CreationOperationID, review.Plan.OperationID)
		if err != nil {
			return err
		}
		if scope.fullDigest != review.ScopeDigest {
			return ErrStaleReceipt
		}
		reg, err := decodeRegistry(l.owner.ns, scope.registryFile)
		if err != nil || reg.Revision == math.MaxUint64 {
			return ErrCapacityExceeded // Reserve the tombstone's revision before Git.
		}
		prepared, preparedFile, err := l.prepareRemovalLocked(review, scope.parent, host)
		if err != nil {
			return err
		}
		result.Receipt = &prepared
		if hooks.afterPrepared != nil {
			hooks.afterPrepared()
		}
		preparedScope, err := readRemovalScope(l.owner, review.CreationOperationID, prepared.OperationID)
		if err != nil || preparedScope.externalDigest != scope.externalDigest || !sameStateFile(preparedScope.attemptFile, preparedFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		if ctx.Err() != nil {
			return ErrStateBlocked // Prepared remains fenced and nonresumable.
		}
		ticket, pending, pendingFile, err := l.beginRemovalLocked(prepared, preparedFile)
		if err != nil {
			return err
		}
		result.Receipt = &pending
		pendingScope, err := readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
		if err != nil || pendingScope.externalDigest != scope.externalDigest || !sameStateFile(pendingScope.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		if hooks.beforeGit != nil {
			hooks.beforeGit()
		}
		var targetAdmin string
		var canonicalWitness string
		permitInstalled := false
		admit := func(start func() error) error {
			if ctx.Err() != nil || l.owner.validate() != nil {
				return ErrStateBlocked
			}
			current, err := readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
			if err != nil || current.fullDigest != pendingScope.fullDigest || !sameStateFile(current.attemptFile, pendingFile) {
				l.owner.poisoned = true
				return ErrStateBlocked
			}
			// Recheck all effect guards without resetting the attempt session.
			target, err := Discover(ctx, review.Plan.Path)
			if err != nil || target.Repository.SourceDir != review.Plan.Path || target.Repository.CommonDir != l.owner.ns.CommonDir {
				return ErrPlanChanged
			}
			found := false
			for _, c := range target.Checkouts {
				if c.Path == review.Plan.Path && c.CheckoutRef == review.Plan.CheckoutRef && c.Head == review.Plan.BaseCommit && c.Branch == review.Plan.Branch && c.Available && !c.Main && !c.Bare && !c.Prunable && !c.Locked {
					found = true
				}
			}
			if !found {
				return ErrPlanChanged
			}
			if review.SettledCreateDigest != "" {
				_, _, root, admin, err := qualifySettledCheckout(ctx, l.owner.repo, scope.parent.Plan, review.Plan.CheckoutRef)
				if err != nil || digest("settled-create-root", root) != scope.parent.SettledCreate.RootIdentityDigest || digest("settled-create-admin", admin) != scope.parent.SettledCreate.AdminIdentityDigest {
					return ErrPlanChanged
				}
			}
			protection, err := session.CheckProtectedRemoval(review.Plan.Path, scope.parent.Intent.DataRoot, *scope.parent.AttachmentConsent)
			if err != nil {
				return attachmentStateError(err)
			}
			loss, err := observeRemovalLoss(ctx, target.Repository, protection)
			if err != nil || loss != review.Loss || protection.Digest() != review.ProtectionDigest {
				return ErrPlanChanged
			}
			hostDigest, err := checkRemovalHost(ctx, host, removalHostRequest{OperationID: pending.OperationID, RepoID: l.owner.ns.RepoID, CheckoutID: review.CheckoutID, CheckoutRef: review.Plan.CheckoutRef})
			if err != nil || hostDigest != review.HostDigest {
				return ErrPlanChanged
			}
			current, err = readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
			if err != nil || current.fullDigest != pendingScope.fullDigest || !sameStateFile(current.attemptFile, pendingFile) {
				l.owner.poisoned = true
				return ErrStateBlocked
			}
			if err := l.owner.installRemovalAbsenceLocked(ticket, review.Plan.Path, review.TargetRootIdentity); err != nil {
				return err
			}
			permitInstalled = true
			targetAdmin = target.Repository.GitDir
			canonicalWitness = protection.CanonicalDigest()
			startErr := start()
			// Git may already have removed the root here. Only the exact missing
			// root is permitted; a replacement or other ancestor loss still fails.
			if l.owner.validate() != nil {
				l.owner.poisoned = true
				return ErrStateBlocked
			}
			return startErr
		}
		run := hooks.run
		if run == nil {
			run = runRemovalGit
		}
		observed := run(ctx, l.owner.repo, review.Plan, admit)
		result.ObservedGit = &observed
		if hooks.afterGit != nil {
			hooks.afterGit()
		}
		unknown := func(code string, poison bool) error {
			if l.owner.validate() != nil {
				l.owner.poisoned = true
				return ErrStateBlocked
			}
			final, err := l.finishRemovalLocked(ticket, pendingFile, "unknown", code)
			if err == nil {
				result.Receipt = &final
			}
			if poison {
				l.owner.poisoned = true
				return ErrStateBlocked
			}
			return err
		}
		if observed.ScopeUncertain || observed.GroupUncertain || observed.Started && !observed.directCleanupKnown() {
			return unknown("removal_cleanup_unconfirmed", true)
		}
		if !observed.Started {
			if permitInstalled && l.owner.revokeRemovalAbsenceLocked(ticket) != nil {
				return ErrStateBlocked
			}
			if _, err := PathIdentity(review.Plan.Path); err != nil {
				return unknown("removal_observation_unconfirmed", true)
			}
			final, err := l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
			if err == nil {
				result.Receipt = &final
			}
			return err
		}
		if !permitInstalled {
			return unknown("removal_cleanup_unconfirmed", true)
		}
		if !observed.ExitedOK {
			return unknown("removal_command_failed", false)
		}
		current, err := readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
		if err != nil || current.fullDigest != pendingScope.fullDigest || !sameStateFile(current.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		fresh, err := Discover(ctx, l.owner.repo.SourceDir)
		if err != nil {
			return unknown("removal_observation_unconfirmed", false)
		}
		for _, c := range fresh.Checkouts {
			if c.Path == review.Plan.Path || c.CheckoutRef == review.Plan.CheckoutRef {
				return unknown("removal_observation_unconfirmed", false)
			}
		}
		if _, err := os.Lstat(review.Plan.Path); !os.IsNotExist(err) {
			return unknown("removal_observation_unconfirmed", true)
		}
		if targetAdmin == "" {
			return unknown("removal_observation_unconfirmed", true)
		}
		if _, err := os.Lstat(targetAdmin); !os.IsNotExist(err) {
			return unknown("removal_observation_unconfirmed", false)
		}
		result.TargetAbsent = true
		if review.Plan.Branch != "" {
			head, err := ResolveBase(ctx, l.owner.repo, "refs/heads/"+review.Plan.Branch)
			if err != nil || head != review.Plan.BaseCommit {
				return unknown("removal_observation_unconfirmed", false)
			}
		}
		if err := session.CheckRemovalSurvivors(l.owner.repo.SourceDir, scope.parent.Intent.DataRoot, *scope.parent.AttachmentConsent, canonicalWitness); err != nil {
			return unknown("removal_private_survival_unconfirmed", false)
		}
		current, err = readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
		if err != nil || current.fullDigest != pendingScope.fullDigest || !sameStateFile(current.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		if err := l.owner.commitRemovalAbsenceLocked(ticket); err != nil {
			return err
		}
		if hooks.beforeRetire != nil {
			hooks.beforeRetire()
		}
		current, err = readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
		if err != nil || current.fullDigest != pendingScope.fullDigest {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		retired, retiredFile, err := l.retireRemovalRegistryLocked(ticket, pendingFile, pendingScope.registryFile)
		if err != nil {
			return err
		}
		result.RegistryRetired = true
		if hooks.afterRetire != nil {
			hooks.afterRetire()
		}
		if hooks.afterTombstone != nil {
			if err := hooks.afterTombstone(); err != nil {
				return err
			}
		}
		current, err = readRemovalScope(l.owner, review.CreationOperationID, pending.OperationID)
		if err != nil || current.restDigest != pendingScope.restDigest || !sameStateFile(current.registryFile, retiredFile) || !sameStateFile(current.attemptFile, pendingFile) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		expectedRegistry := reg
		expectedRegistry.Entries = append([]CheckoutRegistration(nil), reg.Entries...)
		for i := range expectedRegistry.Entries {
			if expectedRegistry.Entries[i].ID == review.CheckoutID {
				expectedRegistry.Entries[i].Retired = true
			}
		}
		if review.SettledCreateDigest != "" && scope.entry.ID == "" {
			expectedRegistry.Entries = append(expectedRegistry.Entries, CheckoutRegistration{ID: review.CheckoutID, OperationID: review.CreationOperationID, Path: review.Plan.Path, CheckoutRef: review.Plan.CheckoutRef, Branch: scope.parent.Plan.Branch, Head: scope.parent.Plan.BaseCommit, Retired: true})
		}
		expectedRegistry.Revision++
		if !reflect.DeepEqual(expectedRegistry, retired) {
			l.owner.poisoned = true
			return ErrStateBlocked
		}
		// The two publications are not a filesystem transaction. Never ACK a
		// replacement path introduced after the tombstone as current absence.
		if _, err := os.Lstat(review.Plan.Path); !os.IsNotExist(err) {
			return unknown("removal_observation_unconfirmed", true)
		}
		if _, err := os.Lstat(targetAdmin); !os.IsNotExist(err) {
			return unknown("removal_observation_unconfirmed", false)
		}
		final, err := l.finishRemovalLocked(ticket, pendingFile, "succeeded", "")
		if err == nil {
			result.Receipt = &final
		}
		if err == nil && review.SettledCreateDigest != "" {
			ackFile := l.owner.lastPublication
			if hooks.afterACK != nil {
				if err := hooks.afterACK(); err != nil {
					return err
				}
			}
			if _, err := os.Lstat(review.Plan.Path); !os.IsNotExist(err) {
				return ErrStateBlocked
			}
			if _, err := os.Lstat(targetAdmin); !os.IsNotExist(err) {
				return ErrStateBlocked
			}
			fresh, err := Discover(ctx, l.owner.repo.SourceDir)
			if err != nil {
				return ErrStateBlocked
			}
			for _, c := range fresh.Checkouts {
				if c.Path == review.Plan.Path || c.CheckoutRef == review.Plan.CheckoutRef {
					return ErrStateBlocked
				}
			}
			if review.Plan.Branch != "" {
				head, err := ResolveBase(ctx, l.owner.repo, "refs/heads/"+review.Plan.Branch)
				if err != nil || head != review.Plan.BaseCommit {
					return ErrStateBlocked
				}
			}
			// Canonical survival was proved after Git and before retirement/ACK.
			// The origin proof retains that historical fact, not a new removal
			// observation. Repeating the full traversal here would consume the
			// same bounded session twice and can strand a known-successful ACK.
			origin, err := l.finishLeftoverOriginLocked(final, ackFile)
			if err != nil {
				return err
			}
			result.OriginReceipt = &origin
		}
		return err
	})
	return result, err
}
