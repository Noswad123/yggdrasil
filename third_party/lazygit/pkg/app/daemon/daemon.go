package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jesseduffield/lazygit/pkg/utils"
	"github.com/samber/lo"
	"github.com/sirupsen/logrus"
	"github.com/stefanhaller/git-todo-parser/todo"
)

// Sometimes lazygit will be invoked in daemon mode from a parent lazygit process.
// We do this when git lets us supply a program to run within a git command.
// For example, if we want to ensure that a git command doesn't hang due to
// waiting for an editor to save a commit message, we can tell git to invoke lazygit
// as the editor via 'GIT_EDITOR=lazygit', and use the env var
// 'LAZYGIT_DAEMON_KIND=1' (exit immediately) to specify that we want to run lazygit
// as a daemon which simply exits immediately.
//
// 'Daemon' is not the best name for this, because it's not a persistent background
// process, but it's close enough.

type DaemonKind int

const (
	// for when we fail to parse the daemon kind
	DaemonKindUnknown DaemonKind = iota

	DaemonKindExitImmediately
	DaemonKindRemoveUpdateRefsForCopiedBranch
	DaemonKindInsertBreak
	DaemonKindChangeTodoActions
	DaemonKindDropMergeCommit
	DaemonKindMoveFixupCommitDown
	DaemonKindWriteRebaseTodo
	DaemonKindMoveCommitTodos
)

const (
	// EmbeddedEditorWorkerArg distinguishes host editor workers from ordinary
	// host commands run by hooks that inherit Git's daemon environment.
	EmbeddedEditorWorkerArg = "--ygg-git-editor-worker"

	DaemonKindEnvKey string = "LAZYGIT_DAEMON_KIND"

	// Contains json-encoded arguments to the daemon
	DaemonInstructionEnvKey string = "LAZYGIT_DAEMON_INSTRUCTION"
)

func getInstruction() (Instruction, error) {
	jsonData := os.Getenv(DaemonInstructionEnvKey)
	var instruction Instruction
	switch getDaemonKind() {
	case DaemonKindExitImmediately:
		instruction = &ExitImmediatelyInstruction{}
	case DaemonKindRemoveUpdateRefsForCopiedBranch:
		instruction = &RemoveUpdateRefsForCopiedBranchInstruction{}
	case DaemonKindInsertBreak:
		instruction = &InsertBreakInstruction{}
	case DaemonKindChangeTodoActions:
		instruction = &ChangeTodoActionsInstruction{}
	case DaemonKindDropMergeCommit:
		instruction = &DropMergeCommitInstruction{}
	case DaemonKindMoveFixupCommitDown:
		instruction = &MoveFixupCommitDownInstruction{}
	case DaemonKindWriteRebaseTodo:
		instruction = &WriteRebaseTodoInstruction{}
	case DaemonKindMoveCommitTodos:
		instruction = &MoveCommitTodosInstruction{}
	default:
		return nil, fmt.Errorf("invalid daemon kind %q", os.Getenv(DaemonKindEnvKey))
	}
	if len(jsonData) > 1<<20 || !strings.HasPrefix(strings.TrimSpace(jsonData), "{") {
		return nil, fmt.Errorf("daemon instruction must be a JSON object of at most 1 MiB")
	}
	decoder := json.NewDecoder(strings.NewReader(jsonData))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(instruction); err != nil {
		return nil, fmt.Errorf("invalid daemon instruction: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing daemon instruction data")
	}
	if err := validateInstruction(instruction); err != nil {
		return nil, err
	}
	return instruction, nil
}

func Handle(log *logrus.Entry) {
	if !InDaemonMode() {
		return
	}

	if err := Run(log); err != nil {
		log.Fatal(err)
	}
}

// Run is the returning editor/sequence-editor entry point. It validates the
// complete request before opening a todo file or executing Git.
func Run(log *logrus.Entry) error {
	return RunWithArgs(log, os.Args[1:])
}

// RunWithArgs lets an embedded host remove its private dispatch prefix without
// rewriting os.Args. Standalone lazygit continues to use Run.
func RunWithArgs(log *logrus.Entry, args []string) error {
	instruction, err := getInstruction()
	if err != nil {
		return err
	}
	if (instruction.Kind() != DaemonKindExitImmediately || len(args) != 0) && (len(args) != 1 || args[0] == "") {
		return fmt.Errorf("daemon worker requires exactly one editor file argument")
	}
	path := ""
	if len(args) == 1 {
		path = args[0]
		if !utf8.ValidString(path) || strings.ContainsRune(path, 0) {
			return fmt.Errorf("invalid daemon editor file argument")
		}
	}
	if log == nil {
		logger := logrus.New()
		logger.SetOutput(io.Discard)
		log = logrus.NewEntry(logger)
	}
	return instruction.run(log, path)
}

func validateInstruction(instruction Instruction) error {
	validHash := func(hash string) bool {
		if len(hash) == 0 || len(hash) > 64 {
			return false
		}
		for _, ch := range hash {
			if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F') {
				return false
			}
		}
		return true
	}
	invalid := func() error { return fmt.Errorf("malformed daemon instruction for kind %d", instruction.Kind()) }
	switch value := instruction.(type) {
	case *ChangeTodoActionsInstruction:
		if value.Changes == nil {
			return invalid()
		}
		for _, change := range value.Changes {
			if !validHash(change.Hash) || (change.Flag != "" && change.Flag != "-c" && change.Flag != "-C") {
				return invalid()
			}
			switch change.NewAction {
			case todo.Pick, todo.Reword, todo.Edit, todo.Squash, todo.Fixup, todo.Drop, todo.Merge:
			default:
				return invalid()
			}
		}
	case *DropMergeCommitInstruction:
		if !validHash(value.Hash) {
			return invalid()
		}
	case *MoveFixupCommitDownInstruction:
		if !validHash(value.OriginalHash) || !validHash(value.FixupHash) || value.OriginalHash == value.FixupHash {
			return invalid()
		}
	case *WriteRebaseTodoInstruction:
		if value.TodosFileContent == nil || strings.ContainsRune(string(value.TodosFileContent), 0) {
			return invalid()
		}
	case *MoveCommitTodosInstruction:
		if len(value.Hashes) == 0 || (value.Destination.AfterHash != "" && !validHash(value.Destination.AfterHash)) {
			return invalid()
		}
		seen := map[string]bool{}
		for _, hash := range value.Hashes {
			if !validHash(hash) || seen[hash] {
				return invalid()
			}
			seen[hash] = true
		}
		for _, ref := range value.Destination.RefsAfter {
			if ref == "" || strings.ContainsAny(ref, "\x00\r\n\t ") {
				return invalid()
			}
		}
	}
	return nil
}

func InDaemonMode() bool {
	return getDaemonKind() != DaemonKindUnknown
}

func getDaemonKind() DaemonKind {
	intValue, err := strconv.Atoi(os.Getenv(DaemonKindEnvKey))
	if err != nil {
		return DaemonKindUnknown
	}

	return DaemonKind(intValue)
}

func getCommentChar() byte {
	cmd := exec.Command("git", "config", "--get", "--null", "core.commentChar")
	if output, err := cmd.Output(); err == nil && len(output) == 2 {
		return output[0]
	}

	return '#'
}

// An Instruction is a command to be run by lazygit in daemon mode.
// It is serialized to json and passed to lazygit via environment variables
type Instruction interface {
	Kind() DaemonKind
	SerializedInstructions() string

	// runs the instruction
	run(log *logrus.Entry, path string) error
}

func serializeInstruction[T any](instruction T) string {
	jsonData, err := json.Marshal(instruction)
	if err != nil {
		// this should never happen
		panic(err)
	}

	return string(jsonData)
}

func ToEnvVars(instruction Instruction) []string {
	return []string{
		fmt.Sprintf("%s=%d", DaemonKindEnvKey, instruction.Kind()),
		fmt.Sprintf("%s=%s", DaemonInstructionEnvKey, instruction.SerializedInstructions()),
	}
}

type ExitImmediatelyInstruction struct{}

func (self *ExitImmediatelyInstruction) Kind() DaemonKind {
	return DaemonKindExitImmediately
}

func (self *ExitImmediatelyInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *ExitImmediatelyInstruction) run(log *logrus.Entry, path string) error {
	return nil
}

func NewExitImmediatelyInstruction() Instruction {
	return &ExitImmediatelyInstruction{}
}

type RemoveUpdateRefsForCopiedBranchInstruction struct{}

func (self *RemoveUpdateRefsForCopiedBranchInstruction) Kind() DaemonKind {
	return DaemonKindRemoveUpdateRefsForCopiedBranch
}

func (self *RemoveUpdateRefsForCopiedBranchInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *RemoveUpdateRefsForCopiedBranchInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		return nil
	})
}

func NewRemoveUpdateRefsForCopiedBranchInstruction() Instruction {
	return &RemoveUpdateRefsForCopiedBranchInstruction{}
}

type ChangeTodoActionsInstruction struct {
	Changes []ChangeTodoAction
}

func NewChangeTodoActionsInstruction(changes []ChangeTodoAction) Instruction {
	return &ChangeTodoActionsInstruction{
		Changes: changes,
	}
}

func (self *ChangeTodoActionsInstruction) Kind() DaemonKind {
	return DaemonKindChangeTodoActions
}

func (self *ChangeTodoActionsInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *ChangeTodoActionsInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		changes := lo.Map(self.Changes, func(c ChangeTodoAction, _ int) utils.TodoChange {
			return utils.TodoChange{
				Hash:      c.Hash,
				NewAction: c.NewAction,
				Flag:      c.Flag,
			}
		})

		return utils.EditRebaseTodo(path, changes, getCommentChar())
	})
}

type DropMergeCommitInstruction struct {
	Hash string
}

func NewDropMergeCommitInstruction(hash string) Instruction {
	return &DropMergeCommitInstruction{
		Hash: hash,
	}
}

func (self *DropMergeCommitInstruction) Kind() DaemonKind {
	return DaemonKindDropMergeCommit
}

func (self *DropMergeCommitInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *DropMergeCommitInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		return utils.DropMergeCommit(path, self.Hash, getCommentChar())
	})
}

// Takes the hash of some commit, and the hash of a fixup commit that was created
// at the end of the branch, then moves the fixup commit down to right after the
// original commit, changing its type to "fixup" (only if ChangeToFixup is true)
type MoveFixupCommitDownInstruction struct {
	OriginalHash  string
	FixupHash     string
	ChangeToFixup bool
}

func NewMoveFixupCommitDownInstruction(originalHash string, fixupHash string, changeToFixup bool) Instruction {
	return &MoveFixupCommitDownInstruction{
		OriginalHash:  originalHash,
		FixupHash:     fixupHash,
		ChangeToFixup: changeToFixup,
	}
}

func (self *MoveFixupCommitDownInstruction) Kind() DaemonKind {
	return DaemonKindMoveFixupCommitDown
}

func (self *MoveFixupCommitDownInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *MoveFixupCommitDownInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		return utils.MoveFixupCommitDown(path, self.OriginalHash, self.FixupHash, self.ChangeToFixup, getCommentChar())
	})
}

type MoveCommitTodosInstruction struct {
	Hashes      []string
	Destination utils.TodoMoveDestination
}

func NewMoveCommitTodosInstruction(hashes []string, destination utils.TodoMoveDestination) Instruction {
	return &MoveCommitTodosInstruction{
		Hashes:      hashes,
		Destination: destination,
	}
}

func (self *MoveCommitTodosInstruction) Kind() DaemonKind {
	return DaemonKindMoveCommitTodos
}

func (self *MoveCommitTodosInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *MoveCommitTodosInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		return utils.MoveCommitTodos(path, self.Hashes, self.Destination, getCommentChar())
	})
}

type InsertBreakInstruction struct{}

func NewInsertBreakInstruction() Instruction {
	return &InsertBreakInstruction{}
}

func (self *InsertBreakInstruction) Kind() DaemonKind {
	return DaemonKindInsertBreak
}

func (self *InsertBreakInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *InsertBreakInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		return utils.PrependStrToTodoFile(path, []byte("break\n"))
	})
}

type WriteRebaseTodoInstruction struct {
	TodosFileContent []byte
}

func NewWriteRebaseTodoInstruction(todosFileContent []byte) Instruction {
	return &WriteRebaseTodoInstruction{
		TodosFileContent: todosFileContent,
	}
}

func (self *WriteRebaseTodoInstruction) Kind() DaemonKind {
	return DaemonKindWriteRebaseTodo
}

func (self *WriteRebaseTodoInstruction) SerializedInstructions() string {
	return serializeInstruction(self)
}

func (self *WriteRebaseTodoInstruction) run(log *logrus.Entry, path string) error {
	return handleInteractiveRebase(log, path, func(path string) error {
		return os.WriteFile(path, self.TodosFileContent, 0o644)
	})
}
