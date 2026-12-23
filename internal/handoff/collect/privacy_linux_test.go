package collect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivacyRecoveryFaults(t *testing.T) {
	for _, kind := range []string{"root", "child", "file", "metadata", "rehash", "before-link", "after-link", "missing-seam"} {
		t.Run(kind, func(t *testing.T) {
			spec := recoveryTestSpec(t)
			root := recoveryTestRoot(t)
			input := recoveryTestStream(t, spec)
			ops := recoveryDefaultIO()
			rootInfo, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			fault := errors.New("privacy proof refused")
			fired, late, linked := false, false, false
			writes := 0
			ops.privacy = func(f *os.File) error {
				info, err := f.Stat()
				if err != nil {
					return err
				}
				isRoot := os.SameFile(rootInfo, info)
				deny := kind == "root" && isRoot || kind == "child" && !isRoot && info.IsDir() || kind == "file" && !info.IsDir() || late && !info.IsDir() && (kind == "rehash" || kind == "before-link" || kind == "after-link")
				if deny {
					fired = true
					return fault
				}
				if kind == "metadata" && !info.IsDir() {
					fired = true
					return f.Chmod(0640)
				}
				return recoveryPrivacy(f)
			}
			if kind == "missing-seam" {
				ops.privacy = nil
				fired = true
			}
			ops.write = func(f *os.File, b []byte) (int, error) { writes++; return f.Write(b) }
			ops.checkpoint = func(point string) error {
				if kind == "before-link" && point == "before-link" {
					late = true
				}
				return nil
			}
			ops.read = func(f *os.File, b []byte) (int, error) {
				n, err := f.Read(b)
				if kind == "rehash" {
					late = true
				}
				return n, err
			}
			link := ops.link
			ops.link = func(a int, b string, c int, d string, e int) error {
				err := link(a, b, c, d, e)
				linked = err == nil
				if kind == "after-link" {
					late = true
				}
				return err
			}
			r, err := retainRecoveryIO(context.Background(), root, spec, input, ops)
			if !errors.Is(err, ErrRecovery) || !fired || input.closes != 1 {
				t.Fatalf("%+v err=%v fired=%v closes=%d", r, err, fired, input.closes)
			}
			if kind == "root" || kind == "missing-seam" {
				entries, e := os.ReadDir(root)
				if e != nil || len(entries) != 0 || input.reads != 0 || writes != 0 {
					t.Fatal("root denial created namespace or consumed input", e)
				}
			}
			if kind == "child" || kind == "file" || kind == "metadata" {
				if writes != 0 || input.reads != 0 {
					t.Fatal("bytes written before descendant proof")
				}
			}
			if linked != (kind == "after-link") {
				t.Fatal("wrong publication state", linked)
			}
			if linked {
				if !errors.Is(err, ErrRecoveryPublication) || r.Disposition != "publication_unknown" {
					t.Fatal("lost publication uncertainty")
				}
			} else if r.Directory != "" {
				if _, e := os.Lstat(filepath.Join(r.Directory, "ready.json")); !os.IsNotExist(e) {
					t.Fatal("published without privacy proof")
				}
			}
		})
	}
}

func TestPrivacyFilesecRefusalBeforeRecoveryIO(t *testing.T) {
	for _, kind := range []string{"nil", "stat-error", "metadata-error", "false-success-realloc", "mode-error", "mode-untouched", "mode-negative", "mode-zero", "acl-error", "acl-negative", "acl-untouched", "nonempty", "flags", "missing-mask", "fallback-error"} {
		t.Run(kind, func(t *testing.T) {
			root := recoveryTestRoot(t)
			spec := recoveryTestSpec(t)
			input := recoveryTestStream(t, spec)
			var calls []string
			model := privacyFilesecTestOps(t, kind, &calls)
			ops := recoveryDefaultIO()
			ops.privacy = func(*os.File) error { return privacyDarwinFilesec(model) }
			writes, reads := 0, 0
			ops.write = func(f *os.File, b []byte) (int, error) { writes++; return f.Write(b) }
			ops.read = func(f *os.File, b []byte) (int, error) { reads++; return f.Read(b) }
			r, err := retainRecoveryIO(context.Background(), root, spec, input, ops)
			if !errors.Is(err, ErrRecovery) || !errors.Is(err, ErrRecoveryPrivacy) || r != (RecoveryReceipt{}) || input.closes != 1 || input.reads != 0 || reads != 0 || writes != 0 || len(calls) == 0 {
				t.Fatalf("privacy refusal: %+v %v input=%+v calls=%v reads=%d writes=%d", r, err, input, calls, reads, writes)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("privacy refusal created namespace: %v %v", entries, err)
			}
		})
	}
}
