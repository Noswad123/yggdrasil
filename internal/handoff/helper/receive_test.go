package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/destination"
)

type helperReceiveReader func([]byte) (int, error)

func (f helperReceiveReader) Read(p []byte) (int, error) { return f(p) }

type helperReceiveWriter func([]byte) (int, error)

func (f helperReceiveWriter) Write(p []byte) (int, error) { return f(p) }

func helperReceiveUnreadable(t *testing.T) io.Reader {
	t.Helper()
	return helperReceiveReader(func([]byte) (int, error) {
		t.Fatal("unexpected stdin I/O")
		return 0, io.ErrClosedPipe
	})
}

func helperReceiveFixture(t *testing.T) (destination.ReceiveApproval, []string, destination.StageResult) {
	t.Helper()
	m, e, _ := receiveWireFixture(t, false)
	a := destination.ReceiveApproval{Confirmed: true, Quiescent: true,
		Root: destination.RootRef{Path: "/owned/receive-root", Identity: "0:1:2"}, Expected: e.Transfer,
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	args := []string{"receive", "--root", a.Root.Path, "--confirm-root", a.Root.Identity,
		"--expect-operation", a.Expected.OperationID, "--expect-workspace", a.Expected.WorkspaceID,
		"--expect-incarnation", a.Expected.Incarnation, "--expect-policy", a.Expected.PolicyDigest,
		"--expect-manifest", a.Expected.ManifestDigest, "--confirm-destination-policy", a.DestinationPolicyDigest,
		"--confirm-staging-policy", a.StagingPolicyDigest, "--confirm-create", "--quiescent"}
	r := destination.StageResult{Contract: "ygg.handoff.destination-stage.v1", Disposition: "receiver_ready",
		Namespace: "workspace-" + m.WorkspaceID, Creation: "created", Transfer: "verified", Publication: "acknowledged",
		Receipt: &destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1,
			Disposition: "receiver_ready", OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation,
			PolicyDigest: m.PolicyDigest, ManifestDigest: a.Expected.ManifestDigest,
			DestinationPolicyDigest: a.DestinationPolicyDigest, StagingPolicyDigest: a.StagingPolicyDigest}}
	return a, args, r
}

func TestReceiveSuccessfulOutputCancellationCannotAcknowledge(t *testing.T) {
	if !destination.SupportedPlatform() {
		t.Skip("candidate receive is Linux amd64/arm64 only")
	}
	a, args, result := helperReceiveFixture(t)
	m, _, _ := receiveWireFixture(t, false)
	result.Receipt.Files = len(m.Files)
	for _, file := range m.Files {
		result.Receipt.Bytes += file.Size
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	calls, writes := 0, 0
	code := runHelper(ctx, args, helperReceiveUnreadable(t), helperReceiveWriter(func(p []byte) (int, error) { writes++; n, err := out.Write(p); cancel(); return n, err }), receiveBackend{receive: func(context.Context, destination.ReceiveApproval, io.Reader) (destination.StageResult, error) {
		calls++
		return result, nil
	}})
	if code == 0 || calls != 1 || writes != 1 {
		t.Fatalf("canceled output acknowledged: code=%d calls=%d writes=%d", code, calls, writes)
	}
	expect := ReceiptExpectation{Transfer: a.Expected, DestinationPolicyDigest: a.DestinationPolicyDigest, StagingPolicyDigest: a.StagingPolicyDigest}
	if _, err := AcceptReceive(bytes.NewReader(out.Bytes()), m, expect, ProcessExit{Known: true, Code: code}); !errors.Is(err, ErrReceiveUnknown) {
		t.Fatal("complete-looking response with failed exit accepted", err)
	}
	if _, err := AcceptReceive(bytes.NewReader(out.Bytes()), m, expect, ProcessExit{Known: true, Code: 0}); err != nil {
		t.Fatal("fixture must otherwise be a complete valid receipt", err)
	}
}

func helperReceiveRun(t *testing.T, ctx context.Context, args []string, in io.Reader, backend receiveBackend, want int) (ReceiveResponse, []byte) {
	t.Helper()
	var out bytes.Buffer
	writes := 0
	code := runHelper(ctx, args, in, helperReceiveWriter(func(p []byte) (int, error) {
		writes++
		return out.Write(p)
	}), backend)
	data := out.Bytes()
	if code != want || writes != 1 || len(data) == 0 || len(data) > MaxResponseBytes || data[len(data)-1] != '\n' {
		t.Fatalf("receive output: exit=%d want=%d writes=%d response=%s", code, want, writes, data)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || len(fields) != 6 {
		t.Fatalf("not one complete six-field effect envelope: %s (%v)", data, err)
	}
	response, err := DecodeReceiveResponse(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("producer did not emit complete receive wire: %s (%v)", data, err)
	}
	for key, absent := range map[string]bool{"inspection": response.Inspection == nil, "staging": response.Staging == nil, "error": response.Error == nil} {
		if raw, ok := fields[key]; !ok || absent && string(raw) != "null" {
			t.Fatalf("missing required nullable %s: %s", key, data)
		}
	}
	if response.Staging != nil {
		var stage map[string]json.RawMessage
		if err := json.Unmarshal(fields["staging"], &stage); err != nil || len(stage) != 7 {
			t.Fatalf("incomplete effect observations: %s", fields["staging"])
		}
		if raw, ok := stage["receipt"]; !ok || response.Staging.Receipt == nil && string(raw) != "null" {
			t.Fatal("missing explicit null receipt")
		}
	}
	for _, secret := range []string{"/owned/", "/private/", "PRIVATE_NATIVE", "PRIVATE_CONTENT"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatalf("private detail leaked: %s", data)
		}
	}
	return response, data
}

func TestHelperReceiveArgumentsBeforeAnyIO(t *testing.T) {
	_, args, _ := helperReceiveFixture(t)
	backend := receiveBackend{
		inspect: func(context.Context, string) (RootInspection, error) {
			t.Fatal("invalid arguments reached inspect")
			return RootInspection{}, nil
		},
		receive: func(context.Context, destination.ReceiveApproval, io.Reader) (destination.StageResult, error) {
			t.Fatal("invalid arguments reached receive")
			return destination.StageResult{}, nil
		},
	}
	for i := 1; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "--") {
			continue
		}
		width := 2
		if flag == "--confirm-create" || flag == "--quiescent" {
			width = 1
		}
		modes := []string{"missing", "empty", "malformed", "duplicate", "override"}
		if width == 1 {
			modes = append(modes, "false")
		}
		for _, mode := range modes {
			t.Run(flag+"/"+mode, func(t *testing.T) {
				changed := append([]string{}, args...)
				switch mode {
				case "missing":
					changed = append(changed[:i], changed[i+width:]...)
				case "duplicate":
					changed = append(changed, args[i:i+width]...)
				case "override":
					changed = append(changed, "-"+strings.TrimPrefix(flag, "--")+"=false")
				case "false":
					changed[i] = flag + "=false"
				default:
					value := ""
					if mode == "malformed" {
						value = "/private/PRIVATE_NATIVE"
						if flag == "--root" {
							value = "../private/PRIVATE_NATIVE"
						}
					}
					if width == 1 {
						changed[i] = flag + "=" + value
					} else {
						changed[i+1] = value
					}
				}
				r, _ := helperReceiveRun(t, context.Background(), changed, helperReceiveUnreadable(t), backend, 2)
				if r.Disposition != "refused" || r.Error == nil || r.Staging != nil || r.Inspection != nil {
					t.Fatalf("invalid approval acquired effects: %+v", r)
				}
			})
		}
	}
	for _, extra := range [][]string{{"--backend", "fake"}, {"--profile", "fake"}, {"--env", "PRIVATE_CONTENT"}, {"--source-apply"}, {"--command", "PRIVATE_CONTENT"}, {"--skip-backing"}, {"--allow-existing"}, {"extra"}} {
		changed := append(append([]string{}, args...), extra...)
		helperReceiveRun(t, context.Background(), changed, helperReceiveUnreadable(t), backend, 2)
	}
	for _, root := range []string{"relative", "/", "/owned/../root", "/owned//root", "/owned/root/"} {
		changed := append([]string{}, args...)
		changed[2] = root
		helperReceiveRun(t, context.Background(), changed, helperReceiveUnreadable(t), backend, 2)
		helperReceiveRun(t, context.Background(), []string{"inspect-root", "--root", root}, helperReceiveUnreadable(t), backend, 2)
	}
	for _, identity := range []string{"0:0:2", "0:1:0", "0:01:2", "0:A:2", "0:1", "0:1:2:3", "-1:1:2"} {
		changed := append([]string{}, args...)
		changed[4] = identity
		helperReceiveRun(t, context.Background(), changed, helperReceiveUnreadable(t), backend, 2)
	}
	for _, flag := range []string{"--confirm-destination-policy", "--confirm-staging-policy"} {
		changed := append([]string{}, args...)
		for i, arg := range changed {
			if arg == flag {
				changed[i+1] = strings.Repeat("0", 64)
			}
		}
		helperReceiveRun(t, context.Background(), changed, helperReceiveUnreadable(t), backend, 2)
	}
	for _, extra := range [][]string{{"--root", "/owned/other"}, {"--confirm-create"}, {"--backend", "fake"}, {"--profile", "fake"}, {"--env", "PRIVATE_CONTENT"}} {
		inspect := append([]string{"inspect-root", "--root", "/owned/root"}, extra...)
		helperReceiveRun(t, context.Background(), inspect, helperReceiveUnreadable(t), backend, 2)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, command := range [][]string{args, {"inspect-root", "--root", "/owned/root"}} {
		helperReceiveRun(t, nil, command, helperReceiveUnreadable(t), backend, 2)
		helperReceiveRun(t, canceled, command, helperReceiveUnreadable(t), backend, 1)
	}
}

func TestHelperInspectRootMetadataOnly(t *testing.T) {
	if !destination.SupportedPlatform() {
		t.Skip("fake backend dispatch requires supported candidate")
	}
	want := RootInspection{Identity: "0:1:2", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	for _, fault := range []string{"none", "qualified", "identity", "destination-policy", "staging-policy", "error", "cancel"} {
		t.Run(fault, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			backend := receiveBackend{inspect: func(ctx context.Context, path string) (RootInspection, error) {
				calls++
				if path != "/owned/root" || ctx.Err() != nil {
					t.Fatal("inspection received wrong root/context")
				}
				got := want
				switch fault {
				case "qualified":
					got.BackingQualified = true
				case "identity":
					got.Identity = "0:01:2"
				case "destination-policy":
					got.DestinationPolicyDigest = strings.Repeat("0", 64)
				case "staging-policy":
					got.StagingPolicyDigest = strings.Repeat("0", 64)
				case "error":
					return got, errors.New("/private/PRIVATE_NATIVE")
				case "cancel":
					cancel()
				}
				return got, nil
			}, receive: func(context.Context, destination.ReceiveApproval, io.Reader) (destination.StageResult, error) {
				t.Fatal("inspection attempted receive")
				return destination.StageResult{}, nil
			}}
			code := 1
			if fault == "none" {
				code = 0
			}
			r, _ := helperReceiveRun(t, ctx, []string{"inspect-root", "--root", "/owned/root"}, helperReceiveUnreadable(t), backend, code)
			if calls != 1 || r.Staging != nil {
				t.Fatal("inspection was not metadata-only/one-shot")
			}
			if fault == "none" {
				if r.Disposition != "root_inspected" || r.Inspection == nil || *r.Inspection != want || r.Error != nil {
					t.Fatalf("inspection = %+v", r)
				}
			} else if r.Inspection != nil || r.Error == nil || r.Disposition != "refused" {
				t.Fatalf("invalid inspection exposed as success: %+v", r)
			}
		})
	}
}

func TestHelperReceivePreservesEffectsAndRevokesCanceledReceipt(t *testing.T) {
	if !destination.SupportedPlatform() {
		t.Skip("fake backend dispatch requires supported candidate")
	}
	a, args, ready := helperReceiveFixture(t)
	for _, fault := range []string{"none", "partial", "unknown", "native-error", "cancel-ready", "error-ready"} {
		t.Run(fault, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			input := &struct{ io.Reader }{helperReceiveUnreadable(t)}
			calls := 0
			result := ready
			var backendErr error
			switch fault {
			case "partial":
				result.Disposition, result.Transfer, result.Publication, result.Receipt = "partial", "incomplete", "not_attempted", nil
				backendErr = io.ErrUnexpectedEOF
			case "unknown":
				result.Disposition, result.Publication, result.Receipt = "publication_unknown", "visible_unconfirmed", nil
				backendErr = destination.ErrPublication
			case "native-error":
				result = destination.StageResult{}
				backendErr = errors.New("/private/PRIVATE_NATIVE PRIVATE_CONTENT")
			case "error-ready":
				backendErr = errors.Join(destination.ErrIO, errors.New("/private/PRIVATE_NATIVE"))
			}
			backend := receiveBackend{receive: func(ctx context.Context, got destination.ReceiveApproval, in io.Reader) (destination.StageResult, error) {
				calls++
				if got != a || in != input || ctx.Err() != nil {
					t.Fatal("approval/input not passed exactly to backend")
				}
				if fault == "cancel-ready" {
					cancel()
				}
				return result, backendErr
			}, inspect: func(context.Context, string) (RootInspection, error) {
				t.Fatal("receive called helper inspection backend")
				return RootInspection{}, nil
			}}
			code := 1
			if fault == "none" {
				code = 0
			}
			r, _ := helperReceiveRun(t, ctx, args, input, backend, code)
			if calls != 1 || r.Inspection != nil {
				t.Fatal("receive retried or included inspection authority")
			}
			if fault == "native-error" {
				if r.Staging != nil || r.Error == nil || r.Error.Code != "receive" {
					t.Fatalf("native error not sanitized: %+v", r)
				}
				return
			}
			want := StageWire{Contract: result.Contract, Disposition: result.Disposition, Namespace: result.Namespace, Creation: result.Creation, Transfer: result.Transfer, Publication: result.Publication, Receipt: result.Receipt}
			if fault == "cancel-ready" || fault == "error-ready" {
				want.Disposition, want.Publication, want.Receipt = "publication_unknown", "visible_unconfirmed", nil
				if r.Error == nil || r.Error.Code != "publication_unknown" {
					t.Fatalf("uncertain receipt not revoked: %+v", r)
				}
			}
			if !reflect.DeepEqual(r.Staging, &want) || r.Disposition != want.Disposition || (r.Error == nil) != (fault == "none") {
				t.Fatalf("effect observations lost: %+v; want %+v", r, want)
			}
		})
	}
}

func TestHelperReceiveOutputFailureIsOneShot(t *testing.T) {
	if !destination.SupportedPlatform() {
		t.Skip("fake backend dispatch requires supported candidate")
	}
	_, args, ready := helperReceiveFixture(t)
	for _, mode := range []string{"short", "error", "partial-error", "nil"} {
		t.Run(mode, func(t *testing.T) {
			calls, writes := 0, 0
			backend := receiveBackend{receive: func(context.Context, destination.ReceiveApproval, io.Reader) (destination.StageResult, error) {
				calls++
				return ready, nil
			}}
			var out io.Writer = helperReceiveWriter(func(p []byte) (int, error) {
				writes++
				if _, err := DecodeReceiveResponse(bytes.NewReader(p)); err != nil {
					t.Fatal("attempted output was not complete JSON", err)
				}
				if mode == "short" {
					return len(p) - 1, nil
				}
				if mode == "partial-error" {
					return len(p) / 2, io.ErrClosedPipe
				}
				return 0, io.ErrClosedPipe
			})
			wantCalls := 1
			if mode == "nil" {
				out, wantCalls = nil, 0
			}
			if code := runHelper(context.Background(), args, helperReceiveUnreadable(t), out, backend); code != 1 || calls != wantCalls || writes != wantCalls {
				t.Fatalf("output failure retried: exit=%d calls=%d writes=%d", code, calls, writes)
			}
		})
	}
}

func TestHelperPublicRunSelectsFixedNativeBackend(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "run.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Run" {
			continue
		}
		if len(fn.Body.List) != 1 {
			t.Fatal("public Run must only delegate with fixed backend")
		}
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			t.Fatal("public Run delegation changed")
		}
		call, ok := ret.Results[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 5 {
			t.Fatal("public Run delegation arguments changed")
		}
		name, ok := call.Fun.(*ast.Ident)
		if !ok || name.Name != "runHelper" {
			t.Fatal("public Run bypasses private runner")
		}
		literal, ok := call.Args[4].(*ast.CompositeLit)
		if !ok || len(literal.Elts) != 2 {
			t.Fatal("public Run backend is not fixed")
		}
		backendType, ok := literal.Type.(*ast.Ident)
		if !ok || backendType.Name != "receiveBackend" {
			t.Fatal("unexpected public backend type")
		}
		got := map[string]string{}
		for _, element := range literal.Elts {
			field, ok := element.(*ast.KeyValueExpr)
			if !ok {
				t.Fatal("backend field not explicit")
			}
			key, ok := field.Key.(*ast.Ident)
			if !ok {
				t.Fatal("backend field not named")
			}
			switch value := field.Value.(type) {
			case *ast.Ident:
				got[key.Name] = value.Name
			case *ast.SelectorExpr:
				if pkg, ok := value.X.(*ast.Ident); ok {
					got[key.Name] = pkg.Name + "." + value.Sel.Name
				}
			}
		}
		if !reflect.DeepEqual(got, map[string]string{"inspect": "nativeInspectRoot", "receive": "destination.Receive"}) {
			t.Fatalf("public Run permits alternate backend: %v", got)
		}
		return
	}
	t.Fatal("public Run wiring not found")
}
