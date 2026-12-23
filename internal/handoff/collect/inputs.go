package collect

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

func collectAbsolute(p string) (string, error) {
	if p == "" || len(p) > 4096 {
		return "", ErrFile
	}
	a, err := filepath.Abs(p)
	if err != nil || !validCollectPath(a) {
		return "", ErrFile
	}
	return a, nil
}

// Lexical exclusion checks are valid only while every protected root keeps its
// physical spelling. Missing leaves are allowed; aliased ancestors are not.
// This samples metadata only and never adopts a resolved replacement root.
func collectPhysicalRoots(roots []string) error {
	for _, root := range roots {
		if !validCollectPath(root) {
			return ErrFile
		}
		physical, err := worktree.CanonicalPath(root)
		if err != nil || physical != root {
			return ErrFile
		}
	}
	return nil
}

func collectSafeFile(s os.FileInfo) bool {
	if s == nil || !s.Mode().IsRegular() || s.Size() < 0 || s.Mode().Perm()&0022 != 0 || s.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	t, ok := s.Sys().(*syscall.Stat_t)
	return ok && t.Uid == uint32(os.Geteuid()) && t.Nlink == 1
}

// Canonical stat proof excludes atime, which this reader may change itself.
// It is sampled local identity, not a contents digest or authentication.
func collectStatIdentity(s os.FileInfo) string {
	if !collectSafeFile(s) {
		return ""
	}
	t := s.Sys().(*syscall.Stat_t)
	v := reflect.ValueOf(t).Elem()
	var ctime any
	for _, n := range []string{"Ctim", "Ctimespec"} {
		if x := v.FieldByName(n); x.IsValid() {
			ctime = x.Interface()
			break
		}
	}
	if ctime == nil {
		return ""
	}
	return collectDigest(struct {
		Device uint64 `json:"device"`
		Inode  uint64 `json:"inode"`
		Owner  uint32 `json:"owner"`
		Group  uint32 `json:"group"`
		Mode   uint32 `json:"mode"`
		Links  uint64 `json:"links"`
		Size   int64  `json:"size"`
		Mtime  int64  `json:"mtime"`
		Ctime  any    `json:"ctime"`
	}{uint64(t.Dev), uint64(t.Ino), t.Uid, t.Gid, uint32(s.Mode()), uint64(t.Nlink), s.Size(), s.ModTime().UnixNano(), ctime})
}

// InspectStream never opens the body, even for an empty stream or special file.
func InspectStream(filename string) (StreamRef, error) {
	name, err := collectAbsolute(filename)
	if err != nil {
		return StreamRef{}, err
	}
	physical, err := filepath.EvalSymlinks(name)
	if err != nil || physical != name {
		return StreamRef{}, ErrFile
	}
	s, err := os.Lstat(name)
	if err != nil || !collectSafeFile(s) || s.Size() > maxStreamBytes {
		return StreamRef{}, ErrFile
	}
	id := collectStatIdentity(s)
	if id == "" {
		return StreamRef{}, ErrFile
	}
	return StreamRef{Path: name, Identity: id, Size: s.Size()}, nil
}

type checkedStream struct {
	file   *os.File
	ref    StreamRef
	closed bool
}

func (r *checkedStream) Read(p []byte) (int, error) { return r.file.Read(p) }
func (r *checkedStream) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	s, err := r.file.Stat()
	named, ne := InspectStream(r.ref.Path)
	ce := r.file.Close()
	if err != nil || ne != nil || ce != nil || collectStatIdentity(s) != r.ref.Identity || named != r.ref {
		return ErrStale
	}
	return nil
}

func openCollectStream(ref StreamRef) (io.ReadCloser, error) {
	current, err := InspectStream(ref.Path)
	if err != nil || current != ref {
		return nil, ErrStale
	}
	fd, err := syscall.Open(ref.Path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrFile
	}
	f := os.NewFile(uintptr(fd), "collect-input")
	if f == nil {
		_ = syscall.Close(fd)
		return nil, ErrFile
	}
	r := &checkedStream{file: f, ref: ref}
	s, err := f.Stat()
	named, ne := InspectStream(ref.Path)
	if err != nil || ne != nil || collectStatIdentity(s) != ref.Identity || named != ref {
		_ = r.Close()
		return nil, ErrStale
	}
	return r, nil
}

func readCollectInput(name string, limit int, roots []string) ([]byte, error) {
	if err := collectPhysicalRoots(roots); err != nil {
		return nil, err
	}
	if !collectExternal(name, roots) {
		return nil, ErrFile
	}
	ref, err := InspectStream(name)
	if err != nil {
		return nil, err
	}
	if ref.Size > int64(limit) {
		return nil, ErrBounds
	}
	r, err := openCollectStream(ref)
	if err != nil {
		return nil, err
	}
	data, re := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	ce := r.Close()
	if re != nil || ce != nil || len(data) > limit || int64(len(data)) != ref.Size {
		return nil, ErrFile
	}
	return data, nil
}

// LoadInputs acquires only explicitly selected bounded files and stream metadata.
// CanonicalPath permits an absent recovery root, but creates/proves nothing.
func LoadInputs(profileFile, machine, operationID, readyFile, policyFile, collectionFile, streamFile, recoveryRoot string) (Inputs, error) {
	if !start.ValidMachine(machine) || !collectUUID.MatchString(operationID) {
		return Inputs{}, ErrRequest
	}
	names := []string{profileFile, readyFile, policyFile, collectionFile, streamFile, recoveryRoot}
	for i := range names {
		var err error
		names[i], err = collectAbsolute(names[i])
		if err != nil {
			return Inputs{}, err
		}
	}
	// Fence the selected profile across LoadSelectedProfile's own bounded read.
	before, err := InspectStream(names[0])
	if err != nil {
		return Inputs{}, err
	}
	p, err := start.LoadSelectedProfile(names[0], machine)
	if err != nil {
		return Inputs{}, errors.Join(ErrRequest, safeError(err))
	}
	after, err := InspectStream(names[0])
	if err != nil || before != after {
		return Inputs{}, ErrStale
	}
	roots := append(collectRoots(p), names[5])
	if err := collectPhysicalRoots(roots); err != nil {
		return Inputs{}, err
	}
	for _, name := range names[:5] {
		if !collectExternal(name, roots) {
			return Inputs{}, ErrFile
		}
	}
	for _, root := range collectRoots(p) {
		if collectWithin(names[5], root) || collectWithin(root, names[5]) {
			return Inputs{}, ErrRequest
		}
	}
	in := Inputs{Profile: p, OperationID: operationID, RecoveryRoot: names[5]}
	data, err := readCollectInput(names[2], MaxPolicyBytes, roots)
	if err != nil {
		return Inputs{}, err
	}
	in.Policy, err = DecodePolicy(data, p)
	if err != nil {
		return Inputs{}, err
	}
	data, err = readCollectInput(names[1], start.MaxPreviewBytes, roots)
	if err != nil {
		return Inputs{}, err
	}
	in.LocalReady, err = start.DecodeLocalReady(bytes.NewReader(data))
	if err != nil {
		return Inputs{}, errors.Join(ErrLocalReady, safeError(err))
	}
	data, err = readCollectInput(names[3], handoff.MaxManifestBytes, roots)
	if err != nil {
		return Inputs{}, err
	}
	in.Collection, err = handoff.DecodeCollection(data)
	if err != nil {
		return Inputs{}, errors.Join(ErrRequest, safeError(err))
	}
	in.Stream, err = InspectStream(names[4])
	if err != nil {
		return Inputs{}, err
	}
	if _, err = Preview(in); err != nil {
		return Inputs{}, err
	}
	return in, nil
}
