package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sampleExpectations() expectations {
	return expectations{
		source: strings.Repeat("1", 64), binary: strings.Repeat("2", 64),
		destination: strings.Repeat("3", 64), staging: strings.Repeat("4", 64),
		arch: "arm64", profile: "xfs", root: "0:abcd:123", kernel: "6.12.1-historical", uid: 1234,
	}
}

func sampleReport(e expectations) report {
	name, inodes := profileDetails(e.profile)
	r := report{
		Format: reportFormat, Status: "fixtures_passed_pending_owner_review",
		Platform:     platform{OS: "linux", Arch: e.arch, Kernel: e.kernel, UID: e.uid, EUID: e.uid},
		SourceDigest: e.source, BinaryDigest: e.binary, Profile: e.profile,
		DestinationPolicy: e.destination, StagingPolicy: e.staging,
		Observation: observation{RootIdentity: e.root, Filesystem: e.profile, Profile: name, InodeAccounting: inodes},
		RunID:       "dq-0123456789ab4def8123456789abcdef", Cleanup: "verified_removed",
	}
	for _, name := range fixtureNames {
		r.Fixtures = append(r.Fixtures, outcome{Name: name, Status: "passed"})
	}
	return r
}

func encode(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sampleArgs(e expectations) []string {
	return []string{
		"--source-digest=" + e.source, "--binary-digest=" + e.binary,
		"--destination-policy=" + e.destination, "--staging-policy=" + e.staging,
		"--arch=" + e.arch, "--profile=" + e.profile, "--root-identity=" + e.root,
		"--kernel=" + e.kernel, fmt.Sprintf("--uid=%d", e.uid), "--exit-code=0",
	}
}

func TestAcceptedProfilesAndArchitectures(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		for _, profile := range []string{"xfs", "btrfs"} {
			e := sampleExpectations()
			e.arch, e.profile = arch, profile
			t.Run(arch+"/"+profile, func(t *testing.T) {
				data := encode(t, sampleReport(e))
				if err := review(bytes.NewReader(data), e); err != nil {
					t.Fatal(err)
				}
				// The entire input, including whitespace, is subject to the byte cap.
				data = append(data, bytes.Repeat([]byte(" "), maxReport-len(data))...)
				if err := review(bytes.NewReader(data), e); err != nil {
					t.Fatalf("exact byte cap: %v", err)
				}
				if review(bytes.NewReader(append(data, ' ')), e) == nil {
					t.Fatal("accepted over cap")
				}
			})
		}
	}
}

func TestSemanticRefusals(t *testing.T) {
	cases := map[string]func(*report){
		"format": func(r *report) { r.Format += ".future" },
		"status": func(r *report) { r.Status = "passed" },
		"preflight": func(r *report) {
			r.Status = "preflight_only_no_fixtures_run"
			r.Fixtures = []outcome{}
			r.RunID = ""
			r.Cleanup = "not_created"
		},
		"preflight failed":    func(r *report) { r.Status = "preflight_failed" },
		"fixtures failed":     func(r *report) { r.Status = "fixtures_failed" },
		"incomplete":          func(r *report) { r.Status = "fixtures_incomplete" },
		"cleanup failed":      func(r *report) { r.Status = "cleanup_failed" },
		"source":              func(r *report) { r.SourceDigest = strings.Repeat("a", 64) },
		"binary":              func(r *report) { r.BinaryDigest = strings.Repeat("b", 64) },
		"destination":         func(r *report) { r.DestinationPolicy = strings.Repeat("c", 64) },
		"staging":             func(r *report) { r.StagingPolicy = strings.Repeat("d", 64) },
		"os":                  func(r *report) { r.Platform.OS = "darwin" },
		"arch":                func(r *report) { r.Platform.Arch = "amd64" },
		"unsupported arch":    func(r *report) { r.Platform.Arch = "386" },
		"uid":                 func(r *report) { r.Platform.UID++ },
		"euid":                func(r *report) { r.Platform.EUID++ },
		"root uid":            func(r *report) { r.Platform.UID = 0; r.Platform.EUID = 0 },
		"kernel":              func(r *report) { r.Platform.Kernel = "6.12.2" },
		"empty kernel":        func(r *report) { r.Platform.Kernel = "" },
		"profile":             func(r *report) { r.Profile = "btrfs" },
		"root identity":       func(r *report) { r.Observation.RootIdentity = "0:abcd:124" },
		"filesystem":          func(r *report) { r.Observation.Filesystem = "btrfs" },
		"observation profile": func(r *report) { r.Observation.Profile = "xfs" },
		"xfs inodes":          func(r *report) { r.Observation.InodeAccounting = "reported" },
		"xfs dynamic inodes":  func(r *report) { r.Observation.InodeAccounting = "dynamic_not_reported" },
		"empty run":           func(r *report) { r.RunID = "" },
		"run path":            func(r *report) { r.RunID = "/private/" + r.RunID },
		"run uppercase":       func(r *report) { r.RunID = strings.ToUpper(r.RunID) },
		"run length":          func(r *report) { r.RunID += "0" },
		"run version":         func(r *report) { r.RunID = "dq-0123456789ab5def8123456789abcdef" },
		"run variant":         func(r *report) { r.RunID = "dq-0123456789ab4def7123456789abcdef" },
		"retained":            func(r *report) { r.Cleanup = "retained_cleanup_unconfirmed" },
		"pending":             func(r *report) { r.Cleanup = "pending" },
		"not created":         func(r *report) { r.Cleanup = "not_created" },
		"error":               func(r *report) { r.ErrorCode = "secret/raw/path" },
		"coordinator":         func(r *report) { r.CoordinatorEnabled = true },
		"missing fixture":     func(r *report) { r.Fixtures = r.Fixtures[:7] },
		"extra fixture":       func(r *report) { r.Fixtures = append(r.Fixtures, r.Fixtures[0]) },
		"reordered fixtures":  func(r *report) { r.Fixtures[0], r.Fixtures[1] = r.Fixtures[1], r.Fixtures[0] },
		"duplicate fixtures":  func(r *report) { r.Fixtures[1] = r.Fixtures[0] },
		"unknown fixture":     func(r *report) { r.Fixtures[0].Name = "other" },
		"skipped":             func(r *report) { r.Fixtures[7].Status = "skipped" },
		"failed":              func(r *report) { r.Fixtures[7].Status = "failed" },
		"fixture code":        func(r *report) { r.Fixtures[7].Code = "refused" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := sampleExpectations()
			r := sampleReport(e)
			mutate(&r)
			if review(bytes.NewReader(encode(t, r)), e) == nil {
				t.Fatal("accepted inconsistent evidence")
			}
		})
	}
	e := sampleExpectations()
	e.profile = "btrfs"
	for _, inodes := range []string{"", "reported", "dynamic", "unlimited"} {
		r := sampleReport(e)
		r.Observation.InodeAccounting = inodes
		if review(bytes.NewReader(encode(t, r)), e) == nil {
			t.Fatalf("accepted btrfs inode claim %q", inodes)
		}
	}
}

func TestRequiredAndClosedFieldsRecursively(t *testing.T) {
	e := sampleExpectations()
	var object map[string]any
	if err := json.Unmarshal(encode(t, sampleReport(e)), &object); err != nil {
		t.Fatal(err)
	}
	// Mutate each field in every object, including each fixture independently.
	var walk func(any, string)
	walk = func(value any, path string) {
		switch v := value.(type) {
		case map[string]any:
			keys := make([]string, 0, len(v))
			for key := range v {
				keys = append(keys, key)
			}
			for _, key := range keys {
				original := v[key]
				for _, mode := range []string{"missing", "null", "case"} {
					t.Run(path+"/"+key+"/"+mode, func(t *testing.T) {
						delete(v, key)
						if mode == "null" {
							v[key] = nil
						} else if mode == "case" {
							v[strings.ToUpper(key)] = original
						}
						data := encode(t, object)
						delete(v, strings.ToUpper(key))
						v[key] = original
						if review(bytes.NewReader(data), e) == nil {
							t.Fatal("accepted incomplete or non-exact schema")
						}
					})
				}
				walk(original, path+"/"+key)
			}
			t.Run(path+"/unknown", func(t *testing.T) {
				v["unknown"] = false
				data := encode(t, object)
				delete(v, "unknown")
				if review(bytes.NewReader(data), e) == nil {
					t.Fatal("accepted unknown field")
				}
			})
		case []any:
			for i, item := range v {
				walk(item, fmt.Sprintf("%s/%d", path, i))
			}
		}
	}
	walk(object, "report")
}

func TestMalformedJSON(t *testing.T) {
	e := sampleExpectations()
	valid := string(encode(t, sampleReport(e)))
	cases := []string{
		"", "null", "[]", "{}", valid[:len(valid)-1], valid + "{}", valid + " garbage",
		strings.Replace(valid, `"coordinator_enabled":false`, `"coordinator_enabled":false,"coordinator_enabled":false`, 1),
		strings.Replace(valid, `"uid":1234`, `"uid":1234,"uid":1234`, 1),
		strings.Replace(valid, `"root_identity":`, `"root_identity":"0:abcd:123","root_identity":`, 1),
		strings.Replace(valid, `"code":""`, `"code":"","code":""`, 1),
		strings.Replace(valid, `"code":""`, `"code":"\ud800"`, 1),
		strings.Replace(valid, `"code":""`, "\"code\":\"\xff\"", 1),
		strings.Replace(valid, `"uid":1234`, `"uid":-1`, 1),
		strings.Replace(valid, `"uid":1234`, `"uid":4294967296`, 1),
		strings.Replace(valid, `"uid":1234`, `"uid":1234.0`, 1),
		strings.Replace(valid, `"coordinator_enabled":false`, `"coordinator_enabled":0`, 1),
		strings.Replace(valid, `"fixtures":[`, `"fixtures":[null,`, 1),
		strings.Repeat("[", 34) + "0" + strings.Repeat("]", 34),
	}
	for i, data := range cases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			if review(strings.NewReader(data), e) == nil {
				t.Fatal("accepted malformed JSON")
			}
		})
	}
}

type countingReader struct{ remaining, read int }

func (r *countingReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	for i := range p[:n] {
		p[i] = ' '
	}
	r.remaining -= n
	r.read += n
	return n, nil
}

type failingIO struct{}

func (failingIO) Read([]byte) (int, error)  { return 0, errors.New("private read error") }
func (failingIO) Write([]byte) (int, error) { return 0, errors.New("private write error") }

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestBoundedReadAndIOFailures(t *testing.T) {
	r := &countingReader{remaining: maxReport * 10}
	if review(r, sampleExpectations()) == nil || r.read != maxReport+1 {
		t.Fatalf("read %d bytes; want bounded refusal", r.read)
	}
	if review(failingIO{}, sampleExpectations()) == nil {
		t.Fatal("accepted read failure")
	}
	e := sampleExpectations()
	for _, out := range []io.Writer{failingIO{}, shortWriter{}} {
		var diagnostic bytes.Buffer
		if run(sampleArgs(e), bytes.NewReader(encode(t, sampleReport(e))), out, &diagnostic) != 1 || diagnostic.String() != refusal {
			t.Fatal("output error did not fail generically")
		}
	}
}

func TestCLIOptionsFailBeforeRead(t *testing.T) {
	valid := sampleArgs(sampleExpectations())
	cases := [][]string{nil, append(append([]string{}, valid...), "positional"), append(append([]string{}, valid...), "--"), append(append([]string{}, valid...), "--unknown=secret")}
	for i, arg := range valid {
		cases = append(cases, append(append([]string{}, valid[:i]...), valid[i+1:]...))
		cases = append(cases, append(append([]string{}, valid...), arg))
		name, _, _ := strings.Cut(arg, "=")
		cases = append(cases, append(append([]string{}, valid...), strings.TrimPrefix(name, "-")+"=private"))
		cases = append(cases, append(append([]string{}, valid...), name, "private"))
	}
	bad := map[string][]string{
		"source-digest":      {"", strings.Repeat("A", 64), strings.Repeat("a", 63), strings.Repeat("g", 64), strings.Repeat("a", 64) + "\n"},
		"binary-digest":      {"", "private"},
		"destination-policy": {"", "private"},
		"staging-policy":     {"", "private"},
		"arch":               {"", "386", "AMD64", "darwin"},
		"profile":            {"", "XFS", "ext4"},
		"root-identity":      {"", "1:2", "1:2:3:4", "01:2:3", "A:2:3", "1:0:3", "1:2:0", "-1:2:3", "0x1:2:3", "10000000000000000:2:3", "/private/root"},
		"kernel":             {"", "unknown", "6", "6.1\n", "6.1 private", "6.1/secret", "6.1" + strings.Repeat("a", 62)},
		"uid":                {"", "0", "01", "-1", "4294967296", "private"},
		"exit-code":          {"", "1", "124", "-1", "00", "+0", "private"},
	}
	for name, values := range bad {
		for _, value := range values {
			args := append([]string{}, valid...)
			for i, arg := range args {
				if strings.HasPrefix(arg, "--"+name+"=") {
					args[i] = "--" + name + "=" + value
				}
			}
			cases = append(cases, args)
		}
	}
	for i, args := range cases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			in := &countingReader{remaining: 10}
			var out, diagnostic bytes.Buffer
			if code := run(args, in, &out, &diagnostic); code != 1 || in.read != 0 || out.Len() != 0 || diagnostic.String() != refusal {
				t.Fatalf("code/read/output/diagnostic: %d/%d/%q/%q", code, in.read, out.String(), diagnostic.String())
			}
		})
	}
}

func TestCLI(t *testing.T) {
	e := sampleExpectations()
	for _, separate := range []bool{false, true} {
		args := sampleArgs(e)
		if separate {
			args = nil
			for _, arg := range sampleArgs(e) {
				name, value, _ := strings.Cut(arg, "=")
				args = append(args, name, value)
			}
		}
		var out, diagnostic bytes.Buffer
		if code := run(args, bytes.NewReader(encode(t, sampleReport(e))), &out, &diagnostic); code != 0 || out.String() != successJSON || diagnostic.Len() != 0 {
			t.Fatalf("CLI success: %d %q %q", code, out.String(), diagnostic.String())
		}
	}
	var out, diagnostic bytes.Buffer
	if code := run(sampleArgs(e), strings.NewReader(`{"private-path":"/sensitive"}`), &out, &diagnostic); code != 1 || out.Len() != 0 || diagnostic.String() != refusal {
		t.Fatalf("CLI refusal: %d %q %q", code, out.String(), diagnostic.String())
	}
}

func TestCLIMixedFlagForms(t *testing.T) {
	e := sampleExpectations()
	var mixed []string
	args := sampleArgs(e)
	for i := len(args) - 1; i >= 0; i-- {
		if i%2 == 0 {
			name, value, _ := strings.Cut(args[i], "=")
			mixed = append(mixed, name, value)
		} else {
			mixed = append(mixed, args[i])
		}
	}
	if _, ok := parseOptions(mixed); !ok {
		t.Fatal("refused mixed flag forms in reverse order")
	}
	for _, duplicate := range [][]string{{"--arch", e.arch}, {"-arch=" + e.arch}, {"--uid=" + strconv.FormatUint(uint64(e.uid), 10)}} {
		if _, ok := parseOptions(append(append([]string{}, mixed...), duplicate...)); ok {
			t.Fatal("accepted mixed-form duplicate")
		}
	}
}

// Execute the real main/stdio/os.Exit path using the already-built test binary.
func TestCLIProcess(t *testing.T) {
	if os.Getenv("YGG_EVIDENCE_REVIEW_TEST_CHILD") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append([]string{"destination-evidence-review"}, os.Args[i+1:]...)
				main()
			}
		}
		os.Exit(99)
	}
	e := sampleExpectations()
	for _, mode := range []string{"success", "failed-exit", "missing-exit", "bad-json"} {
		args := sampleArgs(e)
		input := encode(t, sampleReport(e))
		wantCode, wantOut, wantErr := 0, successJSON, ""
		if mode != "success" {
			wantCode, wantOut, wantErr = 1, "", refusal
		}
		switch mode {
		case "failed-exit":
			args[len(args)-1] = "--exit-code=124"
		case "missing-exit":
			args = args[:len(args)-1]
		case "bad-json":
			input = []byte(`{"private-path":"/sensitive"}`)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)...)
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(), "YGG_EVIDENCE_REVIEW_TEST_CHILD=1")
		cmd.Stdin = bytes.NewReader(input)
		var out, diagnostic bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diagnostic
		err := cmd.Run()
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		if code != wantCode || out.String() != wantOut || diagnostic.String() != wantErr {
			t.Fatalf("process: %d %q %q", code, out.String(), diagnostic.String())
		}
	}
}

func TestProducerSchemaAndFixtureOrder(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../destination-qualify/types.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]ast.Expr{}
	var fixtures []string
	ast.Inspect(f, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.TypeSpec:
			types[n.Name.Name] = n.Type
		case *ast.ValueSpec:
			if len(n.Names) == 1 && n.Names[0].Name == "fixtureIDs" && len(n.Values) == 1 {
				list, ok := n.Values[0].(*ast.CompositeLit)
				if !ok {
					t.Fatal("producer fixture declaration changed")
				}
				for _, item := range list.Elts {
					literal, ok := item.(*ast.BasicLit)
					if !ok {
						t.Fatal("producer fixture literal changed")
					}
					value, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					fixtures = append(fixtures, value)
				}
			}
		}
		return true
	})
	if !reflect.DeepEqual(fixtures, fixtureNames[:]) {
		t.Fatal("producer fixture order changed; review semantics before updating")
	}
	var compare func(ast.Expr, reflect.Type)
	compare = func(expr ast.Expr, typ reflect.Type) {
		t.Helper()
		switch n := expr.(type) {
		case *ast.StarExpr:
			compare(n.X, typ) // producer observation is nullable on failure only
		case *ast.Ident:
			if def, ok := types[n.Name]; ok {
				compare(def, typ)
			} else if n.Name != typ.String() {
				t.Fatalf("producer type %s differs from reviewer %s", n.Name, typ)
			}
		case *ast.ArrayType:
			if n.Len != nil || typ.Kind() != reflect.Slice {
				t.Fatal("producer collection type changed")
			}
			compare(n.Elt, typ.Elem())
		case *ast.StructType:
			if typ.Kind() != reflect.Struct || len(n.Fields.List) != typ.NumField() {
				t.Fatal("producer field count changed")
			}
			for i, field := range n.Fields.List {
				if field.Tag == nil || len(field.Names) != 1 {
					t.Fatal("producer field declaration changed")
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil || reflect.StructTag(tag).Get("json") != typ.Field(i).Tag.Get("json") {
					t.Fatal("producer JSON tag/order changed")
				}
				compare(field.Type, typ.Field(i).Type)
			}
		default:
			t.Fatalf("unexpected producer schema %T", expr)
		}
	}
	if types["report"] == nil {
		t.Fatal("producer report missing")
	}
	compare(types["report"], reflect.TypeOf(report{}))
}
