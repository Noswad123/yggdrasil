//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/store"
)

// All Git effects use fixture-owned repositories and the existing timeout-bound
// helpers. The process anchor init in process_group_test.go serves the real run.
func removalExecHost(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
	return removalAdmissionWitness(req), nil
}

func removalExecReview(t *testing.T, f removalAdmissionFixture, force bool) protectedRemovalReview {
	t.Helper()
	p := f.params()
	p.Force = force
	r, err := f.l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, p, removalHostCheckFunc(removalExecHost))
	if err != nil {
		t.Fatalf("protected removal review (real session, unchanged shared 16384-node budget): %v", err)
	}
	return r
}

func removalExecSibling(t *testing.T, f *removalAdmissionFixture) Receipt {
	t.Helper()
	if err := f.l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	req := checkpointRequest(t, f.root, "create", CreateParams{BranchMode: "new", Branch: "removal-exec-survivor", Path: filepath.Join(f.storage, "survivor")})
	req.OperationID = reconciliationAttemptB
	req = createRequest(t, f.e, req)
	r := f.e.createReviewed(fixtureContext(t), req)
	var parent Receipt
	if f.parent.AttachmentConsent.Initialized {
		parent = attachmentSucceeded(t, r, "succeeded", 2)
	} else {
		parent = createCompleted(t, r)
	}
	f.l = reconciliationAcquire(t, f.root, f.e)
	return parent
}

func removalExecFile(t *testing.T, path string) StateFile {
	t.Helper()
	f, err := readPrivateFile(path, MaxReceiptBytes)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func removalExecReceiptPath(f removalAdmissionFixture, id string) string {
	return filepath.Join(f.l.owner.ns.Root, "operations", id+".json")
}

func removalExecRegistry(t *testing.T, f removalAdmissionFixture) RegistryState {
	t.Helper()
	r, _, _, _, err := readRegistryScope(f.l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func removalExecNoAttach(t *testing.T, r *Receipt) {
	t.Helper()
	if r == nil || r.Removal == nil || r.Phases.Attachment.State != "not_attempted" || r.Phases.Setup.State != "not_requested" || r.Phases.Presentation.State != "not_attempted" || r.AttachmentEffects != nil {
		t.Fatalf("removal fabricated attachment/setup/presentation work: %+v", r)
	}
}

func removalExecPositive(t *testing.T, got protectedRemovalResult, err error) {
	t.Helper()
	removalExecNoAttach(t, got.Receipt)
	if err != nil || got.Historical || !got.TargetAbsent || !got.RegistryRetired || got.ObservedGit == nil || !got.ObservedGit.Started || !got.ObservedGit.Reaped || !got.ObservedGit.ExitedOK || !got.ObservedGit.CleanupSettled || !got.ObservedGit.directCleanupKnown() || got.Receipt.Status != "complete" || got.Receipt.PendingPhase != "" || got.Receipt.Phases.Git.State != "succeeded" || got.Receipt.ErrorCode != "" {
		t.Fatalf("removal not positively completed (real initialized sessions retain the shared 16384-node cap; Git is never implicitly forced): result=%+v receipt=%+v observed=%+v error=%v", got, got.Receipt, got.ObservedGit, err)
	}
}

type removalExecSession struct {
	removalGuardSession
	t                         *testing.T
	checks, survivors, closed int
}

func (s *removalExecSession) CheckProtectedRemoval(path, data string, consent store.AttachmentConsent) (store.RemovalProtection, error) {
	s.checks++
	p, err := s.removalGuardSession.CheckProtectedRemoval(path, data, consent)
	if err != nil {
		s.t.Logf("real shared session failed at protected check %d (16384-node cap unchanged): %v", s.checks, err)
	}
	return p, err
}

func (s *removalExecSession) CheckRemovalSurvivors(path, data string, consent store.AttachmentConsent, canonical string) error {
	s.survivors++
	err := s.removalGuardSession.CheckRemovalSurvivors(path, data, consent, canonical)
	if err != nil {
		s.t.Logf("real shared session failed at survivor check %d after %d protected checks (16384-node cap unchanged): %v", s.survivors, s.checks, err)
	}
	return err
}

func (s *removalExecSession) Close() {
	s.closed++
	s.removalGuardSession.Close()
}

// Start deliberately completes Git synchronously. The root has already gone
// when admit returns from Start, so installing the permit afterwards is too late.
func removalExecFastRun(t *testing.T, f removalAdmissionFixture, calls *int) func(context.Context, Repository, Plan, func(func() error) error) gitCreateResult {
	t.Helper()
	return func(_ context.Context, repo Repository, plan Plan, admit func(func() error) error) gitCreateResult {
		(*calls)++
		started := false
		err := admit(func() error {
			started = true
			if f.l.owner.removalPermit == nil || f.l.owner.validate() != nil {
				t.Fatal("Start reached without a healthy installed absence permit")
			}
			args := []string{"worktree", "remove"}
			if plan.Force {
				args = append(args, "--force")
			}
			fixtureGit(t, repo.SourceDir, append(args, "--", plan.Path)...)
			createAbsent(t, plan.Path)
			if f.l.owner.validate() != nil {
				t.Fatal("fast owned Git removal invalidated exact permitted root absence")
			}
			return nil
		})
		if err != nil {
			return gitCreateResult{Started: started, Reaped: started, ExitedOK: started, ScopeUncertain: started, AdmissionRefused: true, CleanupSettled: true}
		}
		return gitCreateResult{Started: true, Reaped: true, ExitedOK: true, CleanupSettled: true}
	}
}

func TestRemovalExecRealGitPreservesSurvivors(t *testing.T) {
	for _, kind := range []string{"original-store-absent", "healthy-private-file-and-directory", "reviewed-tracked-force", "reviewed-untracked-force", "fast-start-root-already-gone"} {
		t.Run(kind, func(t *testing.T) {
			initialized := kind == "healthy-private-file-and-directory"
			f := removalAdmissionNew(t, initialized)
			sibling := removalExecSibling(t, &f)
			force := kind == "reviewed-tracked-force" || kind == "reviewed-untracked-force"
			if force {
				name := "ordinary"
				if kind == "reviewed-untracked-force" {
					name = "untracked-removal-exec"
				}
				createWrite(t, filepath.Join(f.parent.Plan.Path, name), "explicit ordinary loss\n", 0600)
			}
			review := removalExecReview(t, f, force)
			if review.Plan.Force != force || review.Loss.Dirty != force {
				t.Fatal("review did not disclose exactly the requested force/loss")
			}
			target, err := Discover(fixtureContext(t), review.Plan.Path)
			if err != nil {
				t.Fatal(err)
			}
			parentPath := removalExecReceiptPath(f, f.parent.OperationID)
			parentFile := removalExecFile(t, parentPath)
			siblingPath := removalExecReceiptPath(f, sibling.OperationID)
			siblingFile := removalExecFile(t, siblingPath)
			registry := removalExecRegistry(t, f)
			refs := fixtureGit(t, f.root, "show-ref", "--head")
			survivorPaths := []string{filepath.Join(f.root, "ordinary"), sibling.Plan.Path}
			if initialized {
				survivorPaths = append(survivorPaths, f.e.DataRoot, filepath.Join(f.root, ".env.arc47"), filepath.Join(f.root, "local"))
			}
			survivors := removalAdmissionSnapshot(t, survivorPaths...)
			ancestors := make(map[string]string, len(f.l.owner.ancestors))
			for path, id := range f.l.owner.ancestors {
				ancestors[path] = id
			}
			if ancestors[review.Plan.Path] != review.TargetRootIdentity {
				t.Fatal("owner did not capture the exact target root")
			}
			factories := 0
			var session *removalExecSession
			hooks := removalHooks{newSession: func(ctx context.Context) removalGuardSession {
				factories++
				session = &removalExecSession{removalGuardSession: store.NewAttachmentSession(ctx), t: t}
				return session
			}}
			calls := 0
			if kind == "fast-start-root-already-gone" {
				hooks.run = removalExecFastRun(t, f, &calls)
			}
			got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), hooks)
			removalExecPositive(t, got, err)
			if factories != 1 || session == nil || session.checks < 3 || session.survivors != 1 || session.closed != 1 {
				t.Fatalf("apply reset its guard budget, omitted rechecks/survivors, or leaked session: factories=%d session=%+v", factories, session)
			}
			if kind == "fast-start-root-already-gone" && calls != 1 {
				t.Fatal("fast Start was not invoked exactly once")
			}
			createAbsent(t, review.Plan.Path)
			createAbsent(t, target.Repository.GitDir)
			if !sameStateFile(parentFile, removalExecFile(t, parentPath)) || !sameStateFile(siblingFile, removalExecFile(t, siblingPath)) {
				t.Fatal("removal changed creation receipt bytes or physical identity")
			}
			removalAdmissionUnchanged(t, survivors, removalAdmissionSnapshot(t, survivorPaths...))
			if fixtureGit(t, f.root, "show-ref", "--head") != refs {
				t.Fatal("removal changed source HEAD or branch refs")
			}
			registry.Revision++
			for i := range registry.Entries {
				if registry.Entries[i].ID == review.CheckoutID {
					registry.Entries[i].Retired = true
				}
			}
			if !reflect.DeepEqual(registry, removalExecRegistry(t, f)) {
				t.Fatal("registry changed beyond the one target tombstone and revision")
			}
			delete(ancestors, review.Plan.Path)
			if f.l.owner.removalPermit != nil || !reflect.DeepEqual(ancestors, f.l.owner.ancestors) || f.l.owner.validate() != nil {
				t.Fatal("success did not commit exactly one captured absence and clear its permit")
			}
			if !initialized {
				createAbsent(t, f.e.DataRoot)
			}
			if err := f.l.owner.Close(); err != nil {
				t.Fatal("completed removal could not release healthy owner", err)
			}
		})
	}
}

func TestRemovalExecRetainedCompletedReplayBeforeFreshInputs(t *testing.T) {
	f := removalAdmissionNew(t, false)
	review := removalExecReview(t, f, false)
	got, err := f.l.applyProtectedRemoval(fixtureContext(t), review, removalHostCheckFunc(removalExecHost))
	removalExecPositive(t, got, err)
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	// Mutation environment would refuse a fresh attempt. Historical decoding must
	// not consult it, defaults, capacity, target, session factory, or host checker.
	t.Setenv("GIT_DIR", "forbidden-fresh-environment")
	f.l.owner.roots.DataRoot = filepath.Join(f.storage, "changed-default")
	f.l.limits = ledgerLimits{} // A fresh operation would have no reserved capacity.
	noSession := func(context.Context) removalGuardSession {
		t.Fatal("historical replay created a fresh guard session")
		return nil
	}
	noHost := removalHostCheckFunc(func(context.Context, removalHostRequest) (removalHostWitness, error) {
		t.Fatal("historical replay called fresh host authority")
		return removalHostWitness{}, ErrStateBlocked
	})
	for _, host := range []removalHostChecker{nil, noHost} {
		replayed, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, host, removalHooks{newSession: noSession, beforeGit: func() { t.Fatal("historical replay resumed Git") }})
		if err != nil || !replayed.Historical || !replayed.RegistryRetired || replayed.ObservedGit != nil || replayed.TargetAbsent || !reflect.DeepEqual(got.Receipt, replayed.Receipt) {
			t.Fatalf("completed remove was not retained history: %+v %v", replayed, err)
		}
	}
	changed := review
	p := f.params()
	p.Force = true
	changed.Intent.Params, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	conflict, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), changed, noHost, removalHooks{newSession: noSession})
	if !errors.Is(err, ErrOperationConflict) || conflict.Receipt != nil || conflict.Historical {
		t.Fatal("same operation accepted changed original intent", err)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
}

func TestRemovalExecPreparedCancellationNeverResumes(t *testing.T) {
	f := removalAdmissionNew(t, false)
	review := removalExecReview(t, f, false)
	ctx, cancel := context.WithCancel(fixtureContext(t))
	defer cancel()
	got, err := f.l.applyProtectedRemovalWithHooks(ctx, review, removalHostCheckFunc(removalExecHost), removalHooks{afterPrepared: cancel, beforeGit: func() { t.Fatal("canceled prepared removal reached Git") }})
	removalExecNoAttach(t, got.Receipt)
	if err == nil || got.Receipt.Status != "prepared" || got.ObservedGit != nil || got.RegistryRetired || got.TargetAbsent {
		t.Fatal("prepared cancellation lost its last confirmed receipt", err)
	}
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	replay, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, nil, removalHooks{newSession: func(context.Context) removalGuardSession { t.Fatal("prepared replay resumed"); return nil }})
	if err != nil || !replay.Historical || !reflect.DeepEqual(got.Receipt, replay.Receipt) || replay.ObservedGit != nil {
		t.Fatal("prepared replay did not return retained history", err)
	}
	if _, err := f.l.reviewProtectedRemoval(fixtureContext(t), reconciliationAttemptA, f.params(), removalHostCheckFunc(removalExecHost)); !errors.Is(err, ErrOperationBusy) {
		t.Fatal("fresh ID bypassed prepared target reservation", err)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
}

func TestRemovalExecFreshGuardsAndBeforeGitDrift(t *testing.T) {
	for _, stage := range []string{"before-apply", "before-git"} {
		for _, kind := range []string{"nil-host", "stale-host", "private-copy", "dirty", "marker", "target-ref", "branch", "head"} {
			t.Run(stage+"/"+kind, func(t *testing.T) {
				f := removalAdmissionNew(t, kind == "private-copy")
				review := removalExecReview(t, f, false)
				var host removalHostChecker = removalHostCheckFunc(removalExecHost)
				mutate := func() {
					switch kind {
					case "nil-host":
						host = nil
					case "stale-host":
						host = removalHostCheckFunc(func(ctx context.Context, req removalHostRequest) (removalHostWitness, error) {
							w, err := removalExecHost(ctx, req)
							w.BindingRevision = "stale-reviewed-binding"
							return w, err
						})
					case "private-copy":
						path := filepath.Join(review.Plan.Path, ".env.arc47")
						if err := os.Remove(path); err != nil {
							t.Fatal(err)
						}
						createWrite(t, path, attachmentFixtureValue, 0600)
					case "dirty":
						createWrite(t, filepath.Join(review.Plan.Path, "ordinary"), "post-review loss\n", 0600)
					case "marker":
						createWrite(t, filepath.Join(f.l.owner.repo.CommonDir, managedHookLockName), "fixture removal fence", 0600)
					case "target-ref":
						fixtureGit(t, f.root, "worktree", "move", review.Plan.Path, filepath.Join(f.storage, "held-target"))
						fixtureGit(t, f.root, "worktree", "add", "-b", "removal-exec-replacement", review.Plan.Path)
					case "branch":
						fixtureGit(t, review.Plan.Path, "checkout", "-b", "removal-exec-drift")
					case "head":
						fixtureGit(t, review.Plan.Path, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "removal execution drift")
					}
				}
				hooks := removalHooks{}
				var targetBefore map[string]removalAdmissionNode
				var refsBefore string
				capture := func() {
					targetBefore = removalAdmissionSnapshot(t, review.Plan.Path)
					refsBefore = fixtureGit(t, f.root, "show-ref", "--head")
				}
				if stage == "before-apply" {
					mutate()
					capture()
				} else {
					// The checker is captured by value at apply; delegate through host
					// so the beforeGit fault changes only the next observation.
					hooks.beforeGit = func() { mutate(); capture() }
				}
				checker := removalHostCheckFunc(func(ctx context.Context, req removalHostRequest) (removalHostWitness, error) {
					if host == nil {
						return removalHostWitness{}, ErrStateBlocked
					}
					return host.CheckRemoval(ctx, req)
				})
				var applyHost removalHostChecker = checker
				if stage == "before-apply" && kind == "nil-host" {
					applyHost = nil // Exercise the default API with an actual nil host.
				}
				got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, applyHost, hooks)
				if err == nil && (got.Receipt == nil || got.Receipt.Phases.Git.State != "failed") {
					t.Fatalf("fresh guard drift was accepted: %+v", got)
				}
				if got.RegistryRetired || got.TargetAbsent || got.ObservedGit != nil && got.ObservedGit.Started {
					t.Fatal("guard refusal reached destructive Git")
				}
				if targetBefore == nil {
					t.Fatal("apply refused before the intended fault boundary")
				}
				removalAdmissionUnchanged(t, targetBefore, removalAdmissionSnapshot(t, review.Plan.Path))
				if refsBefore != fixtureGit(t, f.root, "show-ref", "--head") {
					t.Fatal("refusal changed refs")
				}
				for _, entry := range removalExecRegistry(t, f).Entries {
					if entry.ID == review.CheckoutID && entry.Retired {
						t.Fatal("refusal retired the target")
					}
				}
			})
		}
	}
}

func TestRemovalExecProvenFailedStartRevokesOnlyOriginalRoot(t *testing.T) {
	for _, kind := range []string{"original", "missing", "replacement"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			review := removalExecReview(t, f, false)
			before := removalAdmissionSnapshot(t, review.Plan.Path)
			called := 0
			got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), removalHooks{
				run: func(_ context.Context, _ Repository, _ Plan, admit func(func() error) error) gitCreateResult {
					startErr := admit(func() error {
						called++
						if f.l.owner.removalPermit == nil {
							t.Fatal("failed Start did not receive installed permit")
						}
						if kind != "original" {
							if err := os.Rename(review.Plan.Path, filepath.Join(f.storage, "held-original")); err != nil {
								t.Fatal(err)
							}
							if kind == "replacement" {
								if err := os.Mkdir(review.Plan.Path, 0700); err != nil {
									t.Fatal(err)
								}
								createWrite(t, filepath.Join(review.Plan.Path, "replacement"), "must survive", 0600)
							}
						}
						return errors.New("fixture proven Start failure")
					})
					if startErr == nil {
						t.Fatal("admission swallowed Start failure")
					}
					return gitCreateResult{CleanupSettled: true}
				},
			})
			removalExecNoAttach(t, got.Receipt)
			if called != 1 || got.ObservedGit == nil || got.ObservedGit.Started || got.RegistryRetired || got.TargetAbsent {
				t.Fatal("failed Start fabricated deletion or retirement")
			}
			if kind == "original" {
				if err != nil || got.Receipt.Status != "complete" || got.Receipt.Phases.Git.State != "failed" || got.Receipt.ErrorCode != "removal_not_started" || f.l.owner.removalPermit != nil || f.l.owner.validate() != nil {
					t.Fatal("proven no-effect failure did not revoke permit and finalize", err)
				}
				removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, review.Plan.Path))
			} else {
				if !errors.Is(err, ErrStateBlocked) || !f.l.owner.poisoned || got.Receipt.Status != "applying" || got.Receipt.Phases.Git.State != "unknown" || got.Receipt.ErrorCode == "removal_not_started" {
					t.Fatal("missing/replaced root was falsely certified as no-effect failure", err)
				}
				if kind == "replacement" && string(attachmentRead(t, filepath.Join(review.Plan.Path, "replacement"))) != "must survive" {
					t.Fatal("replacement was deleted")
				}
			}
		})
	}
}

func TestRemovalExecUnknownEvidenceNeverRetriesDeletion(t *testing.T) {
	for _, kind := range []string{"command-failed", "canceled", "group-failed", "exit-ok-root-present", "exit-ok-stale-admin"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			review := removalExecReview(t, f, false)
			target, discoverErr := Discover(fixtureContext(t), review.Plan.Path)
			if discoverErr != nil {
				t.Fatal(discoverErr)
			}
			calls := 0
			got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), removalHooks{
				run: func(_ context.Context, _ Repository, _ Plan, admit func(func() error) error) gitCreateResult {
					calls++
					if err := admit(func() error {
						if kind == "exit-ok-stale-admin" {
							// Preserve the admin entry while making the exact root absent.
							return os.Rename(review.Plan.Path, filepath.Join(f.storage, "held-root"))
						}
						return nil
					}); err != nil {
						t.Fatal("fixture admission failed before intended observation", err)
					}
					return gitCreateResult{Started: true, Reaped: true, ExitedOK: kind == "exit-ok-root-present" || kind == "exit-ok-stale-admin", Canceled: kind == "canceled", GroupUncertain: kind == "group-failed", CleanupSettled: true}
				},
			})
			removalExecNoAttach(t, got.Receipt)
			if got.ObservedGit == nil || !got.ObservedGit.Started || got.RegistryRetired || got.TargetAbsent || got.Receipt.Phases.Git.State != "unknown" || got.Receipt.PendingPhase != "git" || got.Receipt.Status == "complete" {
				t.Fatalf("uncertain Git evidence fabricated success: %+v %v", got, err)
			}
			code := "removal_observation_unconfirmed"
			if kind == "command-failed" {
				code = "removal_command_failed"
			} else if kind == "canceled" || kind == "group-failed" {
				code = "removal_cleanup_unconfirmed"
			}
			if got.Receipt.ErrorCode != code {
				t.Fatalf("unknown evidence lost reason: got %q, want %q", got.Receipt.ErrorCode, code)
			}
			if _, err := os.Lstat(target.Repository.GitDir); err != nil {
				t.Fatal("fake exit result unexpectedly removed Git administration", err)
			}
			for _, entry := range removalExecRegistry(t, f).Entries {
				if entry.Retired {
					t.Fatal("uncertain observation retired registry")
				}
			}
			before := removalAdmissionSnapshot(t, f.root, f.storage)
			replay, replayErr := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, nil, removalHooks{newSession: func(context.Context) removalGuardSession { t.Fatal("unknown replay resumed"); return nil }, run: removalExecFastRun(t, f, &calls)})
			if calls != 1 || replay.ObservedGit != nil || replayErr == nil && (!replay.Historical || !reflect.DeepEqual(replay.Receipt, got.Receipt)) {
				t.Fatal("unknown replay attempted a second effect", replayErr)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
		})
	}
}

func TestRemovalExecAfterGitClonedReplacementIsNeverDeleted(t *testing.T) {
	f := removalAdmissionNew(t, false)
	review := removalExecReview(t, f, false)
	calls := 0
	var replacement map[string]removalAdmissionNode
	got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), removalHooks{
		run: removalExecFastRun(t, f, &calls),
		afterGit: func() {
			fixtureGit(t, f.root, "clone", "--no-hardlinks", "--", f.root, review.Plan.Path)
			createWrite(t, filepath.Join(review.Plan.Path, "replacement-owned"), "never remove replacement\n", 0600)
			replacement = removalAdmissionSnapshot(t, review.Plan.Path)
		},
	})
	if !errors.Is(err, ErrStateBlocked) || !f.l.owner.poisoned || calls != 1 || got.RegistryRetired || got.Receipt == nil || got.Receipt.Status != "applying" || got.ObservedGit == nil || !got.ObservedGit.ExitedOK {
		t.Fatal("post-Git cloned replacement was blessed or lost positive Git evidence", err)
	}
	removalAdmissionUnchanged(t, replacement, removalAdmissionSnapshot(t, review.Plan.Path))
	if err := f.l.owner.Close(); !errors.Is(err, ErrStateBlocked) {
		t.Fatal("replacement uncertainty released owner fence", err)
	}
}

func TestRemovalExecScopeReplacementNeverBecomesNewBaseline(t *testing.T) {
	for _, stage := range []string{"after-prepared", "before-git", "after-git", "before-retire", "after-retire"} {
		for _, kind := range []string{"parent", "pending", "registry", "unrelated-receipt"} {
			t.Run(stage+"/"+kind, func(t *testing.T) {
				f := removalAdmissionNew(t, false)
				sibling := removalExecSibling(t, &f)
				review := removalExecReview(t, f, false)
				var last Receipt
				var changed StateFile
				path := ""
				fault := func() {
					last = arc47Read(t, f.l.owner, review.Plan.OperationID)
					switch kind {
					case "parent":
						path = removalExecReceiptPath(f, f.parent.OperationID)
					case "pending":
						path = removalExecReceiptPath(f, review.Plan.OperationID)
					case "registry":
						path = filepath.Join(f.l.owner.ns.Root, "operations", "checkouts.json")
					case "unrelated-receipt":
						path = removalExecReceiptPath(f, sibling.OperationID)
					}
					before := removalExecFile(t, path)
					if err := os.Rename(path, filepath.Join(f.storage, "scope-original")); err != nil {
						t.Fatal(err)
					}
					createWrite(t, path, string(before.Data), 0600)
					changed = removalExecFile(t, path)
					if before.Identity == changed.Identity {
						t.Fatal("fault did not replace physical identity")
					}
				}
				calls := 0
				hooks := removalHooks{run: removalExecFastRun(t, f, &calls)}
				switch stage {
				case "after-prepared":
					hooks.afterPrepared = fault
				case "before-git":
					hooks.beforeGit = fault
				case "after-git":
					hooks.afterGit = fault
				case "before-retire":
					hooks.beforeRetire = fault
				case "after-retire":
					hooks.afterRetire = fault
				}
				got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), hooks)
				if !errors.Is(err, ErrStateBlocked) || !f.l.owner.poisoned || path == "" || !reflect.DeepEqual(got.Receipt, &last) || got.Historical {
					t.Fatalf("scope replacement blessed or speculative ACK returned: result=%+v last=%+v error=%v", got, last, err)
				}
				if !sameStateFile(changed, removalExecFile(t, path)) {
					t.Fatal("executor rewrote externally replaced scope")
				}
				if stage == "after-git" || stage == "before-retire" || stage == "after-retire" {
					if calls != 1 || got.ObservedGit == nil || !got.ObservedGit.ExitedOK || got.Receipt.Status != "applying" {
						t.Fatal("ACK rejection erased observed Git result")
					}
					createAbsent(t, review.Plan.Path)
				} else {
					if got.ObservedGit != nil && got.ObservedGit.Started {
						t.Fatal("scope fault reached destructive Start")
					}
					if _, err := PathIdentity(review.Plan.Path); err != nil {
						t.Fatal("scope fault removed original target", err)
					}
				}
				if got.RegistryRetired != (stage == "after-retire") {
					t.Fatal("registry confirmation advanced beyond last proven publication")
				}
			})
		}
	}
}

func TestRemovalExecRetirementAndFinalACKPublicationFaults(t *testing.T) {
	for _, phase := range []string{"registry", "final-ack"} {
		for _, kind := range []string{"file-sync", "directory-sync", "publish"} {
			t.Run(phase+"/"+kind, func(t *testing.T) {
				f := removalAdmissionNew(t, false)
				review := removalExecReview(t, f, false)
				failure := errors.New("fixture removal publication failure")
				calls, runs := 0, 0
				var pending Receipt
				install := func() {
					pending = arc47Read(t, f.l.owner, review.Plan.OperationID)
					switch kind {
					case "file-sync":
						f.l.owner.hooks.fileSync = func(*os.File) error { calls++; return failure }
					case "directory-sync":
						f.l.owner.hooks.dirSync = func(string) error { calls++; return failure }
					case "publish":
						f.l.owner.hooks.publish = func(string, string, bool) error { calls++; return failure }
					}
				}
				hooks := removalHooks{run: removalExecFastRun(t, f, &runs)}
				if phase == "registry" {
					hooks.afterGit = install // Never interfere with prepared/pending writes.
				} else {
					hooks.afterRetire = install
				}
				got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), hooks)
				if !errors.Is(err, ErrStateBlocked) || !f.l.owner.poisoned || calls != 1 || runs != 1 || !reflect.DeepEqual(got.Receipt, &pending) || pending.Status != "applying" || pending.PendingPhase != "git" || got.ObservedGit == nil || !got.ObservedGit.ExitedOK || !got.TargetAbsent || got.RegistryRetired != (phase == "final-ack") {
					t.Fatalf("failed publication fabricated durable completion: result=%+v receipt=%+v calls=%d error=%v", got, got.Receipt, calls, err)
				}
				removalExecNoAttach(t, got.Receipt)
				createAbsent(t, review.Plan.Path)
				if phase == "final-ack" {
					registry := removalExecRegistry(t, f)
					if len(registry.Entries) != 1 || !registry.Entries[0].Retired {
						t.Fatal("final ACK failure lost confirmed registry tombstone")
					}
					if kind != "directory-sync" {
						retained := arc47Read(t, f.l.owner, review.Plan.OperationID)
						if !reflect.DeepEqual(retained, pending) || validateRemovalReceipt(retained) != nil {
							t.Fatal("retired registry plus pending receipt is not retained valid state")
						}
					}
				}
				// Directory-sync failure may expose renamed final bytes, but that
				// is not confirmation and must never replace the returned pending ACK.
				if err := f.l.owner.Close(); !errors.Is(err, ErrStateBlocked) {
					t.Fatal("uncertain publication released lifecycle fence", err)
				}
			})
		}
	}
}

func TestRemovalExecCancellationAtPureACKStillCompletes(t *testing.T) {
	for _, phase := range []string{"before-retire", "after-retire"} {
		t.Run(phase, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			review := removalExecReview(t, f, false)
			ctx, cancel := context.WithCancel(fixtureContext(t))
			defer cancel()
			calls := 0
			hooks := removalHooks{run: removalExecFastRun(t, f, &calls)}
			if phase == "before-retire" {
				hooks.beforeRetire = cancel
			} else {
				hooks.afterRetire = cancel
			}
			got, err := f.l.applyProtectedRemovalWithHooks(ctx, review, removalHostCheckFunc(removalExecHost), hooks)
			removalExecPositive(t, got, err)
			if calls != 1 || ctx.Err() == nil {
				t.Fatal("fixture did not cancel at pure ACK boundary")
			}
		})
	}
}

func TestRemovalExecCanonicalSurvivalUsesPreGitBaseline(t *testing.T) {
	for _, kind := range []string{"same-bytes-new-inode", "canonical-directory-child-deleted"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, true)
			review := removalExecReview(t, f, false)
			parentPath := removalExecReceiptPath(f, f.parent.OperationID)
			parentFile := removalExecFile(t, parentPath)
			registry := removalExecRegistry(t, f)
			canonicalRoot := filepath.Join(f.m.Root(), "private", "files")
			// Hold the original inode until teardown, preventing inode reuse from
			// making a byte-identical replacement look like the original file.
			held := filepath.Join(t.TempDir(), "original-canonical-file")
			calls := 0
			var mutated map[string]removalAdmissionNode
			got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), removalHooks{
				run: removalExecFastRun(t, f, &calls),
				afterGit: func() {
					createAbsent(t, review.Plan.Path)
					switch kind {
					case "same-bytes-new-inode":
						path := filepath.Join(canonicalRoot, ".env.arc47")
						before, err := os.Lstat(path)
						if err != nil || !before.Mode().IsRegular() {
							t.Fatal("fixture canonical file is not regular", err)
						}
						data := attachmentRead(t, path)
						if err := os.Rename(path, held); err != nil {
							t.Fatal(err)
						}
						createWrite(t, path, string(data), before.Mode().Perm())
						if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
							t.Fatal(err)
						}
						after, err := os.Lstat(path)
						if err != nil || os.SameFile(before, after) || !reflect.DeepEqual(data, attachmentRead(t, path)) {
							t.Fatal("fixture did not replace canonical inode with identical bytes", err)
						}
					case "canonical-directory-child-deleted":
						child := filepath.Join(canonicalRoot, "local", "directory", "entry")
						if err := os.Remove(child); err != nil {
							t.Fatal(err)
						}
						createAbsent(t, child)
					}
					mutated = removalAdmissionSnapshot(t, f.e.DataRoot)
				},
			})
			removalExecNoAttach(t, got.Receipt)
			if err != nil || calls != 1 || mutated == nil || got.Historical || !got.TargetAbsent || got.RegistryRetired || got.ObservedGit == nil || !got.ObservedGit.ExitedOK || !got.ObservedGit.CleanupSettled || !got.ObservedGit.directCleanupKnown() || got.Receipt.Status != "uncertain" || got.Receipt.PendingPhase != "git" || got.Receipt.Phases.Git.State != "unknown" || got.Receipt.ErrorCode != "removal_private_survival_unconfirmed" {
				t.Fatalf("post-Git canonical mutation was adopted as a fresh baseline: result=%+v receipt=%+v observed=%+v error=%v", got, got.Receipt, got.ObservedGit, err)
			}
			if !reflect.DeepEqual(registry, removalExecRegistry(t, f)) || !sameStateFile(parentFile, removalExecFile(t, parentPath)) {
				t.Fatal("canonical survival failure retired target or changed original parent")
			}
			if retained := arc47Read(t, f.l.owner, review.Plan.OperationID); !reflect.DeepEqual(&retained, got.Receipt) || validateRemovalReceipt(retained) != nil {
				t.Fatal("canonical survival failure did not retain a valid unknown Git receipt")
			}
			removalAdmissionUnchanged(t, mutated, removalAdmissionSnapshot(t, f.e.DataRoot))
			createAbsent(t, review.Plan.Path)
		})
	}
}

// These hooks exercise bounded races between the tombstone and final ACK, not
// universal exclusion of hostile filesystem writers.
func TestRemovalExecPostTombstoneReappearanceAndRetiredReplay(t *testing.T) {
	for _, kind := range []string{"target-root", "old-git-admin"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			review := removalExecReview(t, f, false)
			target, err := Discover(fixtureContext(t), review.Plan.Path)
			if err != nil {
				t.Fatal(err)
			}
			parentPath := removalExecReceiptPath(f, f.parent.OperationID)
			parentFile := removalExecFile(t, parentPath)
			calls := 0
			replacementPath := target.Repository.GitDir
			if kind == "target-root" {
				replacementPath = review.Plan.Path
			}
			var replacement map[string]removalAdmissionNode
			got, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(removalExecHost), removalHooks{
				run: removalExecFastRun(t, f, &calls),
				afterRetire: func() {
					createAbsent(t, review.Plan.Path, target.Repository.GitDir)
					if err := os.MkdirAll(replacementPath, 0700); err != nil {
						t.Fatal(err)
					}
					if kind == "target-root" {
						createWrite(t, filepath.Join(replacementPath, "replacement-owned"), "post-tombstone replacement must survive\n", 0600)
					}
					replacement = removalAdmissionSnapshot(t, replacementPath)
				},
			})
			removalExecNoAttach(t, got.Receipt)
			if calls != 1 || replacement == nil || got.Historical || !got.TargetAbsent || !got.RegistryRetired || got.ObservedGit == nil || !got.ObservedGit.ExitedOK || !got.ObservedGit.CleanupSettled || !got.ObservedGit.directCleanupKnown() || got.Receipt.Status != "uncertain" || got.Receipt.PendingPhase != "git" || got.Receipt.Phases.Git.State != "unknown" || got.Receipt.ErrorCode != "removal_observation_unconfirmed" {
				t.Fatalf("post-tombstone reappearance received success ACK or lost confirmed evidence: result=%+v receipt=%+v observed=%+v error=%v", got, got.Receipt, got.ObservedGit, err)
			}
			registry := removalExecRegistry(t, f)
			if len(registry.Entries) != 1 || registry.Entries[0].ID != review.CheckoutID || !registry.Entries[0].Retired {
				t.Fatal("post-tombstone refusal lost confirmed target retirement")
			}
			removalAdmissionUnchanged(t, replacement, removalAdmissionSnapshot(t, replacementPath))
			if !sameStateFile(parentFile, removalExecFile(t, parentPath)) {
				t.Fatal("post-tombstone refusal changed original parent")
			}
			if retained := arc47Read(t, f.l.owner, review.Plan.OperationID); !reflect.DeepEqual(&retained, got.Receipt) || validateRemovalReceipt(retained) != nil {
				t.Fatal("post-tombstone refusal did not retain valid pending/unknown evidence")
			}
			if kind == "target-root" {
				if !errors.Is(err, ErrStateBlocked) || !f.l.owner.poisoned || !errors.Is(f.l.owner.Close(), ErrStateBlocked) {
					t.Fatal("post-tombstone target replacement did not poison and retain owner", err)
				}
				removalAdmissionUnchanged(t, replacement, removalAdmissionSnapshot(t, replacementPath))
				return
			}
			if err != nil || f.l.owner.poisoned || f.l.owner.validate() != nil {
				t.Fatal("old admin reappearance did not leave healthy retained unknown state", err)
			}
			// Leave the empty old admin directory in place. Replay must decode
			// metadata only, without Discover, survivor probes, or fresh authority.
			before := removalAdmissionSnapshot(t, f.root, f.storage)
			replayed, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, nil, removalHooks{
				newSession: func(context.Context) removalGuardSession {
					t.Fatal("retired unknown replay created fresh store session")
					return nil
				},
				beforeGit: func() { t.Fatal("retired unknown replay reached Git") },
				run:       removalExecFastRun(t, f, &calls),
			})
			if err != nil || calls != 1 || !replayed.Historical || !replayed.RegistryRetired || replayed.TargetAbsent || replayed.ObservedGit != nil || !reflect.DeepEqual(replayed.Receipt, got.Receipt) {
				t.Fatalf("historical retirement was inferred from Git phase instead of matching registry: result=%+v receipt=%+v error=%v", replayed, replayed.Receipt, err)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
		})
	}
}

func TestRemovalExecPublicApplyRequiresCompletePlanAndExpected(t *testing.T) {
	f := removalAdmissionNew(t, false)
	if err := f.l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	req := checkpointRequest(t, f.root, "remove", f.params())
	req.OperationID = arc47OtherOperation
	preview := f.e.Handle(fixtureContext(t), req)
	if preview.Disposition != "preview" || preview.Error != nil || preview.Plan == nil || len(preview.Plan.Evidence) == 0 {
		t.Fatalf("registered public removal review: %+v", preview)
	}
	plan := *preview.Plan
	for _, kind := range []string{"missing plan", "missing expected", "wrong repo", "wrong inventory", "wrong digest", "edited plan"} {
		t.Run(kind, func(t *testing.T) {
			candidate := req
			copyPlan := plan
			candidate.Apply, candidate.Plan = true, &copyPlan
			candidate.Expected = &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}
			switch kind {
			case "missing plan":
				candidate.Plan = nil
			case "missing expected":
				candidate.Expected = nil
			case "wrong repo":
				candidate.Expected.RepoID = digest("different repository")
			case "wrong inventory":
				candidate.Expected.InventoryRevision = digest("different inventory")
			case "wrong digest":
				candidate.Expected.PlanDigest = digest("different plan")
			case "edited plan":
				candidate.Plan.Force = !candidate.Plan.Force
			}
			checkpointError(t, f.e.Handle(fixtureContext(t), candidate), "plan_changed")
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
		})
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
}
