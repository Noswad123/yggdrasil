package collect

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

const applyModePolicy = "preserve-private-or-public-class-and-gid;new-files-0600-or-0700;new-directories-0700"
const applyQualification = "blocked_native_qualification"
const applyWarning = "Non-atomic per-file source effects; cooperating writers must remain quiescent. Native source-mutation qualification is pending."

var applyRootIdentity = regexp.MustCompile(`^[0-9a-f]{1,16}:[0-9a-f]{1,16}$`)

type applyReviewDeps struct {
	open      func(context.Context, ApplyInputs, bool, bool) (*RecoveryInspection, error)
	collect   collectDeps
	preflight func(context.Context, capture.RootRef, []ApplyStep) ([]ApplyBinding, []string, error)
}

func defaultApplyReviewDeps() applyReviewDeps {
	return applyReviewDeps{OpenRecovery, defaultCollectDeps(), applyFSPreflight}
}

func ReviewApply(ctx context.Context, in ApplyInputs, ackLocal, ackRecovery, quiescent bool) (ApplyPlan, error) {
	return reviewApply(ctx, in, ackLocal, ackRecovery, quiescent, defaultApplyReviewDeps())
}

func reviewApply(ctx context.Context, in ApplyInputs, ackLocal, ackRecovery, quiescent bool, deps applyReviewDeps) (plan ApplyPlan, err error) {
	if ctx == nil {
		return ApplyPlan{}, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return ApplyPlan{}, err
	}
	if err := ValidateApplyInputs(in); err != nil {
		return ApplyPlan{}, err
	}
	if !ackLocal || !ackRecovery || !quiescent {
		return ApplyPlan{}, ErrApplyApproval
	}
	if deps.open == nil || deps.preflight == nil {
		return ApplyPlan{}, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	in = cloneApplyInputs(in)
	r, err := deps.open(ctx, in, true, true)
	if err != nil {
		if r != nil {
			err = errors.Join(err, r.Close())
		}
		return ApplyPlan{}, err
	}
	if r == nil {
		return ApplyPlan{}, ErrRecovery
	}
	defer func() {
		err = errors.Join(err, r.Close())
		if err != nil {
			plan = ApplyPlan{}
		}
	}()
	// OpenRecovery has verified every returned body before source observation.
	base, c, proof := r.Baseline(), r.Collection(), r.Checkout()
	pd, _ := in.Policy.Digest(in.Profile)
	ci := Inputs{Profile: in.Profile, OperationID: in.OperationID, LocalReady: in.LocalReady, Policy: in.Policy, Collection: c, RecoveryRoot: in.RecoveryRoot}
	observations, reason, e := observeCollect(ctx, ci, proof, pd, deps.collect)
	if e != nil {
		return ApplyPlan{}, errors.Join(ErrUnknown, e)
	}
	if _, e = buildCollectReport(base, c, handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}, observations, reason); e != nil {
		return ApplyPlan{}, e
	}
	root, e := deps.collect.inspectRoot(proof.Path)
	if e != nil || root.Path != proof.Path {
		return ApplyPlan{}, ErrLocalReview
	}
	old, next := map[string]handoff.File{}, map[string]handoff.File{}
	for _, f := range base.Files {
		old[f.Path] = f
	}
	for _, f := range c.Files {
		next[f.Path] = f
	}
	steps := make([]ApplyStep, 0, len(c.Changes))
	for _, change := range c.Changes {
		s := ApplyStep{Path: change.Path, Action: change.Action}
		if f, ok := old[s.Path]; ok {
			copy := f
			s.Before = &copy
		}
		if f, ok := next[s.Path]; ok {
			copy := f
			s.After = &copy
		}
		steps = append(steps, s)
	}
	sort.Slice(steps, func(i, j int) bool { return steps[i].Path < steps[j].Path })
	bindings, dirs, e := deps.preflight(ctx, root, steps)
	if e != nil {
		return ApplyPlan{}, e
	}
	profileDigest, _ := in.Profile.Digest()
	plan = ApplyPlan{Contract: ApplyPlanContract, Version: 1, Disposition: "review_only", OperationID: in.OperationID, CaptureID: in.CaptureID, ProfileDigest: profileDigest, PolicyDigest: pd, LocalReadyDigest: collectDigest(in.LocalReady), CollectResultDigest: collectDigest(in.CollectResult), Recovery: r.Ref(), Receipt: r.Receipt(), Checkout: proof, Source: root, Steps: steps, Bindings: bindings, Directories: dirs, JournalDirectory: filepath.Join(in.Profile.OperationRoot, "apply-"+in.OperationID), ModePolicy: applyModePolicy, ExecutionQualification: applyQualification, Warnings: []string{applyWarning}}
	// Include deterministic staging collisions in the global read-only preflight.
	if e = applyPlanStages(ctx, plan); e != nil {
		return ApplyPlan{}, e
	}
	if e = checkoutMatches(ctx, ci, proof, deps.collect); e != nil {
		return ApplyPlan{}, e
	}
	final, e := deps.collect.inspectRoot(proof.Path)
	if e != nil || final != root {
		return ApplyPlan{}, ErrStale
	}
	if e = r.Verify(ctx); e != nil {
		return ApplyPlan{}, e
	}
	plan.Digest, err = ApplyPlanDigest(plan)
	if err == nil {
		err = ValidateApplyPlan(plan)
	}
	return
}

// Admission precedes this snapshot; no caller-sized data is marshaled first.
func cloneApplyInputs(in ApplyInputs) ApplyInputs {
	b, _ := json.Marshal(in)
	var copy ApplyInputs
	_ = json.Unmarshal(b, &copy)
	return copy
}

func ApplyPlanDigest(plan ApplyPlan) (string, error) {
	if err := validateApplyPlanShape(plan); err != nil {
		return "", err
	}
	plan.Digest = ""
	return collectDigest(plan), nil
}

func ValidateApplyPlan(plan ApplyPlan) error {
	digest, err := ApplyPlanDigest(plan)
	if err != nil {
		return err
	}
	if !collectHash.MatchString(plan.Digest) || digest != plan.Digest {
		return ErrStale
	}
	return nil
}

func validateApplyPlanShape(p ApplyPlan) error {
	if p.Digest != "" && !collectHash.MatchString(p.Digest) {
		return ErrRequest
	}
	if p.Contract != ApplyPlanContract || p.Version != 1 || p.Disposition != "review_only" || !collectUUID.MatchString(p.OperationID) || !collectUUID.MatchString(p.CaptureID) || p.OperationID == p.CaptureID || p.ModePolicy != applyModePolicy || p.ExecutionQualification != applyQualification {
		return ErrRequest
	}
	for _, h := range []string{p.ProfileDigest, p.PolicyDigest, p.LocalReadyDigest, p.CollectResultDigest, p.Recovery.Identity} {
		if !collectHash.MatchString(h) {
			return ErrRequest
		}
	}
	if !validCollectPath(p.Source.Path) || p.Source.Path != p.Checkout.Path || !applyRootIdentity.MatchString(p.Source.Identity) || !validCollectPath(p.Recovery.Path) || p.Receipt.Directory != p.Recovery.Path || filepath.Base(p.Recovery.Path) != "collect-"+p.CaptureID || !validCollectPath(p.JournalDirectory) || filepath.Base(p.JournalDirectory) != "apply-"+p.OperationID {
		return ErrRequest
	}
	if !collectUUID.MatchString(p.Checkout.CheckoutID) || !collectUUID.MatchString(p.Checkout.NamespaceID) || p.Checkout.RepoID == "" || p.Checkout.CheckoutRef == "" || p.Checkout.Branch == "" || p.Checkout.BaseCommit == "" {
		return ErrRequest
	}
	if p.Steps == nil || p.Bindings == nil || p.Directories == nil || p.Warnings == nil || len(p.Steps) > handoff.MaxFiles || len(p.Bindings) > 2*handoff.MaxFiles+1 || len(p.Directories) > handoff.MaxFiles || len(p.Warnings) != 1 || p.Warnings[0] != applyWarning {
		return ErrBounds
	}
	// Validate receipt independently of the historical review report.
	r := Result{Contract: "ygg.handoff.collect-result.v1", Version: 1, Disposition: "recovery_verified_local_unknown", OperationID: p.OperationID, CaptureID: p.CaptureID, Recovery: &p.Receipt}
	if err := validateRecoveryResult(r); err != nil {
		return err
	}
	changes := make([]handoff.Change, 0, len(p.Steps))
	for i, s := range p.Steps {
		if i > 0 && p.Steps[i-1].Path >= s.Path {
			return ErrRequest
		}
		if s.Action == handoff.Add {
			if s.Before != nil || s.After == nil {
				return ErrRequest
			}
		} else if s.Action == handoff.Delete {
			if s.Before == nil || s.After != nil {
				return ErrRequest
			}
		} else if s.Action != handoff.Modify || s.Before == nil || s.After == nil {
			return ErrRequest
		}
		if s.Before != nil && s.After != nil && *s.Before == *s.After {
			return ErrRequest
		}
		for _, f := range []*handoff.File{s.Before, s.After} {
			if f != nil && (f.Path != s.Path || handoff.ValidateInventory([]handoff.File{*f}) != nil) {
				return ErrRequest
			}
		}
		changes = append(changes, handoff.Change{Path: s.Path, Action: s.Action})
	}
	c := handoff.Collection{Contract: handoff.Contract, Version: 1, OperationID: p.OperationID, WorkspaceID: p.Receipt.WorkspaceID, Incarnation: p.Receipt.Incarnation, CaptureID: p.CaptureID, BaselineDigest: p.Receipt.BaselineDigest, Files: []handoff.File{}, Changes: changes}
	if c.Validate() != nil {
		return ErrRequest
	}
	budget := MaxApplyBytes
	rootCount := 0
	leaves := map[string]bool{}
	for i, b := range p.Bindings {
		if len(b.Path) > handoff.MaxPathBytes || !collectHash.MatchString(b.Identity) || b.Permissions > 07777 {
			return ErrRequest
		}
		if b.State != "ancestor" && b.State != "root" && b.State != "directory" && b.State != handoff.Present && b.State != handoff.Absent {
			return ErrRequest
		}
		switch b.State {
		case "root":
			if b.Path != p.Source.Path {
				return ErrRequest
			}
			rootCount++
		case "ancestor":
			if b.Path != "/" && (!validCollectPath(b.Path) || !collectWithin(p.Source.Path, b.Path) || b.Path == p.Source.Path) {
				return ErrRequest
			}
		default:
			if handoff.ValidatePaths([]string{b.Path}) != nil {
				return ErrRequest
			}
			if b.State == handoff.Present || b.State == handoff.Absent {
				if leaves[b.Path] {
					return ErrRequest
				}
				leaves[b.Path] = true
			}
		}
		if i > 0 && (p.Bindings[i-1].Path > b.Path || p.Bindings[i-1].Path == b.Path && p.Bindings[i-1].State >= b.State) {
			return ErrRequest
		}
		budget -= len(b.Path) + len(b.Identity) + 128
	}
	if rootCount != 1 || len(leaves) != len(p.Steps) {
		return ErrRequest
	}
	for _, s := range p.Steps {
		if !leaves[s.Path] {
			return ErrRequest
		}
	}
	for i, d := range p.Directories {
		if len(d) > handoff.MaxPathBytes || handoff.ValidatePaths([]string{d}) != nil || i > 0 && p.Directories[i-1] >= d {
			return ErrRequest
		}
		budget -= len(d) + 4
	}
	for _, s := range []string{p.Checkout.RepoID, p.Checkout.NamespaceID, p.Checkout.CheckoutRef, p.Checkout.Branch, p.Checkout.BaseCommit} {
		if len(s) > 4096 {
			return ErrBounds
		}
	}
	if budget < 0 {
		return ErrBounds
	}
	data, err := json.Marshal(p)
	if err != nil || len(data) > MaxApplyBytes {
		return ErrBounds
	}
	return nil
}
