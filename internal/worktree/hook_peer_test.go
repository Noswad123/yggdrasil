//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/hookbridge"
)

func hookPeerContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func hookPeerDir(t *testing.T) string {
	t.Helper()
	dir, err := CanonicalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func hookPeerCleanEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") || strings.EqualFold(key, hookbridge.EnvKey) {
			// Setenv registers restoration of even inherited case variants.
			t.Setenv(key, value)
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func hookPeerJSON(t *testing.T) string {
	t.Helper()
	data, err := json.Marshal(hookbridge.Capabilities())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHookPeerSnapshotRejectsUnsafeExecutables(t *testing.T) {
	for _, kind := range []string{"symlink", "nonexecutable", "directory", "oversize", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			dir := hookPeerDir(t)
			path := filepath.Join(dir, "peer")
			ctx := hookPeerContext(t)
			switch kind {
			case "symlink":
				target := filepath.Join(dir, "target")
				createWrite(t, target, "#!/bin/sh\nexit 0\n", 0700)
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "nonexecutable":
				createWrite(t, path, "#!/bin/sh\nexit 0\n", 0600)
			case "oversize":
				createWrite(t, path, "", 0700)
				// Only a sparse owned fixture, never a bulk executable copy.
				if err := os.Truncate(path, (64<<20)+1); err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				createWrite(t, path, "#!/bin/sh\nexit 0\n", 0700)
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			got, err := snapshotHookExecutable(ctx, path)
			if !errors.Is(err, ErrAttachmentUnavailable) || got != (hookExecutable{}) {
				t.Fatalf("unsafe snapshot = %+v, %v", got, err)
			}
		})
	}
}

func TestHookPeerSnapshotDetectsContentAndIdentityChanges(t *testing.T) {
	for _, kind := range []string{"same-inode-restored-mtime", "same-bytes-new-inode"} {
		t.Run(kind, func(t *testing.T) {
			dir := hookPeerDir(t)
			path := filepath.Join(dir, "peer")
			body := "#!/bin/sh\nexit 0\n"
			createWrite(t, path, body, 0700)
			ctx := hookPeerContext(t)
			before, err := snapshotHookExecutable(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(body))
			if before.Path != path || before.Identity == "" || before.Digest != hex.EncodeToString(sum[:]) || before.Size != int64(len(body)) || before.Mode.Perm() != 0700 {
				t.Fatalf("incomplete initial snapshot: %+v", before)
			}
			mtime := time.Unix(0, before.Mtime)
			if kind == "same-inode-restored-mtime" {
				createWrite(t, path, "#!/bin/sh\nexit 1\n", 0700)
			} else {
				// Keep the original inode alive so replacement cannot reuse it.
				if err := os.Rename(path, path+".held"); err != nil {
					t.Fatal(err)
				}
				replacement := filepath.Join(dir, "replacement")
				createWrite(t, replacement, body, 0700)
				if err := os.Rename(replacement, path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			after, err := snapshotHookExecutable(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if before == after || before.Size != after.Size || before.Mode != after.Mode || before.Mtime != after.Mtime {
				t.Fatalf("change not isolated from size/mode/mtime: before=%+v after=%+v", before, after)
			}
			if kind == "same-inode-restored-mtime" {
				if before.Identity != after.Identity || before.Digest == after.Digest {
					t.Fatal("same inode content change escaped digest comparison")
				}
			} else if before.Identity == after.Identity || before.Digest != after.Digest {
				t.Fatal("same byte replacement escaped identity comparison")
			}
		})
	}
}

func TestHookPeerQualificationCapabilities(t *testing.T) {
	hookPeerCleanEnvironment(t)
	good := hookPeerJSON(t)
	printGood := "printf '%s\\n' " + createQuote(good) + "\n"
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"closed-stdin", "[ \"$#\" -eq 3 ] && [ \"$1\" = hook-bridge ] && [ \"$2\" = capabilities ] && [ \"$3\" = --json ] || exit 90\nif IFS= read -r line; then exit 91; fi\n" + printGood, true},
		{"unknown", "printf '%s' " + createQuote(strings.TrimSuffix(good, "}")+`,"unknown":true}`), false},
		{"duplicate", "printf '%s' " + createQuote(strings.TrimSuffix(good, "}")+`,"version":1}`), false},
		{"case-alias", "printf '%s' " + createQuote(strings.Replace(good, `"version"`, `"Version"`, 1)), false},
		{"null", "printf '%s' null", false},
		{"null-field", "printf '%s' " + createQuote(strings.Replace(good, `"version":1`, `"version":null`, 1)), false},
		{"wrong-version", "printf '%s' " + createQuote(strings.Replace(good, `"version":1`, `"version":2`, 1)), false},
		{"wrong-mode", "printf '%s' " + createQuote(strings.Replace(good, `"defer"`, `"attach"`, 1)), false},
		{"wrong-env", "printf '%s' " + createQuote(strings.Replace(good, hookbridge.EnvKey, "OTHER_ENV", 1)), false},
		{"trailing", "printf '%s' " + createQuote(good+" {}"), false},
		{"old-peer", "printf '%s\\n' 'old ygg: unknown hook-bridge command'", false},
		{"nonzero", printGood + "exit 23\n", false},
		// Finite builtin-only output exceeds 8192 bytes without leaving children.
		{"stdout-overflow", "i=0; while [ \"$i\" -lt 600 ]; do printf '0123456789abcdef'; i=$((i+1)); done\n", false},
		{"stderr-overflow", "i=0; while [ \"$i\" -lt 600 ]; do printf '0123456789abcdef' >&2; i=$((i+1)); done\n" + printGood, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := hookPeerDir(t)
			path := filepath.Join(dir, "peer ' script")
			createWrite(t, path, "#!/bin/sh\n"+tc.body+"\n", 0700)
			start := time.Now()
			got, err := qualifyHookExecutable(hookPeerContext(t), path, dir)
			if tc.want {
				before, snapshotErr := snapshotHookExecutable(hookPeerContext(t), path)
				if err != nil || snapshotErr != nil || got != before {
					t.Fatalf("capable peer: got=%+v err=%v snapshotErr=%v", got, err, snapshotErr)
				}
			} else if !errors.Is(err, ErrAttachmentUnavailable) || got != (hookExecutable{}) {
				t.Fatalf("invalid peer admitted: %+v, %v", got, err)
			}
			if time.Since(start) > 4*time.Second {
				t.Fatal("capability query did not finish within its bounded deadline")
			}
		})
	}
}

func TestHookPeerQualificationParentCancellation(t *testing.T) {
	hookPeerCleanEnvironment(t)
	dir := hookPeerDir(t)
	path := filepath.Join(dir, "peer")
	// exec makes sleep the direct child killed and reaped by CommandContext.
	createWrite(t, path, "#!/bin/sh\nexec sleep 30\n", 0700)
	ctx, cancel := context.WithTimeout(hookPeerContext(t), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	got, err := qualifyHookExecutable(ctx, path, dir)
	if !errors.Is(err, ErrAttachmentUnavailable) || got != (hookExecutable{}) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("parent cancellation: %+v, %v, ctx=%v", got, err, ctx.Err())
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("parent cancellation waited for peer timeout")
	}
}

func TestHookPeerQualificationRejectsReplacementDuringQuery(t *testing.T) {
	hookPeerCleanEnvironment(t)
	dir := hookPeerDir(t)
	path := filepath.Join(dir, "peer")
	replacement := filepath.Join(dir, "replacement")
	held := filepath.Join(dir, "original.held")
	body := "#!/bin/sh\nset -eu\nif [ -f " + createQuote(replacement) + " ]; then\nmv " + createQuote(path) + " " + createQuote(held) + "\nmv " + createQuote(replacement) + " " + createQuote(path) + "\nfi\nprintf '%s\\n' " + createQuote(hookPeerJSON(t)) + "\n"
	createWrite(t, path, body, 0700)
	createWrite(t, replacement, body, 0700)
	before, err := snapshotHookExecutable(hookPeerContext(t), path)
	if err != nil {
		t.Fatal(err)
	}
	mtime := time.Unix(0, before.Mtime)
	if err := os.Chtimes(replacement, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	got, err := qualifyHookExecutable(hookPeerContext(t), path, dir)
	if !errors.Is(err, ErrAttachmentUnavailable) || got != (hookExecutable{}) {
		t.Fatalf("peer replaced during query admitted: %+v, %v", got, err)
	}
	after, err := snapshotHookExecutable(hookPeerContext(t), path)
	if err != nil || before.Identity == after.Identity || before.Digest != after.Digest || before.Mtime != after.Mtime {
		t.Fatalf("replacement did not isolate identity: before=%+v after=%+v err=%v", before, after, err)
	}
	if string(attachmentRead(t, held)) != body {
		t.Fatal("original executable was not held through replacement")
	}
	// The complete replacement is independently capable once the swap is done.
	if _, err := qualifyHookExecutable(hookPeerContext(t), path, dir); err != nil {
		t.Fatalf("replacement is not a capable peer: %v", err)
	}
}

func TestHookPeerInheritedControlledEnvironmentRefused(t *testing.T) {
	hookPeerCleanEnvironment(t)
	for _, key := range []string{hookbridge.EnvKey, strings.ToLower(hookbridge.EnvKey), "YgGdRaSiL_LiFeCyClE_AtTaChMeNt_V1", "GIT_CONFIG_COUNT", "git_dir", "GiT_Work_Tree"} {
		for _, value := range []string{"", "inherited"} {
			t.Run(key+"/"+value, func(t *testing.T) {
				t.Setenv(key, value)
				if env, err := mutationEnvironment(); !errors.Is(err, ErrOperationConflict) || env != nil {
					t.Fatalf("controlled environment admitted: %v, %v", env, err)
				}
				dir := hookPeerDir(t)
				path := filepath.Join(dir, "peer")
				marker := filepath.Join(dir, "called")
				createWrite(t, path, "#!/bin/sh\nprintf called > "+createQuote(marker)+"\nprintf '%s' "+createQuote(hookPeerJSON(t))+"\n", 0700)
				if _, err := qualifyHookExecutable(hookPeerContext(t), path, dir); !errors.Is(err, ErrOperationConflict) {
					t.Fatalf("qualification lost environment refusal: %v", err)
				}
				createAbsent(t, marker)
			})
		}
	}
}

func TestHookPeerRequiresEffectiveDefaultNativeHooks(t *testing.T) {
	hookPeerCleanEnvironment(t)
	for _, kind := range []string{"default", "local", "local-include", "global", "global-include"} {
		t.Run(kind, func(t *testing.T) {
			root, _, storage := checkpointFixture(t)
			fixtureGit(t, root, "config", "--unset-all", "core.hooksPath")
			raw, err := Discover(hookPeerContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			if err := requireDefaultNativeHooks(hookPeerContext(t), raw.Repository); err != nil {
				t.Fatalf("default hooks refused before configuration: %v", err)
			}
			include := filepath.Join(storage, "included config")
			switch kind {
			case "local":
				fixtureGit(t, root, "config", "core.hooksPath", os.DevNull)
			case "local-include":
				createWrite(t, include, "[core]\n\thooksPath = /dev/null\n", 0600)
				fixtureGit(t, root, "config", "include.path", include)
			case "global":
				createWrite(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[core]\n\thooksPath = /dev/null\n", 0600)
			case "global-include":
				createWrite(t, include, "[core]\n\thooksPath = /dev/null\n", 0600)
				// Git's quoted config values accept the JSON escaping used here.
				quoted, err := json.Marshal(include)
				if err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[include]\n\tpath = "+string(quoted)+"\n", 0600)
			}
			err = requireDefaultNativeHooks(hookPeerContext(t), raw.Repository)
			if kind == "default" {
				if err != nil {
					t.Fatalf("default hooks refused: %v", err)
				}
			} else if !errors.Is(err, ErrAttachmentUnavailable) {
				t.Fatalf("effective %s hooksPath admitted: %v", kind, err)
			}
		})
	}
}

func TestHookPeerCaptureBoundsRepeatedWrites(t *testing.T) {
	for _, retain := range []bool{true, false} {
		name := "discard"
		if retain {
			name = "retain"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(hookPeerContext(t))
			defer cancel()
			const limit = 8192
			capture := &peerCapture{limit: limit, cancel: cancel, retain: retain}
			chunk := bytes.Repeat([]byte("x"), 1024)
			for i := 0; i < 8; i++ {
				if n, err := capture.Write(chunk); n != len(chunk) || err != nil {
					t.Fatalf("write = %d, %v", n, err)
				}
			}
			if capture.overflow || ctx.Err() != nil || capture.buffer.Len() != limit {
				t.Fatal("exact-capacity writes overflowed or cancelled")
			}
			for i := 0; i < 100; i++ {
				if n, err := capture.Write(chunk); n != len(chunk) || err != nil {
					t.Fatalf("overflow write = %d, %v", n, err)
				}
			}
			if !capture.overflow || !errors.Is(ctx.Err(), context.Canceled) || capture.buffer.Len() != limit || capture.buffer.Cap() > 2*limit {
				t.Fatalf("unbounded capture: len=%d cap=%d overflow=%v ctx=%v", capture.buffer.Len(), capture.buffer.Cap(), capture.overflow, ctx.Err())
			}
			want := byte(0)
			if retain {
				want = 'x'
			}
			if !bytes.Equal(capture.buffer.Bytes(), bytes.Repeat([]byte{want}, limit)) {
				t.Fatal("capture retained the wrong bounded content")
			}
			if n, err := capture.Write(nil); n != 0 || err != nil {
				t.Fatalf("empty write after cancellation = %d, %v", n, err)
			}
		})
	}
}

func TestHookPeerCaptureOverflowWithinWrite(t *testing.T) {
	for _, limit := range []int{0, 7} {
		ctx, cancel := context.WithCancel(hookPeerContext(t))
		capture := &peerCapture{limit: limit, cancel: cancel, retain: true}
		// A pre-cancelled context must not make overflow cancellation panic.
		cancel()
		data := []byte("bounded-output")
		for i := 0; i < 3; i++ {
			if n, err := capture.Write(data); n != len(data) || err != nil {
				t.Fatalf("limit %d: write = %d, %v", limit, n, err)
			}
		}
		if !capture.overflow || capture.buffer.Len() != limit || !bytes.Equal(capture.buffer.Bytes(), data[:limit]) || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("limit %d: overflow=%v data=%q ctx=%v", limit, capture.overflow, capture.buffer.Bytes(), ctx.Err())
		}
	}
}
