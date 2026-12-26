package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/stefanhaller/git-todo-parser/todo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstructionRoundTripAllKinds(t *testing.T) {
	for _, instruction := range []Instruction{
		NewExitImmediatelyInstruction(),
		NewRemoveUpdateRefsForCopiedBranchInstruction(),
		NewInsertBreakInstruction(),
		NewChangeTodoActionsInstruction([]ChangeTodoAction{{Hash: "abc123", NewAction: todo.Edit}}),
		NewDropMergeCommitInstruction("abc123"),
		NewMoveFixupCommitDownInstruction("abc123", "def456", true),
		NewWriteRebaseTodoInstruction([]byte("pick abc123 commit\n")),
		NewMoveCommitTodosInstruction([]string{"abc123"}, utils.TodoMoveDestination{}),
	} {
		t.Run(strconv.Itoa(int(instruction.Kind())), func(t *testing.T) {
			t.Setenv(DaemonKindEnvKey, strconv.Itoa(int(instruction.Kind())))
			t.Setenv(DaemonInstructionEnvKey, instruction.SerializedInstructions())
			decoded, err := getInstruction()
			require.NoError(t, err)
			assert.Equal(t, instruction, decoded)
		})
	}
}

func TestRunRejectsInvalidWorkerBeforeEffects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "git-rebase-todo")
	original := []byte("pick abc123 commit\nupdate-ref refs/heads/copied\n")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	args := os.Args
	os.Args = []string{"ygg", path}
	t.Cleanup(func() { os.Args = args })
	for _, tc := range []struct{ kind, instruction string }{
		{"no-number", "{}"},
		{"0", "{}"},
		{"-1", "{}"},
		{"9", "{}"},
		{"1", ""},
		{"1", "null"},
		{"1", "[]"},
		{"1", "{"},
		{"1", "{} {}"},
		{"1", `{"unknown":true}`},
		{"1", strings.Repeat(" ", 1<<20) + "{}"},
		{"4", "{}"},
		{"4", `{"Changes":[{"Hash":"abc","NewAction":999}]}`},
		{"5", `{"Hash":"not-a-hash"}`},
		{"6", "{}"},
		{"7", "{}"},
		{"8", `{"Hashes":[]}`},
		{"8", `{"Hashes":["abc","abc"]}`},
	} {
		t.Run(tc.kind+"/"+strconv.Itoa(len(tc.instruction)), func(t *testing.T) {
			t.Setenv(DaemonKindEnvKey, tc.kind)
			t.Setenv(DaemonInstructionEnvKey, tc.instruction)
			assert.NotPanics(t, func() { assert.Error(t, Run(nil)) })
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, original, content)
		})
	}
}

func TestRunExitImmediatelyWithoutEditorArgument(t *testing.T) {
	args := os.Args
	os.Args = []string{"ygg"}
	t.Cleanup(func() { os.Args = args })
	t.Setenv(DaemonKindEnvKey, "1")
	t.Setenv(DaemonInstructionEnvKey, "{}")
	require.NoError(t, Run(nil))
	t.Setenv(DaemonKindEnvKey, "3")
	assert.Error(t, Run(nil))
}

func TestRunWriteRebaseTodoReturnsFileError(t *testing.T) {
	args := os.Args
	os.Args = []string{"ygg", filepath.Join(t.TempDir(), "missing", "git-rebase-todo")}
	t.Cleanup(func() { os.Args = args })
	instruction := NewWriteRebaseTodoInstruction([]byte("pick abc123 commit\n"))
	t.Setenv(DaemonKindEnvKey, strconv.Itoa(int(instruction.Kind())))
	t.Setenv(DaemonInstructionEnvKey, instruction.SerializedInstructions())
	assert.NotPanics(t, func() { assert.Error(t, Run(nil)) })
}

func TestRunWithArgsUsesExplicitFileWithoutMutatingProcessArgs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "directory with spaces", "git-rebase-todo")
	require.NoError(t, os.Mkdir(filepath.Dir(path), 0o700))
	original := []byte("pick abc123 original\n")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	instruction := NewWriteRebaseTodoInstruction([]byte("pick abc123 rewritten\n"))
	t.Setenv(DaemonKindEnvKey, strconv.Itoa(int(instruction.Kind())))
	t.Setenv(DaemonInstructionEnvKey, instruction.SerializedInstructions())
	args := os.Args
	os.Args = []string{"ygg", EmbeddedEditorWorkerArg, "not-the-editor-file"}
	t.Cleanup(func() { os.Args = args })
	for _, invalid := range [][]string{nil, {""}, {path, "extra"}, {"bad\x00"}, {string([]byte{0xff})}} {
		assert.Error(t, RunWithArgs(nil, invalid))
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, original, content)
	}
	require.NoError(t, RunWithArgs(nil, []string{path}))
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, instruction.(*WriteRebaseTodoInstruction).TodosFileContent, content)
	assert.Equal(t, []string{"ygg", EmbeddedEditorWorkerArg, "not-the-editor-file"}, os.Args)
}
