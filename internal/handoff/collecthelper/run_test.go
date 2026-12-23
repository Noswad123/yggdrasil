package collecthelper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/transfer"
)

// Pure metadata only: this path must never be opened by parser/review tests.
func fixture(t *testing.T) (remotecollect.Intent, []byte, string) {
	t.Helper()
	base := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: strings.Repeat("a", 64),
		Files: []handoff.File{{Path: "a", Size: 3, SHA256: strings.Repeat("c", 64), Mode: handoff.Regular}}}
	digest, err := base.Digest()
	if err != nil {
		t.Fatal(err)
	}
	i := remotecollect.Intent{Contract: remotecollect.IntentContract, Version: remotecollect.Version,
		RootPath: "/never-open-this-collecthelper-fixture", RootIdentity: "1:2:3", Baseline: base,
		CaptureID: "44444444-4444-4444-8444-444444444444", PolicyDigest: strings.Repeat("b", 64),
		Paths: []string{"a", "new"}, Excluded: []string{"private"},
		Receipt: destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
			OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation,
			PolicyDigest: base.PolicyDigest, ManifestDigest: digest, DestinationPolicyDigest: destination.PolicyDigest(),
			StagingPolicyDigest: destination.StagingPolicyDigest(), Files: 1, Bytes: 3}}
	b, d := encodeIntent(t, i)
	return i, b, d
}

func encodeIntent(t *testing.T, i remotecollect.Intent) ([]byte, string) {
	t.Helper()
	d, err := i.Digest()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(i)
	if err != nil {
		t.Fatal(err)
	}
	return b, d
}

func captureFlags(d string) []string {
	return []string{"capture", "--confirm-intent", d, "--acknowledge-workspace", "--quiescent"}
}

func forbiddenProduce(t *testing.T) func(context.Context, remotecollect.Request, io.Writer) error {
	t.Helper()
	return func(context.Context, remotecollect.Request, io.Writer) error {
		t.Error("unexpected producer call")
		return errors.New("producer must not run")
	}
}

type observedReader struct {
	r     io.Reader
	reads int
	eof   bool
}

func (r *observedReader) Read(p []byte) (int, error) {
	r.reads++
	n, err := r.r.Read(p)
	r.eof = err == io.EOF
	return n, err
}

func TestCapabilitiesMetadataOnly(t *testing.T) {
	in := &observedReader{r: strings.NewReader("not intent data")}
	var out, diagnostic bytes.Buffer
	if code := run(context.Background(), []string{"capabilities"}, in, &out, &diagnostic, forbiddenProduce(t)); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, diagnostic.String())
	}
	var r Response
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	c := r.Capabilities
	wantSupported := runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")
	if c == nil || r.Contract != Contract || r.Version != 1 || r.Disposition != "capabilities" || in.reads != 0 || diagnostic.Len() != 0 {
		t.Fatalf("bad capabilities: %+v reads=%d", r, in.reads)
	}
	if !reflect.DeepEqual(c.Commands, []string{"capabilities", "review", "capture"}) || c.CaptureSupported != wantSupported || c.NativeAccepted || c.SSH || c.SourceApply || !c.SourceReadOnly {
		t.Fatalf("incorrect effects/platform: %+v", c)
	}
	qualification := "unsupported"
	if wantSupported {
		qualification = "candidate_native_pending"
	}
	if c.OS != runtime.GOOS || c.Arch != runtime.GOARCH || c.CaptureQualification != qualification || c.TransferVersion != transfer.Version || c.CollectStreamContract != remotecollect.Contract || c.IntentContract != remotecollect.IntentContract {
		t.Fatalf("incorrect contracts: %+v", c)
	}
	if !c.ActualEOFRequired || !c.PublishedWorkspaceRequired || !c.ZeroExitRequired || c.MaxIntentBytes != remotecollect.MaxIntentBytes || c.MaxHeaderBytes != remotecollect.MaxHeaderBytes || c.MaxFileBytes != handoff.MaxFileBytes || c.MaxFiles != handoff.MaxFiles || c.MaxTotalBytes != handoff.MaxTotalBytes || c.MaxResponseBytes != 128<<10 || c.MaxDurationSeconds != 900 || MaxDuration != 15*time.Minute {
		t.Fatalf("incorrect limits: %+v", c)
	}
	// Public API remains fixed and metadata-only, even with nil input.
	out.Reset()
	if Run(context.Background(), []string{"capabilities"}, nil, &out, &diagnostic) != 0 {
		t.Fatal("public capabilities failed")
	}
}

func TestReviewSummaryIsNotSourceApproval(t *testing.T) {
	i, b, digest := fixture(t)
	in := &observedReader{r: bytes.NewReader(append(b, '\n', ' '))}
	var out, diagnostic bytes.Buffer
	if run(context.Background(), []string{"review"}, in, &out, &diagnostic, forbiddenProduce(t)) != 0 {
		t.Fatalf("review failed: %s", diagnostic.String())
	}
	var r Response
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	base, err := i.Baseline.Digest()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := destination.WorkspaceReceiptDigest(i.Baseline, i.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	want := &Review{IntentDigest: digest, RootPath: i.RootPath, RootIdentity: i.RootIdentity,
		OperationID: i.Baseline.OperationID, WorkspaceID: i.Baseline.WorkspaceID, Incarnation: i.Baseline.Incarnation,
		CaptureID: i.CaptureID, BaselineDigest: base, ReceiptDigest: receipt, CurrentPolicyDigest: i.PolicyDigest,
		ApprovedPaths: i.Paths, Excluded: i.Excluded, BaselineFiles: 1, BaselineBytes: 3, ScopeWarnings: scopeWarnings()}
	if !reflect.DeepEqual(r.Review, want) || !in.eof || diagnostic.Len() != 0 || r.Disposition != "review" || r.Capabilities != nil {
		t.Fatalf("incorrect review: %+v eof=%v", r, in.eof)
	}
	if len(want.ScopeWarnings) == 0 || bytes.Contains(out.Bytes(), []byte(`"approved":true`)) || bytes.Contains(out.Bytes(), []byte(`"receiver_ready"`)) {
		t.Fatal("summary manufactured authority or receipt ACK")
	}
}

func TestReviewExceedsLegacyLimitButFitsOwnBound(t *testing.T) {
	i, _, _ := fixture(t)
	i.RootPath = "/" + strings.Repeat(strings.Repeat("r", 199)+"/", 19) + strings.Repeat("r", 199)
	i.Excluded = []string{}
	for n := 0; n < 31; n++ {
		i.Excluded = append(i.Excluded, fmt.Sprintf("z%02d/", n)+strings.Repeat(strings.Repeat("x", 199)+"/", 9)+strings.Repeat("x", 195))
	}
	b, _ := encodeIntent(t, i)
	var out, diagnostic bytes.Buffer
	if run(context.Background(), []string{"review"}, bytes.NewReader(b), &out, &diagnostic, forbiddenProduce(t)) != 0 {
		t.Fatalf("large valid review failed: %s", diagnostic.String())
	}
	if out.Len() <= 64<<10 || out.Len() > MaxResponseBytes || !json.Valid(out.Bytes()) {
		t.Fatalf("review size=%d", out.Len())
	}
}

func TestMalformedArgumentsRefusedBeforeInput(t *testing.T) {
	d := strings.Repeat("a", 64)
	base := captureFlags(d)
	cases := [][]string{
		nil, {}, {"unknown"}, {"verify-stream"}, {"inspect-root"}, {"receive"},
		{"capabilities", "extra"}, {"review", "--quiescent"}, {"help", "extra"},
		{"capture"}, {"capture", "--confirm-intent"},
		captureFlags(""), captureFlags(strings.Repeat("A", 64)), captureFlags(strings.Repeat("a", 63)), captureFlags(strings.Repeat("g", 64)),
		{"capture", "--confirm-intent", d, "--quiescent"},
		{"capture", "--confirm-intent", d, "--acknowledge-workspace"},
		{"capture", "--confirm-intent", d, "--acknowledge-workspace=false", "--quiescent"},
		{"capture", "--confirm-intent", d, "--acknowledge-workspace", "--quiescent=false"},
		{"capture", "--confirm-intent", d, "--acknowledge-workspace=1", "--quiescent"},
		{"capture", "--confirm-intent", d, "--acknowledge-workspace", "--quiescent=True"},
		{"capture", "--confirm-intent", d, "--acknowledge-workspace", "--quiescent", "true"},
	}
	for _, flag := range []string{"--root=/secret", "--host=secret", "--command=secret", "--env=secret", "--options=secret", "--platform=linux", "--apply", "--backend=fake", "--", "positional", "--confirm", "--quiescent=true", "--acknowledge-workspace=true", "--confirm-intent=" + d, "--confirm-intent", "-quiescent", "-acknowledge-workspace", "-confirm-intent=" + d} {
		cases = append(cases, append(append([]string{}, base...), flag))
	}
	// Duplicates with both value spellings, and with a false earlier spelling.
	cases = append(cases,
		[]string{"capture", "--confirm-intent=" + d, "--confirm-intent", d, "--acknowledge-workspace", "--quiescent"},
		[]string{"capture", "--confirm-intent", d, "--acknowledge-workspace=true", "--acknowledge-workspace", "--quiescent"},
		[]string{"capture", "--confirm-intent", d, "--acknowledge-workspace", "--quiescent=false", "--quiescent"})
	for n, args := range cases {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			in := &observedReader{r: strings.NewReader("secret input")}
			var out, diagnostic bytes.Buffer
			if run(context.Background(), args, in, &out, &diagnostic, forbiddenProduce(t)) == 0 || in.reads != 0 || out.Len() != 0 || diagnostic.String() != diagnosticText {
				t.Fatalf("arguments accepted/read/leaked: %q reads=%d out=%q stderr=%q", args, in.reads, out.String(), diagnostic.String())
			}
		})
	}
}

func TestCaptureArgsAcceptedSpellings(t *testing.T) {
	d := strings.Repeat("a", 64)
	for _, args := range [][]string{captureFlags(d)[1:], {"--quiescent=true", "--confirm-intent=" + d, "--acknowledge-workspace=true"}} {
		if got, ok := captureArgs(args); !ok || got != d {
			t.Fatalf("valid explicit consent refused: %q", args)
		}
	}
}

func TestCaptureExactScopeAndTrustedApprovals(t *testing.T) {
	if !captureSupported() {
		t.Skip("capture is supported only on Linux amd64/arm64")
	}
	i, b, d := fixture(t)
	want, err := i.Authorize(d, true, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{captureFlags(d), {"capture", "--quiescent=true", "--confirm-intent=" + d, "--acknowledge-workspace=true"}} {
		in := &observedReader{r: bytes.NewReader(b)}
		var out, diagnostic bytes.Buffer
		calls := 0
		code := run(context.Background(), args, in, &out, &diagnostic, func(ctx context.Context, r remotecollect.Request, w io.Writer) error {
			calls++
			if !in.eof || !reflect.DeepEqual(r, want) || !r.CurrentApproval.Approved || !r.Confirmed || !r.AcknowledgedWorkspace || !r.Quiescent || ctx.Err() != nil {
				t.Fatalf("wrong request/eof: %+v eof=%v", r, in.eof)
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > MaxDuration {
				t.Fatal("missing public budget")
			}
			_, err := io.WriteString(w, remotecollect.Magic+"binary-only-test-body")
			return err
		})
		if code != 0 || calls != 1 || out.String() != remotecollect.Magic+"binary-only-test-body" || diagnostic.Len() != 0 {
			t.Fatalf("capture code=%d calls=%d out=%q stderr=%q", code, calls, out.String(), diagnostic.String())
		}
	}
	var out, diagnostic bytes.Buffer
	if run(context.Background(), captureFlags(strings.Repeat("0", 64)), bytes.NewReader(b), &out, &diagnostic, forbiddenProduce(t)) == 0 || out.Len() != 0 {
		t.Fatal("wrong digest authorized source access")
	}
}

func TestUnsupportedCaptureHasNoSourceOrInputIO(t *testing.T) {
	if captureSupported() {
		t.Skip("requires an unsupported platform, including Darwin")
	}
	in := &observedReader{r: strings.NewReader("intent")}
	var out, diagnostic bytes.Buffer
	if run(context.Background(), captureFlags(strings.Repeat("a", 64)), in, &out, &diagnostic, forbiddenProduce(t)) == 0 || in.reads != 0 || out.Len() != 0 || diagnostic.String() != diagnosticText {
		t.Fatal("unsupported capture attempted I/O")
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("secret-source-filename") }

func TestIntentFailuresAreBoundedRedactedAndNeverProduce(t *testing.T) {
	_, b, d := fixture(t)
	bad := [][]byte{
		nil, []byte("secret invalid data"), append(append([]byte{}, b...), []byte("{}")...),
		bytes.Replace(b, []byte(`"root_path":`), []byte(`"root_path":"/secret","root_path":`), 1),
		bytes.Replace(b, []byte(`"root_path":`), []byte(`"Root_Path":`), 1),
		bytes.Replace(b, []byte(`"paths":["a","new"]`), []byte(`"paths":null`), 1),
		append([]byte(`{"approved":true,"confirmed":true,`), b[1:]...),
		[]byte(strings.Repeat(" ", remotecollect.MaxIntentBytes+1)),
	}
	for _, command := range []string{"review", "capture"} {
		args := []string{command}
		if command == "capture" {
			args = captureFlags(d)
		}
		readers := []io.Reader{errorReader{}, io.MultiReader(bytes.NewReader(b), errorReader{})}
		for _, data := range bad {
			readers = append(readers, bytes.NewReader(data))
		}
		for n, in := range readers {
			var out, diagnostic bytes.Buffer
			if run(context.Background(), args, in, &out, &diagnostic, forbiddenProduce(t)) == 0 || out.Len() != 0 || diagnostic.String() != diagnosticText {
				t.Fatalf("%s case %d accepted/leaked: out=%q stderr=%q", command, n, out.String(), diagnostic.String())
			}
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestControlWriterFailuresDoNotAppendFallback(t *testing.T) {
	_, b, _ := fixture(t)
	for _, command := range []string{"capabilities", "review", "help"} {
		for _, mode := range []string{"short", "error", "cancel"} {
			t.Run(command+"/"+mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				calls := 0
				var diagnostic bytes.Buffer
				out := writerFunc(func(p []byte) (int, error) {
					calls++
					if len(p) > MaxResponseBytes || !json.Valid(p) {
						t.Fatal("unbounded/non-JSON control response")
					}
					switch mode {
					case "short":
						return len(p) - 1, nil
					case "error":
						return len(p), errors.New("secret writer details")
					default:
						cancel()
						return len(p), nil
					}
				})
				if run(ctx, []string{command}, bytes.NewReader(b), out, &diagnostic, forbiddenProduce(t)) == 0 || calls != 1 || diagnostic.String() != diagnosticText {
					t.Fatalf("writer failure acknowledged/retried: calls=%d stderr=%q", calls, diagnostic.String())
				}
			})
		}
	}
}

func TestCaptureFailureNeverAppendsJSON(t *testing.T) {
	if !captureSupported() {
		t.Skip("capture is supported only on Linux amd64/arm64")
	}
	_, b, d := fixture(t)
	for _, mode := range []string{"late-error", "cancel-after-write", "cancel-after-return", "writer-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var out, diagnostic bytes.Buffer
			prefix := remotecollect.Magic + "partial-binary"
			calls := 0
			w := writerFunc(func(p []byte) (int, error) {
				calls++
				n, _ := out.Write(p)
				if mode == "cancel-after-write" {
					cancel()
				}
				if mode == "writer-error" {
					return n, errors.New("secret writer error")
				}
				return n, nil
			})
			code := run(ctx, captureFlags(d), bytes.NewReader(b), w, &diagnostic, func(ctx context.Context, _ remotecollect.Request, w io.Writer) error {
				_, err := io.WriteString(w, prefix)
				if mode == "cancel-after-return" {
					cancel()
					return nil
				}
				if mode == "late-error" {
					return errors.New("secret filename and source bytes")
				}
				return err
			})
			if code == 0 || calls != 1 || out.String() != prefix || diagnostic.String() != diagnosticText {
				t.Fatalf("failed capture accepted/appended: code=%d calls=%d out=%q stderr=%q", code, calls, out.String(), diagnostic.String())
			}
		})
	}
}

func TestContextsRefuseBeforeInputOrOutput(t *testing.T) {
	_, b, d := fixture(t)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, ctx := range []context.Context{nil, canceled, expired} {
		for _, args := range [][]string{{"capabilities"}, {"review"}, captureFlags(d)} {
			in := &observedReader{r: bytes.NewReader(b)}
			var out, diagnostic bytes.Buffer
			if run(ctx, args, in, &out, &diagnostic, forbiddenProduce(t)) == 0 || in.reads != 0 || out.Len() != 0 || diagnostic.String() != diagnosticText {
				t.Fatal("invalid context read or acknowledged")
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, diagnostic bytes.Buffer
	in := readerFunc(func(p []byte) (int, error) {
		cancel()
		return copy(p, b), io.EOF
	})
	if run(ctx, []string{"review"}, in, &out, &diagnostic, forbiddenProduce(t)) == 0 || out.Len() != 0 {
		t.Fatal("canceled input produced a review")
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type borrowedIO struct {
	bytes.Buffer
	closed bool
}

func (b *borrowedIO) Close() error { b.closed = true; return nil }

func TestBorrowedHandlesAndAbsentIO(t *testing.T) {
	_, data, _ := fixture(t)
	in, out, diagnostic := &borrowedIO{}, &borrowedIO{}, &borrowedIO{}
	in.Write(data)
	if run(context.Background(), []string{"review"}, in, out, diagnostic, forbiddenProduce(t)) != 0 || in.closed || out.closed || diagnostic.closed {
		t.Fatal("library closed borrowed handles")
	}
	out.Reset()
	if run(context.Background(), []string{"review"}, nil, out, diagnostic, forbiddenProduce(t)) == 0 || out.Len() != 0 {
		t.Fatal("nil input accepted")
	}
	if run(context.Background(), []string{"capabilities"}, nil, nil, nil, forbiddenProduce(t)) == 0 {
		t.Fatal("nil output accepted")
	}
	if run(context.Background(), []string{"bad-secret-argv"}, nil, io.Discard, writerFunc(func([]byte) (int, error) {
		return 0, errors.New("secret diagnostic failure")
	}), forbiddenProduce(t)) == 0 {
		t.Fatal("diagnostic failure turned into success")
	}
}
