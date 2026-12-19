package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"yggdrasil/internal/strictjson"
)

var (
	ErrAttachmentBlocked        = errors.New("attachment blocked")
	ErrAttachmentConsentChanged = errors.New("attachment consent changed")
	ErrAttachmentBusy           = errors.New("attachment store busy")
	ErrAttachmentLimit          = errors.New("attachment resource limit")
)

// AttachmentConsent is deliberately comparable and contains no names or values
// from the selected private configuration.
type AttachmentConsent struct {
	Version          int    `json:"version"`
	Initialized      bool   `json:"initialized"`
	ScopeDigest      string `json:"scope_digest"`
	CommonIdentity   string `json:"common_identity"`
	AncestorDigest   string `json:"ancestor_digest"`
	DataRootIdentity string `json:"data_root_identity,omitempty"`
	StoreIdentity    string `json:"store_identity,omitempty"`
	PrivateIdentity  string `json:"private_identity,omitempty"`
	FilesIdentity    string `json:"files_identity,omitempty"`
	GitIdentity      string `json:"git_identity,omitempty"`
	ConfigIdentity   string `json:"config_identity,omitempty"`
	ConfigDigest     string `json:"config_digest,omitempty"`
	MappingCount     int    `json:"mapping_count"`
}

type AttachmentResult struct {
	Outcome         string
	Changed         bool
	LinksCreated    int
	AlreadyAttached bool
	ReleaseHealthy  bool
}

type AttachmentSession struct {
	mu     sync.Mutex
	budget guardBudget
	cancel context.CancelFunc
	// Fault injection is private and per-session. Production callers cannot
	// install callbacks into a guard or influence its mutation fences.
	beforeMutation func(string)
	afterMutation  func(string)
	beforeRelease  func(string)
}

func NewAttachmentSession(ctx context.Context) *AttachmentSession {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	return &AttachmentSession{budget: guardBudget{ctx: ctx}, cancel: cancel}
}

func (s *AttachmentSession) Close() { s.cancel() }

func guardDigest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = io.WriteString(h, strconv.Itoa(len(p))+":"+p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ValidateConsentScope performs no filesystem or Git operations. Its paths must
// already be canonical, as recorded by the coordinator's source discovery.
func ValidateConsentScope(c AttachmentConsent, commonDir, dataRoot, commonIdentity string) error {
	if c.Version != 1 || !filepath.IsAbs(commonDir) || !filepath.IsAbs(dataRoot) || filepath.Clean(commonDir) != commonDir || filepath.Clean(dataRoot) != dataRoot || commonIdentity == "" || c.CommonIdentity != commonIdentity || c.ScopeDigest != guardDigest(commonDir, commonIdentity, dataRoot) {
		return ErrAttachmentConsentChanged
	}
	validID := func(value string) bool {
		return value != "" && len(value) <= 256 && utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	}
	validHash := func(value string) bool {
		if len(value) != 64 {
			return false
		}
		for _, r := range value {
			if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
				return false
			}
		}
		return true
	}
	if !validID(c.CommonIdentity) || !validHash(c.ScopeDigest) || !validHash(c.AncestorDigest) || c.MappingCount < 0 || c.MappingCount > 128 {
		return ErrAttachmentConsentChanged
	}
	if c.DataRootIdentity != "" && !validID(c.DataRootIdentity) {
		return ErrAttachmentConsentChanged
	}
	privateIDs := []string{c.StoreIdentity, c.PrivateIdentity, c.FilesIdentity, c.GitIdentity, c.ConfigIdentity}
	for _, id := range privateIDs {
		if c.Initialized && !validID(id) || !c.Initialized && id != "" {
			return ErrAttachmentConsentChanged
		}
	}
	if c.Initialized && (!validID(c.DataRootIdentity) || !validHash(c.ConfigDigest)) || !c.Initialized && (c.ConfigDigest != "" || c.MappingCount != 0) {
		return ErrAttachmentConsentChanged
	}
	return nil
}

func (s *AttachmentSession) Capture(source, dataRoot string) (AttachmentConsent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.budget.manager(source, dataRoot)
	if err != nil {
		return AttachmentConsent{}, attachmentError(err)
	}
	c, _, err := s.budget.inspect(m)
	if err != nil {
		return AttachmentConsent{}, attachmentError(err)
	}
	return c, nil
}

func (s *AttachmentSession) Validate(source, dataRoot string, expected AttachmentConsent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.budget.manager(source, dataRoot)
	if err == nil {
		actual, _, captureErr := s.budget.inspectScope(m, true, false)
		err = captureErr
		if err == nil && actual != expected {
			err = ErrAttachmentConsentChanged
		}
	}
	return attachmentError(err)
}

func (s *AttachmentSession) validate(m *Manager, expected AttachmentConsent) (configuration, error) {
	actual, c, err := s.budget.inspect(m)
	if err != nil {
		return c, err
	}
	if actual != expected {
		return c, ErrAttachmentConsentChanged
	}
	return c, nil
}

func CaptureAttachmentConsent(ctx context.Context, source, dataRoot string) (AttachmentConsent, error) {
	s := NewAttachmentSession(ctx)
	defer s.Close()
	return s.Capture(source, dataRoot)
}
func ValidateAttachmentConsent(ctx context.Context, source, dataRoot string, c AttachmentConsent) error {
	s := NewAttachmentSession(ctx)
	defer s.Close()
	return s.Validate(source, dataRoot, c)
}
func AttachApproved(ctx context.Context, target, dataRoot string, c AttachmentConsent) (AttachmentResult, error) {
	s := NewAttachmentSession(ctx)
	defer s.Close()
	return s.Attach(target, dataRoot, c)
}

func (g *guardBudget) identity(p string, private bool) (string, error) {
	if err := g.checkPath(p, false, false); err != nil {
		return "", err
	}
	st, err := g.lstat(p)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", ErrAttachmentBlocked
	}
	if private {
		if err = guardOwned(st, 0700, false); err != nil {
			return "", err
		}
	}
	return guardIdentity(st)
}

// read captures identity from the open descriptor, bounds acquisition before
// decode, and checks the pathname still designates that descriptor afterwards.
func (g *guardBudget) read(p string, max int, private bool) ([]byte, string, error) {
	if err := g.checkPath(p, false, false); err != nil {
		return nil, "", err
	}
	f, err := guardOpen(p)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !st.Mode().IsRegular() {
		return nil, "", ErrAttachmentBlocked
	}
	if private {
		if err = guardOwned(st, 0600, true); err != nil {
			return nil, "", err
		}
	}
	if st.Size() > int64(max) {
		return nil, "", ErrAttachmentLimit
	}
	if err = g.spend(1); err != nil {
		return nil, "", err
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, "", err
	}
	if len(b) > max {
		return nil, "", ErrAttachmentLimit
	}
	after, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	path, err := g.lstat(p)
	if err != nil {
		return nil, "", err
	}
	if !os.SameFile(st, path) || !os.SameFile(st, after) || st.Size() != after.Size() || st.ModTime() != after.ModTime() || path.Mode() != st.Mode() || path.Size() != st.Size() || !path.ModTime().Equal(st.ModTime()) || int64(len(b)) != st.Size() {
		return nil, "", ErrAttachmentConsentChanged
	}
	id, err := guardIdentity(st)
	return b, id, err
}

// Discovery does not ask core.worktree/core.bare to identify the physical
// selected tree. It discovers its marker first, then pins every Git probe.
func (g *guardBudget) manager(source, dataRoot string) (*Manager, error) {
	if err := guardPlatform(); err != nil {
		return nil, err
	}
	w, err := g.canonical(source)
	if err != nil {
		return nil, err
	}
	if err = g.checkPath(w, false, false); err != nil {
		return nil, err
	}
	var admin string
	for {
		p := filepath.Join(w, ".git")
		st, e := g.lstat(p)
		if e == nil {
			if st.IsDir() {
				admin = p
			} else {
				var b []byte
				b, _, e = g.read(p, guardPathBytes, false)
				if e == nil {
					line := strings.TrimSuffix(string(b), "\n")
					if !strings.HasPrefix(line, "gitdir: ") || strings.ContainsAny(line, "\r\n\x00") {
						return nil, ErrAttachmentBlocked
					}
					admin = strings.TrimPrefix(line, "gitdir: ")
					if !filepath.IsAbs(admin) {
						admin = filepath.Join(w, admin)
					}
				}
			}
			if e != nil {
				return nil, e
			}
			break
		}
		if !os.IsNotExist(e) {
			return nil, e
		}
		parent := filepath.Dir(w)
		if parent == w {
			return nil, ErrAttachmentBlocked
		}
		w = parent
	}
	admin, err = g.canonical(admin)
	if err != nil {
		return nil, err
	}
	if _, err := g.identity(admin, false); err != nil {
		return nil, err
	}
	d, err := g.canonical(dataRoot)
	if err != nil {
		return nil, err
	}
	m := &Manager{worktree: w, dataRoot: d, guard: g, guardAdmin: admin}
	b, err := m.sourceGit("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	m.common, err = g.canonical(strings.TrimSuffix(string(b), "\n"))
	if err != nil {
		return nil, err
	}
	if admin != m.common {
		if !within(admin, filepath.Join(m.common, "worktrees")) {
			return nil, ErrAttachmentBlocked
		}
	}
	m.guardSourceIdentity, err = g.sourceIdentity(m)
	if err != nil {
		return nil, err
	}
	if overlaps(d, m.common) {
		return nil, ErrAttachmentBlocked
	}
	b, err = m.sourceGit("worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	selectedRegistered := false
	mainPath := ""
	for len(b) > 0 {
		field, rest, _ := bytes.Cut(b, []byte{0})
		b = rest
		if err := g.spend(1); err != nil {
			return nil, err
		}
		if !bytes.HasPrefix(field, []byte("worktree ")) {
			continue
		}
		p, err := g.canonical(string(field[len("worktree "):]))
		if err != nil {
			return nil, err
		}
		if mainPath == "" {
			mainPath = p
		}
		if p == w {
			selectedRegistered = true
		}
		if overlaps(d, p) {
			return nil, ErrAttachmentBlocked
		}
	}
	if !selectedRegistered || admin == m.common && mainPath != w {
		return nil, ErrAttachmentBlocked
	}
	id := sha256.Sum256([]byte(m.common))
	m.root = filepath.Join(d, hex.EncodeToString(id[:]))
	return m, nil
}

func (g *guardBudget) markers(m *Manager) error {
	if g.allowManaged != nil {
		actual, err := g.inspectManaged(m)
		if err != nil {
			return err
		}
		if actual != *g.allowManaged {
			return ErrAttachmentConsentChanged
		}
		return nil
	}
	// These two markers cover the current managed auto-attach installer only.
	// This does not classify arbitrary/copied user hooks or establish a sandbox.
	for _, name := range []string{".ygg-post-checkout.json", "post-checkout.ygg-original"} {
		p := filepath.Join(m.common, "hooks", name)
		if err := g.checkPath(p, true, false); err != nil {
			return err
		}
		if _, err := g.lstat(p); !os.IsNotExist(err) {
			return ErrAttachmentBlocked
		}
	}
	return nil
}

func (g *guardBudget) inspect(m *Manager) (AttachmentConsent, configuration, error) {
	return g.inspectSnapshot(m, true)
}

// sourceIdentity can be refreshed while holding a private-store lease: it
// verifies the selected physical tree, marker, admin and backlink without Git.
func (g *guardBudget) sourceIdentity(m *Manager) (string, error) {
	wID, err := g.identity(m.worktree, false)
	if err != nil {
		return "", err
	}
	adminID, err := g.identity(m.guardAdmin, false)
	if err != nil {
		return "", err
	}
	marker := filepath.Join(m.worktree, ".git")
	st, err := g.lstat(marker)
	if err != nil {
		return "", err
	}
	var markerID, markerHash string
	if st.IsDir() {
		markerID, err = guardIdentity(st)
	} else {
		var b []byte
		b, markerID, err = g.read(marker, guardPathBytes, false)
		markerHash = guardDigest(string(b))
	}
	if err != nil {
		return "", err
	}
	commonMarker := filepath.Join(m.guardAdmin, "commondir")
	var commonSeal, backSeal string
	if m.guardAdmin == m.common {
		if _, err := g.lstat(commonMarker); !os.IsNotExist(err) {
			return "", ErrAttachmentBlocked
		}
	} else {
		b, id, err := g.read(commonMarker, guardPathBytes, false)
		if err != nil {
			return "", err
		}
		p := strings.TrimSuffix(string(b), "\n")
		if !filepath.IsAbs(p) {
			p = filepath.Join(m.guardAdmin, p)
		}
		p, err = g.canonical(p)
		if err != nil {
			return "", err
		}
		if p != m.common {
			return "", ErrAttachmentConsentChanged
		}
		commonSeal = guardDigest(id, string(b))
		b, id, err = g.read(filepath.Join(m.guardAdmin, "gitdir"), guardPathBytes, false)
		if err != nil {
			return "", err
		}
		if strings.TrimSuffix(string(b), "\n") != marker {
			return "", ErrAttachmentConsentChanged
		}
		backSeal = guardDigest(id, string(b))
	}
	return guardDigest(wID, adminID, markerID, markerHash, commonSeal, backSeal), nil
}

func (g *guardBudget) inspectSnapshot(m *Manager, observeUnlocked bool) (AttachmentConsent, configuration, error) {
	return g.inspectScope(m, observeUnlocked, true)
}

// Rechecking an already captured consent needs exact control identities/config,
// not another traversal of every history object and mutable private-data subtree.
// Full structural validation still runs for capture and attachment planning; the
// current target/canonical nodes are checked again at mutation boundaries.
func (g *guardBudget) inspectScope(m *Manager, observeUnlocked, deep bool) (AttachmentConsent, configuration, error) {
	var c configuration
	a := AttachmentConsent{Version: 1}
	if err := g.spend(0); err != nil {
		return a, c, err
	}
	id, err := g.identity(m.common, false)
	if err != nil {
		return a, c, err
	}
	a.CommonIdentity = id
	a.ScopeDigest = guardDigest(m.common, id, m.dataRoot)
	if err = g.markers(m); err != nil {
		return a, c, err
	}
	var ancestors []string
	// Missing tails contribute their names; existing ancestors contribute actual
	// identities. Permission errors and dangling links are never absence.
	if err = g.checkPath(m.dataRoot, true, false); err != nil {
		return a, c, err
	}
	for p := m.dataRoot; ; p = filepath.Dir(p) {
		st, e := g.lstat(p)
		if e == nil {
			if !st.IsDir() {
				return a, c, ErrAttachmentBlocked
			}
			i, e := guardIdentity(st)
			if e != nil {
				return a, c, e
			}
			ancestors = append(ancestors, p, i)
			if p == m.dataRoot {
				a.DataRootIdentity = i
			}
		} else if os.IsNotExist(e) {
			ancestors = append(ancestors, p, "absent")
		} else {
			return a, c, e
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	a.AncestorDigest = guardDigest(ancestors...)
	if err = g.checkPath(m.root, true, false); err != nil {
		return a, c, err
	}
	if _, err = g.lstat(m.root); os.IsNotExist(err) {
		return a, c, nil
	} else if err != nil {
		return a, c, err
	}
	for _, pair := range []struct {
		p  string
		id *string
	}{
		{m.root, &a.StoreIdentity}, {m.private(), &a.PrivateIdentity},
		{filepath.Join(m.private(), "files"), &a.FilesIdentity}, {filepath.Join(m.private(), ".git"), &a.GitIdentity},
	} {
		*pair.id, err = g.identity(pair.p, true)
		if err != nil {
			return a, c, err
		}
	}
	if err := distinctAttachmentRepositories(a.CommonIdentity, a.GitIdentity); err != nil {
		return a, c, err
	}
	if observeUnlocked {
		lock, lockErr := g.lstat(filepath.Join(m.root, "lock"))
		if lockErr == nil {
			if !lock.Mode().IsRegular() || guardOwned(lock, 0600, true) != nil {
				return a, c, ErrAttachmentBlocked
			}
			return a, c, ErrAttachmentBusy
		}
		if !os.IsNotExist(lockErr) {
			return a, c, lockErr
		}
	}
	b, configID, err := g.read(filepath.Join(m.root, "config.json"), guardConfigBytes, true)
	if err != nil {
		return a, c, err
	}
	a.ConfigIdentity, a.ConfigDigest = configID, guardDigest(string(b))
	c, err = g.decodeScope(m, b, deep)
	if err != nil {
		return a, c, err
	}
	for _, name := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates"} {
		p := filepath.Join(m.private(), ".git", filepath.FromSlash(name))
		if err = g.checkPath(p, true, false); err != nil {
			return a, c, err
		}
		if _, err = g.lstat(p); !os.IsNotExist(err) {
			return a, c, ErrAttachmentBlocked
		}
	}
	if deep {
		if err = g.walk(filepath.Join(m.private(), ".git"), "directory", true); err != nil {
			return a, c, err
		}
	}
	// Attachment does not execute private-repository Git. Even rev-parse setup
	// would load arbitrary config includes outside the bounded metadata snapshot.
	// Qualify only the self-contained structure needed here, without following
	// history/config includes or reading mapped bodies.
	for _, dir := range []string{"objects", "refs"} {
		if _, err := g.identity(filepath.Join(m.private(), ".git", dir), true); err != nil {
			return a, c, err
		}
	}
	head, _, err := g.read(filepath.Join(m.private(), ".git", "HEAD"), 1024, true)
	if err != nil {
		return a, c, err
	}
	line := strings.TrimSuffix(string(head), "\n")
	if strings.HasPrefix(line, "ref: ") {
		ref := strings.TrimPrefix(line, "ref: ")
		if !strings.HasPrefix(ref, "refs/") || validPath(ref) != nil || strings.ContainsAny(ref, " \t\r\n") {
			return a, c, ErrAttachmentBlocked
		}
	} else if !attachmentOID(line) {
		return a, c, ErrAttachmentBlocked
	}
	a.Initialized, a.MappingCount = true, len(c.Paths)
	return a, c, nil
}

func distinctAttachmentRepositories(common, private string) error {
	if common == "" || private == "" || common == private {
		return ErrAttachmentBlocked
	}
	return nil
}

func attachmentOID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func (g *guardBudget) decode(m *Manager, b []byte) (configuration, error) {
	return g.decodeScope(m, b, true)
}

func (g *guardBudget) decodeScope(m *Manager, b []byte, deep bool) (configuration, error) {
	var c configuration
	if err := strictjson.Decode(b, &c); err != nil {
		return c, ErrAttachmentBlocked
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return c, ErrAttachmentBlocked
	}
	if fields["version"] == nil || fields["source_common_dir"] == nil || c.CommonDir != m.common {
		return c, ErrAttachmentBlocked
	}
	switch c.Version {
	case 1:
		if fields["managed_paths"] == nil || fields["mappings"] != nil {
			return c, ErrAttachmentBlocked
		}
	case 2:
		if fields["mappings"] == nil || fields["managed_paths"] != nil {
			return c, ErrAttachmentBlocked
		}
		if len(c.Mappings) > 128 {
			return c, ErrAttachmentLimit
		}
		for _, entry := range c.Mappings {
			if entry.Path == "" || entry.Kind != "file" && entry.Kind != "directory" {
				return c, ErrAttachmentBlocked
			}
			c.Paths = append(c.Paths, entry.Path)
		}
	default:
		return c, ErrAttachmentBlocked
	}
	if len(c.Paths) > 128 {
		return c, ErrAttachmentLimit
	}
	for i, p := range c.Paths {
		if err := g.spend(1); err != nil {
			return c, err
		}
		if len(p) > guardPathBytes {
			return c, ErrAttachmentLimit
		}
		if err := validPath(p); err != nil {
			return c, err
		}
		for _, previous := range c.Paths[:i] {
			if previous == p {
				return c, ErrAttachmentBlocked
			}
		}
		if !deep {
			continue
		}
		if err := m.validatedNode(m.central(p), c.kind(p)); err != nil {
			return c, err
		}
		for _, q := range c.Paths[:i] {
			related, err := m.relatedPaths(filepath.Join(m.private(), "files"), p, q)
			if err != nil {
				return c, err
			}
			if related {
				return c, ErrAttachmentBlocked
			}
		}
	}
	return c, nil
}
