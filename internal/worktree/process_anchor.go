package worktree

import "strings"

const processAnchorArg = "__ygg-worktree-anchor-v1"

const (
	processAnchorReady     byte = 1
	processAnchorRelease   byte = 'R'
	processAnchorTerminate byte = 'T'
)

// RunProcessAnchor consumes only the private anchor invocation in args (without
// argv[0]). Unknown versions and extra arguments fail closed without OS effects.
// The invocation is not authentication: the parent must arrange the isolated
// process group and fixed pipes before starting this helper.
func RunProcessAnchor(args []string) (handled bool, code int) {
	if len(args) == 0 || !strings.HasPrefix(args[0], "__ygg-worktree-anchor-") {
		return false, 0
	}
	if len(args) != 1 || args[0] != processAnchorArg {
		return true, 2
	}
	return true, runProcessAnchor()
}
