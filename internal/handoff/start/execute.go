package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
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
	Contract             string           `json:"contract"`
	Disposition          string           `json:"disposition"`
	OperationID          string           `json:"operation_id"`
	OperationPath        string           `json:"operation_path,omitempty"`
	WorktreePath         string           `json:"worktree_path"`
	Git                  string           `json:"git"`
	Payload              string           `json:"payload"`
	LifecycleHistorical  bool             `json:"lifecycle_historical"`
	LifecycleDisposition string           `json:"lifecycle_disposition,omitempty"`
	LifecycleErrorCode   string           `json:"lifecycle_error_code,omitempty"`
	PayloadReceipt       *payload.Receipt `json:"payload_receipt,omitempty"`
}

type localDeps struct {
	storage func(context.Context, string) (storageproof.Info, error)
	free    func(string) (uint64, error)
	apply   func(context.Context, worktree.Engine, worktree.Request) worktree.Response
	publish func(context.Context, *payload.Operation, capture.Selection, capture.Approval, string, string) (payload.Receipt, error)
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
	fresh, previewErr := preview(ctx, p, Args{OperationID: plan.OperationID, Branch: plan.Worktree.Branch, Base: plan.Source.BaseCommit})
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
	root, rootErr := payload.OpenRoot(p.OperationRoot)
	if rootErr != nil {
		return result, ErrStorage
	}
	root.Close()
	if _, proofErr := deps.storage(ctx, p.OperationRoot); proofErr != nil {
		return result, ErrStorage
	}
	free, freeErr := deps.free(p.OperationRoot)
	if freeErr != nil || free < 2<<30 {
		return result, ErrStorage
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
	op, beginErr := payload.Begin(p.OperationRoot, plan.OperationID, intent)
	if op != nil {
		result.OperationPath = op.Path()
		defer func() {
			if closeErr := op.Close(); closeErr != nil && err == nil {
				result.Disposition = "unknown"
				err = ErrLocalUnknown
			}
		}()
	}
	if beginErr != nil {
		if errors.Is(beginErr, payload.ErrExists) {
			result.Disposition = "existing_operation"
			return result, ErrOperation
		}
		return result, ErrStorage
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
	if requestErr != nil {
		return result, ErrStale
	}
	if request.Action != "create" || request.SourceDir != p.SourceDir || !request.Apply || request.Plan == nil {
		return result, ErrRequest
	}
	if err := op.Record("create-started.json", struct {
		PlanDigest string `json:"plan_digest"`
	}{plan.Digest}); err != nil {
		return result, ErrStorage
	}
	result.Disposition = "unknown"
	result.Git = "unknown"
	created := deps.apply(ctx, worktree.Engine{StateRoot: p.LifecycleStateRoot, DataRoot: p.LifecycleDataRoot}, request)
	result.LifecycleHistorical = created.Historical
	result.LifecycleDisposition = created.Disposition
	if created.Error != nil {
		result.LifecycleErrorCode = created.Error.Code
	}
	if created.Phases != nil {
		result.Git = created.Phases.Git.State
	}
	if err := op.Record("create-result.json", created); err != nil {
		return result, ErrLocalUnknown
	}
	if created.Disposition == "refused" && !created.Historical && created.Receipt == nil {
		result.Disposition = "refused"
		result.Git = "not_attempted"
		return result, ErrLifecycle
	}
	if created.Disposition == "partial" {
		result.Disposition = "partial"
	}
	if created.Historical || created.Disposition != "succeeded" || created.Error != nil || created.Receipt == nil || created.Phases == nil || created.Phases.Git.State != "succeeded" || created.Phases.Attachment.State != "unconfigured" || created.Phases.Setup.State != "not_requested" || created.Phases.Presentation.State != "not_attempted" {
		return result, ErrLocalUnknown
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
	if err := op.Record("payload-started.json", struct {
		Policy string `json:"policy_digest"`
	}{plan.PolicyDigest}); err != nil {
		return result, ErrLocalUnknown
	}
	result.Payload = "unknown"
	receipt, publishErr := deps.publish(ctx, op, selected, readApproval, workspace, incarnation)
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

// First local version requires stable helper-free Git config and private-store
// absence. These are cooperative admission samples, not a hostile config lock.
func localAdmission(ctx context.Context, p Profile, repo worktree.Repository, commit string) error {
	for _, entry := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			return ErrHelpers
		}
	}
	if len(hookbridge.Scrub(os.Environ())) != len(os.Environ()) {
		return ErrHelpers
	}
	for _, path := range []string{filepath.Join(p.LifecycleDataRoot, repo.ID), filepath.Join(repo.CommonDir, "hooks", "post-checkout"),
		filepath.Join(repo.CommonDir, "hooks", "reference-transaction"), filepath.Join(repo.CommonDir, "hooks", "post-index-change"),
		filepath.Join(repo.CommonDir, "hooks", ".ygg-post-checkout.json"), filepath.Join(repo.CommonDir, "hooks", "post-checkout.ygg-original"), filepath.Join(repo.CommonDir, ".ygg-post-checkout.lock")} {
		if _, err := os.Lstat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
			return ErrHelpers
		}
	}
	args := []string{"--git-dir=" + repo.GitDir, "--work-tree=" + repo.SourceDir, "config", "--includes", "--null", "--name-only", "--get-regexp",
		`^(filter\..*\.(clean|smudge|process|required)|core\.(hookspath|fsmonitor|attributesfile|alternaterefscommand)|include\.path|includeif\..*\.path|submodule\.recurse)$`}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repo.SourceDir
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1")
	left, mutex := MaxGitBytes, &sync.Mutex{}
	out, stderr := &gitOutput{mu: mutex, left: &left}, &gitOutput{mu: mutex, left: &left}
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || out.buffer.Len() != 0 || stderr.buffer.Len() != 0 {
			return ErrHelpers
		}
	}
	if out.buffer.Len() != 0 {
		return ErrHelpers
	}
	// The requested base may differ from source HEAD: refuse gitlinks throughout
	// its tree too, not just the current index observed by preview.
	raw, err := gitRead(ctx, repo, probeTree, commit)
	if err != nil {
		return err
	}
	for _, record := range bytes.Split(raw, []byte{0}) {
		if bytes.HasPrefix(record, []byte("160000 ")) {
			return ErrHelpers
		}
	}
	return nil
}
