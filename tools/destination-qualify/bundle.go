package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SourceMetadata is the complete SOURCE.json wire contract. Inputs describe
// source bytes, not paths to be opened on the qualification machine.
type SourceMetadata struct {
	Format         string         `json:"format"`
	SourceSnapshot SourceSnapshot `json:"source_snapshot"`
	Compiler       string         `json:"compiler"`
	Inputs         []SourceInput  `json:"inputs"`
}

type SourceSnapshot struct {
	Commit      string `json:"commit"`
	Uncommitted bool   `json:"uncommitted"`
}

type SourceInput struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type bundleStamp struct {
	Dev, Ino                                   uint64
	UID, GID, Mode                             uint32
	Links                                      uint64
	Size, MtimeSec, MtimeNS, CtimeSec, CtimeNS int64
}

var bundleNames = [...]string{"SOURCE.json", "README.md", "THIRD_PARTY_NOTICES.md", "GO_LICENSE.txt", "qualify-linux-amd64", "qualify-linux-arm64"}

// verifyBundle establishes consistency with the compiled source binding, not
// publisher authenticity. An archive checksum is a separate delivery artifact.
func verifyBundle(ctx context.Context, dir, executable, arch string) (bundleInfo, error) {
	return verifyBundleBound(ctx, dir, executable, arch, expectedSourceDigest, bundleSelf)
}

// The binding and self-image seam are per call and private; production never
// accepts them from a flag, environment variable, or bundle metadata.
func verifyBundleBound(ctx context.Context, dir, executable, arch, sourceDigest string, self func() (*os.File, error)) (info bundleInfo, err error) {
	defer func() {
		if err != nil {
			info = bundleInfo{}
			err = fmt.Errorf("%w: %w", errBundle, err)
		}
	}()
	if ctx == nil || self == nil || !bundleHex(sourceDigest, 64) || (arch != "amd64" && arch != "arm64") {
		return info, errBundle
	}
	if err = ctx.Err(); err != nil {
		return info, err
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !filepath.IsAbs(executable) || filepath.Clean(executable) != executable || executable != filepath.Join(dir, "qualify-linux-"+arch) {
		return info, errBundle
	}
	var files []*os.File
	defer func() {
		for i := len(files) - 1; i >= 0; i-- {
			if e := files[i].Close(); e != nil && err == nil {
				err = e
			}
		}
	}()
	var stamps []bundleStamp
	var names []string
	root, e := bundleOpenAt(nil, "/", true)
	if e != nil {
		return info, e
	}
	files = append(files, root)
	st, e := bundleStat(root)
	if e != nil || !bundleSafeDir(st) {
		return info, errBundle
	}
	stamps = append(stamps, st)
	if dir != "/" {
		for _, part := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
			f, e := bundleOpenAt(files[len(files)-1], part, true)
			if e != nil {
				return info, e
			}
			files = append(files, f)
			names = append(names, part)
			s, e := bundleStat(f)
			if e != nil || !bundleSafeDir(s) {
				return info, errBundle
			}
			stamps = append(stamps, s)
		}
	}
	directory := files[len(files)-1]
	if stamps[len(stamps)-1].UID != bundleEUID() {
		return info, errBundle
	}
	dirCount := len(files)
	listing, e := directory.Readdirnames(9)
	if e != nil && e != io.EOF {
		return info, e
	}
	wanted := map[string]bool{"manifest.json": true}
	for _, n := range bundleNames {
		wanted[n] = true
	}
	if len(listing) != len(wanted) {
		return info, errBundle
	}
	for _, n := range listing {
		if !wanted[n] {
			return info, errBundle
		}
		delete(wanted, n)
	}
	data := make(map[string][]byte)
	digests := make(map[string]string)
	ids := make(map[string]bundleStamp)
	var total int64
	// Open and validate metadata before reading any member bytes.
	ordered := append([]string{"manifest.json"}, bundleNames[:]...)
	for _, name := range ordered {
		f, e := bundleOpenAt(directory, name, false)
		if e != nil {
			return info, e
		}
		files = append(files, f)
		s, e := bundleStat(f)
		isBinary := strings.HasPrefix(name, "qualify-linux-")
		if e != nil || !bundleSafeFile(s, isBinary) || s.Size > maxMember {
			return info, errBundle
		}
		if (name == "manifest.json" || name == "SOURCE.json") && s.Size > maxMetadata {
			return info, errBundle
		}
		total += s.Size
		if total > maxBundle {
			return info, errBundle
		}
		ids[name] = s
	}
	for i, name := range ordered {
		b, e := bundleRead(ctx, files[dirCount+i], ids[name].Size)
		if e != nil {
			return info, e
		}
		data[name] = b
		digest, e := bundleHash(ctx, b)
		if e != nil {
			return info, e
		}
		digests[name] = digest
	}
	var m manifest
	if e := bundleJSON(data["manifest.json"], &m); e != nil {
		return info, e
	}
	if m.Format != bundleFormat || m.SourceDigest != sourceDigest || m.CoordinatorEnabled || len(m.Fixtures) != len(fixtureIDs) || len(m.Members) != len(bundleNames) {
		return info, errBundle
	}
	for i, id := range fixtureIDs {
		if m.Fixtures[i] != id {
			return info, errBundle
		}
	}
	seen := map[string]bool{}
	for _, entry := range m.Members {
		b, ok := data[entry.Name]
		if !ok || entry.Name == "manifest.json" || seen[entry.Name] || entry.Size != int64(len(b)) || entry.SHA256 != digests[entry.Name] || entry.Executable != strings.HasPrefix(entry.Name, "qualify-linux-") {
			return info, errBundle
		}
		seen[entry.Name] = true
	}
	if digests["SOURCE.json"] != sourceDigest {
		return info, errBundle
	}
	var source SourceMetadata
	if e := bundleJSON(data["SOURCE.json"], &source); e != nil {
		return info, e
	}
	if e := validateBundleSource(source); e != nil {
		return info, e
	}
	for _, a := range []string{"amd64", "arm64"} {
		if e := bundleELF(data["qualify-linux-"+a], a); e != nil {
			return info, e
		}
	}
	image, e := self()
	if e != nil {
		return info, e
	}
	files = append(files, image)
	selected := "qualify-linux-" + arch
	s, e := bundleStat(image)
	if e != nil || s != ids[selected] {
		return info, errBundle
	}
	b, e := bundleRead(ctx, image, s.Size)
	if e != nil {
		return info, e
	}
	imageDigest, e := bundleHash(ctx, b)
	if e != nil {
		return info, e
	}
	if imageDigest != digests[selected] {
		return info, errBundle
	}
	after, e := bundleStat(image)
	if e != nil || after != s {
		return info, errBundle
	}
	// Recheck pinned metadata and every parent/name binding, excluding atime.
	for i := 0; i < dirCount; i++ {
		s, e := bundleStat(files[i])
		if e != nil || s != stamps[i] {
			return info, errBundle
		}
		if i > 0 {
			if e := bundleBinding(files[i-1], names[i-1], s, true); e != nil {
				return info, e
			}
		}
	}
	for i, name := range ordered {
		s, e := bundleStat(files[dirCount+i])
		if e != nil || s != ids[name] {
			return info, errBundle
		}
		if e := bundleBinding(directory, name, s, false); e != nil {
			return info, e
		}
	}
	if err = ctx.Err(); err != nil {
		return info, err
	}
	return bundleInfo{SourceDigest: sourceDigest, BinaryDigest: imageDigest}, nil
}

func bundleBinding(parent *os.File, name string, expected bundleStamp, directory bool) (err error) {
	f, err := bundleOpenAt(parent, name, directory)
	if err != nil {
		return err
	}
	defer func() {
		if e := f.Close(); err == nil {
			err = e
		}
	}()
	s, err := bundleStat(f)
	if err != nil {
		return err
	}
	if s != expected {
		return errBundle
	}
	return nil
}

func bundleSafeDir(s bundleStamp) bool {
	return s.Mode&0170000 == 0040000 && s.Mode&07022 == 0 && (s.UID == 0 || s.UID == bundleEUID())
}
func bundleSafeFile(s bundleStamp, executable bool) bool {
	if s.Mode&0170000 != 0100000 || s.UID != bundleEUID() || s.Links != 1 || s.Size < 0 || s.Mode&07022 != 0 {
		return false
	}
	if executable {
		return s.Mode&0100 != 0
	}
	return s.Mode&0111 == 0
}

func bundleRead(ctx context.Context, f *os.File, size int64) ([]byte, error) {
	if size < 0 || size > maxMember {
		return nil, errBundle
	}
	b := make([]byte, 0, int(size))
	var chunk [32 << 10]byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := f.Read(chunk[:])
		if int64(len(b))+int64(n) > size {
			return nil, errBundle
		}
		b = append(b, chunk[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, io.ErrNoProgress
		}
	}
	if int64(len(b)) != size {
		return nil, errBundle
	}
	return b, nil
}

func bundleDigest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func bundleHash(ctx context.Context, b []byte) (string, error) {
	h := sha256.New()
	for len(b) > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n := min(len(b), 32<<10)
		if _, err := h.Write(b[:n]); err != nil {
			return "", err
		}
		b = b[n:]
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func bundleHex(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Decode exact object keys before typed decoding: encoding/json alone accepts
// duplicate keys, case aliases, missing fields, and null scalar values.
func bundleJSON(b []byte, out any) error {
	if len(b) > maxMetadata {
		return errBundle
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var value func() (any, error)
	value = func() (any, error) {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, errBundle
		}
		switch t {
		case json.Delim('{'):
			m := map[string]any{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return nil, e
				}
				key, ok := k.(string)
				if !ok {
					return nil, errBundle
				}
				if _, ok := m[key]; ok {
					return nil, errBundle
				}
				v, e := value()
				if e != nil {
					return nil, e
				}
				m[key] = v
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return nil, errBundle
			}
			return m, nil
		case json.Delim('['):
			var a []any
			for d.More() {
				v, e := value()
				if e != nil {
					return nil, e
				}
				a = append(a, v)
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return nil, errBundle
			}
			return a, nil
		default:
			if _, ok := t.(json.Delim); ok {
				return nil, errBundle
			}
			return t, nil
		}
	}
	// Bound nesting independently of the JSON parser's own limit.
	depth := 0
	quoted, escaped := false, false
	for _, c := range b {
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
			}
			continue
		}
		if c == '"' {
			quoted = true
		}
		if c == '{' || c == '[' {
			depth++
			if depth > 8 {
				return errBundle
			}
		}
		if c == '}' || c == ']' {
			depth--
		}
	}
	v, err := value()
	if err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errBundle
	}
	keys := func(v any, names ...string) (map[string]any, bool) {
		m, ok := v.(map[string]any)
		if !ok || len(m) != len(names) {
			return nil, false
		}
		for _, n := range names {
			if _, ok := m[n]; !ok {
				return nil, false
			}
		}
		return m, true
	}
	switch out.(type) {
	case *manifest:
		m, ok := keys(v, "format", "source_digest", "fixtures", "coordinator_enabled", "members")
		if !ok {
			return errBundle
		}
		a, ok := m["members"].([]any)
		if !ok || len(a) != 6 {
			return errBundle
		}
		for _, e := range a {
			if _, ok := keys(e, "name", "size", "sha256", "executable"); !ok {
				return errBundle
			}
		}
	case *SourceMetadata:
		m, ok := keys(v, "format", "source_snapshot", "compiler", "inputs")
		if !ok {
			return errBundle
		}
		if _, ok := keys(m["source_snapshot"], "commit", "uncommitted"); !ok {
			return errBundle
		}
		a, ok := m["inputs"].([]any)
		if !ok || len(a) == 0 || len(a) > 256 {
			return errBundle
		}
		for _, e := range a {
			if _, ok := keys(e, "path", "size", "sha256"); !ok {
				return errBundle
			}
		}
	default:
		return errBundle
	}
	return json.Unmarshal(b, out)
}

func validateBundleSource(s SourceMetadata) error {
	if s.Format != "ygg.destination-qualification-source.v1" || !bundleHex(s.SourceSnapshot.Commit, 40) || !s.SourceSnapshot.Uncommitted || len(s.Compiler) == 0 || len(s.Compiler) > 256 || len(s.Inputs) == 0 || len(s.Inputs) > 256 {
		return errBundle
	}
	for _, c := range s.Compiler {
		if c < 32 || c > 126 {
			return errBundle
		}
	}
	previous := ""
	for _, input := range s.Inputs {
		if len(input.Path) == 0 || len(input.Path) > 4096 || input.Path <= previous || input.Size < 0 || !bundleHex(input.SHA256, 64) {
			return errBundle
		}
		for _, part := range strings.Split(input.Path, "/") {
			if part == "" || part == "." || part == ".." || strings.HasSuffix(part, ".") {
				return errBundle
			}
			for _, c := range part {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
					return errBundle
				}
			}
			base := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
			if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9' {
				return errBundle
			}
		}
		previous = input.Path
	}
	return nil
}

func bundleELF(b []byte, arch string) error {
	if len(b) < 64 || len(b) > maxMember || !bytes.Equal(b[:4], []byte{0x7f, 'E', 'L', 'F'}) || b[4] != byte(elf.ELFCLASS64) || b[5] != byte(elf.ELFDATA2LSB) || b[6] != 1 {
		return errBundle
	}
	order := binary.LittleEndian
	count := order.Uint16(b[56:58])
	offset := order.Uint64(b[32:40])
	if count == 0 || count > 128 || order.Uint16(b[52:54]) != 64 || order.Uint16(b[54:56]) != 56 || offset < 64 || offset > uint64(len(b)) || uint64(count)*56 > uint64(len(b))-offset {
		return errBundle
	}
	// Ignore section headers entirely: qualification needs only bounded program
	// headers, not potentially attacker-sized debug or symbol tables.
	header := append([]byte(nil), b...)
	clear(header[40:48])
	clear(header[58:64])
	f, err := elf.NewFile(bytes.NewReader(header))
	if err != nil {
		return err
	}
	machine := elf.EM_X86_64
	if arch == "arm64" {
		machine = elf.EM_AARCH64
	} else if arch != "amd64" {
		return errBundle
	}
	if f.Class != elf.ELFCLASS64 || f.Machine != machine || f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return errBundle
	}
	load := false
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC || p.Off > uint64(len(b)) || p.Filesz > uint64(len(b))-p.Off {
			return errBundle
		}
		if p.Type == elf.PT_LOAD {
			load = true
		}
	}
	if !load {
		return errBundle
	}
	return f.Close()
}
