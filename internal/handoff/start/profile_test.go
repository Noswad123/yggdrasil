package start

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"yggdrasil/internal/handoff"
)

func testProfile() Profile {
	return Profile{
		Contract: ProfileContract, Version: Version, ID: "review-local", Revision: 1,
		SourceDir: "/fixture/source with spaces", WorktreeParent: "/fixture/worktrees",
		OperationRoot: "/fixture/operations", LifecycleStateRoot: "/fixture/state",
		LifecycleDataRoot: "/fixture/data",
		Remote:            Remote{SSHHost: "review_host-1.example", AddressFamily: "auto", Root: "/fixture/data"},
		Policy:            Policy{Paths: []string{"README.md", "src/main.go"}, Excluded: []string{}},
	}
}

func profileTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func requireProfileError(t *testing.T, err, category error) {
	t.Helper()
	if !errors.Is(err, ErrProfile) || !errors.Is(err, category) {
		t.Fatalf("got %v; want ErrProfile and %v", err, category)
	}
}

func TestProfileDecodeAndDigests(t *testing.T) {
	p := testProfile()
	p.Revision = ^uint64(0)
	data := profileTestJSON(t, p)
	decoded, err := DecodeProfile(data)
	if err != nil || !reflect.DeepEqual(decoded, p) {
		t.Fatalf("round trip: %v, %v", decoded, err)
	}
	before := append([]byte(nil), data...)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		t.Fatal(err)
	}
	other, err := DecodeProfile(pretty.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []bool{false, true} {
		var value any = p
		var got, alternate string
		if policy {
			value = p.Policy
			got, err = p.PolicyDigest()
			alternate, _ = other.PolicyDigest()
		} else {
			got, err = p.Digest()
			alternate, _ = other.Digest()
		}
		want := sha256.Sum256(profileTestJSON(t, value))
		if err != nil || got != hex.EncodeToString(want[:]) || alternate != got {
			t.Fatalf("policy=%v: digest %q, alternate %q, error %v", policy, got, alternate, err)
		}
	}
	if !bytes.Equal(data, before) || !reflect.DeepEqual(p, decoded) {
		t.Fatal("decoding or hashing mutated input")
	}
	// Policy digests are source-relative, independent of machine root intent.
	q := p
	q.SourceDir = "/another/source"
	a, _ := p.PolicyDigest()
	b, err := q.PolicyDigest()
	if err != nil || a != b {
		t.Fatal("root spelling changed policy digest", err)
	}
	a, _ = p.Digest()
	b, err = q.Digest()
	if err != nil || a == b {
		t.Fatal("profile digest failed to bind local roots", err)
	}
}

func TestProfileRequiresEveryField(t *testing.T) {
	data := profileTestJSON(t, testProfile())
	var base map[string]json.RawMessage
	if err := json.Unmarshal(data, &base); err != nil {
		t.Fatal(err)
	}
	for field := range base {
		t.Run(field, func(t *testing.T) {
			var object map[string]json.RawMessage
			_ = json.Unmarshal(data, &object)
			delete(object, field)
			_, err := DecodeProfile(profileTestJSON(t, object))
			requireProfileError(t, err, ErrProfile)
		})
	}
	for _, group := range []string{"remote", "policy"} {
		var nested map[string]json.RawMessage
		_ = json.Unmarshal(base[group], &nested)
		for field := range nested {
			t.Run(group+"/"+field, func(t *testing.T) {
				var object, child map[string]json.RawMessage
				_ = json.Unmarshal(data, &object)
				_ = json.Unmarshal(object[group], &child)
				delete(child, field)
				object[group] = profileTestJSON(t, child)
				_, err := DecodeProfile(profileTestJSON(t, object))
				requireProfileError(t, err, ErrProfile)
			})
		}
	}
}

func TestProfileStrictJSON(t *testing.T) {
	base := string(profileTestJSON(t, testProfile()))
	cases := map[string]string{
		"duplicate":      strings.Replace(base, `"version":1`, `"version":1,"version":1`, 1),
		"case":           strings.Replace(base, `"version"`, `"Version"`, 1),
		"unknown":        strings.Replace(base, `"version":1`, `"version":1,"approved":false`, 1),
		"nested unknown": strings.Replace(base, `"ssh_host":`, `"password":"no","ssh_host":`, 1),
		"null":           strings.Replace(base, `"excluded":[]`, `"excluded":null`, 1),
		"trailing":       base + `{}`,
		"invalid UTF8":   strings.Replace(base, "review-local", "bad\xff", 1),
		"surrogate":      strings.Replace(base, "review-local", `\ud800`, 1),
	}
	for _, field := range []string{"version", "revision"} {
		for _, spelling := range []string{"1.0", "1e0", "1E+0", "-0", "01", "18446744073709551616", `"1"`} {
			cases[field+"/"+spelling] = strings.Replace(base, `"`+field+`":1`, `"`+field+`":`+spelling, 1)
		}
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeProfile([]byte(data))
			requireProfileError(t, err, ErrProfile)
		})
	}
	_, err := DecodeProfile(bytes.Repeat([]byte(" "), MaxProfileBytes+1))
	requireProfileError(t, err, ErrBounds)
}

func TestProfileValidation(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Profile)
		want error
	}{
		{"contract", func(p *Profile) { p.Contract += ".other" }, ErrProfile},
		{"version", func(p *Profile) { p.Version = 0 }, ErrProfile},
		{"revision", func(p *Profile) { p.Revision = 0 }, ErrProfile},
		{"id case", func(p *Profile) { p.ID = "Review" }, ErrProfile},
		{"id unsafe", func(p *Profile) { p.ID = "../review" }, ErrProfile},
		{"id long", func(p *Profile) { p.ID = strings.Repeat("a", 65) }, ErrProfile},
		{"paths nil", func(p *Profile) { p.Policy.Paths = nil }, ErrProfile},
		{"paths empty", func(p *Profile) { p.Policy.Paths = []string{} }, ErrProfile},
		{"excluded nil", func(p *Profile) { p.Policy.Excluded = nil }, ErrProfile},
		{"unsorted", func(p *Profile) { p.Policy.Paths = []string{"z", "a"} }, ErrProfile},
		{"excluded unsorted", func(p *Profile) { p.Policy.Excluded = []string{"z", "a"} }, ErrProfile},
		{"glob", func(p *Profile) { p.Policy.Paths = []string{"src/*"} }, ErrProfile},
		{"absolute selection", func(p *Profile) { p.Policy.Paths = []string{"/src"} }, ErrProfile},
		{"traversal", func(p *Profile) { p.Policy.Paths = []string{"../src"} }, ErrProfile},
		{"duplicate", func(p *Profile) { p.Policy.Paths = []string{"a", "a"} }, ErrProfile},
		{"portable collision", func(p *Profile) { p.Policy.Paths = []string{"A", "a"} }, ErrProfile},
		{"too many", func(p *Profile) { p.Policy.Paths = make([]string, handoff.MaxFiles+1) }, ErrBounds},
		{"too many exclusions", func(p *Profile) { p.Policy.Excluded = make([]string, handoff.MaxFiles+1) }, ErrBounds},
		{"path bound", func(p *Profile) { p.Policy.Paths = []string{strings.Repeat("a", handoff.MaxPathBytes+1)} }, ErrBounds},
		{"root bound", func(p *Profile) { p.SourceDir = "/" + strings.Repeat("s", 4096) }, ErrBounds},
		{"aggregate bound", func(p *Profile) { p.Policy.Paths = []string{strings.Repeat("x", MaxProfileBytes)} }, ErrBounds},
		{"host option", func(p *Profile) { p.Remote.SSHHost = "-oProxyCommand=bad" }, ErrProfile},
		{"host user", func(p *Profile) { p.Remote.SSHHost = "user@host" }, ErrProfile},
		{"host colon", func(p *Profile) { p.Remote.SSHHost = "host:22" }, ErrProfile},
		{"host args", func(p *Profile) { p.Remote.SSHHost = "host arg" }, ErrProfile},
		{"host long", func(p *Profile) { p.Remote.SSHHost = strings.Repeat("h", 129) }, ErrProfile},
		{"family", func(p *Profile) { p.Remote.AddressFamily = "IPv4" }, ErrProfile},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := testProfile()
			tc.edit(&p)
			before := profileTestJSON(t, p)
			requireProfileError(t, p.Validate(), tc.want)
			_, err := p.Digest()
			requireProfileError(t, err, tc.want)
			_, err = p.PolicyDigest()
			requireProfileError(t, err, tc.want)
			if !bytes.Equal(before, profileTestJSON(t, p)) {
				t.Fatal("validation or digest mutated input")
			}
		})
	}
}

func TestProfileRoots(t *testing.T) {
	setters := []func(*Profile, string){
		func(p *Profile, s string) { p.SourceDir = s },
		func(p *Profile, s string) { p.WorktreeParent = s },
		func(p *Profile, s string) { p.OperationRoot = s },
		func(p *Profile, s string) { p.LifecycleStateRoot = s },
		func(p *Profile, s string) { p.LifecycleDataRoot = s },
		func(p *Profile, s string) { p.Remote.Root = s },
	}
	for _, set := range setters {
		for _, root := range []string{"", "/", "relative", "//host/path", "/a/../b", "/a/./b", "/a/", `C:\a`, `/a\b`, "/a\x00b", "/a\nb", "/a\u200db", "/a\xff"} {
			p := testProfile()
			set(&p, root)
			requireProfileError(t, p.Validate(), ErrProfile)
		}
	}
	p := testProfile()
	p.WorktreeParent = "/fixture"
	// Move private roots outside that parent; source is allowed beneath it.
	p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot = "/other/op", "/other/state", "/other/data"
	if err := p.Validate(); err != nil {
		t.Fatal("ancestor worktree parent refused", err)
	}
	p.WorktreeParent = p.SourceDir + "/targets"
	requireProfileError(t, p.Validate(), ErrProfile)
	p.WorktreeParent = p.SourceDir
	requireProfileError(t, p.Validate(), ErrProfile)
	for i := 2; i < 5; i++ {
		for j := 0; j < i; j++ {
			for _, direction := range []bool{false, true} {
				p := testProfile()
				roots := []string{p.SourceDir, p.WorktreeParent, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot}
				value := roots[j] + "/child"
				if direction {
					value = "/fixture"
				}
				setters[i](&p, value)
				requireProfileError(t, p.Validate(), ErrProfile)
				setters[i](&p, roots[j])
				requireProfileError(t, p.Validate(), ErrProfile)
			}
		}
	}
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		p := testProfile()
		p.Remote.AddressFamily = family
		p.Remote.Root = p.SourceDir // Remote and local namespaces do not overlap.
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProfileExclusionKeys(t *testing.T) {
	for _, pair := range [][2]string{
		{"src/main.go", "src"}, {"SRC/main.go", "src"},
		{"caf\u00e9/main.go", "cafe\u0301"}, {"Straße/main.go", "STRASSE"}, {"file", "FILE"},
	} {
		p := testProfile()
		p.Policy.Paths, p.Policy.Excluded = []string{pair[0]}, []string{pair[1]}
		requireProfileError(t, p.Validate(), ErrPolicy)
	}
	p := testProfile()
	p.Policy.Paths, p.Policy.Excluded = []string{"src-other/main.go"}, []string{"src"}
	if err := p.Validate(); err != nil {
		t.Fatal("non-component prefix refused", err)
	}
}

func TestProfileCanonicalBound(t *testing.T) {
	p := testProfile()
	// Valid short portable names whose JSON escaping exceeds the raw-string
	// budget. This checks the canonical cap, not just input or string counts.
	p.Policy.Paths = nil
	for i := 0; i < 400; i++ {
		// Fixed-width decimal ordering without requiring filesystem fixtures.
		name := string([]byte{'a' + byte(i/100), '0' + byte(i/10%10), '0' + byte(i%10)})
		p.Policy.Paths = append(p.Policy.Paths, name+strings.Repeat("&", 30))
	}
	requireProfileError(t, p.Validate(), ErrBounds)
}

func ownedProfileFixture(t *testing.T) (string, Profile) {
	t.Helper()
	// macOS t.TempDir may use /var, an alias for /private/var. Resolve only this
	// owned fixture; production callers must supply the physical spelling.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := testProfile()
	p.SourceDir = filepath.Join(root, "worktrees", "source with spaces")
	p.WorktreeParent = filepath.Join(root, "worktrees")
	p.OperationRoot = filepath.Join(root, "operations")
	p.LifecycleStateRoot = filepath.Join(root, "state")
	p.LifecycleDataRoot = filepath.Join(root, "data")
	return root, p
}

func writeProfileFixture(t *testing.T, filename string, p Profile) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, profileTestJSON(t, p), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadProfileOwnedExternalFile(t *testing.T) {
	root, p := ownedProfileFixture(t)
	// A file under the parent is not automatically inside a new target.
	filename := filepath.Join(p.WorktreeParent, "profile.json")
	writeProfileFixture(t, filename, p)
	got, err := LoadProfile(filename)
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("load: %v, %v", got, err)
	}
	for _, private := range []string{p.SourceDir, p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot} {
		filename := filepath.Join(private, "profile.json")
		writeProfileFixture(t, filename, p)
		_, err := LoadProfile(filename)
		requireProfileError(t, err, ErrProfile)
	}
	for _, filename := range []string{"profile.json", root + "/./missing", filepath.Join(root, "missing")} {
		_, err := LoadProfile(filename)
		requireProfileError(t, err, ErrProfile)
		if strings.Contains(err.Error(), root) {
			t.Fatal("error leaked profile path")
		}
	}
}

func TestLoadProfileRejectsUnsafeFiles(t *testing.T) {
	for _, kind := range []string{"directory", "symlink", "ancestor symlink", "hardlink", "fifo", "group write", "other write", "setuid", "setgid", "sticky", "oversize", "invalid JSON"} {
		t.Run(kind, func(t *testing.T) {
			root, p := ownedProfileFixture(t)
			filename := filepath.Join(root, "profile.json")
			writeProfileFixture(t, filename, p)
			want := ErrProfile
			switch kind {
			case "directory":
				filename = root
			case "symlink":
				link := filepath.Join(root, "link.json")
				if err := os.Symlink(filename, link); err != nil {
					t.Fatal(err)
				}
				filename = link
			case "ancestor symlink":
				link := filepath.Join(root, "alias")
				if err := os.Symlink(root, link); err != nil {
					t.Fatal(err)
				}
				filename = filepath.Join(link, "profile.json")
			case "hardlink":
				if err := os.Link(filename, filepath.Join(root, "second.json")); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				filename = filepath.Join(root, "pipe")
				if err := syscall.Mkfifo(filename, 0600); err != nil {
					t.Fatal(err)
				}
			case "group write", "other write", "setuid", "setgid", "sticky":
				mode := map[string]os.FileMode{"group write": 0620, "other write": 0602,
					"setuid": 0600 | os.ModeSetuid, "setgid": 0600 | os.ModeSetgid, "sticky": 0600 | os.ModeSticky}[kind]
				if err := os.Chmod(filename, mode); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				if err := os.Truncate(filename, MaxProfileBytes+1); err != nil {
					t.Fatal(err)
				}
				want = ErrBounds
			case "invalid JSON":
				if err := os.WriteFile(filename, []byte(`{"secret":"never report this"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := LoadProfile(filename)
			requireProfileError(t, err, want)
			if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "secret") {
				t.Fatal("unsanitized file error")
			}
		})
	}
}
