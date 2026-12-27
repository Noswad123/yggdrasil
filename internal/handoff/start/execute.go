package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/worktree"
)

var ErrApproval = errors.New("fresh exact local plan confirmation and quiescence required")
var ErrHelpers = errors.New("checkout helpers or private store unsupported in local Start")
var ErrOperation = errors.New("operation already exists; inspect without replay")
var ErrStorage = errors.New("owned physical operation storage required")
var ErrLocalUnknown = errors.New("local Start outcome requires inspection")

type LocalApproval struct {
	Confirmed     bool
	Quiescent     bool
	PlanDigest    string
	ProfileDigest string
	PolicyDigest  string
}

type LocalResult struct {
	Contract             string              `json:"contract"`
	Disposition          string              `json:"disposition"`
	OperationID          string              `json:"operation_id"`
	OperationPath        string              `json:"operation_path,omitempty"`
	WorktreePath         string              `json:"worktree_path"`
	Git                  string              `json:"git"`
	Payload              string              `json:"payload"`
	LifecycleHistorical  bool                `json:"lifecycle_historical"`
	LifecycleDisposition string              `json:"lifecycle_disposition,omitempty"`
	LifecycleErrorCode   string              `json:"lifecycle_error_code,omitempty"`
	PayloadReceipt       *payload.Receipt    `json:"payload_receipt,omitempty"`
	RootCreation         *RootCreationResult `json:"root_creation,omitempty"`
	OperationReservation string              `json:"operation_reservation,omitempty"`
}

type localDeps struct {
	storage func(context.Context, string) (storageproof.Info, error)
	free    func(string) (uint64, error)
	apply   func(context.Context, worktree.Engine, worktree.Request) worktree.Response
	publish func(context.Context, *payload.Operation, capture.Selection, capture.Approval, string, string) (payload.Receipt, error)
	// Fault-only observation seam: the real held-root check always runs first.
	afterRootCheck func() error
}

func checkExecutionRoot(root *operationRoot, deps localDeps) error {
	if err := root.Check(); err != nil {
		return err
	}
	if deps.afterRootCheck != nil {
		return deps.afterRootCheck()
	}
	return nil
}

func ExecuteLocal(ctx context.Context, p Profile, reviewed PreviewPlan, approval LocalApproval) (LocalResult, error) {
	if ctx == nil {
		return LocalResult{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return LocalResult{}, err
	}
	if err := p.Validate(); err != nil {
		return LocalResult{}, err
	}
	if !validLocalApproval(p, reviewed, approval) {
		return LocalResult{}, ErrApproval
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return LocalResult{}, ErrUnsupported
	}
	return executeLocal(ctx, p, reviewed, approval, localDeps{storage: storageproof.Check, free: storageproof.FreeBytes,
		apply: func(ctx context.Context, e worktree.Engine, r worktree.Request) worktree.Response {
			return e.Handle(ctx, r)
		},
		publish: func(ctx context.Context, op *payload.Operation, s capture.Selection, a capture.Approval, w, i string) (payload.Receipt, error) {
			return op.Build(ctx, s, a, w, i)
		}})
}

func validLocalApproval(p Profile, plan PreviewPlan, a LocalApproval) bool {
	profileHash, err := p.Digest()
	if err != nil {
		return false
	}
	policyHash, err := p.PolicyDigest()
	if err != nil {
		return false
	}
	planHash, err := planDigest(plan)
	return err == nil && a.Confirmed && a.Quiescent && a.PlanDigest == planHash && plan.Digest == planHash &&
		a.ProfileDigest == profileHash && a.PolicyDigest == policyHash && plan.ProfileDigest == profileHash && plan.PolicyDigest == policyHash
}

func executeLocal(ctx context.Context, p Profile, reviewed PreviewPlan, approval LocalApproval, deps localDeps) (result LocalResult, err error) {
	if ctx == nil {
		return LocalResult{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return LocalResult{}, err
	}
	if err := p.Validate(); err != nil {
		return LocalResult{}, err
	}
	if !validLocalApproval(p, reviewed, approval) {
		return LocalResult{}, ErrApproval
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	data, marshalErr := json.Marshal(reviewed)
	if marshalErr != nil {
		return LocalResult{}, ErrRequest
	}
	plan, decodeErr := DecodePreview(bytes.NewReader(data))
	if decodeErr != nil {
		return LocalResult{}, decodeErr
	}
	result = LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "refused", OperationID: plan.OperationID, WorktreePath: plan.Worktree.Path, Git: "not_attempted", Payload: "not_attempted"}
	opPath := filepath.Join(p.OperationRoot, plan.OperationID)
	if _, statErr := os.Lstat(opPath); statErr == nil {
		result.Disposition = "existing_operation"
		result.OperationPath = opPath
		return result, ErrOperation
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return result, ErrStorage
	}
	fresh, previewErr := refreshPreview(ctx, p, plan)
	if previewErr != nil {
		return result, previewErr
	}
	if fresh.Digest != plan.Digest || !reflect.DeepEqual(fresh, plan) {
		return result, ErrStale
	}
	snapshot, discoverErr := worktree.Discover(ctx, p.SourceDir)
	if discoverErr != nil || snapshot.Repository.ID != plan.Source.RepoID {
		return result, ErrStale
	}
	if err := localAdmission(ctx, p, snapshot.Repository, plan.Source.BaseCommit); err != nil {
		return result, err
	}
	inner, _ := json.Marshal(plan.Worktree)
	saved, saveErr := worktree.DecodeSavedPlan(bytes.NewReader(inner))
	if saveErr != nil {
		return result, ErrStale
	}
	request, requestErr := worktree.SavedPlanRequest(saved, plan.OperationID, "handoff-local-"+plan.OperationID)
	if requestErr != nil || request.Action != "create" || request.SourceDir != p.SourceDir || !request.Apply || request.Plan == nil {
		return result, ErrRequest
	}
	effect, effectErr := operationEffect(ctx, p, snapshot.Repository, plan)
	if effectErr != nil {
		return result, effectErr
	}
	root, rootErr := holdOperationRoot(ctx, p, snapshot.Repository, effect)
	if rootErr != nil {
		return result, rootErr
	}
	prepared := false
	defer func() {
		checkErr := checkExecutionRoot(root, deps)
		closeErr := root.Close()
		if plan.RootCreation != nil && prepared {
			report := root.Result()
			result.RootCreation = &report
		}
		if checkErr != nil || closeErr != nil {
			if prepared {
				result.Disposition = "unknown"
			}
			err = errors.Join(err, checkErr, closeErr)
		}
	}()
	if proofErr := checkOperationStorage(ctx, root, deps); proofErr != nil {
		return result, proofErr
	}
	workspace, idErr := worktree.NewOperationID()
	if idErr != nil {
		return result, ErrRequest
	}
	incarnation, idErr := worktree.NewOperationID()
	if idErr != nil {
		return result, ErrRequest
	}
	intent := struct {
		Contract    string      `json:"contract"`
		Plan        PreviewPlan `json:"plan"`
		Workspace   string      `json:"workspace_id"`
		Incarnation string      `json:"incarnation"`
	}{"ygg.handoff.local-intent.v1", plan, workspace, incarnation}
	// Recheck helper/source admission before the first storage effect. The saved
	// v2 plan binds every mkdir; legacy v1 reviews can use existing roots only.
	if err := localAdmission(ctx, p, snapshot.Repository, plan.Source.BaseCommit); err != nil {
		return result, err
	}
	prepared = true
	report, prepareErr := root.Prepare(ctx)
	if plan.RootCreation != nil {
		result.RootCreation = &report
		result.OperationReservation = "not_attempted"
	}
	if len(report.Created) > 0 {
		result.Disposition = "partial"
	}
	if prepareErr != nil {
		if report.Disposition == "unknown" {
			result.Disposition = "unknown"
		}
		return result, prepareErr
	}
	if proofErr := checkOperationStorage(ctx, root, deps); proofErr != nil {
		return result, proofErr
	}
	if err := localAdmission(ctx, p, snapshot.Repository, plan.Source.BaseCommit); err != nil {
		return result, err
	}
	if err := root.Check(); err != nil {
		return result, err
	}
	op, reservation, beginErr := payload.BeginHeld(p.OperationRoot, root.File(), plan.OperationID, intent)
	if plan.RootCreation != nil {
		result.OperationReservation = reservation.Disposition
	}
	if reservation.Path != "" && reservation.Disposition != "not_attempted" {
		result.OperationPath = reservation.Path
	}
	if op != nil {
		result.OperationPath = op.Path()
		defer func() {
			if closeErr := op.Close(); closeErr != nil {
				result.Disposition = "unknown"
				err = errors.Join(err, ErrLocalUnknown)
			}
		}()
	}
	if beginErr != nil {
		if reservation.Disposition == "unknown" {
			result.Disposition = "unknown"
		}
		if errors.Is(beginErr, payload.ErrExists) {
			if len(report.Created) == 0 {
				result.Disposition = "existing_operation"
			}
			return result, ErrOperation
		}
		return result, ErrStorage
	}
	// Reservation is a persistent effect even if lifecycle admission then refuses.
	result.Disposition = "partial"
	if err := localAdmission(ctx, p, snapshot.Repository, plan.Source.BaseCommit); err != nil {
		return result, err
	}
	if err := op.Record("create-started.json", struct {
		PlanDigest string `json:"plan_digest"`
	}{plan.Digest}); err != nil {
		return result, ErrStorage
	}
	result.Disposition = "unknown"
	result.Git = "unknown"
	var admissionErr error
	engine := (worktree.Engine{StateRoot: p.LifecycleStateRoot, DataRoot: p.LifecycleDataRoot}).WithCreateAdmission(
		func(ctx context.Context, repo worktree.Repository, plan worktree.Plan) error {
			// Lifecycle owns its hook lock at the final launch boundary. Recheck
			// conversion policy here, not localAdmission's pre-acquisition paths.
			admissionErr = root.Check()
			if admissionErr == nil {
				admissionErr = checkoutProcessing(ctx, repo, plan.BaseCommit)
			}
			return admissionErr
		})
	created := deps.apply(ctx, engine, request)
	result.LifecycleHistorical = created.Historical
	result.LifecycleDisposition = created.Disposition
	if created.Error != nil {
		result.LifecycleErrorCode = created.Error.Code
	}
	if created.Phases != nil {
		result.Git = created.Phases.Git.State
	}
	if rootErr := root.Check(); rootErr != nil {
		result.Disposition = "unknown"
		return result, errors.Join(ErrLocalUnknown, rootErr)
	}
	if err := op.Record("create-result.json", created); err != nil {
		return result, ErrLocalUnknown
	}
	if created.Disposition == "refused" && !created.Historical && created.Receipt == nil {
		result.Disposition = "partial"
		result.Git = "not_attempted"
		return result, errors.Join(ErrLifecycle, admissionErr)
	}
	if created.Disposition == "partial" {
		result.Disposition = "partial"
	}
	if created.Historical || created.Disposition != "succeeded" || created.Error != nil || created.Receipt == nil || created.Phases == nil || created.Phases.Git.State != "succeeded" || created.Phases.Attachment.State != "unconfigured" || created.Phases.Setup.State != "not_requested" || created.Phases.Presentation.State != "not_attempted" {
		return result, errors.Join(ErrLocalUnknown, admissionErr)
	}
	if created.Receipt.OperationID != plan.OperationID || created.Receipt.RepoID != plan.Source.RepoID || created.Receipt.Status != "complete" || created.Receipt.Plan.Path != plan.Worktree.Path || created.Receipt.Plan.BaseCommit != plan.Source.BaseCommit || created.Receipt.CheckoutID == "" || created.Receipt.CheckoutRef == "" {
		return result, ErrLocalUnknown
	}
	result.Disposition = "partial"
	result.Git = "succeeded"
	target, targetErr := worktree.Discover(ctx, plan.Worktree.Path)
	if targetErr != nil || target.Repository.ID != plan.Source.RepoID || target.Repository.SourceDir != plan.Worktree.Path {
		return result, ErrLocalUnknown
	}
	checkout, targetErr := selectedCheckout(target, plan.Worktree.Path)
	if targetErr != nil || checkout.Head != plan.Source.BaseCommit || checkout.Branch != plan.Worktree.Branch || checkout.CheckoutRef != created.Receipt.CheckoutRef {
		return result, ErrLocalUnknown
	}
	if err := localAdmission(ctx, p, target.Repository, plan.Source.BaseCommit); err != nil {
		return result, err
	}
	if err := cleanSource(ctx, target.Repository); err != nil {
		return result, err
	}
	reference, referenceErr := capture.InspectRoot(plan.Worktree.Path)
	if referenceErr != nil {
		return result, referenceErr
	}
	selected := capture.Selection{Root: reference, Paths: append([]string{}, p.Policy.Paths...), Excluded: append([]string{}, p.Policy.Excluded...)}
	readApproval := capture.Approval{Approved: true, Root: reference, PolicyDigest: plan.PolicyDigest, Paths: append([]string{}, selected.Paths...), Excluded: append([]string{}, selected.Excluded...)}
	if rootErr := root.Check(); rootErr != nil {
		result.Disposition = "unknown"
		return result, errors.Join(ErrLocalUnknown, rootErr)
	}
	if err := op.Record("payload-started.json", struct {
		Policy string `json:"policy_digest"`
	}{plan.PolicyDigest}); err != nil {
		return result, ErrLocalUnknown
	}
	result.Payload = "unknown"
	receipt, publishErr := deps.publish(ctx, op, selected, readApproval, workspace, incarnation)
	if rootErr := checkExecutionRoot(root, deps); rootErr != nil {
		result.Disposition = "unknown"
		return result, errors.Join(ErrLocalUnknown, publishErr, rootErr)
	}
	stored := struct {
		Receipt   *payload.Receipt `json:"receipt,omitempty"`
		Succeeded bool             `json:"succeeded"`
	}{Succeeded: publishErr == nil}
	if publishErr == nil {
		stored.Receipt = &receipt
	}
	if err := op.Record("payload-result.json", stored); err != nil {
		return result, ErrLocalUnknown
	}
	if publishErr != nil {
		return result, publishErr
	}
	result.Payload = "succeeded"
	result.Disposition = "local_ready"
	result.PayloadReceipt = &receipt
	return result, nil
}

// Local Start requires inactive checkout processing and private-store absence.
// These are cooperative admission samples, not a hostile config lock.
func localAdmission(ctx context.Context, p Profile, repo worktree.Repository, commit string) error {
	for _, entry := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "inherited Git environment is unsupported"})
		}
	}
	if len(hookbridge.Scrub(os.Environ())) != len(os.Environ()) {
		return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "inherited hook context is unsupported"})
	}
	for _, path := range []string{filepath.Join(p.LifecycleDataRoot, repo.ID), filepath.Join(repo.CommonDir, "hooks", "post-checkout"),
		filepath.Join(repo.CommonDir, "hooks", "reference-transaction"), filepath.Join(repo.CommonDir, "hooks", "post-index-change"),
		filepath.Join(repo.CommonDir, "hooks", ".ygg-post-checkout.json"), filepath.Join(repo.CommonDir, "hooks", "post-checkout.ygg-original"), filepath.Join(repo.CommonDir, ".ygg-post-checkout.lock")} {
		if _, err := os.Lstat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
			return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "private store, checkout hook or managed hook state exists or cannot be inspected", View: "local_admission", Path: path})
		}
	}
	return checkoutProcessing(ctx, repo, commit)
}
