package start

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func selectionTestProfile(p Profile) SelectionProfile {
	return SelectionProfile{
		Contract: SelectionProfileContract, Version: SelectionProfileVersion,
		ID: p.ID, Revision: p.Revision, SourceDir: p.SourceDir,
		WorktreeParent: p.WorktreeParent, OperationRoot: p.OperationRoot,
		LifecycleStateRoot: p.LifecycleStateRoot, LifecycleDataRoot: p.LifecycleDataRoot,
		Destinations: []Remote{p.Remote, {SSHHost: "Second", AddressFamily: "ipv6", Root: "/second/data"}},
		Policy:       p.Policy,
	}
}

func TestValidMachine(t *testing.T) {
	for _, s := range []string{"a", "0", "Host.example_1-2", strings.Repeat("a", 128)} {
		if !ValidMachine(s) {
			t.Fatalf("valid alias rejected: %q", s)
		}
	}
	for _, s := range []string{"", "-host", ".host", "_host", "user@host", "host:22",
		"host arg", "host\n", "host\x00", "höst", "bad\xff", "$(cmd)", strings.Repeat("a", 129)} {
		if ValidMachine(s) {
			t.Fatalf("unsafe alias accepted: %q", s)
		}
		_, err := LoadSelectedProfile("relative/nonexistent", s)
		if s != "" {
			requireProfileError(t, err, ErrMachine) // Must precede even filename validation.
		}
	}
}

func TestSelectedProfileResolutionAndLegacy(t *testing.T) {
	legacy := testProfile()
	p := selectionTestProfile(legacy)
	p.Revision = ^uint64(0)
	data := profileTestJSON(t, p)
	before := append([]byte(nil), data...)
	for _, remote := range p.Destinations {
		got, err := DecodeSelectedProfile(data, remote.SSHHost)
		if err != nil || !reflect.DeepEqual(got, p.resolved(remote)) {
			t.Fatalf("resolve %q: %+v, %v", remote.SSHHost, got, err)
		}
	}
	if !bytes.Equal(before, data) {
		t.Fatal("decoder mutated input")
	}
	for _, machine := range []string{"", "missing", "second", "SECOND", "Second ", "-oProxyCommand=bad"} {
		got, err := DecodeSelectedProfile(data, machine)
		requireProfileError(t, err, ErrMachine)
		if !reflect.DeepEqual(got, Profile{}) || strings.Contains(err.Error(), machine) && machine != "" && machine != "missing" {
			t.Fatalf("partial result or unsanitized error: %+v, %v", got, err)
		}
	}
	for _, machine := range []string{"", legacy.Remote.SSHHost} {
		got, err := DecodeSelectedProfile(profileTestJSON(t, legacy), machine)
		if err != nil || !reflect.DeepEqual(got, legacy) {
			t.Fatalf("legacy compatibility: %+v, %v", got, err)
		}
	}
	for _, machine := range []string{"unknown", strings.ToUpper(legacy.Remote.SSHHost)} {
		_, err := DecodeSelectedProfile(profileTestJSON(t, legacy), machine)
		requireProfileError(t, err, ErrMachine)
	}
	_, err := DecodeProfile(data)
	requireProfileError(t, err, ErrProfile) // Old API stays v1-only.
	// Case-distinct aliases are not duplicates and are selected exactly.
	p.Destinations[0].SSHHost = "second"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	got, err := DecodeSelectedProfile(profileTestJSON(t, p), "Second")
	if err != nil || got.Remote != p.Destinations[1] {
		t.Fatal("case-distinct selection", got, err)
	}
}

func TestSelectionProfileEveryFieldStrict(t *testing.T) {
	p := selectionTestProfile(testProfile())
	var root any
	if err := json.Unmarshal(profileTestJSON(t, p), &root); err != nil {
		t.Fatal(err)
	}
	// Walk every object, including BOTH destination entries and empty excluded.
	// Removing a zero-valued field must not be hidden by typed decoding.
	var walk func(any, string)
	walk = func(value any, prefix string) {
		switch v := value.(type) {
		case map[string]any:
			keys := make([]string, 0, len(v))
			for key := range v {
				keys = append(keys, key)
			}
			for _, key := range keys {
				original := v[key]
				for _, kind := range []string{"missing", "null", "wrong type", "case", "unknown"} {
					t.Run(prefix+key+"/"+kind, func(t *testing.T) {
						switch kind {
						case "missing":
							delete(v, key)
						case "null":
							v[key] = nil
						case "wrong type":
							v[key] = true
						case "case":
							delete(v, key)
							v[strings.ToUpper(key)] = original
						case "unknown":
							v["unrecognized"] = false
						}
						_, err := DecodeSelectedProfile(profileTestJSON(t, root), p.Destinations[0].SSHHost)
						requireProfileError(t, err, ErrProfile)
						delete(v, strings.ToUpper(key))
						delete(v, "unrecognized")
						v[key] = original
					})
				}
				walk(original, prefix+key+"/")
			}
		case []any:
			for i, child := range v {
				walk(child, fmt.Sprintf("%s%d/", prefix, i))
			}
		}
	}
	walk(root, "")
}

func TestSelectionProfileStrictEncoding(t *testing.T) {
	p := selectionTestProfile(testProfile())
	base := string(profileTestJSON(t, p))
	cases := map[string]string{
		"contract mismatch": strings.Replace(base, SelectionProfileContract, ProfileContract, 1),
		"version mismatch":  strings.Replace(base, `"version":2`, `"version":1`, 1),
		"unknown contract":  strings.Replace(base, SelectionProfileContract, "other", 1),
		"duplicate version": strings.Replace(base, `"version":2`, `"version":2,"version":2`, 1),
		"escaped duplicate": strings.Replace(base, `"version":2`, `"version":2,"vers\u0069on":2`, 1),
		"duplicate nested":  strings.Replace(base, `"excluded":[]`, `"excluded":[],"excluded":[]`, 1),
		"duplicate remote":  strings.Replace(base, `"ssh_host":"Second"`, `"ssh_host":"Second","ssh_host":"Second"`, 1),
		"union remote":      strings.Replace(base, `"destinations":`, `"remote":{},"destinations":`, 1),
		"unselected args":   strings.Replace(base, `"Second"`, `"host -oProxyCommand=bad"`, 1),
		"unselected family": strings.Replace(base, `"ipv6"`, `"IPv6"`, 1),
		"unselected root":   strings.Replace(base, `"/second/data"`, `"relative"`, 1),
		"invalid UTF8":      strings.Replace(base, `"Second"`, "\"bad\xff\"", 1),
		"surrogate":         strings.Replace(base, `"Second"`, `"\ud800"`, 1),
		"trailing":          base + `{}`,
		"nonobject":         `[]`,
	}
	for field, old := range map[string]string{"revision": "1", "version": "2"} {
		for _, spelling := range []string{"1.0", "2.0", "1e0", "2E0", "-0", "01", `"2"`, "18446744073709551616"} {
			cases[field+"/"+spelling] = strings.Replace(base, `"`+field+`":`+old, `"`+field+`":`+spelling, 1)
		}
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeSelectedProfile([]byte(input), p.Destinations[0].SSHHost)
			requireProfileError(t, err, ErrProfile)
			if errors.Is(err, ErrMachine) {
				t.Fatal("malformed profile reported as selection failure")
			}
		})
	}
	// Legacy dispatch cannot accept v2-only fields either.
	legacy := string(profileTestJSON(t, testProfile()))
	_, err := DecodeSelectedProfile([]byte(strings.Replace(legacy, `"remote":`, `"destinations":[],"remote":`, 1)), "")
	requireProfileError(t, err, ErrProfile)
	_, err = DecodeSelectedProfile(bytes.Repeat([]byte(" "), MaxProfileBytes+1), "Second")
	requireProfileError(t, err, ErrBounds)
	// Valid whitespace and exact boundary-sized input are accepted.
	padded := append([]byte(base), bytes.Repeat([]byte(" "), MaxProfileBytes-len(base))...)
	if _, err := DecodeSelectedProfile(padded, "Second"); err != nil {
		t.Fatal(err)
	}
}

func TestSelectionProfileValidationBounds(t *testing.T) {
	cases := []struct {
		name string
		edit func(*SelectionProfile)
		want error
	}{
		{"nil destinations", func(p *SelectionProfile) { p.Destinations = nil }, ErrProfile},
		{"empty destinations", func(p *SelectionProfile) { p.Destinations = []Remote{} }, ErrProfile},
		{"too many", func(p *SelectionProfile) { p.Destinations = make([]Remote, 33) }, ErrBounds},
		{"duplicate", func(p *SelectionProfile) { p.Destinations[1] = p.Destinations[0] }, ErrProfile},
		{"duplicate different root", func(p *SelectionProfile) { p.Destinations[1].SSHHost = p.Destinations[0].SSHHost }, ErrProfile},
		{"contract", func(p *SelectionProfile) { p.Contract = ProfileContract }, ErrProfile},
		{"version", func(p *SelectionProfile) { p.Version = Version }, ErrProfile},
		{"revision", func(p *SelectionProfile) { p.Revision = 0 }, ErrProfile},
		{"local roots", func(p *SelectionProfile) { p.OperationRoot = p.SourceDir }, ErrProfile},
		{"id budget", func(p *SelectionProfile) { p.ID = strings.Repeat("a", MaxProfileBytes+1) }, ErrBounds},
		{"contract budget", func(p *SelectionProfile) { p.Contract = strings.Repeat("a", MaxProfileBytes+1) }, ErrBounds},
		{"local budget", func(p *SelectionProfile) { p.SourceDir = strings.Repeat("a", MaxProfileBytes+1) }, ErrBounds},
		{"remote budget", func(p *SelectionProfile) { p.Destinations[1].Root = strings.Repeat("a", MaxProfileBytes+1) }, ErrBounds},
		{"alias budget", func(p *SelectionProfile) { p.Destinations[1].SSHHost = strings.Repeat("a", MaxProfileBytes+1) }, ErrBounds},
		{"family budget", func(p *SelectionProfile) { p.Destinations[1].AddressFamily = strings.Repeat("a", MaxProfileBytes+1) }, ErrBounds},
		{"paths budget", func(p *SelectionProfile) { p.Policy.Paths = []string{strings.Repeat("a", MaxProfileBytes+1)} }, ErrBounds},
		{"excluded budget", func(p *SelectionProfile) { p.Policy.Excluded = []string{strings.Repeat("a", MaxProfileBytes+1)} }, ErrBounds},
		{"path count", func(p *SelectionProfile) { p.Policy.Paths = make([]string, handoff.MaxFiles+1) }, ErrBounds},
		{"excluded count", func(p *SelectionProfile) { p.Policy.Excluded = make([]string, handoff.MaxFiles+1) }, ErrBounds},
		{"excluded nil", func(p *SelectionProfile) { p.Policy.Excluded = nil }, ErrProfile},
		{"unselected root bound", func(p *SelectionProfile) { p.Destinations[1].Root = "/" + strings.Repeat("a", 4096) }, ErrBounds},
		{"canonical aggregate", func(p *SelectionProfile) {
			p.Destinations = nil
			for i := 0; i < 32; i++ {
				p.Destinations = append(p.Destinations, Remote{SSHHost: fmt.Sprintf("host%d", i), AddressFamily: "auto", Root: "/" + strings.Repeat("&", 400)})
			}
		}, ErrBounds},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := selectionTestProfile(testProfile())
			tc.edit(&p)
			before := profileTestJSON(t, p)
			requireProfileError(t, p.Validate(), tc.want)
			if !bytes.Equal(before, profileTestJSON(t, p)) {
				t.Fatal("validation mutated input")
			}
		})
	}
	for _, count := range []int{1, 32} {
		p := selectionTestProfile(testProfile())
		p.Destinations = nil
		for i := 0; i < count; i++ {
			p.Destinations = append(p.Destinations, Remote{SSHHost: fmt.Sprintf("host%d", i), AddressFamily: "auto", Root: "/remote"})
		}
		if _, err := DecodeSelectedProfile(profileTestJSON(t, p), "host0"); err != nil {
			t.Fatalf("destination count %d: %v", count, err)
		}
	}
}

func TestSelectedIntentDigest(t *testing.T) {
	legacy := testProfile()
	digest := func(p SelectionProfile) (string, string) {
		t.Helper()
		got, err := DecodeSelectedProfile(profileTestJSON(t, p), legacy.Remote.SSHHost)
		if err != nil {
			t.Fatal(err)
		}
		d, err := got.Digest()
		if err != nil {
			t.Fatal(err)
		}
		policy, err := got.PolicyDigest()
		if err != nil {
			t.Fatal(err)
		}
		return d, policy
	}
	base, policy := digest(selectionTestProfile(legacy))
	want, err := legacy.Digest()
	if err != nil || base != want {
		t.Fatal("v1 and v2 selected digests differ", err)
	}
	for _, tc := range []struct {
		name    string
		edit    func(*SelectionProfile)
		changed bool
	}{
		{"unselected root", func(p *SelectionProfile) { p.Destinations[1].Root = "/other/root" }, false},
		{"unselected family", func(p *SelectionProfile) { p.Destinations[1].AddressFamily = "ipv4" }, false},
		{"unselected alias", func(p *SelectionProfile) { p.Destinations[1].SSHHost = "another" }, false},
		{"order", func(p *SelectionProfile) { p.Destinations[0], p.Destinations[1] = p.Destinations[1], p.Destinations[0] }, false},
		{"selected root", func(p *SelectionProfile) { p.Destinations[0].Root = "/other/root" }, true},
		{"selected family", func(p *SelectionProfile) { p.Destinations[0].AddressFamily = "ipv4" }, true},
		{"revision", func(p *SelectionProfile) { p.Revision++ }, true},
		{"local root", func(p *SelectionProfile) { p.SourceDir = "/other/source" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := selectionTestProfile(legacy)
			tc.edit(&p)
			got, gotPolicy := digest(p)
			if (got != base) != tc.changed || gotPolicy != policy {
				t.Fatal("incorrect selected intent or policy binding")
			}
		})
	}
	for _, field := range []string{"paths", "excluded"} {
		p := selectionTestProfile(legacy)
		if field == "paths" {
			p.Policy.Paths = []string{"other.txt"}
		} else {
			p.Policy.Excluded = []string{"private"}
		}
		got, gotPolicy := digest(p)
		if got == base || gotPolicy == policy {
			t.Fatalf("%s policy change did not invalidate both digests", field)
		}
	}
}

func TestLoadSelectedProfileSecureFiles(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%v", v2), func(t *testing.T) {
			for _, kind := range []string{"safe", "source", "operations", "state", "data", "symlink", "ancestor symlink", "hardlink", "group write", "other write", "oversize"} {
				t.Run(kind, func(t *testing.T) {
					root, p := ownedProfileFixture(t)
					filename := filepath.Join(p.WorktreeParent, "profile.json")
					switch kind {
					case "source":
						filename = filepath.Join(p.SourceDir, "profile.json")
					case "operations":
						filename = filepath.Join(p.OperationRoot, "profile.json")
					case "state":
						filename = filepath.Join(p.LifecycleStateRoot, "profile.json")
					case "data":
						filename = filepath.Join(p.LifecycleDataRoot, "profile.json")
					}
					var value any = p
					if v2 {
						value = selectionTestProfile(p)
					}
					if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filename, profileTestJSON(t, value), 0600); err != nil {
						t.Fatal(err)
					}
					want := ErrProfile
					switch kind {
					case "symlink":
						link := filepath.Join(root, "link.json")
						if err := os.Symlink(filename, link); err != nil {
							t.Fatal(err)
						}
						filename = link
					case "ancestor symlink":
						link := filepath.Join(root, "alias")
						if err := os.Symlink(p.WorktreeParent, link); err != nil {
							t.Fatal(err)
						}
						filename = filepath.Join(link, "profile.json")
					case "hardlink":
						if err := os.Link(filename, filepath.Join(root, "second.json")); err != nil {
							t.Fatal(err)
						}
					case "group write", "other write":
						mode := os.FileMode(0620)
						if kind == "other write" {
							mode = 0602
						}
						if err := os.Chmod(filename, mode); err != nil {
							t.Fatal(err)
						}
					case "oversize":
						if err := os.Truncate(filename, MaxProfileBytes+1); err != nil {
							t.Fatal(err)
						}
						want = ErrBounds
					}
					got, err := LoadSelectedProfile(filename, p.Remote.SSHHost)
					if kind == "safe" {
						if err != nil || !reflect.DeepEqual(got, p) {
							t.Fatalf("safe load: %+v, %v", got, err)
						}
						if v2 {
							_, err := LoadProfile(filename)
							requireProfileError(t, err, ErrProfile)
						}
					} else {
						requireProfileError(t, err, want)
						if strings.Contains(err.Error(), root) {
							t.Fatal("error leaked filesystem path")
						}
					}
				})
			}
		})
	}
}
