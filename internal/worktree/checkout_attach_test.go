//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCheckoutAttachReviewedInitialization(t *testing.T) {
	for _, mode := range []string{"absent", "existing", "seed", "main", "locked"} {
		t.Run(mode, func(t *testing.T) {
			root, e, _, manager := attachmentFixture(t)
			target := root
			if mode != "main" {
				target = filepath.Join(t.TempDir(), "linked")
				fixtureGit(t, root, "worktree", "add", "--detach", target)
			}
			if mode == "locked" {
				fixtureGit(t, root, "worktree", "lock", target)
			}
			if mode == "existing" {
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
			}
			selection := detailsSelection(t, root, target)
			if mode == "seed" {
				seed := filepath.Join(e.StateRoot, selection.RepositoryID)
				if err := os.MkdirAll(seed, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(seed, "preferences.json"), "{}\n", 0600)
			}
			before := removalAdmissionSnapshot(t, root, target, filepath.Dir(e.StateRoot), manager.Root())
			p, err := e.PrepareCheckoutAttach(fixtureContext(t), selection)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, target, filepath.Dir(e.StateRoot), manager.Root())) {
				t.Fatal("preview wrote files")
			}
			summary := p.Summary()
			if summary.InitLifecycle != (mode != "existing") || len(summary.Paths) != 2 || summary.StateRoot != e.StateRoot {
				t.Fatalf("bad review: %+v", summary)
			}
			summary.Paths[0].Path = "mutated"
			if p.Summary().Paths[0].Path == "mutated" {
				t.Fatal("summary aliases authority")
			}
			result, err := e.ApplyCheckoutAttach(fixtureContext(t), p)
			if err != nil || result.Disposition != "succeeded" || !result.ReleaseHealthy || result.MetadataInitialized != (mode != "existing") || result.MetadataUnconfirmed || !result.AttachmentAttempted {
				t.Fatalf("apply: %+v %v", result, err)
			}
			attachmentLinks(t, target, manager)
			ns, err := ObserveNamespace(fixtureContext(t), e, root)
			if err != nil {
				t.Fatal(err)
			}
			reg, _, records, _, err := readRegistryScope(ns)
			if err != nil || reg.ID != "" || len(reg.Entries) != 0 || len(records) != 0 {
				t.Fatalf("attach invented history: %+v %v", reg, err)
			}
			createAbsent(t, filepath.Join(selection.CommonDir, ownerLockName), filepath.Join(selection.CommonDir, managedHookLockName))
			if got, err := e.ApplyCheckoutAttach(fixtureContext(t), p); err == nil || got.Disposition != "refused" {
				t.Fatal("reused authority")
			}
			copied := *p
			if got, err := e.ApplyCheckoutAttach(fixtureContext(t), &copied); err == nil || got.Disposition != "refused" {
				t.Fatal("copied plan reused authority")
			}
		})
	}
}

func TestCheckoutAttachUnderLockPreflightAndUnsettledEvidence(t *testing.T) {
	t.Run("under-lock-preflight", func(t *testing.T) {
		root, e, _, _ := attachmentFixture(t)
		s := detailsSelection(t, root, root)
		p, err := e.PrepareCheckoutAttach(fixtureContext(t), s)
		if err != nil {
			t.Fatal(err)
		}
		hooks := checkoutAttachHooks{owner: secureIOHooks{fileSync: func(f *os.File) error {
			createWrite(t, filepath.Join(s.CommonDir, "info", "exclude"), "# raced review\n", 0600)
			return f.Sync()
		}}}
		got, err := e.applyCheckoutAttach(fixtureContext(t), p, hooks)
		if err == nil || got.Disposition != "refused" || got.MetadataInitialized || got.MetadataUnconfirmed || !got.ReleaseHealthy {
			t.Fatalf("stale admission initialized: %+v %v", got, err)
		}
		createAbsent(t, e.StateRoot, filepath.Join(s.CommonDir, ownerPinName), filepath.Join(s.CommonDir, ownerLockName), filepath.Join(s.CommonDir, managedHookLockName))
	})
	t.Run("unsettled-and-wrong-data-root", func(t *testing.T) {
		root, e, _, _ := attachmentFixture(t)
		original, plan := arc47Plan(t, root, e, checkpointOperationID)
		o, err := AcquireOwner(fixtureContext(t), e, root, true)
		if err != nil {
			t.Fatal(err)
		}
		arc47Prepare(t, NewLedger(o), original, plan)
		if err := o.Close(); err != nil {
			t.Fatal(err)
		}
		for _, engine := range []Engine{e, {StateRoot: e.StateRoot, DataRoot: e.DataRoot + "-wrong"}} {
			if _, err := engine.PrepareCheckoutAttach(fixtureContext(t), detailsSelection(t, root, root)); err == nil {
				t.Fatal("unsettled evidence accepted")
			}
		}
	})
}

func TestCheckoutAttachRefusesDriftAndForeignPlans(t *testing.T) {
	for _, mode := range []string{"source-ref", "target-ref", "id", "head", "parent", "exclude", "config", "source-replaced", "target-replaced", "foreign", "canceled", "busy", "partial", "wrong-state"} {
		t.Run(mode, func(t *testing.T) {
			root, e, _, manager := attachmentFixture(t)
			target := filepath.Join(t.TempDir(), "linked")
			fixtureGit(t, root, "worktree", "add", "--detach", target)
			s := detailsSelection(t, root, target)
			if mode == "source-ref" {
				s.SourceReference = "wrong"
			}
			if mode == "target-ref" {
				s.CheckoutRef = "wrong"
			}
			if mode == "id" {
				id := "wrong"
				s.CheckoutID = &id
			}
			if mode == "partial" {
				if err := os.MkdirAll(filepath.Join(e.StateRoot, s.RepositoryID), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "busy" {
				createWrite(t, filepath.Join(s.CommonDir, ownerLockName), "11111111-1111-4111-8111-111111111111\n", 0600)
			}
			if mode == "wrong-state" {
				o, err := AcquireOwner(fixtureContext(t), e, root, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := o.Close(); err != nil {
					t.Fatal(err)
				}
				e.StateRoot += "-other"
			}
			p, err := e.PrepareCheckoutAttach(fixtureContext(t), s)
			if mode == "source-ref" || mode == "target-ref" || mode == "id" || mode == "partial" || mode == "busy" || mode == "wrong-state" {
				if err == nil {
					t.Fatal("invalid preview accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx := fixtureContext(t)
			switch mode {
			case "head":
				fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "drift")
			case "parent":
				if err := os.Mkdir(filepath.Join(target, "local"), 0700); err != nil {
					t.Fatal(err)
				}
			case "exclude":
				createWrite(t, filepath.Join(s.CommonDir, "info", "exclude"), "# drift\n", 0600)
			case "config":
				createWrite(t, filepath.Join(root, ".env.new"), "fixture-only", 0600)
				if err := manager.Track(".env.new"); err != nil {
					t.Fatal(err)
				}
			case "source-replaced", "target-replaced":
				path := target
				if mode == "source-replaced" {
					path = root
				}
				if err := os.Rename(path, path+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "foreign":
				e.DataRoot += "-other"
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			result, err := e.ApplyCheckoutAttach(ctx, p)
			if err == nil || result.Disposition != "refused" || result.MetadataInitialized || result.MetadataUnconfirmed || result.AttachmentAttempted {
				t.Fatalf("drift accepted: %+v %v", result, err)
			}
			createAbsent(t, filepath.Join(s.CommonDir, ownerPinName))
		})
	}
	e := Engine{}
	if got, err := e.ApplyCheckoutAttach(context.Background(), nil); err == nil || got.Disposition != "refused" {
		t.Fatal("nil plan accepted")
	}
}

func TestCheckoutAttachOwnerReleaseAndInitializationUncertainty(t *testing.T) {
	for _, failure := range []string{"unlock", "initialize"} {
		t.Run(failure, func(t *testing.T) {
			root, e, _, _ := attachmentFixture(t)
			p, err := e.PrepareCheckoutAttach(fixtureContext(t), detailsSelection(t, root, root))
			if err != nil {
				t.Fatal(err)
			}
			hooks := secureIOHooks{}
			if failure == "unlock" {
				hooks.unlock = func(string) error { return errors.New("private failure not exported") }
			} else {
				hooks.initializing = func(Namespace) { createWrite(t, filepath.Join(root, ".git", ownerPinName), "partial", 0600) }
			}
			got, err := e.applyCheckoutAttach(fixtureContext(t), p, checkoutAttachHooks{owner: hooks})
			if err == nil || got.Disposition != "unknown" || got.ReleaseHealthy || got.ErrorCode != "checkout_attach_blocked" {
				t.Fatalf("uncertainty lost: %+v %v", got, err)
			}
			if failure == "initialize" && (!got.MetadataUnconfirmed || got.MetadataInitialized || got.AttachmentAttempted) {
				t.Fatalf("partial initialization misreported: %+v", got)
			}
			if failure == "unlock" && (!got.MetadataInitialized || got.MetadataUnconfirmed || !got.AttachmentAttempted) {
				t.Fatalf("confirmed initialization lost: %+v", got)
			}
		})
	}
}

func TestCheckoutAttachManagedMarkersFailClosed(t *testing.T) {
	for _, phase := range []string{"preview", "apply"} {
		t.Run(phase, func(t *testing.T) {
			root, e, _, _ := attachmentFixture(t)
			s := detailsSelection(t, root, root)
			var p *CheckoutAttachPlan
			var err error
			if phase == "apply" {
				p, err = e.PrepareCheckoutAttach(fixtureContext(t), s)
				if err != nil {
					t.Fatal(err)
				}
			}
			createWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "malformed managed marker", 0600)
			before := removalAdmissionSnapshot(t, root, filepath.Dir(e.StateRoot))
			if phase == "preview" {
				if _, err := e.PrepareCheckoutAttach(fixtureContext(t), s); err == nil {
					t.Fatal("managed marker accepted")
				}
			} else {
				got, err := e.ApplyCheckoutAttach(fixtureContext(t), p)
				if err == nil || got.Disposition != "refused" || got.MetadataInitialized || got.AttachmentAttempted {
					t.Fatalf("managed marker accepted: %+v %v", got, err)
				}
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, filepath.Dir(e.StateRoot))) {
				t.Fatal("refusal wrote files")
			}
		})
	}
}

func TestCheckoutAttachRegisteredIDKeepsExistingHistory(t *testing.T) {
	root, e, storage, m := attachmentFixture(t)
	request := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}))
	record := attachmentSucceeded(t, e.createReviewed(fixtureContext(t), request), "succeeded", 2)
	s := detailsSelection(t, root, record.Plan.Path)
	s.CheckoutID = &record.CheckoutID
	beforeState, beforePrivate := fixtureFiles(t, e.StateRoot), fixtureFiles(t, m.Root())
	p, err := e.PrepareCheckoutAttach(fixtureContext(t), s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Summary().InitLifecycle {
		t.Fatal("existing lifecycle disclosed as absent")
	}
	summary := p.Summary()
	*summary.Selection.CheckoutID = "mutated"
	if *p.Summary().Selection.CheckoutID != record.CheckoutID {
		t.Fatal("checkout ID aliases summary")
	}
	got, err := e.ApplyCheckoutAttach(fixtureContext(t), p)
	if err != nil || got.Disposition != "succeeded" || got.MetadataInitialized {
		t.Fatalf("existing registered target: %+v %v", got, err)
	}
	checkpointUnchanged(t, e.StateRoot, beforeState)
	checkpointUnchanged(t, m.Root(), beforePrivate)
	wrong := e
	wrong.DataRoot += "-other"
	if _, err := wrong.PrepareCheckoutAttach(fixtureContext(t), s); err == nil {
		t.Fatal("settled receipt data-root pin ignored")
	}
}

func TestCheckoutAttachCancellationAndHookRelease(t *testing.T) {
	for _, mode := range []string{"before-store", "after-store", "hook-release"} {
		t.Run(mode, func(t *testing.T) {
			root, e, _, _ := attachmentFixture(t)
			target := filepath.Join(t.TempDir(), "linked")
			fixtureGit(t, root, "worktree", "add", "--detach", target)
			p, err := e.PrepareCheckoutAttach(fixtureContext(t), detailsSelection(t, root, target))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(fixtureContext(t))
			defer cancel()
			hooks := checkoutAttachHooks{}
			switch mode {
			case "before-store":
				hooks.beforeAttachment = cancel
			case "after-store":
				hooks.afterAttachment = cancel
			case "hook-release":
				hooks.beforeRelease = func() {
					if err := os.Remove(filepath.Join(root, ".git", managedHookLockName)); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := e.applyCheckoutAttach(ctx, p, hooks)
			want := "unknown"
			if mode == "before-store" {
				want = "partial"
			}
			if err == nil || got.Disposition != want || !got.MetadataInitialized || got.MetadataUnconfirmed {
				t.Fatalf("bad interrupted result: %+v %v", got, err)
			}
			if got.AttachmentAttempted != (mode != "before-store") {
				t.Fatalf("incorrect effect report: %+v", got)
			}
			if mode == "hook-release" && got.ReleaseHealthy {
				t.Fatal("hook release failure ignored")
			}
		})
	}
}
