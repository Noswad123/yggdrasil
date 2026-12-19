// Package worktree provides bounded, read-only Git checkout inventory.
package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

	"yggdrasil/internal/hookbridge"
)

const maxInventoryBytes = 8 << 20
const maxInventoryEntries = 4096

type Repository struct {
	ID        string `json:"repo_id"`
	SourceDir string `json:"source_dir"`
	CommonDir string `json:"common_dir"`
	GitDir    string `json:"-"`
}

type Checkout struct {
	CheckoutID  *string `json:"checkout_id"`
	CheckoutRef string  `json:"checkout_ref"`
	Path        string  `json:"path"`
	Branch      string  `json:"branch,omitempty"`
	Head        string  `json:"head,omitempty"`
	Main        bool    `json:"main"`
	Bare        bool    `json:"bare"`
	Detached    bool    `json:"detached"`
	Prunable    bool    `json:"prunable"`
	Locked      bool    `json:"locked"`
	Available   bool    `json:"available"`
	Attachment  string  `json:"attachment"`
	Host        string  `json:"host"`
}

type Snapshot struct {
	Repository Repository
	Checkouts  []Checkout
	Revision   string
}

func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// CanonicalPath resolves existing ancestors, but never accepts dangling symlinks.
func CanonicalPath(path string) (string, error) {
	if path == "" || !validText(path) {
		return "", errors.New("invalid path")
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New("cannot resolve path")
	}
	var suffix []string
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				r = filepath.Join(r, suffix[i])
			}
			if !validText(r) {
				return "", errors.New("invalid canonical path")
			}
			return filepath.Clean(r), nil
		}
		if !os.IsNotExist(err) {
			return "", errors.New("cannot resolve path")
		}
		if st, e := os.Lstat(p); e == nil && st.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("dangling path symlink")
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", errors.New("cannot resolve path")
		}
		suffix = append(suffix, filepath.Base(p))
		p = parent
	}
}

type outputBudget struct {
	sync.Mutex
	remaining int
}

type boundedOutput struct {
	buffer bytes.Buffer
	budget *outputBudget
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.budget != nil {
		b.budget.Lock()
		defer b.budget.Unlock()
		if len(p) > b.budget.remaining {
			return 0, errors.New("Git output limit exceeded")
		}
		b.budget.remaining -= len(p)
	}
	if len(p) > maxInventoryBytes-b.buffer.Len() {
		return 0, errors.New("Git output limit exceeded")
	}
	return b.buffer.Write(p)
}

func readGit(ctx context.Context, dir, admin string, args ...string) ([]byte, error) {
	return readGitInput(ctx, dir, admin, nil, args...)
}

func readGitInput(ctx context.Context, dir, admin string, input []byte, args ...string) ([]byte, error) {
	base := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false",
		"-c", "core.bare=false", "--work-tree=" + dir, "--git-dir=" + admin}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(input)
	for _, e := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(e), "GIT_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM="+os.DevNull, "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1")
	cmd.Env = hookbridge.Scrub(cmd.Env)
	budget := &outputBudget{remaining: maxInventoryBytes}
	out, stderr := boundedOutput{budget: budget}, boundedOutput{budget: budget}
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Git read operation failed")
	}
	return out.buffer.Bytes(), nil
}

func gitPath(ctx context.Context, root, admin, arg string) (string, error) {
	b, err := readGit(ctx, root, admin, "rev-parse", "--path-format=absolute", arg)
	if err != nil {
		return "", err
	}
	s := strings.TrimSuffix(string(b), "\n")
	if !filepath.IsAbs(s) || !validText(s) {
		return "", errors.New("invalid Git directory response")
	}
	return CanonicalPath(s)
}

type inventoryEntry struct {
	Checkout
	registration string
}

func parseInventory(raw []byte) ([]inventoryEntry, error) {
	bad := errors.New("invalid Git worktree inventory")
	if len(raw) == 0 || len(raw) > maxInventoryBytes || raw[len(raw)-1] != 0 || !utf8.Valid(raw) {
		return nil, bad
	}
	entries := make([]inventoryEntry, 0)
	var entry *inventoryEntry
	seen := map[string]bool{}
	paths := map[string]bool{}
	for start := 0; start < len(raw); {
		end := start + bytes.IndexByte(raw[start:], 0)
		field := string(raw[start:end])
		start = end + 1
		if field == "" {
			if entry == nil {
				return nil, bad
			}
			if entry.Bare && (seen["HEAD"] || seen["branch"] || entry.Detached) ||
				!entry.Bare && (!seen["HEAD"] || (!seen["branch"] && !entry.Detached)) {
				return nil, bad
			}
			entries = append(entries, *entry)
			entry = nil
			continue
		}
		key, value, hasValue := strings.Cut(field, " ")
		if key == "worktree" {
			if entry != nil || !hasValue || !filepath.IsAbs(value) || len(value) > MaxPathBytes || paths[value] || len(entries) >= maxInventoryEntries {
				return nil, bad
			}
			paths[value] = true
			entry = &inventoryEntry{Checkout: Checkout{Path: value, Attachment: "unknown", Host: "unknown"}}
			seen = map[string]bool{"worktree": true}
		} else {
			if entry == nil || seen[key] {
				return nil, bad
			}
			seen[key] = true
			switch key {
			case "HEAD":
				if !validOID(value) {
					return nil, bad
				}
				entry.Head = value
			case "branch":
				if !strings.HasPrefix(value, "refs/heads/") || len(value) > MaxPathBytes || !branchSyntax(strings.TrimPrefix(value, "refs/heads/")) || entry.Detached {
					return nil, bad
				}
				entry.Branch = strings.TrimPrefix(value, "refs/heads/")
			case "bare", "detached":
				if hasValue || (key == "detached" && seen["branch"]) {
					return nil, bad
				}
				if key == "bare" {
					entry.Bare = true
				} else {
					entry.Detached = true
				}
			case "locked":
				entry.Locked = true
			case "prunable":
				entry.Prunable = true
			default:
				return nil, bad
			}
		}
		entry.registration += field + "\x00"
	}
	if entry != nil || len(entries) == 0 {
		return nil, bad
	}
	return entries, nil
}

func validOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func digest(parts ...string) string {
	b, _ := json.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Discover never initializes stores or refreshes the index.
func Discover(ctx context.Context, source string) (Snapshot, error) {
	var result Snapshot
	if !filepath.IsAbs(source) || len(source) > MaxPathBytes || !validText(source) {
		return result, errors.New("source must be an absolute path")
	}
	root, err := CanonicalPath(source)
	if err != nil {
		return result, err
	}
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return result, errors.New("source directory unavailable")
	}
	// Find the checkout marker ourselves: --show-toplevel trusts core.worktree.
	for {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return result, errors.New("cannot inspect checkout marker")
		}
		if _, err := os.Stat(filepath.Join(root, "HEAD")); err == nil {
			if _, err := os.Stat(filepath.Join(root, "objects")); err == nil {
				return result, errors.New("bare source is unsupported")
			}
		}
		parent := filepath.Dir(root)
		if parent == root {
			return result, errors.New("source is not a Git checkout")
		}
		root = parent
	}
	admin, err := gitPath(ctx, root, filepath.Join(root, ".git"), "--absolute-git-dir")
	if err != nil {
		return result, err
	}
	common, err := gitPath(ctx, root, admin, "--git-common-dir")
	if err != nil {
		return result, err
	}
	commonID, err := PathIdentity(common)
	if err != nil {
		return result, err
	}
	h := sha256.Sum256([]byte(common))
	result.Repository = Repository{ID: hex.EncodeToString(h[:]), SourceDir: root, CommonDir: common, GitDir: admin}
	raw, err := readGit(ctx, root, admin, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return Snapshot{}, err
	}
	entries, err := parseInventory(raw)
	if err != nil {
		return Snapshot{}, err
	}
	canonicalPaths := make(map[string]bool, len(entries))
	for i := range entries {
		path, err := CanonicalPath(entries[i].Path)
		if err != nil {
			return Snapshot{}, err
		}
		if canonicalPaths[path] {
			return Snapshot{}, errors.New("duplicate canonical checkout path")
		}
		canonicalPaths[path] = true
		entries[i].Path = path
	}
	// Git porcelain lists the main checkout first, independently of the selected
	// linked source. Never let a forged linked marker claim that main admin.
	mainPath := entries[0].Path
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	revision := []string{common, commonID}
	selected := false
	var registrations map[string]string
	assignedAdmins := map[string]bool{}
	for _, e := range entries {
		path, err := CanonicalPath(e.Path)
		if err != nil {
			return Snapshot{}, err
		}
		e.Path = path
		rootID, adminID, markerID := "missing", "missing", "missing"
		var entryAdmin string
		st, statErr := os.Stat(path)
		if statErr == nil && st.IsDir() {
			rootID, err = PathIdentity(path)
			if err != nil {
				return Snapshot{}, err
			}
			marker := filepath.Join(path, ".git")
			if e.Bare {
				marker = path
			}
			entryAdmin, err = gitPath(ctx, path, marker, "--absolute-git-dir")
			if err == nil {
				var c string
				c, err = gitPath(ctx, path, entryAdmin, "--git-common-dir")
				if err == nil && c != common {
					return Snapshot{}, errors.New("checkout repository identity mismatch")
				}
			}
			if err == nil {
				if entryAdmin == common {
					if path != mainPath {
						return Snapshot{}, errors.New("checkout claims another root's main admin")
					}
				} else if path == mainPath || validateBacklink(entryAdmin, common, path) != nil {
					return Snapshot{}, errors.New("checkout registration backlink mismatch")
				}
				if assignedAdmins[entryAdmin] {
					return Snapshot{}, errors.New("duplicate checkout admin identity")
				}
				assignedAdmins[entryAdmin] = true
				markerID, err = PathIdentity(marker)
				if err != nil {
					return Snapshot{}, err
				}
				adminID, err = PathIdentity(entryAdmin)
				if err != nil {
					return Snapshot{}, err
				}
				e.Available = true
			} else if ctx.Err() != nil {
				return Snapshot{}, ctx.Err()
			}
		} else if statErr != nil && !os.IsNotExist(statErr) {
			return Snapshot{}, errors.New("cannot inspect checkout directory")
		}
		if !e.Available {
			if registrations == nil {
				registrations, err = missingAdmins(common)
				if err != nil {
					return Snapshot{}, err
				}
			}
			entryAdmin = registrations[path]
			if entryAdmin != "" {
				adminID, err = PathIdentity(entryAdmin)
				if err != nil {
					return Snapshot{}, err
				}
			}
		}
		e.Main = entryAdmin == common && adminID == commonID
		if e.Available && !e.Prunable {
			e.CheckoutRef = digest(common, commonID, path, rootID, entryAdmin, adminID, markerID)
		}
		if path == root && e.Available && entryAdmin == admin {
			selected = true
		}
		encoded, _ := json.Marshal(e.Checkout)
		revision = append(revision, string(encoded), e.registration, rootID, entryAdmin, adminID)
		result.Checkouts = append(result.Checkouts, e.Checkout)
	}
	if !selected {
		return Snapshot{}, errors.New("selected checkout absent from inventory")
	}
	result.Revision = digest(revision...)
	return result, nil
}

func validateBacklink(admin, common, root string) error {
	parent, err := CanonicalPath(filepath.Join(common, "worktrees"))
	if err != nil || filepath.Dir(admin) != parent {
		return errors.New("invalid linked admin parent")
	}
	marker, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil || !marker.Mode().IsRegular() {
		return errors.New("unsafe checkout marker")
	}
	path := filepath.Join(admin, "gitdir")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxPathBytes+1 {
		return errors.New("unsafe registration backlink")
	}
	f, err := os.Open(path)
	if err != nil {
		return errors.New("unavailable registration backlink")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxPathBytes+2))
	if err != nil || len(b) > MaxPathBytes+1 {
		return errors.New("invalid registration backlink")
	}
	backlink := strings.TrimSuffix(string(b), "\n")
	if !validText(backlink) || !filepath.IsAbs(backlink) || filepath.Base(backlink) != ".git" {
		return errors.New("invalid registration backlink")
	}
	checkout, err := CanonicalPath(filepath.Dir(backlink))
	if err != nil || checkout != root {
		return errors.New("registration belongs to another checkout")
	}
	return nil
}

// Missing roots cannot supply .git; registration gitdir files identify their admin.
func missingAdmins(common string) (map[string]string, error) {
	registrations := make(map[string]string)
	f, err := os.Open(filepath.Join(common, "worktrees"))
	if os.IsNotExist(err) {
		return registrations, nil
	}
	if err != nil {
		return nil, errors.New("cannot inspect worktree registrations")
	}
	defer f.Close()
	entries, err := f.ReadDir(maxInventoryEntries + 1)
	if err != nil && err != io.EOF || len(entries) > maxInventoryEntries {
		return nil, errors.New("invalid worktree registrations")
	}
	remaining := int64(maxInventoryBytes)
	for _, e := range entries {
		if !e.IsDir() {
			return nil, errors.New("invalid worktree registration")
		}
		admin := filepath.Join(common, "worktrees", e.Name())
		info, statErr := os.Lstat(filepath.Join(admin, "gitdir"))
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > MaxPathBytes+1 {
			return nil, errors.New("unsafe worktree registration")
		}
		file, err := os.Open(filepath.Join(admin, "gitdir"))
		if err != nil {
			return nil, errors.New("cannot read worktree registration")
		}
		b, err := io.ReadAll(io.LimitReader(file, remaining+1))
		file.Close()
		remaining -= int64(len(b))
		if err != nil || remaining < 0 {
			return nil, errors.New("worktree registration limit exceeded")
		}
		s := strings.TrimSuffix(string(b), "\n")
		if !validText(s) || !filepath.IsAbs(s) || filepath.Base(s) != ".git" {
			return nil, errors.New("invalid worktree registration")
		}
		p, err := CanonicalPath(filepath.Dir(s))
		if err != nil {
			return nil, err
		}
		if registrations[p] != "" {
			return nil, errors.New("ambiguous worktree registration")
		}
		registrations[p], err = CanonicalPath(admin)
		if err != nil {
			return nil, err
		}
	}
	return registrations, nil
}

func ResolveBase(ctx context.Context, repo Repository, base string) (string, error) {
	if base == "" || !validText(base) {
		return "", errors.New("invalid base")
	}
	b, err := readGit(ctx, repo.SourceDir, repo.GitDir, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return "", err
	}
	s := strings.TrimSuffix(string(b), "\n")
	if !validOID(s) {
		return "", errors.New("invalid commit response")
	}
	return s, nil
}

func ValidateBranch(ctx context.Context, repo Repository, branch string) error {
	if !branchSyntax(branch) || branch == "HEAD" {
		return errors.New("invalid branch")
	}
	_, err := readGit(ctx, repo.SourceDir, repo.GitDir, "check-ref-format", "--branch", branch)
	return err
}

func branchSyntax(branch string) bool {
	if branch == "" || !validText(branch) || strings.HasPrefix(branch, "-") ||
		strings.ContainsAny(branch, " ~^:?*[\\") || strings.Contains(branch, "..") ||
		strings.Contains(branch, "@{") || strings.HasSuffix(branch, ".") {
		return false
	}
	for _, r := range branch {
		if r < 32 || r == 127 {
			return false
		}
	}
	for _, component := range strings.Split(branch, "/") {
		if component == "" || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}

func BranchExists(ctx context.Context, repo Repository, branch string) (bool, error) {
	if err := ValidateBranch(ctx, repo, branch); err != nil {
		return false, err
	}
	// Compare exact refnames: Git's pattern lookup can also return descendants.
	b, err := readGit(ctx, repo.SourceDir, repo.GitDir, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
	if err != nil {
		return false, err
	}
	for _, ref := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if ref == "refs/heads/"+branch {
			return true, nil
		}
	}
	return false, nil
}

func branchNamespaceConflict(ctx context.Context, repo Repository, branch string) (bool, error) {
	b, err := readGit(ctx, repo.SourceDir, repo.GitDir, "for-each-ref", "--format=%(refname)", "refs/heads")
	if err != nil {
		return false, err
	}
	wanted := "refs/heads/" + branch
	for _, ref := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if ref == wanted || strings.HasPrefix(ref, wanted+"/") || strings.HasPrefix(wanted, ref+"/") {
			return true, nil
		}
	}
	return false, nil
}
