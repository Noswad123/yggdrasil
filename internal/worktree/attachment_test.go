//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/store"
)

const attachmentFixtureValue = "DUMMY_ARC47_PRIVATE_FIXTURE_ONLY"

func attachmentFixture(t *testing.T) (string, Engine, string, *store.Manager) {
	t.Helper()
	root, e, storage := checkpointFixture(t)
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "local", "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	createWrite(t, filepath.Join(root, ".env.arc47"), attachmentFixtureValue, 0600)
	createWrite(t, filepath.Join(root, "local", "directory", "entry"), attachmentFixtureValue, 0600)
	for _, name := range []string{".env.arc47", "local/directory"} {
		if err := m.Track(name); err != nil {
			t.Fatal(err)
		}
	}
	return root, e, storage, m
}

func attachmentRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func attachmentLinks(t *testing.T, target string, m *store.Manager) {
	t.Helper()
	for _, name := range []string{".env.arc47", "local/directory"} {
		path := filepath.Join(target, filepath.FromSlash(name))
		link, err := os.Readlink(path)
		if err != nil {
			t.Fatalf("missing private fixture link %s: %v", name, err)
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(path), link)
		}
		if filepath.Clean(link) != filepath.Join(m.Root(), "private", "files", filepath.FromSlash(name)) {
			t.Fatalf("link escaped approved mapping: %s", name)
		}
		if name == "local/directory" {
			path = filepath.Join(path, "entry")
		}
		if string(attachmentRead(t, path)) != attachmentFixtureValue {
			t.Fatal("private fixture did not attach intact")
		}
	}
}

func attachmentSucceeded(t *testing.T, r Response, state string, links int) Receipt {
	t.Helper()
	if r.Disposition != "succeeded" || r.Error != nil || r.Historical || r.Receipt == nil || r.Checkout == nil || r.Checkout.CheckoutID == nil {
		t.Fatalf("attachment did not succeed: error=%+v phases=%+v receipt=%+v", r.Error, r.Phases, r.Receipt)
	}
	record := *r.Receipt
	if record.Status != "complete" || record.PendingPhase != "" || record.Phases.Git.State != "succeeded" || record.Phases.Attachment.State != state || record.Phases.Setup.State != "not_requested" || record.Phases.Presentation.State != "not_attempted" {
		t.Fatalf("incorrect attachment phases: %+v", record)
	}
	effects := record.AttachmentEffects
	if effects == nil || effects.LinksCreated != links || effects.Changed != (links != 0) || !effects.ReleaseHealthy {
		t.Fatalf("incorrect observed attachment effects: %+v", effects)
	}
	wire, err := json.Marshal(r)
	if err != nil || bytes.Contains(wire, []byte(attachmentFixtureValue)) {
		t.Fatal("response leaked private fixture contents or failed to marshal", err)
	}
	return record
}

func attachmentPartial(t *testing.T, r Response, code string) {
	t.Helper()
	if r.Disposition != "partial" || r.Error == nil || r.Error.Code != code || r.Receipt == nil || r.Receipt.Phases.Git.State != "succeeded" || r.Receipt.Phases.Attachment.State != "failed" || r.Receipt.CheckoutID == "" || r.Receipt.PendingPhase != "" {
		t.Fatalf("attachment failure lost known Git success: %+v", r)
	}
	if effects := r.Receipt.AttachmentEffects; effects != nil && (effects.Changed || effects.LinksCreated != 0 || !effects.ReleaseHealthy) {
		t.Fatalf("pre-effect failure overstated effects: %+v", effects)
	}
}

func TestARC47AttachmentConfiguredCreatePersistsConsentBeforeGit(t *testing.T) {
	root, e, storage, m := attachmentFixture(t)
	configPath := filepath.Join(m.Root(), "config.json")
	config := attachmentRead(t, configPath)
	beforePrivate := fixtureFiles(t, m.Root())
	history, err := m.History()
	if err != nil {
		t.Fatal(err)
	}
	expected, err := store.CaptureAttachmentConsent(fixtureContext(t), root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "attached")}))
	var owner *Owner
	beforeGit := 0
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		configureOwner: func(o *Owner) { owner = o },
		beforeGit: func() {
			beforeGit++
			pending := arc47Read(t, owner, req.OperationID)
			if pending.PendingPhase != "git" || pending.AttachmentConsent == nil || *pending.AttachmentConsent != expected || !pending.AttachmentConsent.Initialized || pending.AttachmentConsent.ConfigDigest != expected.ConfigDigest || pending.AttachmentConsent.CommonIdentity != owner.ns.CommonIdentity {
				t.Fatalf("consent not durable in expected namespace before Git: %+v", pending)
			}
			createAbsent(t, req.Plan.Path, filepath.Join(m.Root(), "lock"))
		},
	})
	record := attachmentSucceeded(t, r, "succeeded", 2)
	if beforeGit != 1 || record.AttachmentConsent == nil || *record.AttachmentConsent != expected {
		t.Fatal("creation changed or omitted admitted consent")
	}
	attachmentLinks(t, root, m)
	attachmentLinks(t, req.Plan.Path, m)
	if !bytes.Equal(config, attachmentRead(t, configPath)) {
		t.Fatal("attachment rewrote allowlist")
	}
	afterHistory, err := m.History()
	if err != nil || !reflect.DeepEqual(history, afterHistory) {
		t.Fatal("attachment created/imported a private snapshot", err)
	}
	checkpointUnchanged(t, m.Root(), beforePrivate)
	createAbsent(t, filepath.Join(root, ".git", managedHookLockName))
}

func TestARC47AttachmentAlreadyAttachedReportsActualEffects(t *testing.T) {
	root, e, storage, m := attachmentFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "attached")}))
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAttachment: func() {
		if err := os.MkdirAll(filepath.Join(req.Plan.Path, "local"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".env.arc47", "local/directory"} {
			if err := os.Symlink(filepath.Join(m.Root(), "private", "files", filepath.FromSlash(name)), filepath.Join(req.Plan.Path, filepath.FromSlash(name))); err != nil {
				t.Fatal(err)
			}
		}
	}})
	attachmentSucceeded(t, r, "already_attached", 0)
	attachmentLinks(t, req.Plan.Path, m)
}

func TestARC47AttachmentPublicPreviewDoesNotConsumeAllowlist(t *testing.T) {
	root, e, storage, m := attachmentFixture(t)
	// A malformed allowlist makes accidental capture visible without live state.
	createWrite(t, filepath.Join(m.Root(), "config.json"), "not a private configuration\n", 0600)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	req := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "preview-only")})
	r := e.Handle(fixtureContext(t), req)
	checkpointPlan(t, r)
	if r.Receipt != nil {
		t.Fatal("public preview captured attachment admission")
	}
	caps := e.Handle(fixtureContext(t), checkpointRequest(t, root, "capabilities", struct{}{}))
	if caps.Error != nil || caps.Capabilities == nil || !reflect.DeepEqual(caps.Capabilities.ApplyActions, []string{"create", "remove", "operation.retry", "operation.reconcile"}) || caps.Capabilities.PresentationAdapters == nil || len(caps.Capabilities.PresentationAdapters) != 0 {
		t.Fatal("reviewed public actions or default adapter capabilities differ")
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	createAbsent(t, e.StateRoot, r.Plan.Path)
}

func TestARC47AttachmentHistoricalReplayDoesNotRecaptureChangedConfig(t *testing.T) {
	root, e, storage, m := attachmentFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "attached")}))
	first := attachmentSucceeded(t, e.createReviewed(fixtureContext(t), req), "succeeded", 2)
	createWrite(t, filepath.Join(root, ".env.arc47-later"), "DUMMY_LATER_MAPPING", 0600)
	if err := m.Track(".env.arc47-later"); err != nil {
		t.Fatal(err)
	}
	var params CreateParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		t.Fatal(err)
	}
	intent, hash, err := e.originalIntent(req, params)
	if err != nil || hash != first.IntentDigest || !reflect.DeepEqual(intent, first.Intent) || intent.DataRoot != e.DataRoot {
		t.Fatal("private configuration entered original intent", err)
	}
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	unexpected := func() { t.Fatal("historical replay recaptured/admitted effects") }
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: unexpected, beforeGit: unexpected, beforeAttachment: unexpected, run: func(context.Context, Repository, Plan) gitCreateResult {
		t.Fatal("historical replay ran Git")
		return gitCreateResult{}
	}})
	if !r.Historical || r.Disposition != "succeeded" || r.Error != nil || r.Receipt == nil || !reflect.DeepEqual(first, *r.Receipt) {
		t.Fatalf("historical consent was refreshed: %+v", r)
	}
	createAbsent(t, filepath.Join(req.Plan.Path, ".env.arc47-later"))
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func attachmentDrift(t *testing.T, e Engine, m *store.Manager, kind string) {
	t.Helper()
	path := filepath.Join(m.Root(), "config.json")
	switch kind {
	case "config-bytes":
		createWrite(t, path, string(attachmentRead(t, path))+"\n", 0600)
	case "config-identity":
		data := attachmentRead(t, path)
		if err := os.Rename(path, path+".retained"); err != nil {
			t.Fatal(err)
		}
		createWrite(t, path, string(data), 0600)
	case "data-root":
		if err := os.Rename(e.DataRoot, e.DataRoot+".retained"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(e.DataRoot, 0700); err != nil {
			t.Fatal(err)
		}
	case "metadata-mode":
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
	case "metadata-shape":
		if err := os.Rename(path, path+".retained"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown drift fixture", kind)
	}
}

func TestARC47AttachmentDriftBeforeAcquireHasNoNamespaceOrGit(t *testing.T) {
	for _, kind := range []string{"config-bytes", "config-identity", "data-root", "metadata-mode", "metadata-shape"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, m := attachmentFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var beforeRepo, beforeStorage map[string]string
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				beforeAcquire: func() {
					attachmentDrift(t, e, m, kind)
					beforeRepo, beforeStorage = fixtureFiles(t, root), fixtureFiles(t, storage)
				},
				beforeGit: func() { t.Fatal("drift reached Git boundary") },
				run: func(context.Context, Repository, Plan) gitCreateResult {
					t.Fatal("drift started native Git")
					return gitCreateResult{}
				},
			})
			code := "plan_changed"
			if kind == "metadata-mode" || kind == "metadata-shape" {
				code = "attachment_unavailable"
			}
			checkpointError(t, r, code)
			createAbsent(t, e.StateRoot, req.Plan.Path, filepath.Join(root, ".git", ownerLockName), filepath.Join(root, ".git", ownerPinName), filepath.Join(root, ".git", managedHookLockName))
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestARC47AttachmentDriftBeforeGitCannotStartNativeEffect(t *testing.T) {
	for _, kind := range []string{"config-bytes", "config-identity", "data-root", "metadata-mode", "metadata-shape"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, m := attachmentFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				beforeGit: func() { attachmentDrift(t, e, m, kind) },
				run: func(context.Context, Repository, Plan) gitCreateResult {
					t.Fatal("drift started native Git")
					return gitCreateResult{}
				},
			})
			if kind == "data-root" {
				// The owner fenced the old data-root object. Replacing it also
				// blocks a new metadata acknowledgement; do not weaken that fence
				// merely because this test knows no native call was issued.
				if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" || r.Receipt == nil || r.Receipt.PendingPhase != "git" || r.Receipt.Phases.Attachment.State != "not_attempted" {
					t.Fatalf("replaced owner scope was adopted: %+v", r)
				}
			} else if r.Disposition != "partial" || r.Error == nil || r.Error.Code != "pre_execution_guard_changed" || r.Receipt == nil || r.Receipt.PendingPhase != "" || r.Receipt.Phases.Git.State != "failed" || r.Receipt.Phases.Attachment.State != "not_attempted" || r.Receipt.CheckoutID != "" {
				t.Fatalf("pre-Git drift falsely started or lost known failure: %+v", r)
			}
			createAbsent(t, req.Plan.Path, filepath.Join(root, ".git", managedHookLockName))
		})
	}
}

func TestARC47AttachmentPostGitDriftPreservesCheckoutWithoutPrivateEffects(t *testing.T) {
	for _, kind := range []string{"config-bytes", "config-identity", "data-root", "foreign-lock", "target-incarnation"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, m := attachmentFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var beforePrivate, replacement map[string]string
			privateRoot := m.Root()
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAttachment: func() {
				switch kind {
				case "foreign-lock":
					createWrite(t, filepath.Join(m.Root(), "lock"), "foreign-owned-fixture-lock", 0600)
				case "target-incarnation":
					marker := attachmentRead(t, filepath.Join(req.Plan.Path, ".git"))
					if err := os.Rename(req.Plan.Path, req.Plan.Path+".retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(req.Plan.Path, 0700); err != nil {
						t.Fatal(err)
					}
					createWrite(t, filepath.Join(req.Plan.Path, ".git"), string(marker), 0600)
					createWrite(t, filepath.Join(req.Plan.Path, "user-file"), "DUMMY_REPLACEMENT", 0600)
					replacement = fixtureFiles(t, req.Plan.Path)
				default:
					attachmentDrift(t, e, m, kind)
				}
				if kind == "data-root" {
					privateRoot = filepath.Join(e.DataRoot+".retained", filepath.Base(m.Root()))
				}
				beforePrivate = fixtureFiles(t, privateRoot)
			}})
			code := "attachment_consent_changed"
			if kind == "foreign-lock" {
				code = "attachment_busy"
			}
			if kind == "target-incarnation" {
				code = "attachment_target_changed"
			}
			if kind == "data-root" {
				if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" || r.Receipt == nil || r.Receipt.Phases.Git.State != "succeeded" || r.Receipt.Phases.Attachment.State != "not_attempted" {
					t.Fatalf("known Git evidence or replaced-scope fence lost: %+v", r)
				}
			} else {
				attachmentPartial(t, r, code)
			}
			createAbsent(t, filepath.Join(req.Plan.Path, ".env.arc47"), filepath.Join(req.Plan.Path, "local", "directory"))
			if kind == "data-root" {
				entries, err := os.ReadDir(e.DataRoot)
				if err != nil || len(entries) != 0 {
					t.Fatal("attachment redirected into replacement data root", err)
				}
			}
			checkpointUnchanged(t, privateRoot, beforePrivate)
			if kind == "target-incarnation" {
				checkpointUnchanged(t, req.Plan.Path, replacement)
				createAbsent(t, filepath.Join(req.Plan.Path+".retained", ".env.arc47"))
			} else if checkout := registryCheckout(t, root, req.Plan.Path); checkout.Head != req.Plan.BaseCommit {
				t.Fatal("known successful checkout was removed or changed")
			}
		})
	}
}

func TestARC47AttachmentConflictsNeverOverwriteUserContent(t *testing.T) {
	for _, kind := range []string{"tracked-file", "directory-user-file"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, m := attachmentFixture(t)
			if kind == "tracked-file" {
				if err := os.Remove(filepath.Join(root, ".env.arc47")); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(root, ".env.arc47"), "DUMMY_TRACKED_CONTENT", 0600)
				// Only the synthetic checkout file enters Git, not private store data.
				fixtureGit(t, root, "add", "-f", ".env.arc47")
				fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "-m", "synthetic tracked mapping conflict")
			}
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var beforeTarget map[string]string
			beforePrivate := fixtureFiles(t, m.Root())
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAttachment: func() {
				if kind == "directory-user-file" {
					if err := os.MkdirAll(filepath.Join(req.Plan.Path, "local", "directory"), 0700); err != nil {
						t.Fatal(err)
					}
					createWrite(t, filepath.Join(req.Plan.Path, "local", "directory", "user-file"), "DUMMY_USER_CONTENT", 0600)
				}
				beforeTarget = fixtureFiles(t, req.Plan.Path)
			}})
			attachmentPartial(t, r, "attachment_blocked")
			checkpointUnchanged(t, req.Plan.Path, beforeTarget)
			checkpointUnchanged(t, m.Root(), beforePrivate)
			if checkout := registryCheckout(t, root, req.Plan.Path); checkout.Head != req.Plan.BaseCommit {
				t.Fatal("conflict discarded successful checkout")
			}
		})
	}
}

func TestARC47AttachmentReplacedConsentReceiptCannotAuthorizePrivateEffects(t *testing.T) {
	for _, kind := range []string{"same-bytes", "malformed"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, m := attachmentFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var owner *Owner
			beforePrivate := fixtureFiles(t, m.Root())
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				configureOwner: func(o *Owner) { owner = o },
				beforeAttachment: func() {
					path := filepath.Join(owner.ns.Root, "operations", req.OperationID+".json")
					data := attachmentRead(t, path)
					if err := os.Rename(path, filepath.Join(storage, "retained-consent-receipt")); err != nil {
						t.Fatal(err)
					}
					if kind == "malformed" {
						data = []byte("malformed fixture receipt\n")
					}
					createWrite(t, path, string(data), 0600)
				},
			})
			createAbsent(t, filepath.Join(req.Plan.Path, ".env.arc47"), filepath.Join(req.Plan.Path, "local", "directory"))
			checkpointUnchanged(t, m.Root(), beforePrivate)
			if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" || owner == nil || !owner.poisoned {
				t.Fatalf("replaced consent receipt falsely finalized or unlocked: %+v", r)
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
				t.Fatal("lost receipt released lifecycle fence", err)
			}
		})
	}
}
