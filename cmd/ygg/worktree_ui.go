package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"unicode/utf8"

	"golang.org/x/term"

	"yggdrasil/internal/worktree"
	"yggdrasil/internal/worktreeui"
)

const worktreeUIUsage = `Usage: ygg [-C SOURCE] [--data-root ROOT] [--state-root ROOT] worktree ui
Standalone terminal browser and reviewed create/remove client (Linux/macOS).
No host provider is selected, no shell directory is changed and no terminal is launched.
Catppuccin Mocha; Vim-like NORMAL/INSERT modes.
NORMAL: j/k move, gg/G first/last, h/l controls, Ctrl+D/U half-page, [/] native pages.
/ searches the current page; s edits source; n create, o/Enter open, d remove, r refresh.
Forms: i/a edit, Escape returns to NORMAL, p previews, Space toggles acknowledgements.
Remove: f requests a separate force preview; it never bypasses required acknowledgements.
Review: y explicitly applies, n/Escape goes back; Enter never applies. v toggles native details.
Result: i inspects the retained operation. q closes after admitted work returns.
R opens Recovery from inventory/results. Enter an original operation UUID to inspect.
Recovery: Space chooses Observe or Retry attachment, I inspects, p previews; y applies only in Review.
Observe records evidence only; it does not resolve or resume unknown execution.
S opens local Settings; L edits the selected checkout's label; J/K drafts page-local order.
Settings: p reviews placement only, P reviews labels/order only; y saves the reviewed document.
Blank placement restores sibling defaults for future creates; existing checkouts never move.
INSERT: text edits the field, Ctrl+U clears it; pasted text never activates commands.
Enter loads an edited source; Enter in other fields finishes editing without submitting.
Ctrl+C requests cooperative cancellation; Ctrl+Q remains an alternative close key.
Closing never claims rollback. The native operation summary is printed after restoration.
`

type uiServices struct {
	terminal func(io.Reader, io.Writer) bool
	driver   func() (worktreeui.Driver, error)
	run      func(context.Context, worktreeui.Driver, worktreeui.Backend, worktreeui.Options) (worktreeui.ExitSummary, error)
}

func runWorktreeUI(args []string, source, dataRoot, stateRoot string, in io.Reader, out, stderr io.Writer) int {
	return runWorktreeUIWith(args, source, dataRoot, stateRoot, in, out, stderr, uiServices{
		terminal: func(in io.Reader, out io.Writer) bool {
			input, inputOK := in.(*os.File)
			output, outputOK := out.(*os.File)
			return inputOK && outputOK && term.IsTerminal(int(input.Fd())) && term.IsTerminal(int(output.Fd()))
		},
		driver: worktreeui.NewTerminal,
		run:    worktreeui.Run,
	})
}

func runWorktreeUIWith(args []string, source, dataRoot, stateRoot string, in io.Reader, out, stderr io.Writer, services uiServices) int {
	f := flags("ygg worktree ui", stderr)
	f.Usage = func() { fmt.Fprint(stderr, worktreeUIUsage) }
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 {
		fmt.Fprintln(stderr, "ygg: worktree ui accepts no positional operands")
		return 2
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		fmt.Fprintln(stderr, "ygg: worktree ui supports Linux and macOS only")
		return 1
	}
	for _, value := range []string{source, dataRoot, stateRoot} {
		if !utf8.ValidString(value) {
			fmt.Fprintln(stderr, "ygg: UI paths must be valid UTF-8")
			return 2
		}
	}
	var err error
	source, err = filepath.Abs(source)
	if err != nil {
		fmt.Fprintln(stderr, "ygg: cannot resolve UI source")
		return 2
	}
	if dataRoot == "" {
		dataRoot, err = defaultDataRoot()
		if err != nil {
			fmt.Fprintln(stderr, "ygg: cannot resolve private data root")
			return 2
		}
	}
	if services.terminal == nil || !services.terminal(in, out) {
		fmt.Fprintln(stderr, "ygg: worktree ui requires interactive input and output terminals; use worktree list --json or worktree api for redirected I/O")
		return 1
	}
	driver, err := services.driver()
	if err != nil {
		fmt.Fprintln(stderr, "ygg: cannot initialize a supported terminal")
		return 1
	}
	ctx, stop := uiSignalContext()
	defer stop()
	summary, runErr := services.run(ctx, driver, worktree.Engine{DataRoot: dataRoot, StateRoot: stateRoot}, worktreeui.Options{SourceDir: source})
	// Run joins owned work and restores the terminal before returning. Do not
	// interpolate paths as shell snippets or emit raw control/format characters.
	if summary.Operation != nil {
		r := summary.Operation
		id := "unavailable"
		if r.OperationID != nil {
			id = *r.OperationID
		}
		fmt.Fprintf(out, "Worktree operation %s: %s\nSource: %s\n", strconv.QuoteToASCII(id), strconv.QuoteToASCII(r.Disposition), strconv.QuoteToASCII(summary.SourceDir))
		if r.Phases != nil {
			p := r.Phases
			fmt.Fprintf(out, "Git=%s attachment=%s setup=%s presentation=%s\n", strconv.QuoteToASCII(p.Git.State), strconv.QuoteToASCII(p.Attachment.State), strconv.QuoteToASCII(p.Setup.State), strconv.QuoteToASCII(p.Presentation.State))
		}
		if r.Error != nil {
			fmt.Fprintf(out, "Error: %s\n", strconv.QuoteToASCII(r.Error.Code))
		}
		fmt.Fprintln(out, "Use worktree operation inspect with this operation ID and the source above. Closing is not rollback.")
	}
	if baseline := summary.RecoveryBaseline; baseline != nil {
		label := "Original recovery parent evidence"
		if baseline.FromInspection {
			label = "Inspected recovery parent (historical read)"
		}
		fmt.Fprintf(out, "%s\nSource: %s\nOriginal operation: %s\n", label, strconv.QuoteToASCII(baseline.SourceDir), strconv.QuoteToASCII(baseline.OperationID))
		printUIRecoveryResponse(out, baseline.Response)
	}
	if stage := summary.LastStage; stage != nil {
		fmt.Fprintf(out, "Recovery attempt %s (%s)\nSource: %s\nOriginal operation: %s\n", strconv.QuoteToASCII(stage.AttemptID), strconv.QuoteToASCII(stage.Action), strconv.QuoteToASCII(stage.SourceDir), strconv.QuoteToASCII(stage.OperationID))
		printUIRecoveryResponse(out, stage.Response)
		if stage.Err != "" {
			fmt.Fprintf(out, "Recovery request error: %s\n", strconv.QuoteToASCII(stage.Err))
		}
		if stage.Err == "" && stage.Response.Error == nil && stage.Response.Disposition == "succeeded" {
			if stage.Action == "operation.reconcile" {
				fmt.Fprintln(out, "Observation recorded. Execution outcomes were not resolved or resumed.")
			} else if stage.Action == "operation.retry" {
				fmt.Fprintln(out, "Attachment attempt succeeded. Original parent receipt remains unchanged.")
			}
		}
		fmt.Fprintln(out, "Inspect the original operation or this exact attempt ID with the source above. Closing is not rollback.")
	}
	if latest := summary.LatestMutation; latest != nil {
		// Retained parent and stage evidence are independent of recency. A failed
		// preparation may have no new Operation response to print above at all.
		represented := false
		if latest.Action == "create" || latest.Action == "remove" {
			r := summary.Operation
			represented = latest.Err == "" && r != nil && r.OperationID != nil && *r.OperationID == latest.OperationID && summary.SourceDir == latest.SourceDir && r.Disposition == latest.Response.Disposition
		} else if stage := summary.LastStage; stage != nil {
			represented = stage.SourceDir == latest.SourceDir && stage.OperationID == latest.OperationID && stage.AttemptID == latest.AttemptID && stage.Action == latest.Action && stage.Err == latest.Err
		}
		if !represented {
			fmt.Fprintf(out, "Latest admitted request: %s\nSource: %s\nOperation: %s\n", strconv.QuoteToASCII(latest.Action), strconv.QuoteToASCII(latest.SourceDir), strconv.QuoteToASCII(latest.OperationID))
			if latest.AttemptID != "" {
				fmt.Fprintf(out, "Attempt: %s\n", strconv.QuoteToASCII(latest.AttemptID))
			}
			printUIRecoveryResponse(out, latest.Response)
			if latest.Err != "" {
				fmt.Fprintf(out, "Request error: %s\n", strconv.QuoteToASCII(latest.Err))
			}
		}
	}
	if prefs := summary.PreferenceOutcome; prefs != nil {
		certainty := "not published"
		switch prefs.Result.Publication {
		case worktree.PublishedUnconfirmed:
			certainty = "publication unconfirmed; do not automatically retry"
		case worktree.PublishedSynced:
			certainty = "published and synced"
		}
		fmt.Fprintf(out, "Preferences document: %s\nSource: %s\nPublication: %s\nNamespace metadata initialized: %t\n", strconv.QuoteToASCII(string(prefs.DocumentKind)), strconv.QuoteToASCII(prefs.SourceDir), strconv.QuoteToASCII(certainty), prefs.Result.NamespaceInitialized)
		if prefs.Err != nil {
			fmt.Fprintf(out, "Preferences error: %s\n", strconv.QuoteToASCII(prefs.Err.Error()))
		}
		fmt.Fprintln(out, "Only the reviewed document was targeted. Reopen Settings for fresh observations before another Save.")
	}
	if runErr != nil {
		fmt.Fprintln(stderr, "ygg: UI stopped; inspect any reported operation. Closing does not prove effects were undone")
		if errors.Is(runErr, context.Canceled) {
			return 130
		}
		return 1
	}
	if summary.LatestWasPreferences {
		prefs := summary.PreferenceOutcome
		if prefs == nil || prefs.Err != nil || prefs.Result.Publication != worktree.PublishedSynced {
			return 1
		}
		return 0
	}
	if latest := summary.LatestMutation; latest != nil {
		if latest.Err != "" {
			return 1
		}
		return worktree.ExitCode(latest.Response)
	}
	if summary.LastStage != nil {
		if summary.LastStage.Err != "" {
			return 1
		}
		return worktree.ExitCode(summary.LastStage.Response)
	}
	if summary.Operation != nil {
		return worktree.ExitCode(*summary.Operation)
	}
	return 0
}

func printUIRecoveryResponse(out io.Writer, r worktree.Response) {
	if r.Disposition != "" {
		fmt.Fprintf(out, "Disposition: %s (historical=%t)\n", strconv.QuoteToASCII(r.Disposition), r.Historical)
	} else {
		fmt.Fprintln(out, "No native result available; no execution outcome is inferred.")
	}
	if r.AttemptID != nil {
		fmt.Fprintf(out, "Native attempt: %s\n", strconv.QuoteToASCII(*r.AttemptID))
	}
	if r.Receipt != nil {
		fmt.Fprintf(out, "Receipt identity: %s\n", strconv.QuoteToASCII(r.Receipt.OperationID))
		fmt.Fprintf(out, "Receipt status: %s; pending phase: %s\n", strconv.QuoteToASCII(r.Receipt.Status), strconv.QuoteToASCII(r.Receipt.PendingPhase))
	}
	phases := r.Phases
	if phases == nil && r.Receipt != nil {
		// A successful inspection is a historical read, not successful execution.
		// Its authoritative phase evidence lives on the returned receipt.
		phases = &r.Receipt.Phases
	}
	if phases != nil {
		p := phases
		fmt.Fprintf(out, "Git=%s attachment=%s setup=%s presentation=%s\n", strconv.QuoteToASCII(p.Git.State), strconv.QuoteToASCII(p.Attachment.State), strconv.QuoteToASCII(p.Setup.State), strconv.QuoteToASCII(p.Presentation.State))
	}
	if r.Error != nil {
		fmt.Fprintf(out, "Error: %s\n", strconv.QuoteToASCII(r.Error.Code))
	}
}
