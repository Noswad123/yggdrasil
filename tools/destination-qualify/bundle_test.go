package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testBundleELF(arch string) []byte {
	b := make([]byte, 120)
	copy(b, "\x7fELF\x02\x01\x01")
	o := binary.LittleEndian
	o.PutUint16(b[16:], 2)
	machine := uint16(62)
	if arch == "arm64" {
		machine = 183
	}
	o.PutUint16(b[18:], machine)
	o.PutUint32(b[20:], 1)
	o.PutUint64(b[32:], 64)
	o.PutUint16(b[52:], 64)
	o.PutUint16(b[54:], 56)
	o.PutUint16(b[56:], 1)
	o.PutUint32(b[64:], 1)
	o.PutUint32(b[68:], 5)
	o.PutUint64(b[96:], uint64(len(b)))
	o.PutUint64(b[104:], uint64(len(b)))
	return b
}

func testBundleSource() SourceMetadata {
	return SourceMetadata{
		Format:         "ygg.destination-qualification-source.v1",
		SourceSnapshot: SourceSnapshot{Commit: strings.Repeat("a", 40), Uncommitted: true},
		Compiler:       "go1.26.0",
		Inputs:         []SourceInput{{Path: "go.mod", Size: 0, SHA256: bundleDigest(nil)}},
	}
}

func testBundleJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testBundleWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// The parent test runner must supply a private, disk-backed TMPDIR. Never
// weaken the production ancestor checks to accommodate /tmp fixtures.
func testBundleDirectory(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux descriptor semantics required")
	}
	if os.Getenv("TMPDIR") == "" {
		t.Skip("parent must configure a private disk-backed TMPDIR")
	}
	dir := t.TempDir()
	for p := dir; ; p = filepath.Dir(p) {
		s, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !s.IsDir() || s.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 {
			t.Skip("TMPDIR ancestry is not a safe physical private path")
		}
		if p == "/" {
			break
		}
	}
	return dir
}

func testBundleFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := testBundleDirectory(t)
	for _, name := range bundleNames {
		b, mode := []byte(name+"\n"), os.FileMode(0600)
		switch name {
		case "SOURCE.json":
			b = testBundleJSON(t, testBundleSource())
		case "qualify-linux-amd64":
			b, mode = testBundleELF("amd64"), 0700
		case "qualify-linux-arm64":
			b, mode = testBundleELF("arm64"), 0700
		}
		testBundleWrite(t, filepath.Join(dir, name), b, mode)
	}
	return dir, testBundleManifest(t, dir)
}

func testBundleManifest(t *testing.T, dir string) string {
	t.Helper()
	m := manifest{Format: bundleFormat, Fixtures: append([]string(nil), fixtureIDs...), Members: []member{}}
	for _, name := range bundleNames {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		digest := bundleDigest(b)
		if name == "SOURCE.json" {
			m.SourceDigest = digest
		}
		m.Members = append(m.Members, member{Name: name, Size: int64(len(b)), SHA256: digest, Executable: strings.HasPrefix(name, "qualify-linux-")})
	}
	testBundleWrite(t, filepath.Join(dir, "manifest.json"), testBundleJSON(t, m), 0600)
	return m.SourceDigest
}

func testBundleVerify(t *testing.T, ctx context.Context, dir, digest, arch string) (bundleInfo, error) {
	t.Helper()
	executable := filepath.Join(dir, "qualify-linux-"+arch)
	return verifyBundleBound(ctx, dir, executable, arch, digest, func() (*os.File, error) { return os.Open(executable) })
}

func TestBundleValidSynthetic(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			dir, digest := testBundleFixture(t)
			got, err := testBundleVerify(t, context.Background(), dir, digest, arch)
			if err != nil {
				t.Fatal(err)
			}
			if got.SourceDigest != digest || got.BinaryDigest != bundleDigest(testBundleELF(arch)) {
				t.Fatalf("unexpected binding: %+v", got)
			}
		})
	}
}

func TestBundleRejectsLayoutAndMetadata(t *testing.T) {
	cases := []struct {
		name   string
		change func(*testing.T, string)
	}{
		{"foreign-report", func(t *testing.T, d string) { testBundleWrite(t, filepath.Join(d, "report.json"), []byte("{}"), 0600) }},
		{"selector", func(t *testing.T, d string) {
			testBundleWrite(t, filepath.Join(d, "qualify-linux"), []byte("selector"), 0700)
		}},
		{"missing", func(t *testing.T, d string) {
			if err := os.Remove(filepath.Join(d, "README.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"writable", func(t *testing.T, d string) {
			if err := os.Chmod(filepath.Join(d, "README.md"), 0660); err != nil {
				t.Fatal(err)
			}
		}},
		{"data-executable", func(t *testing.T, d string) {
			if err := os.Chmod(filepath.Join(d, "README.md"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"binary-not-executable", func(t *testing.T, d string) {
			if err := os.Chmod(filepath.Join(d, "qualify-linux-arm64"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory-writable", func(t *testing.T, d string) {
			if err := os.Chmod(d, 0770); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, d string) {
			p := filepath.Join(d, "README.md")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("GO_LICENSE.txt", p); err != nil {
				t.Fatal(err)
			}
		}},
		{"hardlink", func(t *testing.T, d string) {
			p := filepath.Join(d, "README.md")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(filepath.Join(d, "GO_LICENSE.txt"), p); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory-member", func(t *testing.T, d string) {
			p := filepath.Join(d, "README.md")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p, 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"changed-bytes", func(t *testing.T, d string) {
			testBundleWrite(t, filepath.Join(d, "README.md"), []byte("changed"), 0600)
		}},
		{"member-too-large", func(t *testing.T, d string) {
			if err := os.Truncate(filepath.Join(d, "README.md"), maxMember+1); err != nil {
				t.Fatal(err)
			}
		}},
		{"metadata-too-large", func(t *testing.T, d string) {
			if err := os.Truncate(filepath.Join(d, "SOURCE.json"), maxMetadata+1); err != nil {
				t.Fatal(err)
			}
		}},
		{"total-too-large", func(t *testing.T, d string) {
			for _, n := range []string{"README.md", "GO_LICENSE.txt"} {
				if err := os.Truncate(filepath.Join(d, n), maxMember); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, digest := testBundleFixture(t)
			tc.change(t, dir)
			info, err := testBundleVerify(t, context.Background(), dir, digest, "amd64")
			if !errors.Is(err, errBundle) || info != (bundleInfo{}) {
				t.Fatalf("accepted mutation: %+v, %v", info, err)
			}
		})
	}
}

func TestBundleStrictJSON(t *testing.T) {
	m := manifest{Format: bundleFormat, SourceDigest: strings.Repeat("a", 64), Fixtures: append([]string(nil), fixtureIDs...)}
	for _, n := range bundleNames {
		m.Members = append(m.Members, member{Name: n})
	}
	valid := testBundleJSON(t, m)
	cases := [][]byte{
		bytes.Replace(valid, []byte(`"format":`), []byte(`"Format":`), 1),
		bytes.Replace(valid, []byte(`"coordinator_enabled":false,`), nil, 1),
		bytes.Replace(valid, []byte(`"coordinator_enabled":false`), []byte(`"coordinator_enabled":null`), 1),
		bytes.Replace(valid, []byte(`"format":`), []byte(`"unknown":false,"format":`), 1),
		bytes.Replace(valid, []byte(`"format":`), []byte(`"format":"duplicate","format":`), 1),
		bytes.Replace(valid, []byte(`"size":0`), []byte(`"size":null`), 1),
		bytes.Replace(valid, []byte(`"size":0`), []byte(`"Size":0`), 1),
		append(append([]byte(nil), valid...), []byte(`{}`)...),
		[]byte(`null`),
		bytes.Repeat([]byte(" "), maxMetadata+1),
		[]byte(strings.Repeat("[", 9) + strings.Repeat("]", 9)),
	}
	var parsed manifest
	if err := bundleJSON(valid, &parsed); err != nil {
		t.Fatal(err)
	}
	for i, b := range cases {
		if err := bundleJSON(b, &parsed); err == nil {
			t.Errorf("accepted invalid JSON case %d", i)
		}
	}
	s := testBundleJSON(t, testBundleSource())
	for i, b := range [][]byte{
		bytes.Replace(s, []byte(`"source_snapshot":`), []byte(`"SourceSnapshot":`), 1),
		bytes.Replace(s, []byte(`"uncommitted":true`), []byte(`"uncommitted":null`), 1),
		bytes.Replace(s, []byte(`"commit":`), []byte(`"commit":"duplicate","commit":`), 1),
		bytes.Replace(s, []byte(`"size":0,`), nil, 1),
	} {
		var out SourceMetadata
		if err := bundleJSON(b, &out); err == nil {
			t.Errorf("accepted invalid source case %d", i)
		}
	}
}

func TestBundleManifestSemantics(t *testing.T) {
	mutations := []func(*manifest){
		func(m *manifest) { m.Format = "other" },
		func(m *manifest) { m.SourceDigest = strings.Repeat("0", 64) },
		func(m *manifest) { m.CoordinatorEnabled = true },
		func(m *manifest) { m.Fixtures[0], m.Fixtures[1] = m.Fixtures[1], m.Fixtures[0] },
		func(m *manifest) { m.Members[1] = m.Members[0] },
		func(m *manifest) { m.Members[0].Name = "manifest.json" },
		func(m *manifest) { m.Members[0].Size++ },
		func(m *manifest) { m.Members[0].Executable = true },
		func(m *manifest) { m.Members[0].SHA256 = strings.Repeat("0", 64) },
	}
	for i, mutate := range mutations {
		t.Run(string(rune('a'+i)), func(t *testing.T) {
			dir, digest := testBundleFixture(t)
			b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var m manifest
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			mutate(&m)
			testBundleWrite(t, filepath.Join(dir, "manifest.json"), testBundleJSON(t, m), 0600)
			if _, err := testBundleVerify(t, context.Background(), dir, digest, "amd64"); !errors.Is(err, errBundle) {
				t.Fatalf("accepted manifest mutation: %v", err)
			}
		})
	}
}

func TestBundleSourceValidation(t *testing.T) {
	valid := testBundleSource()
	if err := validateBundleSource(valid); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "/absolute", "../escape", "a/../b", "a//b", "./a", "a\\b", "a:b", "a b", "a\nb", "a.", "CON", "dir/LPT1.txt", strings.Repeat("a", 4097)} {
		s := testBundleSource()
		s.Inputs[0].Path = p
		if err := validateBundleSource(s); err == nil {
			t.Errorf("accepted path %q", p)
		}
	}
	mutations := []func(*SourceMetadata){
		func(s *SourceMetadata) { s.Format = "other" },
		func(s *SourceMetadata) { s.SourceSnapshot.Commit = strings.Repeat("g", 40) },
		func(s *SourceMetadata) { s.SourceSnapshot.Uncommitted = false },
		func(s *SourceMetadata) { s.Compiler = strings.Repeat("x", 257) },
		func(s *SourceMetadata) { s.Compiler = "go\ncompiler" },
		func(s *SourceMetadata) { s.Inputs[0].Size = -1 },
		func(s *SourceMetadata) { s.Inputs[0].SHA256 = "bad" },
		func(s *SourceMetadata) { s.Inputs = append(s.Inputs, s.Inputs[0]) },
		func(s *SourceMetadata) { s.Inputs = nil },
	}
	for i, mutate := range mutations {
		s := testBundleSource()
		mutate(&s)
		if err := validateBundleSource(s); err == nil {
			t.Errorf("accepted source mutation %d", i)
		}
	}
	// Rebinding the private seam must not bypass record validation.
	t.Run("bound-invalid-source", func(t *testing.T) {
		dir, _ := testBundleFixture(t)
		s := testBundleSource()
		s.SourceSnapshot.Uncommitted = false
		testBundleWrite(t, filepath.Join(dir, "SOURCE.json"), testBundleJSON(t, s), 0600)
		digest := testBundleManifest(t, dir)
		if _, err := testBundleVerify(t, context.Background(), dir, digest, "amd64"); !errors.Is(err, errBundle) {
			t.Fatalf("accepted invalid source: %v", err)
		}
	})
}

func TestBundleELFValidation(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		if err := bundleELF(testBundleELF(arch), arch); err != nil {
			t.Fatal(err)
		}
	}
	mutations := []func([]byte){
		func(b []byte) { b[4] = 1 },
		func(b []byte) { b[5] = 2 },
		func(b []byte) { binary.LittleEndian.PutUint16(b[52:], 0) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[16:], 1) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[18:], 183) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[56:], 129) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[56:], 0xffff) },
		func(b []byte) { binary.LittleEndian.PutUint64(b[32:], ^uint64(0)) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[64:], 2) },
		func(b []byte) { binary.LittleEndian.PutUint32(b[64:], 3) },
		func(b []byte) { binary.LittleEndian.PutUint64(b[96:], 121) },
	}
	for i, mutate := range mutations {
		b := testBundleELF("amd64")
		mutate(b)
		if err := bundleELF(b, "amd64"); err == nil {
			t.Errorf("accepted ELF mutation %d", i)
		}
	}
	b := testBundleELF("amd64")
	binary.LittleEndian.PutUint16(b[16:], 3)
	if err := bundleELF(b, "amd64"); err != nil {
		t.Fatalf("static ET_DYN rejected: %v", err)
	}
	if err := bundleELF([]byte("short"), "amd64"); err == nil {
		t.Fatal("accepted short ELF")
	}
	t.Run("unselected-binary", func(t *testing.T) {
		dir, _ := testBundleFixture(t)
		bad := testBundleELF("arm64")
		binary.LittleEndian.PutUint32(bad[64:], 3)
		testBundleWrite(t, filepath.Join(dir, "qualify-linux-arm64"), bad, 0700)
		digest := testBundleManifest(t, dir)
		if _, err := testBundleVerify(t, context.Background(), dir, digest, "amd64"); !errors.Is(err, errBundle) {
			t.Fatalf("accepted unselected dynamic binary: %v", err)
		}
	})
	t.Run("unselected-header-size", func(t *testing.T) {
		dir, _ := testBundleFixture(t)
		bad := testBundleELF("arm64")
		binary.LittleEndian.PutUint16(bad[52:], 63)
		testBundleWrite(t, filepath.Join(dir, "qualify-linux-arm64"), bad, 0700)
		digest := testBundleManifest(t, dir)
		if _, err := testBundleVerify(t, context.Background(), dir, digest, "amd64"); !errors.Is(err, errBundle) {
			t.Fatal("accepted malformed unselected ELF header", err)
		}
	})
}

func TestBundleSelfAndBinding(t *testing.T) {
	dir, digest := testBundleFixture(t)
	executable := filepath.Join(dir, "qualify-linux-amd64")
	for _, binding := range []string{"", strings.Repeat("g", 64), strings.Repeat("0", 64)} {
		if _, err := testBundleVerify(t, context.Background(), dir, binding, "amd64"); !errors.Is(err, errBundle) {
			t.Fatalf("accepted invalid binding: %v", err)
		}
	}
	if _, err := testBundleVerify(t, context.Background(), dir, digest, "386"); !errors.Is(err, errBundle) {
		t.Fatalf("accepted architecture: %v", err)
	}
	if _, err := verifyBundleBound(nil, dir, executable, "amd64", digest, bundleSelf); !errors.Is(err, errBundle) {
		t.Fatalf("accepted nil context: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testBundleVerify(t, ctx, dir, digest, "amd64"); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	other := filepath.Join(testBundleDirectory(t), "same-bytes")
	testBundleWrite(t, other, testBundleELF("amd64"), 0700)
	if _, err := verifyBundleBound(context.Background(), dir, executable, "amd64", digest, func() (*os.File, error) { return os.Open(other) }); !errors.Is(err, errBundle) {
		t.Fatalf("accepted different current image inode: %v", err)
	}
	if _, err := verifyBundleBound(context.Background(), dir, filepath.Join(dir, "qualify-linux-arm64"), "amd64", digest, func() (*os.File, error) { return os.Open(executable) }); !errors.Is(err, errBundle) {
		t.Fatalf("accepted wrong executable path: %v", err)
	}
	// Introduce a foreign report only after all member bytes have been read.
	if _, err := verifyBundleBound(context.Background(), dir, executable, "amd64", digest, func() (*os.File, error) {
		testBundleWrite(t, filepath.Join(dir, "report.json"), []byte("{}"), 0600)
		return os.Open(executable)
	}); !errors.Is(err, errBundle) {
		t.Fatalf("accepted directory mutation during verification: %v", err)
	}
}

func TestBundleMetadataPolicy(t *testing.T) {
	s := bundleStamp{UID: bundleEUID(), Mode: 0100600, Links: 1}
	if !bundleSafeFile(s, false) {
		t.Fatal("safe file rejected")
	}
	for _, mode := range []uint32{0100660, 0100602, 0100700, 0104600, 0102600, 0101600, 0010600, 0040600} {
		x := s
		x.Mode = mode
		if bundleSafeFile(x, false) {
			t.Errorf("accepted file mode %o", mode)
		}
	}
	x := s
	x.Links = 2
	if bundleSafeFile(x, false) {
		t.Fatal("accepted multiple links")
	}
	x = s
	x.UID++
	if bundleSafeFile(x, false) {
		t.Fatal("accepted foreign ownership")
	}
	x = s
	x.Mode = 0100700
	if !bundleSafeFile(x, true) {
		t.Fatal("safe executable rejected")
	}
}

func TestBundleRejectsLinkedDirectory(t *testing.T) {
	dir, digest := testBundleFixture(t)
	alias := filepath.Join(testBundleDirectory(t), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := testBundleVerify(t, context.Background(), alias, digest, "amd64"); !errors.Is(err, errBundle) {
		t.Fatalf("accepted linked bundle directory: %v", err)
	}
}

func TestBundleRejectsNamedReplacement(t *testing.T) {
	dir, digest := testBundleFixture(t)
	executable := filepath.Join(dir, "qualify-linux-amd64")
	_, err := verifyBundleBound(context.Background(), dir, executable, "amd64", digest, func() (*os.File, error) {
		// Keep the old inode pinned as the simulated current image, then replace
		// its named binding with identical bytes and permissions.
		f, err := os.Open(executable)
		if err != nil {
			return nil, err
		}
		if err := os.Remove(executable); err != nil {
			if closeErr := f.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			t.Fatal(err)
		}
		testBundleWrite(t, executable, testBundleELF("amd64"), 0700)
		return f, nil
	})
	if !errors.Is(err, errBundle) {
		t.Fatalf("accepted replaced executable binding: %v", err)
	}
}

func TestBundleBoundedReadAndHash(t *testing.T) {
	dir := testBundleDirectory(t)
	p := filepath.Join(dir, "data")
	testBundleWrite(t, p, []byte("four"), 0600)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := bundleRead(context.Background(), f, 3); !errors.Is(err, errBundle) {
		t.Fatalf("accepted excess actual size: %v", err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := bundleRead(context.Background(), f, 5); !errors.Is(err, errBundle) {
		t.Fatalf("accepted short actual size: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := bundleHash(ctx, make([]byte, 64<<10)); !errors.Is(err, context.Canceled) {
		t.Fatalf("hash ignored cancellation: %v", err)
	}
	if _, err := bundleRead(ctx, f, 4); !errors.Is(err, context.Canceled) {
		t.Fatalf("read ignored cancellation: %v", err)
	}
}
