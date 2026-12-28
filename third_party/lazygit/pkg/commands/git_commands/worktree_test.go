package git_commands

import (
	"testing"

	"github.com/jesseduffield/lazygit/pkg/common"
	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"github.com/stretchr/testify/assert"
)

func TestEmbeddedWorktreeMutationsHaveNoEffects(t *testing.T) {
	commands := NewWorktreeCommands(&GitCommon{Common: &common.Common{Embedded: &worktreebackend.Services{}}})
	// No command builder is installed: touching the raw Git path would panic.
	for name, action := range map[string]func() error{
		"new":                 func() error { return commands.New(NewWorktreeOpts{Path: "unused"}) },
		"new invalid options": func() error { return commands.New(NewWorktreeOpts{Detach: true, Branch: "unused"}) },
		"delete":              func() error { return commands.Delete("unused", false) },
		"force delete":        func() error { return commands.Delete("unused", true) },
		"detach":              func() error { return commands.Detach("unused") },
	} {
		t.Run(name, func(t *testing.T) { assert.ErrorIs(t, action(), worktreebackend.ErrMutationUnavailable) })
	}
}
