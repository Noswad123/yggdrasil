package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/worktree"
)

const worktreeUsage = `Reviewed lifecycle workflow: save a preview, then explicitly apply that complete plan.
  ygg capabilities --json
  ygg [-C SOURCE] [--data-root ROOT] [--state-root ROOT] worktree list [--limit N] [--cursor TOKEN] [--json]
  ygg [-C SOURCE] worktree open (--path PATH | --branch BRANCH | --checkout-id ID) [HOST FLAGS] [--operation-id UUID] [--json]
  ygg [-C SOURCE] worktree create [--branch-mode new|existing] [--branch NAME] [--base REF] [--path PATH | --worktree-root ROOT] [HOST FLAGS] [--operation-id UUID] [--json]
  ygg [-C SOURCE] worktree remove --path PATH --checkout-ref REF --quiescent [--force] [--operation-id UUID] [--json]
  ygg [-C SOURCE] worktree remove --mode recover_leftover --origin-operation-id CREATE_UUID --path PATH --checkout-ref REF --quiescent [--force] [--operation-id UUID] [--json]
  ygg [-C SOURCE] worktree create|remove|open --plan-file FILE --operation-id UUID --apply [--json]
  ygg [-C SOURCE] worktree operation retry UUID --stage attachment|host --attempt-id UUID [--json]
  ygg [-C SOURCE] worktree operation reconcile UUID --mode observe|host --attempt-id UUID [--json]
  ygg [-C SOURCE] worktree operation retry|reconcile UUID --plan-file FILE --attempt-id UUID --apply [--json]
  ygg [--data-root ROOT] [--state-root ROOT] worktree api < request.json
  ygg [-C SOURCE] [--state-root ROOT] worktree operation inspect ID [--json]
JSON requests carry their own absolute source_dir. Receipt inspection is historical.
Registry UUID lookup requires a current physical match. Standalone open is read-only.
--plan-file accepts a complete saved preview response or plan; - reads stdin.
Apply requires the same explicit operation UUID, never a generated replacement.
Previews reserve nothing and perform no metadata writes. Explicit HOST FLAGS:
  --host ADAPTER --host-endpoint ENDPOINT --host-instance INCARNATION
  [--presentation-mode create|reuse] [--reuse-source-operation-id UUID]
  [--ready-retry-operation-id UUID]
Initial create presentation supports mode create only. No adapters are configured
by the standalone binary; unavailable hosts refuse, never launch or fall back.
`

func lifecycleError(code, message string) worktree.Response {
	return worktree.Response{Contract: worktree.Contract, Version: worktree.Version,
		Disposition: "refused", Error: &worktree.Error{Code: code, Message: message}}
}

func emitLifecycle(out, stderr io.Writer, r worktree.Response) int {
	if err := worktree.EncodeResponse(out, r); err != nil {
		fmt.Fprintln(stderr, "ygg: cannot write bounded lifecycle response")
		return 1
	}
	return worktree.ExitCode(r)
}

func runWorktree(command string, args []string, dir, dataRoot, stateRoot string, stdin io.Reader, out, stderr io.Writer) int {
	if command == "worktree" && (len(args) == 0 || args[0] == "help" || args[0] == "--help") {
		fmt.Fprint(out, worktreeUsage)
		return 0
	}
	if command == "worktree" && args[0] == "api" {
		if len(args) != 1 {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "API takes one request on stdin and no command arguments"))
		}
		req, err := worktree.DecodeRequest(stdin)
		if err != nil {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Invalid bounded closed JSON request"))
		}
		if dir != "." {
			selected, err := filepath.Abs(dir)
			if err != nil || (req.SourceDir != "" && filepath.Clean(req.SourceDir) != selected) {
				return emitLifecycle(out, stderr, lifecycleError("invalid_request", "CLI source and request source disagree"))
			}
		}
		if dataRoot == "" {
			dataRoot, err = defaultDataRoot()
			if err != nil {
				return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Invalid private data root"))
			}
		}
		return emitLifecycle(out, stderr, (worktree.Engine{StateRoot: stateRoot, DataRoot: dataRoot}).Handle(context.Background(), req))
	}
	action := command
	if command == "worktree" {
		action, args = args[0], args[1:]
	}
	var inspectID string
	if action == "operation" && len(args) > 0 && (args[0] == "inspect" || args[0] == "retry" || args[0] == "reconcile") {
		action, args = "operation."+args[0], args[1:]
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			inspectID, args = args[0], args[1:]
		}
	}
	f := flags("ygg worktree "+action, stderr)
	f.Usage = func() { fmt.Fprint(stderr, worktreeUsage) }
	jsonOutput := f.Bool("json", false, "versioned JSON response")
	var limit int
	var cursor, path, branch, checkoutID, mode, base, root, operationID, checkoutRef string
	var planFile, attemptID, stage, reconcileMode string
	var originOperationID string
	var host, endpoint, incarnation, presentationMode, reuseSource, readyRetry string
	var apply, force, quiescent bool
	switch action {
	case "capabilities":
	case "list":
		f.IntVar(&limit, "limit", worktree.MaxPageSize, "maximum page size")
		f.StringVar(&cursor, "cursor", "", "revision-bound continuation")
	case "operation.inspect":
		f.StringVar(&inspectID, "operation-id", inspectID, "operation receipt UUID")
	case "open":
		f.StringVar(&path, "path", "", "existing checkout path")
		f.StringVar(&branch, "branch", "", "unique branch")
		f.StringVar(&checkoutID, "checkout-id", "", "registered checkout UUID, physically revalidated")
		f.StringVar(&operationID, "operation-id", "", "stable hosted operation UUID")
		f.StringVar(&planFile, "plan-file", "", "complete saved preview response or plan; - for stdin")
		f.BoolVar(&apply, "apply", false, "apply a complete saved plan")
	case "create":
		f.StringVar(&mode, "branch-mode", "new", "new or existing")
		f.StringVar(&branch, "branch", "", "branch; generated for new when omitted")
		f.StringVar(&base, "base", "", "new branch base (default HEAD)")
		f.StringVar(&path, "path", "", "target path")
		f.StringVar(&root, "worktree-root", "", "placement root")
		f.StringVar(&operationID, "operation-id", "", "stable preview operation UUID")
		f.BoolVar(&apply, "apply", false, "apply a complete saved plan")
		f.StringVar(&planFile, "plan-file", "", "complete saved preview response or plan; - for stdin")
	case "remove":
		f.StringVar(&mode, "mode", "operator_quiescent", "operator_quiescent or provenance-qualified recover_leftover")
		f.StringVar(&originOperationID, "origin-operation-id", "", "original create UUID for reviewed leftover recovery")
		f.StringVar(&path, "path", "", "checkout path")
		f.StringVar(&checkoutID, "checkout-id", "", "registered checkout UUID, physically revalidated")
		f.StringVar(&checkoutRef, "checkout-ref", "", "exact current inventory reference")
		f.BoolVar(&quiescent, "quiescent", false, "operator acknowledgement; not process exclusion proof")
		f.BoolVar(&force, "force", false, "preview disclosed dirty-content loss, not stop authority")
		f.StringVar(&operationID, "operation-id", "", "stable preview operation UUID")
		f.BoolVar(&apply, "apply", false, "apply a complete saved plan")
		f.StringVar(&planFile, "plan-file", "", "complete saved preview response or plan; - for stdin")
	case "operation.retry", "operation.reconcile":
		f.StringVar(&operationID, "operation-id", inspectID, "original operation UUID")
		f.StringVar(&attemptID, "attempt-id", "", "distinct new attempt UUID")
		f.StringVar(&stage, "stage", "", "attachment or host")
		f.StringVar(&reconcileMode, "mode", "", "observe or host")
		f.StringVar(&planFile, "plan-file", "", "complete saved preview response or plan; - for stdin")
		f.BoolVar(&apply, "apply", false, "apply a complete saved plan")
	default:
		return emitLifecycle(out, stderr, lifecycleError("action_unavailable", "Lifecycle action is unavailable at this checkpoint"))
	}
	if action == "open" || action == "create" {
		f.StringVar(&host, "host", "", "explicit configured adapter; no implicit launch")
		f.StringVar(&endpoint, "host-endpoint", "", "explicit endpoint identity")
		f.StringVar(&incarnation, "host-instance", "", "expected host incarnation")
		f.StringVar(&presentationMode, "presentation-mode", "", "create or exact known reuse (default create)")
		f.StringVar(&reuseSource, "reuse-source-operation-id", "", "successful source presentation UUID for reuse")
		f.StringVar(&readyRetry, "ready-retry-operation-id", "", "successful attachment retry UUID")
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 {
		if action == "operation.inspect" && inspectID == "" && f.NArg() == 1 {
			inspectID = f.Arg(0)
		} else {
			fmt.Fprintln(stderr, "ygg: unexpected lifecycle arguments; use flags before positional values")
			return 2
		}
	}
	// JSON encoding substitutes malformed CLI bytes with U+FFFD. Check original
	// arguments before marshaling so a different valid checkout cannot be selected.
	for _, value := range []string{dir, dataRoot, stateRoot, cursor, path, branch, checkoutID, mode, base, root, operationID, checkoutRef, inspectID, planFile, attemptID, stage, reconcileMode, host, endpoint, incarnation, presentationMode, reuseSource, readyRetry, originOperationID} {
		if !utf8.ValidString(value) {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "CLI arguments must be valid UTF-8"))
		}
	}
	req := worktree.Request{Version: worktree.Version, RequestID: "cli", Action: action, Apply: apply, OperationID: operationID, AttemptID: attemptID}
	if planFile != "" {
		if !apply || operationID == "" {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Saved plan apply requires --apply and an explicit --operation-id (or original UUID positional argument)"))
		}
		// Intent flags are not silently ignored or regenerated from new defaults.
		conflict := false
		f.Visit(func(value *flag.Flag) {
			switch value.Name {
			case "plan-file", "apply", "operation-id", "attempt-id", "json":
			default:
				conflict = true
			}
		})
		if conflict {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Saved plan supplies original choices; do not combine it with intent flags"))
		}
		reader := stdin
		if planFile != "-" {
			file, err := os.Open(planFile)
			if err != nil {
				return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Cannot read selected saved plan"))
			}
			defer file.Close()
			reader = file
		}
		plan, err := worktree.DecodeSavedPlan(reader)
		if err != nil || plan.Action != action {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Invalid bounded complete saved plan for this action"))
		}
		req, err = worktree.SavedPlanRequest(plan, operationID, "cli")
		if err != nil || attemptID != req.AttemptID {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Saved plan operation/attempt identity does not match"))
		}
		if dir != "." {
			selected, err := filepath.Abs(dir)
			if err != nil || selected != req.SourceDir {
				return emitLifecycle(out, stderr, lifecycleError("invalid_request", "CLI source and saved source disagree"))
			}
		}
		if dataRoot == "" {
			dataRoot, err = defaultDataRoot()
			if err != nil {
				return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Invalid private data root"))
			}
		}
		return emitLifecycle(out, stderr, (worktree.Engine{StateRoot: stateRoot, DataRoot: dataRoot}).Handle(context.Background(), req))
	}
	if apply {
		return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Apply requires --plan-file and the original explicit operation UUID"))
	}
	var presentation *worktree.PresentationParams
	hostSelected, presentationModeSet := false, false
	f.Visit(func(value *flag.Flag) {
		switch value.Name {
		case "host", "host-endpoint", "host-instance", "presentation-mode", "reuse-source-operation-id", "ready-retry-operation-id":
			hostSelected = true
		}
		presentationModeSet = presentationModeSet || value.Name == "presentation-mode"
	})
	if hostSelected {
		if host == "" || endpoint == "" || incarnation == "" {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Host selection requires adapter, endpoint and expected incarnation"))
		}
		if presentationModeSet && presentationMode == "" {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Explicit presentation mode must not be empty"))
		}
		if presentationMode == "" {
			presentationMode = "create"
		}
		presentation = &worktree.PresentationParams{AdapterID: host, EndpointID: endpoint, HostInstance: incarnation, Mode: presentationMode, ReuseSourceOperationID: reuseSource, ReadyRetryOperationID: readyRetry}
	}
	if action != "capabilities" {
		var err error
		req.SourceDir, err = filepath.Abs(dir)
		if err != nil {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Cannot resolve invocation directory"))
		}
		for _, p := range []*string{&path, &root} {
			if *p != "" {
				*p, err = filepath.Abs(*p)
				if err != nil {
					return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Cannot resolve path"))
				}
			}
		}
		if dataRoot == "" {
			dataRoot, err = defaultDataRoot()
			if err != nil {
				return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Invalid private data root"))
			}
		}
	}
	var params any = struct{}{}
	switch action {
	case "list":
		params = worktree.ListParams{Limit: limit, Cursor: cursor}
	case "operation.inspect":
		params = worktree.InspectParams{OperationID: inspectID}
	case "open":
		params = worktree.OpenParams{Path: path, Branch: branch, CheckoutID: checkoutID, Presentation: presentation}
	case "create":
		params = worktree.CreateParams{BranchMode: mode, Branch: branch, Base: base, Path: path, WorktreeRoot: root, Presentation: presentation}
	case "remove":
		if mode != "operator_quiescent" && mode != "recover_leftover" || (mode == "recover_leftover") != (originOperationID != "") {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Leftover recovery requires its explicit mode and original create UUID; ordinary removal accepts no recovery origin"))
		}
		p := worktree.RemoveParams{Path: path, CheckoutID: checkoutID, CheckoutRef: checkoutRef, Force: force, Mode: mode, OriginOperationID: originOperationID}
		if quiescent {
			p.QuiescenceAck = &worktree.QuiescenceAck{CheckoutRef: checkoutRef, Confirmed: true}
		}
		params = p
	case "operation.retry":
		if reconcileMode != "" {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Retry accepts --stage, not --mode"))
		}
		params = worktree.RetryParams{Stage: stage}
	case "operation.reconcile":
		if stage != "" {
			return emitLifecycle(out, stderr, lifecycleError("invalid_request", "Reconcile accepts --mode, not --stage"))
		}
		params = worktree.ReconcileParams{Mode: reconcileMode}
	}
	if action == "operation.retry" || action == "operation.reconcile" {
		req.OperationID, req.AttemptID = operationID, attemptID
	}
	if action == "create" || action == "remove" || action == "open" && presentation != nil {
		if operationID == "" {
			var err error
			operationID, err = worktree.NewOperationID()
			if err != nil {
				return emitLifecycle(out, stderr, lifecycleError("identity_unavailable", "Cannot allocate preview identity"))
			}
		}
		req.OperationID = operationID
	}
	req.Params, _ = json.Marshal(params)
	r := (worktree.Engine{StateRoot: stateRoot, DataRoot: dataRoot}).Handle(context.Background(), req)
	if *jsonOutput || action == "capabilities" || strings.HasPrefix(action, "operation.") || r.Disposition == "preview" {
		return emitLifecycle(out, stderr, r)
	}
	if r.Error != nil {
		fmt.Fprintf(stderr, "ygg: %s: %s\n", r.Error.Code, r.Error.Message)
		return worktree.ExitCode(r)
	}
	if r.Checkout != nil {
		if strings.ContainsFunc(r.Checkout.Path, func(c rune) bool { return unicode.IsControl(c) || unicode.In(c, unicode.Cf) }) {
			fmt.Fprintln(stderr, "ygg: path requires --json for unambiguous safe output")
			return 1
		}
		fmt.Fprintln(out, r.Checkout.Path)
	}
	if r.Page != nil {
		for _, c := range r.Page.Items {
			fmt.Fprintf(out, "%s\t%s\t%s\n", strconv.QuoteToASCII(c.Path), strconv.QuoteToASCII(c.Branch), c.CheckoutRef)
		}
		fmt.Fprintf(out, "Total: %d; revision: %s\n", r.Page.Total, r.Page.Revision)
		if r.Page.NextCursor != "" {
			fmt.Fprintf(out, "Continuation: %s\n", r.Page.NextCursor)
		}
	}
	return worktree.ExitCode(r)
}
