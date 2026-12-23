//go:build linux || darwin

package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

// Private fixture seams only. A close seam consumes the handle even on error.
// No public caller can select a backend or relax any native metadata proof.
type applyFSIO struct {
	sync       func(*os.File) error
	close      func(*os.File) error
	read       func(*os.File, []byte) (int, error)
	write      func(*os.File, []byte) (int, error)
	link       func(int, string, int, string, int) error
	rename     func(int, string, int, string) error
	unlink     func(int, string, int) error
	checkpoint func(string, string) error
}

func applyFSDefaultIO() applyFSIO {
	return applyFSIO{sync: (*os.File).Sync, close: (*os.File).Close, read: (*os.File).Read,
		write: (*os.File).Write, link: unix.Linkat, rename: unix.Renameat, unlink: unix.Unlinkat}
}

type applyFSDir struct {
	f, parent  *os.File
	name, path string
	state      recoveryState
}

type applyFS struct {
	ctx      context.Context
	ops      applyFSIO
	owned    map[*os.File]bool
	roots    []applyFSDir
	root     *os.File
	dev      uint64
	bindings map[string]ApplyBinding
	created  map[string]recoveryState
	buffer   []byte
}

func applyFSHash(value any) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%#v", value)))
	return hex.EncodeToString(h[:])
}

func applyFSStable(s recoveryState) recoveryState {
	s.links, s.size, s.mtime, s.ctime = 0, 0, unix.Timespec{}, unix.Timespec{}
	return s
}

func applyFSDirectory(s recoveryState, ancestor bool) bool {
	return s.ino != 0 && s.mode&unix.S_IFMT == unix.S_IFDIR && s.mode&07022 == 0 &&
		(s.uid == uint32(os.Geteuid()) || ancestor && s.uid == 0)
}

func applyFSRegular(s recoveryState) bool {
	p := s.mode & 07777
	return s.ino != 0 && s.mode&unix.S_IFMT == unix.S_IFREG && s.uid == uint32(os.Geteuid()) &&
		s.links == 1 && (p == 0600 || p == 0700 || p == 0644 || p == 0755) && s.size >= 0 && s.size <= handoff.MaxFileBytes
}

func applyFSDirBinding(p, state string, st recoveryState) ApplyBinding {
	return ApplyBinding{Path: p, State: state, Identity: applyFSHash(applyFSStable(st)), Permissions: st.mode & 07777, Group: st.gid}
}

func (s *applyFS) own(fd int, name string) *os.File {
	f := os.NewFile(uintptr(fd), name)
	s.owned[f] = true
	return f
}

func (s *applyFS) close(f *os.File) error {
	if f == nil || !s.owned[f] {
		return nil
	}
	delete(s.owned, f) // Never retry close, including a possibly consumed failure.
	return s.ops.close(f)
}

func (s *applyFS) closeAll() error {
	var err error
	for f := range s.owned {
		err = errors.Join(err, s.close(f))
	}
	return err
}

func (s *applyFS) checkpoint(phase, p string) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.ops.checkpoint != nil {
		return s.ops.checkpoint(phase, p)
	}
	return nil
}

// Listing is bounded and local to requested parents. It never reads unrelated
// file contents or recursively discovers a source inventory.
func applyFSPortable(p string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(p)))
}

func (s *applyFS) spelling(parent *os.File, name string, absent bool) (err error) {
	fd, err := unix.Openat(int(parent.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := s.own(fd, "apply-parent-names")
	defer func() { err = errors.Join(err, s.close(f)) }()
	names, err := f.Readdirnames(handoff.MaxFiles + 1)
	if err != nil && err != io.EOF {
		return err
	}
	if len(names) > handoff.MaxFiles {
		return handoff.ErrLimitExceeded
	}
	key := applyFSPortable(name)
	for _, n := range names {
		if applyFSPortable(n) == key && (n != name || absent) {
			return ErrConflict
		}
	}
	return nil
}

func (s *applyFS) openDir(parent *os.File, name, p string, ancestor bool) (d applyFSDir, err error) {
	if err := s.spelling(parent, name, false); err != nil {
		return d, err
	}
	before, err := recoveryNamed(parent, name)
	if err != nil {
		return d, err
	}
	if !applyFSDirectory(before, ancestor) || !ancestor && s.dev != 0 && before.dev != s.dev {
		return d, ErrApplyMetadata
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return d, err
	}
	f := s.own(fd, "apply-directory")
	after, e := recoveryStat(f)
	if e != nil || after != before {
		return d, errors.Join(ErrConflict, e, s.close(f))
	}
	if !ancestor {
		if e := applyFSMetadata(f, after, true); e != nil {
			return d, errors.Join(e, s.close(f))
		}
	}
	return applyFSDir{f, parent, name, p, after}, nil
}

func (s *applyFS) open(source capture.RootRef) error {
	p := source.Path
	if s.ctx == nil || p == "/" || len(p) > handoff.MaxPathBytes || !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) || source.Identity == "" {
		return ErrRequest
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(parts) >= handoff.MaxPathDepth {
		return handoff.ErrLimitExceeded
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := s.own(fd, "apply-root-ancestor")
	st, err := recoveryStat(f)
	if err != nil || !applyFSDirectory(st, true) {
		return errors.Join(ErrApplyMetadata, err)
	}
	s.roots = append(s.roots, applyFSDir{f: f, path: "/", state: st})
	prefix := ""
	for i, part := range parts {
		prefix += "/" + part
		d, err := s.openDir(f, part, prefix, i != len(parts)-1)
		if err != nil {
			return err
		}
		s.roots = append(s.roots, d)
		f = d.f
	}
	s.root = f
	s.dev = s.roots[len(s.roots)-1].state.dev
	if source.Identity != fmt.Sprintf("%x:%x", s.dev, s.roots[len(s.roots)-1].state.ino) {
		return ErrConflict
	}
	return s.check(nil)
}

func (s *applyFS) check(chain []applyFSDir) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	for group, dirs := range [][]applyFSDir{s.roots, chain} {
		for _, d := range dirs {
			held, err := recoveryStat(d.f)
			if err != nil || !held.sameDir(d.state) {
				return errors.Join(ErrConflict, err)
			}
			var named recoveryState
			if d.parent == nil {
				var st unix.Stat_t
				err = unix.Lstat("/", &st)
				named = recoveryNative(st)
			} else {
				named, err = recoveryNamed(d.parent, d.name)
			}
			if err != nil || named != held {
				return errors.Join(ErrConflict, err)
			}
			if d.parent != nil {
				if err := s.spelling(d.parent, d.name, false); err != nil {
					return err
				}
			}
			if d.f == s.root || group == 1 {
				if !applyFSDirectory(held, false) || held.dev != s.dev {
					return ErrApplyMetadata
				}
				if err := applyFSMetadata(d.f, held, true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *applyFS) closeChain(chain []applyFSDir) error {
	var err error
	for i := len(chain) - 1; i >= 0; i-- {
		err = errors.Join(err, s.close(chain[i].f))
	}
	return err
}

// Missing parents are reported only after ENOENT at an owned, validated held
// parent. Descendants are planned, not opened or interpreted as independently
// observed absences. Only add may traverse such a planned chain.
func (s *applyFS) parents(p string, allowMissing bool) (chain []applyFSDir, missing []string, err error) {
	parts := strings.Split(p, "/")
	if len(s.roots)+len(parts) > handoff.MaxPathDepth {
		return nil, nil, handoff.ErrLimitExceeded
	}
	parent, prefix := s.root, ""
	for _, part := range parts[:len(parts)-1] {
		prefix = path.Join(prefix, part)
		if len(missing) != 0 {
			missing = append(missing, prefix)
			continue
		}
		if err = s.check(chain); err != nil {
			return
		}
		var d applyFSDir
		d, err = s.openDir(parent, part, prefix, false)
		if errors.Is(err, unix.ENOENT) && allowMissing {
			if err = s.spelling(parent, part, true); err != nil {
				return
			}
			missing = append(missing, prefix)
			err = nil
			continue
		}
		if err != nil {
			return
		}
		chain = append(chain, d)
		if want, ok := s.bindings["directory:"+prefix]; ok && want != applyFSDirBinding(prefix, "directory", d.state) {
			err = ErrConflict
			return
		}
		if want, ok := s.created[prefix]; ok && !want.sameDir(d.state) {
			err = ErrConflict
			return
		}
		parent = d.f
	}
	return
}

func (s *applyFS) parent(chain []applyFSDir) *os.File {
	if len(chain) == 0 {
		return s.root
	}
	return chain[len(chain)-1].f
}

func applyFSCanGroup(gid uint32) bool {
	// Do not infer CAP_CHOWN from euid 0 (containers may drop it). Membership
	// is a conservative preflight proof; unproved privileged groups refuse.
	if uint32(os.Getegid()) == gid {
		return true
	}
	groups, err := os.Getgroups()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if uint32(g) == gid {
			return true
		}
	}
	return false
}

func applyFSShape(steps []ApplyStep) error {
	if steps == nil || len(steps) > handoff.MaxFiles {
		return ErrBounds
	}
	paths := make([]string, len(steps))
	before, after := []handoff.File{}, []handoff.File{}
	for i, step := range steps {
		paths[i] = step.Path
		switch step.Action {
		case handoff.Add:
			if step.Before != nil || step.After == nil {
				return ErrRequest
			}
		case handoff.Delete:
			if step.Before == nil || step.After != nil {
				return ErrRequest
			}
		case handoff.Modify:
			if step.Before == nil || step.After == nil || *step.Before == *step.After {
				return ErrRequest
			}
		default:
			return ErrRequest
		}
		if step.Before != nil {
			if step.Before.Path != step.Path {
				return ErrRequest
			}
			before = append(before, *step.Before)
		}
		if step.After != nil {
			if step.After.Path != step.Path {
				return ErrRequest
			}
			after = append(after, *step.After)
		}
	}
	return errors.Join(handoff.ValidatePaths(paths), handoff.ValidateInventory(before), handoff.ValidateInventory(after))
}

func (s *applyFS) leaf(parent *os.File, name string, chain []applyFSDir, expected handoff.File) (state recoveryState, err error) {
	if err = s.check(chain); err != nil {
		return
	}
	if err = s.spelling(parent, name, false); err != nil {
		return
	}
	state, err = recoveryNamed(parent, name)
	if err != nil {
		return state, errors.Join(ErrConflict, err)
	}
	if !applyFSRegular(state) || state.dev != s.dev {
		return state, ErrApplyMetadata
	}
	mode := handoff.Regular
	if state.mode&0111 != 0 {
		mode = handoff.Executable
	}
	if state.size != expected.Size || mode != expected.Mode {
		return state, ErrConflict
	}
	f, err := applyFSData(s, parent, name, state)
	if err != nil {
		return state, err
	}
	defer func() {
		held, e := recoveryStat(f)
		named, ne := recoveryNamed(parent, name)
		if e != nil || ne != nil || held != state || named != state {
			err = errors.Join(err, ErrConflict, e, ne)
		}
		err = errors.Join(err, s.close(f), s.check(chain))
		named, ne = recoveryNamed(parent, name)
		if ne != nil || named != state {
			err = errors.Join(err, ErrConflict, ne)
		}
	}()
	if err = applyFSMetadata(f, state, false); err != nil {
		return
	}
	if err = s.checkpoint("before-read", expected.Path); err != nil {
		return
	}
	if err = s.check(chain); err != nil {
		return
	}
	named, e := recoveryNamed(parent, name)
	if e != nil || named != state {
		return state, errors.Join(ErrConflict, e)
	}
	h := sha256.New()
	left := state.size
	for left > 0 {
		if err = s.ctx.Err(); err != nil {
			return
		}
		b := s.buffer
		if int64(len(b)) > left {
			b = b[:int(left)]
		}
		n, e := s.ops.read(f, b)
		if n < 0 || n > len(b) {
			return state, ErrFile
		}
		_, _ = h.Write(b[:n])
		left -= int64(n)
		if e != nil && !(e == io.EOF && left == 0) || n == 0 {
			return state, errors.Join(ErrFile, e)
		}
	}
	var one [1]byte
	n, e := s.ops.read(f, one[:])
	if n != 0 || e != io.EOF || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return state, ErrConflict
	}
	err = applyFSMetadata(f, state, false)
	return
}

func (s *applyFS) absent(parent *os.File, name string, chain []applyFSDir) error {
	if err := s.check(chain); err != nil {
		return err
	}
	if err := s.spelling(parent, name, true); err != nil {
		return err
	}
	_, err := recoveryNamed(parent, name)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return errors.Join(ErrConflict, err)
}

func (s *applyFS) collect(steps []ApplyStep) (bindings []ApplyBinding, dirs []string, err error) {
	bindings, dirs = []ApplyBinding{}, []string{}
	seen, newDirs := map[string]bool{}, map[string]bool{}
	budget := 0
	add := func(b ApplyBinding) {
		key := b.State + ":" + b.Path
		if !seen[key] {
			seen[key] = true
			bindings = append(bindings, b)
			budget += 6*len(b.Path) + 256
		}
	}
	for i, d := range s.roots {
		state := "ancestor"
		if i == len(s.roots)-1 {
			state = "root"
		}
		add(applyFSDirBinding(d.path, state, d.state))
	}
	for _, step := range steps {
		e := func() (err error) {
			chain, missing, err := s.parents(step.Path, step.Action == handoff.Add)
			defer func() { err = errors.Join(err, s.closeChain(chain)) }()
			if err != nil {
				return err
			}
			for _, d := range chain {
				add(applyFSDirBinding(d.path, "directory", d.state))
			}
			for _, p := range missing {
				if !newDirs[p] {
					budget += 6*len(p) + 16
					newDirs[p] = true
				}
			}
			if len(newDirs) > handoff.MaxFiles || budget > MaxApplyBytes {
				return ErrBounds
			}
			parent := s.parent(chain)
			// This directory receives the leaf/stage, or the first missing
			// parent mkdir. Traversal-only ancestors need not be writable.
			receiver, err := recoveryStat(parent)
			if err != nil || !applyFSDirectory(receiver, false) || receiver.dev != s.dev || receiver.mode&0300 != 0300 {
				return errors.Join(ErrApplyMetadata, err)
			}
			chainIDs := make([]string, len(chain))
			for i, d := range chain {
				chainIDs[i] = applyFSHash(applyFSStable(d.state))
			}
			b := ApplyBinding{Path: step.Path, State: handoff.Absent}
			if step.Before == nil {
				if len(missing) == 0 {
					if err := s.absent(parent, path.Base(step.Path), chain); err != nil {
						return err
					}
				}
				b.Identity = applyFSHash(struct{ Chain, Missing []string }{chainIDs, missing})
			} else {
				st, err := s.leaf(parent, path.Base(step.Path), chain, *step.Before)
				if err != nil {
					return err
				}
				if step.After != nil && !applyFSCanGroup(st.gid) {
					return ErrApplyMetadata
				}
				b.State, b.Permissions, b.Group = handoff.Present, st.mode&07777, st.gid
				b.Identity = applyFSHash(struct {
					State recoveryState
					Chain []string
					Hash  string
				}{st, chainIDs, step.Before.SHA256})
			}
			add(b)
			if budget > MaxApplyBytes {
				return ErrBounds
			}
			return s.check(chain)
		}()
		if e != nil {
			return nil, nil, e
		}
	}
	for p := range newDirs {
		dirs = append(dirs, p)
	}
	sort.Strings(dirs)
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].Path == bindings[j].Path {
			return bindings[i].State < bindings[j].State
		}
		return bindings[i].Path < bindings[j].Path
	})
	return bindings, dirs, s.check(nil)
}

func newApplyFS(ctx context.Context, ops applyFSIO) *applyFS {
	return &applyFS{ctx: ctx, ops: ops, owned: map[*os.File]bool{}, bindings: map[string]ApplyBinding{}, created: map[string]recoveryState{}, buffer: make([]byte, 64<<10)}
}

func applyFSPreflight(ctx context.Context, source capture.RootRef, steps []ApplyStep) (bindings []ApplyBinding, dirs []string, err error) {
	if err = applyFSShape(steps); err != nil {
		return
	}
	s := newApplyFS(ctx, applyFSDefaultIO())
	defer func() {
		err = errors.Join(err, s.closeAll())
		if err != nil {
			bindings, dirs = nil, nil
		}
	}()
	if err = s.open(source); err != nil {
		return
	}
	bindings, dirs, err = s.collect(steps)
	if err != nil {
		return
	}
	for _, b := range bindings {
		s.bindings[b.State+":"+b.Path] = b
	}
	again, nextDirs, e := s.collect(steps)
	if e != nil || !reflect.DeepEqual(bindings, again) || !reflect.DeepEqual(dirs, nextDirs) {
		err = errors.Join(ErrConflict, e)
	}
	return
}

func applyFSStage(plan ApplyPlan, i int) string {
	return path.Join(path.Dir(plan.Steps[i].Path), fmt.Sprintf(".ygg-apply-%s-%06d", plan.OperationID, i))
}

// All deterministic stage paths join the global portable shape check, including
// stages beneath missing parents. No stage may alias any target or directory.
func (s *applyFS) stages(plan ApplyPlan) error {
	if !applyFSOperationID(plan.OperationID) {
		return ErrRequest
	}
	paths := make([]string, 0, 2*len(plan.Steps))
	dirKeys := make(map[string]bool, len(plan.Directories))
	for _, d := range plan.Directories {
		dirKeys[applyFSPortable(d)] = true
	}
	for i, step := range plan.Steps {
		paths = append(paths, step.Path)
		if step.After == nil {
			continue
		}
		p := applyFSStage(plan, i)
		paths = append(paths, p)
		if err := func() (err error) {
			chain, missing, err := s.parents(p, true)
			defer func() { err = errors.Join(err, s.closeChain(chain)) }()
			if err != nil {
				return err
			}
			if len(missing) == 0 {
				return s.absent(s.parent(chain), path.Base(p), chain)
			}
			return nil
		}(); err != nil {
			return err
		}
	}
	sort.Strings(paths)
	// ValidatePaths has a 20k file cap; stages are bounded separately at 40k.
	if len(paths) > 2*handoff.MaxFiles {
		return ErrBounds
	}
	for i, p := range paths {
		if _, err := handoff.PathKey(p); err != nil {
			return err
		}
		key := applyFSPortable(p)
		if dirKeys[key] {
			return ErrConflict
		}
		if i > 0 && paths[i-1] == p {
			return ErrConflict
		}
	}
	// Check cross-component aliases and prefix clashes for the combined 40k
	// target/stage set without raising the shared inventory validator's limits.
	names := map[string]string{}
	files := map[string]bool{}
	for _, p := range paths {
		parts, prefix := strings.Split(p, "/"), ""
		for j, part := range parts {
			prefix = path.Join(prefix, part)
			key := applyFSPortable(prefix)
			if spelling, ok := names[key]; ok && spelling != prefix {
				return ErrConflict
			}
			if files[key] {
				return ErrConflict
			}
			names[key] = prefix
			if j == len(parts)-1 {
				files[key] = true
			}
		}
	}
	return nil
}

func applyFSOperationID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return id[14] == '4' && strings.ContainsRune("89ab", rune(id[19]))
}
