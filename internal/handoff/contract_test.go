package handoff_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

const (
	operationID   = "11111111-1111-4111-8111-111111111111"
	workspaceID   = "22222222-2222-4222-9222-222222222222"
	incarnationID = "33333333-3333-4333-a333-333333333333"
	captureID     = "44444444-4444-4444-b444-444444444444"
	otherID       = "55555555-5555-4555-8555-555555555555"
)

func hash(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func file(path, content string) handoff.File {
	return handoff.File{Path: path, Size: int64(len(content)), SHA256: hash(content), Mode: handoff.Regular}
}

func marshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func wantError(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want errors.Is(_, %v)", err, target)
	}
}

func wantRejected(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("unexpected acceptance")
	}
}

func baseExport() handoff.Export {
	return handoff.Export{
		Contract: handoff.Contract, Version: handoff.Version,
		OperationID: operationID, WorkspaceID: workspaceID, Incarnation: incarnationID,
		PolicyDigest: hash("historical policy"), Files: []handoff.File{file("src/main.ts", "old\n")},
	}
}

func collection(t *testing.T, base handoff.Export) handoff.Collection {
	t.Helper()
	digest, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return handoff.Collection{
		Contract: handoff.Contract, Version: handoff.Version,
		OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation,
		CaptureID: captureID, BaselineDigest: digest,
		Files: append([]handoff.File{}, base.Files...), Changes: []handoff.Change{},
	}
}

func approval(base handoff.Export, result handoff.Collection) handoff.Approval {
	paths := make(map[string]bool)
	for _, inventory := range [][]handoff.File{base.Files, result.Files} {
		for _, f := range inventory {
			paths[f.Path] = true
		}
	}
	approved := handoff.Approval{Approved: true, Digest: hash("current local policy"), Paths: []string{}}
	for path := range paths {
		approved.Paths = append(approved.Paths, path)
	}
	sort.Strings(approved.Paths)
	return approved
}

// Both layouts exercise identical contracts without importing or executing source.
func changedFixture(t *testing.T, python bool) (handoff.Export, handoff.Collection, handoff.Approval, []handoff.Observation) {
	t.Helper()
	paths := []string{"app/src/main.ts", "app/src/obsolete.ts", "scripts/check.ts", "app/src/added.ts"}
	if python {
		paths = []string{"pkg/main.py", "pkg/obsolete.py", "tools/check.py", "pkg/added.py"}
	}
	base := baseExport()
	base.Files = []handoff.File{file(paths[0], "old\n"), file(paths[1], "remove\n"), file(paths[2], "check\n")}
	result := collection(t, base)
	modeOnly := base.Files[2]
	modeOnly.Mode = handoff.Executable
	result.Files = []handoff.File{file(paths[3], "new\n"), file(paths[0], "changed\n"), modeOnly}
	sort.Slice(result.Files, func(i, j int) bool { return result.Files[i].Path < result.Files[j].Path })
	result.Changes = []handoff.Change{
		{Path: paths[3], Action: handoff.Add}, {Path: paths[0], Action: handoff.Modify},
		{Path: paths[1], Action: handoff.Delete}, {Path: paths[2], Action: handoff.Modify},
	}
	sort.Slice(result.Changes, func(i, j int) bool { return result.Changes[i].Path < result.Changes[j].Path })
	observations := make([]handoff.Observation, 0, len(result.Changes))
	for _, change := range result.Changes {
		observation := handoff.Observation{Path: change.Path, State: handoff.Absent}
		for _, old := range base.Files {
			if old.Path == change.Path {
				oldCopy := old
				observation.State, observation.File = handoff.Present, &oldCopy
			}
		}
		observations = append(observations, observation)
	}
	return base, result, approval(base, result), observations
}

func TestGenericLayoutsRoundTripAndReview(t *testing.T) {
	for _, python := range []bool{false, true} {
		t.Run(fmt.Sprintf("python=%t", python), func(t *testing.T) {
			base, result, approved, observations := changedFixture(t, python)
			before := marshal(t, []any{base, result, approved, observations})
			baseWire, resultWire := marshal(t, base), marshal(t, result)
			baseWireBefore, resultWireBefore := bytes.Clone(baseWire), bytes.Clone(resultWire)
			decodedBase, err := handoff.DecodeExport(baseWire)
			if err != nil || !reflect.DeepEqual(decodedBase, base) {
				t.Fatalf("export roundtrip = %#v, %v", decodedBase, err)
			}
			decodedResult, err := handoff.DecodeCollection(resultWire)
			if err != nil || !reflect.DeepEqual(decodedResult, result) {
				t.Fatalf("collection roundtrip = %#v, %v", decodedResult, err)
			}
			if err := result.ValidateAgainst(base, approved); err != nil {
				t.Fatal(err)
			}
			if err := handoff.Review(base, result, approved, observations); err != nil {
				t.Fatal(err)
			}
			digest, err := base.Digest()
			if err != nil || digest != hash(string(baseWire)) || len(digest) != 64 {
				t.Fatalf("canonical digest = %q, %v", digest, err)
			}
			// Map serialization reorders top-level and nested File keys.
			var reordered map[string]any
			if err := json.Unmarshal(baseWire, &reordered); err != nil {
				t.Fatal(err)
			}
			redecoded, err := handoff.DecodeExport(marshal(t, reordered))
			if err != nil {
				t.Fatal(err)
			}
			again, err := redecoded.Digest()
			if err != nil || again != digest {
				t.Fatalf("reordered digest = %q, %v; want %q", again, err, digest)
			}
			var reorderedCollection map[string]any
			if err := json.Unmarshal(resultWire, &reorderedCollection); err != nil {
				t.Fatal(err)
			}
			decodedResult, err = handoff.DecodeCollection(marshal(t, reorderedCollection))
			if err != nil || !reflect.DeepEqual(decodedResult, result) {
				t.Fatalf("reordered collection = %#v, %v", decodedResult, err)
			}
			if !bytes.Equal(before, marshal(t, []any{base, result, approved, observations})) ||
				!bytes.Equal(baseWire, baseWireBefore) || !bytes.Equal(resultWire, resultWireBefore) {
				t.Fatal("validation, decoding, digest or review mutated input")
			}
		})
	}
}

func TestDigestBindsEveryExportField(t *testing.T) {
	base := baseExport()
	want, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*handoff.Export){
		"operation":   func(e *handoff.Export) { e.OperationID = otherID },
		"workspace":   func(e *handoff.Export) { e.WorkspaceID = otherID },
		"incarnation": func(e *handoff.Export) { e.Incarnation = otherID },
		"policy":      func(e *handoff.Export) { e.PolicyDigest = hash("different") },
		"path":        func(e *handoff.Export) { e.Files[0].Path = "src/other.ts" },
		"size":        func(e *handoff.Export) { e.Files[0].Size++ },
		"hash":        func(e *handoff.Export) { e.Files[0].SHA256 = hash("different") },
		"mode":        func(e *handoff.Export) { e.Files[0].Mode = handoff.Executable },
	} {
		t.Run(name, func(t *testing.T) {
			e := baseExport()
			mutate(&e)
			got, err := e.Digest()
			if err != nil || got == want {
				t.Fatalf("changed digest = %q, %v", got, err)
			}
		})
	}
}

func TestInvalidExportMetadata(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.Export){
		"contract": func(e *handoff.Export) { e.Contract = "other" },
		"version":  func(e *handoff.Export) { e.Version++ },
		"uppercase UUID": func(e *handoff.Export) {
			e.OperationID = "abcdefab-abcd-4abc-8abc-abcdefabcdef"
			e.OperationID = strings.ToUpper(e.OperationID)
		},
		"UUID v1":          func(e *handoff.Export) { e.OperationID = "11111111-1111-1111-8111-111111111111" },
		"UUID variant":     func(e *handoff.Export) { e.OperationID = "11111111-1111-4111-7111-111111111111" },
		"UUID braces":      func(e *handoff.Export) { e.OperationID = "{" + e.OperationID + "}" },
		"duplicate IDs":    func(e *handoff.Export) { e.Incarnation = e.WorkspaceID },
		"missing ID":       func(e *handoff.Export) { e.WorkspaceID = "" },
		"policy uppercase": func(e *handoff.Export) { e.PolicyDigest = strings.Repeat("A", 64) },
		"policy short":     func(e *handoff.Export) { e.PolicyDigest = "abc" },
		"hash uppercase":   func(e *handoff.Export) { e.Files[0].SHA256 = strings.Repeat("A", 64) },
		"hash nonhex":      func(e *handoff.Export) { e.Files[0].SHA256 = strings.Repeat("g", 64) },
		"hash short":       func(e *handoff.Export) { e.Files[0].SHA256 = "00" },
		"negative size":    func(e *handoff.Export) { e.Files[0].Size = -1 },
		"empty wrong hash": func(e *handoff.Export) { e.Files[0].Size = 0 },
		"mode":             func(e *handoff.Export) { e.Files[0].Mode = "symlink" },
		"numeric mode":     func(e *handoff.Export) { e.Files[0].Mode = "0755" },
		"nil files":        func(e *handoff.Export) { e.Files = nil },
	} {
		t.Run(name, func(t *testing.T) {
			e := baseExport()
			mutate(&e)
			wantRejected(t, e.Validate())
			_, err := e.Digest()
			wantRejected(t, err)
		})
	}
}

func TestPortablePaths(t *testing.T) {
	bad := []string{
		"", "/absolute", "//server/share", "C:/drive", "C:relative", "a\\b", ".", "..", "./a", "a/../b", "a/./b", "a//b", "a/",
		".git/config", "a/.GiT/config", "a/.git", "a\x00b", "a\nb", "a\tb", "a\x7fb", "a\u0085b", "a\u200db", "a\u202eb",
		"a.", "a ", "dir./file", "dir /file", "CON", "con.txt", "a/NUL.py", "COM1", "lpt9.log", "AUX", "PRN", "CONIN$", "CONOUT$",
		"a:b", "a*b", "a?b", "a\"b", "a<b", "a>b", "a|b", string([]byte{'a', 0xff}),
	}
	for _, path := range bad {
		t.Run(fmt.Sprintf("%q", path), func(t *testing.T) {
			e := baseExport()
			e.Files[0].Path = path
			wantError(t, e.Validate(), handoff.ErrInvalidPath)
		})
	}
	for _, path := range []string{"src/main.ts", "pkg/main.py", ".github/workflows/check.yml", "docs/caf\u00e9.txt", "docs/cafe\u0301.txt", "auxiliary.txt", "com10.txt", "a-b_c/\u6587\u4ef6.txt"} {
		t.Run("valid/"+path, func(t *testing.T) {
			e := baseExport()
			e.Files[0].Path = path
			if err := e.Validate(); err != nil {
				t.Fatal(err)
			}
			decoded, err := handoff.DecodeExport(marshal(t, e))
			if err != nil || len(decoded.Files) != 1 || decoded.Files[0].Path != path {
				t.Fatalf("wire spelling changed: %#v, %v", decoded.Files, err)
			}
		})
	}
}

func TestInventoryOrderingAndCollisions(t *testing.T) {
	for name, paths := range map[string][]string{
		"unsorted": {"z", "a"}, "duplicate": {"a", "a"}, "file directory": {"a", "a/b"},
		"casefold": {"A.txt", "a.txt"}, "directory casefold": {"Src/a", "src/b"},
		"NFC": {"cafe\u0301.txt", "caf\u00e9.txt"}, "directory NFC": {"cafe\u0301/a", "caf\u00e9/b"},
		"Unicode fold": {"STRASSE/a", "Stra\u00dfe/b"},
	} {
		t.Run(name, func(t *testing.T) {
			e := baseExport()
			e.Files = []handoff.File{}
			for _, path := range paths {
				e.Files = append(e.Files, file(path, "x"))
			}
			if name != "unsorted" {
				sort.Slice(e.Files, func(i, j int) bool { return e.Files[i].Path < e.Files[j].Path })
			}
			before := marshal(t, e)
			wantRejected(t, e.Validate())
			if !bytes.Equal(before, marshal(t, e)) {
				t.Fatal("invalid inventory was sorted or normalized in place")
			}
		})
	}
	e := baseExport()
	e.Files = []handoff.File{file("Z/file", "x"), file("a/file", "x"), file("\u00e9/file", "x")}
	if err := e.Validate(); err != nil {
		t.Fatalf("UTF-8 byte ordering rejected: %v", err)
	}
}

func TestInventoryLimits(t *testing.T) {
	t.Run("file size", func(t *testing.T) {
		e := baseExport()
		e.Files[0].Size = handoff.MaxFileBytes
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		e.Files[0].Size++
		wantError(t, e.Validate(), handoff.ErrLimitExceeded)
	})
	t.Run("total metadata only", func(t *testing.T) {
		e := baseExport()
		e.Files = []handoff.File{}
		for n := int64(0); n < int64(handoff.MaxTotalBytes)/int64(handoff.MaxFileBytes); n++ {
			f := file(fmt.Sprintf("f%03d", n), "x")
			f.Size = handoff.MaxFileBytes
			e.Files = append(e.Files, f)
		}
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		e.Files = append(e.Files, file("z", "x"))
		wantError(t, e.Validate(), handoff.ErrLimitExceeded)
	})
	t.Run("entries metadata only", func(t *testing.T) {
		e := baseExport()
		e.Files = make([]handoff.File, handoff.MaxFiles)
		for i := range e.Files {
			e.Files[i] = file(fmt.Sprintf("f%05d", i), "")
		}
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		e.Files = append(e.Files, file("z", ""))
		wantError(t, e.Validate(), handoff.ErrLimitExceeded)
	})
	t.Run("path bytes", func(t *testing.T) {
		e := baseExport()
		// Many short segments avoid conflating a path limit with component length.
		path := strings.Repeat(strings.Repeat("a", 240)+"/", 16) + strings.Repeat("b", 240)
		e.Files[0].Path = path
		if len(path) != handoff.MaxPathBytes {
			t.Fatal("bad boundary fixture")
		}
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		e.Files[0].Path += "b"
		wantError(t, e.Validate(), handoff.ErrLimitExceeded)
	})
	t.Run("path depth", func(t *testing.T) {
		e := baseExport()
		e.Files[0].Path = strings.Repeat("a/", handoff.MaxPathDepth-1) + "b"
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		e.Files[0].Path = "a/" + e.Files[0].Path
		wantError(t, e.Validate(), handoff.ErrLimitExceeded)
	})
	t.Run("component bytes", func(t *testing.T) {
		e := baseExport()
		e.Files[0].Path = strings.Repeat("a", handoff.MaxComponentBytes)
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		e.Files[0].Path += "b"
		wantError(t, e.Validate(), handoff.ErrLimitExceeded)
	})
}

func TestVerifyContent(t *testing.T) {
	for _, content := range []string{"", "tiny\x00bytes\n"} {
		f := file("pkg/data.bin", content)
		for _, mode := range []string{handoff.Regular, handoff.Executable} {
			f.Mode = mode
			data := []byte(content)
			before := bytes.Clone(data)
			if err := handoff.VerifyContent(f, data); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, data) {
				t.Fatal("content mutated")
			}
			wantError(t, handoff.VerifyContent(f, append([]byte(content), 'x')), handoff.ErrContentMismatch)
		}
	}
	f := file("a", "old")
	wantError(t, handoff.VerifyContent(f, []byte("new")), handoff.ErrContentMismatch)
	f.Path = "../a"
	wantError(t, handoff.VerifyContent(f, []byte("old")), handoff.ErrInvalidPath)
}

func TestStrictWireDecoding(t *testing.T) {
	base := baseExport()
	base.Files[0] = file(base.Files[0].Path, "")
	result := collection(t, base)
	for _, kind := range []string{"export", "collection"} {
		t.Run(kind, func(t *testing.T) {
			var original []byte
			decode := func(data []byte) error {
				if kind == "export" {
					_, err := handoff.DecodeExport(data)
					return err
				}
				_, err := handoff.DecodeCollection(data)
				return err
			}
			if kind == "export" {
				original = marshal(t, base)
			} else {
				original = marshal(t, result)
			}
			s := string(original)
			replace := func(old, new string) string {
				if !strings.Contains(s, old) {
					t.Fatalf("fixture missing %q", old)
				}
				return strings.Replace(s, old, new, 1)
			}
			cases := map[string]string{
				"duplicate root":        replace(`"version":1`, `"version":1,"version":1`),
				"escaped duplicate":     replace(`"version":1`, `"version":1,"vers\u0069on":1`),
				"case alias":            replace(`"version":1`, `"Version":1`),
				"unknown root":          `{"extra":true,` + s[1:],
				"network approval":      `{"approval":{"Approved":true},` + s[1:],
				"unknown file":          replace(`"size":0`, `"size":0,"extra":true`),
				"duplicate file":        replace(`"size":0`, `"size":0,"size":0`),
				"file alias":            replace(`"size":0`, `"Size":0`),
				"missing zero size":     replace(`"size":0,`, ``),
				"null files":            replace(string(marshal(t, base.Files)), `null`),
				"null file":             replace(string(marshal(t, base.Files)), `[null]`),
				"null size":             replace(`"size":0`, `"size":null`),
				"null string":           replace(`"mode":"regular"`, `"mode":null`),
				"null root":             `null`,
				"fractional size":       replace(`"size":0`, `"size":0.5`),
				"decimal integer size":  replace(`"size":0`, `"size":0.0`),
				"exponent integer size": replace(`"size":0`, `"size":0e0`),
				"overflow size":         replace(`"size":0`, `"size":9223372036854775808`),
				"string size":           replace(`"size":0`, `"size":"0"`),
				"fractional version":    replace(`"version":1`, `"version":1.5`),
				"overflow version":      replace(`"version":1`, `"version":18446744073709551616`),
				"bad version":           replace(`"version":1`, `"version":2`),
				"missing version":       replace(`"version":1,`, ``),
				"bad contract":          replace(handoff.Contract, "ygg.handoff.v2"),
				"unpaired surrogate":    replace(`src/main.ts`, `src/\ud800.ts`),
				"invalid UTF8":          replace(`src/main.ts`, "src/"+string([]byte{0xff})+".ts"),
				"trailing value":        s + `{}`, "trailing garbage": s + `x`, "truncated": s[:len(s)-1],
			}
			if kind == "collection" {
				cases["null changes"] = replace(`"changes":[]`, `"changes":null`)
				cases["missing changes"] = replace(`,"changes":[]`, ``)
				cases["unknown change"] = replace(`"changes":[]`, `"changes":[{"path":"src/main.ts","action":"delete","extra":1}]`)
				cases["missing action"] = replace(`"changes":[]`, `"changes":[{"path":"src/main.ts"}]`)
				cases["duplicate action"] = replace(`"changes":[]`, `"changes":[{"path":"src/main.ts","action":"delete","action":"delete"}]`)
				cases["action alias"] = replace(`"changes":[]`, `"changes":[{"path":"src/main.ts","Action":"delete"}]`)
			}
			for name, wire := range cases {
				t.Run(name, func(t *testing.T) {
					wantError(t, decode([]byte(wire)), handoff.ErrInvalidManifest)
				})
			}
			var root map[string]json.RawMessage
			if err := json.Unmarshal(original, &root); err != nil {
				t.Fatal(err)
			}
			for field := range root {
				t.Run("required/"+field, func(t *testing.T) {
					copyRoot := make(map[string]json.RawMessage, len(root))
					for key, value := range root {
						copyRoot[key] = value
					}
					delete(copyRoot, field)
					wantError(t, decode(marshal(t, copyRoot)), handoff.ErrInvalidManifest)
					copyRoot[field] = json.RawMessage(`null`)
					wantError(t, decode(marshal(t, copyRoot)), handoff.ErrInvalidManifest)
				})
			}
			for _, field := range []string{"path", "size", "sha256", "mode"} {
				t.Run("required/file/"+field, func(t *testing.T) {
					var entry map[string]json.RawMessage
					if err := json.Unmarshal(marshal(t, base.Files[0]), &entry); err != nil {
						t.Fatal(err)
					}
					delete(entry, field)
					wire := replace(string(marshal(t, base.Files)), string(marshal(t, []any{entry})))
					wantError(t, decode([]byte(wire)), handoff.ErrInvalidManifest)
					entry[field] = json.RawMessage(`null`)
					wire = replace(string(marshal(t, base.Files)), string(marshal(t, []any{entry})))
					wantError(t, decode([]byte(wire)), handoff.ErrInvalidManifest)
				})
			}
		})
	}
}

func TestEncodedInputBoundary(t *testing.T) {
	base := baseExport()
	result := collection(t, base)
	for _, kind := range []string{"export", "collection"} {
		t.Run(kind, func(t *testing.T) {
			var wire []byte
			decode := func(data []byte) error {
				if kind == "export" {
					_, err := handoff.DecodeExport(data)
					return err
				}
				_, err := handoff.DecodeCollection(data)
				return err
			}
			if kind == "export" {
				wire = marshal(t, base)
			} else {
				wire = marshal(t, result)
			}
			// One bounded allocation, shared by the exact-limit and +1 views.
			padded := bytes.Repeat([]byte{' '}, handoff.MaxManifestBytes+1)
			copy(padded, wire)
			if err := decode(padded[:handoff.MaxManifestBytes]); err != nil {
				t.Fatal(err)
			}
			wantError(t, decode(padded), handoff.ErrLimitExceeded)
		})
	}
}

func TestPreflightBoundsBeforeAllocationAmplification(t *testing.T) {
	base := baseExport()
	base.Files = []handoff.File{}
	wire := string(marshal(t, base))
	tooManyFiles := "[" + strings.Repeat("{},", handoff.MaxFiles) + "{}]"
	for _, key := range []string{`"files"`, `"fil\u0065s"`} {
		candidate := strings.Replace(wire, `"files":[]`, key+":"+tooManyFiles, 1)
		if len(candidate) >= handoff.MaxManifestBytes {
			t.Fatal("fixture must fit byte cap")
		}
		_, err := handoff.DecodeExport([]byte(candidate))
		wantError(t, err, handoff.ErrLimitExceeded)
	}
	result := collection(t, base)
	tooManyChanges := "[" + strings.Repeat("{},", handoff.MaxChanges) + "{}]"
	candidate := strings.Replace(string(marshal(t, result)), `"changes":[]`, `"changes":`+tooManyChanges, 1)
	_, err := handoff.DecodeCollection([]byte(candidate))
	wantError(t, err, handoff.ErrLimitExceeded)

	// Raw '&' is valid JSON but default canonical JSON escapes it sixfold.
	// Invalid typed data must hit the canonical size cap before generic trees.
	base = baseExport()
	expanding := strings.Repeat("&", handoff.MaxManifestBytes/6+1)
	candidate = strings.Replace(string(marshal(t, base)), `"mode":"regular"`, `"mode":"`+expanding+`"`, 1)
	if len(candidate) >= handoff.MaxManifestBytes {
		t.Fatal("expansion fixture must fit byte cap")
	}
	_, err = handoff.DecodeExport([]byte(candidate))
	wantError(t, err, handoff.ErrLimitExceeded)
}

func TestEmptyListsAndNoChanges(t *testing.T) {
	for _, emptyInventory := range []bool{false, true} {
		base := baseExport()
		if emptyInventory {
			base.Files = []handoff.File{}
		}
		result := collection(t, base)
		approved := approval(base, result)
		if err := handoff.Review(base, result, approved, []handoff.Observation{}); err != nil {
			t.Fatal(err)
		}
		wantError(t, handoff.Review(base, result, approved, nil), handoff.ErrInvalidObservation)
		wantError(t, handoff.Review(base, result, approved, []handoff.Observation{{Path: "unrelated/local", State: handoff.Unknown}}), handoff.ErrInvalidObservation)
		if _, err := handoff.DecodeCollection(marshal(t, result)); err != nil {
			t.Fatal(err)
		}
		result.Changes = nil
		wantRejected(t, result.ValidateAgainst(base, approved))
	}
}

func TestCollectionIdentityAndBaselineBinding(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.Collection){
		"operation":   func(c *handoff.Collection) { c.OperationID = otherID },
		"workspace":   func(c *handoff.Collection) { c.WorkspaceID = otherID },
		"incarnation": func(c *handoff.Collection) { c.Incarnation = otherID },
		"baseline":    func(c *handoff.Collection) { c.BaselineDigest = hash("unrelated baseline") },
	} {
		t.Run(name, func(t *testing.T) {
			base := baseExport()
			result := collection(t, base)
			mutate(&result)
			// Structural decode is deliberately not baseline verification or approval.
			decoded, err := handoff.DecodeCollection(marshal(t, result))
			if err != nil {
				t.Fatal(err)
			}
			wantError(t, decoded.ValidateAgainst(base, approval(base, result)), handoff.ErrIdentityMismatch)
		})
	}
	for _, id := range []string{operationID, workspaceID, incarnationID, "bad", "44444444-4444-1444-b444-444444444444"} {
		base := baseExport()
		result := collection(t, base)
		result.CaptureID = id
		_, err := handoff.DecodeCollection(marshal(t, result))
		wantRejected(t, err)
	}
}

func TestReturnedInventoryValidation(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.Collection){
		"nil files":        func(c *handoff.Collection) { c.Files = nil },
		"negative size":    func(c *handoff.Collection) { c.Files[0].Size = -1 },
		"oversize":         func(c *handoff.Collection) { c.Files[0].Size = handoff.MaxFileBytes + 1 },
		"empty wrong hash": func(c *handoff.Collection) { c.Files[0].Size = 0 },
		"invalid hash":     func(c *handoff.Collection) { c.Files[0].SHA256 = strings.Repeat("G", 64) },
		"invalid mode":     func(c *handoff.Collection) { c.Files[0].Mode = "symlink" },
		"unsafe path":      func(c *handoff.Collection) { c.Files[0].Path = "../outside" },
		"duplicate file":   func(c *handoff.Collection) { c.Files = append(c.Files, c.Files[0]) },
		"unsorted files":   func(c *handoff.Collection) { c.Files = append(c.Files, file("a", "x")) },
		"case directory collision": func(c *handoff.Collection) {
			c.Files = []handoff.File{file("Src/a", "x"), file("src/b", "x")}
		},
		"invalid change path": func(c *handoff.Collection) {
			c.Changes = []handoff.Change{{Path: "../outside", Action: handoff.Delete}}
		},
		"invalid change action": func(c *handoff.Collection) {
			c.Changes = []handoff.Change{{Path: "src/main.ts", Action: "rename"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := baseExport()
			result := collection(t, base)
			mutate(&result)
			_, err := handoff.DecodeCollection(marshal(t, result))
			wantRejected(t, err)
			wantRejected(t, result.ValidateAgainst(base, approval(base, result)))
		})
	}
}

func TestExactChangesRequired(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.Collection){
		"missing delete": func(c *handoff.Collection) { c.Changes = append(c.Changes[:2], c.Changes[3:]...) },
		"missing all":    func(c *handoff.Collection) { c.Changes = []handoff.Change{} },
		"wrong action":   func(c *handoff.Collection) { c.Changes[0].Action = handoff.Modify },
		"unknown action": func(c *handoff.Collection) { c.Changes[0].Action = "rename" },
		"duplicate":      func(c *handoff.Collection) { c.Changes = append(c.Changes[:1], c.Changes...) },
		"unsorted":       func(c *handoff.Collection) { c.Changes[0], c.Changes[1] = c.Changes[1], c.Changes[0] },
		"spurious": func(c *handoff.Collection) {
			c.Changes = append(c.Changes, handoff.Change{Path: "z/unrelated", Action: handoff.Delete})
		},
		"incomplete returned inventory": func(c *handoff.Collection) { c.Files = c.Files[:len(c.Files)-1] },
		"nil returned inventory":        func(c *handoff.Collection) { c.Files = nil },
	} {
		t.Run(name, func(t *testing.T) {
			base, result, approved, observations := changedFixture(t, false)
			mutate(&result)
			before := marshal(t, result)
			wantRejected(t, result.ValidateAgainst(base, approved))
			wantRejected(t, handoff.Review(base, result, approved, observations))
			if !bytes.Equal(before, marshal(t, result)) {
				t.Fatal("rejected collection mutated")
			}
		})
	}
	t.Run("unchanged file cannot claim modify", func(t *testing.T) {
		base := baseExport()
		result := collection(t, base)
		result.Changes = []handoff.Change{{Path: base.Files[0].Path, Action: handoff.Modify}}
		wantRejected(t, result.ValidateAgainst(base, approval(base, result)))
	})
}

func TestMetadataChangesAreDerived(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.File){
		"size": func(f *handoff.File) { f.Size++ },
		"hash": func(f *handoff.File) { f.SHA256 = hash("new") },
		"mode": func(f *handoff.File) { f.Mode = handoff.Executable },
	} {
		t.Run(name, func(t *testing.T) {
			base := baseExport()
			result := collection(t, base)
			mutate(&result.Files[0])
			approved := approval(base, result)
			wantRejected(t, result.ValidateAgainst(base, approved))
			result.Changes = []handoff.Change{{Path: base.Files[0].Path, Action: handoff.Modify}}
			if err := result.ValidateAgainst(base, approved); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInventoryUnionRejectsTransitions(t *testing.T) {
	for _, pair := range [][2]string{{"a", "a/b"}, {"a/b", "a"}, {"Src/old", "src/new"}, {"A.txt", "a.txt"}, {"cafe\u0301.txt", "caf\u00e9.txt"}, {"cafe\u0301/old", "caf\u00e9/new"}} {
		t.Run(pair[0]+"->"+pair[1], func(t *testing.T) {
			base := baseExport()
			base.Files[0].Path = pair[0]
			result := collection(t, base)
			result.Files = []handoff.File{file(pair[1], "new")}
			result.Changes = []handoff.Change{{Path: pair[0], Action: handoff.Delete}, {Path: pair[1], Action: handoff.Add}}
			sort.Slice(result.Changes, func(i, j int) bool { return result.Changes[i].Path < result.Changes[j].Path })
			// V1 can reject these known-unsafe transition paths structurally, before
			// baseline/approval binding; neither layer may accept the transition.
			_, err := handoff.DecodeCollection(marshal(t, result))
			wantError(t, err, handoff.ErrInvalidPath)
			wantRejected(t, result.ValidateAgainst(base, approval(base, result)))
		})
	}
}

func TestCurrentLocalApproval(t *testing.T) {
	for name, mutate := range map[string]func(*handoff.Approval){
		"revoked":                      func(a *handoff.Approval) { a.Approved = false },
		"missing digest":               func(a *handoff.Approval) { a.Digest = "" },
		"uppercase digest":             func(a *handoff.Approval) { a.Digest = strings.Repeat("A", 64) },
		"nil paths":                    func(a *handoff.Approval) { a.Paths = nil },
		"empty paths":                  func(a *handoff.Approval) { a.Paths = []string{} },
		"new path not approved":        func(a *handoff.Approval) { a.Paths = a.Paths[1:] },
		"deleted path not approved":    func(a *handoff.Approval) { a.Paths = append(a.Paths[:2], a.Paths[3:]...) },
		"unsorted":                     func(a *handoff.Approval) { a.Paths[0], a.Paths[1] = a.Paths[1], a.Paths[0] },
		"duplicate":                    func(a *handoff.Approval) { a.Paths = append(a.Paths[:1], a.Paths...) },
		"unsafe":                       func(a *handoff.Approval) { a.Paths = append([]string{"../outside"}, a.Paths...) },
		"directory is not exact grant": func(a *handoff.Approval) { a.Paths = []string{"app", "scripts"} },
		"glob is not grant":            func(a *handoff.Approval) { a.Paths = []string{"**"} },
	} {
		t.Run(name, func(t *testing.T) {
			base, result, approved, observations := changedFixture(t, false)
			mutate(&approved)
			wantError(t, result.ValidateAgainst(base, approved), handoff.ErrPolicyRefused)
			wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrPolicyRefused)
		})
	}
	t.Run("unchanged baseline still needs current approval", func(t *testing.T) {
		base := baseExport()
		result := collection(t, base)
		approved := approval(base, result)
		approved.Approved = false
		wantError(t, handoff.Review(base, result, approved, []handoff.Observation{}), handoff.ErrPolicyRefused)
		approved.Approved, approved.Paths = true, []string{}
		wantError(t, result.ValidateAgainst(base, approved), handoff.ErrPolicyRefused)
	})
	t.Run("unrelated explicit grants do not change authority", func(t *testing.T) {
		base, result, approved, observations := changedFixture(t, true)
		if approved.Digest == base.PolicyDigest {
			t.Fatal("fixture must use a different current digest")
		}
		approved.Paths = append(approved.Paths, "unrelated/local.txt")
		sort.Strings(approved.Paths)
		if err := handoff.Review(base, result, approved, observations); err != nil {
			t.Fatal(err)
		}
		approved.Approved = false
		wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrPolicyRefused)
	})
}

func TestReviewObservations(t *testing.T) {
	for name, mutate := range map[string]func([]handoff.Observation) []handoff.Observation{
		"missing":    func(o []handoff.Observation) []handoff.Observation { return o[1:] },
		"duplicate":  func(o []handoff.Observation) []handoff.Observation { o[1] = o[0]; return o },
		"unsorted":   func(o []handoff.Observation) []handoff.Observation { o[0], o[1] = o[1], o[0]; return o },
		"wrong path": func(o []handoff.Observation) []handoff.Observation { o[0].Path = "unrelated/local"; return o },
		"extra unrelated": func(o []handoff.Observation) []handoff.Observation {
			return append(o, handoff.Observation{Path: "z/local", State: handoff.Present, File: &handoff.File{}})
		},
		"present nil":       func(o []handoff.Observation) []handoff.Observation { o[1].File = nil; return o },
		"absent with file":  func(o []handoff.Observation) []handoff.Observation { o[0].File = o[1].File; return o },
		"unknown with file": func(o []handoff.Observation) []handoff.Observation { o[1].State = handoff.Unknown; return o },
		"invalid state":     func(o []handoff.Observation) []handoff.Observation { o[0].State = "maybe"; return o },
		"file path differs": func(o []handoff.Observation) []handoff.Observation { o[1].File.Path = "elsewhere"; return o },
		"invalid file mode": func(o []handoff.Observation) []handoff.Observation { o[1].File.Mode = "directory"; return o },
		"invalid file size": func(o []handoff.Observation) []handoff.Observation { o[1].File.Size = -1; return o },
		"invalid file hash": func(o []handoff.Observation) []handoff.Observation { o[1].File.SHA256 = "invalid"; return o },
	} {
		t.Run(name, func(t *testing.T) {
			base, result, approved, observations := changedFixture(t, false)
			observations = mutate(observations)
			before := marshal(t, observations)
			wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrInvalidObservation)
			if !bytes.Equal(before, marshal(t, observations)) {
				t.Fatal("observations mutated")
			}
		})
	}
	for name, mutate := range map[string]func([]handoff.Observation){
		"addition already present": func(o []handoff.Observation) {
			f := file(o[0].Path, "new\n")
			o[0].State, o[0].File = handoff.Present, &f
		},
		"old path absent":                 func(o []handoff.Observation) { o[1].State, o[1].File = handoff.Absent, nil },
		"deleted path absent":             func(o []handoff.Observation) { o[2].State, o[2].File = handoff.Absent, nil },
		"local hash changed":              func(o []handoff.Observation) { o[1].File.SHA256 = hash("user edit") },
		"local size changed":              func(o []handoff.Observation) { o[1].File.Size++ },
		"local mode changed":              func(o []handoff.Observation) { o[3].File.Mode = handoff.Executable },
		"returned bytes are not baseline": func(o []handoff.Observation) { f := file(o[1].Path, "changed\n"); o[1].File = &f },
	} {
		t.Run(name, func(t *testing.T) {
			base, result, approved, observations := changedFixture(t, false)
			mutate(observations)
			wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrConflict)
		})
	}
	for i := 0; i < 4; i++ {
		t.Run(fmt.Sprintf("unknown/%d", i), func(t *testing.T) {
			base, result, approved, observations := changedFixture(t, false)
			observations[i].State, observations[i].File = handoff.Unknown, nil
			wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrUncertain)
			approved.Approved = false
			wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrPolicyRefused)
			approved.Approved = true
			result.BaselineDigest = hash("wrong baseline")
			wantError(t, handoff.Review(base, result, approved, observations), handoff.ErrIdentityMismatch)
		})
	}
}

func TestChangeCountBoundary(t *testing.T) {
	base := baseExport()
	base.Files = []handoff.File{}
	result := collection(t, base)
	result.Changes = make([]handoff.Change, handoff.MaxChanges)
	for i := range result.Changes {
		result.Changes[i] = handoff.Change{Path: fmt.Sprintf("f%05d", i), Action: handoff.Delete}
	}
	// Structural decoding does not know a baseline or grant permission to apply.
	if _, err := handoff.DecodeCollection(marshal(t, result)); err != nil {
		t.Fatal(err)
	}
	result.Changes = append(result.Changes, handoff.Change{Path: "z", Action: handoff.Delete})
	_, err := handoff.DecodeCollection(marshal(t, result))
	wantError(t, err, handoff.ErrLimitExceeded)
}

func TestPortableSelectionHelpersRemainPure(t *testing.T) {
	wantError(t, handoff.ValidatePaths(nil), handoff.ErrInvalidManifest)
	if err := handoff.ValidatePaths([]string{}); err != nil {
		t.Fatal(err)
	}
	wantError(t, handoff.ValidatePaths([]string{"a", "a/b"}), handoff.ErrInvalidPath)
	wantError(t, handoff.ValidatePaths(make([]string, handoff.MaxFiles+1)), handoff.ErrLimitExceeded)
	for _, pair := range [][2]string{{"Src/Main.ts", "src/main.ts"}, {"Straße/a", "STRASSE/a"}, {"café/a", "cafe\u0301/a"}} {
		a, err := handoff.PathKey(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		b, err := handoff.PathKey(pair[1])
		if err != nil || a != b {
			t.Fatalf("comparison keys: %q %q %v", a, b, err)
		}
	}
	_, err := handoff.PathKey("../outside")
	wantError(t, err, handoff.ErrInvalidPath)
	if err := handoff.ValidateInventory(baseExport().Files); err != nil {
		t.Fatal(err)
	}
}
