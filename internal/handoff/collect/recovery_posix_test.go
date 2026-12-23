//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

type recoveryTestInput struct {
	*bytes.Reader
	closes, reads int
	closeErr      error
}

func (r *recoveryTestInput) Read(p []byte) (int, error) { r.reads++; return r.Reader.Read(p) }
func (r *recoveryTestInput) Close() error               { r.closes++; return r.closeErr }

func recoveryTestEncode(t *testing.T, m handoff.Export) []byte {
	t.Helper()
	var b bytes.Buffer
	data := map[string]string{}
	for _, tiny := range []string{"", "new", "add", "run", "old", "gone"} {
		data[recoveryTestFile("fixture", tiny, handoff.Regular).SHA256] = tiny
	}
	if err := transfer.Encode(context.Background(), &b, m, func(f handoff.File) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(data[f.SHA256])), nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func recoveryTestRoot(t *testing.T) string {
	t.Helper()
	// The parent runner owns disk-backed TMPDIR selection and cleanup. Never
	// silently fall back to the OS /tmp default for these integration fixtures.
	if os.Getenv("TMPDIR") == "" {
		t.Skip("parent must supply disk-backed TMPDIR")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func recoveryTestStream(t *testing.T, s RecoverySpec) *recoveryTestInput {
	t.Helper()
	m, err := ReturnExport(s)
	if err != nil {
		t.Fatal(err)
	}
	return &recoveryTestInput{Reader: bytes.NewReader(recoveryTestEncode(t, m))}
}

func TestRecoveryRetain(t *testing.T) {
	for _, kind := range []string{"layout", "all-deleted", "unchanged", "zero-byte"} {
		t.Run(kind, func(t *testing.T) {
			s := recoveryTestSpec(t)
			if kind == "all-deleted" {
				s.Collection.Files = []handoff.File{}
				s.Collection.Changes = []handoff.Change{}
				for _, f := range s.Baseline.Files {
					s.Collection.Changes = append(s.Collection.Changes, handoff.Change{Path: f.Path, Action: handoff.Delete})
				}
			}
			if kind == "unchanged" {
				s.Collection.Files = append([]handoff.File{}, s.Baseline.Files...)
				s.Collection.Changes = []handoff.Change{}
			}
			if kind == "zero-byte" {
				s.Collection.Files[1] = recoveryTestFile("src/new.py", "", handoff.Regular)
			}
			root := recoveryTestRoot(t)
			input := recoveryTestStream(t, s)
			r, err := Retain(context.Background(), root, s, input)
			if err != nil {
				t.Fatal(err)
			}
			if r.Disposition != "verified" || input.closes != 1 || r.Directory != filepath.Join(root, "collect-"+s.Collection.CaptureID) || r.CaptureID != s.Collection.CaptureID || r.PolicyDigest != s.Approval.Digest || r.BaselineDigest != s.Collection.BaselineDigest {
				t.Fatalf("receipt %+v closes %d", r, input.closes)
			}
			ready, err := os.ReadFile(filepath.Join(r.Directory, "ready.json"))
			if err != nil {
				t.Fatal(err)
			}
			var saved RecoveryReceipt
			if err := json.Unmarshal(ready, &saved); err != nil || saved != r {
				t.Fatalf("ready %s %v", ready, err)
			}
			entries, err := os.ReadDir(filepath.Join(r.Directory, "files"))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(s.Collection.Files) {
				t.Fatal("not complete inventory")
			}
			for _, e := range entries {
				if !strings.HasSuffix(e.Name(), ".bin") || len(e.Name()) != 10 {
					t.Fatal(e.Name())
				}
				info, err := e.Info()
				if err != nil || info.Mode() != 0600 {
					t.Fatalf("unsafe payload mode: %v %v", info, err)
				}
			}
			if _, err := os.Stat(filepath.Join(r.Directory, "src")); !os.IsNotExist(err) {
				t.Fatal("received paths used as targets")
			}
			input2 := recoveryTestStream(t, s)
			r2, err := Retain(context.Background(), root, s, input2)
			if !errors.Is(err, ErrRecoveryExists) || r2 != (RecoveryReceipt{}) || input2.closes != 1 || input2.reads != 0 {
				t.Fatalf("existing: %+v %v", r2, err)
			}
		})
	}
}

func TestRecoveryClosesBeforeWrites(t *testing.T) {
	for _, kind := range []string{"approval", "nil-context", "cancelled", "relative", "missing", "root-mode", "root-symlink", "root-type", "ancestor-mode", "ancestor-sticky", "foreign-child", "partial-child"} {
		t.Run(kind, func(t *testing.T) {
			s := recoveryTestSpec(t)
			input := recoveryTestStream(t, s)
			root := recoveryTestRoot(t)
			ctx := context.Background()
			switch kind {
			case "approval":
				s.Approval.Approved = false
			case "nil-context":
				ctx = nil
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "relative":
				root = "relative"
			case "missing":
				root = filepath.Join(root, "absent")
			case "root-mode":
				if err := os.Chmod(root, 0755); err != nil {
					t.Fatal(err)
				}
			case "root-symlink":
				link := filepath.Join(root, "link")
				if err := os.Symlink(root, link); err != nil {
					t.Fatal(err)
				}
				root = link
			case "root-type":
				root = filepath.Join(root, "ordinary-file")
				if err := os.WriteFile(root, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			case "ancestor-mode", "ancestor-sticky":
				ancestor := root
				root = filepath.Join(root, "private")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				mode := os.FileMode(0770)
				if kind == "ancestor-sticky" {
					mode = 0700 | os.ModeSticky
				}
				if err := os.Chmod(ancestor, mode); err != nil {
					t.Fatal(err)
				}
			case "foreign-child":
				if err := os.WriteFile(filepath.Join(root, "collect-"+s.Collection.CaptureID), []byte("foreign"), 0600); err != nil {
					t.Fatal(err)
				}
			case "partial-child":
				if err := os.Mkdir(filepath.Join(root, "collect-"+s.Collection.CaptureID), 0700); err != nil {
					t.Fatal(err)
				}
			}
			r, err := Retain(ctx, root, s, input)
			if err == nil || r != (RecoveryReceipt{}) || input.closes != 1 || input.reads != 0 {
				t.Fatalf("%+v %v closes=%d reads=%d", r, err, input.closes, input.reads)
			}
			if strings.HasSuffix(kind, "child") && !errors.Is(err, ErrRecoveryExists) {
				t.Fatal(err)
			}
		})
	}
}

func TestRecoveryBadStreams(t *testing.T) {
	for _, kind := range []string{"missing", "truncated", "hash", "trailer", "trailing", "wrong-policy", "wrong-identity", "wrong-mode", "close"} {
		t.Run(kind, func(t *testing.T) {
			s := recoveryTestSpec(t)
			m, _ := ReturnExport(s)
			data := recoveryTestEncode(t, m)
			switch kind {
			case "missing":
				data = nil
			case "truncated":
				data = data[:len(data)-1]
			case "hash":
				i := bytes.Index(data, []byte("newaddrun"))
				if i < 0 {
					t.Fatal("fixture")
				}
				data[i] ^= 1
			case "trailer":
				data[len(data)-2] ^= 1
			case "trailing":
				data = append(data, 'x')
			case "wrong-policy":
				m.PolicyDigest = strings.Repeat("c", 64)
				data = recoveryTestEncode(t, m)
			case "wrong-identity":
				m.Incarnation = s.Collection.CaptureID
				data = recoveryTestEncode(t, m)
			case "wrong-mode":
				m.Files[0].Mode = handoff.Executable
				data = recoveryTestEncode(t, m)
			}
			input := &recoveryTestInput{Reader: bytes.NewReader(data)}
			if kind == "close" {
				input.closeErr = errors.New("input close fault")
			}
			r, err := Retain(context.Background(), recoveryTestRoot(t), s, input)
			if err == nil || r.Disposition != "partial" || input.closes != 1 {
				t.Fatalf("%+v %v", r, err)
			}
			if _, err := os.Lstat(filepath.Join(r.Directory, "ready.json")); !os.IsNotExist(err) {
				t.Fatal("ready on failed input")
			}
			if _, err := os.Stat(filepath.Join(r.Directory, "baseline.json")); err != nil {
				t.Fatal("lost partial evidence", err)
			}
		})
	}
}

func TestRecoveryDoesNotWriteSource(t *testing.T) {
	root := recoveryTestRoot(t)
	source := filepath.Join(root, "operator-source.ts")
	if err := os.WriteFile(source, []byte("operator-owned source"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	spec := recoveryTestSpec(t)
	if _, err := Retain(context.Background(), root, spec, recoveryTestStream(t, spec)); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil || string(data) != "operator-owned source" || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || before.Mode() != after.Mode() {
		t.Fatalf("source changed: %s %v", data, err)
	}
	if _, err := Retain(context.Background(), root, spec, nil); !errors.Is(err, ErrRecovery) {
		t.Fatal("nil input accepted", err)
	}
}

func TestRecoveryTamper(t *testing.T) {
	for _, kind := range []string{"bytes", "mode", "symlink", "hardlink", "missing", "child-identity"} {
		t.Run(kind, func(t *testing.T) {
			s := recoveryTestSpec(t)
			root := recoveryTestRoot(t)
			input := recoveryTestStream(t, s)
			ops := recoveryDefaultIO()
			dir := filepath.Join(root, "collect-"+s.Collection.CaptureID)
			blob := filepath.Join(dir, "files", "000000.bin")
			ops.checkpoint = func(point string) error {
				if point != "before-verify" {
					return nil
				}
				switch kind {
				case "bytes":
					return os.WriteFile(blob, []byte("BAD"), 0600)
				case "mode":
					return os.Chmod(blob, 0700)
				case "symlink":
					if err := os.Remove(blob); err != nil {
						return err
					}
					return os.Symlink("../baseline.json", blob)
				case "hardlink":
					return os.Link(blob, filepath.Join(dir, "alias"))
				case "missing":
					return os.Remove(blob)
				case "child-identity":
					if err := os.Rename(dir, dir+"-moved"); err != nil {
						return err
					}
					return os.Mkdir(dir, 0700)
				}
				return nil
			}
			r, err := retainRecoveryIO(context.Background(), root, s, input, ops)
			if err == nil || r.Disposition != "partial" || input.closes != 1 {
				t.Fatalf("%+v %v", r, err)
			}
			if _, e := os.Stat(filepath.Join(dir, "ready.json")); !os.IsNotExist(e) {
				t.Fatal("published tampered data")
			}
		})
	}
}

func TestRecoveryIOFaults(t *testing.T) {
	for _, kind := range []string{"read", "write", "sync", "close", "stage-close", "link", "unlink", "post-link-sync", "final-close"} {
		t.Run(kind, func(t *testing.T) {
			s := recoveryTestSpec(t)
			root := recoveryTestRoot(t)
			input := recoveryTestStream(t, s)
			ops := recoveryDefaultIO()
			fault := errors.New("injected recovery fault")
			linked := false
			fired := false
			originalLink := ops.link
			ops.link = func(a int, b string, c int, d string, e int) error {
				if kind == "link" {
					fired = true
					return fault
				}
				err := originalLink(a, b, c, d, e)
				linked = err == nil
				return err
			}
			originalUnlink := ops.unlink
			ops.unlink = func(a int, b string, c int) error {
				if kind == "unlink" {
					fired = true
					return fault
				}
				return originalUnlink(a, b, c)
			}
			ops.read = func(f *os.File, p []byte) (int, error) {
				if kind == "read" {
					fired = true
					return 0, fault
				}
				return f.Read(p)
			}
			ops.write = func(f *os.File, p []byte) (int, error) {
				if kind == "write" {
					fired = true
					return 0, fault
				}
				return f.Write(p)
			}
			ops.sync = func(f *os.File) error {
				if kind == "sync" || kind == "post-link-sync" && linked {
					fired = true
					return fault
				}
				return f.Sync()
			}
			ops.close = func(f *os.File) error {
				e := f.Close()
				if !fired && (kind == "close" || kind == "stage-close" && f.Name() == "recovery-write" && input.closes == 1 || kind == "final-close" && linked && f.Name() == "recovery-directory") {
					fired = true
					return errors.Join(e, fault)
				}
				return e
			}
			r, err := retainRecoveryIO(context.Background(), root, s, input, ops)
			if err == nil || !fired || input.closes != 1 {
				t.Fatalf("%+v %v fired %v", r, err, fired)
			}
			if linked {
				if r.Disposition != "publication_unknown" || !errors.Is(err, ErrRecoveryPublication) {
					t.Fatalf("lost publication uncertainty: %+v %v", r, err)
				}
				if _, err := os.Stat(filepath.Join(r.Directory, "ready.json")); err != nil {
					t.Fatal("rolled back published evidence", err)
				}
			} else if r.Disposition != "partial" || errors.Is(err, ErrRecoveryPublication) {
				t.Fatalf("prepublication %+v %v", r, err)
			}
		})
	}
}

func TestRecoveryRootEntryBound(t *testing.T) {
	root := recoveryTestRoot(t)
	s := recoveryTestSpec(t)
	for i := 0; i < 128; i++ {
		if err := os.Mkdir(filepath.Join(root, strings.Repeat("x", i+1)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	input := recoveryTestStream(t, s)
	r, err := Retain(context.Background(), root, s, input)
	if err == nil || !reflect.DeepEqual(r, RecoveryReceipt{}) || input.reads != 0 || input.closes != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	// Existing names are refused even when the bounded root is already full.
	name := filepath.Join(root, "collect-"+s.Collection.CaptureID)
	if err := unix.Mkfifo(name, 0600); err != nil {
		t.Fatal(err)
	}
	input = recoveryTestStream(t, s)
	_, err = Retain(context.Background(), root, s, input)
	if !errors.Is(err, ErrRecoveryExists) || input.reads != 0 || input.closes != 1 {
		t.Fatal(err)
	}
}
