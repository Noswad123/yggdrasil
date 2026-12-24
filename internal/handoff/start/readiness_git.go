package start

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yggdrasil/internal/worktree"
)

// ReadinessIssue contains policy evidence, never command values or stderr.
type ReadinessIssue struct {
	Reason string `json:"reason,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Origin string `json:"origin,omitempty"`
	Key    string `json:"key,omitempty"`
	View   string `json:"view,omitempty"`
	Path   string `json:"path,omitempty"`
}

type readinessError struct {
	kind   error
	issues []ReadinessIssue
}

func (e *readinessError) Error() string { return "native checkout processing assessment refused" }
func (e *readinessError) Unwrap() error { return e.kind }
func ReadinessIssues(err error) []ReadinessIssue {
	var e *readinessError
	if errors.As(err, &e) {
		return append([]ReadinessIssue(nil), e.issues...)
	}
	return nil
}
func readinessRefuse(kind error, issue ReadinessIssue) error {
	return &readinessError{kind: kind, issues: []ReadinessIssue{issue}}
}
func readinessProbeError(view string) error {
	return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "native metadata probe failed or exceeded bounds; Git with check-attr --source support is required", View: view})
}

// readinessNative exposes only fixed metadata commands, not an argv escape hatch.
// Native configuration and default system/global attributes remain in effect.
func readinessNative(ctx context.Context, repo worktree.Repository, view, commit string, input []byte) ([]byte, error) {
	env, err := worktree.NativeMutationEnvironment()
	if err != nil {
		return nil, readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "inherited Git or hook context is unsupported"})
	}
	args := []string{"--git-dir=" + repo.GitDir, "--work-tree=" + repo.SourceDir}
	switch view {
	case "config":
		args = append(args, "config", "--no-includes", "--null", "--show-scope", "--show-origin", "--name-only", "--get-regexp", ".")
	case "working", "cached", "HEAD", "commit":
		args = append(args, "check-attr", "--all", "-z")
		if view == "cached" {
			args = append(args, "--cached")
		}
		if view == "HEAD" || view == "commit" {
			if !objectID.MatchString(commit) {
				return nil, readinessProbeError(view)
			}
			args = append(args, "--source="+commit)
		}
		args = append(args, "--stdin")
	default:
		return nil, readinessProbeError(view)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.WaitDelay = repo.SourceDir, env, bytes.NewReader(input), time.Second
	left, mu := MaxGitBytes, &sync.Mutex{}
	out, stderr := &gitOutput{mu: mu, left: &left}, &gitOutput{mu: mu, left: &left}
	cmd.Stdout, cmd.Stderr = out, stderr
	err = cmd.Run()
	if err != nil {
		var exit *exec.ExitError
		if view == "config" && errors.As(err, &exit) && exit.ExitCode() == 1 && out.buffer.Len() == 0 && stderr.buffer.Len() == 0 && ctx.Err() == nil {
			return nil, nil
		}
		return nil, readinessProbeError(view)
	}
	if ctx.Err() != nil || stderr.buffer.Len() != 0 {
		return nil, readinessProbeError(view)
	}
	return out.buffer.Bytes(), nil
}

func readinessParts(raw []byte) ([][]byte, bool) {
	if len(raw) > MaxGitBytes {
		return nil, false
	}
	if len(raw) == 0 {
		return nil, true
	}
	if raw[len(raw)-1] != 0 {
		return nil, false
	}
	parts := bytes.Split(raw[:len(raw)-1], []byte{0})
	return parts, true
}

func readinessConfig(raw []byte) error {
	parts, ok := readinessParts(raw)
	if !ok || len(parts)%3 != 0 || len(parts)/3 > 100000 {
		return readinessProbeError("config")
	}
	for i := 0; i < len(parts); i += 3 {
		scope, origin, key := string(parts[i]), string(parts[i+1]), string(parts[i+2])
		switch scope {
		case "system", "global", "local", "worktree", "command":
		default:
			return readinessProbeError("config")
		}
		if !strings.HasPrefix(origin, "file:") || key == "" {
			return readinessProbeError("config")
		}
		lower := strings.ToLower(key)
		blocked := false
		switch {
		case strings.HasPrefix(lower, "include.") || strings.HasPrefix(lower, "includeif."):
			blocked = true
			if strings.HasPrefix(lower, "includeif.") {
				lower = "includeIf.<redacted>.path"
			}
		case strings.HasPrefix(lower, "extensions."), strings.HasPrefix(lower, "submodule."), strings.HasPrefix(lower, "submodules."):
			blocked = true
		case strings.HasPrefix(lower, "core."):
			switch lower {
			case "core.repositoryformatversion", "core.filemode", "core.bare", "core.logallrefupdates", "core.ignorecase", "core.precomposeunicode", "core.autocrlf", "core.eol", "core.safecrlf", "core.quotepath", "core.editor", "core.pager":
			default:
				blocked = true
			}
		case strings.HasPrefix(lower, "filter."):
			// Driver names and command values are not diagnostic material.
			last := lower[strings.LastIndexByte(lower, '.')+1:]
			switch last {
			case "clean", "smudge", "process", "required":
			default:
				blocked = true
			}
			lower = "filter.<redacted>." + last
		}
		if blocked {
			// Even an arbitrary config key or filename can contain private data.
			if strings.HasPrefix(lower, "submodule.") || strings.HasPrefix(lower, "submodules.") {
				lower = "submodule.<redacted>"
			}
			if strings.HasPrefix(lower, "core.") {
				switch lower {
				case "core.hookspath", "core.fsmonitor", "core.attributesfile", "core.alternaterefscommand", "core.worktree", "core.sparsecheckout", "core.sparsecheckoutcone":
				default:
					lower = "core.<redacted>"
				}
			}
			if strings.HasPrefix(lower, "extensions.") && lower != "extensions.worktreeconfig" {
				lower = "extensions.<redacted>"
			}
			if strings.HasPrefix(lower, "include.") && lower != "include.path" {
				lower = "include.<redacted>"
			}
			if strings.HasPrefix(lower, "filter.") {
				lower = "filter.<redacted>"
			}
			file := filepath.Base(strings.TrimPrefix(origin, "file:"))
			if file != "config" && file != ".gitconfig" && file != "config.worktree" {
				file = "<redacted>"
			}
			return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "native configuration context is unsupported (presence, regardless of value)", Scope: scope, Origin: "file:" + file, Key: lower})
		}
	}
	return nil
}

func readinessInventory(raw []byte, tree bool) ([]string, error) {
	parts, ok := readinessParts(raw)
	if !ok || len(parts) > 100000 {
		return nil, readinessProbeError("inventory")
	}
	seen := make(map[string]bool, len(parts))
	paths := make([]string, 0, len(parts))
	for _, record := range parts {
		header, path, ok := bytes.Cut(record, []byte{'\t'})
		if !ok || len(path) == 0 {
			return nil, readinessProbeError("inventory")
		}
		fields := strings.Fields(string(header))
		if (!tree && len(fields) != 3) || (tree && len(fields) != 4) {
			return nil, readinessProbeError("inventory")
		}
		if fields[0] != "100644" && fields[0] != "100755" && fields[0] != "120000" {
			return nil, readinessProbeError("inventory")
		}
		if tree {
			size, err := strconv.ParseInt(fields[3], 10, 64)
			if fields[1] != "blob" || !objectID.MatchString(fields[2]) || err != nil || size < 0 {
				return nil, readinessProbeError("inventory")
			}
		} else if !objectID.MatchString(fields[1]) || fields[2] != "0" {
			return nil, readinessProbeError("inventory")
		}
		name := string(path)
		if strings.HasPrefix(name, "/") || seen[name] {
			return nil, readinessProbeError("inventory")
		}
		for _, component := range strings.Split(name, "/") {
			if component == "" || component == "." || component == ".." {
				return nil, readinessProbeError("inventory")
			}
		}
		seen[name] = true
		paths = append(paths, name)
	}
	return paths, nil
}

func readinessAttributes(raw []byte, paths []string, view string) error {
	parts, ok := readinessParts(raw)
	if !ok || len(parts)%3 != 0 || len(parts)/3 > 100000 {
		return readinessProbeError(view)
	}
	known := make(map[string]bool, len(paths))
	for _, path := range paths {
		known[path] = true
	}
	seen := make(map[string]bool)
	for i := 0; i < len(parts); i += 3 {
		path, attr := string(parts[i]), string(parts[i+1])
		id := path + "\x00" + attr
		if !known[path] || attr == "" || len(parts[i+2]) == 0 || seen[id] {
			return readinessProbeError(view)
		}
		seen[id] = true
		if attr == "filter" || attr == "working-tree-encoding" {
			return readinessRefuse(ErrFilters, ReadinessIssue{Reason: "checkout conversion attribute is present", Key: attr, View: view, Path: path})
		}
	}
	return nil
}

// checkoutProcessing observes native policy; it is not an atomicity guarantee.
// The caller must run this before status or any mutation that might convert data.
func checkoutProcessing(ctx context.Context, repo worktree.Repository, commit string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	before, err := readinessNative(ctx, repo, "config", "", nil)
	if err != nil {
		return err
	}
	if err := readinessConfig(before); err != nil {
		return err
	}
	if repo.CommonDir == "" || repo.GitDir == "" {
		return readinessProbeError("info/attributes")
	}
	// Guarded inventories ignore replacement objects, whereas native checkout
	// does not. Repeat history admission at every boundary, including final
	// launch, so the inventory cannot describe a different tree from checkout.
	for _, root := range []string{repo.CommonDir, repo.GitDir} {
		if _, err := os.Lstat(filepath.Join(root, "info", "grafts")); !errors.Is(err, os.ErrNotExist) {
			return readinessRefuse(ErrIndex, ReadinessIssue{Reason: "replacement history or grafts are unsupported", View: "history"})
		}
	}
	replacements, err := gitRead(ctx, repo, probeReplacements, "")
	if err != nil || len(replacements) != 0 {
		return readinessRefuse(ErrIndex, ReadinessIssue{Reason: "replacement history is present or cannot be inspected", View: "history"})
	}
	for _, root := range []string{repo.CommonDir, repo.GitDir} {
		info := filepath.Join(root, "info")
		if st, err := os.Lstat(info); err == nil {
			if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return readinessProbeError("info/attributes")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return readinessProbeError("info/attributes")
		}
		if _, err := os.Lstat(filepath.Join(info, "attributes")); !errors.Is(err, os.ErrNotExist) {
			return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "repository info attributes are unsupported", View: "info/attributes"})
		}
	}
	head, err := worktree.ResolveBase(ctx, repo, "HEAD")
	if err != nil || !objectID.MatchString(commit) {
		return readinessProbeError("HEAD")
	}
	raw, err := gitRead(ctx, repo, probeIndexStages, "")
	if err != nil {
		return readinessProbeError("index")
	}
	index, err := readinessInventory(raw, false)
	if err != nil {
		return err
	}
	views := []struct {
		name, hash string
		paths      []string
	}{{name: "HEAD", hash: head}, {name: "commit", hash: commit}}
	union := make(map[string]bool)
	for _, path := range index {
		union[path] = true
	}
	for i := range views {
		raw, err := gitRead(ctx, repo, probeTree, views[i].hash)
		if err != nil {
			return readinessProbeError(views[i].name)
		}
		views[i].paths, err = readinessInventory(raw, true)
		if err != nil {
			return err
		}
		for _, path := range views[i].paths {
			union[path] = true
		}
	}
	if len(union) > 100000 {
		return readinessProbeError("inventory")
	}
	all := make([]string, 0, len(union))
	for path := range union {
		all = append(all, path)
	}
	sort.Strings(all)
	views = append(views, struct {
		name, hash string
		paths      []string
	}{"working", "", all}, struct {
		name, hash string
		paths      []string
	}{"cached", "", all})
	for _, view := range views {
		input := []byte(strings.Join(view.paths, "\x00"))
		if len(view.paths) > 0 {
			input = append(input, 0)
		}
		if len(input) > MaxGitBytes {
			return readinessProbeError(view.name)
		}
		raw, err := readinessNative(ctx, repo, view.name, view.hash, input)
		if err != nil {
			return err
		}
		if err := readinessAttributes(raw, view.paths, view.name); err != nil {
			return err
		}
	}
	after, err := readinessNative(ctx, repo, "config", "", nil)
	if err != nil {
		return err
	}
	if err := readinessConfig(after); err != nil {
		return err
	}
	if !bytes.Equal(before, after) {
		return readinessRefuse(ErrHelpers, ReadinessIssue{Reason: "native configuration changed during assessment"})
	}
	return nil
}
