package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"yggdrasil/internal/hookbridge"
)

const (
	guardNodes        = 16384
	guardEntries      = 4096
	guardConfigBytes  = 64 << 10
	guardPathBytes    = 4096
	guardProbeBytes   = 8 << 20
	guardGitBytes     = 64 << 20
	guardExcludeBytes = 1 << 20
)

// A budget belongs to a session, not a manager or an individual validation.
// Exhaustion is sticky, including across Git's legitimate unborn-HEAD probes.
type guardBudget struct {
	ctx           context.Context
	nodes, output int
	// Zero preserves the legacy cap. Positive internal limits must remain
	// finite and no larger than the reviewed execution contract.
	nodeLimit    int
	err          error
	allowManaged *ManagedHookBinding
}

func (g *guardBudget) spend(n int) error {
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if g.err != nil {
		return g.err
	}
	limit := g.nodeLimit
	if limit == 0 {
		limit = guardNodes
	}
	if limit < 1 || limit > reviewedAttachApplyNodes || g.nodes < 0 || g.nodes > limit || n < 0 || n > limit-g.nodes {
		g.err = ErrAttachmentLimit
		return g.err
	}
	g.nodes += n
	return nil
}

type guardOutput struct {
	g      *guardBudget
	probe  *int
	cancel context.CancelFunc
	out    *bytes.Buffer
	mu     *sync.Mutex
}

func (w guardOutput) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// os/exec may copy stdout and stderr concurrently. Both writers are wrapped
	// by one shared writer lock below rather than racing the session counters.
	if err := w.g.spend(0); err != nil {
		w.cancel()
		return 0, err
	}
	if len(b) > guardProbeBytes-*w.probe || len(b) > guardGitBytes-w.g.output {
		w.g.err = ErrAttachmentLimit
		w.cancel()
		return 0, ErrAttachmentLimit
	}
	*w.probe += len(b)
	w.g.output += len(b)
	if w.out != nil {
		return w.out.Write(b)
	}
	return len(b), nil
}

func (g *guardBudget) gitRun(dir string, input []byte, args ...string) ([]byte, error) {
	if err := g.spend(1); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	base := []string{"--no-optional-locks", "-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false",
		"-c", "core.attributesFile=" + os.DevNull, "-c", "core.pager=cat",
		"-c", "protocol.allow=never", "-c", "core.quotePath=false"}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	cmd.Dir = dir
	cmd.Env = append(gitEnvironment(), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1")
	cmd.Env = hookbridge.Scrub(cmd.Env)
	cmd.Stdin = bytes.NewReader(input)
	cmd.WaitDelay = 100 * time.Millisecond
	var out bytes.Buffer
	probe := 0
	var mu sync.Mutex
	cmd.Stdout = guardOutput{g: g, probe: &probe, cancel: cancel, out: &out, mu: &mu}
	cmd.Stderr = guardOutput{g: g, probe: &probe, cancel: cancel, mu: &mu}
	err := cmd.Run()
	if e := g.spend(0); e != nil {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (g *guardBudget) lstat(p string) (os.FileInfo, error) {
	if err := g.spend(1); err != nil {
		return nil, err
	}
	return os.Lstat(p)
}

func (g *guardBudget) canonical(p string) (string, error) {
	if !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
		return "", ErrAttachmentBlocked
	}
	if len(p) > guardPathBytes {
		return "", ErrAttachmentLimit
	}
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if len(p) > guardPathBytes {
		return "", ErrAttachmentLimit
	}
	var suffix []string
	for {
		r, err := g.resolveExisting(p)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				r = filepath.Join(r, suffix[i])
			}
			if len(r) > guardPathBytes {
				return "", ErrAttachmentLimit
			}
			return r, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		st, e := g.lstat(p)
		if e == nil && st.Mode()&os.ModeSymlink != 0 {
			return "", ErrAttachmentBlocked
		}
		if e != nil && !os.IsNotExist(e) {
			return "", e
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		suffix = append(suffix, filepath.Base(p))
		p = parent
	}
}

// Resolve one existing path with charged component/symlink observations. Using
// repeated EvalSymlinks here would hide its ancestor work from the session cap.
func (g *guardBudget) resolveExisting(p string) (string, error) {
	if err := g.spend(1); err != nil {
		return "", err
	}
	queue := strings.Split(p, string(filepath.Separator))
	current := string(filepath.Separator)
	links := 0
	for len(queue) > 0 {
		part := queue[0]
		queue = queue[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, part)
		if len(next) > guardPathBytes {
			return "", ErrAttachmentLimit
		}
		st, err := g.lstat(next)
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink == 0 {
			if len(queue) > 0 && !st.IsDir() {
				return "", ErrAttachmentBlocked
			}
			current = next
			continue
		}
		links++
		if links > 40 {
			return "", ErrAttachmentLimit
		}
		if err := g.spend(1); err != nil {
			return "", err
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if len(target) > guardPathBytes {
			return "", ErrAttachmentLimit
		}
		if filepath.IsAbs(target) {
			current = string(filepath.Separator)
		}
		queue = append(strings.Split(target, string(filepath.Separator)), queue...)
		if len(queue) > guardPathBytes {
			return "", ErrAttachmentLimit
		}
	}
	return current, nil
}

func (g *guardBudget) checkPath(p string, missing, linkLeaf bool) error {
	if len(p) > guardPathBytes {
		return ErrAttachmentLimit
	}
	var nodes []string
	for q := filepath.Clean(p); ; q = filepath.Dir(q) {
		if err := g.spend(1); err != nil {
			return err
		}
		nodes = append(nodes, q)
		if filepath.Dir(q) == q {
			break
		}
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		st, err := g.lstat(nodes[i])
		if os.IsNotExist(err) && missing {
			return nil
		}
		if err != nil {
			return err
		}
		if i == 0 && linkLeaf && st.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if st.Mode()&os.ModeSymlink != 0 || i > 0 && !st.IsDir() {
			return ErrAttachmentBlocked
		}
	}
	return nil
}

func (m *Manager) checkedPath(p string, missing, linkLeaf bool) error {
	if m.guard != nil {
		return m.guard.checkPath(p, missing, linkLeaf)
	}
	return checkPath(p, missing, linkLeaf)
}

// ReadDir is incremental even for directories supplied by an untrusted store.
func (g *guardBudget) entries(dir string) ([]os.DirEntry, error) {
	if err := g.spend(1); err != nil {
		return nil, err
	}
	f, err := guardOpen(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var entries []os.DirEntry
	for {
		if err = g.spend(1); err != nil {
			return nil, err
		}
		batch, e := f.ReadDir(64)
		if len(batch) > guardEntries-len(entries) {
			return nil, ErrAttachmentLimit
		}
		if err = g.spend(len(batch)); err != nil {
			return nil, err
		}
		entries = append(entries, batch...)
		if e == io.EOF {
			return entries, nil
		}
		if e != nil {
			return nil, e
		}
	}
}

func (g *guardBudget) mayIgnoreCase(dir string) (bool, error) {
	entries, err := g.entries(dir)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	// Match os.ReadDir's legacy probe order without an unbounded ReadDir.
	var comparisonErr error
	sort.Slice(entries, func(i, j int) bool {
		if comparisonErr == nil {
			comparisonErr = g.spend(1)
		}
		return entries[i].Name() < entries[j].Name()
	})
	if comparisonErr != nil {
		return false, comparisonErr
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if err := g.spend(1); err != nil {
			return false, err
		}
		names[entry.Name()] = true
	}
	for _, entry := range entries {
		if err := g.spend(1); err != nil {
			return false, err
		}
		name := entry.Name()
		alternate := strings.ToUpper(name)
		if alternate == name {
			alternate = strings.ToLower(name)
		}
		if alternate == name {
			continue
		}
		if names[alternate] {
			return false, nil
		}
		original, e := g.lstat(filepath.Join(dir, name))
		if e != nil {
			return false, e
		}
		alias, e := g.lstat(filepath.Join(dir, alternate))
		if os.IsNotExist(e) {
			return false, nil
		}
		if e != nil {
			return false, e
		}
		return os.SameFile(original, alias), nil
	}
	return true, nil
}

func (m *Manager) relatedPaths(base, p, q string) (bool, error) {
	if m.guard == nil {
		return relatedPaths(base, p, q)
	}
	g := m.guard
	if !utf8.ValidString(p) || !utf8.ValidString(q) || strings.ContainsRune(p, 0) || strings.ContainsRune(q, 0) {
		return false, ErrAttachmentBlocked
	}
	if len(p) > guardPathBytes || len(q) > guardPathBytes {
		return false, ErrAttachmentLimit
	}
	a, b := strings.Split(p, "/"), strings.Split(q, "/")
	dir := base
	for i := 0; i < len(a) && i < len(b); i++ {
		if err := g.spend(1); err != nil {
			return false, err
		}
		if a[i] != b[i] {
			left, le := g.lstat(filepath.Join(dir, a[i]))
			right, re := g.lstat(filepath.Join(dir, b[i]))
			if le != nil && !os.IsNotExist(le) {
				return false, le
			}
			if re != nil && !os.IsNotExist(re) {
				return false, re
			}
			equivalent := le == nil && re == nil && os.SameFile(left, right)
			if le != nil && re != nil {
				x, y := norm.NFD.String(a[i]), norm.NFD.String(b[i])
				raw := strings.EqualFold(a[i], b[i])
				if x == y || !raw && strings.EqualFold(x, y) {
					equivalent = true
				} else if raw {
					var err error
					equivalent, err = g.mayIgnoreCase(dir)
					if err != nil {
						return false, err
					}
				}
			}
			if !equivalent {
				return false, nil
			}
		}
		dir = filepath.Join(dir, a[i])
	}
	return true, nil
}

func (m *Manager) validatedNode(root, kind string) error {
	if m.guard == nil {
		return validateNode(root, kind)
	}
	g := m.guard
	if err := g.checkPath(root, false, false); err != nil {
		return err
	}
	return g.walk(root, kind, false)
}

// Metadata only: unlike inventory this never allocates a full tree or reads a blob.
func (g *guardBudget) walk(root, kind string, git bool) error {
	st, err := g.lstat(root)
	if err != nil {
		return err
	}
	if kind == "file" {
		if !st.Mode().IsRegular() {
			return ErrAttachmentBlocked
		}
		return nil
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return ErrAttachmentBlocked
	}
	entries, err := g.entries(root)
	if err != nil {
		return err
	}
	var seen []string
	for _, entry := range entries {
		name := entry.Name()
		if len(name) > guardPathBytes {
			return ErrAttachmentLimit
		}
		if !git {
			if err := validPath(name); err != nil {
				return err
			}
			key := norm.NFD.String(name)
			for _, previous := range seen {
				if err := g.spend(1); err != nil {
					return err
				}
				if strings.EqualFold(key, previous) {
					return ErrAttachmentBlocked
				}
			}
			seen = append(seen, key)
		}
		p := filepath.Join(root, name)
		if len(p) > guardPathBytes {
			return ErrAttachmentLimit
		}
		childKind := "file"
		if entry.IsDir() {
			childKind = "directory"
		}
		if err := g.walk(p, childKind, git); err != nil {
			return err
		}
	}
	return nil
}

func attachmentError(err error) error {
	for _, safe := range []error{context.Canceled, context.DeadlineExceeded, ErrAttachmentConsentChanged, ErrAttachmentBusy, ErrAttachmentLimit} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	if err != nil {
		return ErrAttachmentBlocked
	}
	return nil
}
