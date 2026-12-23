//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"os"
	"sort"
	"strings"

	"yggdrasil/internal/handoff"
)

type stageNode struct {
	children map[string]*stageNode
	file     *handoff.File
	state    stageState
}

// The caller owns and has validated m, including path and resource limits.
// Nodes retain creation-time observations, never descriptors or adopted state.
func makeStageTree(m handoff.Export) *stageNode {
	tree := &stageNode{children: make(map[string]*stageNode)}
	for i := range m.Files {
		node := tree
		parts := strings.Split(m.Files[i].Path, "/")
		for _, part := range parts {
			if node.children == nil {
				node.children = make(map[string]*stageNode)
			}
			child := node.children[part]
			if child == nil {
				child = &stageNode{}
				node.children[part] = child
			}
			node = child
		}
		node.file = &m.Files[i]
	}
	return tree
}

func verifyStageTree(ctx context.Context, source *os.File, tree *stageNode, root rootSignature, proc *os.File, ops stageIO, buffer []byte, content bool) error {
	if ctx == nil || source == nil || tree == nil || tree.file != nil {
		return ErrUnsafe
	}
	// Only ancestors remain open during descent. Membership reads and regular
	// file readback use the helpers' bounded, fixed additional descriptors.
	var walk func(*os.File, *stageNode) error
	walk = func(dir *os.File, node *stageNode) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := stageStateOf(dir)
		if err != nil {
			return err
		}
		// Directory timestamps and link counts can change while children are
		// created. Their creation identity, ownership and mode cannot.
		if state.sig != node.state.sig || !validStageState(state, root, true, 0700) {
			return ErrChanged
		}
		names := make([]string, 0, len(node.children))
		expected := make(map[string]bool, len(node.children))
		for name := range node.children {
			names = append(names, name)
			expected[name] = true
		}
		sort.Strings(names)
		if err := stageMembers(dir, expected, ops); err != nil {
			return err
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			child := node.children[name]
			if child.file != nil {
				if err := verifyStageRegular(ctx, dir, name, child.state, *child.file, root, proc, ops, buffer, content); err != nil {
					return err
				}
				continue
			}
			held, err := stageOpenDir(dir, name, child.state, root)
			if err != nil {
				return err
			}
			walkErr := walk(held, child)
			closeErr := ops.close(held)
			if closeErr != nil {
				return ErrIO
			}
			if walkErr != nil {
				return walkErr
			}
			// A held directory may have been detached during its traversal.
			// Recheck the name against the original identity, never adopt it.
			held, err = stageOpenDir(dir, name, child.state, root)
			if err != nil {
				return err
			}
			if err := ops.close(held); err != nil {
				return ErrIO
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if content {
			if err := ops.sync(dir); err != nil {
				return ErrIO
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stageMembers(dir, expected, ops); err != nil {
			return err
		}
		state, err = stageStateOf(dir)
		if err != nil {
			return err
		}
		if state.sig != node.state.sig || !validStageState(state, root, true, 0700) {
			return ErrChanged
		}
		return ctx.Err()
	}
	return walk(source, tree)
}
