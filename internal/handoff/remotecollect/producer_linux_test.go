//go:build linux && (amd64 || arm64)

package remotecollect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

type producerFixture struct {
	r                       Request
	root, namespace, source string
	controls                map[string][]byte
}

// A real owned published reader layout, not a backing/admission bypass. The
// destination package separately checks its actual Stage producer's layout.
// These synthetic tests make no native storage or quiescence qualification claim.
func newProducerFixture(t *testing.T, original map[string]string, paths []string) *producerFixture {
	t.Helper()
	cache, err := os.UserCacheDir()
	must(t, err)
	parent := filepath.Join(cache, "agent-test-runs")
	must(t, os.MkdirAll(parent, 0700))
	var fs unix.Statfs_t
	must(t, unix.Statfs(parent, &fs))
	if fs.Type == 0x01021994 || fs.Type == 0x858458f6 {
		t.Skip("disk-backed test storage required")
	}
	root, err := os.MkdirTemp(parent, "remotecollect-")
	must(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("fixture cleanup: %v", err)
		}
	})
	f := &producerFixture{r: testRequest(), root: root, controls: map[string][]byte{}}
	f.r.Baseline.Files = []handoff.File{}
	keys := make([]string, 0, len(original))
	for p := range original {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		f.r.Baseline.Files = append(f.r.Baseline.Files, testFile(p, original[p]))
	}
	f.r.Receipt.Files = len(keys)
	f.r.Receipt.Bytes = 0
	for _, file := range f.r.Baseline.Files {
		f.r.Receipt.Bytes += file.Size
	}
	f.r.Receipt.ManifestDigest, err = f.r.Baseline.Digest()
	must(t, err)
	f.r.CurrentApproval.Paths = append([]string{}, paths...)
	f.namespace = filepath.Join(root, "workspace-"+f.r.Baseline.WorkspaceID)
	f.source = filepath.Join(f.namespace, "source")
	must(t, os.MkdirAll(f.source, 0700))
	for _, p := range keys {
		f.write(t, p, original[p])
	}
	intent := map[string]any{"contract": "ygg.handoff.destination-intent.v1", "operation_id": f.r.Baseline.OperationID,
		"workspace_id": f.r.Baseline.WorkspaceID, "incarnation": f.r.Baseline.Incarnation, "manifest_digest": f.r.Receipt.ManifestDigest,
		"policy_digest": f.r.Baseline.PolicyDigest, "destination_policy_digest": destination.PolicyDigest(), "staging_policy_digest": destination.StagingPolicyDigest()}
	verified := map[string]any{"contract": "ygg.handoff.tree-verified.v1", "disposition": "tree_verified", "verification": transfer.Verified{
		Contract: transfer.VerificationContract, Version: transfer.Version, Disposition: "stream_verified", OperationID: f.r.Baseline.OperationID,
		WorkspaceID: f.r.Baseline.WorkspaceID, Incarnation: f.r.Baseline.Incarnation, PolicyDigest: f.r.Baseline.PolicyDigest,
		ManifestDigest: f.r.Receipt.ManifestDigest, Files: f.r.Receipt.Files, Bytes: f.r.Receipt.Bytes}}
	for name, value := range map[string]any{"intent.json": intent, "manifest.json": f.r.Baseline, "verified.json": verified, "ready.json": f.r.Receipt} {
		data, err := json.Marshal(value)
		must(t, err)
		f.controls[name] = data
		must(t, os.WriteFile(filepath.Join(f.namespace, name), data, 0600))
	}
	i, err := destination.InspectRoot(context.Background(), root)
	must(t, err)
	f.r.Root = i.Ref()
	must(t, i.Close())
	must(t, f.r.Validate())
	return f
}

func (f *producerFixture) write(t *testing.T, path, data string) {
	t.Helper()
	full := filepath.Join(f.source, path)
	must(t, os.MkdirAll(filepath.Dir(full), 0700))
	must(t, os.WriteFile(full, []byte(data), 0600))
}

func testNativeDeps() producerDeps {
	return producerDeps{inspect: destination.InspectRoot, open: func(ctx context.Context, i *destination.Inspection, b handoff.Export, r destination.WorkspaceReceipt) (publishedView, error) {
		w, err := destination.OpenPublished(ctx, i, b, r)
		if err != nil {
			return nil, err
		}
		return nativePublished{w}, nil
	}}
}

func verifyOutput(t *testing.T, f *producerFixture, b []byte) (handoff.Collection, map[string]string) {
	t.Helper()
	d, err := Open(context.Background(), bytes.NewReader(b), testExpected(f.r), f.r.Baseline, f.r.CurrentApproval)
	must(t, err)
	files := map[string]string{}
	for _, file := range d.Manifest().Files {
		var data bytes.Buffer
		must(t, d.ReadFile(&data))
		files[file.Path] = data.String()
	}
	_, err = d.Finish()
	must(t, err)
	return d.Collection(), files
}

func assertUnverified(t *testing.T, f *producerFixture, b []byte) {
	t.Helper()
	if bytes.HasSuffix(b, []byte(transfer.End)) {
		t.Fatal("failure emitted successful footer")
	}
	d, err := Open(context.Background(), bytes.NewReader(b), testExpected(f.r), f.r.Baseline, f.r.CurrentApproval)
	if err != nil {
		return
	}
	for range d.Manifest().Files {
		if d.ReadFile(io.Discard) != nil {
			return
		}
	}
	if _, err := d.Finish(); err == nil {
		t.Fatal("partial output verified")
	}
}

func TestProducerOwnedPublishedLayouts(t *testing.T) {
	for _, prefix := range []string{"", "nested/deeper/"} {
		for _, scenario := range []string{"delta", "no-change", "all-deleted", "empty"} {
			t.Run(prefix+scenario, func(t *testing.T) {
				original := map[string]string{prefix + "a": "old", prefix + "d": "deleted", prefix + "m": "mode", prefix + "u": "unchanged"}
				paths := []string{prefix + "a", prefix + "d", prefix + "m", prefix + "n", prefix + "u"}
				if scenario == "empty" {
					original = map[string]string{}
					paths = []string{}
				}
				f := newProducerFixture(t, original, paths)
				want := map[string]string{}
				for p, data := range original {
					want[p] = data
				}
				switch scenario {
				case "delta":
					f.write(t, prefix+"a", "modified")
					want[prefix+"a"] = "modified"
					must(t, os.Remove(filepath.Join(f.source, prefix+"d")))
					delete(want, prefix+"d")
					must(t, os.Chmod(filepath.Join(f.source, prefix+"m"), 0700))
					f.write(t, prefix+"n", "new")
					want[prefix+"n"] = "new"
				case "all-deleted":
					for p := range original {
						must(t, os.Remove(filepath.Join(f.source, p)))
						delete(want, p)
					}
				}
				// Unselected extra source cache is allowed and never enters inventory.
				f.write(t, ".cache/unselected", "opaque")
				must(t, os.Symlink("missing", filepath.Join(f.source, "unselected-link")))
				var out bytes.Buffer
				must(t, Produce(context.Background(), f.r, &out))
				c, files := verifyOutput(t, f, out.Bytes())
				if !reflect.DeepEqual(files, want) {
					t.Fatalf("returned %v, want %v", files, want)
				}
				if c.CaptureID != f.r.CaptureID {
					t.Fatal("capture id changed")
				}
				switch scenario {
				case "delta":
					wantChanges := []handoff.Change{{Path: prefix + "a", Action: handoff.Modify}, {Path: prefix + "d", Action: handoff.Delete}, {Path: prefix + "m", Action: handoff.Modify}, {Path: prefix + "n", Action: handoff.Add}}
					if !reflect.DeepEqual(c.Changes, wantChanges) {
						t.Fatalf("delta %+v", c.Changes)
					}
					if c.Files[1].Mode != handoff.Executable {
						t.Fatal("mode-only change lost")
					}
				case "all-deleted":
					if len(c.Changes) != len(original) || len(c.Files) != 0 {
						t.Fatal("deletions lost")
					}
				default:
					if len(c.Changes) != 0 {
						t.Fatal("spurious changes")
					}
				}
				for name, want := range f.controls {
					got, err := os.ReadFile(filepath.Join(f.namespace, name))
					must(t, err)
					if !bytes.Equal(got, want) {
						t.Fatal("producer changed controls")
					}
				}
				for p, wantData := range want {
					got, err := os.ReadFile(filepath.Join(f.source, p))
					must(t, err)
					if string(got) != wantData {
						t.Fatal("producer changed source")
					}
				}
			})
		}
	}
}

func TestProducerRefusesBeforeInspection(t *testing.T) {
	for _, mutate := range []func(*Request){
		func(r *Request) { r.Confirmed = false }, func(r *Request) { r.AcknowledgedWorkspace = false }, func(r *Request) { r.Quiescent = false },
		func(r *Request) { r.CurrentApproval.Approved = false }, func(r *Request) { r.CurrentApproval.Paths = []string{"new"} },
		func(r *Request) { r.Excluded = []string{"A"} }, func(r *Request) { r.CaptureID = r.Baseline.Incarnation },
	} {
		r := testRequest()
		mutate(&r)
		var out bytes.Buffer
		deps := producerDeps{inspect: func(context.Context, string) (*destination.Inspection, error) {
			t.Fatal("invalid request inspected root")
			return nil, nil
		}}
		if produce(context.Background(), r, &out, deps) == nil || out.Len() != 0 {
			t.Fatal("invalid request produced data")
		}
	}
}

func TestProducerRefusesPartialUnknownAndUnboundLayouts(t *testing.T) {
	for _, fault := range []string{"missing-ready", "unknown-control", "source-symlink", "namespace-symlink", "root-ref"} {
		t.Run(fault, func(t *testing.T) {
			f := newProducerFixture(t, map[string]string{"a": "old"}, []string{"a"})
			switch fault {
			case "missing-ready":
				must(t, os.Remove(filepath.Join(f.namespace, "ready.json")))
			case "unknown-control":
				must(t, os.WriteFile(filepath.Join(f.namespace, "extra.json"), []byte("{}"), 0600))
			case "source-symlink":
				must(t, os.Rename(f.source, f.source+"-held"))
				must(t, os.Symlink(f.source+"-held", f.source))
			case "namespace-symlink":
				must(t, os.Rename(f.namespace, f.namespace+"-held"))
				must(t, os.Symlink(f.namespace+"-held", f.namespace))
			case "root-ref":
				f.r.Root.Identity += "0"
			}
			var out bytes.Buffer
			if Produce(context.Background(), f.r, &out) == nil || out.Len() != 0 {
				t.Fatal("partial, unknown or unbound layout produced output")
			}
		})
	}
}

func TestProducerUnsafeSelectionNeverBecomesDelete(t *testing.T) {
	for _, fault := range []string{"symlink", "fifo", "directory", "hardlink", "writable"} {
		t.Run(fault, func(t *testing.T) {
			f := newProducerFixture(t, map[string]string{"a": "old"}, []string{"a"})
			p := filepath.Join(f.source, "a")
			switch fault {
			case "symlink":
				must(t, os.Remove(p))
				must(t, os.Symlink("missing", p))
			case "fifo":
				must(t, os.Remove(p))
				must(t, unix.Mkfifo(p, 0600))
			case "directory":
				must(t, os.Remove(p))
				must(t, os.Mkdir(p, 0700))
			case "hardlink":
				must(t, os.Link(p, filepath.Join(f.source, "alias")))
			case "writable":
				must(t, os.Chmod(p, 0666))
			}
			var out bytes.Buffer
			if err := Produce(context.Background(), f.r, &out); err == nil {
				t.Fatal("unsafe selected source accepted")
			}
			assertUnverified(t, f, out.Bytes())
		})
	}
}

func TestProducerLateFencesAndPinnedBindings(t *testing.T) {
	for _, fault := range []string{"absent-appears", "earlier-file-changes", "control-rename", "control-content", "root-replacement", "source-replacement", "all-deleted-final", "empty-final"} {
		t.Run(fault, func(t *testing.T) {
			original := map[string]string{"a": "old", "b": "second"}
			paths := []string{"a", "b", "new"}
			if fault == "empty-final" {
				original = map[string]string{}
				paths = []string{"new"}
			}
			f := newProducerFixture(t, original, paths)
			if fault == "all-deleted-final" {
				for p := range original {
					must(t, os.Remove(filepath.Join(f.source, p)))
				}
			}
			deps := testNativeDeps()
			fired := false
			deps.checkpoint = func(point string) error {
				if fired {
					return nil
				}
				trigger := "observed"
				if fault == "earlier-file-changes" {
					trigger = "streamed:a"
				}
				if fault == "all-deleted-final" || fault == "empty-final" {
					trigger = "final"
				}
				if point != trigger {
					return nil
				}
				fired = true
				switch fault {
				case "absent-appears", "all-deleted-final", "empty-final":
					f.write(t, "new", "late")
				case "earlier-file-changes":
					f.write(t, "a", "late edit")
				case "control-rename":
					p := filepath.Join(f.namespace, "ready.json")
					must(t, os.Rename(p, p+"-old"))
					must(t, os.WriteFile(p, f.controls["ready.json"], 0600))
				case "control-content":
					must(t, os.WriteFile(filepath.Join(f.namespace, "ready.json"), []byte("{}"), 0600))
				case "root-replacement":
					must(t, os.Rename(f.root, f.root+"-held"))
					t.Cleanup(func() { must(t, os.RemoveAll(f.root+"-held")) })
					must(t, os.Mkdir(f.root, 0700))
				case "source-replacement":
					must(t, os.Rename(f.source, f.source+"-held"))
					must(t, os.Mkdir(f.source, 0700))
				}
				return nil
			}
			var out bytes.Buffer
			if err := produce(context.Background(), f.r, &out, deps); err == nil || !fired {
				t.Fatalf("late fault not refused: %v fired=%v", err, fired)
			}
			assertUnverified(t, f, out.Bytes())
		})
	}
}

type faultPublished struct {
	publishedView
	fault                       string
	heldClosed, publishedClosed *bool
}

func (w faultPublished) Close() error {
	*w.publishedClosed = true
	err := w.publishedView.Close()
	if w.fault == "published-close" {
		return errors.New("private /path")
	}
	return err
}
func (w faultPublished) OpenCapture(ctx context.Context) (heldView, error) {
	h, err := w.publishedView.OpenCapture(ctx)
	if err != nil {
		return nil, err
	}
	return faultHeld{heldView: h, fault: w.fault, closed: w.heldClosed}, nil
}

type faultHeld struct {
	heldView
	fault  string
	closed *bool
}

func (h faultHeld) Close() error {
	*h.closed = true
	err := h.heldView.Close()
	if h.fault == "held-close" {
		return errors.New("private /path")
	}
	return err
}
func (h faultHeld) StreamFile(ctx context.Context, s capture.Selection, a capture.Approval, f handoff.File, out io.Writer) error {
	err := h.heldView.StreamFile(ctx, s, a, f, out)
	if err == nil && h.fault == "stream-close" {
		return errors.New("private /path")
	}
	return err
}

func TestProducerCloseFailureNoFooterAndAllHandlesClosed(t *testing.T) {
	for _, fault := range []string{"held-close", "published-close", "stream-close"} {
		for _, deleted := range []bool{false, true} {
			t.Run(fault+map[bool]string{false: "/present", true: "/deleted"}[deleted], func(t *testing.T) {
				f := newProducerFixture(t, map[string]string{"a": "data"}, []string{"a"})
				if deleted {
					must(t, os.Remove(filepath.Join(f.source, "a")))
				}
				if deleted && fault == "stream-close" {
					return
				}
				deps := testNativeDeps()
				open := deps.open
				hc, wc := false, false
				deps.open = func(ctx context.Context, i *destination.Inspection, b handoff.Export, r destination.WorkspaceReceipt) (publishedView, error) {
					w, err := open(ctx, i, b, r)
					if err != nil {
						return nil, err
					}
					return faultPublished{w, fault, &hc, &wc}, nil
				}
				var out bytes.Buffer
				err := produce(context.Background(), f.r, &out, deps)
				if err == nil || !hc || !wc || strings.Contains(err.Error(), "/path") {
					t.Fatalf("close failure: %v held=%v published=%v", err, hc, wc)
				}
				assertUnverified(t, f, out.Bytes())
			})
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("private /path") }

func TestPipeReaderCloseUnblocksAndJoins(t *testing.T) {
	for _, cancelFirst := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		entered, exited := make(chan struct{}), make(chan struct{})
		r := newStreamReader(ctx, func(ctx context.Context, out io.Writer) error {
			defer close(exited)
			close(entered)
			_, err := out.Write([]byte("blocked"))
			return err
		})
		<-entered
		if cancelFirst {
			cancel()
		}
		closed := make(chan struct{})
		go func() { _ = r.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not join blocked pipe worker")
		}
		select {
		case <-exited:
		default:
			t.Fatal("Close detached worker")
		}
		_ = r.Close()
		cancel()
	}
	// The transfer adapter must close/join its source on a broken output writer.
	data := strings.Repeat("x", transfer.BufferBytes*2)
	file := testFile("a", data)
	m := testRequest().Baseline
	m.Files = []handoff.File{file}
	exited := make(chan struct{})
	var stream *streamReader
	var out bytes.Buffer
	// Fail only payload writes, after both headers have been emitted.
	err := transfer.EncodeChecked(context.Background(), &payloadFailureWriter{header: &out}, m, func(handoff.File) (io.ReadCloser, error) {
		stream = newStreamReader(context.Background(), func(ctx context.Context, out io.Writer) error {
			defer close(exited)
			_, err := io.Copy(out, strings.NewReader(data))
			return err
		})
		return stream, nil
	}, nil)
	if err == nil || stream == nil {
		t.Fatal("broken writer was not exercised")
	}
	select {
	case <-exited:
	default:
		t.Fatal("broken writer left worker")
	}
}

type payloadFailureWriter struct {
	header *bytes.Buffer
	writes int
}

func (w *payloadFailureWriter) Write(b []byte) (int, error) {
	w.writes++
	if w.writes > 3 {
		return brokenWriter{}.Write(b)
	}
	return w.header.Write(b)
}

func TestPipeEOFAwaitsPostByteChecks(t *testing.T) {
	r := newStreamReader(context.Background(), func(ctx context.Context, out io.Writer) error {
		_, err := out.Write([]byte("data"))
		if err != nil {
			return err
		}
		return ErrChanged
	})
	b, err := io.ReadAll(r)
	if string(b) != "data" || err == nil {
		t.Fatal("post-byte failure became EOF")
	}
	if r.Close() == nil {
		t.Fatal("post-byte close failure lost")
	}
}

type interruptOutput struct {
	bytes.Buffer
	cancel context.CancelFunc
	writes int
}

func (w *interruptOutput) Write(b []byte) (int, error) {
	w.writes++
	if w.writes == 7 { // collect header, transfer header, then source bytes
		if w.cancel != nil {
			w.cancel()
		}
		return 0, errors.New("private output diagnostic /path")
	}
	return w.Buffer.Write(b)
}

func TestProducerOutputFailureAndCancellationCloseOwnedViews(t *testing.T) {
	for _, cancelOutput := range []bool{false, true} {
		t.Run(map[bool]string{false: "broken-output", true: "cancel"}[cancelOutput], func(t *testing.T) {
			f := newProducerFixture(t, map[string]string{"a": strings.Repeat("x", 2*transfer.BufferBytes)}, []string{"a"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := &interruptOutput{}
			if cancelOutput {
				out.cancel = cancel
			}
			deps := testNativeDeps()
			open := deps.open
			hc, wc := false, false
			deps.open = func(ctx context.Context, i *destination.Inspection, b handoff.Export, r destination.WorkspaceReceipt) (publishedView, error) {
				w, err := open(ctx, i, b, r)
				if err != nil {
					return nil, err
				}
				return faultPublished{w, "", &hc, &wc}, nil
			}
			err := produce(ctx, f.r, out, deps)
			if err == nil || !hc || !wc || out.writes != 7 || strings.Contains(err.Error(), "/path") {
				t.Fatalf("output failure cleanup: %v held=%v published=%v writes=%d", err, hc, wc, out.writes)
			}
			assertUnverified(t, f, out.Bytes())
		})
	}
}

func TestProducerReadOnlyAndFlagsDoNotReadSource(t *testing.T) {
	f := newProducerFixture(t, map[string]string{"a": "data"}, []string{"a"})
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	must(t, err)
	t.Cleanup(func() { must(t, unix.Close(fd)) })
	_, err = unix.InotifyAddWatch(fd, filepath.Join(f.source, "a"), unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY)
	must(t, err)
	r := f.r
	r.AcknowledgedWorkspace = false
	if Produce(context.Background(), r, io.Discard) == nil {
		t.Fatal("missing historical ACK accepted")
	}
	var event [4096]byte
	if n, err := unix.Read(fd, event[:]); n != 0 && n != -1 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("unapproved source access: %d %v", n, err)
	}
	// Replace the data-read watch with write-only watches before a valid capture.
	_, err = unix.InotifyAddWatch(fd, filepath.Join(f.source, "a"), unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF)
	must(t, err)
	for _, p := range []string{f.root, f.namespace, f.source} {
		_, err = unix.InotifyAddWatch(fd, p, unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO)
		must(t, err)
	}
	must(t, Produce(context.Background(), f.r, io.Discard))
	if n, err := unix.Read(fd, event[:]); n != 0 && n != -1 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("producer wrote workspace: %d %v", n, err)
	}
}

func TestProducerBudgetIsBoundedAndErrorsAreGeneric(t *testing.T) {
	for _, duration := range []time.Duration{time.Hour, time.Second} {
		ctx, cancel := context.WithTimeout(context.Background(), duration)
		outerDeadline, _ := ctx.Deadline()
		deps := producerDeps{inspect: func(ctx context.Context, _ string) (*destination.Inspection, error) {
			d, ok := ctx.Deadline()
			if !ok || time.Until(d) > MaxDuration || d.After(outerDeadline) {
				t.Fatal("producer budget expanded")
			}
			return nil, errors.New("private /path diagnostic")
		}}
		err := produce(ctx, testRequest(), io.Discard, deps)
		cancel()
		if !errors.Is(err, ErrChanged) || strings.Contains(err.Error(), "/path") {
			t.Fatalf("raw error: %v", err)
		}
	}
}
