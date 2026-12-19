//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const reconciliationObserveAttempt = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const reconciliationObserveOther = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

func reconciliationObservePrepared(t *testing.T) (string, Engine, *Owner, Receipt) {
	t.Helper()
	root, e, o, l := arc47Owner(t)
	intent, plan := arc47Plan(t, root, e, checkpointOperationID)
	return root, e, o, arc47Prepare(t, l, intent, plan)
}

func reconciliationObserveCreated(t *testing.T) (string, Engine, Receipt) {
	t.Helper()
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{
		BranchMode: "new", Branch: "observed", Path: filepath.Join(storage, "created"),
	}))
	return root, e, createCompleted(t, e.createReviewed(fixtureContext(t), req))
}

// Both roots include private metadata and hashes. Take snapshots only after
// fixture mutations and owner acquisition/close, never discount preview writes.
func reconciliationObserveUnchanged(t *testing.T, root string, e Engine) func() {
	t.Helper()
	storage := filepath.Dir(e.StateRoot)
	beforeRoot, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	return func() {
		t.Helper()
		checkpointUnchanged(t, root, beforeRoot)
		checkpointUnchanged(t, storage, beforeStorage)
		createAbsent(t, e.DataRoot)
	}
}

func reconciliationObservePreview(t *testing.T, root string, e Engine, record Receipt, registry, target, fence string) reconciliationPreview {
	t.Helper()
	unchanged := reconciliationObserveUnchanged(t, root, e)
	preview, err := previewReconciliation(fixtureContext(t), e, root, record.OperationID, reconciliationObserveAttempt)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := readReconciliationScope(ns, snapshot.Repository, record.OperationID)
	if err != nil || scope.ns != ns || !reflect.DeepEqual(scope.record, record) || scope.hookFence != fence || !reconciliationReviewMatches(preview.Review, scope) {
		t.Fatalf("review does not bind actual metadata scope: %+v %v", scope, err)
	}
	if preview.Review.ReceiptIdentityDigest != digest("reconcile-receipt", scope.file.Identity) || preview.Review.ReceiptDigest != digest(string(scope.file.Data)) || preview.Review.ScopeDigest != scope.digest || preview.Review.Observation.InventoryDigest != snapshot.Revision {
		t.Fatal("review does not bind receipt identity/bytes, full scope, and inventory")
	}
	unchanged()
	r := preview.Review
	if r.Observation.Registry != registry || r.Observation.Target != target || r.Observation.HookFence != fence {
		t.Fatalf("observation: %+v", r.Observation)
	}
	if r.NamespaceID != record.NamespaceID || r.RepoID != record.RepoID || r.OperationID != record.OperationID || r.AttemptID != reconciliationObserveAttempt || r.OriginalIntentDigest != record.IntentDigest || r.ExpectedRevision != record.Revision {
		t.Fatalf("review lost parent identity: %+v", r)
	}
	for _, hash := range []string{r.ReceiptIdentityDigest, r.ReceiptDigest, r.ScopeDigest, r.Observation.InventoryDigest, preview.IntentDigest} {
		if !reconciliationHash(hash) {
			t.Fatalf("missing review hash: %q", hash)
		}
	}
	hash, err := reconciliationIntent(r)
	if err != nil || hash != preview.IntentDigest {
		t.Fatal("review intent mismatch", err)
	}
	return preview
}

func reconciliationObserveReplace(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Retain the original inode, preventing accidental inode reuse.
	if err := os.Rename(path, filepath.Join(t.TempDir(), "held-original")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReconciliationObservePreviewAbsentBusyAndPrepared(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		root, e, _ := checkpointFixture(t)
		unchanged := reconciliationObserveUnchanged(t, root, e)
		got, err := previewReconciliation(fixtureContext(t), e, root, checkpointOperationID, reconciliationObserveAttempt)
		if err != ErrOperationNotFound || got != (reconciliationPreview{}) {
			t.Fatalf("absent preview: %+v %v", got, err)
		}
		unchanged()
		createAbsent(t, e.StateRoot, e.DataRoot, filepath.Join(root, ".git", ownerLockName), filepath.Join(root, ".git", ownerPinName))
	})
	t.Run("busy-then-read-only", func(t *testing.T) {
		root, e, o, record := reconciliationObservePrepared(t)
		unchanged := reconciliationObserveUnchanged(t, root, e)
		calls := 0
		_, err := previewReconciliationObserved(fixtureContext(t), e, root, record.OperationID, reconciliationObserveAttempt, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
			calls++
			return observeReconciliation(ctx, repo, scope)
		})
		if err != ErrOperationBusy || calls != 0 {
			t.Fatal("preview entered observer under an owner", calls, err)
		}
		unchanged()
		if err := o.Close(); err != nil {
			t.Fatal(err)
		}
		reconciliationObservePreview(t, root, e, record, "absent", "not_registered", "absent")
		createAbsent(t, filepath.Join(o.ns.Root, "operations", "checkouts.json"))
	})
}

func TestReconciliationObserveRetainedHookFence(t *testing.T) {
	for _, content := range []string{"", reconciliationObserveOther} {
		t.Run(map[bool]string{true: "empty", false: "uuid"}[content == ""], func(t *testing.T) {
			root, e, o, record := reconciliationObservePrepared(t)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			createWrite(t, filepath.Join(o.ns.CommonDir, managedHookLockName), content, 0600)
			reconciliationObservePreview(t, root, e, record, "absent", "not_registered", "present")
		})
	}
}

func TestReconciliationObserveInitializedRegistryWithoutEntry(t *testing.T) {
	root, e, o, record := reconciliationObservePrepared(t)
	registryEnsure(t, o)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	reconciliationObservePreview(t, root, e, record, "unregistered", "not_registered", "absent")
}

func TestReconciliationObservePhysicalTargets(t *testing.T) {
	for _, kind := range []string{"matching", "branch-changed", "head-changed", "replacement", "unavailable"} {
		t.Run(kind, func(t *testing.T) {
			root, e, record := reconciliationObserveCreated(t)
			want := kind
			switch kind {
			case "branch-changed":
				fixtureGit(t, record.Plan.Path, "-c", "core.hooksPath="+os.DevNull, "checkout", "-b", "observed-other")
				want = "changed"
			case "head-changed":
				fixtureGit(t, record.Plan.Path, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "owned observation fixture")
				want = "changed"
			case "replacement":
				fixtureGit(t, root, "worktree", "move", record.Plan.Path, filepath.Join(filepath.Dir(e.StateRoot), "held-checkout"))
				fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "-b", "replacement", record.Plan.Path, record.Plan.BaseCommit)
				if registryCheckout(t, root, record.Plan.Path).CheckoutRef == record.CheckoutRef {
					t.Fatal("fixture failed to replace physical identity")
				}
			case "unavailable":
				if err := os.Rename(record.Plan.Path, record.Plan.Path+".held"); err != nil {
					t.Fatal(err)
				}
			}
			unchanged := reconciliationObserveUnchanged(t, root, e)
			preview, err := previewReconciliation(fixtureContext(t), e, root, record.OperationID, reconciliationObserveAttempt)
			unchanged()
			// Some native inventory providers refuse a stale administrative link.
			if kind == "unavailable" && err == ErrStateBlocked {
				return
			}
			if err != nil || preview.Review.Observation.Registry != "recorded" || preview.Review.Observation.Target != want {
				t.Fatalf("target %s: %+v %v", kind, preview, err)
			}
		})
	}
}

func TestReconciliationObserveNeverAdoptsUnprovenCheckout(t *testing.T) {
	for _, physical := range []string{"directory-only", "external-worktree"} {
		t.Run(physical, func(t *testing.T) {
			root, e, o, record := reconciliationObservePrepared(t)
			if physical == "external-worktree" {
				_, record = arc47Begin(t, NewLedger(o), record, "git")
			}
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			want := "not_registered"
			if physical == "directory-only" {
				if err := os.Mkdir(record.Plan.Path, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(record.Plan.Path, "keep"), "not a Git checkout\n", 0600)
			} else {
				fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "-b", record.Plan.Branch, record.Plan.Path, record.Plan.BaseCommit)
				want = "unproven"
			}
			preview := reconciliationObservePreview(t, root, e, record, "absent", want, "absent")
			owner := arc47Acquire(t, root, e)
			beforeRoot := fixtureFiles(t, root)
			result, err := NewLedger(owner).applyReconciliation(fixtureContext(t), preview)
			if err != nil || result.Historical || result.Evidence.Review != preview.Review {
				t.Fatalf("apply observation: %+v %v", result, err)
			}
			after := arc47Read(t, owner, record.OperationID)
			if after.CheckoutID != "" || after.CheckoutRef != "" || after.RegistryID != "" || after.LatestReconciliation == nil || after.Revision != record.Revision+1 || after.Status != record.Status || after.PendingPhase != record.PendingPhase || after.Phases != record.Phases {
				t.Fatalf("observation adopted or resolved execution: %+v", after)
			}
			checkpointUnchanged(t, root, beforeRoot)
			createAbsent(t, e.DataRoot, filepath.Join(owner.ns.Root, "operations", "checkouts.json"))
			if _, err := os.Stat(record.Plan.Path); err != nil {
				t.Fatal("not_registered was mistaken for physical absence", err)
			}
		})
	}
}

func TestReconciliationObservePreviewCanceledAfterObservation(t *testing.T) {
	root, e, o, record := reconciliationObservePrepared(t)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(fixtureContext(t))
	defer cancel()
	unchanged := reconciliationObserveUnchanged(t, root, e)
	calls := 0
	got, err := previewReconciliationObserved(ctx, e, root, record.OperationID, reconciliationObserveAttempt, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
		calls++
		observed, err := observeReconciliation(ctx, repo, scope)
		if err == nil {
			cancel()
		}
		return observed, err
	})
	if calls != 1 || ctx.Err() != context.Canceled || err != ErrStateBlocked || got != (reconciliationPreview{}) {
		t.Fatalf("canceled preview returned a review: calls=%d parent=%v got=%+v err=%v", calls, ctx.Err(), got, err)
	}
	unchanged()
	if after := arc47Read(t, o, record.OperationID); !reflect.DeepEqual(after, record) || after.LatestReconciliation != nil {
		t.Fatal("canceled preview changed parent receipt")
	}
	createAbsent(t, filepath.Join(o.ns.CommonDir, ownerLockName))
}

func TestReconciliationObserveApplyCanceledAfterObservation(t *testing.T) {
	root, e, o, record := reconciliationObservePrepared(t)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	preview := reconciliationObservePreview(t, root, e, record, "absent", "not_registered", "absent")
	owner := arc47Acquire(t, root, e)
	ctx, cancel := context.WithCancel(fixtureContext(t))
	defer cancel()
	unchanged := reconciliationObserveUnchanged(t, root, e)
	calls := 0
	result, err := NewLedger(owner).applyReconciliationObserved(ctx, preview, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
		calls++
		observed, err := observeReconciliation(ctx, repo, scope)
		if err == nil {
			cancel()
		}
		return observed, err
	})
	if calls != 1 || ctx.Err() != context.Canceled || err != ErrStateBlocked || result != (reconciliationResult{}) {
		t.Fatalf("canceled apply published evidence: calls=%d parent=%v result=%+v err=%v", calls, ctx.Err(), result, err)
	}
	unchanged()
	if after := arc47Read(t, owner, record.OperationID); !reflect.DeepEqual(after, record) || after.LatestReconciliation != nil {
		t.Fatal("canceled apply changed parent receipt")
	}
	if err := owner.Close(); err != nil {
		t.Fatal("cancellation poisoned healthy ownership", err)
	}
	createAbsent(t, filepath.Join(owner.ns.CommonDir, ownerLockName))
}

func TestReconciliationObservePreviewMetadataDriftIsBounded(t *testing.T) {
	for _, kind := range []string{"parent-inode", "other-receipt-inode"} {
		t.Run(kind, func(t *testing.T) {
			root, e, o, record := reconciliationObservePrepared(t)
			id := record.OperationID
			if kind == "other-receipt-inode" {
				intent, plan := arc47Plan(t, root, e, reconciliationObserveOther)
				arc47Prepare(t, NewLedger(o), intent, plan)
				id = reconciliationObserveOther
			}
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			parent, cancel := context.WithTimeout(fixtureContext(t), 20*time.Second)
			defer cancel()
			parentDeadline, ok := parent.Deadline()
			if !ok {
				t.Fatal("fixture parent has no deadline")
			}
			calls := 0
			var deadlines []time.Time
			var observerContexts []context.Context
			var unchanged func()
			got, err := previewReconciliationObserved(parent, e, root, record.OperationID, reconciliationObserveAttempt, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
				if unchanged != nil {
					unchanged()
				}
				calls++
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("observer has no shared deadline")
				}
				deadlines = append(deadlines, deadline)
				observerContexts = append(observerContexts, ctx)
				observed, err := observeReconciliation(ctx, repo, scope)
				if err != nil {
					return observed, err
				}
				reconciliationObserveReplace(t, filepath.Join(o.ns.Root, "operations", id+".json"))
				unchanged = reconciliationObserveUnchanged(t, root, e)
				return observed, nil
			})
			if calls != 3 || err != ErrOperationBusy || got != (reconciliationPreview{}) {
				t.Fatalf("incoherent preview escaped bounded retries: calls=%d got=%+v err=%v", calls, got, err)
			}
			if !deadlines[0].Before(parentDeadline) {
				t.Fatal("preview did not impose its shorter deadline within the parent bound")
			}
			for i, deadline := range deadlines {
				if !deadline.Equal(deadlines[0]) || deadline.After(parentDeadline) || observerContexts[i] != observerContexts[0] {
					t.Fatalf("retry %d refreshed the observation context/deadline: got=%v first=%v parent=%v", i, deadline, deadlines[0], parentDeadline)
				}
			}
			unchanged()
		})
	}
}

func TestReconciliationObserveApplyPostGitScopeFence(t *testing.T) {
	for _, kind := range []string{"parent-inode", "registry-inode", "other-receipt-inode", "hook-fence"} {
		t.Run(kind, func(t *testing.T) {
			root, e, record := reconciliationObserveCreated(t)
			o := arc47Acquire(t, root, e)
			intent, plan := arc47Plan(t, root, e, reconciliationObserveOther)
			arc47Prepare(t, NewLedger(o), intent, plan)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			preview := reconciliationObservePreview(t, root, e, record, "recorded", "matching", "absent")
			owner := arc47Acquire(t, root, e)
			calls := 0
			var unchanged func()
			result, err := NewLedger(owner).applyReconciliationObserved(fixtureContext(t), preview, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
				calls++
				observed, err := observeReconciliation(ctx, repo, scope)
				if err != nil {
					return observed, err
				}
				path := filepath.Join(owner.ns.Root, "operations", record.OperationID+".json")
				switch kind {
				case "registry-inode":
					path = filepath.Join(owner.ns.Root, "operations", "checkouts.json")
				case "other-receipt-inode":
					path = filepath.Join(owner.ns.Root, "operations", reconciliationObserveOther+".json")
				case "hook-fence":
					createWrite(t, filepath.Join(repo.CommonDir, managedHookLockName), "", 0600)
				}
				if kind != "hook-fence" {
					reconciliationObserveReplace(t, path)
				}
				unchanged = reconciliationObserveUnchanged(t, root, e)
				return observed, nil
			})
			if calls != 1 || err != ErrStaleReceipt || result != (reconciliationResult{}) {
				t.Fatalf("scope drift published evidence: calls=%d result=%+v err=%v", calls, result, err)
			}
			unchanged()
			if after := arc47Read(t, owner, record.OperationID); !reflect.DeepEqual(after, record) {
				t.Fatal("failed observation changed parent receipt")
			}
		})
	}
}

func TestReconciliationObserveMalformedScopePreservesBytes(t *testing.T) {
	for _, kind := range []string{"partial-namespace", "unrelated-receipt", "registry-version", "namespace-version", "operations-replaced"} {
		t.Run(kind, func(t *testing.T) {
			root, e, o, record := reconciliationObservePrepared(t)
			if kind == "registry-version" {
				registryEnsure(t, o)
			}
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "partial-namespace":
				if err := os.Remove(filepath.Join(o.ns.CommonDir, ownerPinName)); err != nil {
					t.Fatal(err)
				}
			case "unrelated-receipt":
				createWrite(t, filepath.Join(o.ns.Root, "operations", reconciliationObserveOther+".json"), `{"version":999}`, 0600)
			case "registry-version", "namespace-version":
				path := filepath.Join(o.ns.Root, "operations", "checkouts.json")
				if kind == "namespace-version" {
					path = filepath.Join(o.ns.Root, "namespace.json")
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				changed := strings.Replace(string(data), `"version":1`, `"version":999`, 1)
				createWrite(t, path, changed, 0600)
				if kind == "namespace-version" {
					createWrite(t, filepath.Join(o.ns.CommonDir, ownerPinName), changed, 0600)
				}
			case "operations-replaced":
				path := filepath.Join(o.ns.Root, "operations")
				if err := os.Rename(path, path+".held"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			unchanged := reconciliationObserveUnchanged(t, root, e)
			calls := 0
			_, err := previewReconciliationObserved(fixtureContext(t), e, root, record.OperationID, reconciliationObserveAttempt, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
				calls++
				observed, err := observeReconciliation(ctx, repo, scope)
				return observed, err
			})
			if err != ErrStateBlocked || calls != 0 {
				t.Fatal("unsafe metadata reached observer or was repaired", calls, err)
			}
			unchanged()
		})
	}
}

func TestReconciliationObserveControlReplacementDuringGit(t *testing.T) {
	for _, part := range []string{"root", "operations", "manifest", "pin"} {
		t.Run(part, func(t *testing.T) {
			root, e, o, record := reconciliationObservePrepared(t)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			calls := 0
			var unchanged func()
			_, err := previewReconciliationObserved(fixtureContext(t), e, root, record.OperationID, reconciliationObserveAttempt, func(ctx context.Context, repo Repository, scope reconciliationScope) (reconciliationObservation, error) {
				if unchanged != nil {
					unchanged()
				}
				calls++
				observed, err := observeReconciliation(ctx, repo, scope)
				if err != nil {
					return observed, err
				}
				path := o.ns.Root
				switch part {
				case "operations":
					path = filepath.Join(path, "operations")
				case "manifest":
					path = filepath.Join(path, "namespace.json")
				case "pin":
					path = filepath.Join(repo.CommonDir, ownerPinName)
				}
				if part == "root" || part == "operations" {
					if err := os.Rename(path, path+".held"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				} else {
					reconciliationObserveReplace(t, path)
				}
				unchanged = reconciliationObserveUnchanged(t, root, e)
				return observed, nil
			})
			if part == "manifest" || part == "pin" {
				if err != ErrOperationBusy || calls != 3 {
					t.Fatal("control-file identity drift was not bounded", calls, err)
				}
			} else if err != ErrStateBlocked || calls != 1 {
				t.Fatal("directory identity replacement was not blocked", calls, err)
			}
			unchanged()
		})
	}
}

func TestReconciliationObserveClosedObservationAndIntent(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for _, value := range []string{"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64), strings.Repeat("a", 63) + "g"} {
		if reconciliationHash(value) {
			t.Fatalf("malformed hash accepted: %q", value)
		}
	}
	valid := reconciliationObservation{Registry: "recorded", Target: "matching", InventoryDigest: hash, HookFence: "absent"}
	for _, registry := range []string{"absent", "unregistered", "recorded", "retired", "", "unknown", "RECORDED"} {
		for _, target := range []string{"not_registered", "unavailable", "unproven", "matching", "changed", "replacement", "", "absent", "MATCHING"} {
			observation := valid
			observation.Registry, observation.Target = registry, target
			knownRegistry := registry == "absent" || registry == "unregistered" || registry == "recorded" || registry == "retired"
			knownTarget := target == "not_registered" || target == "unavailable" || target == "unproven" || target == "matching" || target == "changed" || target == "replacement"
			needsEvidence := target == "matching" || target == "changed" || target == "replacement"
			want := knownRegistry && knownTarget && (!needsEvidence || registry == "recorded" || registry == "retired")
			if target == "unproven" && (registry == "recorded" || registry == "retired") {
				want = false
			}
			if validReconciliationObservation(observation) != want {
				t.Fatalf("enum validation: %+v want=%v", observation, want)
			}
		}
	}
	review := reconciliationReview{Version: 1, NamespaceID: reconciliationObserveOther, RepoID: hash, OperationID: checkpointOperationID, AttemptID: reconciliationObserveAttempt, OriginalIntentDigest: hash, ExpectedRevision: 1, ReceiptIdentityDigest: hash, ReceiptDigest: hash, ScopeDigest: hash, Observation: valid}
	if _, err := reconciliationIntent(review); err != nil {
		t.Fatal("valid intent rejected", err)
	}
	for _, field := range []string{"version", "namespace", "repo", "operation", "attempt", "same-attempt", "revision-zero", "revision-max", "original", "identity", "receipt", "scope", "inventory", "fence", "uppercase-hash"} {
		t.Run(field, func(t *testing.T) {
			r := review
			switch field {
			case "version":
				r.Version = 2
			case "namespace":
				r.NamespaceID = ""
			case "repo":
				r.RepoID = ""
			case "operation":
				r.OperationID = ""
			case "attempt":
				r.AttemptID = ""
			case "same-attempt":
				r.AttemptID = r.OperationID
			case "revision-zero":
				r.ExpectedRevision = 0
			case "revision-max":
				r.ExpectedRevision = math.MaxUint64
			case "original":
				r.OriginalIntentDigest = ""
			case "identity":
				r.ReceiptIdentityDigest = ""
			case "receipt":
				r.ReceiptDigest = ""
			case "scope":
				r.ScopeDigest = ""
			case "inventory":
				r.Observation.InventoryDigest = ""
			case "fence":
				r.Observation.HookFence = "unknown"
			case "uppercase-hash":
				r.ScopeDigest = strings.Repeat("A", 64)
			}
			if _, err := reconciliationIntent(r); err != ErrOperationConflict {
				t.Fatal("invalid intent accepted", err)
			}
		})
	}
}

func TestReconciliationObserveReceiptSchemaIsClosedAndBounded(t *testing.T) {
	root, e, o, record := reconciliationObservePrepared(t)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	preview := reconciliationObservePreview(t, root, e, record, "absent", "not_registered", "absent")
	storedBefore, err := readNamespaceReceipt(o.ns, record.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	old, err := marshalState(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReceipt(o.ns, record.OperationID, StateFile{Data: old}); err != nil {
		t.Fatal("old receipt rejected", err)
	}
	record.Revision++
	record.LatestReconciliation = &reconciliationRecord{Review: preview.Review, IntentDigest: preview.IntentDigest, AppliedRevision: record.Revision, PublishingEpoch: reconciliationObserveOther}
	encoded, err := marshalState(record)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := json.Marshal(record.LatestReconciliation)
	if err != nil || len(entry) == 0 || len(entry)+len(`,"latest_reconciliation":`) > maxReconciliationBytes || maxReconciliationBytes != 4<<10 {
		t.Fatal("valid reconciliation entry does not fit reserved 4 KiB slot", len(entry), err)
	}
	if _, err := decodeReceipt(o.ns, record.OperationID, StateFile{Data: encoded}); err != nil {
		t.Fatal("valid observation receipt rejected", err)
	}
	base := string(encoded)
	observation, err := json.Marshal(preview.Review.Observation)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"unknown-record":      strings.Replace(base, `"latest_reconciliation":{`, `"latest_reconciliation":{"unknown":true,`, 1),
		"null-record":         strings.Replace(base, string(entry), `null`, 1),
		"null-observation":    strings.Replace(base, `"observation":`+string(observation), `"observation":null`, 1),
		"unknown-observation": strings.Replace(base, `"inventory_digest":`, `"unknown":true,"inventory_digest":`, 1),
		"duplicate-attempt":   strings.Replace(base, `"attempt_id":`, `"attempt_id":"`+reconciliationObserveAttempt+`","attempt_id":`, 1),
		"case-alias":          strings.Replace(base, `"attempt_id":`, `"ATTEMPT_ID":`, 1),
		"review-version":      strings.Replace(base, `"review":{"version":1`, `"review":{"version":2`, 1),
		"review-version-type": strings.Replace(base, `"review":{"version":1`, `"review":{"version":"1"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if raw == base {
				t.Fatal("schema mutation did not change input")
			}
			if _, err := decodeReceipt(o.ns, record.OperationID, StateFile{Data: []byte(raw)}); err != ErrStateBlocked {
				t.Fatal("malformed observation decoded", err)
			}
		})
	}
	// Pure decoding never publishes or upgrades the old receipt on disk.
	file, err := readNamespaceReceipt(o.ns, record.OperationID)
	if err != nil || !sameStateFile(file, storedBefore) {
		t.Fatal("schema validation rewrote legacy receipt", err)
	}
}

func TestReconciliationObservePublicPreviewRequiresDistinctAttempt(t *testing.T) {
	c := capabilities()
	if !reflect.DeepEqual(c.Actions, []string{"capabilities", "list", "open", "create", "remove", "operation.inspect", "operation.retry", "operation.reconcile"}) || !reflect.DeepEqual(c.PreviewActions, []string{"create", "remove", "operation.retry", "operation.reconcile"}) || !reflect.DeepEqual(c.ApplyActions, c.PreviewActions) {
		t.Fatalf("incorrect reviewed public capability arrays: %+v", c)
	}
	root, e, record := reconciliationObserveCreated(t)
	unchanged := reconciliationObserveUnchanged(t, root, e)
	req := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "observe"})
	req.OperationID = record.OperationID
	for _, attempt := range []string{"", record.OperationID, "not-an-attempt"} {
		req.AttemptID = attempt
		checkpointError(t, e.Handle(fixtureContext(t), req), "invalid_request")
	}
	req.AttemptID = reconciliationObserveAttempt
	r := e.Handle(fixtureContext(t), req)
	if r.Disposition != "preview" || r.Error != nil || r.Plan == nil || r.AttemptID == nil || *r.AttemptID != req.AttemptID || r.Receipt != nil || r.OwnerEpoch != nil {
		t.Fatalf("public observation preview: %+v", r)
	}
	evidence, err := decodePublicEvidence(*r.Plan)
	if err != nil || evidence.Observation == nil || evidence.Observation.Review.OperationID != record.OperationID || evidence.Observation.Review.AttemptID != req.AttemptID || evidence.Observation.Review.Observation.Target != "matching" {
		t.Fatalf("public observation lost reviewed identity: %+v %v", evidence, err)
	}
	unchanged()
}
