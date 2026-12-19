//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestARC47HookFenceOwnedCloseAndForeignReplacement(t *testing.T) {
	for _, kind := range []string{"owned", "same-byte-foreign", "changed-token", "common-incarnation"} {
		t.Run(kind, func(t *testing.T) {
			root, _, _ := checkpointFixture(t)
			raw, err := Discover(fixtureContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			fence, err := acquireGitHookFence(raw.Repository)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(raw.Repository.CommonDir, managedHookLockName)
			data := attachmentRead(t, path)
			if len(data) != 37 || !uuidPattern.MatchString(string(bytes.TrimSpace(data))) {
				t.Fatal("management lock has no attempt UUID")
			}
			if _, err := acquireGitHookFence(raw.Repository); err != ErrOperationBusy {
				t.Fatal("second installer/lifecycle lock was admitted", err)
			}
			switch kind {
			case "same-byte-foreign":
				if err := os.Rename(path, path+".retained"); err != nil {
					t.Fatal(err)
				}
				createWrite(t, path, string(data), 0600)
			case "changed-token":
				createWrite(t, path, "22222222-2222-4222-8222-222222222222\n", 0600)
			case "common-incarnation":
				common := raw.Repository.CommonDir
				if err := os.Rename(common, common+".retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(common, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, path, string(data), 0600)
			}
			if kind == "owned" {
				if err := fence.Close(); err != nil {
					t.Fatal(err)
				}
				createAbsent(t, path)
				if err := fence.Close(); err != nil {
					t.Fatal("healthy close not idempotent", err)
				}
			} else {
				foreign := attachmentRead(t, path)
				if err := fence.Close(); err != ErrStateBlocked || fence.closed {
					t.Fatal("foreign lock was accepted as owned", err)
				}
				if !bytes.Equal(foreign, attachmentRead(t, path)) {
					t.Fatal("close removed or rewrote foreign management lock")
				}
			}
		})
	}
}

func TestARC47HookFenceInstallerContentionBeforeNamespaceInitialization(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	lock := filepath.Join(root, ".git", managedHookLockName)
	var beforeRepo, beforeStorage map[string]string
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		beforeAcquire: func() {
			createWrite(t, lock, "legacy-installer-fixture\n", 0600)
			beforeRepo, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
		},
		beforeGit: func() { t.Fatal("installer contention reached native boundary") },
		run: func(context.Context, Repository, Plan) gitCreateResult {
			t.Fatal("installer contention started Git")
			return gitCreateResult{}
		},
	})
	checkpointError(t, r, "operation_busy")
	createAbsent(t, e.StateRoot, e.DataRoot, req.Plan.Path, filepath.Join(root, ".git", ownerPinName), filepath.Join(root, ".git", ownerLockName))
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestARC47HookFenceHeldAcrossGitAndAttachment(t *testing.T) {
	root, e, storage, _ := attachmentFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	path := filepath.Join(root, ".git", managedHookLockName)
	var admitted []byte
	calls := 0
	checkHeld := func() {
		calls++
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if f != nil {
			_ = f.Close()
		}
		if !os.IsExist(err) {
			t.Fatalf("installer could acquire lock during native interval: %v", err)
		}
		data := attachmentRead(t, path)
		if admitted == nil {
			admitted = data
		} else if !bytes.Equal(admitted, data) {
			t.Fatal("management fence changed between Git and attachment")
		}
	}
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeGit: checkHeld, beforeAttachment: checkHeld})
	attachmentSucceeded(t, r, "succeeded", 2)
	if calls != 2 {
		t.Fatal("did not exercise both sides of native Git")
	}
	createAbsent(t, path)
}

func TestARC47HookFenceManagedMarkersRefuseEvenWithoutStore(t *testing.T) {
	for _, marker := range []string{".ygg-post-checkout.json", "post-checkout.ygg-original"} {
		for _, when := range []string{"initial", "beforeGit"} {
			t.Run(marker+"/"+when, func(t *testing.T) {
				root, e, storage := checkpointFixture(t)
				req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
				install := func() {
					createWrite(t, filepath.Join(root, ".git", "hooks", marker), "synthetic managed marker\n", 0600)
				}
				hooks := createHooks{run: func(context.Context, Repository, Plan) gitCreateResult {
					t.Fatal("known managed marker started Git")
					return gitCreateResult{}
				}}
				if when == "initial" {
					install()
					hooks.beforeAcquire = func() { t.Fatal("known marker reached admission") }
				} else {
					hooks.beforeGit = install
				}
				r := e.createReviewedWithHooks(fixtureContext(t), req, hooks)
				if when == "initial" {
					checkpointError(t, r, "attachment_unavailable")
					createAbsent(t, e.StateRoot)
				} else if r.Disposition != "partial" || r.Error == nil || r.Error.Code != "pre_execution_guard_changed" || r.Receipt == nil || r.Receipt.Phases.Git.State != "failed" {
					t.Fatalf("late managed marker did not record known no-native result: %+v", r)
				}
				createAbsent(t, e.DataRoot, req.Plan.Path, filepath.Join(root, ".git", managedHookLockName))
			})
		}
	}
}

func TestARC47HookFenceReplacedBeforeGitPoisonsOwnerWithoutNativeStart(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	path := filepath.Join(root, ".git", managedHookLockName)
	var owner *Owner
	var foreign []byte
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		configureOwner: func(o *Owner) { owner = o },
		beforeGit: func() {
			foreign = attachmentRead(t, path)
			if err := os.Rename(path, filepath.Join(storage, "retained-hook-lock")); err != nil {
				t.Fatal(err)
			}
			createWrite(t, path, string(foreign), 0600)
		},
		run: func(context.Context, Repository, Plan) gitCreateResult {
			t.Fatal("replaced management fence admitted native Git")
			return gitCreateResult{}
		},
	})
	if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" || owner == nil || !owner.poisoned {
		t.Fatalf("management fence replacement did not poison ownership: %+v", r)
	}
	createAbsent(t, req.Plan.Path)
	if !bytes.Equal(foreign, attachmentRead(t, path)) {
		t.Fatal("foreign same-byte management fence was removed")
	}
	if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
		t.Fatal("replacement released lifecycle ownership", err)
	}
}

func TestARC47HookFenceUncertainGitRetainsManagementFenceAndHistoricalRead(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	var owner *Owner
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		configureOwner: func(o *Owner) { owner = o },
		run: func(context.Context, Repository, Plan) gitCreateResult {
			return gitCreateResult{Started: true, Reaped: true, PipeUncertain: true}
		},
	})
	if r.Disposition != "unknown" || r.Receipt == nil || r.Receipt.PendingPhase != "git" || r.Error == nil || r.Error.Code != "git_cleanup_unconfirmed" || owner == nil || !owner.closed || owner.poisoned {
		t.Fatalf("uncertain Git lost pending evidence or healthy metadata close: %+v", r)
	}
	path := filepath.Join(root, ".git", managedHookLockName)
	lock := attachmentRead(t, path)
	createAbsent(t, filepath.Join(root, ".git", ownerLockName), req.Plan.Path)
	unexpected := func() { t.Fatal("uncertain historical replay attempted admission") }
	replay := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: unexpected, beforeGit: unexpected})
	if !replay.Historical || replay.Disposition != "unknown" || replay.Receipt == nil || !reflect.DeepEqual(*r.Receipt, *replay.Receipt) {
		t.Fatalf("retained management lock blocked read or retried Git: %+v", replay)
	}
	if !bytes.Equal(lock, attachmentRead(t, path)) {
		t.Fatal("historical read changed retained management fence")
	}
}

func TestARC47HookFenceCancellationAtResultPublicationRetainsManagementFence(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	ctx, cancel := context.WithCancel(fixtureContext(t))
	defer cancel()
	var owner *Owner
	r := e.createReviewedWithHooks(ctx, req, createHooks{
		configureOwner: func(o *Owner) { owner = o },
		run: func(context.Context, Repository, Plan) gitCreateResult {
			// The runner's last sample was not canceled; cancellation becomes
			// visible precisely as the coordinator receives its result.
			cancel()
			return gitCreateResult{Started: true, Reaped: true, ExitedOK: true}
		},
		beforeAttachment: func() { t.Fatal("canceled publication admitted attachment") },
	})
	if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "git_cleanup_unconfirmed" || r.Receipt == nil || r.Receipt.PendingPhase != "git" || r.Receipt.Phases.Attachment.State != "not_attempted" || owner == nil || !owner.closed || owner.poisoned {
		t.Fatalf("canceled publication lost uncertainty: %+v", r)
	}
	path := filepath.Join(root, ".git", managedHookLockName)
	lock := attachmentRead(t, path)
	createAbsent(t, filepath.Join(root, ".git", ownerLockName), req.Plan.Path)
	unexpected := func() { t.Fatal("canceled replay attempted admission") }
	replay := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: unexpected, beforeGit: unexpected})
	if !replay.Historical || replay.Disposition != "unknown" || replay.Receipt == nil || !reflect.DeepEqual(*r.Receipt, *replay.Receipt) || !bytes.Equal(lock, attachmentRead(t, path)) {
		t.Fatalf("canceled replay released fence or changed evidence: %+v", replay)
	}
}

func TestARC47HookFenceGroupUncertaintyRetainsPendingEvidence(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprint(started), func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				run: func(context.Context, Repository, Plan) gitCreateResult {
					return gitCreateResult{Started: started, Reaped: started, ExitedOK: started, GroupUncertain: true, CleanupSettled: true}
				},
				beforeAttachment: func() { t.Fatal("group uncertainty admitted attachment") },
			})
			if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "git_cleanup_unconfirmed" || r.Receipt == nil || r.Receipt.PendingPhase != "git" || r.Receipt.Phases.Attachment.State != "not_attempted" {
				t.Fatalf("group uncertainty became a clean result: %+v", r)
			}
			path := filepath.Join(root, ".git", managedHookLockName)
			lock := attachmentRead(t, path)
			createAbsent(t, req.Plan.Path, filepath.Join(root, ".git", ownerLockName))
			replay := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: func() { t.Fatal("group-uncertain replay attempted admission") }})
			if !replay.Historical || replay.Receipt == nil || !reflect.DeepEqual(*r.Receipt, *replay.Receipt) || !bytes.Equal(lock, attachmentRead(t, path)) {
				t.Fatal("group-uncertain replay changed evidence or retained management fence")
			}
		})
	}
}

func TestARC47HookFenceSettledReleaseDoesNotReclassifyLaterCancellation(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	ctx, cancel := context.WithCancel(fixtureContext(t))
	defer cancel()
	r := e.createReviewedWithHooks(ctx, req, createHooks{
		run: func(context.Context, Repository, Plan) gitCreateResult {
			// Characterize a terminal R decision already settled before a later
			// cancellation: observation may fail, but cleanup facts cannot change.
			cancel()
			return gitCreateResult{Started: true, Reaped: true, ExitedOK: true, CleanupSettled: true}
		},
		beforeAttachment: func() { t.Fatal("canceled observation admitted attachment") },
	})
	if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "git_outcome_unknown" || r.Receipt == nil || r.Receipt.PendingPhase != "git" {
		t.Fatalf("later cancellation reinterpreted settled cleanup: %+v", r)
	}
	// Only the management fence can close. Durable pending-Git evidence still
	// blocks retry because the later observation did not qualify registration.
	createAbsent(t, filepath.Join(root, ".git", managedHookLockName), req.Plan.Path)
	replay := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: func() { t.Fatal("canceled observation was retried") }})
	if !replay.Historical || replay.Receipt == nil || !reflect.DeepEqual(*r.Receipt, *replay.Receipt) {
		t.Fatal("later canceled observation did not preserve historical evidence")
	}
}
