package send

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"

	"yggdrasil/internal/handoff/start"
)

func absolute(filename string) (string, error) {
	if filename == "" || len(filename) > 4096 {
		return "", ErrFile
	}
	name, err := filepath.Abs(filename)
	if err != nil || !validPath(name, false) {
		return "", ErrFile
	}
	return name, nil
}

func external(filename string, roots []string) bool {
	for _, root := range roots {
		if within(filename, root) {
			return false
		}
	}
	return true
}

func safeFile(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Mode().Perm()&0022 != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && s.Uid == uint32(os.Geteuid()) && s.Nlink == 1
}

func sameFile(a, b os.FileInfo) bool {
	if !safeFile(a) || !safeFile(b) || !os.SameFile(a, b) || a.Size() != b.Size() || a.Mode() != b.Mode() || !a.ModTime().Equal(b.ModTime()) {
		return false
	}
	sa, sb := a.Sys().(*syscall.Stat_t), b.Sys().(*syscall.Stat_t)
	if sa.Uid != sb.Uid || sa.Gid != sb.Gid || sa.Nlink != sb.Nlink {
		return false
	}
	// Stat_t names change between Linux and Darwin. Check change time, not
	// access time (our own read may update it), without platform-specific APIs.
	va, vb := reflect.ValueOf(sa).Elem(), reflect.ValueOf(sb).Elem()
	for _, name := range []string{"Ctim", "Ctimespec"} {
		x, y := va.FieldByName(name), vb.FieldByName(name)
		if x.IsValid() && (!y.IsValid() || !reflect.DeepEqual(x.Interface(), y.Interface())) {
			return false
		}
	}
	return true
}

// readExternal never opens special files, follows symlinks, or creates anything.
// Physical spelling/identity checks assume cooperating same-user ancestors; they
// are not a sandbox against hostile concurrent directory replacement.
func readExternal(filename string, limit int, roots []string) (data []byte, err error) {
	if !validPath(filename, false) || !external(filename, roots) {
		return nil, ErrFile
	}
	physical, e := filepath.EvalSymlinks(filename)
	if e != nil || physical != filename {
		return nil, ErrFile
	}
	before, e := os.Lstat(filename)
	if e != nil || !safeFile(before) || before.Size() > int64(limit) {
		return nil, ErrFile
	}
	fd, e := syscall.Open(filename, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, ErrFile
	}
	f := os.NewFile(uintptr(fd), "send-input")
	if f == nil {
		_ = syscall.Close(fd)
		return nil, ErrFile
	}
	defer func() {
		if f.Close() != nil {
			data = nil
			err = ErrFile
		}
	}()
	opened, e := f.Stat()
	if e != nil || !sameFile(before, opened) {
		return nil, ErrFile
	}
	data, e = io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if e != nil || len(data) > limit || int64(len(data)) != before.Size() {
		return nil, ErrFile
	}
	after, e := f.Stat()
	if e != nil || !sameFile(before, after) {
		return nil, ErrFile
	}
	current, e := os.Lstat(filename)
	if e != nil || !sameFile(before, current) {
		return nil, ErrFile
	}
	physical, e = filepath.EvalSymlinks(filename)
	if e != nil || physical != filename {
		return nil, ErrFile
	}
	return data, nil
}

// LoadInputs reads only explicit profile, saved local-ready, and transport files.
// No source/retained bytes, Git, artifact inspection or process/network I/O occurs.
func LoadInputs(profileFile, machine, operationID, attemptID, readyFile, transportFile string) (Inputs, error) {
	if !start.ValidMachine(machine) || !uuid.MatchString(operationID) || !uuid.MatchString(attemptID) || operationID == attemptID {
		return Inputs{}, ErrRequest
	}
	pf, err := absolute(profileFile)
	if err != nil {
		return Inputs{}, err
	}
	rf, err := absolute(readyFile)
	if err != nil {
		return Inputs{}, err
	}
	tf, err := absolute(transportFile)
	if err != nil {
		return Inputs{}, err
	}
	p, err := start.LoadSelectedProfile(pf, machine)
	if err != nil {
		return Inputs{}, classified(ErrRequest, err)
	}
	if !external(pf, profileRoots(p)) {
		return Inputs{}, ErrFile
	}
	data, err := readExternal(tf, MaxConfigBytes, profileRoots(p))
	if err != nil {
		return Inputs{}, err
	}
	var c Config
	if !complete(data, &c) {
		return Inputs{}, ErrConfig
	}
	if err := c.Validate(p); err != nil {
		return Inputs{}, err
	}
	in := Inputs{Profile: p, OperationID: operationID, AttemptID: attemptID, Transport: c}
	roots := protectedRoots(in)
	if !external(pf, roots) || !external(tf, roots) || !external(rf, roots) {
		return Inputs{}, ErrFile
	}
	data, err = readExternal(rf, start.MaxPreviewBytes, roots)
	if err != nil {
		return Inputs{}, err
	}
	in.LocalReady, err = start.DecodeLocalReady(bytes.NewReader(data))
	if err != nil {
		return Inputs{}, errors.Join(ErrLocalReady, err)
	}
	if _, err := Preview(in); err != nil {
		return Inputs{}, err
	}
	return SnapshotInputs(in), nil
}

// LoadReview is bounded external-file acquisition only, never remote I/O.
func LoadReview(filename string, in Inputs) (Review, error) {
	if _, err := Preview(in); err != nil {
		return Review{}, err
	}
	in = SnapshotInputs(in)
	name, err := absolute(filename)
	if err != nil {
		return Review{}, err
	}
	data, err := readExternal(name, MaxReviewBytes, protectedRoots(in))
	if err != nil {
		return Review{}, err
	}
	return DecodeReview(bytes.NewReader(data))
}
