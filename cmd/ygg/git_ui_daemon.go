package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jesseduffield/lazygit/pkg/app/daemon"
	"github.com/sirupsen/logrus"
	"yggdrasil/internal/hookbridge"
)

// Only the private editor command opts into worker dispatch. Git hooks inherit
// daemon variables too, but must continue through ordinary CLI routing.
func runGitEditorWorker(lookup func(string) (string, bool), args []string, run func(*logrus.Entry, []string) error, stderr io.Writer) (bool, int) {
	if len(args) == 0 || args[0] != daemon.EmbeddedEditorWorkerArg {
		return false, 0
	}
	args = args[1:]
	kind, kindPresent := lookup(daemon.DaemonKindEnvKey)
	n, err := strconv.Atoi(kind)
	if !kindPresent || err != nil || strconv.Itoa(n) != kind || n < int(daemon.DaemonKindExitImmediately) || n > int(daemon.DaemonKindMoveCommitTodos) {
		fmt.Fprintln(stderr, "ygg: invalid Git editor worker kind")
		return true, 2
	}
	if len(args) != 1 || args[0] == "" {
		fmt.Fprintln(stderr, "ygg: Git editor worker requires exactly one file argument")
		return true, 2
	}
	for _, arg := range args {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			fmt.Fprintln(stderr, "ygg: invalid Git editor file argument")
			return true, 2
		}
	}
	if err := run(nil, args); err != nil {
		fmt.Fprintf(stderr, "ygg: Git editor worker: %v\n", err)
		return true, 1
	}
	return true, 0
}

func gitEditorWorker() (bool, int) {
	// Pass only Git's file args, without changing the process's original argv.
	return runGitEditorWorker(os.LookupEnv, os.Args[1:], func(log *logrus.Entry, args []string) (result error) {
		previous, present := os.LookupEnv(hookbridge.EnvKey)
		if err := os.Unsetenv(hookbridge.EnvKey); err != nil {
			return err
		}
		defer func() {
			if present {
				result = errors.Join(result, os.Setenv(hookbridge.EnvKey, previous))
			} else {
				result = errors.Join(result, os.Unsetenv(hookbridge.EnvKey))
			}
		}()
		return daemon.RunWithArgs(log, args)
	}, os.Stderr)
}
