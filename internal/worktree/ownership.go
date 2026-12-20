package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const ownerLockName = "yggdrasil-worktree.lock"
const ownerPinName = "yggdrasil-worktree-owner.v1.json"

// Namespace is an immutable, physically fenced namespace, not a live inventory.
type Namespace struct {
	Version            int    `json:"version"`
	ID                 string `json:"namespace_id"`
	RepoID             string `json:"repo_id"`
	CommonDir          string `json:"common_dir"`
	CommonIdentity     string `json:"common_identity"`
	Root               string `json:"root"`
	RootIdentity       string `json:"root_identity"`
	OperationsIdentity string `json:"operations_identity"`
}

// Owner serializes cooperative writers across all state-root selections. A
// poisoned owner deliberately leaves its verified lock for operator recovery.
type Owner struct {
	mu              sync.Mutex
	ns              Namespace
	repo            Repository
	roots           Engine
	epoch           string
	lock            StateFile
	manifest        StateFile
	pin             StateFile
	ancestors       map[string]string
	removalPermit   *removalAbsencePermit
	closed          bool
	poisoned        bool
	hooks           secureIOHooks
	lastPublication StateFile
}

func (o *Owner) Namespace() Namespace   { return o.ns }
func (o *Owner) Repository() Repository { return o.repo }
func (o *Owner) Epoch() string          { return o.epoch }

func ownerScope(ctx context.Context, e Engine, source string) (Engine, Snapshot, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return e, Snapshot{}, nil, ErrStateBlocked
	}
	e, err := e.normalizedRoots()
	if err != nil {
		return e, Snapshot{}, nil, ErrStateBlocked
	}
	s, err := Discover(ctx, source)
	if err != nil {
		return e, Snapshot{}, nil, ErrStateBlocked
	}
	paths := []string{e.StateRoot, filepath.Join(e.StateRoot, s.Repository.ID), e.DataRoot, s.Repository.CommonDir}
	for _, root := range []string{e.StateRoot, e.DataRoot} {
		if overlapsPath(root, s.Repository.CommonDir) {
			return e, s, nil, ErrStateBlocked
		}
		for _, c := range s.Checkouts {
			if overlapsPath(root, c.Path) {
				return e, s, nil, ErrStateBlocked
			}
		}
	}
	for _, c := range s.Checkouts {
		paths = append(paths, c.Path)
	}
	ancestors, err := captureAncestors(paths...)
	return e, s, ancestors, err
}

// These fences detect cooperative replacement. Path-based standard-library I/O
// and final-component O_NOFOLLOW do not defend against hostile ancestor races.
func captureAncestors(paths ...string) (map[string]string, error) {
	result := map[string]string{}
	for _, p := range paths {
		for {
			if _, ok := result[p]; ok {
				break
			}
			st, err := os.Lstat(p)
			if err == nil {
				if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
					return nil, ErrStateBlocked
				}
				id, err := secureIdentity(st)
				if err != nil {
					return nil, ErrStateBlocked
				}
				result[p] = id
			} else if !os.IsNotExist(err) {
				return nil, ErrStateBlocked
			}
			parent := filepath.Dir(p)
			if parent == p {
				break
			}
			p = parent
		}
	}
	return result, nil
}

func validateAncestors(ancestors map[string]string) error {
	for p, id := range ancestors {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return ErrStateBlocked
		}
		actual, err := secureIdentity(st)
		if err != nil || actual != id {
			return ErrStateBlocked
		}
	}
	return nil
}

func namespaceScope(ns Namespace) error {
	if ns.Version != 1 || !uuidPattern.MatchString(ns.ID) || !validPathInput(ns.Root) || !validPathInput(ns.CommonDir) ||
		ns.RepoID != digestRepositoryPath(ns.CommonDir) || filepath.Base(ns.Root) != ns.RepoID || overlapsPath(ns.Root, ns.CommonDir) {
		return ErrStateBlocked
	}
	for _, p := range []string{ns.Root, ns.CommonDir} {
		canonical, err := CanonicalPath(p)
		if err != nil || canonical != p {
			return ErrStateBlocked
		}
	}
	common, err := os.Lstat(ns.CommonDir)
	if err != nil || !common.IsDir() {
		return ErrStateBlocked
	}
	id, err := secureIdentity(common)
	if err != nil || id != ns.CommonIdentity {
		return ErrStateBlocked
	}
	for _, entry := range []struct{ path, id string }{{ns.Root, ns.RootIdentity}, {filepath.Join(ns.Root, "operations"), ns.OperationsIdentity}} {
		id, err := privateDirectory(entry.path)
		if err != nil || id != entry.id {
			return ErrStateBlocked
		}
	}
	return nil
}

// A seed is a deliberate preferences-only area, never an empty directory or
// partial namespace. Preference semantics belong to placement, not ownership.
func validateNamespaceContents(root string, seed bool) error {
	ancestors, err := captureAncestors(root)
	if err != nil {
		return ErrStateBlocked
	}
	stateID, err := privateDirectory(filepath.Dir(root))
	if err != nil {
		return ErrStateBlocked
	}
	rootID, err := privateDirectory(root)
	if err != nil {
		return ErrStateBlocked
	}
	f, err := secureOpen(root, true)
	if err != nil {
		return ErrStateBlocked
	}
	info, statErr := f.Stat()
	entries, readErr := f.ReadDir(5)
	closeErr := f.Close()
	if statErr != nil || !secureMetadata(info, true) || readErr != nil && readErr != io.EOF || closeErr != nil {
		return ErrStateBlocked
	}
	if id, err := secureIdentity(info); err != nil || id != rootID {
		return ErrStateBlocked
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		switch entry.Name() {
		case "preferences.json":
			if _, err := readPrivateFile(filepath.Join(root, entry.Name()), maxPlacementPreferencesBytes); err != nil {
				return ErrStateBlocked
			}
		case "ui-preferences.json":
			if seed {
				return ErrStateBlocked
			}
			if _, err := readPrivateFile(filepath.Join(root, entry.Name()), MaxUIPreferencesBytes); err != nil {
				return ErrStateBlocked
			}
		case "namespace.json", "operations":
			if seed {
				return ErrStateBlocked
			}
		default:
			return ErrStateBlocked
		}
		seen[entry.Name()] = true
	}
	if seed && (len(entries) != 1 || !seen["preferences.json"]) || !seed && (len(entries) < 2 || len(entries) > 4 || !seen["namespace.json"] || !seen["operations"]) {
		return ErrStateBlocked
	}
	if id, err := privateDirectory(root); err != nil || id != rootID {
		return ErrStateBlocked
	}
	if id, err := privateDirectory(filepath.Dir(root)); err != nil || id != stateID || validateAncestors(ancestors) != nil {
		return ErrStateBlocked
	}
	return nil
}

func loadNamespace(e Engine, repo Repository) (Namespace, StateFile, StateFile, error) {
	var ns Namespace
	root := filepath.Join(e.StateRoot, repo.ID)
	_, rootErr := os.Lstat(root)
	_, pinErr := os.Lstat(filepath.Join(repo.CommonDir, ownerPinName))
	if os.IsNotExist(rootErr) && os.IsNotExist(pinErr) {
		return ns, StateFile{}, StateFile{}, ErrNamespaceAbsent
	}
	if rootErr == nil && os.IsNotExist(pinErr) && validateNamespaceContents(root, true) == nil {
		return ns, StateFile{}, StateFile{}, ErrNamespaceAbsent
	}
	if rootErr != nil || pinErr != nil {
		return ns, StateFile{}, StateFile{}, ErrStateBlocked
	}
	if _, err := privateDirectory(root); err != nil {
		return ns, StateFile{}, StateFile{}, ErrStateBlocked
	}
	manifest, err := readPrivateFile(filepath.Join(root, "namespace.json"), MaxReceiptBytes)
	if err != nil {
		return ns, StateFile{}, StateFile{}, ErrStateBlocked
	}
	pin, err := readPrivateFile(filepath.Join(repo.CommonDir, ownerPinName), MaxReceiptBytes)
	if err != nil || !bytes.Equal(manifest.Data, pin.Data) || strictJSON(manifest.Data, &ns) != nil || ns.Root != root || ns.CommonDir != repo.CommonDir || ns.RepoID != repo.ID || namespaceScope(ns) != nil {
		return Namespace{}, StateFile{}, StateFile{}, ErrStateBlocked
	}
	if validateNamespaceContents(root, false) != nil {
		return Namespace{}, StateFile{}, StateFile{}, ErrStateBlocked
	}
	return ns, manifest, pin, nil
}

func observedLock(common string) (StateFile, error) {
	file, err := readPrivateFile(filepath.Join(common, ownerLockName), 37)
	if err == ErrOperationNotFound {
		return StateFile{}, nil
	}
	if err != nil || len(file.Data) != 37 || file.Data[36] != '\n' || !uuidPattern.Match(file.Data[:36]) {
		return StateFile{}, ErrStateBlocked
	}
	return file, nil
}

// ObserveNamespace never creates a lock or state. Two fences qualify only this
// immutable namespace observation; they do not make Git/receipt inventory atomic.
func ObserveNamespace(ctx context.Context, e Engine, source string) (Namespace, error) {
	e, s, ancestors, err := ownerScope(ctx, e, source)
	if err != nil {
		return Namespace{}, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		lock, err := observedLock(s.Repository.CommonDir)
		if err != nil {
			return Namespace{}, err
		}
		if lock.Identity != "" {
			return Namespace{}, ErrOperationBusy
		}
		ns, manifest, pin, firstErr := loadNamespace(e, s.Repository)
		if validateAncestors(ancestors) != nil || ctx.Err() != nil {
			return Namespace{}, ErrStateBlocked
		}
		lock, err = observedLock(s.Repository.CommonDir)
		if err != nil {
			return Namespace{}, err
		}
		if lock.Identity != "" {
			return Namespace{}, ErrOperationBusy
		}
		next, nextManifest, nextPin, nextErr := loadNamespace(e, s.Repository)
		if validateAncestors(ancestors) != nil {
			return Namespace{}, ErrStateBlocked
		}
		lock, err = observedLock(s.Repository.CommonDir)
		if err != nil {
			return Namespace{}, err
		}
		if lock.Identity != "" {
			return Namespace{}, ErrOperationBusy
		}
		if firstErr == ErrNamespaceAbsent && nextErr == ErrNamespaceAbsent {
			return Namespace{}, ErrNamespaceAbsent
		}
		if firstErr != nil || nextErr != nil {
			return Namespace{}, ErrStateBlocked
		}
		if ns == next && sameStateFile(manifest, nextManifest) && sameStateFile(pin, nextPin) {
			return ns, nil
		}
	}
	return Namespace{}, ErrStateBlocked
}

func AcquireOwner(ctx context.Context, e Engine, source string, create bool) (*Owner, error) {
	return acquireOwnerWithHooks(ctx, e, source, create, secureIOHooks{})
}

// Per-acquisition fault seams are private and never selected by a request.
func acquireOwnerWithHooks(ctx context.Context, e Engine, source string, create bool, hooks secureIOHooks) (*Owner, error) {
	return acquireOwnerGuarded(ctx, e, source, create, hooks, nil)
}

// The internal create coordinator validates new admission under the common fence
// before namespace initialization. The callback is code, never request data; it
// must be read-only. A stale race can briefly write the coordination lock, but
// never a namespace, registry, receipt or Git effect.
func acquireOwnerGuarded(ctx context.Context, e Engine, source string, create bool, hooks secureIOHooks, preflight func(Engine, Snapshot, Namespace) error) (*Owner, error) {
	e, s, ancestors, err := ownerScope(ctx, e, source)
	if err != nil {
		return nil, err
	}
	lock, err := observedLock(s.Repository.CommonDir)
	if err != nil {
		return nil, err
	}
	if lock.Identity != "" {
		return nil, ErrOperationBusy
	}
	ns, manifest, pin, err := loadNamespace(e, s.Repository)
	if err != nil && (err != ErrNamespaceAbsent || !create) {
		return nil, err
	}
	absent := err == ErrNamespaceAbsent
	if validateAncestors(ancestors) != nil {
		return nil, ErrStateBlocked
	}
	epoch, err := NewOperationID()
	if err != nil {
		return nil, ErrStateBlocked
	}
	o := &Owner{repo: s.Repository, roots: e, ns: ns, epoch: epoch, manifest: manifest, pin: pin, ancestors: ancestors, hooks: hooks}
	p := filepath.Join(o.repo.CommonDir, ownerLockName)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			existing, err := observedLock(o.repo.CommonDir)
			if err == nil && existing.Identity != "" {
				return nil, ErrOperationBusy
			}
		}
		return nil, ErrStateBlocked
	}
	// Any failure from this point leaves the fence in place. No partial init is
	// silently repaired or adopted by another state-root selection.
	data := []byte(epoch + "\n")
	lockInfo, statErr := f.Stat()
	n, writeErr := f.Write(data)
	syncErr := o.syncFile(f)
	closeErr := f.Close()
	if statErr != nil || writeErr != nil || n != len(data) || syncErr != nil || closeErr != nil {
		return nil, ErrStateBlocked
	}
	o.lock, err = readPrivateFile(p, 37)
	lockID, identityErr := secureIdentity(lockInfo)
	if err != nil || identityErr != nil || o.lock.Identity != lockID || !bytes.Equal(o.lock.Data, data) || o.syncDir(o.repo.CommonDir) != nil || validateAncestors(ancestors) != nil {
		return nil, ErrStateBlocked
	}
	if absent {
		// Recheck absence or the exact preferences-only seed under the common fence.
		if _, _, _, err := loadNamespace(e, o.repo); err != ErrNamespaceAbsent {
			_ = o.releaseLock()
			return nil, ErrStateBlocked
		}
	} else {
		current, m, p, err := loadNamespace(e, o.repo)
		if err != nil || current != ns || !sameStateFile(m, manifest) || !sameStateFile(p, pin) {
			_ = o.releaseLock()
			return nil, ErrStateBlocked
		}
	}
	if preflight != nil {
		fresh, err := Discover(ctx, source)
		if err != nil || ctx.Err() != nil || fresh.Repository != o.repo || validateAncestors(o.ancestors) != nil {
			_ = o.releaseLock()
			o.closed = true
			return nil, ErrStateBlocked
		}
		if err := preflight(e, fresh, ns); err != nil {
			if o.releaseLock() != nil {
				return nil, ErrStateBlocked
			}
			o.closed = true
			return nil, err
		}
	}
	if ctx.Err() != nil {
		_ = o.releaseLock()
		o.closed = true
		return nil, ErrStateBlocked
	}
	if absent {
		if err := o.initialize(e); err != nil {
			o.poisoned = true
			return nil, ErrStateBlocked
		}
	}
	if o.validate() != nil {
		o.poisoned = true
		return nil, ErrStateBlocked
	}
	return o, nil
}

func (o *Owner) syncFile(f *os.File) error {
	if o.hooks.fileSync != nil {
		return o.hooks.fileSync(f)
	}
	return f.Sync()
}
func (o *Owner) syncDir(path string) error {
	if o.hooks.dirSync != nil {
		return o.hooks.dirSync(path)
	}
	return syncDirectory(path)
}

func (o *Owner) initialize(e Engine) error {
	if _, _, _, err := loadNamespace(e, o.repo); err != ErrNamespaceAbsent {
		return ErrStateBlocked
	}
	if err := os.MkdirAll(e.StateRoot, 0700); err != nil {
		return ErrStateBlocked
	}
	if validateAncestors(o.ancestors) != nil {
		return ErrStateBlocked
	}
	root := filepath.Join(e.StateRoot, o.repo.ID)
	if seedID, existed := o.ancestors[root]; existed {
		if id, err := privateDirectory(root); err != nil || id != seedID || validateNamespaceContents(root, true) != nil {
			return ErrStateBlocked
		}
	} else if os.Mkdir(root, 0700) != nil {
		return ErrStateBlocked
	}
	if os.Mkdir(filepath.Join(root, "operations"), 0700) != nil {
		return ErrStateBlocked
	}
	id, err := NewOperationID()
	if err != nil {
		return ErrStateBlocked
	}
	commonID, err := PathIdentity(o.repo.CommonDir)
	if err != nil {
		return ErrStateBlocked
	}
	rootID, err := privateDirectory(root)
	if err != nil {
		return err
	}
	opsID, err := privateDirectory(filepath.Join(root, "operations"))
	if err != nil {
		return err
	}
	o.ns = Namespace{1, id, o.repo.ID, o.repo.CommonDir, commonID, root, rootID, opsID}
	if o.hooks.initializing != nil {
		o.hooks.initializing(o.ns)
	}
	data, err := json.Marshal(o.ns)
	if err != nil {
		return ErrStateBlocked
	}
	data = append(data, '\n')
	for _, p := range []string{filepath.Join(root, "namespace.json"), filepath.Join(o.repo.CommonDir, ownerPinName)} {
		if writeExclusivePrivateWithSync(p, data, o.syncFile) != nil {
			return ErrStateBlocked
		}
	}
	// Include every newly created parent in the durability chain, not just leafs.
	for p := filepath.Join(root, "operations"); ; p = filepath.Dir(p) {
		if o.syncDir(p) != nil {
			return ErrStateBlocked
		}
		if _, existed := o.ancestors[p]; existed {
			break
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	if o.syncDir(o.repo.CommonDir) != nil {
		return ErrStateBlocked
	}
	if validateAncestors(o.ancestors) != nil {
		return ErrStateBlocked
	}
	additional, err := captureAncestors(e.StateRoot, e.DataRoot, o.repo.CommonDir, o.repo.SourceDir)
	if err != nil {
		return err
	}
	for p, id := range additional {
		o.ancestors[p] = id
	}
	loaded, m, p, err := loadNamespace(e, o.repo)
	if err != nil || loaded != o.ns {
		return ErrStateBlocked
	}
	o.manifest, o.pin = m, p
	return nil
}

func (o *Owner) validate() error {
	if o.closed || o.poisoned || o.validateOwnedAncestors() != nil || namespaceScope(o.ns) != nil {
		return ErrStateBlocked
	}
	lock, err := observedLock(o.repo.CommonDir)
	if err != nil || !sameStateFile(lock, o.lock) {
		return ErrStateBlocked
	}
	e := Engine{StateRoot: filepath.Dir(o.ns.Root)}
	ns, m, p, err := loadNamespace(e, o.repo)
	if err != nil || ns != o.ns || !sameStateFile(m, o.manifest) || !sameStateFile(p, o.pin) {
		return ErrStateBlocked
	}
	return nil
}

func (o *Owner) withOwner(fn func() error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.validate() != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	err := fn()
	if o.validate() != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	return err
}

func (o *Owner) releaseLock() error {
	if o.validateOwnedAncestors() != nil {
		return ErrStateBlocked
	}
	current, err := observedLock(o.repo.CommonDir)
	if err != nil || !sameStateFile(current, o.lock) {
		return ErrStateBlocked
	}
	// Unlock is not a durable state publication. Do not perform a fallible sync
	// after removing the only fence: crash resurrection of a stale lock is safe
	// (and deliberately requires operator recovery), unlike dropping a poisoned
	// writer's fence after an uncertain receipt publication.
	remove := os.Remove
	if o.hooks.unlock != nil {
		remove = o.hooks.unlock
	}
	if remove(filepath.Join(o.repo.CommonDir, ownerLockName)) != nil {
		return ErrStateBlocked
	}
	return nil
}

func (o *Owner) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		if o.poisoned {
			return ErrStateBlocked
		}
		return nil
	}
	err := o.validate()
	o.closed = true
	if err != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	if err := o.releaseLock(); err != nil {
		o.poisoned = true
		return ErrStateBlocked
	}
	return nil
}
