package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/app"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

type gitUIReports struct {
	worktreebackend.Backend
	values   []worktreebackend.Outcome
	restored *bool
}

func (b gitUIReports) Outcomes() []worktreebackend.Outcome {
	if !*b.restored {
		panic("report read before terminal restoration/join")
	}
	return b.values
}

func TestGitUIReportsAllOutcomesAfterReturnWithStickyStatus(t *testing.T) {
	for _, mode := range []string{"success", "earlier unknown", "earlier partial", "earlier refused", "GUI error", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			restored := false
			values := []worktreebackend.Outcome{{Operation: worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: "/source\x1b[2J"}, OperationID: "op-first"}, Action: "remove", Native: true, Disposition: "succeeded", Historical: true, Phases: &worktreebackend.Phases{Git: "succeeded"}}}
			if strings.HasPrefix(mode, "earlier ") {
				values[0].Disposition = strings.TrimPrefix(mode, "earlier ")
				values[0].ExitCode = 1
				values[0].Diagnostic = "inspect\noriginal\x1b"
			}
			if mode == "earlier unknown" {
				values[0].Native = false
				values[0].Unconfirmed = true
			}
			values = append(values, worktreebackend.Outcome{Operation: worktreebackend.Operation{OperationID: "op-last"}, Action: "create", Native: true, Disposition: "succeeded"})
			var out, stderr bytes.Buffer
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				prepare: func(string, string, string) (app.EmbeddedOptions, error) {
					return app.EmbeddedOptions{Worktrees: gitUIReports{values: values, restored: &restored}}, nil
				},
				run: func(app.EmbeddedOptions) error {
					restored = true
					if mode == "GUI error" {
						return errors.New("UI\x1b failed")
					}
					if mode == "cancelled" {
						return context.Canceled
					}
					return nil
				},
			}
			code := runGitWith([]string{"ui"}, ".", "", "", strings.NewReader(""), &out, &stderr, services)
			want := 1
			if mode == "success" {
				want = 0
			}
			if mode == "cancelled" {
				want = 130
			}
			if code != want {
				t.Fatalf("code=%d want=%d: %s", code, want, stderr.String())
			}
			report := out.String() + stderr.String()
			if !strings.Contains(report, "op-first") || !strings.Contains(report, "op-last") || !strings.Contains(report, "historical=true") || !strings.Contains(report, "git=") || strings.ContainsRune(report, '\x1b') {
				t.Fatalf("unsafe/incomplete reporting: %q", report)
			}
			if mode == "GUI error" && (!strings.Contains(report, "Git UI") || !strings.Contains(report, "succeeded")) {
				t.Fatal("GUI failure erased native success", report)
			}
		})
	}
}

func TestGitUIHelpDescribesReviewedWorktrees(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := runGitWith([]string{"--help"}, ".", "", "", strings.NewReader(""), &out, &stderr, gitUIServices{}); code != 0 {
		t.Fatalf("help code=%d: %s", code, stderr.String())
	}
	if help := out.String(); !strings.Contains(help, "Reviewed create/remove") || !strings.Contains(help, "Worktrees panel") || strings.Contains(help, "read-only") {
		t.Fatalf("outdated native help: %s", help)
	}
}

func TestGitUIAttachReportsAfterRestorationAndRetainsFailures(t *testing.T) {
	for _, mode := range []string{"success", "unknown", "partial", "GUI error", "not attempted"} {
		t.Run(mode, func(t *testing.T) {
			restored := false
			first := worktreebackend.Outcome{SessionLocal: true, SessionKey: "attach-first\n\x1b", TargetPath: "target\x1b", Action: "attach", Disposition: "succeeded",
				Operation:         worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: "source\n\x1b"}},
				AttachmentEffects: &worktreebackend.AttachEffects{MetadataInitialized: true, AttachmentAttempted: true, Changed: true, LinksCreated: 2, StoreReleaseHealthy: true, CoordinatorReleaseHealthy: true},
				Phases:            &worktreebackend.Phases{Git: "not_attempted", Attachment: "succeeded", Setup: "not_requested", Presentation: "not_attempted"}}
			if mode == "unknown" || mode == "partial" {
				first.Disposition, first.ExitCode = mode, 1
				first.Unconfirmed = mode == "unknown"
				first.AttachmentEffects.MetadataUnconfirmed = mode == "unknown"
			}
			if mode == "not attempted" {
				first.AttachmentEffects.AttachmentAttempted = false
				first.AttachmentEffects.StoreReleaseHealthy = false
			}
			var out, stderr bytes.Buffer
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				prepare: func(string, string, string) (app.EmbeddedOptions, error) {
					return app.EmbeddedOptions{Worktrees: gitUIReports{restored: &restored, values: []worktreebackend.Outcome{first, {SessionLocal: true, SessionKey: "attach-last", Action: "attach", Disposition: "succeeded"}}}}, nil
				},
				run: func(app.EmbeddedOptions) error {
					restored = true
					if mode == "GUI error" {
						return errors.New("sticky UI failure")
					}
					return nil
				},
			}
			code := runGitWith([]string{"ui"}, ".", "", "", strings.NewReader(""), &out, &stderr, services)
			want := 1
			if mode == "success" || mode == "not attempted" {
				want = 0
			}
			if code != want {
				t.Fatalf("code=%d want=%d", code, want)
			}
			report := out.String()
			for _, text := range []string{"session-local", `attach-first\n\x1b`, `target="target\x1b"`, `source="source\n\x1b"`, "attach-last", "metadata_initialized_confirmed=true", "attachment_attempted=" + strconv.FormatBool(first.AttachmentEffects.AttachmentAttempted), "links_created=2", "store_release_healthy=" + strconv.FormatBool(first.AttachmentEffects.StoreReleaseHealthy), "coordinator_release_healthy=true", `git="not_attempted"`} {
				if !strings.Contains(report, text) {
					t.Errorf("missing %q: %s", text, report)
				}
			}
			if strings.Contains(report, "operation=") || strings.Contains(report, "inspect") || strings.ContainsRune(report, '\x1b') {
				t.Fatalf("unsafe durable identity/report: %q", report)
			}
		})
	}
}

func TestGitUITrackReportsAfterRestorationAllEffectsAndStickyFailures(t *testing.T) {
	for _, mode := range []string{"success", "earlier unknown", "earlier partial", "not attempted", "GUI error", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			restored := false
			name := "literal\n\x1b" + strings.Repeat("x", 2100) + "-identity-tail"
			e := &worktreebackend.TrackEffects{MetadataInitialized: true, MetadataUnconfirmed: false, ImportAttempted: true,
				RelativePath: name, BackupRef: "backups/" + name, SizeBytes: 123, BytesAcquired: 123,
				Staging: "confirmed", Central: "confirmed", Objects: "confirmed", Checkpoint: "confirmed", Exclude: "confirmed", Backup: "confirmed", SourceMoved: "confirmed", SourceLink: "confirmed", Config: "confirmed",
				OldCheckpoint: "old-private\n\x1b", NewCheckpoint: "new-private\n\x1b", StoreReleaseHealthy: true, CleanupHealthy: true, CoordinatorReleaseHealthy: true}
			first := worktreebackend.Outcome{SessionLocal: true, SessionKey: "track-first\n\x1b", TargetPath: "/checkout/" + name, Action: "track", Disposition: "succeeded", TrackEffects: e,
				Operation: worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: "/source\n\x1b"}},
				Phases:    &worktreebackend.Phases{Git: "not_attempted", Attachment: "not_attempted", Setup: "not_requested", Presentation: "not_attempted"}}
			if mode == "earlier unknown" || mode == "earlier partial" {
				first.Disposition, first.ExitCode = strings.TrimPrefix(mode, "earlier "), 3
				first.Unconfirmed = mode == "earlier unknown"
				e.MetadataUnconfirmed = mode == "earlier unknown"
				e.SourceLink, e.Config = "unconfirmed", "not_attempted"
				e.StoreReleaseHealthy, e.CleanupHealthy, e.CoordinatorReleaseHealthy = false, false, false
			}
			if mode == "not attempted" {
				e.ImportAttempted, e.StoreReleaseHealthy, e.CleanupHealthy = false, false, false
				e.BytesAcquired = 0
				e.Staging, e.Central, e.Objects, e.Checkpoint, e.Exclude, e.Backup, e.SourceMoved, e.SourceLink, e.Config = "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted", "not_attempted"
			}
			var out, stderr bytes.Buffer
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				prepare: func(string, string, string) (app.EmbeddedOptions, error) {
					return app.EmbeddedOptions{Worktrees: gitUIReports{restored: &restored, values: []worktreebackend.Outcome{first, {SessionLocal: true, SessionKey: "track-last", Action: "track", Disposition: "succeeded"}}}}, nil
				},
				run: func(app.EmbeddedOptions) error {
					restored = true
					if mode == "GUI error" {
						return errors.New("sticky UI failure")
					}
					if mode == "cancelled" {
						return context.Canceled
					}
					return nil
				},
			}
			want := first.ExitCode
			if mode == "GUI error" {
				want = 1
			}
			if mode == "cancelled" {
				want = 130
			}
			code := runGitWith([]string{"ui"}, ".", "", "", strings.NewReader(""), &out, &stderr, services)
			if code != want {
				t.Fatalf("code=%d want=%d: %s", code, want, stderr.String())
			}
			report := out.String()
			for _, text := range []string{"session-local", `review="track-first\n\x1b"`, "track-last", `action="track"`, "track effects", "track phases", "track effects unknown", "target=" + strconv.QuoteToASCII(first.TargetPath), "source=" + strconv.QuoteToASCII(first.Operation.Source.SourceDir),
				"relative_path=" + strconv.QuoteToASCII(name), "backup_ref=" + strconv.QuoteToASCII(e.BackupRef), "size_bytes=123", "bytes_acquired=" + strconv.FormatInt(e.BytesAcquired, 10),
				"old_private_checkpoint=" + strconv.QuoteToASCII(e.OldCheckpoint), "new_private_checkpoint=" + strconv.QuoteToASCII(e.NewCheckpoint),
				"metadata_initialized_confirmed=true", "metadata_initialization_unknown=" + strconv.FormatBool(e.MetadataUnconfirmed), "import_attempted=" + strconv.FormatBool(e.ImportAttempted),
				"store_release_healthy=" + strconv.FormatBool(e.StoreReleaseHealthy), "cleanup_healthy=" + strconv.FormatBool(e.CleanupHealthy), "coordinator_release_healthy=" + strconv.FormatBool(e.CoordinatorReleaseHealthy),
				`git="not_attempted" attachment="not_attempted"`,
			} {
				if !strings.Contains(report, text) {
					t.Errorf("missing %q in report", text)
				}
			}
			for key, state := range map[string]string{"staging": e.Staging, "central": e.Central, "objects": e.Objects, "checkpoint": e.Checkpoint, "exclude": e.Exclude, "backup": e.Backup, "source_moved": e.SourceMoved, "source_link": e.SourceLink, "config": e.Config} {
				if !strings.Contains(report, key+"="+strconv.QuoteToASCII(state)) {
					t.Errorf("missing track phase %s", key)
				}
			}
			if strings.Contains(report, "operation=") || strings.Contains(report, "inspect") || strings.Contains(report, "attachment effects") || strings.ContainsRune(report, '\x1b') {
				t.Fatalf("unsafe or misidentified report: %q", report)
			}
		})
	}
}

func TestGitUIInitializeReportsAfterRestorationAllPhasesAndStickyFailures(t *testing.T) {
	for _, mode := range []string{"success", "earlier unknown", "earlier partial", "not published", "not attempted", "metadata only unknown", "GUI error", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			restored := false
			data := "/data root\n\x1b" + strings.Repeat("x", 2100) + "-identity-tail"
			e := &worktreebackend.PrivateInitializeEffects{MetadataInitialized: true, InitializeAttempted: true, DataRoot: data, StoreRoot: data + "/derived-hash", ParentsCreated: 3,
				Parents: "confirmed", Staging: "confirmed", Publication: "confirmed", Durability: "confirmed", StoreReleaseHealthy: true, CleanupHealthy: true, CoordinatorReleaseHealthy: true}
			first := worktreebackend.Outcome{SessionLocal: true, SessionKey: "initialize-first\n\x1b", TargetPath: e.StoreRoot, Action: "initialize", Disposition: "succeeded", InitializeEffects: e,
				Operation: worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: "/source\n\x1b"}},
				Phases:    &worktreebackend.Phases{Git: "not_attempted", Attachment: "not_attempted", Setup: "not_requested", Presentation: "not_attempted"}}
			if mode == "earlier unknown" || mode == "earlier partial" {
				first.Disposition, first.ExitCode = strings.TrimPrefix(mode, "earlier "), 3
				first.Unconfirmed = mode == "earlier unknown"
				e.MetadataUnconfirmed = mode == "earlier unknown"
				e.Publication, e.Durability = "unconfirmed", "unconfirmed"
				e.StoreReleaseHealthy, e.CleanupHealthy, e.CoordinatorReleaseHealthy = false, false, false
			}
			if mode == "not published" {
				first.Disposition, first.ExitCode = "refused", 1
				e.Publication, e.Durability = "not_published", "not_attempted"
			}
			if mode == "not attempted" || mode == "metadata only unknown" {
				e.InitializeAttempted, e.StoreReleaseHealthy, e.CleanupHealthy = false, false, false
				e.ParentsCreated = 0
				e.Parents, e.Staging, e.Publication, e.Durability = "not_attempted", "not_attempted", "not_attempted", "not_attempted"
				if mode == "metadata only unknown" {
					e.MetadataUnconfirmed = true
					first.Unconfirmed, first.ExitCode, first.Disposition = true, 2, "unknown"
				}
			}
			var out, stderr bytes.Buffer
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				prepare: func(string, string, string) (app.EmbeddedOptions, error) {
					return app.EmbeddedOptions{Worktrees: gitUIReports{restored: &restored, values: []worktreebackend.Outcome{first, {SessionLocal: true, SessionKey: "initialize-last", Action: "initialize", Disposition: "succeeded"}}}}, nil
				},
				run: func(app.EmbeddedOptions) error {
					restored = true
					if mode == "GUI error" {
						return errors.New("sticky UI failure")
					}
					if mode == "cancelled" {
						return context.Canceled
					}
					return nil
				},
			}
			want := first.ExitCode
			if mode == "GUI error" {
				want = 1
			}
			if mode == "cancelled" {
				want = 130
			}
			code := runGitWith([]string{"ui"}, ".", "", "", strings.NewReader(""), &out, &stderr, services)
			if code != want {
				t.Fatalf("code=%d want=%d: %s", code, want, stderr.String())
			}
			report := out.String()
			for _, text := range []string{"session-local", `review="initialize-first\n\x1b"`, "initialize-last", `action="initialize"`, "initialize effects", "initialize phases", "initialize effects unknown",
				"target=" + strconv.QuoteToASCII(first.TargetPath), "source=" + strconv.QuoteToASCII(first.Operation.Source.SourceDir), "data_root=" + strconv.QuoteToASCII(data), "store_root=" + strconv.QuoteToASCII(e.StoreRoot),
				"parents_created=" + strconv.Itoa(e.ParentsCreated), "metadata_initialized_confirmed=true", "metadata_initialization_unknown=" + strconv.FormatBool(e.MetadataUnconfirmed), "initialize_attempted=" + strconv.FormatBool(e.InitializeAttempted),
				"store_release_healthy=" + strconv.FormatBool(e.StoreReleaseHealthy), "cleanup_healthy=" + strconv.FormatBool(e.CleanupHealthy), "coordinator_release_healthy=" + strconv.FormatBool(e.CoordinatorReleaseHealthy), `git="not_attempted" attachment="not_attempted"`,
			} {
				if !strings.Contains(report, text) {
					t.Errorf("missing %q in initialize report", text)
				}
			}
			for key, state := range map[string]string{"parents": e.Parents, "staging": e.Staging, "publication": e.Publication, "durability": e.Durability} {
				if !strings.Contains(report, key+"="+strconv.QuoteToASCII(state)) {
					t.Errorf("missing initialize phase %s", key)
				}
			}
			if strings.Contains(report, "operation=") || strings.Contains(report, "inspect") || strings.Contains(report, "attachment effects") || strings.Contains(report, "track effects") || strings.ContainsRune(report, '\x1b') {
				t.Fatalf("unsafe or misidentified initialize report: %q", report)
			}
		})
	}
}
