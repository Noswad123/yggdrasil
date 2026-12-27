//go:build linux || (darwin && arm64)

package start

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/worktree"
)

type rootHeldDirectory struct {
	file     *os.File
	identity RootDirectoryIdentity
}

// Per-handle dependencies are private deterministic fault seams, never profile
// options or a production-selectable backend.
type rootCreationOps struct {
	mkdir func(int, string, uint32) error
	open  func(int, string) (int, error)
	sync  func(*os.File) error
	close func(*os.File) error
}

type operationRoot struct {
	effect           RootCreationEffect
	profile          Profile
	repo             worktree.Repository
	dirs             []rootHeldDirectory
	fs               rootFilesystemIdentity
	ops              rootCreationOps
	prepared, closed bool
	result           RootCreationResult
}

func rootOpen(parent int, name string) (int, error) {
	return unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

func rootStat(file *os.File, path string) (RootDirectoryIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return RootDirectoryIdentity{}, err
	}
	return RootDirectoryIdentity{Path: path, Device: uint64(st.Dev), Inode: uint64(st.Ino), UID: st.Uid, Mode: uint32(st.Mode)}, nil
}

func rootNamed(parent int, name, path string) (RootDirectoryIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return RootDirectoryIdentity{}, err
	}
	return RootDirectoryIdentity{Path: path, Device: uint64(st.Dev), Inode: uint64(st.Ino), UID: st.Uid, Mode: uint32(st.Mode)}, nil
}

func rootTrusted(a RootDirectoryIdentity, anchor, private bool) bool {
	uid := uint32(os.Geteuid())
	if a.Inode == 0 || (a.UID != 0 && a.UID != uid) || a.Mode & ^uint32(0777) != rootDirectoryMode || a.Mode&0022 != 0 {
		return false
	}
	if anchor && (a.UID != uid || a.Mode&0300 != 0300) {
		return false
	}
	return !private || (a.UID == uid && a.Mode == rootDirectoryMode|0700)
}

func rootDisjoint(p Profile, repo worktree.Repository, e *RootCreationEffect) error {
	protected := []string{p.SourceDir, p.WorktreeParent, p.LifecycleStateRoot, p.LifecycleDataRoot, repo.GitDir, repo.CommonDir}
	for _, path := range protected {
		if validateProfileRoot(path) != nil {
			return rootRefuse(ErrStorage, "protected root identity unavailable", p.OperationRoot)
		}
		// Canonicalize only existing protected paths, never creation candidates.
		// This also catches symlink aliases across protected namespaces.
		physical, err := worktree.CanonicalPath(path)
		if err != nil {
			return rootRefuse(ErrStorage, "protected root identity unavailable", path)
		}
		for _, c := range e.Create {
			if profileOverlap(c.Path, path) || profileOverlap(c.Path, physical) {
				return rootRefuse(ErrStorage, "creation overlaps a protected root", c.Path)
			}
		}
		if profileOverlap(e.OperationRoot, path) || profileOverlap(e.OperationRoot, physical) {
			return rootRefuse(ErrStorage, "operation root overlaps a protected root", e.OperationRoot)
		}
	}
	return nil
}

func rootWalk(ctx context.Context, p Profile, repo worktree.Repository) (out *operationRoot, err error) {
	if ctx == nil {
		return nil, ErrRequest
	}
	paths, err := rootPaths(p.OperationRoot)
	if err != nil {
		return nil, rootRefuse(ErrStorage, "operation root path exceeds structural bounds", p.OperationRoot)
	}
	r := &operationRoot{profile: p, repo: repo, effect: RootCreationEffect{Contract: RootCreationPlanContract, OperationRoot: p.OperationRoot, Ancestors: []RootDirectoryIdentity{}, Create: []RootDirectoryCreation{}}, ops: rootCreationOps{mkdir: unix.Mkdirat, open: rootOpen, sync: func(f *os.File) error { return f.Sync() }, close: func(f *os.File) error { return f.Close() }}}
	defer func() {
		if err != nil {
			if closeErr := r.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	for i, path := range paths {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		parent, name := unix.AT_FDCWD, "/"
		if i > 0 {
			parent, name = int(r.dirs[i-1].file.Fd()), filepath.Base(path)
		}
		fd, openErr := rootOpen(parent, name)
		if openErr != nil {
			if i == 0 || !errors.Is(openErr, unix.ENOENT) {
				return nil, rootRefuse(ErrStorage, "directory cannot be opened without following links", path)
			}
			// ENOENT alone is not absence: require a matching no-follow
			// lookup, so dangling links and open/lookup races are refused.
			if _, statErr := rootNamed(parent, name, path); !errors.Is(statErr, unix.ENOENT) {
				return nil, rootRefuse(ErrStale, "missing directory binding changed", path)
			}
			if len(paths)-i > 16 {
				return nil, rootRefuse(ErrStorage, "missing directory chain exceeds bound", path)
			}
			for _, missing := range paths[i:] {
				r.effect.Create = append(r.effect.Create, RootDirectoryCreation{Path: missing, Mode: 0700})
			}
			break
		}
		file := os.NewFile(uintptr(fd), "operation-root-directory")
		r.dirs = append(r.dirs, rootHeldDirectory{file: file})
		a, statErr := rootStat(file, path)
		if statErr != nil || !rootTrusted(a, false, i == len(paths)-1) || rootPrivacy(file, i == len(paths)-1) != nil {
			return nil, rootRefuse(ErrStorage, "directory ownership, mode or privacy is unsafe", path)
		}
		named, namedErr := rootNamed(parent, name, path)
		if namedErr != nil || named != a {
			return nil, rootRefuse(ErrStale, "directory binding changed", path)
		}
		r.dirs[len(r.dirs)-1].identity = a
		r.effect.Ancestors = append(r.effect.Ancestors, a)
	}
	last := r.dirs[len(r.dirs)-1]
	if !rootTrusted(last.identity, true, len(r.effect.Create) == 0) {
		return nil, rootRefuse(ErrStorage, "nearest existing directory must be owned and owner-writable/searchable", last.identity.Path)
	}
	r.effect.Disposition = "existing_private"
	if len(r.effect.Create) > 0 {
		r.effect.Disposition = "will_create"
	}
	if r.effect.Validate(p.OperationRoot) != nil {
		return nil, rootRefuse(ErrStorage, "invalid operation root structure", p.OperationRoot)
	}
	if err = rootDisjoint(p, repo, &r.effect); err != nil {
		return nil, err
	}
	r.fs, err = rootFilesystem(last.file)
	if err != nil {
		return nil, rootRefuse(ErrStorage, "filesystem identity or writable state unavailable", last.identity.Path)
	}
	if err = r.Check(); err != nil {
		return nil, err
	}
	return r, nil
}

func observeOperationRoot(ctx context.Context, p Profile, repo worktree.Repository) (*RootCreationEffect, error) {
	r, err := rootWalk(ctx, p, repo)
	if err != nil {
		return nil, err
	}
	e := r.effect
	if err = r.Close(); err != nil {
		return nil, err
	}
	return &e, nil
}

func holdOperationRoot(ctx context.Context, p Profile, repo worktree.Repository, effect *RootCreationEffect) (*operationRoot, error) {
	if effect.Validate(p.OperationRoot) != nil {
		return nil, rootRefuse(ErrStale, "reviewed operation root structure is invalid", p.OperationRoot)
	}
	r, err := rootWalk(ctx, p, repo)
	if err != nil {
		return nil, err
	}
	e := r.effect
	match := e.Contract == effect.Contract && e.Disposition == effect.Disposition && e.OperationRoot == effect.OperationRoot && len(e.Ancestors) == len(effect.Ancestors) && len(e.Create) == len(effect.Create)
	if match {
		for i := range e.Ancestors {
			if e.Ancestors[i] != effect.Ancestors[i] {
				match = false
			}
		}
		for i := range e.Create {
			if e.Create[i] != effect.Create[i] {
				match = false
			}
		}
	}
	if !match {
		return nil, errors.Join(rootRefuse(ErrStale, "reviewed operation root identities or missing suffix changed", p.OperationRoot), r.Close())
	}
	return r, nil
}

func (r *operationRoot) File() *os.File {
	if r == nil || r.closed || len(r.dirs) == 0 {
		return nil
	}
	return r.dirs[len(r.dirs)-1].file
}
func (r *operationRoot) ProofPath() string {
	if r == nil || r.closed || len(r.dirs) == 0 {
		return ""
	}
	return r.dirs[len(r.dirs)-1].identity.Path
}

// Check brackets caller path-based storage/free-space probes. Fstatfs excludes
// mutable free counts, but binds mount identity, flags, and the held device.
func (r *operationRoot) Check() error {
	if r == nil || r.closed || len(r.dirs) == 0 {
		return rootRefuse(ErrStorage, "operation root handle is closed", "")
	}
	if err := rootDisjoint(r.profile, r.repo, &r.effect); err != nil {
		return err
	}
	for i, d := range r.dirs {
		parent, name := unix.AT_FDCWD, "/"
		if i > 0 {
			parent, name = int(r.dirs[i-1].file.Fd()), filepath.Base(d.identity.Path)
		}
		held, e1 := rootStat(d.file, d.identity.Path)
		named, e2 := rootNamed(parent, name, d.identity.Path)
		private := d.identity.Path == r.effect.OperationRoot || i >= len(r.effect.Ancestors)
		anchor := i == len(r.dirs)-1
		if e1 != nil || e2 != nil || held != d.identity || named != d.identity || !rootTrusted(held, anchor, private) || rootPrivacy(d.file, private) != nil {
			return rootRefuse(ErrStale, "held directory identity, binding or privacy changed", d.identity.Path)
		}
	}
	if err := unix.Faccessat(int(r.File().Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return rootRefuse(ErrStorage, "nearest existing directory is not effectively writable/searchable", r.ProofPath())
	}
	fs, err := rootFilesystem(r.File())
	if err != nil || fs != r.fs {
		return rootRefuse(ErrStorage, "held filesystem identity or writable state changed", r.ProofPath())
	}
	return nil
}

func (r *operationRoot) FilesystemCheck() error { return r.Check() }

func (r *operationRoot) report() RootCreationResult {
	v := r.result
	v.Created = append([]string{}, v.Created...)
	return v
}

// Result returns a detached report after Prepare, including any later close
// uncertainty. Callers must sample again after Close before publishing success.
func (r *operationRoot) Result() RootCreationResult {
	if r == nil {
		return RootCreationResult{Contract: RootCreationResultContract, Disposition: "unknown", Created: []string{}}
	}
	return r.report()
}

// Prepare is single-use. It never adopts collisions, repairs modes, deletes,
// rolls back, or retries a partially completed chain.
func (r *operationRoot) Prepare(ctx context.Context) (RootCreationResult, error) {
	if r == nil {
		return RootCreationResult{}, ErrStorage
	}
	if r.prepared {
		return r.report(), rootRefuse(ErrStorage, "operation root preparation cannot be replayed", r.ProofPath())
	}
	r.prepared = true
	r.result = RootCreationResult{Contract: RootCreationResultContract, Disposition: "partial", Created: []string{}}
	if len(r.effect.Create) == 0 {
		r.result.Disposition = "unknown"
	}
	fail := func(kind error, reason, path string) (RootCreationResult, error) {
		return r.report(), rootRefuse(kind, reason, path)
	}
	if ctx == nil {
		return fail(ErrStorage, "preparation context unavailable", r.ProofPath())
	}
	if err := r.Check(); err != nil {
		return r.report(), err
	}
	if ctx.Err() != nil {
		return fail(ErrStorage, "preparation canceled before creation", r.ProofPath())
	}
	if len(r.effect.Create) == 0 {
		r.result.Disposition = "existing_private"
		return r.report(), nil
	}
	for _, c := range r.effect.Create {
		if ctx.Err() != nil {
			return fail(ErrStorage, "preparation canceled before next creation", c.Path)
		}
		if err := r.Check(); err != nil {
			return r.report(), err
		}
		parent := r.File()
		r.result.AttemptedPath = c.Path
		if err := r.ops.mkdir(int(parent.Fd()), filepath.Base(c.Path), 0700); err != nil {
			if !errors.Is(err, unix.EEXIST) && !errors.Is(err, unix.EACCES) && !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EROFS) && !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTDIR) && !errors.Is(err, unix.ENOSPC) && !errors.Is(err, unix.EDQUOT) {
				r.result.Disposition = "unknown"
				return fail(ErrLocalUnknown, "directory creation outcome is uncertain", c.Path)
			}
			return fail(ErrStorage, "directory creation refused; collisions are not adopted", c.Path)
		}
		// Record the mutation before *any* subsequent fallible operation.
		r.result.Created = append(r.result.Created, c.Path)
		r.result.Disposition = "unknown"
		created, statErr := rootNamed(int(parent.Fd()), filepath.Base(c.Path), c.Path)
		if statErr != nil || !rootTrusted(created, true, true) || created.Device != r.effect.Ancestors[len(r.effect.Ancestors)-1].Device {
			return fail(ErrLocalUnknown, "created directory binding could not be witnessed", c.Path)
		}
		fd, err := r.ops.open(int(parent.Fd()), filepath.Base(c.Path))
		if err != nil {
			return fail(ErrLocalUnknown, "created directory could not be held", c.Path)
		}
		child := os.NewFile(uintptr(fd), "operation-root-created-directory")
		r.dirs = append(r.dirs, rootHeldDirectory{file: child})
		a, err := rootStat(child, c.Path)
		r.dirs[len(r.dirs)-1].identity = a
		if err != nil || a != created || !rootTrusted(a, true, true) || a.Device != r.effect.Ancestors[len(r.effect.Ancestors)-1].Device || rootPrivacy(child, true) != nil {
			return fail(ErrLocalUnknown, "created directory metadata or privacy is uncertain", c.Path)
		}
		if err = r.ops.sync(child); err != nil {
			return fail(ErrLocalUnknown, "created directory durability is uncertain", c.Path)
		}
		if err = r.ops.sync(parent); err != nil {
			return fail(ErrLocalUnknown, "parent directory durability is uncertain", c.Path)
		}
		if err = r.Check(); err != nil {
			return r.report(), rootRefuse(ErrLocalUnknown, "post-creation directory bindings are uncertain", c.Path)
		}
		r.result.AttemptedPath = ""
		r.result.Disposition = "partial"
	}
	r.result.Disposition = "created"
	return r.report(), nil
}

func (r *operationRoot) Close() error {
	if r == nil || r.closed {
		return nil
	}
	r.closed = true
	var err error
	for i := len(r.dirs) - 1; i >= 0; i-- {
		if e := r.ops.close(r.dirs[i].file); e != nil {
			err = errors.Join(err, rootRefuse(ErrStorage, "held directory close failed", r.dirs[i].identity.Path))
		}
	}
	if err != nil && r.prepared && len(r.result.Created) > 0 {
		r.result.Disposition = "unknown"
		return errors.Join(err, ErrLocalUnknown)
	}
	return err
}
