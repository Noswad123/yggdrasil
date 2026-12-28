package store

// Import history deliberately has no general-purpose private Git writer. Git
// runs only in an owned, disposable bare repository; publication is a separate
// filesystem operation serialized by the ordinary store lease. These are
// cooperative version fences, not a hostile ancestor-race sandbox.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"
)

const privateHistoryMaxImportBytes = 8 << 20

type historyEvidence struct {
	info os.FileInfo
	data string // Only control-file bytes, never object bodies or log messages.
}

type historyEntry struct{ mode, typ, oid, name string }
type historyTree struct {
	oid      string
	entries  []historyEntry
	children map[string]*historyTree
}

type privateHistoryCap struct {
	root, git, old string
	controls       map[string]historyEvidence
	anchors        map[string]os.FileInfo
	tree           *historyTree
	config         configuration
}

func (c *privateHistoryCap) OldOID() string {
	if c == nil {
		return ""
	}
	return c.old
}

type stagedImport struct {
	cap             *privateHistoryCap
	root, repo, new string
	identity        os.FileInfo
	parent          string
	parentIdentity  os.FileInfo
	objects         map[string]historyEvidence
	ready           bool
}

func (s *stagedImport) NewOID() string {
	if s == nil {
		return ""
	}
	return s.new
}

type historyProgress struct {
	objects map[string]historyEvidence
	dirs    map[string]historyEvidence
	ref     *historyEvidence
	cap     *privateHistoryCap
	refLock *historyEvidence // Temporary, exact lock owned by the publisher only.
}

func newHistoryProgress() *historyProgress {
	return &historyProgress{objects: map[string]historyEvidence{}, dirs: map[string]historyEvidence{}}
}

type checkpointEffect struct{ State, OldOID, NewOID string }

func historyOID(s string) bool {
	return len(s) == 40 && attachmentOID(s) && s != strings.Repeat("0", 40)
}

func historyCharge(g *guardBudget, n int) error {
	if err := g.spend(0); err != nil {
		return err
	}
	if n < 0 || n > guardGitBytes-g.output {
		g.err = ErrAttachmentLimit
		return g.err
	}
	g.output += n
	return nil
}

// This intentionally accepts a small subset of Git's config grammar. In
// particular it never interprets includes, quoted values, escapes or options.
// Only ASCII space/tab are trimmed; Unicode whitespace is never normalized.
func historyConfig(b []byte) error {
	seen := map[string]bool{}
	section := false
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.Trim(raw, " \t")
		if line == "" {
			continue
		}
		if line == "[core]" && !section {
			section = true
			continue
		}
		if !section || strings.ContainsAny(line, "\x00\r\\\";#[]") {
			return ErrAttachmentBlocked
		}
		key, value, ok := strings.Cut(line, "=")
		key, value = strings.Trim(key, " \t"), strings.Trim(value, " \t")
		if !ok || seen[key] {
			return ErrAttachmentBlocked
		}
		seen[key] = true
		switch key {
		case "repositoryformatversion":
			if value != "0" {
				return ErrAttachmentBlocked
			}
		case "bare":
			if value != "false" {
				return ErrAttachmentBlocked
			}
		case "filemode", "logallrefupdates", "ignorecase", "precomposeunicode":
			if value != "true" && value != "false" {
				return ErrAttachmentBlocked
			}
		default:
			return ErrAttachmentBlocked
		}
	}
	if !seen["repositoryformatversion"] || !seen["bare"] || !seen["filemode"] {
		return ErrAttachmentBlocked
	}
	return nil
}

func historyObjectPath(p string) bool {
	parts := strings.Split(p, "/")
	return len(parts) == 3 && parts[0] == "objects" && len(parts[1]) == 2 && len(parts[2]) == 38 && historyOID(parts[1]+parts[2])
}

func historyAllowedDir(p string) bool {
	switch p {
	case "", "objects", "objects/info", "objects/pack", "refs", "refs/heads", "refs/tags", "logs", "logs/refs", "logs/refs/heads":
		return true
	}
	return strings.HasPrefix(p, "objects/") && len(p) == len("objects/")+2 && attachmentOID(strings.TrimPrefix(p, "objects/")+strings.Repeat("0", 38))
}

func historySame(a, b historyEvidence, links bool) bool {
	if !os.SameFile(a.info, b.info) || a.info.Mode() != b.info.Mode() {
		return false
	}
	if a.info.IsDir() {
		return true
	}
	return a.info.Size() == b.info.Size() && a.info.ModTime().Equal(b.info.ModTime()) && a.data == b.data && historyLinksOK(b.info, links)
}

// The inventory has already checked the ancestors and enumerated the exact
// directory chain. Avoid charging/resolving that same chain for each control
// file; still pin the open descriptor and check the pathname after reading.
func historyReadControl(g *guardBudget, p string, max int) ([]byte, error) {
	if err := g.spend(1); err != nil {
		return nil, err
	}
	f, err := guardOpen(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || guardOwned(before, 0600, true) != nil {
		return nil, ErrAttachmentBlocked
	}
	if before.Size() > int64(max) {
		return nil, ErrAttachmentLimit
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, ErrAttachmentLimit
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	path, err := g.lstat(p)
	if err != nil {
		return nil, err
	}
	if !historySame(historyEvidence{info: before}, historyEvidence{info: after}, false) || !historySame(historyEvidence{info: before}, historyEvidence{info: path}, false) || int64(len(b)) != before.Size() {
		return nil, ErrAttachmentConsentChanged
	}
	if err := historyCharge(g, len(b)); err != nil {
		return nil, err
	}
	return b, nil
}

// Enumerate every private Git entry. Unknown state is refused before any Git
// execution, including packs, ref backends, locks and alternate object stores.
func historyInventory(g *guardBudget, git string, own *historyProgress) (map[string]historyEvidence, error) {
	result := map[string]historyEvidence{}
	var walk func(string) error
	walk = func(rel string) error {
		p := filepath.Join(git, filepath.FromSlash(rel))
		st, err := g.lstat(p)
		if err != nil {
			return err
		}
		if st.IsDir() {
			if !historyAllowedDir(rel) || guardOwned(st, 0700, false) != nil {
				return ErrAttachmentBlocked
			}
			result[rel] = historyEvidence{info: st}
			entries, err := g.entries(p)
			if err != nil {
				return err
			}
			for _, e := range entries {
				child := e.Name()
				if rel != "" {
					child = rel + "/" + child
				}
				if err := walk(child); err != nil {
					return err
				}
			}
			return nil
		}
		linked := false
		if own != nil {
			_, linked = own.objects[rel]
		}
		if !st.Mode().IsRegular() || guardOwned(st, 0600, false) != nil || !historyLinksOK(st, linked) {
			return ErrAttachmentBlocked
		}
		ev := historyEvidence{info: st}
		switch rel {
		case "HEAD", "config", "refs/heads/main":
			b, err := historyReadControl(g, p, guardConfigBytes)
			if err != nil {
				return err
			}
			ev.data = string(b)
		case "refs/heads/main.lock":
			if own == nil || own.refLock == nil {
				return ErrAttachmentBusy
			}
			b, err := historyReadControl(g, p, 41)
			if err != nil {
				return err
			}
			ev.data = string(b)
			if !historySame(*own.refLock, ev, false) {
				return ErrAttachmentConsentChanged
			}
			return nil
		case "logs/HEAD", "logs/refs/heads/main":
			if st.Size() > guardGitBytes {
				return ErrAttachmentLimit
			}
		default:
			if !historyObjectPath(rel) {
				return ErrAttachmentBlocked
			}
			if st.Size() <= 0 || st.Size() > guardGitBytes {
				return ErrAttachmentLimit
			}
		}
		result[rel] = ev
		return nil
	}
	if err := g.checkPath(git, false, false); err != nil {
		return nil, err
	}
	if err := walk(""); err != nil {
		return nil, err
	}
	for _, name := range []string{"", "objects", "objects/info", "objects/pack", "refs", "refs/heads", "refs/tags", "HEAD", "config"} {
		if _, ok := result[name]; !ok {
			return nil, ErrAttachmentBlocked
		}
	}
	if result["HEAD"].data != "ref: refs/heads/main\n" {
		return nil, ErrAttachmentBlocked
	}
	if err := historyConfig([]byte(result["config"].data)); err != nil {
		return nil, err
	}
	if ref, ok := result["refs/heads/main"]; ok {
		if len(ref.data) != 41 || !strings.HasSuffix(ref.data, "\n") || !historyOID(ref.data[:40]) {
			return nil, ErrAttachmentBlocked
		}
	}
	return result, nil
}

func qualifyPrivateHistory(g *guardBudget, m *Manager, c configuration) (_ *privateHistoryCap, resultErr error) {
	if c.Version != 2 || len(c.Paths) > 128 {
		return nil, ErrAttachmentBlocked
	}
	cap := &privateHistoryCap{root: m.root, git: filepath.Join(m.private(), ".git"), anchors: map[string]os.FileInfo{}}
	cap.config = c
	cap.config.Paths = append([]string(nil), c.Paths...)
	cap.config.Mappings = append([]mapping(nil), c.Mappings...)
	for _, p := range []string{m.root, m.private()} {
		if _, err := g.identity(p, true); err != nil {
			return nil, err
		}
		st, err := g.lstat(p)
		if err != nil {
			return nil, err
		}
		cap.anchors[p] = st
	}
	var err error
	cap.controls, err = historyInventory(g, cap.git, nil)
	if err != nil {
		return nil, err
	}
	cap.old = strings.TrimSuffix(cap.controls["refs/heads/main"].data, "\n")
	if cap.old == "" {
		if len(c.Paths) != 0 {
			return nil, ErrAttachmentBlocked
		}
		for p := range cap.controls {
			if historyObjectPath(p) || strings.HasPrefix(p, "logs") || strings.HasPrefix(p, "objects/") && p != "objects/info" && p != "objects/pack" {
				return nil, ErrAttachmentBlocked
			}
		}
		cap.tree = &historyTree{children: map[string]*historyTree{}}
		return cap, recheckPrivateHistory(g, m, cap, nil)
	}
	// Scratch never survives preview and is never below the live store.
	s, err := historyScratch(os.TempDir())
	if s != nil {
		s.cap = cap
		defer func() { resultErr = errors.Join(resultErr, cleanupStagedImport(s)) }()
	}
	if err != nil {
		return nil, err
	}
	if err = historyInit(g, m, cap, s); err != nil {
		return nil, err
	}
	b, err := historyGit(g, m, cap, s, nil, "cat-file", "-t", cap.old)
	if err != nil || string(b) != "commit\n" {
		return nil, errors.Join(ErrAttachmentBlocked, err)
	}
	b, err = historyGit(g, m, cap, s, nil, "rev-parse", "--verify", cap.old+"^{tree}")
	if err != nil {
		return nil, err
	}
	id := strings.TrimSuffix(string(b), "\n")
	if !historyOID(id) {
		return nil, ErrAttachmentBlocked
	}
	cap.tree, err = historyReadTree(g, m, cap, s, id)
	if err != nil {
		return nil, err
	}
	if err = historyValidateShape(g, cap); err != nil {
		return nil, err
	}
	return cap, recheckPrivateHistory(g, m, cap, nil)
}

func recheckPrivateHistory(g *guardBudget, m *Manager, cap *privateHistoryCap, own *historyProgress) error {
	if cap == nil || cap.root != m.root || cap.git != filepath.Join(m.private(), ".git") || own != nil && own.cap != nil && own.cap != cap {
		return ErrAttachmentConsentChanged
	}
	for p, st := range cap.anchors {
		now, err := g.lstat(p)
		if err != nil {
			return err
		}
		if !os.SameFile(st, now) || !now.IsDir() || guardOwned(now, 0700, false) != nil {
			return ErrAttachmentConsentChanged
		}
	}
	now, err := historyInventory(g, cap.git, own)
	if err != nil {
		return err
	}
	expected := make(map[string]historyEvidence, len(cap.controls))
	for p, e := range cap.controls {
		expected[p] = e
	}
	if own != nil {
		for p, e := range own.dirs {
			expected[p] = e
		}
		for p, e := range own.objects {
			expected[p] = e
		}
		if own.ref != nil {
			expected["refs/heads/main"] = *own.ref
		}
	}
	if len(expected) != len(now) {
		return ErrAttachmentConsentChanged
	}
	for p, e := range expected {
		n, ok := now[p]
		linked := false
		if own != nil {
			_, linked = own.objects[p]
		}
		if !ok || !historySame(e, n, linked) {
			return ErrAttachmentConsentChanged
		}
	}
	return nil
}

func historyReadTree(g *guardBudget, m *Manager, cap *privateHistoryCap, s *stagedImport, oid string) (*historyTree, error) {
	if err := g.spend(1); err != nil {
		return nil, err
	}
	b, err := historyGit(g, m, cap, s, nil, "ls-tree", "-z", oid)
	if err != nil {
		return nil, err
	}
	t := &historyTree{oid: oid, children: map[string]*historyTree{}}
	var names []string
	if len(b) > 0 && b[len(b)-1] != 0 {
		return nil, ErrAttachmentBlocked
	}
	for _, record := range bytes.Split(b, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		if err := g.spend(1); err != nil {
			return nil, err
		}
		mode, typ, id, name, err := treeRecord(record)
		if err != nil {
			return nil, err
		}
		if !historyOID(id) || strings.Contains(name, "/") || validPath(name) != nil {
			return nil, ErrAttachmentBlocked
		}
		if !(mode == "040000" && typ == "tree" || (mode == "100644" || mode == "100755") && typ == "blob") {
			return nil, ErrAttachmentBlocked
		}
		for _, previous := range names {
			if err := g.spend(1); err != nil {
				return nil, err
			}
			if strings.EqualFold(norm.NFD.String(previous), norm.NFD.String(name)) {
				return nil, ErrAttachmentBlocked
			}
		}
		names = append(names, name)
		if _, ok := cap.controls["objects/"+id[:2]+"/"+id[2:]]; !ok {
			return nil, ErrAttachmentBlocked
		}
		e := historyEntry{mode, typ, id, name}
		t.entries = append(t.entries, e)
		if typ == "tree" {
			child, err := historyReadTree(g, m, cap, s, id)
			if err != nil {
				return nil, err
			}
			t.children[name] = child
		} else {
			b, err := historyGit(g, m, cap, s, nil, "cat-file", "-t", id)
			if err != nil || string(b) != "blob\n" {
				return nil, errors.Join(ErrAttachmentBlocked, err)
			}
		}
	}
	return t, nil
}

func historyValidateShape(g *guardBudget, cap *privateHistoryCap) error {
	roots := map[string]string{}
	for i, p := range cap.config.Paths {
		if err := g.spend(1); err != nil {
			return err
		}
		if validPath(p) != nil || len(p) > guardPathBytes {
			return ErrAttachmentBlocked
		}
		for _, q := range cap.config.Paths[:i] {
			if err := g.spend(1); err != nil {
				return err
			}
			a, b := strings.ToLower(norm.NFD.String(p)), strings.ToLower(norm.NFD.String(q))
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				return ErrAttachmentBlocked
			}
		}
		roots["files/"+p] = cap.config.kind(p)
	}
	seen := map[string]bool{}
	var walk func(*historyTree, string, bool) error
	walk = func(t *historyTree, prefix string, inside bool) error {
		for _, e := range t.entries {
			if err := g.spend(1); err != nil {
				return err
			}
			p := prefix + e.name
			kind, exact := roots[p]
			if exact {
				if (kind == "directory") != (e.typ == "tree") {
					return ErrAttachmentBlocked
				}
				seen[p] = true
			}
			allowed := inside || exact
			if !allowed && e.typ == "tree" {
				for root := range roots {
					if strings.HasPrefix(root, p+"/") {
						allowed = true
						break
					}
				}
			}
			if !allowed {
				return ErrAttachmentBlocked
			}
			if e.typ == "tree" {
				if err := walk(t.children[e.name], p+"/", inside || exact); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(cap.tree, "", false); err != nil {
		return err
	}
	if len(seen) != len(roots) {
		return ErrAttachmentBlocked
	}
	return nil
}

func historyScratch(parent string) (*stagedImport, error) {
	// Resolve the existing parent before creating anything. In particular,
	// Darwin's ordinary /var -> /private/var must not leave scratch behind when
	// the later no-symlink identity checks run. Never change shared-parent modes.
	parent, err := filepath.Abs(parent)
	if err != nil {
		return nil, err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	if err := checkPath(parent, false, false); err != nil {
		return nil, err
	}
	parentIdentity, err := os.Lstat(parent)
	if err != nil {
		return nil, err
	}
	if !parentIdentity.IsDir() {
		return nil, ErrAttachmentBlocked
	}
	p, err := os.MkdirTemp(parent, ".import-history-")
	if err != nil {
		return nil, err
	}
	s := &stagedImport{root: p, repo: filepath.Join(p, "repo"), parent: parent, parentIdentity: parentIdentity, objects: map[string]historyEvidence{}}
	s.identity, err = os.Lstat(p)
	if err == nil {
		err = historyStageIdentity(s)
	}
	return s, err
}

func createStagedImport(g *guardBudget, m *Manager, lease *attachmentLock, cap *privateHistoryCap) (*stagedImport, error) {
	if err := historyLease(g, m, lease); err != nil {
		return nil, err
	}
	if err := recheckPrivateHistory(g, m, cap, nil); err != nil {
		return nil, err
	}
	s, err := historyScratch(m.root)
	if s != nil {
		s.cap = cap
	}
	return s, err
}

func historyLease(g *guardBudget, m *Manager, lease *attachmentLock) error {
	if err := g.spend(1); err != nil {
		return err
	}
	if lease == nil || lease.path != filepath.Join(m.root, "lock") {
		return ErrAttachmentBlocked
	}
	return lease.check()
}

func historyStageIdentity(s *stagedImport) error {
	if s == nil || s.identity == nil || s.parentIdentity == nil || filepath.Dir(s.root) != s.parent || filepath.Dir(s.repo) != s.root || filepath.Base(s.repo) != "repo" {
		return ErrAttachmentBlocked
	}
	if err := checkPath(s.root, false, false); err != nil {
		return err
	}
	parent, err := os.Lstat(s.parent)
	if err != nil {
		return err
	}
	if !parent.IsDir() || !os.SameFile(parent, s.parentIdentity) {
		return ErrAttachmentConsentChanged
	}
	st, err := os.Lstat(s.root)
	if err != nil {
		return err
	}
	if !os.SameFile(st, s.identity) || !st.IsDir() || guardOwned(st, 0700, false) != nil {
		return ErrAttachmentConsentChanged
	}
	return nil
}

// Each child is waited by guardBudget.gitRun before the trailing fence or any
// cleanup. No commands are ever addressed to the live private Git directory.
func historyGit(g *guardBudget, m *Manager, cap *privateHistoryCap, s *stagedImport, input []byte, args ...string) ([]byte, error) {
	if cap == nil || s == nil || s.cap != cap {
		return nil, ErrAttachmentBlocked
	}
	if err := historyStageIdentity(s); err != nil {
		return nil, err
	}
	if _, err := g.lstat(filepath.Join(m.root, "lock")); err == nil {
		return nil, ErrAttachmentBusy
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := recheckPrivateHistory(g, m, cap, nil); err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, ErrAttachmentBlocked
	}
	switch args[0] {
	case "init", "cat-file", "ls-tree", "rev-parse", "hash-object", "mktree", "commit-tree":
	default:
		return nil, ErrAttachmentBlocked
	}
	if err := historyCharge(g, len(input)); err != nil {
		return nil, err
	}
	base := []string{"-c", "core.bare=true", "-c", "core.precomposeunicode=false", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "user.name=Yggdrasil", "-c", "user.email=yggdrasil@localhost", "--git-dir=" + s.repo}
	out, err := g.gitRun(s.root, input, append(base, args...)...)
	return out, errors.Join(err, recheckPrivateHistory(g, m, cap, nil))
}

func historyInit(g *guardBudget, m *Manager, cap *privateHistoryCap, s *stagedImport) error {
	if _, err := historyGit(g, m, cap, s, nil, "init", "--bare", "--template=", "--object-format=sha1", "--initial-branch=main", s.repo); err != nil {
		return err
	}
	if err := historyRestrictScratch(g, s); err != nil {
		return err
	}
	// The alternate is owned scratch state, not live config. Git writes new
	// objects to its primary directory and only reads this approved alternate.
	if strings.ContainsAny(filepath.Join(cap.git, "objects"), "\r\n") {
		return ErrAttachmentBlocked
	}
	return os.WriteFile(filepath.Join(s.repo, "objects", "info", "alternates"), []byte(filepath.Join(cap.git, "objects")+"\n"), 0600)
}

func stageImportCheckpoint(g *guardBudget, m *Manager, cap *privateHistoryCap, s *stagedImport, path string, body []byte) error {
	if len(body) > privateHistoryMaxImportBytes {
		return ErrAttachmentLimit
	}
	if validPath(path) != nil || len(path) > guardPathBytes || cap == nil || s == nil || s.cap != cap || filepath.Dir(s.root) != m.root || s.ready {
		return ErrAttachmentBlocked
	}
	for _, p := range cap.config.Paths {
		if err := g.spend(1); err != nil {
			return err
		}
		a, b := strings.ToLower(norm.NFD.String(path)), strings.ToLower(norm.NFD.String(p))
		if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
			return ErrAttachmentBlocked
		}
	}
	if err := historyInit(g, m, cap, s); err != nil {
		return err
	}
	b, err := historyGit(g, m, cap, s, body, "hash-object", "-w", "--stdin", "--no-filters")
	if err != nil {
		return err
	}
	newBlob := strings.TrimSuffix(string(b), "\n")
	if !historyOID(newBlob) {
		return ErrAttachmentBlocked
	}
	tree, err := historyInsert(g, m, cap, s, cap.tree, strings.Split("files/"+path, "/"), newBlob)
	if err != nil {
		return err
	}
	args := []string{"commit-tree", tree}
	if cap.old != "" {
		args = append(args, "-p", cap.old)
	}
	b, err = historyGit(g, m, cap, s, []byte("Import checkpoint\n"), args...)
	if err != nil {
		return err
	}
	s.new = strings.TrimSuffix(string(b), "\n")
	if !historyOID(s.new) {
		return ErrAttachmentBlocked
	}
	if err = historyCollectObjects(g, s); err != nil {
		return err
	}
	if err = historyRestrictScratch(g, s); err != nil {
		return err
	}
	if err = recheckPrivateHistory(g, m, cap, nil); err != nil {
		return err
	}
	s.ready = true
	return nil
}

func historyRestrictScratch(g *guardBudget, s *stagedImport) error {
	if err := historyStageIdentity(s); err != nil {
		return err
	}
	var walk func(string) error
	walk = func(p string) error {
		st, err := g.lstat(p)
		if err != nil {
			return err
		}
		if !st.IsDir() && !st.Mode().IsRegular() {
			return ErrAttachmentBlocked
		}
		mode := os.FileMode(0600)
		if st.IsDir() {
			mode = 0700
		}
		if err := os.Chmod(p, mode); err != nil {
			return err
		}
		if st.IsDir() {
			entries, err := g.entries(p)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if err := walk(filepath.Join(p, e.Name())); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(s.root)
}

func historyInsert(g *guardBudget, m *Manager, cap *privateHistoryCap, s *stagedImport, t *historyTree, parts []string, blob string) (string, error) {
	if err := g.spend(1); err != nil {
		return "", err
	}
	if t == nil {
		t = &historyTree{children: map[string]*historyTree{}}
	}
	entries := append([]historyEntry(nil), t.entries...)
	found := -1
	for i, e := range entries {
		if err := g.spend(1); err != nil {
			return "", err
		}
		if strings.EqualFold(norm.NFD.String(e.name), norm.NFD.String(parts[0])) {
			if e.name != parts[0] {
				return "", ErrAttachmentBlocked
			}
			found = i
		}
	}
	e := historyEntry{"100644", "blob", blob, parts[0]}
	if len(parts) == 1 {
		if found >= 0 {
			return "", ErrAttachmentBlocked
		}
	} else {
		if found >= 0 && entries[found].typ != "tree" {
			return "", ErrAttachmentBlocked
		}
		id, err := historyInsert(g, m, cap, s, t.children[parts[0]], parts[1:], blob)
		if err != nil {
			return "", err
		}
		e.mode, e.typ, e.oid = "040000", "tree", id
	}
	if found >= 0 {
		entries[found] = e
	} else {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	var input bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&input, "%s %s %s\t%s%c", e.mode, e.typ, e.oid, e.name, byte(0))
	}
	b, err := historyGit(g, m, cap, s, input.Bytes(), "mktree", "-z")
	if err != nil {
		return "", err
	}
	id := strings.TrimSuffix(string(b), "\n")
	if !historyOID(id) {
		return "", ErrAttachmentBlocked
	}
	return id, nil
}

func historyCollectObjects(g *guardBudget, s *stagedImport) error {
	dir := filepath.Join(s.repo, "objects")
	entries, err := g.entries(dir)
	if err != nil {
		return err
	}
	for _, d := range entries {
		if d.Name() == "info" || d.Name() == "pack" {
			continue
		}
		if len(d.Name()) != 2 || !d.IsDir() {
			return ErrAttachmentBlocked
		}
		children, err := g.entries(filepath.Join(dir, d.Name()))
		if err != nil {
			return err
		}
		for _, f := range children {
			rel := "objects/" + d.Name() + "/" + f.Name()
			if !historyObjectPath(rel) {
				return ErrAttachmentBlocked
			}
			p := filepath.Join(s.repo, filepath.FromSlash(rel))
			st, err := g.lstat(p)
			if err != nil {
				return err
			}
			if !st.Mode().IsRegular() || !historyLinksOK(st, false) || st.Size() <= 0 || st.Size() > guardGitBytes {
				return ErrAttachmentBlocked
			}
			if err = os.Chmod(p, 0600); err != nil {
				return err
			}
			st, err = g.lstat(p)
			if err != nil {
				return err
			}
			if guardOwned(st, 0600, true) != nil {
				return ErrAttachmentBlocked
			}
			s.objects[rel] = historyEvidence{info: st}
		}
	}
	return nil
}
