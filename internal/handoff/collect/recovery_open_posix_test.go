//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/start"
)

// Real capture/payload and Retain bytes, with only historical Start metadata
// opening substituted. Full five-record Start integration belongs in start_test,
// where its test-only real producer export is visible without an import cycle.
func recoveryOpenFixture(t *testing.T, kind string) (ApplyInputs, recoveryOpenDeps) {
	t.Helper()
	in, base, deps, _ := collectFixture(t)
	r := recoveryOpenSaved(t, in, base, kind)
	pd, _ := in.Policy.Digest(in.Profile)
	spec := RecoverySpec{Baseline: base, Collection: in.Collection, Approval: handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}}
	m, e := ReturnExport(spec)
	if e != nil {
		t.Fatal(e)
	}
	rr, e := Retain(context.Background(), in.RecoveryRoot, spec, io.NopCloser(bytes.NewReader(collectEncode(t, m))))
	if e != nil {
		t.Fatal(e)
	}
	if rr != *r.Recovery {
		t.Fatal("fixture receipt differs from actual retained capture", rr, *r.Recovery)
	}
	r.Recovery = &rr
	a := ApplyInputs{Profile: in.Profile, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, LocalReady: in.LocalReady, Policy: in.Policy, RecoveryRoot: in.RecoveryRoot, CollectResult: r}
	return a, recoveryOpenDeps{openReady: deps.openReady, ops: recoveryDefaultIO()}
}

func recoveryOpenMust(t *testing.T, in ApplyInputs, deps recoveryOpenDeps) *RecoveryInspection {
	t.Helper()
	r, e := openRecovery(context.Background(), in, true, true, deps)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestRecoveryOpenRetainedInventories(t *testing.T) {
	for _, kind := range []string{"clean", "conflict", "unknown", "nil-review"} {
		t.Run(kind, func(t *testing.T) {
			in, deps := recoveryOpenFixture(t, kind)
			// Current policy is not the immutable ingress policy.
			in.Policy.Revision++
			in.Policy.Paths = append(in.Policy.Paths, "z-added-approval.txt")
			r := recoveryOpenMust(t, in, deps)
			if r.Receipt() != *in.CollectResult.Recovery || r.Manifest().PolicyDigest != in.CollectResult.Recovery.PolicyDigest || r.Ref().Path != r.Receipt().Directory || !collectHash.MatchString(r.Ref().Identity) || r.Checkout().Path != in.LocalReady.WorktreePath {
				t.Fatal("incorrect evidence getters")
			}
			for _, f := range r.Manifest().Files {
				var out bytes.Buffer
				if e := r.CopyFile(context.Background(), f, &out); e != nil {
					t.Fatal(e)
				}
				if e := handoff.VerifyContent(f, out.Bytes()); e != nil {
					t.Fatal(e)
				}
			}
			base, collection, manifest := r.Baseline(), r.Collection(), r.Manifest()
			base.Files[0].SHA256 = "bad"
			collection.Files[0].Path = "bad"
			collection.Changes[0].Action = "bad"
			manifest.Files[0].Size = 99
			if r.Baseline().Files[0].SHA256 == "bad" || r.Collection().Changes[0].Action == "bad" || r.Manifest().Files[0].Size == 99 {
				t.Fatal("getter exposes mutable metadata")
			}
			if e := r.Verify(context.Background()); e != nil {
				t.Fatal(e)
			}
			if e := r.Close(); e != nil {
				t.Fatal(e)
			}
			if e := r.Close(); e != nil {
				t.Fatal(e)
			}
			if e := r.Verify(context.Background()); e == nil {
				t.Fatal("verify after close")
			}
			if e := r.CopyFile(context.Background(), r.Manifest().Files[0], io.Discard); e == nil {
				t.Fatal("copy after close")
			}
		})
	}
}

func TestRecoveryOpenCurrentPolicyBeforeBody(t *testing.T) {
	for _, path := range []string{"d.txt", "m.txt", "mode.txt"} {
		t.Run(path, func(t *testing.T) {
			in, deps := recoveryOpenFixture(t, "clean")
			var paths []string
			for _, p := range in.Policy.Paths {
				if p != path {
					paths = append(paths, p)
				}
			}
			in.Policy.Paths = paths
			in.Policy.Revision++
			deps.ops.read = func(f *os.File, p []byte) (int, error) {
				st, e := recoveryStat(f)
				if e != nil {
					return 0, e
				}
				for i := 0; i < in.CollectResult.Recovery.Files; i++ {
					var b unix.Stat_t
					if e := unix.Lstat(filepath.Join(in.CollectResult.Recovery.Directory, "files", recoveryOpenOrdinal(i)), &b); e == nil && recoveryNative(b).ino == st.ino {
						t.Fatal("revoked policy read retained body")
					}
				}
				return f.Read(p)
			}
			if r, e := openRecovery(context.Background(), in, true, true, deps); r != nil || !errors.Is(e, ErrPolicy) {
				t.Fatal(r, e)
			}
		})
	}
}

func recoveryOpenOrdinal(i int) string { return []string{"000000.bin", "000001.bin", "000002.bin"}[i] }

func TestRecoveryOpenTamperAndTypes(t *testing.T) {
	for _, kind := range []string{"baseline.json", "collection.json", "returned-manifest.json", "ready.json", "body", "extra-control", "extra-ordinal", "stage", "hardlink", "symlink", "fifo", "mode", "owner", "root-alias", "namespace-symlink"} {
		t.Run(kind, func(t *testing.T) {
			in, deps := recoveryOpenFixture(t, "clean")
			dir := in.CollectResult.Recovery.Directory
			blob := filepath.Join(dir, "files", "000000.bin")
			switch kind {
			case "baseline.json", "collection.json", "returned-manifest.json", "ready.json":
				collectWrite(t, filepath.Join(dir, kind), []byte("{}"))
			case "body":
				collectWrite(t, blob, []byte("bad"))
			case "extra-control":
				collectWrite(t, filepath.Join(dir, "extra"), nil)
			case "extra-ordinal":
				collectWrite(t, filepath.Join(dir, "files", "000003.bin"), nil)
			case "stage":
				collectWrite(t, filepath.Join(dir, ".ready-staging.json"), nil)
			case "hardlink":
				if e := os.Link(blob, filepath.Join(filepath.Dir(in.RecoveryRoot), "link")); e != nil {
					t.Fatal(e)
				}
			case "symlink", "fifo":
				if e := os.Remove(blob); e != nil {
					t.Fatal(e)
				}
				if kind == "symlink" {
					if e := os.Symlink(filepath.Join(in.Profile.SourceDir, "a.txt"), blob); e != nil {
						t.Fatal(e)
					}
				} else if e := unix.Mkfifo(blob, 0600); e != nil {
					t.Fatal(e)
				}
			case "mode":
				if e := os.Chmod(blob, 0640); e != nil {
					t.Fatal(e)
				}
			case "owner":
				if os.Geteuid() != 0 {
					t.Skip("owner mutation requires root")
				}
				if e := os.Chown(blob, 1, 1); e != nil {
					t.Fatal(e)
				}
			case "root-alias":
				if e := os.Rename(in.RecoveryRoot, in.RecoveryRoot+"-held"); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink(in.RecoveryRoot+"-held", in.RecoveryRoot); e != nil {
					t.Fatal(e)
				}
			case "namespace-symlink":
				if e := os.Rename(dir, dir+"-held"); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink(dir+"-held", dir); e != nil {
					t.Fatal(e)
				}
			}
			if r, e := openRecovery(context.Background(), in, true, true, deps); r != nil || e == nil {
				if r != nil {
					_ = r.Close()
				}
				t.Fatal("accepted tamper", r, e)
			}
		})
	}
}

func TestRecoveryOpenVerifyDrift(t *testing.T) {
	for _, kind := range []string{"baseline.json", "collection.json", "returned-manifest.json", "ready.json", "body", "extra", "namespace", "source-root"} {
		t.Run(kind, func(t *testing.T) {
			in, deps := recoveryOpenFixture(t, "clean")
			r := recoveryOpenMust(t, in, deps)
			dir := r.Receipt().Directory
			switch kind {
			case "body":
				collectWrite(t, filepath.Join(dir, "files", "000000.bin"), []byte("bad"))
			case "extra":
				collectWrite(t, filepath.Join(dir, "files", "000003.bin"), nil)
			case "namespace":
				if e := os.Rename(dir, dir+"-held"); e != nil {
					t.Fatal(e)
				}
				if e := os.Mkdir(dir, 0700); e != nil {
					t.Fatal(e)
				}
			case "source-root":
				if e := os.Rename(in.Profile.SourceDir, in.Profile.SourceDir+"-held"); e != nil {
					t.Fatal(e)
				}
				if e := os.Mkdir(in.Profile.SourceDir, 0700); e != nil {
					t.Fatal(e)
				}
			default:
				p := filepath.Join(dir, kind)
				b, e := os.ReadFile(p)
				if e != nil {
					t.Fatal(e)
				}
				collectWrite(t, p, append(b, ' '))
			}
			if e := r.Verify(context.Background()); e == nil {
				t.Fatal("verify missed drift")
			}
			if e := r.CopyFile(context.Background(), r.Manifest().Files[0], io.Discard); e == nil {
				t.Fatal("copy missed drift")
			}
		})
	}
}

func TestRecoveryOpenCopyAndCloseFaults(t *testing.T) {
	in, deps := recoveryOpenFixture(t, "clean")
	r := recoveryOpenMust(t, in, deps)
	f := r.Manifest().Files[0]
	wrong := f
	wrong.Mode = handoff.Executable
	var out bytes.Buffer
	if e := r.CopyFile(context.Background(), wrong, &out); e == nil || out.Len() != 0 {
		t.Fatal("non-exact member copied", e)
	}
	w := &recoveryOpenFailWriter{}
	if e := r.CopyFile(context.Background(), f, w); !errors.Is(e, io.ErrClosedPipe) || w.n == 0 {
		t.Fatal("partial sink failure lost", e)
	}
	// Inject a consumed-descriptor close failure specifically for a body read.
	fault := errors.New("owned close fault")
	body := r.data.blobs[0].state
	r.data.s.ops.close = func(file *os.File) error {
		st, e := recoveryStat(file)
		ce := file.Close()
		if e == nil && st.ino == body.ino && st.dev == body.dev && file.Name() == "recovery-data" {
			return errors.Join(ce, fault)
		}
		return ce
	}
	if e := r.CopyFile(context.Background(), f, &out); !errors.Is(e, fault) || out.Len() != int(f.Size) {
		t.Fatal("body close failure lost", e)
	}
	closes := map[*os.File]int{}
	r.data.s.ops.close = func(file *os.File) error { closes[file]++; return errors.Join(file.Close(), fault) }
	first := r.Close()
	second := r.Close()
	if !errors.Is(first, fault) || first != second {
		t.Fatal("close result not retained", first, second)
	}
	for _, n := range closes {
		if n != 1 {
			t.Fatal("retried consumed descriptor")
		}
	}
	if len(r.data.s.owned) != 0 {
		t.Fatal("owned descriptors leaked")
	}
}

func TestRecoveryOpenNoIOWithoutConsentAndCleanup(t *testing.T) {
	in, deps := recoveryOpenFixture(t, "clean")
	deps.openReady = func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error) {
		t.Fatal("missing acknowledgment crossed I/O boundary")
		return nil, ErrLocalReady
	}
	for _, ack := range [][2]bool{{false, false}, {false, true}, {true, false}} {
		if _, e := openRecovery(context.Background(), in, ack[0], ack[1], deps); !errors.Is(e, ErrApplyApproval) {
			t.Fatal(e)
		}
	}
	in.CollectResult = Result{}
	if _, e := openRecovery(context.Background(), in, true, true, deps); e == nil {
		t.Fatal("marker alone accepted")
	}
	// A privacy query failure occurs before any control/body read and closes
	// every descriptor it acquired, including when close itself fails.
	in, deps = recoveryOpenFixture(t, "clean")
	privacy := errors.New("privacy query fault")
	deps.ops.privacy = func(*os.File) error { return privacy }
	deps.ops.read = func(*os.File, []byte) (int, error) { t.Fatal("read before successful privacy proof"); return 0, io.EOF }
	closed := map[*os.File]int{}
	deps.ops.close = func(f *os.File) error { closed[f]++; return f.Close() }
	if r, e := openRecovery(context.Background(), in, true, true, deps); r != nil || !errors.Is(e, ErrRecoveryPrivacy) {
		t.Fatal(r, e)
	}
	if len(closed) == 0 {
		t.Fatal("no owned descriptors closed")
	}
	for _, n := range closed {
		if n != 1 {
			t.Fatal("descriptor close retried")
		}
	}
}

func TestRecoveryOpenNoSourceReadsOrWrites(t *testing.T) {
	in, deps := recoveryOpenFixture(t, "clean")
	before := map[string][]byte{}
	for _, p := range []string{filepath.Join(in.Profile.SourceDir, "a.txt"), filepath.Join(in.LocalReady.WorktreePath, "a.txt")} {
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		before[p] = b
	}
	read := deps.ops.read
	deps.ops.read = func(f *os.File, p []byte) (int, error) {
		if f.Name() != "recovery-data" {
			t.Fatal("unexpected byte reader", f.Name())
		}
		return read(f, p)
	}
	r := recoveryOpenMust(t, in, deps)
	if e := r.Verify(context.Background()); e != nil {
		t.Fatal(e)
	}
	for p, want := range before {
		got, e := os.ReadFile(p)
		if e != nil || !bytes.Equal(got, want) {
			t.Fatal("source changed", p, e)
		}
	}
	// No requirement to keep the original source leaf available after Start.
	if e := r.Close(); e != nil {
		t.Fatal(e)
	}
	if e := os.Rename(in.Profile.SourceDir, in.Profile.SourceDir+"-absent"); e != nil {
		t.Fatal(e)
	}
	r = recoveryOpenMust(t, in, deps)
	if e := r.Verify(context.Background()); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(r.Manifest().Files, r.Collection().Files) || strings.Contains(r.Ref().Identity, "/") {
		t.Fatal("invalid cloned evidence")
	}
}

func TestRecoveryOpenReadRacesAndCleanup(t *testing.T) {
	for _, kind := range []string{"read-error", "body-write", "namespace-replacement", "close-error", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			in, deps := recoveryOpenFixture(t, "clean")
			blob := filepath.Join(in.CollectResult.Recovery.Directory, "files", "000000.bin")
			var native unix.Stat_t
			if e := unix.Lstat(blob, &native); e != nil {
				t.Fatal(e)
			}
			body := recoveryNative(native)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fault := errors.New("injected body failure")
			triggered := false
			deps.ops.read = func(f *os.File, p []byte) (int, error) {
				st, e := recoveryStat(f)
				if e != nil {
					return 0, e
				}
				if !triggered && st.ino == body.ino && st.dev == body.dev {
					triggered = true
					switch kind {
					case "read-error":
						return 0, fault
					case "body-write":
						collectWrite(t, blob, []byte("bad"))
					case "namespace-replacement":
						dir := in.CollectResult.Recovery.Directory
						if e := os.Rename(dir, dir+"-held"); e != nil {
							t.Fatal(e)
						}
						if e := os.Mkdir(dir, 0700); e != nil {
							t.Fatal(e)
						}
					case "canceled":
						cancel()
					}
				}
				return f.Read(p)
			}
			closed := map[*os.File]bool{}
			deps.ops.close = func(f *os.File) error {
				if closed[f] {
					t.Fatal("retried consumed descriptor")
				}
				closed[f] = true
				st, e := recoveryStat(f)
				ce := f.Close()
				if kind == "close-error" && e == nil && st.ino == body.ino && st.dev == body.dev && f.Name() == "recovery-data" {
					triggered = true
					return errors.Join(ce, fault)
				}
				return ce
			}
			if r, e := openRecovery(ctx, in, true, true, deps); r != nil || e == nil {
				if r != nil {
					_ = r.Close()
				}
				t.Fatal("accepted failed read window", e)
			}
			if !triggered {
				t.Fatal("body fault not reached")
			}
			// Check every exact descriptor consumed by the seam without issuing any
			// query against a possibly reused numeric FD.
			for f := range closed {
				if _, e := f.Stat(); e == nil {
					t.Fatal("owned descriptor still open")
				}
			}
		})
	}
}
