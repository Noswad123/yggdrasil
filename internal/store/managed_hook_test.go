//go:build linux || darwin

package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/hookbridge"
)

func managedHookFixture(t *testing.T, original bool) (*Manager, string, string) {
	t.Helper()
	m, base, exe := hookSetup(t)
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	if original {
		p, _, _ := m.hookPaths()
		writeTest(t, p, "#!/bin/sh\ncat > \"$ORIGINAL_LOG\"\nexit 23\n")
		if err := os.Chmod(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.InstallHooks(exe, false); err != nil {
		t.Fatal(err)
	}
	return m, base, exe
}

func managedHookSession(t *testing.T) *AttachmentSession {
	t.Helper()
	s := NewAttachmentSession(context.Background())
	t.Cleanup(s.Close)
	return s
}

func managedHookInspect(t *testing.T, s *AttachmentSession, m *Manager) ManagedHookBinding {
	t.Helper()
	b, err := s.InspectManagedHook(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func managedHookManifest(t *testing.T, m *Manager, change func(*hookManifest)) {
	t.Helper()
	p, meta, _ := m.hookPaths()
	var h hookManifest
	if err := json.Unmarshal([]byte(readTest(t, meta)), &h); err != nil {
		t.Fatal(err)
	}
	change(&h)
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTest(t, meta, string(b)+"\n")
	writeTest(t, p, string(m.hookScript(h)))
}

func TestManagedHookV1GoldenAndNoUpgrade(t *testing.T) {
	m, base, exe := managedHookFixture(t, true)
	managedHookManifest(t, m, func(h *hookManifest) { h.Version = 1 })
	p, _, backup := m.hookPaths()
	want := "#!/bin/sh\n# yggdrasil managed post-checkout v1; do not edit\nstatus=0\n" +
		"if [ -f " + shellQuote(backup) + " ] && [ ! -L " + shellQuote(backup) + " ] && [ -x " + shellQuote(backup) + " ]; then\n  " + shellQuote(backup) + " \"$@\"\n  status=$?\nelse\n  printf '%s\\n' 'yggdrasil: original hook is missing or unsafe; inspect manually' >&2\nfi\n" +
		"if [ \"${3-}\" = 1 ]; then\n  if [ -f " + shellQuote(exe) + " ] && [ -x " + shellQuote(exe) + " ]; then\n    " + shellQuote(exe) + " --data-root " + shellQuote(m.dataRoot) + " hook-post-checkout --common-dir " + shellQuote(m.common) + " \"$@\"\n    if [ $? -ne 0 ]; then\n      printf '%s\\n' 'yggdrasil: post-checkout attach failed' >&2\n    fi\n  else\n    printf '%s\\n' 'yggdrasil: pinned hook executable is missing or not executable' >&2\n  fi\nfi\nexit \"$status\"\n"
	if readTest(t, p) != want {
		t.Fatal("V1 script bytes changed")
	}
	before := hookTree(t, base)
	if status, err := m.InstallHooks(exe, false); err != nil || status.State != "installed" {
		t.Fatalf("V1 reinstall: %+v %v", status, err)
	}
	if !reflect.DeepEqual(before, hookTree(t, base)) {
		t.Fatal("V1 implicitly upgraded")
	}
	s := managedHookSession(t)
	b := managedHookInspect(t, s, m)
	if b.Version != 1 || !b.Present || s.AllowManagedHook(m.worktree, m.dataRoot, b) == nil {
		t.Fatal("V1 was not inspectable and refused")
	}
	t.Setenv("HOOK_LOG", filepath.Join(base, "v1-handler-log"))
	t.Setenv("ORIGINAL_LOG", filepath.Join(base, "v1-original-log"))
	t.Setenv(hookbridge.EnvKey, "")
	cmd := exec.Command("/bin/sh", p, "old", "new", "1")
	cmd.Stdin = strings.NewReader("V1 stdin")
	var exit *exec.ExitError
	if out, err := cmd.CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("V1 original exit changed: %v %s", err, out)
	}
	if readTest(t, filepath.Join(base, "v1-original-log")) != "V1 stdin" || !strings.Contains(readTest(t, filepath.Join(base, "v1-handler-log")), "\nhook-post-checkout\n") {
		t.Fatal("V1 stdin or route changed")
	}
	original := readTest(t, backup)
	if _, err := m.UninstallHooks(false); err != nil {
		t.Fatal(err)
	}
	if readTest(t, p) != original {
		t.Fatal("V1 original not restored")
	}
	if st, err := os.Stat(p); err != nil || st.Mode() != 0755 {
		t.Fatal("V1 original mode not restored")
	}
	// An explicit uninstall/reinstall, never an idempotent install or read,
	// publishes the new wrapper while preserving the same ordinary hook.
	if status, err := m.InstallHooks(exe, false); err != nil || status.State != "installed" || !status.Original {
		t.Fatalf("explicit V2 reinstall: %+v %v", status, err)
	}
	fresh := managedHookSession(t)
	b = managedHookInspect(t, fresh, m)
	if b.Version != 2 || fresh.AllowManagedHook(m.worktree, m.dataRoot, b) != nil || readTest(t, backup) != original {
		t.Fatal("explicit reinstall did not qualify V2 or preserve original")
	}
}

func TestManagedHookBindingParentReplacement(t *testing.T) {
	for _, kind := range []string{"symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			m, base, _ := managedHookFixture(t, true)
			s := managedHookSession(t)
			b := managedHookInspect(t, s, m)
			if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err != nil {
				t.Fatal(err)
			}
			c, err := s.Capture(m.worktree, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			hooks := filepath.Join(m.common, "hooks")
			old := filepath.Join(base, "previous-hooks")
			if err := os.Rename(hooks, old); err != nil {
				t.Fatal(err)
			}
			if kind == "symlink" {
				if err := os.Symlink(old, hooks); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(hooks, 0755); err != nil {
					t.Fatal(err)
				}
				// Move the exact leaf inodes into the foreign parent: their hashes,
				// modes and identities alone must not conceal the parent change.
				for _, name := range []string{"post-checkout", ".ygg-post-checkout.json", "post-checkout.ygg-original"} {
					if err := os.Rename(filepath.Join(old, name), filepath.Join(hooks, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := s.Validate(m.worktree, m.dataRoot, c); err == nil {
				t.Fatal("changed managed hooks parent was accepted")
			}
		})
	}
}

func TestManagedHookV2PresenceRouteAndOriginalStdin(t *testing.T) {
	for _, value := range []string{"absent", "", "untrusted ' $(exit 99)\ncontext"} {
		t.Run(value, func(t *testing.T) {
			m, base, _ := managedHookFixture(t, true)
			p, _, _ := m.hookPaths()
			if !strings.Contains(readTest(t, p), "# yggdrasil managed post-checkout v2;") || !strings.Contains(readTest(t, p), "${"+hookbridge.EnvKey+"+x}") {
				t.Fatal("not a V2 presence-based wrapper")
			}
			log, original := filepath.Join(base, "bridge-log"), filepath.Join(base, "original-log")
			t.Setenv("HOOK_LOG", log)
			t.Setenv("ORIGINAL_LOG", original)
			cmd := exec.Command("/bin/sh", p, "old hash", "new' hash", "1", "extra")
			cmd.Dir, cmd.Stdin = m.worktree, strings.NewReader("original stdin\n")
			cmd.Env = hookbridge.Scrub(os.Environ())
			if value != "absent" {
				cmd.Env = append(cmd.Env, hookbridge.EnvKey+"="+value)
			}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 23 {
				t.Fatalf("original exit lost: %v %s", err, out)
			}
			if readTest(t, original) != "original stdin\n" {
				t.Fatal("original stdin changed")
			}
			route := "hook-post-checkout\n"
			if value != "absent" {
				route = "hook-bridge\ndefer\n"
			}
			want := "--data-root\n" + m.dataRoot + "\n" + route + "--common-dir\n" + m.common + "\nold hash\nnew' hash\n1\nextra\n"
			if readTest(t, log) != want {
				t.Fatal("incorrect pinned literal argv or fallback")
			}
		})
	}
}

func TestManagedHookBindingReadOnlyAndSessionScope(t *testing.T) {
	m, base, _ := managedHookFixture(t, true)
	writeTest(t, m.source("local/secret"), "private value never in binding")
	requireTrack(t, m, "local/secret")
	target := filepath.Join(base, "target")
	gitTest(t, m.worktree, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "--detach", target)
	before := hookTree(t, base)
	s := managedHookSession(t)
	b := managedHookInspect(t, s, m)
	if !b.Present || b.Version != 2 || b.ScriptIdentity == "" || b.OriginalIdentity == "" {
		t.Fatal("incomplete binding")
	}
	encoded, err := json.Marshal(b)
	if err != nil || strings.Contains(string(encoded), "private value") || strings.Contains(string(encoded), "cat >") {
		t.Fatal("binding leaked contents")
	}
	if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err != nil {
		t.Fatal(err)
	}
	c, err := s.Capture(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Validate(target, m.dataRoot, c); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, hookTree(t, base)) {
		t.Fatal("inspection/allow/capture/validate wrote files")
	}
	if _, err = CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
		t.Fatal("approval escaped session")
	}
	// This management lock belongs to the coordinator, not the attachment guard.
	writeTest(t, filepath.Join(m.common, ".ygg-post-checkout.lock"), "held by parent")
	r, err := s.Attach(target, m.dataRoot, c)
	if err != nil || r.Outcome != "succeeded" || r.LinksCreated != 1 || !r.ReleaseHealthy {
		t.Fatalf("qualified attachment: %+v %v", r, err)
	}
}

func TestManagedHookBindingAbsentAndUnapproved(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "initialized"}[initialized], func(t *testing.T) {
			m, base := setup(t)
			s := managedHookSession(t)
			p, meta, _ := m.hookPaths()
			writeTest(t, p, "custom arbitrary hook, not classified")
			before := hookTree(t, base)
			if b := managedHookInspect(t, s, m); b != (ManagedHookBinding{}) {
				t.Fatal("ordinary hook classified")
			}
			if !reflect.DeepEqual(before, hookTree(t, base)) {
				t.Fatal("absent inspection wrote files")
			}
			if initialized {
				requireInit(t, m)
			}
			writeTest(t, meta, "marker")
			if _, err := s.Capture(m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatal("unapproved marker accepted")
			}
		})
	}
}

func TestManagedHookBindingTampering(t *testing.T) {
	for _, kind := range []string{"script", "manifest", "backup", "script-inode", "manifest-inode", "backup-inode", "script-mode", "manifest-mode", "backup-mode", "script-link", "manifest-link", "backup-link", "script-symlink", "missing-script", "missing-manifest", "missing-backup", "oversize-script", "oversize-manifest", "oversize-backup", "common", "data", "store", "version", "exe-relative", "exe-mode", "unknown-field", "duplicate-field", "case-field", "missing-field"} {
		t.Run(kind, func(t *testing.T) {
			m, base, exe := managedHookFixture(t, true)
			s := managedHookSession(t)
			b := managedHookInspect(t, s, m)
			if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err != nil {
				t.Fatal(err)
			}
			c, err := s.Capture(m.worktree, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			p, meta, backup := m.hookPaths()
			path := p
			if strings.Contains(kind, "manifest") || strings.Contains(kind, "field") {
				path = meta
			} else if strings.Contains(kind, "backup") {
				path = backup
			}
			switch {
			case strings.HasSuffix(kind, "-inode"):
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				// Keep the old inode alive so replacement cannot reuse its number.
				if err = os.Rename(path, filepath.Join(base, "old-inode")); err != nil {
					t.Fatal(err)
				}
				writeTest(t, path, readTest(t, filepath.Join(base, "old-inode")))
				if err = os.Chmod(path, st.Mode()); err != nil {
					t.Fatal(err)
				}
			case strings.HasSuffix(kind, "-link"):
				if err := os.Link(path, filepath.Join(base, "extra-link")); err != nil {
					t.Fatal(err)
				}
			case kind == "script-symlink":
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(backup, p); err != nil {
					t.Fatal(err)
				}
			case strings.HasPrefix(kind, "missing-"):
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case strings.HasPrefix(kind, "oversize-"):
				writeTest(t, path, strings.Repeat("x", guardConfigBytes+1))
			case strings.HasSuffix(kind, "-mode"):
				if kind == "exe-mode" {
					path = exe
				}
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case strings.HasSuffix(kind, "field"):
				text := readTest(t, meta)
				switch kind {
				case "unknown-field":
					text = strings.Replace(text, "{", "{\"Unknown\":1,", 1)
				case "duplicate-field":
					text = strings.Replace(text, "{", "{\"Version\":2,", 1)
				case "case-field":
					text = strings.Replace(text, "\"Version\"", "\"version\"", 1)
				case "missing-field":
					var fields map[string]json.RawMessage
					if err := json.Unmarshal([]byte(text), &fields); err != nil {
						t.Fatal(err)
					}
					delete(fields, "OriginalMode")
					data, err := json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					text = string(data)
				}
				writeTest(t, meta, text)
			case kind == "common" || kind == "data" || kind == "store" || kind == "version" || kind == "exe-relative":
				managedHookManifest(t, m, func(h *hookManifest) {
					switch kind {
					case "common":
						h.Common += "-other"
					case "data":
						h.DataRoot += "-other"
					case "store":
						h.Store += "-other"
					case "version":
						h.Version = 99
					case "exe-relative":
						h.Executable = "relative"
					}
				})
			default:
				writeTest(t, path, "tampered")
			}
			before := hookTree(t, base)
			if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err == nil {
				t.Fatal("stale binding reapproved")
			}
			if err := s.Validate(m.worktree, m.dataRoot, c); err == nil {
				t.Fatal("changed binding validated")
			}
			if !reflect.DeepEqual(before, hookTree(t, base)) {
				t.Fatal("refusal changed files")
			}
		})
	}
}

func TestManagedHookBridgeStdinClosedAndNoFallback(t *testing.T) {
	m, base, exe := managedHookFixture(t, true)
	p, _, backup := m.hookPaths()
	// Leave bytes for a subprocess after the original consumes its first line.
	writeTest(t, backup, "#!/bin/sh\nIFS= read -r line\nprintf '%s' \"$line\" > \"$ORIGINAL_LOG\"\nexit 23\n")
	managedHookManifest(t, m, func(h *hookManifest) { h.OriginalHash = hookHash([]byte(readTest(t, backup))) })
	writeTest(t, exe, "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$HOOK_LOG\"\ncat > \"$BRIDGE_STDIN\"\nexit 19\n")
	t.Setenv("HOOK_LOG", filepath.Join(base, "bridge-argv"))
	t.Setenv("ORIGINAL_LOG", filepath.Join(base, "original-line"))
	t.Setenv("BRIDGE_STDIN", filepath.Join(base, "bridge-stdin"))
	t.Setenv(hookbridge.EnvKey, "")
	cmd := exec.Command("/bin/sh", p, "a", "b", "1")
	cmd.Stdin = strings.NewReader("first line\nremaining stdin\n")
	var exit *exec.ExitError
	if out, err := cmd.CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("original status lost: %v %s", err, out)
	}
	if readTest(t, filepath.Join(base, "original-line")) != "first line" || readTest(t, filepath.Join(base, "bridge-stdin")) != "" {
		t.Fatal("original or bridge stdin incorrect")
	}
	argv := readTest(t, filepath.Join(base, "bridge-argv"))
	if strings.Count(argv, "hook-bridge\ndefer\n") != 1 || strings.Contains(argv, "hook-post-checkout") {
		t.Fatal("controlled failure fell back to legacy")
	}
}

func TestManagedHookOriginalModesAndRouteScope(t *testing.T) {
	for _, mode := range []os.FileMode{0700, 0755, 0644} {
		t.Run(mode.String(), func(t *testing.T) {
			m, base, _ := managedHookFixture(t, true)
			_, _, backup := m.hookPaths()
			if err := os.Chmod(backup, mode); err != nil {
				t.Fatal(err)
			}
			managedHookManifest(t, m, func(h *hookManifest) { h.OriginalMode = mode })
			s := managedHookSession(t)
			b := managedHookInspect(t, s, m)
			if b.OriginalMode != uint32(mode) || s.AllowManagedHook(m.worktree, m.dataRoot, b) != nil {
				t.Fatal("safe original mode refused")
			}
			if _, err := s.InspectManagedHook(m.worktree, filepath.Join(base, "another-data-root")); err == nil {
				t.Fatal("different selected data route accepted")
			}
			other, _ := setup(t)
			if err := s.AllowManagedHook(other.worktree, other.dataRoot, b); err == nil {
				t.Fatal("binding authorized a different repository")
			}
		})
	}
}

func TestManagedHookUnknownVersionPreserved(t *testing.T) {
	m, base, exe := managedHookFixture(t, false)
	managedHookManifest(t, m, func(h *hookManifest) { h.Version = 3 })
	before := hookTree(t, base)
	if _, err := m.HooksStatus(); err == nil {
		t.Fatal("unknown version status accepted")
	}
	if _, err := m.InstallHooks(exe, false); err == nil {
		t.Fatal("unknown version installed")
	}
	if _, err := m.UninstallHooks(false); err == nil {
		t.Fatal("unknown version uninstalled")
	}
	if !reflect.DeepEqual(before, hookTree(t, base)) {
		t.Fatal("unknown version changed")
	}
}

func TestManagedHookBindingNoRefreshAndAttachFence(t *testing.T) {
	m, base, _ := managedHookFixture(t, false)
	target := filepath.Join(base, "target")
	gitTest(t, m.worktree, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "--detach", target)
	s := managedHookSession(t)
	b := managedHookInspect(t, s, m)
	if b.OriginalIdentity != "" || b.OriginalDigest != "" || b.OriginalMode != 0 {
		t.Fatal("invented original metadata")
	}
	if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err != nil {
		t.Fatal(err)
	}
	c, err := s.Capture(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	p, _, _ := m.hookPaths()
	if err := os.Rename(p, filepath.Join(base, "previous-script")); err != nil {
		t.Fatal(err)
	}
	writeTest(t, p, readTest(t, filepath.Join(base, "previous-script")))
	if err := os.Chmod(p, 0755); err != nil {
		t.Fatal(err)
	}
	newBinding := managedHookInspect(t, s, m)
	if newBinding == b || newBinding.ScriptDigest != b.ScriptDigest {
		t.Fatal("same-byte replacement did not change identity")
	}
	if err := s.AllowManagedHook(m.worktree, m.dataRoot, newBinding); !errors.Is(err, ErrAttachmentConsentChanged) {
		t.Fatal("approval silently refreshed")
	}
	before := hookTree(t, base)
	if _, err := s.Attach(target, m.dataRoot, c); !errors.Is(err, ErrAttachmentConsentChanged) {
		t.Fatalf("stale binding attached: %v", err)
	}
	if !reflect.DeepEqual(before, hookTree(t, base)) {
		t.Fatal("stale attachment wrote files")
	}
}

func TestManagedHookBindingRecheckedAtMutationFence(t *testing.T) {
	m, base, _ := managedHookFixture(t, false)
	writeTest(t, m.source("secret"), "fixture value")
	requireTrack(t, m, "secret")
	target := filepath.Join(base, "target")
	gitTest(t, m.worktree, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "--detach", target)
	s := managedHookSession(t)
	b := managedHookInspect(t, s, m)
	if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err != nil {
		t.Fatal(err)
	}
	c, err := s.Capture(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	s.beforeMutation = func(string) {
		if !called {
			called = true
			p, _, _ := m.hookPaths()
			writeTest(t, p, "changed after attachment planning")
		}
	}
	result, err := s.Attach(target, m.dataRoot, c)
	if !called || err == nil || result.Changed {
		t.Fatalf("mutation fence failed: called=%v result=%+v err=%v", called, result, err)
	}
	if _, err := os.Lstat(filepath.Join(target, "secret")); !os.IsNotExist(err) {
		t.Fatal("late hook change allowed attachment")
	}
	if _, err := os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
		t.Fatal("private lease left behind")
	}
}

func TestManagedHookMarkersUnderPrivateLeaseWithoutGit(t *testing.T) {
	m, base, _ := managedHookFixture(t, true)
	s := managedHookSession(t)
	b := managedHookInspect(t, s, m)
	if err := s.AllowManagedHook(m.worktree, m.dataRoot, b); err != nil {
		t.Fatal(err)
	}
	c, err := s.Capture(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := s.budget.acquire(m, c)
	if lease != nil {
		defer func() {
			if err := lease.release(); err != nil {
				t.Error(err)
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(base, "no-executables"))
	if err := s.budget.markers(m); err != nil {
		t.Fatalf("lease-time metadata recheck required a subprocess: %v", err)
	}
}
