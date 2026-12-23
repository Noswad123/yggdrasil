package start

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/worktree"
)

var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

type probe int

const (
	probeStatus probe = iota
	probeIndex
	probeReplacements
	probeTree
	probeFilterConfig
	probeIndexStages
	probeWorkingAttributes
	probeCachedAttributes
)

type gitOutput struct {
	mu     *sync.Mutex
	left   *int
	buffer bytes.Buffer
}

func (out *gitOutput) Write(data []byte) (int, error) {
	out.mu.Lock()
	defer out.mu.Unlock()
	if len(data) > *out.left {
		return 0, ErrBounds
	}
	*out.left -= len(data)
	return out.buffer.Write(data)
}

// Only fixed read operations are available; no caller/profile-supplied program or
// option vector is accepted. Match lifecycle's read policy, not its effect policy.
// Repository-local config still exists: this is not a native-code sandbox.
func gitRead(ctx context.Context, repo worktree.Repository, which probe, commit string) ([]byte, error) {
	return gitReadInput(ctx, repo, which, commit, nil)
}

func gitReadInput(ctx context.Context, repo worktree.Repository, which probe, commit string, input []byte) ([]byte, error) {
	var args []string
	switch which {
	case probeStatus:
		args = []string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none"}
	case probeIndex:
		args = []string{"ls-files", "-v", "-z"}
	case probeIndexStages:
		args = []string{"ls-files", "--stage", "-z"}
	case probeFilterConfig:
		args = []string{"config", "--null", "--name-only", "--get-regexp", `^(filter\..*\.(clean|process)|core\.attributesfile)$`}
	case probeWorkingAttributes, probeCachedAttributes:
		args = []string{"check-attr", "-z", "--stdin"}
		if which == probeCachedAttributes {
			args = append(args, "--cached")
		}
		args = append(args, "filter")
	case probeReplacements:
		args = []string{"for-each-ref", "--format=%(refname)", "refs/replace/"}
	case probeTree:
		if !objectID.MatchString(commit) {
			return nil, ErrSource
		}
		args = []string{"ls-tree", "-r", "-z", "-l", "--full-tree", commit}
	default:
		return nil, ErrRequest
	}
	base := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.trustctime=true",
		"-c", "core.checkStat=default", "-c", "core.bare=false", "--work-tree=" + repo.SourceDir, "--git-dir=" + repo.GitDir}
	if which != probeFilterConfig {
		base = append([]string{"-c", "core.attributesFile=" + os.DevNull}, base...)
	}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	cmd.Dir = repo.SourceDir
	cmd.Stdin = bytes.NewReader(input)
	cmd.WaitDelay = 2 * time.Second
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1")
	cmd.Env = hookbridge.Scrub(cmd.Env)
	left, mutex := MaxGitBytes, &sync.Mutex{}
	out, stderr := &gitOutput{mu: mutex, left: &left}, &gitOutput{mu: mutex, left: &left}
	cmd.Stdout = out
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if which == probeFilterConfig && errors.As(err, &exit) && exit.ExitCode() == 1 && out.buffer.Len() == 0 && stderr.buffer.Len() == 0 {
			return []byte{}, nil
		}
		return nil, ErrSource
	}
	return out.buffer.Bytes(), nil
}

func cleanSource(ctx context.Context, repo worktree.Repository) error {
	for _, root := range []string{repo.CommonDir, repo.GitDir} {
		if _, err := os.Lstat(filepath.Join(root, "info", "grafts")); err == nil {
			return ErrIndex
		} else if !errors.Is(err, os.ErrNotExist) {
			return ErrSource
		}
	}
	replaced, err := gitRead(ctx, repo, probeReplacements, "")
	if err != nil {
		return err
	}
	if len(replaced) != 0 {
		return ErrIndex
	}
	filters, err := gitRead(ctx, repo, probeFilterConfig, "")
	if err != nil {
		return err
	}
	if len(filters) != 0 {
		return ErrFilters
	}
	index, err := gitRead(ctx, repo, probeIndex, "")
	if err != nil {
		return err
	}
	if len(index) > 0 && index[len(index)-1] != 0 {
		return ErrIndex
	}
	paths := make([]string, 0)
	for _, record := range bytes.Split(index, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		if len(record) < 3 || record[0] != 'H' || record[1] != ' ' {
			return ErrIndex
		}
		paths = append(paths, string(record[2:]))
		if len(paths) > 100000 {
			return ErrBounds
		}
	}
	stages, err := gitRead(ctx, repo, probeIndexStages, "")
	if err != nil {
		return err
	}
	for _, record := range bytes.Split(stages, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, _, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			return ErrIndex
		}
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[0] == "160000" || fields[2] != "0" {
			return ErrIndex
		}
	}
	// Do not let status recurse into another submodule configuration domain.
	// Filter attributes are refused in both index and working metadata before
	// status can invoke a clean/process conversion. We do not disable configured
	// drivers and certify cleanliness under different conversion semantics.
	input := []byte(strings.Join(paths, "\x00"))
	if len(paths) > 0 {
		input = append(input, 0)
	}
	for _, which := range []probe{probeWorkingAttributes, probeCachedAttributes} {
		raw, err := gitReadInput(ctx, repo, which, "", input)
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			if len(raw) != 0 {
				return ErrSource
			}
			continue
		}
		if len(raw) == 0 || raw[len(raw)-1] != 0 {
			return ErrSource
		}
		parts := bytes.Split(raw[:len(raw)-1], []byte{0})
		if len(parts) != len(paths)*3 {
			return ErrSource
		}
		for i, path := range paths {
			if string(parts[i*3]) != path || string(parts[i*3+1]) != "filter" {
				return ErrSource
			}
			value := string(parts[i*3+2])
			if value != "unspecified" && value != "unset" {
				return ErrFilters
			}
		}
	}
	status, err := gitRead(ctx, repo, probeStatus, "")
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return ErrDirty
	}
	return nil
}

func committedSelection(ctx context.Context, repo worktree.Repository, commit string, paths []string) ([]DeclaredFile, string, error) {
	raw, err := gitRead(ctx, repo, probeTree, commit)
	if err != nil {
		return nil, "", err
	}
	if len(raw) > 0 && raw[len(raw)-1] != 0 {
		return nil, "", ErrSource
	}
	selected := make(map[string]bool, len(paths))
	for _, name := range paths {
		selected[name] = true
	}
	found := make(map[string]DeclaredFile, len(paths))
	count := 0
	for _, record := range bytes.Split(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		count++
		if count > 100000 {
			return nil, "", ErrBounds
		}
		header, name, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			return nil, "", ErrSource
		}
		if !selected[string(name)] {
			continue
		}
		fields := strings.Fields(string(header))
		if len(fields) != 4 || fields[1] != "blob" || !objectID.MatchString(fields[2]) {
			return nil, "", ErrSource
		}
		if fields[0] != "100644" && fields[0] != "100755" {
			return nil, "", ErrSource
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || size < 0 {
			return nil, "", ErrSource
		}
		if size > handoff.MaxFileBytes {
			return nil, "", ErrBounds
		}
		path := string(name)
		if _, exists := found[path]; exists {
			return nil, "", ErrSource
		}
		found[path] = DeclaredFile{Path: path, GitMode: fields[0], BlobOID: fields[2], Size: size}
	}
	result := make([]DeclaredFile, 0, len(paths))
	var total int64
	for _, path := range paths {
		file, ok := found[path]
		if !ok {
			return nil, "", ErrSource
		}
		total += file.Size
		if total > handoff.MaxTotalBytes {
			return nil, "", ErrBounds
		}
		result = append(result, file)
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > MaxPreviewBytes {
		return nil, "", ErrBounds
	}
	sum := sha256.Sum256(encoded)
	return result, hex.EncodeToString(sum[:]), nil
}
