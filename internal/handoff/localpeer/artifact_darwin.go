//go:build darwin && arm64

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

type artifactState struct {
	dev, ino                uint64
	uid, gid, mode          uint32
	links                   uint64
	size                    int64
	mtime, ctime, birthtime unix.Timespec
	flags, gen              uint32
}

func artifactStat(f *os.File) (artifactState, error) {
	var s unix.Stat_t
	if f == nil {
		return artifactState{}, ErrArtifact
	}
	if err := unix.Fstat(int(f.Fd()), &s); err != nil {
		return artifactState{}, err
	}
	// Darwin dev_t is signed and mode_t/nlink_t are narrow. Normalize without
	// sign-extending the device identifier or discarding link-count information.
	return artifactState{
		dev: uint64(uint32(s.Dev)), ino: s.Ino, uid: s.Uid, gid: s.Gid,
		mode: uint32(s.Mode), links: uint64(s.Nlink), size: s.Size,
		mtime: s.Mtim, ctime: s.Ctim, birthtime: s.Btim, flags: s.Flags, gen: s.Gen,
	}, nil
}

type verifiedHelper struct {
	file, work             *os.File
	helperState, workState artifactState
	helperPath, workPath   string
	helperChain, workChain []artifactState
}

func (v *verifiedHelper) Close() error {
	if v == nil {
		return nil
	}
	var errs []error
	if v.file != nil {
		errs = append(errs, v.file.Close())
		v.file = nil
	}
	if v.work != nil {
		errs = append(errs, v.work.Close())
		v.work = nil // Closing releases the cooperating-process flock lease.
	}
	return errors.Join(errs...)
}

func artifactPath(p string) bool {
	if len(p) < 2 || len(p) > 4095 || p[0] != '/' || path.Clean(p) != p {
		return false
	}
	for _, part := range strings.Split(p[1:], "/") {
		if len(part) == 0 || len(part) > 255 {
			return false
		}
		for _, c := range []byte(part) {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
				return false
			}
		}
	}
	return true
}

func artifactConfig(c Config) bool {
	id := c.Identity.ID
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i, b := range []byte(id) {
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || (i > 0 && (b == '-' || b == '_'))) {
			return false
		}
	}
	d, err := hex.DecodeString(c.Identity.HelperDigest)
	return err == nil && len(c.Identity.HelperDigest) == 64 && len(d) == sha256.Size && artifactPath(c.HelperPath) && artifactPath(c.WorkDir)
}

func artifactIdentity(a, b artifactState) bool {
	// Ordinary directory entry churn changes size, link count, mtime and ctime.
	// Ownership/mode, birth identity and all flags remain part of the proof.
	return a.dev == b.dev && a.ino == b.ino && a.uid == b.uid && a.gid == b.gid && a.mode == b.mode && a.birthtime == b.birthtime && a.flags == b.flags && a.gen == b.gen
}

func artifactDirectory(s artifactState, private bool) bool {
	if s.mode&unix.S_IFMT != unix.S_IFDIR || (s.uid != 0 && s.uid != uint32(os.Geteuid())) || s.mode&07022 != 0 {
		return false
	}
	return !private || (s.uid == uint32(os.Geteuid()) && s.mode&07777 == 0700)
}

func artifactExecutable(s artifactState) bool {
	if s.mode&unix.S_IFMT != unix.S_IFREG || s.links != 1 || (s.uid != 0 && s.uid != uint32(os.Geteuid())) || s.mode&07022 != 0 || s.size < 32 || s.size > MaxArtifactBytes {
		return false
	}
	if os.Geteuid() == 0 {
		return s.mode&0111 != 0
	}
	if s.uid == uint32(os.Geteuid()) {
		return s.mode&0100 != 0
	}
	if s.gid == uint32(os.Getegid()) {
		return s.mode&0010 != 0
	}
	groups, err := os.Getgroups()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if s.gid == uint32(g) {
			return s.mode&0010 != 0
		}
	}
	return s.mode&0001 != 0
}

func artifactWalk(ctx context.Context, name string, work bool) (*os.File, []artifactState, error) {
	return artifactOpen(ctx, name, work, false)
}

// O_EVTONLY permits metadata inspection without a static FIFO wait or device
// data open. Darwin cannot atomically reopen this descriptor as readable. The
// metadata/read and named-exec substitution windows require cooperative stable
// writers: this is NOT an atomic pin against hostile writers. O_NONBLOCK avoids
// FIFO waits on reopen; it does NOT make opening a substituted device harmless.
func artifactOpen(ctx context.Context, name string, work, readable bool) (out *os.File, chain []artifactState, err error) {
	if ctx == nil || !artifactPath(name) {
		return nil, nil, ErrRequest
	}
	if err = ctx.Err(); err != nil {
		return
	}
	fd, e := unix.Open("/", unix.O_EVTONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, nil, e
	}
	current := os.NewFile(uintptr(fd), "/")
	defer func() {
		if current != nil {
			err = errors.Join(err, current.Close())
		}
		if err != nil && out != nil {
			err = errors.Join(err, out.Close())
			out = nil
		}
	}()
	s, e := artifactStat(current)
	if e != nil || !artifactDirectory(s, false) {
		return nil, nil, errors.Join(ErrArtifact, e)
	}
	chain = append(chain, s)
	parts := strings.Split(name[1:], "/")
	for i, part := range parts {
		if err = ctx.Err(); err != nil {
			return
		}
		last := i == len(parts)-1
		flags := unix.O_EVTONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if !last || work {
			flags |= unix.O_DIRECTORY
		}
		fd, e = unix.Openat(int(current.Fd()), part, flags, 0)
		if e != nil {
			return nil, chain, e
		}
		next := os.NewFile(uintptr(fd), part)
		s, e = artifactStat(next)
		valid := e == nil
		if !last || work {
			valid = valid && artifactDirectory(s, last && work)
		} else {
			valid = valid && artifactExecutable(s)
		}
		if !valid {
			return nil, chain, errors.Join(ErrArtifact, e, next.Close())
		}
		if last && readable {
			if e = ctx.Err(); e != nil {
				return nil, chain, errors.Join(e, next.Close())
			}
			flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
			if work {
				flags |= unix.O_DIRECTORY
			}
			fd, e = unix.Openat(int(current.Fd()), part, flags, 0)
			if e != nil {
				return nil, chain, errors.Join(e, next.Close())
			}
			opened := os.NewFile(uintptr(fd), part)
			proof, statErr := artifactStat(opened)
			closeErr := next.Close()
			if statErr != nil || closeErr != nil || proof != s {
				return nil, chain, errors.Join(ErrArtifact, statErr, closeErr, opened.Close())
			}
			next = opened // Complete opened proof checked before any bytes.
		}
		if e = current.Close(); e != nil {
			current = nil
			return nil, chain, errors.Join(e, next.Close())
		}
		current = next
		if !last {
			chain = append(chain, s)
		}
	}
	out, current = current, nil
	return
}

type artifactContextReader struct {
	ctx context.Context
	f   *os.File
}

func (r artifactContextReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.f.ReadAt(p, off)
}

func verifyHelper(ctx context.Context, c Config) (v *verifiedHelper, err error) {
	if ctx == nil {
		return nil, ErrRequest
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !artifactConfig(c) {
		return nil, ErrRequest
	}
	v = &verifiedHelper{helperPath: c.HelperPath, workPath: c.WorkDir}
	defer func() {
		if err != nil {
			err = errors.Join(err, v.Close())
			v = nil
		}
	}()
	v.file, v.helperChain, err = artifactOpen(ctx, c.HelperPath, false, true)
	if err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	v.helperState, err = artifactStat(v.file)
	if err != nil || !artifactExecutable(v.helperState) {
		return v, errors.Join(ErrArtifact, err)
	}
	v.work, v.workChain, err = artifactOpen(ctx, c.WorkDir, true, true)
	if err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	v.workState, err = artifactStat(v.work)
	if err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	if err = ctx.Err(); err != nil {
		return v, err
	}
	if err = unix.Flock(int(v.work.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return v, errors.Join(ErrBusy, err)
		}
		return v, errors.Join(ErrArtifact, err)
	}
	if err = v.revalidate(ctx); err != nil {
		return v, err
	}
	if !artifactMachO(artifactContextReader{ctx, v.file}, v.helperState.size) {
		return v, errors.Join(ErrArtifact, ctx.Err())
	}
	if err = v.revalidate(ctx); err != nil {
		return v, err
	}
	h := sha256.New()
	buf := make([]byte, 64<<10)
	var total int64
	for {
		if err = ctx.Err(); err != nil {
			return v, err
		}
		remaining := v.helperState.size + 1 - total
		if remaining <= 0 {
			return v, ErrArtifact
		}
		chunk := buf
		if remaining < int64(len(chunk)) {
			chunk = chunk[:remaining]
		}
		n, readErr := v.file.Read(chunk)
		total += int64(n)
		if total > v.helperState.size || total > MaxArtifactBytes {
			return v, ErrArtifact
		}
		_, _ = h.Write(chunk[:n])
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return v, errors.Join(ErrArtifact, readErr)
		}
		if n == 0 {
			return v, errors.Join(ErrArtifact, io.ErrNoProgress)
		}
	}
	expected, _ := hex.DecodeString(c.Identity.HelperDigest)
	if total != v.helperState.size || !bytes.Equal(h.Sum(nil), expected) {
		return v, ErrArtifact
	}
	if _, err = v.file.Seek(0, io.SeekStart); err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	if err = v.revalidate(ctx); err != nil {
		return v, err
	}
	return v, nil
}

func (v *verifiedHelper) revalidate(ctx context.Context) error {
	if ctx == nil {
		return ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if v == nil || v.file == nil || v.work == nil {
		return ErrArtifact
	}
	for _, item := range []struct {
		file  *os.File
		name  string
		state artifactState
		chain []artifactState
		work  bool
	}{
		{v.file, v.helperPath, v.helperState, v.helperChain, false},
		{v.work, v.workPath, v.workState, v.workChain, true},
	} {
		same := func(s artifactState) bool {
			if item.work {
				return artifactIdentity(s, item.state) && artifactDirectory(s, true)
			}
			return s == item.state && artifactExecutable(s)
		}
		s, err := artifactStat(item.file)
		if err != nil || !same(s) {
			return errors.Join(ErrArtifact, err)
		}
		named, chain, err := artifactWalk(ctx, item.name, item.work)
		if err != nil {
			return errors.Join(ErrArtifact, err)
		}
		s, statErr := artifactStat(named)
		closeErr := named.Close()
		if statErr != nil || closeErr != nil || !same(s) || len(chain) != len(item.chain) {
			return errors.Join(ErrArtifact, statErr, closeErr)
		}
		for i := range chain {
			if !artifactIdentity(chain[i], item.chain[i]) {
				return fmt.Errorf("%w: ancestor changed", ErrArtifact)
			}
		}
	}
	return ctx.Err()
}
