package helper_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/transfer"
)

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// All source names and contents are synthetic bytes, never imported or executed.
func streamFixture(t *testing.T, paths, bodies []string) (handoff.Export, []string, []byte, int) {
	t.Helper()
	m := handoff.Export{
		Contract: handoff.Contract, Version: handoff.Version,
		OperationID:  "11111111-1111-4111-8111-111111111111",
		WorkspaceID:  "22222222-2222-4222-9222-222222222222",
		Incarnation:  "33333333-3333-4333-a333-333333333333",
		PolicyDigest: digest([]byte("synthetic policy")), Files: []handoff.File{},
	}
	for i, path := range paths {
		m.Files = append(m.Files, handoff.File{
			Path: path, Size: int64(len(bodies[i])), SHA256: digest([]byte(bodies[i])), Mode: handoff.Regular,
		})
	}
	header, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"verify-stream",
		"--expect-operation", m.OperationID, "--expect-workspace", m.WorkspaceID,
		"--expect-incarnation", m.Incarnation, "--expect-policy", m.PolicyDigest,
		"--expect-manifest", digest(header),
	}
	var encoded bytes.Buffer
	next := 0
	err = transfer.Encode(context.Background(), &encoded, m, func(f handoff.File) (io.ReadCloser, error) {
		if next >= len(m.Files) || f != m.Files[next] {
			t.Fatal("encoder opened an unexpected source")
		}
		source := io.NopCloser(strings.NewReader(bodies[next]))
		next++
		return source, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if next != len(m.Files) {
		t.Fatal("encoder skipped a source")
	}
	// Independently assemble framing to catch paired encoder/decoder regressions.
	wire := append([]byte{}, "YGG-HANDOFF-TRANSFER\x00\x01\n"...)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(header)))
	wire = append(wire, length[:]...)
	wire = append(wire, header...)
	bodyOffset := len(wire)
	for _, body := range bodies {
		wire = append(wire, body...)
	}
	wire = append(wire, "YGG-HANDOFF-END\x00\n"...)
	if !bytes.Equal(encoded.Bytes(), wire) {
		t.Fatal("Encode differs from independently framed bytes")
	}
	return m, args, wire, bodyOffset
}

func runResponse(t *testing.T, ctx context.Context, args []string, in io.Reader, wantCode int) (helper.Response, []byte) {
	t.Helper()
	var out bytes.Buffer
	writes := 0
	code := helper.Run(ctx, args, in, writerFunc(func(p []byte) (int, error) {
		writes++
		return out.Write(p)
	}))
	if code != wantCode {
		t.Fatalf("exit code = %d, want %d; response %s", code, wantCode, out.Bytes())
	}
	data := out.Bytes()
	if writes != 1 || len(data) == 0 || len(data) > helper.MaxResponseBytes || data[len(data)-1] != '\n' {
		t.Fatalf("response is not one bounded write: writes=%d bytes=%d", writes, len(data))
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var response helper.Response
	if err := decoder.Decode(&response); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("response has trailing JSON or bytes: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 6 || response.Contract != "ygg.handoff.helper.v1" || response.Version != 1 {
		t.Fatalf("unexpected response envelope: %s", data)
	}
	for key, absent := range map[string]bool{
		"capabilities": response.Capabilities == nil,
		"verification": response.Verification == nil,
		"error":        response.Error == nil,
	} {
		value, ok := fields[key]
		if !ok || (absent && string(value) != "null") {
			t.Fatalf("required field %q missing or not explicit null: %s", key, data)
		}
	}
	return response, data
}

func requireRefused(t *testing.T, response helper.Response, code string) {
	t.Helper()
	if response.Disposition != "refused" || response.Capabilities != nil || response.Verification != nil ||
		response.Error == nil || response.Error.Code != code || response.Error.Message == "" {
		t.Fatalf("expected refusal %q without partial verification: %+v", code, response)
	}
}

func unreadable(t *testing.T) io.Reader {
	t.Helper()
	return readerFunc(func([]byte) (int, error) {
		t.Fatal("input consumed before argument/context validation")
		return 0, io.ErrClosedPipe
	})
}

func TestCapabilities(t *testing.T) {
	response, _ := runResponse(t, context.Background(), []string{"capabilities"}, unreadable(t), 0)
	want := &helper.Capabilities{
		Commands: []string{"capabilities", "verify-stream"}, TransferVersion: 1,
		ManifestContract: "ygg.handoff.v1", VerificationContract: "ygg.handoff.stream-verification.v1",
		ActualEOFRequired: true, DestinationReceive: destination.SupportedPlatform(), SourceApply: false,
		MaxManifestBytes: 8 << 20, MaxFiles: 20_000, MaxFileBytes: 64 << 20, MaxTotalBytes: 1 << 30,
		MaxResponseBytes: 64 << 10, AttemptSeconds: 900, OS: runtime.GOOS, Arch: runtime.GOARCH,
		ReceiveContract: helper.ReceiveContract, ReceiveQualification: "unsupported",
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(),
	}
	if destination.SupportedPlatform() {
		want.Commands = append(want.Commands, "inspect-root", "receive")
		want.ReceiveQualification = "synthetic_only_native_pending"
	}
	if response.Disposition != "capabilities" || response.Error != nil || response.Verification != nil ||
		!reflect.DeepEqual(response.Capabilities, want) {
		t.Fatalf("capabilities = %+v, want %+v", response, want)
	}
	if helper.AttemptTimeout != 15*time.Minute || helper.MaxResponseBytes != 64<<10 {
		t.Fatal("fixed helper limits changed")
	}
}

func TestInvalidArgumentsNeverReadInput(t *testing.T) {
	_, valid, _, _ := streamFixture(t, []string{"main.py"}, []string{"print('synthetic')\n"})
	cases := [][]string{
		nil, {"--help"}, {"help"}, {"unknown-receive"}, {"source-apply"}, {"apply"},
		{"ssh", "private-host"}, {"sh", "-c", "private-command"},
		{"capabilities", "extra"}, {"capabilities", "--root", "/private/root"},
		{"verify-stream", "--help"}, {"verify-stream", "--unknown"},
	}
	for _, extra := range [][]string{
		{"--receive"}, {"--root", "/private/root"}, {"--destination", "/private/destination"},
		{"--source-apply"}, {"--ssh", "private-host"}, {"--command", "private-command"},
		{"extra"}, {"--", "receive"},
	} {
		cases = append(cases, append(append([]string{}, valid...), extra...))
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			response, data := runResponse(t, context.Background(), args, unreadable(t), 2)
			requireRefused(t, response, "usage_or_protocol")
			for _, secret := range []string{"/private/", "private-host", "private-command"} {
				if bytes.Contains(data, []byte(secret)) {
					t.Fatal("argument details leaked into response")
				}
			}
		})
	}
}

func TestEveryExpectedIdentityRequiredAndMatchedBeforeBody(t *testing.T) {
	_, args, wire, bodyOffset := streamFixture(t, []string{"main.ts"}, []string{"export const synthetic = 1;\n"})
	for i := 1; i < len(args); i += 2 {
		for _, mode := range []string{"missing", "empty", "malformed", "mismatch"} {
			t.Run(args[i]+"/"+mode, func(t *testing.T) {
				changed := append([]string{}, args...)
				switch mode {
				case "missing":
					changed = append(changed[:i], changed[i+2:]...)
				case "empty":
					changed[i+1] = ""
				case "malformed":
					changed[i+1] = "/private/invalid-identity"
				case "mismatch":
					changed[i+1] = "44444444-4444-4444-b444-444444444444"
					if i >= 7 {
						changed[i+1] = strings.Repeat("0", 64)
					}
				}
				input := unreadable(t)
				wantCode := 2
				var header *bytes.Reader
				if mode == "mismatch" {
					wantCode = 1
					header = bytes.NewReader(wire[:bodyOffset])
					input = io.MultiReader(header, unreadable(t))
				}
				response, _ := runResponse(t, context.Background(), changed, input, wantCode)
				if mode == "mismatch" {
					requireRefused(t, response, "identity")
					if header.Len() != 0 {
						t.Fatal("expected complete header validation")
					}
				} else if response.Error == nil || response.Verification != nil || response.Disposition != "refused" {
					t.Fatal("invalid expected identity was not refused")
				}
			})
		}
	}
}

func TestVerifySyntheticStreamsThroughActualEOF(t *testing.T) {
	for _, tc := range []struct {
		name   string
		paths  []string
		bodies []string
	}{
		{"typescript", []string{"app/main.ts", "tools/check.ts"}, []string{"export const synthetic = 1;\r\n", "// synthetic\x00\n"}},
		{"python", []string{"pkg/main.py", "tools/check.py"}, []string{"print('synthetic')\n", "# synthetic\n"}},
		{"empty", []string{}, []string{}},
		{"chunked", []string{"data.ts", "empty.ts"}, []string{strings.Repeat("x\x00\n", 24000), ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, args, wire, _ := streamFixture(t, tc.paths, tc.bodies)
			remaining := bytes.NewReader(wire)
			eofReads := 0
			input := readerFunc(func(p []byte) (int, error) {
				if len(p) > transfer.BufferBytes {
					t.Fatal("unbounded input read")
				}
				if len(p) > 7 {
					p = p[:7]
				}
				n, err := remaining.Read(p)
				if err == io.EOF {
					eofReads++
				}
				return n, err
			})
			response, data := runResponse(t, context.Background(), args, input, 0)
			var total int64
			for _, body := range tc.bodies {
				total += int64(len(body))
			}
			want := transfer.Verified{
				Contract: "ygg.handoff.stream-verification.v1", Version: 1, Disposition: "stream_verified",
				OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation,
				PolicyDigest: m.PolicyDigest, ManifestDigest: args[len(args)-1], Files: len(m.Files), Bytes: total,
			}
			if eofReads != 1 || remaining.Len() != 0 || response.Disposition != "stream_verified" ||
				response.Capabilities != nil || response.Error != nil || response.Verification == nil || *response.Verification != want {
				t.Fatalf("not an exact EOF-verified stream: %+v; EOF reads=%d", response, eofReads)
			}
			for _, path := range tc.paths {
				if bytes.Contains(data, []byte(path)) {
					t.Fatal("verification leaked a source path")
				}
			}
		})
	}
}

func TestDamagedStreamsNeverReturnPartialVerification(t *testing.T) {
	_, args, wire, bodyOffset := streamFixture(t, []string{"private/source.py"}, []string{"PRIVATE_SOURCE_CONTENT\n"})
	tampered := append([]byte{}, wire...)
	tampered[bodyOffset] ^= 1
	badEnd := append([]byte{}, wire...)
	badEnd[len(badEnd)-1] ^= 1
	badMagic := append([]byte{}, wire...)
	badMagic[0] ^= 1
	oversized := append([]byte{}, wire[:len(transfer.Magic)+4]...)
	binary.BigEndian.PutUint32(oversized[len(transfer.Magic):], uint32(handoff.MaxManifestBytes+1))
	cases := []struct {
		name string
		wire []byte
		code string
	}{
		{"tamper", tampered, "content"}, {"bad trailer", badEnd, "usage_or_protocol"},
		{"bad magic", badMagic, "usage_or_protocol"}, {"oversized header", oversized, "bounds"},
		{"trailing byte", append(append([]byte{}, wire...), 'x'), "trailing"},
		{"concatenated", append(append([]byte{}, wire...), wire...), "trailing"},
	}
	for _, cut := range []int{0, len(transfer.Magic) - 1, len(transfer.Magic) + 2, bodyOffset - 1, bodyOffset, bodyOffset + 1, len(wire) - len(transfer.End), len(wire) - 1} {
		cases = append(cases, struct {
			name string
			wire []byte
			code string
		}{"truncation", wire[:cut], "truncated"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response, data := runResponse(t, context.Background(), args, bytes.NewReader(tc.wire), 1)
			requireRefused(t, response, tc.code)
			for _, secret := range []string{"private/source.py", "PRIVATE_SOURCE_CONTENT"} {
				if bytes.Contains(data, []byte(secret)) {
					t.Fatal("source details leaked on failure")
				}
			}
		})
	}
}

func TestReaderErrorsAndMissingEOFAreSanitized(t *testing.T) {
	_, args, wire, _ := streamFixture(t, []string{"main.py"}, []string{"PRIVATE_SOURCE_CONTENT\n"})
	const nativeError = "native read /private/operator/key: PRIVATE_NATIVE_CONTENT"
	for _, atEOF := range []bool{false, true} {
		for _, stall := range []bool{false, true} {
			reads := 0
			input := io.Reader(readerFunc(func([]byte) (int, error) {
				reads++
				if reads > 100 {
					t.Fatal("reader no-progress budget exceeded")
				}
				if stall {
					return 0, nil
				}
				return 0, errors.New(nativeError)
			}))
			if atEOF {
				input = io.MultiReader(bytes.NewReader(wire), input)
			}
			response, data := runResponse(t, context.Background(), args, input, 1)
			requireRefused(t, response, "io")
			if reads == 0 || (stall && reads != 100) {
				t.Fatalf("unexpected read budget: %d", reads)
			}
			for _, secret := range []string{nativeError, "/private/", "PRIVATE_NATIVE_CONTENT", "PRIVATE_SOURCE_CONTENT"} {
				if bytes.Contains(data, []byte(secret)) {
					t.Fatal("native error or source details leaked")
				}
			}
		}
	}
}

func TestInvalidManifestDetailsAreSanitizedBeforeBody(t *testing.T) {
	m, args, _, _ := streamFixture(t, []string{"main.py"}, []string{"PRIVATE_SOURCE_CONTENT\n"})
	for _, tc := range []struct {
		path string
		code string
	}{
		{"/private/operator/PRIVATE_SOURCE_PATH.py", "path"},
		{"../PRIVATE_SOURCE_PATH.py", "path"},
		{"main.py", "manifest"},
	} {
		t.Run(tc.code+"/"+tc.path, func(t *testing.T) {
			changed := m
			changed.Files = append([]handoff.File{}, m.Files...)
			changed.Files[0].Path = tc.path
			if tc.code == "manifest" {
				changed.Contract = "PRIVATE_INVALID_CONTRACT"
			}
			header, err := json.Marshal(changed)
			if err != nil {
				t.Fatal(err)
			}
			wire := append([]byte{}, transfer.Magic...)
			var length [4]byte
			binary.BigEndian.PutUint32(length[:], uint32(len(header)))
			wire = append(wire, length[:]...)
			wire = append(wire, header...)
			response, data := runResponse(t, context.Background(), args,
				io.MultiReader(bytes.NewReader(wire), unreadable(t)), 1)
			requireRefused(t, response, tc.code)
			for _, secret := range []string{"/private/", "PRIVATE_SOURCE_PATH", "PRIVATE_INVALID_CONTRACT", "PRIVATE_SOURCE_CONTENT"} {
				if bytes.Contains(data, []byte(secret)) {
					t.Fatal("invalid manifest details leaked")
				}
			}
		})
	}
	response, _ := runResponse(t, context.Background(), args, nil, 1)
	requireRefused(t, response, "usage_or_protocol")
}

func TestContextRefusalAndCancellationDuringRead(t *testing.T) {
	_, args, wire, _ := streamFixture(t, []string{"main.py"}, []string{"synthetic\n"})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		ctx  context.Context
		code string
	}{
		{canceled, "canceled"}, {expired, "timeout"},
	} {
		for _, command := range [][]string{args, {"capabilities"}} {
			response, _ := runResponse(t, tc.ctx, command, unreadable(t), 1)
			requireRefused(t, response, tc.code)
		}
	}
	response, _ := runResponse(t, nil, args, unreadable(t), 2)
	requireRefused(t, response, "usage_or_protocol")
	for _, after := range []int{1, len(wire)} {
		ctx, cancel := context.WithCancel(context.Background())
		remaining := bytes.NewReader(wire)
		read := 0
		input := readerFunc(func(p []byte) (int, error) {
			n, err := remaining.Read(p)
			read += n
			if read >= after {
				cancel()
			}
			return n, err
		})
		response, _ := runResponse(t, ctx, args, input, 1)
		cancel()
		requireRefused(t, response, "canceled")
	}
	// The reader honors the caller's bound; Run cannot interrupt arbitrary I/O.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	response, _ = runResponse(t, ctx, args, readerFunc(func([]byte) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}), 1)
	requireRefused(t, response, "timeout")
}

func TestOutputFailureIsOneAttemptWithoutFallbackJSON(t *testing.T) {
	_, args, wire, _ := streamFixture(t, []string{"main.ts"}, []string{"synthetic\n"})
	for _, command := range [][]string{{"capabilities"}, args, {"receive"}} {
		for _, mode := range []string{"error", "short", "partial error"} {
			t.Run(strings.Join(command[:1], " ")+"/"+mode, func(t *testing.T) {
				writes := 0
				var attempted []byte
				code := helper.Run(context.Background(), command, bytes.NewReader(wire), writerFunc(func(p []byte) (int, error) {
					writes++
					attempted = append(attempted, p...)
					switch mode {
					case "short":
						return len(p) - 1, nil
					case "partial error":
						return len(p) / 2, errors.New("private output failure")
					default:
						return 0, errors.New("private output failure")
					}
				}))
				if code != 1 || writes != 1 || len(attempted) > helper.MaxResponseBytes || !json.Valid(attempted) {
					t.Fatalf("output failure retried or malformed: code=%d writes=%d bytes=%d", code, writes, len(attempted))
				}
			})
		}
	}
	if code := helper.Run(context.Background(), args, unreadable(t), nil); code != 1 {
		t.Fatalf("nil output code = %d", code)
	}
}
