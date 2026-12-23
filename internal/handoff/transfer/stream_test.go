package transfer_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

const (
	wireMagic   = "YGG-HANDOFF-TRANSFER\x00\x01\n"
	wireEnd     = "YGG-HANDOFF-END\x00\n"
	operation   = "11111111-1111-4111-8111-111111111111"
	workspace   = "22222222-2222-4222-9222-222222222222"
	incarnation = "33333333-3333-4333-a333-333333333333"
	otherID     = "44444444-4444-4444-b444-444444444444"
)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func marshal(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixture(paths, contents []string) handoff.Export {
	m := handoff.Export{
		Contract: handoff.Contract, Version: handoff.Version,
		OperationID: operation, WorkspaceID: workspace, Incarnation: incarnation,
		PolicyDigest: digest([]byte("synthetic policy")), Files: []handoff.File{},
	}
	for i, path := range paths {
		m.Files = append(m.Files, handoff.File{Path: path, Size: int64(len(contents[i])),
			SHA256: digest([]byte(contents[i])), Mode: handoff.Regular})
	}
	return m
}

func expected(t *testing.T, m handoff.Export) transfer.Expected {
	t.Helper()
	return transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID,
		Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest(marshal(t, m))}
}

// Construct framing independently of Encode, including the protocol literals.
func wire(header []byte, bodies ...string) []byte {
	b := append([]byte{}, wireMagic...)
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(header)))
	b = append(b, n[:]...)
	b = append(b, header...)
	for _, body := range bodies {
		b = append(b, body...)
	}
	return append(b, wireEnd...)
}

func wantError(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}

func wantFailed(t *testing.T, v transfer.Verified, err, target error) {
	t.Helper()
	wantError(t, err, target)
	if v != (transfer.Verified{}) {
		t.Fatalf("partial verification: %+v", v)
	}
}

func wantVerified(t *testing.T, v transfer.Verified, m handoff.Export) {
	t.Helper()
	var total int64
	for _, f := range m.Files {
		total += f.Size
	}
	want := transfer.Verified{Contract: "ygg.handoff.stream-verification.v1", Version: 1,
		Disposition: "stream_verified", OperationID: m.OperationID, WorkspaceID: m.WorkspaceID,
		Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest,
		ManifestDigest: expected(t, m).ManifestDigest, Files: len(m.Files), Bytes: total}
	if v != want {
		t.Fatalf("verified = %+v, want %+v", v, want)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type source struct {
	io.Reader
	closes   int
	closeErr error
}

func (s *source) Close() error { s.closes++; return s.closeErr }

func TestGoldenWireAndSyntheticLayouts(t *testing.T) {
	if transfer.Magic != wireMagic || transfer.End != wireEnd || transfer.Version != 1 || transfer.BufferBytes != 64<<10 {
		t.Fatal("wire constants changed")
	}
	for _, tc := range []struct {
		name          string
		paths, bodies []string
	}{
		{"typescript", []string{"app/main.ts", "scripts/check.ts"}, []string{"export const x = 1;\n", "check\x00\n"}},
		{"python", []string{"pkg/main.py", "tools/check.py"}, []string{"print('synthetic')\n", "check\n"}},
		{"zero files", []string{}, []string{}},
		{"zero bytes", []string{"empty.py", "main.py"}, []string{"", "x"}},
		{"multiple chunks", []string{"data.ts"}, []string{strings.Repeat("ab\x00", (64<<10)/3+17)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fixture(tc.paths, tc.bodies)
			if len(m.Files) > 1 {
				m.Files[1].Mode = handoff.Executable
			}
			before := marshal(t, m)
			// The golden header spells out every Export and File field, not an
			// encoder-produced header or a second invocation of Encode.
			entries := make([]string, 0, len(m.Files))
			for _, f := range m.Files {
				entries = append(entries, fmt.Sprintf(`{"path":%q,"size":%d,"sha256":%q,"mode":%q}`, f.Path, f.Size, f.SHA256, f.Mode))
			}
			header := []byte(fmt.Sprintf(`{"contract":"ygg.handoff.v1","version":1,"operation_id":%q,"workspace_id":%q,"incarnation":%q,"policy_digest":%q,"files":[%s]}`,
				operation, workspace, incarnation, m.PolicyDigest, strings.Join(entries, ",")))
			golden := wire(header, tc.bodies...)
			var encoded bytes.Buffer
			var opened []*source
			next := 0
			err := transfer.Encode(context.Background(), &encoded, m, func(f handoff.File) (io.ReadCloser, error) {
				if next >= len(m.Files) || f != m.Files[next] {
					t.Fatalf("out of order source: %+v", f)
				}
				s := &source{Reader: strings.NewReader(tc.bodies[next])}
				opened = append(opened, s)
				next++
				return s, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(encoded.Bytes(), golden) {
				t.Fatal("Encode differs from independent golden wire")
			}
			if next != len(m.Files) {
				t.Fatal("source skipped")
			}
			for _, s := range opened {
				if s.closes != 1 {
					t.Fatalf("source closed %d times", s.closes)
				}
			}
			d, err := transfer.Open(context.Background(), bytes.NewReader(golden), expected(t, m))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(d.Manifest(), m) {
				t.Fatal("manifest differs")
			}
			for i := range m.Files {
				var got bytes.Buffer
				writes := 0
				err := d.ReadFile(writerFunc(func(p []byte) (int, error) {
					if len(p) > 64<<10 {
						t.Fatalf("unbounded payload write: %d", len(p))
					}
					writes++
					return got.Write(p)
				}))
				if err != nil || got.String() != tc.bodies[i] {
					t.Fatalf("file %d: %q, %v", i, got.String(), err)
				}
				if len(tc.bodies[i]) > 64<<10 && writes < 2 {
					t.Fatal("large file was not chunked")
				}
			}
			v, err := d.Finish()
			if err != nil {
				t.Fatal(err)
			}
			wantVerified(t, v, m)
			wantError(t, d.ReadFile(io.Discard), transfer.ErrState)
			v, err = d.Finish()
			wantFailed(t, v, err, transfer.ErrState)
			v, err = transfer.Verify(context.Background(), bytes.NewReader(golden), expected(t, m))
			if err != nil {
				t.Fatal(err)
			}
			wantVerified(t, v, m)
			if !bytes.Equal(before, marshal(t, m)) {
				t.Fatal("input manifest mutated")
			}
		})
	}
}

func TestCanonicalHeaderDigestAndClone(t *testing.T) {
	m := fixture([]string{"main.py"}, []string{"x"})
	header := marshal(t, m)
	var reordered map[string]any
	if err := json.Unmarshal(header, &reordered); err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(reordered, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(pretty, header) || digest(pretty) == expected(t, m).ManifestDigest {
		t.Fatal("fixture is not noncanonical")
	}
	raw := wire(pretty, "x")
	before := bytes.Clone(raw)
	d, err := transfer.Open(context.Background(), bytes.NewReader(raw), expected(t, m))
	if err != nil {
		t.Fatal(err)
	}
	clone := d.Manifest()
	clone.OperationID = otherID
	clone.Files[0].Path, clone.Files[0].SHA256, clone.Files[0].Size = "changed", digest(nil), 0
	clone.Files = append(clone.Files, handoff.File{})
	if !reflect.DeepEqual(d.Manifest(), m) {
		t.Fatal("Manifest aliases decoder state")
	}
	if err := d.ReadFile(io.Discard); err != nil {
		t.Fatal(err)
	}
	v, err := d.Finish()
	if err != nil {
		t.Fatal(err)
	}
	wantVerified(t, v, m)
	if !bytes.Equal(raw, before) || !bytes.Equal(header, marshal(t, m)) {
		t.Fatal("input mutated")
	}
}

func TestExpectedValidationAndIdentityBeforeBody(t *testing.T) {
	m := fixture([]string{"main.ts"}, []string{"x"})
	base := expected(t, m)
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*transfer.Expected){
		"missing operation":               func(e *transfer.Expected) { e.OperationID = "" },
		"uppercase UUID":                  func(e *transfer.Expected) { e.OperationID = "ABCDEFAB-ABCD-4ABC-8ABC-ABCDEFABCDEF" },
		"UUID version":                    func(e *transfer.Expected) { e.WorkspaceID = "22222222-2222-1222-9222-222222222222" },
		"UUID variant":                    func(e *transfer.Expected) { e.Incarnation = "33333333-3333-4333-7333-333333333333" },
		"UUID braces":                     func(e *transfer.Expected) { e.OperationID = "{" + operation + "}" },
		"UUID suffix":                     func(e *transfer.Expected) { e.OperationID += "\n" },
		"operation workspace duplicate":   func(e *transfer.Expected) { e.OperationID = e.WorkspaceID },
		"operation incarnation duplicate": func(e *transfer.Expected) { e.OperationID = e.Incarnation },
		"workspace incarnation duplicate": func(e *transfer.Expected) { e.WorkspaceID = e.Incarnation },
		"policy empty":                    func(e *transfer.Expected) { e.PolicyDigest = "" },
		"policy uppercase":                func(e *transfer.Expected) { e.PolicyDigest = strings.Repeat("A", 64) },
		"policy nonhex":                   func(e *transfer.Expected) { e.PolicyDigest = strings.Repeat("g", 64) },
		"manifest short":                  func(e *transfer.Expected) { e.ManifestDigest = "abc" },
		"manifest uppercase":              func(e *transfer.Expected) { e.ManifestDigest = strings.Repeat("A", 64) },
		"manifest suffix":                 func(e *transfer.Expected) { e.ManifestDigest += "\n" },
	} {
		t.Run(name, func(t *testing.T) {
			e := base
			change(&e)
			if e.Validate() == nil {
				t.Fatal("invalid Expected accepted")
			}
			calls := 0
			d, err := transfer.Open(context.Background(), readerFunc(func([]byte) (int, error) { calls++; return 0, io.EOF }), e)
			if err == nil || d != nil || calls != 0 {
				t.Fatalf("invalid Expected consumed input: %v, calls=%d", err, calls)
			}
		})
	}
	for name, change := range map[string]func(*transfer.Expected){
		"operation":   func(e *transfer.Expected) { e.OperationID = otherID },
		"workspace":   func(e *transfer.Expected) { e.WorkspaceID = otherID },
		"incarnation": func(e *transfer.Expected) { e.Incarnation = otherID },
		"policy":      func(e *transfer.Expected) { e.PolicyDigest = digest([]byte("other")) },
		"manifest":    func(e *transfer.Expected) { e.ManifestDigest = digest([]byte("other")) },
	} {
		t.Run("mismatch/"+name, func(t *testing.T) {
			e := base
			change(&e)
			if err := e.Validate(); err != nil {
				t.Fatal(err)
			}
			headerOnly := wire(marshal(t, m))
			r := bytes.NewReader(headerOnly[:len(headerOnly)-len(wireEnd)])
			bodyReads := 0
			d, err := transfer.Open(context.Background(), readerFunc(func(p []byte) (int, error) {
				if r.Len() == 0 {
					bodyReads++
					return 0, errors.New("body must not be read")
				}
				return r.Read(p)
			}), e)
			wantError(t, err, handoff.ErrIdentityMismatch)
			if d != nil || bodyReads != 0 || r.Len() != 0 {
				t.Fatal("identity check crossed header boundary")
			}
		})
	}
}

func TestEveryPrefixIsTruncated(t *testing.T) {
	m := fixture([]string{"a"}, []string{"xy"})
	raw := wire(marshal(t, m), "xy")
	for n := 0; n < len(raw); n++ {
		v, err := transfer.Verify(context.Background(), bytes.NewReader(raw[:n]), expected(t, m))
		if !errors.Is(err, transfer.ErrTruncated) || v != (transfer.Verified{}) {
			t.Fatalf("prefix %d/%d: %+v, %v", n, len(raw), v, err)
		}
	}
}

func TestBadFramingAndStrictExport(t *testing.T) {
	m := fixture([]string{"a"}, []string{""})
	header := string(marshal(t, m))
	for name, bad := range map[string]string{
		"malformed": "{", "empty": "", "null": "null", "array": "[]",
		"duplicate root":     strings.Replace(header, `"version":1`, `"version":1,"version":1`, 1),
		"escaped duplicate":  strings.Replace(header, `"version":1`, `"version":1,"vers\u0069on":1`, 1),
		"duplicate file":     strings.Replace(header, `"size":0`, `"size":0,"size":0`, 1),
		"missing zero size":  strings.Replace(header, `"size":0,`, ``, 1),
		"unknown root":       `{"extra":1,` + header[1:],
		"unknown file":       strings.Replace(header, `"size":0`, `"size":0,"extra":1`, 1),
		"case alias":         strings.Replace(header, `"version"`, `"Version"`, 1),
		"null size":          strings.Replace(header, `"size":0`, `"size":null`, 1),
		"null files":         strings.Replace(header, string(marshal(t, m.Files)), `null`, 1),
		"decimal size":       strings.Replace(header, `"size":0`, `"size":0.0`, 1),
		"wrong contract":     strings.Replace(header, handoff.Contract, "ygg.handoff.v2", 1),
		"wrong version":      strings.Replace(header, `"version":1`, `"version":2`, 1),
		"unsafe path":        strings.Replace(header, `"path":"a"`, `"path":"../a"`, 1),
		"negative size":      strings.Replace(header, `"size":0`, `"size":-1`, 1),
		"oversized file":     strings.Replace(header, `"size":0`, `"size":67108865`, 1),
		"wrong empty hash":   strings.Replace(header, m.Files[0].SHA256, digest([]byte("not empty")), 1),
		"unsupported mode":   strings.Replace(header, `"mode":"regular"`, `"mode":"symlink"`, 1),
		"duplicate identity": strings.Replace(header, incarnation, workspace, 1),
		"duplicate path":     strings.Replace(header, string(marshal(t, m.Files)), string(marshal(t, []handoff.File{m.Files[0], m.Files[0]})), 1),
		"extra JSON":         header + `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			d, err := transfer.Open(context.Background(), bytes.NewReader(wire([]byte(bad))), expected(t, m))
			if err == nil || d != nil {
				t.Fatal("invalid header accepted")
			}
		})
	}
	// Every field is mandatory, including each zero-valued File.size.
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(header), &root); err != nil {
		t.Fatal(err)
	}
	for key := range root {
		t.Run("missing/"+key, func(t *testing.T) {
			copyRoot := make(map[string]json.RawMessage)
			for k, v := range root {
				if k != key {
					copyRoot[k] = v
				}
			}
			d, err := transfer.Open(context.Background(), bytes.NewReader(wire(marshal(t, copyRoot))), expected(t, m))
			if err == nil || d != nil {
				t.Fatal("missing Export field accepted")
			}
		})
	}
	for _, key := range []string{"path", "size", "sha256", "mode"} {
		t.Run("missing/file/"+key, func(t *testing.T) {
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(marshal(t, m.Files[0]), &entry); err != nil {
				t.Fatal(err)
			}
			delete(entry, key)
			bad := strings.Replace(header, string(marshal(t, m.Files)), string(marshal(t, []any{entry})), 1)
			d, err := transfer.Open(context.Background(), bytes.NewReader(wire([]byte(bad))), expected(t, m))
			if err == nil || d != nil {
				t.Fatal("missing File field accepted")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		length uint32
		want   error
	}{
		{"zero", 0, handoff.ErrLimitExceeded}, {"one", 1, handoff.ErrInvalidManifest},
		{"over cap", (8 << 20) + 1, handoff.ErrLimitExceeded}, {"uint32 max", ^uint32(0), handoff.ErrLimitExceeded},
	} {
		t.Run("length/"+tc.name, func(t *testing.T) {
			b := append([]byte{}, wireMagic...)
			var n [4]byte
			binary.BigEndian.PutUint32(n[:], tc.length)
			b = append(b, n[:]...)
			if tc.length == 1 {
				b = append(b, '{')
			}
			d, err := transfer.Open(context.Background(), bytes.NewReader(b), expected(t, m))
			wantError(t, err, tc.want)
			if d != nil {
				t.Fatal("invalid length yielded decoder")
			}
		})
	}
	for _, offset := range []int{0, len(wireMagic) - 2} {
		b := wire([]byte(header))
		b[offset] ^= 1
		d, err := transfer.Open(context.Background(), bytes.NewReader(b), expected(t, m))
		wantError(t, err, transfer.ErrProtocol)
		if d != nil {
			t.Fatal("bad magic/version yielded decoder")
		}
	}
	// Exactly 8 MiB is legal; use whitespace, not millions of entries.
	padded := bytes.Repeat([]byte{' '}, 8<<20)
	copy(padded, header)
	v, err := transfer.Verify(context.Background(), bytes.NewReader(wire(padded)), expected(t, m))
	if err != nil {
		t.Fatal(err)
	}
	wantVerified(t, v, m)
}

func TestCorruptionTrailerAndActualEOF(t *testing.T) {
	m := fixture([]string{"a"}, []string{"xy"})
	header := marshal(t, m)
	good := wire(header, "xy")
	badEnd := bytes.Clone(good)
	badEnd[len(badEnd)-1] ^= 1
	for _, tc := range []struct {
		name string
		raw  []byte
		want error
	}{
		{"corrupt file", wire(header, "xz"), handoff.ErrContentMismatch},
		{"wrong trailer", badEnd, transfer.ErrProtocol},
		{"trailing byte", append(bytes.Clone(good), 0), transfer.ErrTrailing},
		{"concatenation", append(bytes.Clone(good), good...), transfer.ErrTrailing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := transfer.Verify(context.Background(), bytes.NewReader(tc.raw), expected(t, m))
			wantFailed(t, v, err, tc.want)
		})
	}
	for _, tc := range []struct {
		name string
		tail readerFunc
		want error
	}{
		{"EOF error", func([]byte) (int, error) { return 0, errors.New("transport") }, transfer.ErrIO},
		{"EOF no progress", func([]byte) (int, error) { return 0, nil }, transfer.ErrIO},
		{"byte with EOF", func(p []byte) (int, error) { p[0] = 'x'; return 1, io.EOF }, transfer.ErrTrailing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			tail := readerFunc(func(p []byte) (int, error) { calls++; return tc.tail(p) })
			v, err := transfer.Verify(context.Background(), io.MultiReader(bytes.NewReader(good), tail), expected(t, m))
			wantFailed(t, v, err, tc.want)
			wantCalls := 1
			if tc.name == "EOF no progress" {
				wantCalls = 100
			}
			if calls != wantCalls {
				t.Fatalf("EOF calls = %d, want %d", calls, wantCalls)
			}
		})
	}
}

func TestDecoderFailurePoisonsAndCannotSkip(t *testing.T) {
	m := fixture([]string{"a", "b"}, []string{"x", "y"})
	for _, mode := range []string{"finish early", "finish after one", "nil sink", "short sink", "error sink", "corrupt", "extra read"} {
		t.Run(mode, func(t *testing.T) {
			body := "x"
			if mode == "corrupt" {
				body = "z"
			}
			d, err := transfer.Open(context.Background(), bytes.NewReader(wire(marshal(t, m), body, "y")), expected(t, m))
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "finish early":
				v, err := d.Finish()
				wantFailed(t, v, err, transfer.ErrState)
			case "finish after one":
				if err := d.ReadFile(io.Discard); err != nil {
					t.Fatal(err)
				}
				v, err := d.Finish()
				wantFailed(t, v, err, transfer.ErrState)
			case "nil sink":
				wantError(t, d.ReadFile(nil), transfer.ErrState)
			case "short sink":
				wantError(t, d.ReadFile(writerFunc(func(p []byte) (int, error) { return len(p) - 1, nil })), transfer.ErrIO)
			case "error sink":
				wantError(t, d.ReadFile(writerFunc(func(p []byte) (int, error) { return len(p), errors.New("sink") })), transfer.ErrIO)
			case "corrupt":
				wantError(t, d.ReadFile(io.Discard), handoff.ErrContentMismatch)
			case "extra read":
				for range m.Files {
					if err := d.ReadFile(io.Discard); err != nil {
						t.Fatal(err)
					}
				}
				wantError(t, d.ReadFile(io.Discard), transfer.ErrState)
			}
			wantError(t, d.ReadFile(io.Discard), transfer.ErrState)
			v, err := d.Finish()
			wantFailed(t, v, err, transfer.ErrState)
		})
	}
}

func TestFinishFailurePoisons(t *testing.T) {
	m := fixture([]string{"a"}, []string{"x"})
	for _, mode := range []string{"truncated trailer", "wrong trailer", "trailing byte", "cancel before finish", "cancel at EOF"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			raw := wire(marshal(t, m), "x")
			want := transfer.ErrProtocol
			switch mode {
			case "truncated trailer":
				raw = raw[:len(raw)-1]
				want = transfer.ErrTruncated
			case "wrong trailer":
				raw[len(raw)-1] ^= 1
			case "trailing byte":
				raw = append(raw, 'x')
				want = transfer.ErrTrailing
			case "cancel before finish", "cancel at EOF":
				want = context.Canceled
			}
			r := bytes.NewReader(raw)
			reads := 0
			input := readerFunc(func(p []byte) (int, error) {
				reads++
				n, err := r.Read(p)
				if mode == "cancel at EOF" && err == io.EOF {
					cancel()
				}
				return n, err
			})
			d, err := transfer.Open(ctx, input, expected(t, m))
			if err != nil {
				t.Fatal(err)
			}
			if err := d.ReadFile(io.Discard); err != nil {
				t.Fatal(err)
			}
			if mode == "cancel before finish" {
				cancel()
			}
			v, err := d.Finish()
			wantFailed(t, v, err, want)
			before := reads
			v, err = d.Finish()
			wantFailed(t, v, err, transfer.ErrState)
			wantError(t, d.ReadFile(io.Discard), transfer.ErrState)
			if reads != before {
				t.Fatal("failed decoder resumed reading")
			}
		})
	}
}

func TestShortAndFailingReaders(t *testing.T) {
	m := fixture([]string{"a"}, []string{"xy"})
	good := wire(marshal(t, m), "xy")
	r := bytes.NewReader(good)
	v, err := transfer.Verify(context.Background(), readerFunc(func(p []byte) (int, error) {
		if len(p) > 1 {
			p = p[:1]
		}
		n, err := r.Read(p)
		if r.Len() == 0 {
			return n, io.EOF
		}
		return n, err
	}), expected(t, m))
	if err != nil {
		t.Fatal(err)
	}
	wantVerified(t, v, m)
	for _, stage := range []string{"header", "body"} {
		for _, mode := range []string{"error", "data error", "unexpected EOF", "stall", "negative", "oversized"} {
			t.Run(stage+"/"+mode, func(t *testing.T) {
				calls := 0
				bad := readerFunc(func(p []byte) (int, error) {
					calls++
					switch mode {
					case "error":
						return 0, errors.New("reader")
					case "data error":
						p[0] = 'x'
						return 1, errors.New("reader")
					case "unexpected EOF":
						return 0, io.ErrUnexpectedEOF
					case "negative":
						return -1, nil
					case "oversized":
						return len(p) + 1, nil
					default:
						return 0, nil
					}
				})
				var input io.Reader = bad
				if stage == "body" {
					prefix := wire(marshal(t, m))
					input = io.MultiReader(bytes.NewReader(prefix[:len(prefix)-len(wireEnd)]), bad)
				}
				want := transfer.ErrIO
				if mode == "unexpected EOF" {
					want = transfer.ErrTruncated
				}
				v, err := transfer.Verify(context.Background(), input, expected(t, m))
				wantFailed(t, v, err, want)
				wantCalls := 1
				if mode == "stall" {
					wantCalls = 100
				}
				if calls != wantCalls {
					t.Fatalf("reads = %d, want %d", calls, wantCalls)
				}
			})
		}
	}
	// Progress resets the consecutive-stall budget.
	r = bytes.NewReader(good)
	calls := 0
	v, err = transfer.Verify(context.Background(), readerFunc(func(p []byte) (int, error) {
		calls++
		if calls%100 != 0 {
			return 0, nil
		}
		return r.Read(p[:1])
	}), expected(t, m))
	if err != nil {
		t.Fatal(err)
	}
	wantVerified(t, v, m)
}

func TestEncoderSourceAndOutputFailures(t *testing.T) {
	m := fixture([]string{"a", "b"}, []string{"xy", "z"})
	for _, mode := range []string{"open error", "nil source", "source and error", "truncated", "extra", "corrupt", "read error", "no progress", "EOF no progress", "EOF error", "close error"} {
		t.Run(mode, func(t *testing.T) {
			before := marshal(t, m)
			var out bytes.Buffer
			calls, reads := 0, 0
			s := &source{Reader: strings.NewReader("xy")}
			want := transfer.ErrIO
			switch mode {
			case "truncated":
				s.Reader = strings.NewReader("x")
				want = transfer.ErrTruncated
			case "extra":
				s.Reader = strings.NewReader("xyz")
				want = transfer.ErrTrailing
			case "corrupt":
				s.Reader = strings.NewReader("xz")
				want = handoff.ErrContentMismatch
			case "read error":
				s.Reader = readerFunc(func([]byte) (int, error) { return 0, errors.New("source") })
			case "no progress":
				s.Reader = readerFunc(func([]byte) (int, error) { reads++; return 0, nil })
			case "EOF no progress":
				s.Reader = io.MultiReader(strings.NewReader("xy"), readerFunc(func([]byte) (int, error) { reads++; return 0, nil }))
			case "EOF error":
				s.Reader = io.MultiReader(strings.NewReader("xy"), readerFunc(func([]byte) (int, error) { return 0, errors.New("EOF") }))
			case "close error":
				s.closeErr = errors.New("close")
			}
			err := transfer.Encode(context.Background(), &out, m, func(f handoff.File) (io.ReadCloser, error) {
				calls++
				if f != m.Files[0] {
					t.Fatal("advanced after failed source")
				}
				switch mode {
				case "open error":
					return nil, errors.New("open")
				case "nil source":
					return nil, nil
				case "source and error":
					return s, errors.New("open")
				default:
					return s, nil
				}
			})
			wantError(t, err, want)
			if calls != 1 || bytes.HasSuffix(out.Bytes(), []byte(wireEnd)) {
				t.Fatal("failed source advanced or emitted trailer")
			}
			wantCloses := 1
			if mode == "open error" || mode == "nil source" {
				wantCloses = 0
			}
			if s.closes != wantCloses {
				t.Fatalf("closes = %d, want %d", s.closes, wantCloses)
			}
			if (mode == "no progress" || mode == "EOF no progress") && reads != 100 {
				t.Fatalf("stalls = %d", reads)
			}
			if !bytes.Equal(before, marshal(t, m)) {
				t.Fatal("failed Encode mutated manifest")
			}
		})
	}
	for _, failAt := range []int{1, 2, 3, 4, 5, 6} {
		for _, mode := range []string{"short", "zero", "error"} {
			t.Run(fmt.Sprintf("writer/%d/%s", failAt, mode), func(t *testing.T) {
				writes := 0
				var sources []*source
				err := transfer.Encode(context.Background(), writerFunc(func(p []byte) (int, error) {
					writes++
					if writes == failAt {
						if mode == "short" {
							return len(p) - 1, nil
						}
						if mode == "zero" {
							return 0, nil
						}
						return len(p), errors.New("output")
					}
					return len(p), nil
				}), m, func(f handoff.File) (io.ReadCloser, error) {
					body := "xy"
					if f.Path == "b" {
						body = "z"
					}
					s := &source{Reader: strings.NewReader(body)}
					sources = append(sources, s)
					return s, nil
				})
				wantError(t, err, transfer.ErrIO)
				if writes != failAt {
					t.Fatalf("writes = %d, want %d", writes, failAt)
				}
				for _, s := range sources {
					if s.closes != 1 {
						t.Fatal("failed output leaked source")
					}
				}
			})
		}
	}
}

func TestContextCancellation(t *testing.T) {
	m := fixture([]string{"a"}, []string{"xy"})
	good := wire(marshal(t, m), "xy")
	for _, stage := range []string{"before", "header", "body", "final EOF"} {
		t.Run("decode/"+stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if stage == "before" {
				cancel()
			}
			r := bytes.NewReader(good)
			bodyStart := len(wireMagic) + 4 + len(marshal(t, m))
			reads := 0
			v, err := transfer.Verify(ctx, readerFunc(func(p []byte) (int, error) {
				reads++
				pos := len(good) - r.Len()
				n, err := r.Read(p)
				if stage == "header" || (stage == "body" && pos == bodyStart) || (stage == "final EOF" && pos == len(good)) {
					cancel()
				}
				return n, err
			}), expected(t, m))
			wantFailed(t, v, err, context.Canceled)
			if stage == "before" && reads != 0 {
				t.Fatal("canceled decode read input")
			}
		})
	}
	for _, stage := range []string{"before", "header write", "body read", "body write", "source EOF", "trailer write"} {
		t.Run("encode/"+stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if stage == "before" {
				cancel()
			}
			writes, opens := 0, 0
			r := strings.NewReader("xy")
			s := &source{Reader: readerFunc(func(p []byte) (int, error) {
				atEOF := r.Len() == 0
				n, err := r.Read(p)
				if (stage == "body read" && !atEOF) || (stage == "source EOF" && atEOF) {
					cancel()
				}
				return n, err
			})}
			err := transfer.Encode(ctx, writerFunc(func(p []byte) (int, error) {
				writes++
				if (stage == "header write" && writes == 1) || (stage == "body write" && writes == 4) || (stage == "trailer write" && writes == 5) {
					cancel()
				}
				return len(p), nil
			}), m, func(handoff.File) (io.ReadCloser, error) { opens++; return s, nil })
			wantError(t, err, context.Canceled)
			if s.closes != opens {
				t.Fatal("cancellation leaked source")
			}
			if stage == "before" && (writes != 0 || opens != 0) {
				t.Fatal("canceled Encode performed I/O")
			}
		})
	}
	// Cancellation between API calls also poisons an already-open decoder.
	ctx, cancel := context.WithCancel(context.Background())
	d, err := transfer.Open(ctx, bytes.NewReader(good), expected(t, m))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	wantError(t, d.ReadFile(io.Discard), context.Canceled)
	wantError(t, d.ReadFile(io.Discard), transfer.ErrState)
	v, err := d.Finish()
	wantFailed(t, v, err, transfer.ErrState)
}

func TestInvalidArgumentsAndManifestDoNoIO(t *testing.T) {
	m := fixture([]string{"a"}, []string{"x"})
	for _, mode := range []string{"nil context", "nil output", "nil opener", "bad manifest", "unsorted manifest", "nil files"} {
		t.Run(mode, func(t *testing.T) {
			candidate := m
			candidate.Files = append([]handoff.File{}, m.Files...)
			ctx := context.Background()
			writes, opens := 0, 0
			var out io.Writer = writerFunc(func(p []byte) (int, error) { writes++; return len(p), nil })
			var open func(handoff.File) (io.ReadCloser, error) = func(handoff.File) (io.ReadCloser, error) { opens++; return io.NopCloser(strings.NewReader("x")), nil }
			switch mode {
			case "nil context":
				ctx = nil
			case "nil output":
				out = nil
			case "nil opener":
				open = nil
			case "bad manifest":
				candidate.Files[0].Path = "../escape"
			case "unsorted manifest":
				candidate.Files = append(candidate.Files, handoff.File{Path: "A", Size: 1, SHA256: digest([]byte("x")), Mode: handoff.Regular})
			case "nil files":
				candidate.Files = nil
			}
			before := marshal(t, candidate)
			if err := transfer.Encode(ctx, out, candidate, open); err == nil {
				t.Fatal("invalid arguments accepted")
			}
			if writes != 0 || opens != 0 || !bytes.Equal(before, marshal(t, candidate)) {
				t.Fatal("invalid Encode did I/O or mutated input")
			}
		})
	}
	for _, nilContext := range []bool{false, true} {
		ctx := context.Background()
		var in io.Reader
		if nilContext {
			ctx = nil
			in = bytes.NewReader(nil)
		}
		d, err := transfer.Open(ctx, in, expected(t, m))
		wantError(t, err, transfer.ErrProtocol)
		if d != nil {
			t.Fatal("invalid Open yielded decoder")
		}
	}
	// Empty inventories require no source callback.
	empty := fixture(nil, nil)
	var out bytes.Buffer
	if err := transfer.Encode(context.Background(), &out, empty, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), wire(marshal(t, empty))) {
		t.Fatal("empty encoding differs")
	}
}
