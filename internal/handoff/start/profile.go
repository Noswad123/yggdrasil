package start

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/strictjson"
)

var (
	profileIDPattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	profileHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func profileBounds() error { return errors.Join(ErrProfile, ErrBounds) }

// DecodeProfile accepts one complete, closed profile. Comparing the complete
// typed encoding also requires fields whose zero value might otherwise hide an
// omission. UseNumber preserves integer spellings and the full uint64 range.
func DecodeProfile(data []byte) (Profile, error) {
	if len(data) > MaxProfileBytes {
		return Profile{}, profileBounds()
	}
	var p Profile
	if err := strictjson.Decode(data, &p); err != nil {
		return Profile{}, ErrProfile
	}
	if err := p.Validate(); err != nil {
		return Profile{}, err
	}
	if !profileEncodingMatches(data, p) {
		return Profile{}, ErrProfile
	}
	return p, nil
}

// profileEncodingMatches requires every field (including empty arrays) and
// lossless integer spellings, independently of JSON whitespace and key order.
func profileEncodingMatches(data []byte, value any) bool {
	canonical, err := json.Marshal(value)
	if err != nil {
		return false
	}
	decodeValue := func(data []byte) (any, error) {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		var value any
		err := d.Decode(&value)
		return value, err
	}
	input, err := decodeValue(data)
	if err != nil {
		return false
	}
	typed, err := decodeValue(canonical)
	return err == nil && reflect.DeepEqual(input, typed)
}

// Validate checks explicit intent only: it does not inspect the filesystem,
// resolve hosts, read configuration or approve any operation.
func (p Profile) Validate() error {
	if len(p.Policy.Paths) > handoff.MaxFiles || len(p.Policy.Excluded) > handoff.MaxFiles {
		return profileBounds()
	}
	// Bound caller-built values before marshaling or allocating comparison keys.
	budget := MaxProfileBytes
	consume := func(s string) bool {
		if len(s) > budget {
			return false
		}
		budget -= len(s)
		return true
	}
	for _, s := range []string{p.Contract, p.ID, p.SourceDir, p.WorktreeParent,
		p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot,
		p.Remote.SSHHost, p.Remote.AddressFamily, p.Remote.Root} {
		if !consume(s) {
			return profileBounds()
		}
	}
	for _, list := range [][]string{p.Policy.Paths, p.Policy.Excluded} {
		for _, s := range list {
			if !consume(s) {
				return profileBounds()
			}
		}
	}
	if p.Contract != ProfileContract || p.Version != Version || p.Revision == 0 ||
		len(p.ID) > 64 || !profileIDPattern.MatchString(p.ID) {
		return ErrProfile
	}
	local := []string{p.SourceDir, p.WorktreeParent, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot}
	for _, root := range local {
		if err := validateProfileRoot(root); err != nil {
			return err
		}
	}
	if profileWithin(p.WorktreeParent, p.SourceDir) {
		return ErrProfile
	}
	// WorktreeParent may be an ancestor of SourceDir. The other roots must be
	// disjoint from both, including every possible future target beneath it.
	for i := 2; i < len(local); i++ {
		for j := 0; j < i; j++ {
			if profileOverlap(local[i], local[j]) {
				return ErrProfile
			}
		}
	}
	if !ValidMachine(p.Remote.SSHHost) {
		return ErrProfile
	}
	switch p.Remote.AddressFamily {
	case "auto", "ipv4", "ipv6":
	default:
		return ErrProfile
	}
	// Remote roots are POSIX paths in a separate namespace, not local roots.
	if err := validateProfileRoot(p.Remote.Root); err != nil {
		return err
	}
	if len(p.Policy.Paths) == 0 || p.Policy.Excluded == nil {
		return ErrProfile
	}
	for _, list := range [][]string{p.Policy.Paths, p.Policy.Excluded} {
		if err := handoff.ValidatePaths(list); err != nil {
			if errors.Is(err, handoff.ErrLimitExceeded) {
				return profileBounds()
			}
			return ErrProfile
		}
	}
	excluded := make(map[string]struct{}, len(p.Policy.Excluded))
	for _, name := range p.Policy.Excluded {
		key, err := handoff.PathKey(name)
		if err != nil {
			return ErrProfile
		}
		excluded[key] = struct{}{}
	}
	for _, name := range p.Policy.Paths {
		key, err := handoff.PathKey(name)
		if err != nil {
			return ErrProfile
		}
		for {
			if _, found := excluded[key]; found {
				return errors.Join(ErrProfile, ErrPolicy)
			}
			i := strings.LastIndexByte(key, '/')
			if i < 0 {
				break
			}
			key = key[:i]
		}
	}
	canonical, err := json.Marshal(p)
	if err != nil {
		return ErrProfile
	}
	if len(canonical) > MaxProfileBytes {
		return profileBounds()
	}
	return nil
}

func validateProfileRoot(root string) error {
	if len(root) > 4096 {
		return profileBounds()
	}
	if !utf8.ValidString(root) || !strings.HasPrefix(root, "/") || root == "/" ||
		path.Clean(root) != root || strings.ContainsRune(root, '\\') {
		return ErrProfile
	}
	for _, r := range root {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ErrProfile
		}
	}
	return nil
}

func profileWithin(candidate, root string) bool {
	// Conservative portable comparison only; never rewrite a path to open it.
	// In particular, differently cased aliases on a Mac cannot hide overlap.
	fold := cases.Fold()
	candidate = norm.NFC.String(fold.String(norm.NFC.String(candidate)))
	root = norm.NFC.String(fold.String(norm.NFC.String(root)))
	return candidate == root || strings.HasPrefix(candidate, root+"/")
}

func profileOverlap(a, b string) bool {
	return profileWithin(a, b) || profileWithin(b, a)
}

// Digest hashes validated typed JSON, never the original text or caller-sorted
// data. The profile remains intent, not an approval or a resource reservation.
func (p Profile) Digest() (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	return profileJSONDigest(p)
}

func (p Profile) PolicyDigest() (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	return profileJSONDigest(p.Policy)
}

func profileJSONDigest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", ErrProfile
	}
	if len(data) > MaxProfileBytes {
		return "", profileBounds()
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

// LoadProfile reads a bounded, owner-controlled regular file. Physical-spelling
// and before/after checks protect cooperating local use; ancestor inspection is
// not an atomic sandbox against hostile concurrent directory replacement.
func LoadProfile(filename string) (Profile, error) {
	return loadProfile(filename, DecodeProfile)
}

// loadProfile shares acquisition and location checks across external contracts.
// The decoder must validate and resolve to the unchanged internal v1 profile.
func loadProfile(filename string, decode func([]byte) (Profile, error)) (Profile, error) {
	if err := validateProfileRoot(filename); err != nil {
		return Profile{}, err
	}
	physical, err := filepath.EvalSymlinks(filename)
	if err != nil || physical != filename {
		return Profile{}, ErrProfile
	}
	before, err := os.Lstat(filename)
	if err != nil || !profileSafeFile(before) {
		return Profile{}, ErrProfile
	}
	if before.Size() > MaxProfileBytes {
		return Profile{}, profileBounds()
	}
	// These flags are available on the supported local Linux/Darwin platforms.
	// Lstat rejects static special files before open; NONBLOCK also avoids a FIFO
	// replacement hanging between inspection and open.
	fd, err := syscall.Open(filename, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Profile{}, ErrProfile
	}
	f := os.NewFile(uintptr(fd), filename)
	if f == nil {
		_ = syscall.Close(fd)
		return Profile{}, ErrProfile
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !profileSameFile(before, opened) {
		return Profile{}, ErrProfile
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxProfileBytes+1))
	if err != nil {
		return Profile{}, ErrProfile
	}
	if len(data) > MaxProfileBytes {
		return Profile{}, profileBounds()
	}
	after, err := f.Stat()
	if err != nil || !profileSameFile(before, after) || int64(len(data)) != before.Size() {
		return Profile{}, ErrProfile
	}
	current, err := os.Lstat(filename)
	if err != nil || !profileSameFile(before, current) {
		return Profile{}, ErrProfile
	}
	physical, err = filepath.EvalSymlinks(filename)
	if err != nil || physical != filename {
		return Profile{}, ErrProfile
	}
	p, err := decode(data)
	if err != nil {
		return Profile{}, err
	}
	for _, root := range []string{p.SourceDir, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot} {
		if profileWithin(filename, root) {
			return Profile{}, ErrProfile
		}
	}
	return p, nil
}

func profileSafeFile(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Size() < 0 ||
		info.Mode().Perm()&0022 != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

func profileSameFile(a, b os.FileInfo) bool {
	return profileSafeFile(a) && profileSafeFile(b) && os.SameFile(a, b) &&
		a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
}
