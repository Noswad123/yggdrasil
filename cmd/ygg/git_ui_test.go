package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/app"
	"github.com/jesseduffield/lazygit/pkg/app/daemon"
	"github.com/sirupsen/logrus"
	"yggdrasil/internal/hookbridge"
)

func TestGitUIValidatesBeforePreparation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		source string
		tty    bool
		code   int
	}{
		{"help", []string{"--help"}, ".", false, 0},
		{"ui help", []string{"ui", "--help"}, ".", false, 0},
		{"empty help", nil, ".", false, 0},
		{"unknown action", []string{"other"}, ".", true, 2},
		{"unknown flag", []string{"ui", "--unknown"}, ".", true, 2},
		{"operand", []string{"ui", "extra"}, ".", true, 2},
		{"bad utf8 source", []string{"ui"}, string([]byte{0xff}), true, 2},
		{"bad utf8 operand", []string{"ui", string([]byte{0xff})}, ".", true, 2},
		{"nul source", []string{"ui"}, "/bad\x00", true, 2},
		{"non tty", []string{"ui"}, ".", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return tc.tty },
				prepare: func(string, string, string) (app.EmbeddedOptions, error) {
					t.Fatal("validation initialized engine")
					return app.EmbeddedOptions{}, nil
				},
				run: func(app.EmbeddedOptions) error { t.Fatal("validation initialized terminal"); return nil },
			}
			if code := runGitWith(tc.args, tc.source, "", "", strings.NewReader(""), &out, &stderr, services); code != tc.code {
				t.Fatalf("code=%d: %s", code, stderr.String())
			}
		})
	}
}

func TestGitUIInjectableRunnerAndPreparationErrors(t *testing.T) {
	for _, mode := range []string{"success", "prepare error", "runner error"} {
		t.Run(mode, func(t *testing.T) {
			var out, stderr bytes.Buffer
			prepared, ran := false, false
			services := gitUIServices{
				terminal: func(io.Reader, io.Writer) bool { return true },
				prepare: func(source, data, state string) (app.EmbeddedOptions, error) {
					prepared = true
					if source != "source" || data != "/data" || state != "/state" {
						t.Fatal(source, data, state)
					}
					if mode == "prepare error" {
						return app.EmbeddedOptions{}, errors.New("bad default root")
					}
					return app.EmbeddedOptions{SourceDir: "/canonical/source"}, nil
				},
				run: func(opts app.EmbeddedOptions) error {
					ran = true
					if opts.SourceDir != "/canonical/source" {
						t.Fatal(opts)
					}
					if mode == "runner error" {
						return errors.New("UI returned")
					}
					return nil
				},
			}
			code := runGitWith([]string{"ui"}, "source", "/data", "/state", strings.NewReader(""), &out, &stderr, services)
			if !prepared || ran != (mode != "prepare error") || (code == 0) != (mode == "success") {
				t.Fatalf("prepare=%v run=%v code=%d: %s", prepared, ran, code, stderr.String())
			}
		})
	}
}

func TestGitUICommandRoutingAndExplicitHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"--help"}, {"worktree", "--help"}, {"git", "--help"}, {"git", "ui", "--help"}, {"--state-root", "/state", "git", "ui", "--help"}} {
		var out, stderr bytes.Buffer
		if code := run(args, &out, &stderr); code != 0 {
			t.Fatalf("%v code=%d: %s", args, code, stderr.String())
		}
		if args[0] == "help" {
			if out.String() != usage {
				t.Fatal("explicit help changed")
			}
		}
		if len(args) == 1 && args[0] == "--help" {
			if stderr.String() != usage {
				t.Fatal("global help changed")
			}
		}
	}
	var out, stderr bytes.Buffer
	if code := run([]string{"git", "ui"}, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "requires interactive") {
		t.Fatalf("non-TTY code=%d: %s", code, stderr.String())
	}
}

func TestGitUIDefaultAndFlagsOnlyUseExplicitUIRoute(t *testing.T) {
	for _, prefix := range [][]string{
		nil, {"-C", "/source"}, {"-C", "relative/source"},
		{"--data-root", "/private"}, {"--state-root", "/lifecycle"},
		{"-C", "/source", "--data-root", "/private", "--state-root", "/lifecycle"},
	} {
		var implicitOut, implicitErr, explicitOut, explicitErr bytes.Buffer
		explicit := append(append([]string(nil), prefix...), "git", "ui")
		implicitCode := run(prefix, &implicitOut, &implicitErr)
		explicitCode := run(explicit, &explicitOut, &explicitErr)
		if implicitCode != 1 || explicitCode != implicitCode || implicitOut.String() != explicitOut.String() || implicitErr.String() != explicitErr.String() ||
			!strings.Contains(implicitErr.String(), "requires interactive input and output terminals") {
			t.Fatalf("%q: implicit=(%d,%q,%q), explicit=(%d,%q,%q)", prefix, implicitCode, &implicitOut, &implicitErr, explicitCode, &explicitOut, &explicitErr)
		}
		if implicitOut.Len() != 0 {
			t.Fatal("bare non-interactive invocation must not fall back to help")
		}
	}
	// Explicit help remains available, even with no command and arbitrary roots.
	for _, suffix := range []string{"--help", "-h"} {
		var out, stderr bytes.Buffer
		if code := run([]string{"-C", "/not-a-repository", "--data-root", "/private", "--state-root", "/state", suffix}, &out, &stderr); code != 0 || stderr.String() != usage || out.Len() != 0 {
			t.Fatalf("help initialized UI or inspected roots: code=%d out=%s stderr=%s", code, &out, &stderr)
		}
	}
}

func TestGitUIMalformedRootFlagsRefusedBeforeTTY(t *testing.T) {
	for _, flag := range []string{"-C", "--data-root", "--state-root"} {
		for _, value := range []string{string([]byte{0xff}), "/bad\x00root"} {
			for _, suffix := range [][]string{nil, {"git", "ui"}} {
				var out, stderr bytes.Buffer
				args := append([]string{flag, value}, suffix...)
				if code := run(args, &out, &stderr); code != 2 || !strings.Contains(stderr.String(), "valid UTF-8") {
					t.Fatalf("%q: code=%d: %s", args, code, stderr.String())
				}
			}
		}
	}
}

func TestGitEditorWorkerDispatchWithoutProcessMutation(t *testing.T) {
	for _, tc := range []struct {
		name, kind           string
		present, instruction bool
		args                 []string
		runError             bool
		handled              bool
		code, calls          int
	}{
		{name: "ordinary CLI"},
		{name: "private without environment", handled: true, code: 2},
		{name: "instruction without kind", instruction: true, handled: true, code: 2},
		{name: "empty kind", present: true, handled: true, code: 2},
		{name: "malformed kind", kind: "bad", present: true, handled: true, code: 2},
		{name: "zero", kind: "0", present: true, handled: true, code: 2},
		{name: "unknown", kind: "99", present: true, handled: true, code: 2},
		{name: "negative", kind: "-1", present: true, handled: true, code: 2},
		{name: "noncanonical", kind: "+1", present: true, handled: true, code: 2},
		{name: "exit editor", kind: "1", present: true, instruction: true, args: []string{"/git/COMMIT_EDITMSG"}, handled: true, calls: 1},
		{name: "remove update refs editor", kind: "2", present: true, instruction: true, args: []string{"todo"}, handled: true, calls: 1},
		{name: "insert break editor", kind: "3", present: true, instruction: true, args: []string{"todo"}, handled: true, calls: 1},
		{name: "change actions editor", kind: "4", present: true, instruction: true, args: []string{"todo"}, handled: true, calls: 1},
		{name: "drop merge editor", kind: "5", present: true, instruction: true, args: []string{"todo"}, handled: true, calls: 1},
		{name: "fixup editor", kind: "6", present: true, instruction: true, args: []string{"todo"}, handled: true, calls: 1},
		{name: "move todos editor", kind: "8", present: true, instruction: true, args: []string{"todo"}, handled: true, calls: 1},
		{name: "missing exit file", kind: "1", present: true, handled: true, code: 2},
		{name: "extra exit files", kind: "1", present: true, args: []string{"one", "two"}, handled: true, code: 2},
		{name: "empty file", kind: "1", present: true, args: []string{""}, handled: true, code: 2},
		{name: "todo editor", kind: "7", present: true, instruction: true, args: []string{"/git/git-rebase-todo"}, handled: true, calls: 1},
		{name: "relative todo file", kind: "7", present: true, instruction: true, args: []string{"git-rebase-todo"}, handled: true, calls: 1},
		{name: "file with spaces and quotes", kind: "7", present: true, instruction: true, args: []string{"dir's space/git-rebase-todo"}, handled: true, calls: 1},
		{name: "file named like option", kind: "7", present: true, instruction: true, args: []string{"--help"}, handled: true, calls: 1},
		{name: "missing todo file", kind: "7", present: true, handled: true, code: 2},
		{name: "extra todo files", kind: "7", present: true, args: []string{"one", "two"}, handled: true, code: 2},
		{name: "malformed file", kind: "7", present: true, args: []string{"bad\x00"}, handled: true, code: 2},
		{name: "invalid utf8 file", kind: "7", present: true, args: []string{string([]byte{0xff})}, handled: true, code: 2},
		{name: "upstream validation refusal", kind: "7", present: true, args: []string{"todo"}, runError: true, handled: true, code: 1, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args
			if tc.name != "ordinary CLI" {
				args = append([]string{daemon.EmbeddedEditorWorkerArg}, args...)
			}
			lookup := func(key string) (string, bool) {
				if key == daemon.DaemonKindEnvKey {
					return tc.kind, tc.present
				}
				if key == daemon.DaemonInstructionEnvKey {
					return "{}", tc.instruction
				}
				t.Fatal(key)
				return "", false
			}
			calls := 0
			var stderr bytes.Buffer
			handled, code := runGitEditorWorker(lookup, args, func(log *logrus.Entry, editorArgs []string) error {
				calls++
				if !reflect.DeepEqual(editorArgs, tc.args) {
					t.Fatalf("worker args=%q, want %q", editorArgs, tc.args)
				}
				if log != nil {
					t.Fatal("worker allocated production logger")
				}
				if tc.runError {
					return errors.New("invalid instruction")
				}
				return nil
			}, &stderr)
			if handled != tc.handled || code != tc.code || calls != tc.calls {
				t.Fatalf("handled=%v code=%d calls=%d: %s", handled, code, calls, stderr.String())
			}
		})
	}
}

func TestGitEditorWorkerIgnoresInheritedEnvironmentForOrdinaryRoutes(t *testing.T) {
	t.Setenv(hookbridge.EnvKey, "")
	if err := os.Unsetenv(hookbridge.EnvKey); err != nil {
		t.Fatal(err)
	}
	_, repo, data := cliFixture(t)
	invoke(t, 0, "-C", repo, "--data-root", data, "init")
	for _, kind := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "99", "bad", ""} {
		t.Run("kind="+kind, func(t *testing.T) {
			t.Setenv(daemon.DaemonKindEnvKey, kind)
			t.Setenv(daemon.DaemonInstructionEnvKey, "not an instruction")
			for _, tc := range []struct {
				args []string
				want string
			}{
				{[]string{"help"}, "Yggdrasil"},
				{[]string{"--help"}, "Yggdrasil"},
				{[]string{"status"}, "Worktree:"},
				{[]string{"attach"}, "Shared files and folders attached"},
				{[]string{"hook-post-checkout", "invalid"}, "warning:"},
				{[]string{"git", "ui", "--help"}, "Usage:"},
			} {
				args := append([]string{"-C", repo, "--data-root", data}, tc.args...)
				var out, stderr bytes.Buffer
				handled, code := runGitEditorWorker(os.LookupEnv, args, func(*logrus.Entry, []string) error {
					t.Fatal("ordinary route invoked worker")
					return nil
				}, &stderr)
				if handled || code != 0 || stderr.Len() != 0 {
					t.Fatalf("%q intercepted: handled=%v code=%d: %s", args, handled, code, &stderr)
				}
				if code := run(args, &out, &stderr); code != 0 || !strings.Contains(out.String()+stderr.String(), tc.want) {
					t.Fatalf("%q: code=%d stdout=%s stderr=%s", args, code, &out, &stderr)
				}
			}
			// Only argv[0] is a discriminator, never a later flag or a path guess.
			for _, args := range [][]string{{"help", daemon.EmbeddedEditorWorkerArg}, {"/git/git-rebase-todo"}, {"COMMIT_EDITMSG"}, nil} {
				handled, _ := runGitEditorWorker(func(string) (string, bool) {
					t.Fatal("ordinary invocation inspected daemon environment")
					return "", false
				}, args, nil, io.Discard)
				if handled {
					t.Fatalf("ordinary argv intercepted: %q", args)
				}
			}
		})
	}
}

func TestGitEditorWorkerSubprocessWithInheritedGitHook(t *testing.T) {
	base, repo, data := cliFixture(t)
	binary := buildHookCLI(t, base)
	invoke(t, 0, "-C", repo, "--data-root", data, "init")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	hook := filepath.Join(repo, ".git", "hooks", "prepare-commit-msg")
	status := filepath.Join(base, "hook status")
	if err := os.MkdirAll(filepath.Dir(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, hook, "#!/bin/sh\nexec "+quote(binary)+" -C "+quote(repo)+" --data-root "+quote(data)+" status >"+quote(status)+"\n")
	if err := os.Chmod(hook, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-c", "commit.gpgsign=false", "-c", "core.hooksPath="+filepath.Dir(hook), "commit", "--allow-empty", "--edit", "-m", "Editor worker smoke")
	cmd.Dir = repo
	cmd.Env = append(hookEnvironment(), daemon.ToEnvVars(daemon.NewExitImmediatelyInstruction())...)
	cmd.Env = append(cmd.Env, "GIT_EDITOR="+quote(binary)+" "+daemon.EmbeddedEditorWorkerArg)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Git hook/editor smoke: %v: %s", err, output)
	}
	output, err := os.ReadFile(status)
	if err != nil || !strings.Contains(string(output), "Worktree:") {
		t.Fatalf("hook status was swallowed: %v: %s", err, output)
	}
	// A nontrivial editor must receive the file, not the private argv marker.
	path := filepath.Join(base, "editor's directory", "git-rebase-todo")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "pick abc123 old\n")
	instruction := daemon.NewWriteRebaseTodoInstruction([]byte("pick abc123 rewritten\n"))
	cmd = exec.Command(binary, daemon.EmbeddedEditorWorkerArg, path)
	cmd.Dir = repo
	cmd.Env = append(hookEnvironment(), daemon.ToEnvVars(instruction)...)
	cmd.Env = append(cmd.Env, hookbridge.EnvKey+"=invalid-inherited-context")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("todo editor: %v: %s", err, output)
	}
	assertContents(t, path, "pick abc123 rewritten\n")
}

func TestGitEditorWorkerPreservesProcessArgsAndAttachmentContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "git-rebase-todo")
	writeFile(t, path, "pick abc123 old\n")
	instruction := daemon.NewWriteRebaseTodoInstruction([]byte("pick abc123 new\n"))
	t.Setenv(daemon.DaemonKindEnvKey, strconv.Itoa(int(instruction.Kind())))
	t.Setenv(daemon.DaemonInstructionEnvKey, instruction.SerializedInstructions())
	t.Setenv(hookbridge.EnvKey, "inherited-context")
	previous := os.Args
	os.Args = []string{"ygg", daemon.EmbeddedEditorWorkerArg, path}
	t.Cleanup(func() { os.Args = previous })
	if handled, code := gitEditorWorker(); !handled || code != 0 {
		t.Fatalf("handled=%v code=%d", handled, code)
	}
	if !reflect.DeepEqual(os.Args, []string{"ygg", daemon.EmbeddedEditorWorkerArg, path}) || os.Getenv(hookbridge.EnvKey) != "inherited-context" {
		t.Fatal("worker changed process argv or failed to restore attachment context")
	}
	assertContents(t, path, "pick abc123 new\n")
}
