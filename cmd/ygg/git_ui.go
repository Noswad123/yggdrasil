package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jesseduffield/lazygit/pkg/app"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"golang.org/x/term"
	"yggdrasil/internal/gitui"
)

const gitUIUsage = `Usage: ygg [-C SOURCE] [--data-root ROOT] [--state-root ROOT] [git ui]
With no command, open the Git UI for the current directory (or -C SOURCE).
Native Git UI with Yggdrasil worktree listing, switching and selected-checkout details.
Reviewed create/remove and session-local attach/track/initialize/settings actions are available in the Worktrees panel.
Requires interactive input and output terminals. No private store is initialized automatically.
`

type gitUIServices struct {
	terminal func(io.Reader, io.Writer) bool
	prepare  func(string, string, string) (app.EmbeddedOptions, error)
	run      func(app.EmbeddedOptions) error
}

func runGit(args []string, source, dataRoot, stateRoot string, in io.Reader, out, stderr io.Writer) int {
	return runGitWith(args, source, dataRoot, stateRoot, in, out, stderr, gitUIServices{
		terminal: func(in io.Reader, out io.Writer) bool {
			i, iok := in.(*os.File)
			o, ook := out.(*os.File)
			return iok && ook && term.IsTerminal(int(i.Fd())) && term.IsTerminal(int(o.Fd()))
		},
		prepare: gitui.Prepare,
		run:     gitui.Run,
	})
}

func runGitWith(args []string, source, dataRoot, stateRoot string, in io.Reader, out, stderr io.Writer, services gitUIServices) int {
	if len(args) == 0 || len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(out, gitUIUsage)
		return 0
	}
	for _, value := range append([]string{source, dataRoot, stateRoot}, args...) {
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			fmt.Fprintln(stderr, "ygg: Git UI arguments must be valid UTF-8 without NUL bytes")
			return 2
		}
	}
	if args[0] != "ui" {
		fmt.Fprintln(stderr, "ygg: expected git ui; use git --help")
		return 2
	}
	f := flags("ygg git ui", stderr)
	f.Usage = func() { fmt.Fprint(stderr, gitUIUsage) }
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 {
		fmt.Fprintln(stderr, "ygg: git ui accepts no positional operands")
		return 2
	}
	if services.terminal == nil || !services.terminal(in, out) {
		fmt.Fprintln(stderr, "ygg: git ui requires interactive input and output terminals")
		return 1
	}
	opts, err := services.prepare(source, dataRoot, stateRoot)
	code := 0
	if err == nil {
		err = services.run(opts)
		// The returning runner has joined native work and restored the terminal.
		if reporter, ok := opts.Worktrees.(worktreebackend.OutcomeReporter); ok {
			for _, outcome := range reporter.Outcomes() {
				if outcome.SessionLocal {
					fmt.Fprintf(out, "ygg: session-local review=%s target=%s action=%s disposition=%s unconfirmed=%t exit_code=%d source=%s\n",
						strconv.QuoteToASCII(outcome.SessionKey), strconv.QuoteToASCII(outcome.TargetPath), strconv.QuoteToASCII(outcome.Action), strconv.QuoteToASCII(outcome.Disposition), outcome.Unconfirmed, outcome.ExitCode, strconv.QuoteToASCII(outcome.Operation.Source.SourceDir))
					if outcome.Action == "initialize" || outcome.InitializeEffects != nil {
						printGitUIInitializeEffects(out, outcome.InitializeEffects)
					} else if outcome.Action == "track" || outcome.TrackEffects != nil {
						printGitUITrackEffects(out, outcome.TrackEffects)
					} else if outcome.Action == "settings" || outcome.SettingsEffects != nil {
						printGitUISettingsEffects(out, outcome.SettingsEffects)
					} else if e := outcome.AttachmentEffects; e != nil {
						fmt.Fprintf(out, "  attachment effects metadata_initialized_confirmed=%t metadata_initialization_unknown=%t attachment_attempted=%t changed=%t links_created=%d store_release_healthy=%t coordinator_release_healthy=%t\n",
							e.MetadataInitialized, e.MetadataUnconfirmed, e.AttachmentAttempted, e.Changed, e.LinksCreated, e.StoreReleaseHealthy, e.CoordinatorReleaseHealthy)
					} else {
						fmt.Fprintln(out, "  attachment effects unknown")
					}
				} else {
					fmt.Fprintf(out, "ygg: native worktree source=%s operation=%s action=%s disposition=%s historical=%t native=%t unconfirmed=%t exit_code=%d\n",
						strconv.QuoteToASCII(outcome.Operation.Source.SourceDir), strconv.QuoteToASCII(outcome.Operation.OperationID), strconv.QuoteToASCII(outcome.Action), strconv.QuoteToASCII(outcome.Disposition), outcome.Historical, outcome.Native, outcome.Unconfirmed, outcome.ExitCode)
				}
				if p := outcome.Phases; p != nil {
					fmt.Fprintf(out, "  phases git=%s attachment=%s setup=%s presentation=%s\n", strconv.QuoteToASCII(p.Git), strconv.QuoteToASCII(p.Attachment), strconv.QuoteToASCII(p.Setup), strconv.QuoteToASCII(p.Presentation))
				}
				if e := outcome.Error; e != nil {
					fmt.Fprintf(out, "  error code=%s message=%s\n", strconv.QuoteToASCII(e.Code), strconv.QuoteToASCII(e.Message))
				}
				if outcome.Diagnostic != "" {
					fmt.Fprintf(out, "  diagnostic=%s\n", strconv.QuoteToASCII(outcome.Diagnostic))
				}
				if outcome.ExitCode > code {
					code = outcome.ExitCode
				}
				if (outcome.Unconfirmed || outcome.Disposition != "succeeded") && code == 0 {
					code = 1
				}
			}
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "ygg: Git UI: %s\n", strconv.QuoteToASCII(err.Error()))
		if errors.Is(err, context.Canceled) {
			return 130
		}
		if code == 0 {
			code = 1
		}
	}
	return code
}

func printGitUITrackEffects(out io.Writer, e *worktreebackend.TrackEffects) {
	if e == nil {
		fmt.Fprintln(out, "  track effects unknown")
		return
	}
	fmt.Fprintf(out, "  track effects metadata_initialized_confirmed=%t metadata_initialization_unknown=%t import_attempted=%t relative_path=%s backup_ref=%s size_bytes=%d bytes_acquired=%d old_private_checkpoint=%s new_private_checkpoint=%s store_release_healthy=%t cleanup_healthy=%t coordinator_release_healthy=%t\n",
		e.MetadataInitialized, e.MetadataUnconfirmed, e.ImportAttempted, strconv.QuoteToASCII(e.RelativePath), strconv.QuoteToASCII(e.BackupRef), e.SizeBytes, e.BytesAcquired, strconv.QuoteToASCII(e.OldCheckpoint), strconv.QuoteToASCII(e.NewCheckpoint), e.StoreReleaseHealthy, e.CleanupHealthy, e.CoordinatorReleaseHealthy)
	fmt.Fprintf(out, "  track phases staging=%s central=%s objects=%s checkpoint=%s exclude=%s backup=%s source_moved=%s source_link=%s config=%s\n",
		strconv.QuoteToASCII(e.Staging), strconv.QuoteToASCII(e.Central), strconv.QuoteToASCII(e.Objects), strconv.QuoteToASCII(e.Checkpoint), strconv.QuoteToASCII(e.Exclude), strconv.QuoteToASCII(e.Backup), strconv.QuoteToASCII(e.SourceMoved), strconv.QuoteToASCII(e.SourceLink), strconv.QuoteToASCII(e.Config))
}

func printGitUISettingsEffects(out io.Writer, e *worktreebackend.SettingsEffects) {
	if e == nil {
		fmt.Fprintln(out, "  settings effects unknown")
		return
	}
	fmt.Fprintf(out, "  settings effects document=%s publication=%s namespace_initialized_confirmed=%t\n",
		strconv.QuoteToASCII(e.Document), strconv.QuoteToASCII(e.Publication), e.NamespaceInitialized)
}

func printGitUIInitializeEffects(out io.Writer, e *worktreebackend.PrivateInitializeEffects) {
	if e == nil {
		fmt.Fprintln(out, "  initialize effects unknown")
		return
	}
	fmt.Fprintf(out, "  initialize effects metadata_initialized_confirmed=%t metadata_initialization_unknown=%t initialize_attempted=%t data_root=%s store_root=%s parents_created=%d store_release_healthy=%t cleanup_healthy=%t coordinator_release_healthy=%t\n",
		e.MetadataInitialized, e.MetadataUnconfirmed, e.InitializeAttempted, strconv.QuoteToASCII(e.DataRoot), strconv.QuoteToASCII(e.StoreRoot), e.ParentsCreated, e.StoreReleaseHealthy, e.CleanupHealthy, e.CoordinatorReleaseHealthy)
	fmt.Fprintf(out, "  initialize phases parents=%s staging=%s publication=%s durability=%s\n",
		strconv.QuoteToASCII(e.Parents), strconv.QuoteToASCII(e.Staging), strconv.QuoteToASCII(e.Publication), strconv.QuoteToASCII(e.Durability))
}
