package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/start"
)

var handoffPlanDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The production caller fixes ExecuteLocal; this seam is private parser testing,
// not a profile/command-selected backend. No SSH or remote invocation is available.
func runHandoffLocal(args []string, stdout, stderr io.Writer, execute func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error)) int {
	response := handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "refused",
		Warning: "Local execution may create the reviewed operation-storage directories, worktree and private retained payload. No SSH, remote publication, source apply or automatic replay."}
	emit := func(code int) int {
		data, err := json.Marshal(response)
		if err != nil || len(data)+1 > start.MaxPreviewBytes {
			response.Local = nil
			response.Disposition = "unknown"
			response.Error = &handoffError{Code: "bounds", Message: "Local result exceeds bounds; inspect retained operation evidence."}
			data, _ = json.Marshal(response)
			code = 1
		}
		data = append(data, '\n')
		if n, err := stdout.Write(data); err != nil || n != len(data) {
			_, _ = io.WriteString(stderr, "ygg: handoff output unavailable\n")
			return 1
		}
		return code
	}
	fail := func(err error, code int) int {
		problem := handoffClassifyError(err)
		if errors.Is(err, payload.ErrPublication) {
			problem = handoffError{Code: "publication_unknown", Message: "Payload readiness may be visible but acknowledgement is unconfirmed; inspect retained operation evidence without replay."}
		} else if errors.Is(err, payload.ErrIO) || errors.Is(err, payload.ErrStore) {
			problem = handoffError{Code: "payload", Message: "Local payload staging failed or is unconfirmed; inspect retained operation evidence without replay."}
		} else if problem.Code == "preview" {
			problem = handoffError{Code: "local_start", Message: "Local Start failed or is unconfirmed; inspect retained operation evidence without replay."}
		}
		response.Error = &problem
		return emit(code)
	}
	if len(args) == 0 || args[0] != "start" {
		return fail(start.ErrRequest, 2)
	}
	f := flags("ygg handoff start --execute-local", io.Discard)
	profileFile := f.String("profile", "", "explicit external profile")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact SSH alias from profile destinations")
	planFile := f.String("plan-file", "", "complete saved Start preview JSON")
	confirm := f.String("confirm-plan", "", "exact reviewed handoff plan digest")
	local := f.Bool("execute-local", false, "explicit local worktree/payload permission")
	quiet := f.Bool("quiescent", false, "operator acknowledges stable source/configuration and no competing writers")
	f.Bool("json", false, "always JSON")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !*local || !*quiet || *profileFile == "" || *planFile == "" || !handoffPlanDigest.MatchString(*confirm) {
		return fail(start.ErrApproval, 2)
	}
	filename, err := filepath.Abs(*profileFile)
	if err != nil {
		return fail(start.ErrProfile, 1)
	}
	p, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(err, 1)
	}
	initialDigest, err := p.Digest()
	if err != nil {
		return fail(err, 1)
	}
	planPath, err := filepath.Abs(*planFile)
	if err != nil {
		return fail(start.ErrRequest, 1)
	}
	physical, err := filepath.EvalSymlinks(planPath)
	if err != nil || physical != planPath {
		return fail(start.ErrRequest, 1)
	}
	before, err := os.Lstat(planPath)
	if err != nil || !safeLocalPlanFile(before) || before.Size() > start.MaxPreviewBytes {
		return fail(start.ErrRequest, 1)
	}
	fd, err := syscall.Open(planPath, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fail(start.ErrRequest, 1)
	}
	file := os.NewFile(uintptr(fd), "reviewed-local-plan")
	opened, err := file.Stat()
	if err != nil || !safeLocalPlanFile(opened) || !os.SameFile(before, opened) {
		file.Close()
		return fail(start.ErrRequest, 1)
	}
	plan, err := start.DecodePreview(file)
	after, statErr := file.Stat()
	closeErr := file.Close()
	if err != nil {
		return fail(err, 1)
	}
	if statErr != nil || closeErr != nil || !safeLocalPlanFile(after) || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return fail(start.ErrStale, 1)
	}
	if plan.Digest != *confirm {
		return fail(start.ErrApproval, 1)
	}
	current, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(start.ErrStale, 1)
	}
	profileDigest, err := current.Digest()
	if err != nil || profileDigest != plan.ProfileDigest || profileDigest != initialDigest {
		return fail(start.ErrStale, 1)
	}
	policyDigest, err := current.PolicyDigest()
	if err != nil {
		return fail(err, 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	result, err := execute(ctx, current, plan, start.LocalApproval{Confirmed: true, Quiescent: true, PlanDigest: *confirm, ProfileDigest: profileDigest, PolicyDigest: policyDigest})
	if result.OperationID != "" {
		response.Local = &result
		response.Disposition = result.Disposition
	}
	if err != nil {
		return fail(err, 1)
	}
	if result.Disposition != "local_ready" {
		return fail(start.ErrLocalUnknown, 1)
	}
	return emit(0)
}

func safeLocalPlanFile(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	state, ok := info.Sys().(*syscall.Stat_t)
	return ok && state.Uid == uint32(os.Geteuid()) && state.Nlink == 1
}
