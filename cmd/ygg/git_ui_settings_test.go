package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/app"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
)

func TestGitUISettingsReportsIndependentEvidenceAndStickyUncertainty(t *testing.T) {
	for _, mode := range []string{"synced", "synced error", "unconfirmed", "not published", "panic"} {
		t.Run(mode, func(t *testing.T) {
			restored := false
			first := worktreebackend.Outcome{SessionLocal: true, SessionKey: "settings-first\n\x1b", TargetPath: "/state/preferences.json", Action: "settings", Disposition: "succeeded",
				SettingsEffects: &worktreebackend.SettingsEffects{Document: "labels\n\x1b", Publication: "synced", NamespaceInitialized: true}}
			if mode != "synced" {
				first.Disposition, first.Unconfirmed, first.ExitCode = "unknown", true, 1
			}
			switch mode {
			case "unconfirmed":
				first.SettingsEffects.Publication = "unconfirmed"
			case "not published":
				first.SettingsEffects.Publication = "not_published"
			case "panic":
				first.SettingsEffects = nil
			}
			var out, stderr bytes.Buffer
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				prepare: func(string, string, string) (app.EmbeddedOptions, error) {
					return app.EmbeddedOptions{Worktrees: gitUIReports{restored: &restored, values: []worktreebackend.Outcome{first,
						{SessionLocal: true, SessionKey: "settings-last", Action: "settings", Disposition: "succeeded", SettingsEffects: &worktreebackend.SettingsEffects{Document: "placement", Publication: "synced"}},
					}}}, nil
				},
				run: func(app.EmbeddedOptions) error { restored = true; return nil },
			}
			code := runGitWith([]string{"ui"}, ".", "", "", strings.NewReader(""), &out, &stderr, services)
			want := 0
			if mode != "synced" {
				want = 1
			}
			if code != want {
				t.Fatalf("code=%d want=%d: %s", code, want, stderr.String())
			}
			report := out.String()
			if strings.ContainsRune(report, '\x1b') || strings.Contains(report, "attachment effects") || strings.Contains(report, "operation=") || !strings.Contains(report, "settings-last") {
				t.Fatalf("unsafe or misleading settings report: %q", report)
			}
			if mode == "panic" {
				if !strings.Contains(report, "settings effects unknown") {
					t.Fatal(report)
				}
			} else if !strings.Contains(report, `document="labels\n\x1b"`) || !strings.Contains(report, "namespace_initialized_confirmed=true") || !strings.Contains(report, `publication="`+first.SettingsEffects.Publication+`"`) {
				t.Fatal(report)
			}
		})
	}
}
