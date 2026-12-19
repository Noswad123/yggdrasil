//go:build !linux && !darwin

package worktree

func runProcessAnchor() int {
	return 2
}
