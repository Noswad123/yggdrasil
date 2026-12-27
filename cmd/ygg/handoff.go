package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

const handoffHelp = "Usage: ygg handoff start --profile FILE --machine SSH_ALIAS --branch BRANCH [--base REF] [--operation-id UUID] [--json]\n" +
	"Default: local preview only; does not create or send anything. Default base: HEAD.\n" +
	"Reviewed local execution: ygg handoff start --execute-local --profile FILE --machine SSH_ALIAS --plan-file PREVIEW.json --confirm-plan DIGEST --quiescent\n" +
	"Profiles are explicit JSON files; suggested location: ~/.config/yggdrasil/handoff/profiles/. No name lookup or automatic discovery. V2 profiles require --machine selecting one declared destination; legacy v1 permits omission or an exact host assertion, never an override. No SSH/config lookup during Start.\n" +
	"Always emits JSON. Fresh v2 previews include root_creation_effect: exact missing operation-storage directories planned as 0700. Preview and readiness create nothing. Confirmed local execution creates only reviewed storage directories, the worktree and private retained payload; it never repairs permissions or adopts collisions. Historical v1 previews require existing storage and cannot authorize new setup effects.\n" +
	"Requires supported physical storage and inactive checkout processing. Existing operations and uncertain setup are never replayed; inspect reported paths before any newly reviewed attempt. No SSH, source apply, or runtime overrides in Start.\n" +
	"Continue a successful local operation with ygg handoff send; see ygg handoff send help. Send defaults to offline review, with separately approved SSH metadata probing. Public send execution remains qualification-blocked.\n" +
	"Local-file return recovery/review: ygg handoff collect help. Reviewed SSH capture: ygg handoff collect --remote help. Neither applies source.\n" +
	"Reopen verified recovery and review source application: ygg handoff apply help. Public source mutation remains qualification-blocked."
const handoffWarning = "Local preview only: does not create or send anything. Declared profile/policy and operation IDs are intent, not approval or reservations."

var handoffOperationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// A selector is supplied at most once, including across single/double-dash and
// equals/separate flag forms. Empty or malformed values fail before profile IO.
type handoffMachine struct {
	value string
	set   bool
}

func (m *handoffMachine) String() string { return m.value }

func (m *handoffMachine) Set(value string) error {
	if m.set || !start.ValidMachine(value) {
		return start.ErrMachine
	}
	m.value, m.set = value, true
	return nil
}

type handoffError struct {
	Code    string                 `json:"code"`
	Message string                 `json:"message"`
	Details []start.ReadinessIssue `json:"details,omitempty"`
}

// A failed response always has a null plan, including failures after planning.
type handoffResponse struct {
	Contract    string             `json:"contract"`
	Version     int                `json:"version"`
	Disposition string             `json:"disposition"`
	Warning     string             `json:"warning"`
	Help        string             `json:"help,omitempty"`
	Plan        *start.PreviewPlan `json:"plan"`
	Local       *start.LocalResult `json:"local_start,omitempty"`
	Error       *handoffError      `json:"error"`
}

func runHandoff(args []string, stdout, stderr io.Writer) int {
	if handoffReadinessSelected(args) {
		return runHandoffReadiness(args, stdout, stderr, start.CheckReadiness)
	}
	if handoffInteractiveSelected(args) {
		return runHandoffInteractive(args, stdout, stderr, handoffInteractiveProduction())
	}
	if len(args) > 0 && args[0] == "apply" {
		return runHandoffApply(args, stdout, stderr, handoffApplyProduction())
	}
	if len(args) > 0 && args[0] == "collect" {
		return runHandoffCollect(args, stdout, stderr, handoffCollectProduction())
	}
	if len(args) > 0 && args[0] == "send" {
		return runHandoffSend(args, stdout, stderr, handoffSendProduction())
	}
	for _, arg := range args {
		if arg == "--execute-local" || strings.HasPrefix(arg, "--execute-local=") {
			return runHandoffLocal(args, stdout, stderr, start.ExecuteLocal)
		}
	}
	return runHandoffWithPreview(args, stdout, stderr, start.Preview)
}

// Select only option-position tokens, never a file operand whose spelling happens
// to be "--interactive". Unknown/mixed flags are still rejected by the real parser.
func handoffInteractiveSelected(args []string) bool {
	if len(args) == 0 || (args[0] != "start" && args[0] != "collect") {
		return false
	}
	boolean := map[string]bool{"interactive": true, "json": true, "execute-local": true, "check-readiness": true,
		"quiescent": true, "remote": true, "recover-local": true, "review-remote": true,
		"capture-remote": true, "acknowledge-local-ready": true, "acknowledge-workspace": true,
		"acknowledge-recovery": true}
	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") || args[i] == "--" {
			return false
		}
		name, _, equals := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if name == "interactive" {
			return true
		}
		if !equals && !boolean[name] {
			i++
		}
	}
	return false
}

func rejectHandoffGlobalRoots(stdout, stderr io.Writer) int {
	response := handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "refused", Warning: handoffWarning,
		Error: &handoffError{Code: "usage", Message: "Handoff uses explicit profile roots; global source/data/state overrides are not accepted."}}
	data, _ := json.Marshal(response)
	data = append(data, '\n')
	if n, err := stdout.Write(data); err != nil || n != len(data) {
		_, _ = io.WriteString(stderr, "ygg: handoff output unavailable\n")
		return 1
	}
	return 2
}

func runHandoffWithPreview(args []string, stdout, stderr io.Writer, preview func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error)) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response := handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "preview_only", Warning: handoffWarning}
	emit := func(code int) int {
		data, err := json.Marshal(response)
		if err != nil || len(data)+1 > start.MaxPreviewBytes {
			response.Disposition = "refused"
			response.Plan = nil
			response.Error = &handoffError{Code: "bounds", Message: "Handoff preview exceeds output bounds."}
			data, _ = json.Marshal(response)
			code = 1
		}
		data = append(data, '\n')
		n, err := stdout.Write(data)
		if err != nil || n != len(data) {
			_, _ = io.WriteString(stderr, "ygg: handoff output unavailable\n")
			return 1
		}
		return code
	}
	fail := func(err error) int {
		response.Disposition = "refused"
		response.Plan = nil
		problem := handoffClassifyError(err)
		response.Error = &problem
		return emit(1)
	}
	usageError := func() int {
		response.Disposition = "refused"
		response.Error = &handoffError{Code: "usage", Message: "Invalid handoff arguments; use ygg handoff help."}
		return emit(2)
	}
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") ||
		len(args) == 2 && args[0] == "start" && (args[1] == "--help" || args[1] == "-h") {
		response.Help = handoffHelp + "\n" + handoffReadinessHelp
		return emit(0)
	}
	if len(args) == 0 || args[0] != "start" {
		return usageError()
	}
	f := flags("ygg handoff start", io.Discard)
	profileFile := f.String("profile", "", "explicit profile file")
	var machine handoffMachine
	f.Var(&machine, "machine", "exact SSH alias from profile destinations")
	branch := f.String("branch", "", "new branch")
	base := f.String("base", "HEAD", "base ref")
	operationID := f.String("operation-id", "", "operation UUID v4")
	f.Bool("json", false, "always emits JSON")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 || *profileFile == "" || *branch == "" {
		return usageError()
	}
	for _, text := range []string{*branch, *base} {
		if text == "" || len(text) > worktree.MaxPathBytes || !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool {
			return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)
		}) {
			return usageError()
		}
	}
	// Distinguish omission from an explicitly empty operation ID.
	opSpecified := false
	f.Visit(func(value *flag.Flag) {
		if value.Name == "operation-id" {
			opSpecified = true
		}
	})
	if opSpecified && !handoffOperationID.MatchString(*operationID) {
		return usageError()
	}
	filename, err := filepath.Abs(*profileFile)
	if err != nil {
		return fail(start.ErrProfile)
	}
	p, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(err)
	}
	if *operationID == "" {
		*operationID, err = worktree.NewOperationID()
		if err != nil {
			return fail(err)
		}
	}
	plan, err := preview(ctx, p, start.Args{OperationID: *operationID, Branch: *branch, Base: *base})
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	current, err := start.LoadSelectedProfile(filename, machine.value)
	if err != nil {
		return fail(start.ErrStale)
	}
	digest, err := current.Digest()
	if err != nil || digest != plan.ProfileDigest {
		return fail(start.ErrStale)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	response.Plan = &plan
	return emit(0)
}

func handoffClassifyError(err error) handoffError {
	// More specific joined errors take precedence over their broad categories.
	for _, entry := range []struct {
		err     error
		code    string
		message string
	}{
		{context.DeadlineExceeded, "timeout", "Handoff deadline exceeded; inspect any retained local operation."},
		{context.Canceled, "canceled", "Handoff canceled; inspect any retained local operation."},
		{start.ErrBounds, "bounds", "Handoff preview exceeds bounds."},
		{start.ErrPolicy, "policy", "Declared handoff policy refused."},
		{start.ErrFilters, "filters", "Repository source conversion is unsupported; see details."},
		{start.ErrApproval, "approval", "Fresh exact plan confirmation and quiescence are required."},
		{start.ErrHelpers, "helpers", "Local Start admission refused an unsupported checkout or private-store context; inspect details. Do not disable Git helpers or change global configuration to bypass admission."},
		{start.ErrOperation, "existing_operation", "Operation exists; inspect retained evidence without replay."},
		{start.ErrStorage, "storage", "Local operation storage is unsafe or unavailable; inspect details. Missing directories require reviewed creation in a fresh v2 preview, not permission repair."},
		{start.ErrLocalUnknown, "unknown", "Local Start outcome is unconfirmed; inspect reported storage paths and any retained operation evidence without replay."},
		{start.ErrDirty, "dirty", "Handoff preview requires a clean source checkout."},
		{start.ErrIndex, "index", "Source index or history is unsupported."},
		{start.ErrStale, "stale", "Handoff inputs changed; request a new preview."},
		{start.ErrUnsupported, "unsupported", "Handoff Start requires native Darwin arm64."},
		{start.ErrMachine, "machine", "Select --machine with an exact SSH alias declared in the profile; legacy v1 cannot override its host."},
		{start.ErrProfile, "profile", "Explicit handoff profile is unavailable or invalid."},
		{start.ErrSource, "source", "Handoff source selection is unavailable."},
		{start.ErrRequest, "request", "Invalid handoff preview request."},
		{start.ErrLifecycle, "lifecycle", "Lifecycle request refused or inconsistent."},
	} {
		if errors.Is(err, entry.err) {
			return handoffError{Code: entry.code, Message: entry.message, Details: start.ReadinessIssues(err)}
		}
	}
	return handoffError{Code: "preview", Message: "Handoff preview unavailable.", Details: start.ReadinessIssues(err)}
}
