package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"yggdrasil/internal/handoff/start"
)

const handoffReadinessHelp = "Read-only local readiness: ygg handoff start --check-readiness --profile FILE --machine ALIAS --plan-file FILE [--json]. No confirmation, quiescence, branch/base, interactive or execution flags are accepted. No operation creation, capture, worktree creation, payload publication or SSH. Requires modern Git with check-attr --source support. Checks are samples, not reservations, approvals or full native qualification. Send and source apply remain qualification-blocked, not flag-controlled."

// Skip operands using the same option-position convention as interactive routing.
// The actual parser below rejects unknown and mixed options.
func handoffReadinessSelected(args []string) bool {
	if len(args) == 0 || args[0] != "start" {
		return false
	}
	boolean := map[string]bool{"check-readiness": true, "interactive": true, "json": true, "execute-local": true, "quiescent": true}
	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") || args[i] == "--" {
			return false
		}
		name, _, equals := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if name == "check-readiness" {
			return true
		}
		if !equals && !boolean[name] {
			i++
		}
	}
	return false
}

type handoffReadinessResponse struct {
	Contract    string                 `json:"contract"`
	Version     int                    `json:"version"`
	Disposition string                 `json:"disposition"`
	Warning     string                 `json:"warning"`
	Result      *start.ReadinessResult `json:"result"`
	Error       *handoffError          `json:"error"`
}

// check is a private parser-test seam; production dispatch always fixes the API.
func runHandoffReadiness(args []string, stdout, stderr io.Writer, check func(context.Context, start.Profile, start.PreviewPlan) (start.ReadinessResult, error)) int {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	response := handoffReadinessResponse{Contract: "ygg.handoff.start-readiness-cli.v1", Version: 1, Disposition: "refused", Warning: handoffReadinessHelp}
	emit := func(code int) int {
		data, err := json.Marshal(response)
		if err != nil || len(data)+1 > start.MaxPreviewBytes {
			response.Result = nil
			response.Disposition = "refused"
			response.Error = &handoffError{Code: "bounds", Message: "Readiness response exceeds output bounds."}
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
	fail := func(err error) int {
		response.Result = nil
		response.Disposition = "refused"
		problem := handoffClassifyError(err)
		response.Error = &problem
		return emit(1)
	}
	usage := func() int {
		response.Error = &handoffError{Code: "usage", Message: "Invalid readiness arguments; " + handoffReadinessHelp}
		return emit(2)
	}
	if len(args) == 0 || args[0] != "start" {
		return usage()
	}
	f := flags("ygg handoff start --check-readiness", io.Discard)
	selected := f.Bool("check-readiness", false, "read-only local admission sample")
	profileFile := f.String("profile", "", "explicit profile")
	planFile := f.String("plan-file", "", "complete saved preview")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact declared machine alias")
	f.Bool("json", false, "always JSON")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !*selected || *profileFile == "" || *planFile == "" || !machine.set {
		return usage()
	}
	filename, err := filepath.Abs(*profileFile)
	if err != nil {
		return fail(start.ErrProfile)
	}
	p, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(err)
	}
	initialDigest, err := p.Digest()
	if err != nil {
		return fail(err)
	}
	plan, err := readHandoffReadinessPlan(*planFile)
	if err != nil {
		return fail(err)
	}
	current, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(start.ErrStale)
	}
	digest, err := current.Digest()
	if err != nil || digest != initialDigest || digest != plan.ProfileDigest {
		return fail(start.ErrStale)
	}
	result, err := check(ctx, current, plan)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	// Reload after the sample too; never emit success for profile drift.
	final, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(start.ErrStale)
	}
	finalDigest, err := final.Digest()
	if err != nil || finalDigest != digest {
		return fail(start.ErrStale)
	}
	wantContract := "ygg.handoff.start-readiness.v1"
	storageMatches := result.OperationStorage == nil
	if plan.RootCreation != nil {
		wantContract = "ygg.handoff.start-readiness.v2"
		storageMatches = result.OperationStorage != nil && result.OperationStorage.Disposition == plan.RootCreation.Disposition && reflect.DeepEqual(result.OperationStorage.Create, plan.RootCreation.Create)
	}
	if result.Contract != wantContract || !storageMatches || result.Disposition != "local_checks_passed" || result.OperationID != plan.OperationID || result.PlanDigest != plan.Digest || result.LocalChecks != "sample" || result.RemoteSend != "qualification_blocked" || result.SourceApply != "qualification_blocked" {
		return fail(start.ErrRequest)
	}
	response.Result = &result
	response.Disposition = result.Disposition
	return emit(0)
}

// Like local execution, accept only a bounded, singly linked, owned physical
// file. Check descriptor and pathname identity before and after reading/closing.
func readHandoffReadinessPlan(name string) (start.PreviewPlan, error) {
	path, err := filepath.Abs(name)
	if err != nil {
		return start.PreviewPlan{}, start.ErrRequest
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || physical != path {
		return start.PreviewPlan{}, start.ErrRequest
	}
	before, err := os.Lstat(path)
	if err != nil || !safeLocalPlanFile(before) || before.Size() > start.MaxPreviewBytes {
		return start.PreviewPlan{}, start.ErrRequest
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return start.PreviewPlan{}, start.ErrRequest
	}
	file := os.NewFile(uintptr(fd), "read-only-readiness-plan")
	opened, err := file.Stat()
	if err != nil || !safeLocalPlanFile(opened) || !os.SameFile(before, opened) {
		file.Close()
		return start.PreviewPlan{}, start.ErrRequest
	}
	plan, decodeErr := start.DecodePreview(file)
	after, statErr := file.Stat()
	closeErr := file.Close()
	final, finalErr := os.Lstat(path)
	physical, physicalErr := filepath.EvalSymlinks(path)
	if statErr != nil || closeErr != nil || finalErr != nil || physicalErr != nil || physical != path || !sameReadinessPlanFile(before, after) || !sameReadinessPlanFile(before, final) {
		return start.PreviewPlan{}, start.ErrStale
	}
	if decodeErr != nil {
		return start.PreviewPlan{}, decodeErr
	}
	return plan, nil
}

func sameReadinessPlanFile(before, after os.FileInfo) bool {
	return safeLocalPlanFile(after) && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}
