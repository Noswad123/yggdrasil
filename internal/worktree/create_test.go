//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/store"
)

func createRequest(t *testing.T, e Engine, req Request) Request {
	t.Helper()
	// Internal coordinator tests consume the storage plan, not the public saved-
	// review transport wrapper. Public workflow tests cover that wrapper separately.
	snapshot, err := Discover(fixtureContext(t), req.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = e.registryView(fixtureContext(t), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var params CreateParams
	if err := strictJSON(req.Params, &params); err != nil {
		t.Fatal(err)
	}
	preview := e.createPreview(fixtureContext(t), req, snapshot, params)
	if preview.Disposition != "preview" || preview.Error != nil || preview.Plan == nil {
		t.Fatalf("internal storage preview: %+v", preview)
	}
	plan := *preview.Plan
	req.Apply, req.Plan = true, &plan
	req.Expected = &Expected{RepoID: plan.RepoID, InventoryRevision: plan.InventoryRevision, PlanDigest: plan.Digest}
	return req
}

func createWrite(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func createAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected absent fixture path %q: %v", path, err)
		}
	}
}

func createInstallHook(t *testing.T, root, storage, body string) string {
	t.Helper()
	hooks := filepath.Join(storage, "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	createWrite(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\nset -eu\n"+body+"\n", 0700)
	fixtureGit(t, root, "config", "core.hooksPath", hooks)
	return hooks
}

func createQuote(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'" }

func createCompleted(t *testing.T, r Response) Receipt {
	t.Helper()
	if r.Disposition != "succeeded" || r.Error != nil || r.Historical || r.Checkout == nil || r.Checkout.CheckoutID == nil || r.Receipt == nil {
		t.Fatalf("creation did not succeed: %+v", r)
	}
	record := *r.Receipt
	if record.Status != "complete" || record.PendingPhase != "" || record.Phases.Git.State != "succeeded" || record.Phases.Attachment.State != "unconfigured" || record.Phases.Setup.State != "not_requested" || record.Phases.Presentation.State != "not_attempted" || record.CheckoutID != *r.Checkout.CheckoutID || record.CheckoutID != record.ProposedCheckoutID || record.CheckoutRef != r.Checkout.CheckoutRef {
		t.Fatalf("overstated or inconsistent creation evidence: %+v", record)
	}
	return record
}

func TestCreateReviewedNewAndExistingExactBase(t *testing.T) {
	for _, mode := range []string{"new", "existing"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			base := fixtureGit(t, root, "rev-parse", "HEAD")
			if mode == "existing" {
				fixtureGit(t, root, "branch", "topic", base)
			}
			fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "new source HEAD")
			createWrite(t, filepath.Join(root, "staged"), "staged fixture\n", 0600)
			fixtureGit(t, root, "add", "staged")
			createWrite(t, filepath.Join(root, "staged"), "dirty fixture\n", 0600)
			createWrite(t, filepath.Join(root, "untracked"), "untracked fixture\n", 0600)
			sourceHead := fixtureGit(t, root, "rev-parse", "HEAD")
			index, err := os.ReadFile(filepath.Join(root, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			params := CreateParams{BranchMode: mode, Branch: "topic", Path: filepath.Join(storage, "checkout")}
			if mode == "new" {
				params.Base = base
				params.Path = filepath.Join(storage, "not-created", "nested", "checkout")
			}
			req := createRequest(t, e, checkpointRequest(t, root, "create", params))
			createAbsent(t, params.Path, e.DataRoot, e.StateRoot)
			// Internal storage plans lack the evidence required by public apply.
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			checkpointError(t, e.Handle(fixtureContext(t), req), "operation_conflict")
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			var owner *Owner
			var proposed, registryID string
			calls := 0
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				configureOwner: func(o *Owner) { owner = o },
				beforeGit: func() {
					calls++
					file, err := readNamespaceReceipt(owner.ns, req.OperationID)
					if err != nil {
						t.Fatal(err)
					}
					pending, err := decodeReceipt(owner.ns, req.OperationID, file)
					if err != nil || pending.PendingPhase != "git" || pending.CheckoutID != "" || !uuidPattern.MatchString(pending.ProposedCheckoutID) {
						t.Fatalf("proposal not durable before Git: %+v %v", pending, err)
					}
					proposed, registryID = pending.ProposedCheckoutID, pending.RegistryID
					createAbsent(t, params.Path)
				},
			})
			record := createCompleted(t, r)
			if calls != 1 || record.CheckoutID != proposed || record.RegistryID != registryID || r.Checkout.Head != base || r.Checkout.Branch != "topic" || r.Checkout.Path != params.Path {
				t.Fatal("creation lost pinned base, path, branch, or pre-Git identity")
			}
			registry, err := ObserveRegistry(fixtureContext(t), e, root)
			if err != nil || len(registry.Entries) != 1 || registry.ID != registryID || registry.Entries[0].ID != proposed || registry.Entries[0].CheckoutRef != r.Checkout.CheckoutRef {
				t.Fatalf("registry does not match receipt: %+v %v", registry, err)
			}
			physical := checkpointOpen(t, e, root, params.Path)
			if physical.CheckoutRef != record.CheckoutRef || physical.CheckoutID == nil || *physical.CheckoutID != proposed {
				t.Fatal("physical checkout not qualified by registry")
			}
			opened := e.Handle(fixtureContext(t), checkpointRequest(t, root, "open", OpenParams{CheckoutID: proposed}))
			if opened.Error != nil || opened.Checkout == nil || opened.Checkout.Path != params.Path {
				t.Fatalf("open UUID: %+v", opened)
			}
			listed := e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{}))
			if listed.Error != nil || listed.Page == nil || len(listed.Page.Items) != 2 {
				t.Fatalf("list created checkout: %+v", listed)
			}
			found := false
			for _, c := range listed.Page.Items {
				if c.CheckoutID != nil && *c.CheckoutID == proposed && c.CheckoutRef == record.CheckoutRef {
					found = true
				}
			}
			if !found {
				t.Fatal("list dropped created UUID")
			}
			if fixtureGit(t, root, "rev-parse", "HEAD") != sourceHead || fixtureGit(t, root, "symbolic-ref", "HEAD") != "refs/heads/main" {
				t.Fatal("source branch/HEAD changed")
			}
			afterIndex, err := os.ReadFile(filepath.Join(root, ".git", "index"))
			if err != nil || !bytes.Equal(index, afterIndex) {
				t.Fatal("source index changed", err)
			}
			for name, want := range map[string]string{"staged": "dirty fixture\n", "untracked": "untracked fixture\n"} {
				data, err := os.ReadFile(filepath.Join(root, name))
				if err != nil || string(data) != want {
					t.Fatal("source dirty content changed", err)
				}
			}
			createAbsent(t, e.DataRoot)
		})
	}
}

func TestCreateReviewedHistoricalReplayIgnoresOldPlanAndNewStore(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}))
	first := createCompleted(t, e.createReviewed(fixtureContext(t), req))
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance")
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	// Same original intent, deliberately nonsensical reviewed observations.
	req.Plan = &Plan{Warnings: []string{}}
	req.Expected = &Expected{}
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	unexpected := func() { t.Fatal("historical replay reached mutation hook") }
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: unexpected, beforeGit: unexpected, run: func(context.Context, Repository, Plan) gitCreateResult {
		t.Fatal("historical replay invoked Git")
		return gitCreateResult{}
	}})
	if !r.Historical || r.Error != nil || r.Disposition != "succeeded" || r.Receipt == nil || !reflect.DeepEqual(first, *r.Receipt) {
		t.Fatalf("not original historical evidence: %+v", r)
	}
	changed := req
	changed.Params, err = json.Marshal(CreateParams{BranchMode: "new", Branch: "changed", Path: first.Plan.Path})
	if err != nil {
		t.Fatal(err)
	}
	checkpointError(t, e.createReviewed(fixtureContext(t), changed), "operation_conflict")
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestCreateReviewedLostOrReplacedEvidenceCannotStartGit(t *testing.T) {
	for _, kind := range []string{"missing-receipt", "replaced-receipt", "replaced-registry"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			params := CreateParams{BranchMode: "new", Path: filepath.Join(storage, "must-not-exist")}
			req := createRequest(t, e, checkpointRequest(t, root, "create", params))
			var owner *Owner
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				configureOwner: func(o *Owner) { owner = o },
				beforeGit: func() {
					name := req.OperationID + ".json"
					if kind == "replaced-registry" {
						name = "checkouts.json"
					}
					path := filepath.Join(owner.ns.Root, "operations", name)
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(path, filepath.Join(t.TempDir(), "prior-evidence")); err != nil {
						t.Fatal(err)
					}
					if kind != "missing-receipt" {
						if err := os.WriteFile(path, data, 0600); err != nil {
							t.Fatal(err)
						}
					}
				},
			})
			createAbsent(t, params.Path)
			if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" {
				t.Fatal("lost execution evidence was not fenced", r.Error)
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
				t.Fatal("lost evidence released ownership fence", err)
			}
		})
	}
}

func TestCreateReviewedEnvironmentDriftRefusesBeforePersistentAdmission(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	params := CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}
	req := createRequest(t, e, checkpointRequest(t, root, "create", params))
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: func() { t.Setenv("GIT_CONFIG_COUNT", "1") }})
	if r.Disposition != "refused" || r.Error == nil || r.Error.Code != "operation_conflict" {
		t.Fatal("bad environment consumed the operation", r.Error)
	}
	createAbsent(t, e.StateRoot, e.DataRoot, params.Path, filepath.Join(root, ".git", ownerLockName), filepath.Join(root, ".git", ownerPinName))
	if err := os.Unsetenv("GIT_CONFIG_COUNT"); err != nil {
		t.Fatal(err)
	}
	createCompleted(t, e.createReviewed(fixtureContext(t), req))
}

func TestCreateReviewedHookCannotErasePendingEvidenceAndUnlock(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	s, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	id := checkpointOperationID
	receiptPath := filepath.Join(e.StateRoot, s.Repository.ID, "operations", id+".json")
	createInstallHook(t, root, storage, "rm -f "+createQuote(receiptPath))
	params := CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}
	req := createRequest(t, e, checkpointRequest(t, root, "create", params))
	r := e.createReviewed(fixtureContext(t), req)
	if _, err := os.Stat(params.Path); err != nil {
		t.Fatal("fixture did not reach native creation", err)
	}
	if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" {
		t.Fatal("lost evidence was falsely finalized", r.Error)
	}
	if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
		t.Fatal("effect without receipt lost its common fence", err)
	}
}

func TestCreateReviewedStaleAdmissionIsZeroWrite(t *testing.T) {
	for _, kind := range []string{"HEAD", "edited-plan", "base", "parent", "under-fence-HEAD"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			parent := filepath.Join(storage, "parent")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			params := CreateParams{BranchMode: "new", Path: filepath.Join(parent, "target")}
			if kind == "base" {
				fixtureGit(t, root, "branch", "base")
				fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "independent base target")
				params.Base = "base"
			}
			req := createRequest(t, e, checkpointRequest(t, root, "create", params))
			advance := func() {
				fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "advance")
			}
			hooks := createHooks{beforeGit: func() { t.Fatal("stale request reached beforeGit") }}
			switch kind {
			case "HEAD":
				advance()
			case "edited-plan":
				req.Plan.Branch = "edited"
			case "base":
				fixtureGit(t, root, "branch", "-f", "base", "HEAD")
			case "parent":
				if err := os.Rename(parent, parent+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
			case "under-fence-HEAD":
				hooks.beforeAcquire = advance
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			if kind == "under-fence-HEAD" {
				hooks.beforeAcquire = func() { advance(); beforeRepo = fixtureFiles(t, root) }
			} else {
				hooks.beforeAcquire = func() { t.Fatal("first read guard did not refuse") }
			}
			checkpointError(t, e.createReviewedWithHooks(fixtureContext(t), req, hooks), "plan_changed")
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			createAbsent(t, e.StateRoot, e.DataRoot, params.Path, filepath.Join(root, ".git", ownerPinName), filepath.Join(root, ".git", ownerLockName))
		})
	}
}

func TestCreateReviewedUnsafeStoreAlwaysRefused(t *testing.T) {
	for _, kind := range []string{"empty", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			storeRoot := filepath.Join(e.DataRoot, req.Plan.RepoID)
			if err := os.MkdirAll(e.DataRoot, 0700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "empty":
				if err := os.Mkdir(storeRoot, 0700); err != nil {
					t.Fatal(err)
				}
			case "file":
				createWrite(t, storeRoot, "synthetic unsafe fixture", 0600)
			case "symlink":
				if err := os.Symlink(storage, storeRoot); err != nil {
					t.Fatal(err)
				}
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: func() { t.Fatal("existing store reached acquisition") }, beforeGit: func() { t.Fatal("existing store reached Git") }})
			checkpointError(t, r, "attachment_unavailable")
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			createAbsent(t, e.StateRoot, req.Plan.Path)
		})
	}
}

func TestCreateReviewedStoreAppearsBeforeGit(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	storeRoot := filepath.Join(e.DataRoot, req.Plan.RepoID)
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		beforeGit: func() {
			if err := os.MkdirAll(storeRoot, 0700); err != nil {
				t.Fatal(err)
			}
		},
		run: func(context.Context, Repository, Plan) gitCreateResult {
			t.Fatal("store race started Git")
			return gitCreateResult{}
		},
	})
	if r.Disposition != "partial" || r.Error == nil || r.Error.Code != "pre_execution_guard_changed" || r.Receipt == nil || r.Receipt.Phases.Git.State != "failed" || r.Receipt.CheckoutID != "" || r.Receipt.PendingPhase != "" {
		t.Fatalf("pre-start store race: %+v", r)
	}
	createAbsent(t, req.Plan.Path)
	if got := fixtureGit(t, root, "worktree", "list", "--porcelain"); strings.Contains(got, req.Plan.Path) {
		t.Fatal("store race created checkout")
	}
}

func TestCreateReviewedNativeHooksAndBoundedOutput(t *testing.T) {
	for _, kind := range []string{"success", "large-output", "nonzero", "store-appears"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			marker := filepath.Join(storage, "hook-marker")
			body := "printf 'once\\n' >> " + createQuote(marker)
			storeRoot := ""
			if kind == "large-output" {
				body += "\ni=0\nwhile [ \"$i\" -lt 3000 ]; do\n printf '%s\\n' 'fatal: harmless fixture output, not a semantic result'\n printf '%s\\n' 'error: harmless fixture stderr, not a semantic result' >&2\n i=$((i + 1))\ndone"
			}
			if kind == "nonzero" {
				body += "\nexit 7"
			}
			if kind == "store-appears" {
				s, err := Discover(fixtureContext(t), root)
				if err != nil {
					t.Fatal(err)
				}
				storeRoot = filepath.Join(e.DataRoot, s.Repository.ID)
				// A directory named config.json must never be parsed/imported.
				body += "\nmkdir -p " + createQuote(filepath.Join(storeRoot, "config.json"))
			}
			createInstallHook(t, root, storage, body)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var native gitCreateResult
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{run: func(ctx context.Context, repo Repository, plan Plan) gitCreateResult {
				native = runCreateGit(ctx, repo, plan)
				return native
			}})
			if !native.Started || !native.Reaped || native.Canceled || native.PipeUncertain || native.OutputTruncated != (kind == "large-output") {
				t.Fatalf("native result: %+v", native)
			}
			if kind == "success" || kind == "large-output" {
				createCompleted(t, r)
			} else if kind == "store-appears" {
				if r.Disposition != "partial" || r.Error == nil || r.Error.Code != "attachment_consent_changed" || r.Receipt == nil || r.Receipt.Phases.Git.State != "succeeded" || r.Receipt.Phases.Attachment.State != "failed" || r.Receipt.CheckoutID == "" || r.Receipt.PendingPhase != "" {
					t.Fatalf("post-Git store race: %+v", r)
				}
				entries, err := os.ReadDir(storeRoot)
				if err != nil || len(entries) != 1 || entries[0].Name() != "config.json" || !entries[0].IsDir() {
					t.Fatal("store was imported or altered", err)
				}
			} else {
				if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "git_command_failed_after_registration" || r.Receipt == nil || r.Receipt.CheckoutID == "" || r.Receipt.CheckoutRef == "" || r.Receipt.Status != "uncertain" || r.Receipt.PendingPhase != "git" || r.Receipt.Phases.Attachment.State != "not_attempted" {
					t.Fatalf("nonzero hook lost positive checkout/unknown Git evidence: %+v", r)
				}
			}
			registry, err := ObserveRegistry(fixtureContext(t), e, root)
			if err != nil || len(registry.Entries) != 1 || r.Receipt == nil || registry.Entries[0].ID != r.Receipt.ProposedCheckoutID || registry.Entries[0].CheckoutRef != r.Receipt.CheckoutRef {
				t.Fatalf("native checkout registration: %+v %v", registry, err)
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			replay := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeGit: func() { t.Fatal("hook replayed") }})
			if !replay.Historical || replay.Disposition != r.Disposition || replay.Receipt == nil || !reflect.DeepEqual(*replay.Receipt, *r.Receipt) {
				t.Fatalf("hook result automatically retried: %+v", replay)
			}
			if kind == "nonzero" {
				next := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "other", Path: filepath.Join(storage, "other")})
				next.OperationID = arc47OtherOperation
				next = createRequest(t, e, next)
				checkpointError(t, e.createReviewedWithHooks(fixtureContext(t), next, createHooks{beforeGit: func() { t.Fatal("nonzero hook allowed another Git operation") }}), "operation_busy")
				createAbsent(t, next.Plan.Path)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			data, err := os.ReadFile(marker)
			if err != nil || string(data) != "once\n" {
				t.Fatal("hook did not run exactly once", err)
			}
		})
	}
}

func TestMutationOutputDiscardsBeyond64KiB(t *testing.T) {
	var output mutationOutput
	for _, size := range []int{65535, 2, 100000, 0} {
		data := bytes.Repeat([]byte("x"), size)
		if n, err := output.Write(data); err != nil || n != size {
			t.Fatalf("writer did not accept full input: %d %v", n, err)
		}
		if output.Len() > 64<<10 {
			t.Fatal("unbounded output capture")
		}
	}
	if output.Len() != 64<<10 || !output.truncated || !bytes.Equal(output.Bytes(), bytes.Repeat([]byte("x"), 64<<10)) {
		t.Fatal("capture did not retain exactly the bounded prefix")
	}
}

func TestMutationOutputPipeCopyRemainsBounded(t *testing.T) {
	var output mutationOutput
	const size = 192 << 10
	// Hide WriterTo, as a pipe's fallback copy does, to exercise ReaderFrom.
	source := struct{ io.Reader }{strings.NewReader(strings.Repeat("x", size))}
	n, err := io.Copy(&output, source)
	if err != nil || n != size {
		t.Fatalf("copy did not drain all output: %d %v", n, err)
	}
	if output.Len() != 64<<10 || !output.truncated {
		t.Fatalf("copy bypassed bounded capture: bytes=%d truncated=%v", output.Len(), output.truncated)
	}
}

func TestCreateReviewedUncertainRunGloballyFencesGit(t *testing.T) {
	for _, kind := range []string{"canceled", "pipe-uncertain"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			calls := 0
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{run: func(context.Context, Repository, Plan) gitCreateResult {
				calls++
				return gitCreateResult{Started: true, Reaped: true, Canceled: kind == "canceled", PipeUncertain: kind == "pipe-uncertain"}
			}})
			if calls != 1 || r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "git_cleanup_unconfirmed" || r.Receipt == nil || r.Receipt.PendingPhase != "git" || r.Receipt.Status != "uncertain" || r.Receipt.CheckoutID != "" || r.Receipt.Phases.Attachment.State != "not_attempted" {
				t.Fatalf("uncertain run evidence: %+v", r)
			}
			next := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "other", Path: filepath.Join(storage, "other")})
			next.OperationID = arc47OtherOperation
			next = createRequest(t, e, next)
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			checkpointError(t, e.createReviewedWithHooks(fixtureContext(t), next, createHooks{beforeGit: func() { t.Fatal("pending Git allowed another operation") }}), "operation_busy")
			replay := e.createReviewed(fixtureContext(t), req)
			if !replay.Historical || replay.Disposition != "unknown" || replay.Receipt == nil || !reflect.DeepEqual(*r.Receipt, *replay.Receipt) {
				t.Fatalf("uncertainty retried: %+v", replay)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
			createAbsent(t, req.Plan.Path, next.Plan.Path, e.DataRoot)
		})
	}
}

func TestCreateReviewedPreStartCancellationHasNoPersistentEffects(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := e.createReviewedWithHooks(ctx, req, createHooks{beforeAcquire: func() { t.Fatal("canceled admission acquired owner") }})
	if r.Disposition != "refused" || r.Receipt != nil {
		t.Fatalf("canceled admission: %+v", r)
	}
	result := runCreateGit(ctx, Repository{}, *req.Plan)
	if result.Started || !result.Canceled {
		t.Fatalf("canceled native start: %+v", result)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
}

func TestCreateReviewedPublicationFaultPreservesActualCheckoutAndFence(t *testing.T) {
	for _, kind := range []string{"settled-witness-CAS", "registry-second-publication", "receipt-finish-CAS"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var owner *Owner
			registryWrites, receiptCAS := 0, 0
			injected := false
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{configureOwner: func(o *Owner) {
				owner = o
				o.hooks.publish = func(temp, target string, replace bool) error {
					if filepath.Base(target) == "checkouts.json" {
						registryWrites++
					} else if replace {
						receiptCAS++
					}
					// Begin, settled invocation witness, then registry/result ACK.
					if kind == "settled-witness-CAS" && receiptCAS == 2 || kind == "registry-second-publication" && registryWrites == 2 || kind == "receipt-finish-CAS" && receiptCAS == 3 {
						injected = true
						return errors.New("owned fixture publication failure")
					}
					return publishPrivate(temp, target, replace)
				}
			}})
			if !injected || owner == nil || !owner.poisoned || !owner.closed || owner.lastPublication.Identity != "" || r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" || r.Checkout != nil || r.Receipt == nil || r.Receipt.PendingPhase != "git" || r.Receipt.Phases.Git.State != "unknown" {
				t.Fatalf("publication falsely acknowledged a result: %+v", r)
			}
			checkout := registryCheckout(t, root, req.Plan.Path)
			if checkout.Head != req.Plan.BaseCommit || checkout.Branch != req.Plan.Branch {
				t.Fatal("actual checkout not preserved")
			}
			file, err := readNamespaceReceipt(owner.ns, req.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			pending, err := decodeReceipt(owner.ns, req.OperationID, file)
			if err != nil || pending.CheckoutID != "" || pending.PendingPhase != "git" || pending.ProposedCheckoutID != r.Receipt.ProposedCheckoutID {
				t.Fatalf("fault acknowledged receipt result: %+v %v", pending, err)
			}
			state, _, _, _, err := readRegistryScope(owner.ns)
			wantRegistryWrites := 2
			if kind == "settled-witness-CAS" {
				wantRegistryWrites = 1
				if pending.SettledCreate != nil {
					t.Fatal("failed witness publication became recovery authority")
				}
			}
			if err != nil || state.ID != pending.RegistryID || registryWrites != wantRegistryWrites {
				t.Fatalf("baseline Ensure/creation publication boundary: %+v %v", state, err)
			}
			if kind != "receipt-finish-CAS" && len(state.Entries) != 0 {
				t.Fatal("failed registry publication claimed checkout")
			}
			if kind == "receipt-finish-CAS" && (len(state.Entries) != 1 || state.Entries[0].ID != pending.ProposedCheckoutID || state.Entries[0].CheckoutRef != checkout.CheckoutRef) {
				t.Fatal("receipt failure lost synced positive registry evidence")
			}
			if _, err := os.Lstat(filepath.Join(owner.repo.CommonDir, ownerLockName)); err != nil {
				t.Fatal("poisoned common fence dropped", err)
			}
			if err := owner.Close(); err != ErrStateBlocked {
				t.Fatal("poisoned close", err)
			}
			beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
			checkpointError(t, e.createReviewed(fixtureContext(t), req), "operation_busy")
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeStorage)
		})
	}
}

func TestCreateReviewedInterruptedAfterRegistryKeepsDurablePendingFence(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	var owner *Owner
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		configureOwner: func(o *Owner) { owner = o },
		afterRegistry:  func() error { return errors.New("owned fixture step interruption") },
	})
	if r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "coordinator_interrupted" || r.Receipt == nil || r.Receipt.CheckoutID != "" || r.Receipt.PendingPhase != "git" || owner == nil || owner.poisoned || !owner.closed {
		t.Fatalf("interruption evidence: %+v", r)
	}
	if err := owner.Close(); err != nil {
		t.Fatal("healthy owner close", err)
	}
	createAbsent(t, filepath.Join(owner.repo.CommonDir, ownerLockName))
	registry, err := ObserveRegistry(fixtureContext(t), e, root)
	if err != nil || len(registry.Entries) != 1 || registry.ID != r.Receipt.RegistryID || registry.Entries[0].ID != r.Receipt.ProposedCheckoutID {
		t.Fatalf("synced registry lost before receipt completion: %+v %v", registry, err)
	}
	next := checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "other", Path: filepath.Join(storage, "other")})
	next.OperationID = arc47OtherOperation
	next = createRequest(t, e, next)
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	replay := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAcquire: func() { t.Fatal("interrupted replay generated another attempt") }})
	if !replay.Historical || replay.Disposition != "unknown" || replay.Receipt == nil || !reflect.DeepEqual(*r.Receipt, *replay.Receipt) {
		t.Fatalf("interruption replay: %+v", replay)
	}
	checkpointError(t, e.createReviewed(fixtureContext(t), next), "operation_busy")
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	createAbsent(t, next.Plan.Path)
}
