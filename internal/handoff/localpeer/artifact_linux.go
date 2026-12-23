//go:build linux && (amd64 || arm64)

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type artifactState struct {
	dev, ino       uint64
	uid, gid, mode uint32
	links          uint64
	size           int64
	mtime, ctime   unix.Timespec
}

func artifactStat(f *os.File) (artifactState, error) {
	var s unix.Stat_t
	if f == nil {
		return artifactState{}, ErrArtifact
	}
	if err := unix.Fstat(int(f.Fd()), &s); err != nil {
		return artifactState{}, err
	}
	return artifactState{uint64(s.Dev), s.Ino, s.Uid, s.Gid, s.Mode, uint64(s.Nlink), s.Size, s.Mtim, s.Ctim}, nil
}

type verifiedHelper struct {
	file, work             *os.File
	helperState, workState artifactState
	helperPath, workPath   string
	helperChain, workChain []artifactState
}

// Close attempts every owned close even if an earlier close fails. Closing the
// work descriptor releases its cooperating-process lease.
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
		v.work = nil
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
	return a.dev == b.dev && a.ino == b.ino && a.uid == b.uid && a.gid == b.gid && a.mode == b.mode
}

func artifactDirectory(s artifactState, private bool) bool {
	if s.mode&unix.S_IFMT != unix.S_IFDIR || (s.uid != 0 && s.uid != uint32(os.Geteuid())) || s.mode&07022 != 0 {
		return false
	}
	return !private || (s.uid == uint32(os.Geteuid()) && s.mode&07777 == 0700)
}

func artifactExecutable(s artifactState) bool {
	if s.mode&unix.S_IFMT != unix.S_IFREG || s.links != 1 || (s.uid != 0 && s.uid != uint32(os.Geteuid())) || s.mode&07022 != 0 || s.size < 64 || s.size > MaxArtifactBytes {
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

// Only the current and next path descriptors coexist. The final helper is
// opened O_PATH, so special files cannot trigger a device open or FIFO wait.
func artifactWalk(ctx context.Context, name string, work bool) (out *os.File, chain []artifactState, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	fd, e := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if e != nil {
		err = e
		return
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
		err = errors.Join(ErrArtifact, e)
		return
	}
	chain = append(chain, s)
	parts := strings.Split(name[1:], "/")
	for i, part := range parts {
		if err = ctx.Err(); err != nil {
			return
		}
		last := i == len(parts)-1
		flags := unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if !last {
			flags |= unix.O_DIRECTORY
		}
		if last && work {
			flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		}
		fd, e = unix.Openat(int(current.Fd()), part, flags, 0)
		if e != nil {
			err = e
			return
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
			err = errors.Join(ErrArtifact, e, next.Close())
			return
		}
		if e = current.Close(); e != nil {
			current = nil
			err = errors.Join(e, next.Close())
			return
		}
		current = next
		if !last {
			chain = append(chain, s)
		}
	}
	out, current = current, nil
	return
}

func artifactELF(h []byte, size int64) bool {
	if len(h) != 64 || string(h[:4]) != "\x7fELF" || h[4] != 2 || h[5] != 1 || h[6] != 1 {
		return false
	}
	b := binary.LittleEndian
	machine := uint16(62)
	if runtime.GOARCH == "arm64" {
		machine = 183
	}
	if (b.Uint16(h[16:]) != 2 && b.Uint16(h[16:]) != 3) || b.Uint16(h[18:]) != machine || b.Uint32(h[20:]) != 1 || b.Uint16(h[52:]) != 64 {
		return false
	}
	for _, table := range []struct {
		off                uint64
		count, width, want uint16
	}{
		{b.Uint64(h[32:]), b.Uint16(h[56:]), b.Uint16(h[54:]), 56},
		{b.Uint64(h[40:]), b.Uint16(h[60:]), b.Uint16(h[58:]), 64},
	} {
		if table.count == 0 {
			if table.off != 0 {
				return false
			}
			continue
		}
		if table.count == 0xffff || table.width != table.want || table.off < 64 || table.off > uint64(size) || uint64(table.count)*uint64(table.width) > uint64(size)-table.off {
			return false
		}
	}
	return b.Uint16(h[62:]) == 0 || b.Uint16(h[62:]) < b.Uint16(h[60:])
}

func verifyHelper(ctx context.Context, c Config) (v *verifiedHelper, err error) {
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
	var pin *os.File
	pin, v.helperChain, err = artifactWalk(ctx, c.HelperPath, false)
	if err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	defer func() {
		if pin != nil {
			err = errors.Join(err, pin.Close())
			if err != nil && v != nil {
				err = errors.Join(err, v.Close())
				v = nil
			}
		}
	}()
	v.helperState, err = artifactStat(pin)
	if err != nil || !artifactExecutable(v.helperState) {
		return v, errors.Join(ErrArtifact, err)
	}
	v.work, v.workChain, err = artifactWalk(ctx, c.WorkDir, true)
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
	// Reopen our metadata-validated inode, never its original pathname. Only
	// this main ELF file is pinned; dynamic loader dependencies are not pinned.
	if err = ctx.Err(); err != nil {
		return v, err
	}
	v.file, err = os.Open("/proc/self/fd/" + strconv.FormatUint(uint64(pin.Fd()), 10))
	if err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	s, e := artifactStat(v.file)
	if e != nil || s != v.helperState {
		return v, errors.Join(ErrArtifact, e)
	}
	if e = pin.Close(); e != nil {
		pin = nil
		return v, errors.Join(ErrArtifact, e)
	}
	pin = nil
	if err = ctx.Err(); err != nil {
		return v, err
	}
	var header [64]byte
	if _, e = io.ReadFull(v.file, header[:]); e != nil || !artifactELF(header[:], s.size) {
		return v, errors.Join(ErrArtifact, e)
	}
	if _, err = v.file.Seek(0, io.SeekStart); err != nil {
		return v, errors.Join(ErrArtifact, err)
	}
	h := sha256.New()
	buf := make([]byte, 64<<10)
	var total int64
	for {
		if err = ctx.Err(); err != nil {
			return v, err
		}
		remaining := int64(MaxArtifactBytes) + 1 - total
		if remaining <= 0 {
			return v, ErrArtifact
		}
		chunk := buf
		if remaining < int64(len(chunk)) {
			chunk = chunk[:remaining]
		}
		n, readErr := v.file.Read(chunk)
		total += int64(n)
		if total > MaxArtifactBytes {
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
	if total != s.size || !bytes.Equal(h.Sum(nil), expected) {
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
