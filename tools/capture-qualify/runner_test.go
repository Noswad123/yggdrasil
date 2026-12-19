package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func runnerTestWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func runnerTestHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func runnerTestManifest(t *testing.T, dir string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	runnerTestWrite(t, filepath.Join(dir, "manifest.json"), data, 0600)
}

// These are inert bytes, never executable fixtures. Only deps.run may consume
// their paths; process tests separately launch the current Go test binary.
func runnerTestBundle(t *testing.T) (string, manifest, binding) {
	t.Helper()
	dir := t.TempDir()
	m := manifest{
		Format: bundleFormat, Baseline: "synthetic-baseline", Compiler: "synthetic-compiler",
		Uncommitted: true, PublicCaptureEnabled: false,
		Tests: []string{"TestFixtureAlpha", "TestFixtureBeta"},
	}
	wantNames := []string{
		"GO_LICENSE.txt", "README.md", "SOURCE.json", "THIRD_PARTY_NOTICES.md",
		"capture-darwin-amd64.test", "capture-darwin-arm64.test",
		"qualify-darwin-amd64", "qualify-darwin-arm64", "qualify-macos",
	}
	if !reflect.DeepEqual(sortedKeys(requiredMembers), wantNames) {
		t.Fatalf("required member contract changed: %v", sortedKeys(requiredMembers))
	}
	bound := binding{tests: append([]string(nil), m.Tests...)}
	for _, name := range wantNames {
		data := []byte("inert synthetic member: " + name + "\n")
		if name == "SOURCE.json" {
			data = []byte(`{"fixture_only":true}`)
		}
		mode := os.FileMode(0600)
		if requiredMembers[name] {
			mode = 0700
		}
		runnerTestWrite(t, filepath.Join(dir, name), data, mode)
		digest := runnerTestHash(data)
		m.Files = append(m.Files, member{Name: name, Size: int64(len(data)), SHA256: digest, Executable: requiredMembers[name]})
		if name == "SOURCE.json" {
			bound.source = digest
			m.SourceDigest = digest
		}
		if name == "capture-darwin-amd64.test" {
			bound.suite = digest
		}
	}
	runnerTestManifest(t, dir, m)
	return dir, m, bound
}

func runnerTestDeps(t *testing.T) dependencies {
	t.Helper()
	return dependencies{
		platform: func(context.Context) (platformInfo, error) {
			return platformInfo{OS: "darwin", Arch: "amd64", ProductVersion: "synthetic", KernelRelease: "synthetic"}, nil
		},
		disk: func(context.Context, string) (diskInfo, error) {
			t.Fatal("unexpected disk probe")
			return diskInfo{}, nil
		},
		run: func(context.Context, string, string, []string) suiteResult {
			t.Fatal("inert fixture must never execute")
			return suiteResult{}
		},
		remove: func(string, os.FileInfo) error {
			t.Fatal("unexpected cleanup")
			return nil
		},
	}
}

func runnerTestNonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("production qualification refuses root; do not bypass EUID guard")
	}
}

func runnerTestCache(t *testing.T) string {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", cache)
	return cache
}

func TestRunnerPreflightDoesNotWrite(t *testing.T) {
	runnerTestNonRoot(t)
	dir, _, bound := runnerTestBundle(t)
	cache := runnerTestCache(t)
	deps := runnerTestDeps(t)
	calls := 0
	wantDisk := diskInfo{Filesystem: "apfs", Mount: "/synthetic", PhysicalDisks: []string{"disk1"}}
	deps.disk = func(_ context.Context, path string) (diskInfo, error) {
		calls++
		if path != cache {
			t.Fatalf("disk ancestor = %q, want %q", path, cache)
		}
		return wantDisk, nil
	}
	got, code := qualify(context.Background(), dir, false, bound, deps)
	if code != 0 || got.Status != "preflight_only_no_tests_run" || got.Cleanup != "not_created" || got.Tests != nil || got.RunID != "" || got.PublicCaptureEnabled || calls != 1 {
		t.Fatalf("unexpected preflight: %+v, code=%d, probes=%d", got, code, calls)
	}
	if got.SourceDigest != bound.source || got.SuiteSHA256 != bound.suite || !reflect.DeepEqual(got.Disk, wantDisk) {
		t.Fatalf("preflight binding/metadata lost: %+v", got)
	}
	entries, err := os.ReadDir(cache)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preflight wrote cache: %v, %v", entries, err)
	}
}

func TestRunnerEarlyGuards(t *testing.T) {
	for _, tc := range []struct{ name, goos, arch string }{
		{"wrong OS", "linux", "amd64"}, {"wrong arch", "darwin", "386"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runnerTestNonRoot(t)
			deps := runnerTestDeps(t)
			deps.platform = func(context.Context) (platformInfo, error) {
				return platformInfo{OS: tc.goos, Arch: tc.arch}, nil
			}
			// Missing bundle and binding would fail differently if reached.
			got, code := qualify(context.Background(), filepath.Join(t.TempDir(), "absent"), true, binding{}, deps)
			if code != 1 || got.Error != "native macOS arm64/amd64 required" || got.Cleanup != "not_created" {
				t.Fatalf("wrong-platform ordering: %+v, %d", got, code)
			}
		})
	}
	t.Run("platform error", func(t *testing.T) {
		deps := runnerTestDeps(t)
		deps.platform = func(context.Context) (platformInfo, error) {
			return platformInfo{}, errors.New("synthetic platform refusal")
		}
		got, code := qualify(context.Background(), "not-a-bundle", true, binding{}, deps)
		if code != 1 || got.Error != "synthetic platform refusal" || got.Cleanup != "not_created" {
			t.Fatalf("platform error lost: %+v, %d", got, code)
		}
	})
	t.Run("root", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("root guard is tested only when actually root")
		}
		got, code := qualify(context.Background(), "not-a-bundle", true, binding{}, runnerTestDeps(t))
		if code != 1 || !strings.Contains(got.Error, "root") || got.Cleanup != "not_created" {
			t.Fatalf("root accepted: %+v, %d", got, code)
		}
	})
}

func TestRunnerBundleValidation(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		dir, want, bound := runnerTestBundle(t)
		got, err := verifyBundle(dir, "amd64", bound)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("valid synthetic bundle refused: %+v, %v", got, err)
		}
	})
	for _, name := range []string{
		"tamper", "missing public boolean", "missing uncommitted boolean", "unknown field", "duplicate key",
		"duplicate member", "unknown member", "missing member field", "symlink", "hardlink", "writable", "not executable",
		"wrong suite binding", "wrong source binding", "wrong source member", "wrong tests", "unsorted tests",
		"duplicate tests", "public gate revoked", "committed", "missing binding", "wrong format", "oversize metadata",
	} {
		t.Run(name, func(t *testing.T) {
			dir, m, bound := runnerTestBundle(t)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "README.md")
			switch name {
			case "tamper":
				runnerTestWrite(t, path, []byte("tampered"), 0600)
			case "missing public boolean":
				delete(fields, "public_capture_enabled")
			case "missing uncommitted boolean":
				delete(fields, "uncommitted")
			case "unknown field":
				fields["unexpected"] = true
			case "duplicate key":
				raw = append([]byte(`{"public_capture_enabled":false,`), raw[1:]...)
			case "duplicate member":
				m.Files[0] = m.Files[1]
			case "unknown member":
				m.Files[0].Name = "unexpected.txt"
			case "missing member field":
				delete(fields["files"].([]any)[0].(map[string]any), "executable")
			case "symlink", "hardlink":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dir, "GO_LICENSE.txt")
				if name == "symlink" {
					err = os.Symlink(target, path)
				} else {
					err = os.Link(target, path)
				}
				if err != nil {
					t.Fatal(err)
				}
			case "writable":
				if err := os.Chmod(path, 0620); err != nil {
					t.Fatal(err)
				}
			case "not executable":
				if err := os.Chmod(filepath.Join(dir, "capture-darwin-amd64.test"), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong suite binding":
				bound.suite = strings.Repeat("0", 64)
			case "wrong source binding":
				bound.source = strings.Repeat("0", 64)
				m.SourceDigest = bound.source
			case "wrong source member":
				data := []byte(`{"fixture_only":"changed"}`)
				runnerTestWrite(t, filepath.Join(dir, "SOURCE.json"), data, 0600)
				for i := range m.Files {
					if m.Files[i].Name == "SOURCE.json" {
						m.Files[i].Size = int64(len(data))
						m.Files[i].SHA256 = runnerTestHash(data)
					}
				}
			case "wrong tests":
				bound.tests = []string{"TestOther"}
			case "unsorted tests":
				m.Tests = []string{"TestFixtureBeta", "TestFixtureAlpha"}
				bound.tests = m.Tests
			case "duplicate tests":
				m.Tests = []string{"TestFixtureAlpha", "TestFixtureAlpha"}
				bound.tests = m.Tests
			case "public gate revoked":
				m.PublicCaptureEnabled = true
			case "committed":
				m.Uncommitted = false
			case "missing binding":
				bound.suite = ""
			case "wrong format":
				m.Format = "unexpected"
			case "oversize metadata":
				raw = bytes.Repeat([]byte(" "), maxMetadata+1)
			}
			switch name {
			case "missing public boolean", "missing uncommitted boolean", "unknown field", "missing member field":
				runnerTestManifest(t, dir, fields)
			case "duplicate key", "oversize metadata":
				runnerTestWrite(t, filepath.Join(dir, "manifest.json"), raw, 0600)
			default:
				runnerTestManifest(t, dir, m)
			}
			if _, err := verifyBundle(dir, "amd64", bound); err == nil {
				t.Fatal("unsafe bundle accepted")
			}
		})
	}
}

func TestRunnerRevocationBeforeDiskOrRun(t *testing.T) {
	runnerTestNonRoot(t)
	dir, m, bound := runnerTestBundle(t)
	m.PublicCaptureEnabled = true
	runnerTestManifest(t, dir, m)
	got, code := qualify(context.Background(), dir, true, bound, runnerTestDeps(t))
	if code != 1 || got.Status != "preflight_failed" || got.Cleanup != "not_created" || got.Tests != nil || got.Error == "" {
		t.Fatalf("revoked gate reached execution: %+v, %d", got, code)
	}
}

func TestRunnerRunRefusedBeforeFixtures(t *testing.T) {
	runnerTestNonRoot(t)
	for _, mode := range []string{"disk ancestor refusal", "canceled", "disk run refusal", "long socket path"} {
		t.Run(mode, func(t *testing.T) {
			dir, _, bound := runnerTestBundle(t)
			cache := runnerTestCache(t)
			if mode == "long socket path" {
				cache = filepath.Join(cache, strings.Repeat("long", 30))
				if err := os.Mkdir(cache, 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("XDG_CACHE_HOME", cache)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			deps := runnerTestDeps(t)
			probes, removals := 0, 0
			var removed string
			deps.disk = func(_ context.Context, path string) (diskInfo, error) {
				probes++
				if probes == 1 && path != cache {
					t.Fatalf("unexpected ancestor %q", path)
				}
				if mode == "disk ancestor refusal" || mode == "disk run refusal" && probes == 2 {
					return diskInfo{}, errors.New("synthetic disk refusal")
				}
				if mode == "canceled" {
					cancel()
				}
				return diskInfo{Filesystem: "apfs", Mount: "/synthetic", PhysicalDisks: []string{"disk1"}}, nil
			}
			deps.remove = func(path string, info os.FileInfo) error {
				removals++
				removed = path
				if filepath.Dir(path) != filepath.Join(cache, "agent-test-runs") {
					t.Fatalf("cleanup escaped cache: %q", path)
				}
				return removeOwned(path, info)
			}
			got, code := qualify(ctx, dir, true, bound, deps)
			if code != 1 || got.Status != "preflight_failed" || got.Tests != nil || got.Error == "" || got.PublicCaptureEnabled {
				t.Fatalf("unsafe fixture entry: %+v, %d", got, code)
			}
			if mode == "disk ancestor refusal" || mode == "canceled" {
				if probes != 1 || removals != 0 || got.Cleanup != "not_created" {
					t.Fatalf("early refusal wrote run: %+v, probes=%d removals=%d", got, probes, removals)
				}
				entries, err := os.ReadDir(cache)
				if err != nil || len(entries) != 0 {
					t.Fatalf("early refusal wrote cache: %v, %v", entries, err)
				}
			} else {
				if probes != 2 || removals != 1 || got.Cleanup != "verified_removed" {
					t.Fatalf("refused run not removed: %+v, probes=%d removals=%d", got, probes, removals)
				}
				if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused run remains: %v", err)
				}
			}
			if mode == "long socket path" && !strings.Contains(got.Error, "cache path too long") {
				t.Fatalf("socket guard not reached: %+v", got)
			}
		})
	}
}

func TestRunnerRunOutcomes(t *testing.T) {
	runnerTestNonRoot(t)
	for _, tc := range []struct {
		name, status, cleanup string
		code                  int
		change                func(*suiteResult)
		removeFails           bool
	}{
		{"pass", "fixtures_passed_pending_owner_review", "verified_removed", 0, nil, false},
		{"exit", "fixtures_failed", "verified_removed", 1, func(s *suiteResult) { s.Exit = 1 }, false},
		{"fail", "fixtures_failed", "verified_removed", 1, func(s *suiteResult) { s.Failed = []string{"TestFixtureAlpha/subcase"} }, false},
		{"skip", "fixtures_incomplete_needs_review", "verified_removed", 3, func(s *suiteResult) { s.Skipped = []string{"TestFixtureAlpha/subcase"} }, false},
		{"missing root", "fixtures_incomplete_needs_review", "verified_removed", 3, func(s *suiteResult) { s.Passed = s.Passed[:1]; s.Missing = []string{"TestFixtureBeta"} }, false},
		{"truncated", "fixtures_incomplete_needs_review", "verified_removed", 3, func(s *suiteResult) { s.Truncated = true }, false},
		{"interrupted", "interrupted", "verified_removed", 130, func(s *suiteResult) { s.Interrupted = true }, false},
		{"unconfirmed stop", "cleanup_blocked", "retained_child_stop_unconfirmed", 1, func(s *suiteResult) { s.Stopped = false }, false},
		{"cleanup failure", "cleanup_failed", "failed_retained_owned_run", 1, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, bound := runnerTestBundle(t)
			cache := runnerTestCache(t)
			deps := runnerTestDeps(t)
			// This flow uses an inert mock, not socket fixtures or a Darwin
			// payload. The real pathname guard is covered separately above.
			deps.socketPath = func(string) error { return nil }
			probes, runs, removals := 0, 0, 0
			var runPath string
			deps.disk = func(_ context.Context, path string) (diskInfo, error) {
				probes++
				if probes == 1 && path != cache {
					t.Fatalf("unexpected ancestor %q", path)
				}
				if probes == 2 && filepath.Dir(path) != filepath.Join(cache, "agent-test-runs") {
					t.Fatalf("unexpected run probe %q", path)
				}
				return diskInfo{Filesystem: "apfs", Mount: "/synthetic", PhysicalDisks: []string{"disk1"}}, nil
			}
			outerHome, outerTmp, outerCache := os.Getenv("HOME"), os.Getenv("TMPDIR"), os.Getenv("XDG_CACHE_HOME")
			deps.run = func(_ context.Context, binary, run string, tests []string) suiteResult {
				runs++
				runPath = run
				if binary != filepath.Join(dir, "capture-darwin-amd64.test") || !reflect.DeepEqual(tests, bound.tests) || filepath.Dir(run) != filepath.Join(cache, "agent-test-runs") {
					t.Fatalf("incorrect injected execution: %q, %q, %v", binary, run, tests)
				}
				for _, name := range []string{"tmp", "home", "config", "state", "cache"} {
					info, err := os.Lstat(filepath.Join(run, name))
					if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
						t.Fatalf("isolation directory %s: %v, %v", name, info, err)
					}
				}
				if os.Getenv("HOME") != outerHome || os.Getenv("TMPDIR") != outerTmp || os.Getenv("XDG_CACHE_HOME") != outerCache {
					t.Fatal("runner changed parent environment")
				}
				result := suiteResult{Exit: 0, Passed: append([]string(nil), tests...), Missing: []string{}, Stopped: true}
				if tc.change != nil {
					tc.change(&result)
				}
				return result
			}
			deps.remove = func(path string, info os.FileInfo) error {
				removals++
				if path != runPath {
					t.Fatalf("cleanup escaped run: %q", path)
				}
				if tc.removeFails {
					return errors.New("synthetic cleanup failure")
				}
				return removeOwned(path, info)
			}
			got, code := qualify(context.Background(), dir, true, bound, deps)
			wantRemovals := 1
			if tc.name == "unconfirmed stop" {
				wantRemovals = 0
			}
			if code != tc.code || got.Status != tc.status || got.Cleanup != tc.cleanup || got.PublicCaptureEnabled || got.Tests == nil || probes != 2 || runs != 1 || removals != wantRemovals {
				t.Fatalf("outcome %+v code=%d, probes/runs/removes=%d/%d/%d", got, code, probes, runs, removals)
			}
			_, err := os.Lstat(runPath)
			if tc.cleanup == "verified_removed" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("run remains: %v", err)
			}
			if tc.cleanup != "verified_removed" && err != nil {
				t.Fatalf("retained run missing: %v", err)
			}
		})
	}
}

func TestRunnerCollector(t *testing.T) {
	c := newCollector()
	chunks := []string{"noise\n--- PA", "SS: TestRoot (0.00s)\n    --- SKIP: TestRoot/skipped (0.00s)\n", "--- FAIL: TestRoot/failed (0.00s)\n--- PASS: TestRoot/passed (0.00s)"}
	for _, chunk := range chunks {
		if n, err := c.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	c.finish()
	if !reflect.DeepEqual(sortedKeys(c.passed), []string{"TestRoot", "TestRoot/passed"}) || !c.skipped["TestRoot/skipped"] || !c.failed["TestRoot/failed"] || c.truncated || len(c.pending) != 0 {
		t.Fatalf("outcomes lost: %+v", c)
	}
	sub := newCollector()
	_, _ = sub.Write([]byte("--- PASS: TestMissing/child (0s)\n"))
	sub.finish()
	if sub.passed["TestMissing"] || !sub.passed["TestMissing/child"] {
		t.Fatal("subcase must not prove expected root passed")
	}
	for _, tc := range []struct{ name, data string }{
		{"output cap", strings.Repeat("x\n", maxOutput)},
		{"oversize line", strings.Repeat("x", maxMetadata+1) + "\n--- PASS: TestAfter (0s)\n"},
		{"long outcome name", "--- PASS: Test" + strings.Repeat("x", 513) + " (0s)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := newCollector()
			n, err := out.Write([]byte(tc.data))
			out.finish()
			if n != len(tc.data) || err != nil || !out.truncated || len(out.data) > maxOutput || len(out.pending) > maxMetadata {
				t.Fatalf("collector bounds violated: n=%d err=%v bytes=%d pending=%d truncated=%v", n, err, len(out.data), len(out.pending), out.truncated)
			}
			if tc.name == "oversize line" && !out.passed["TestAfter"] {
				t.Fatal("oversize line prevented next outcome")
			}
		})
	}
	t.Run("outcome cap", func(t *testing.T) {
		out := newCollector()
		for i := 0; i < 1030; i++ {
			_, _ = fmt.Fprintf(out, "--- PASS: TestCase%d (0s)\n", i)
		}
		out.finish()
		if !out.truncated || len(out.passed) > 1025 || out.passed["TestCase1029"] {
			t.Fatalf("unbounded outcomes: %d", len(out.passed))
		}
	})
}

func TestRunnerRemoveOwned(t *testing.T) {
	for _, mode := range []string{"exact", "replacement", "symlink", "missing"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "owned")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			runnerTestWrite(t, filepath.Join(path, "sentinel"), []byte("keep"), 0600)
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(root, "original")
			if mode != "exact" {
				// Keep the original inode alive so replacement cannot reuse it.
				if err := os.Rename(path, old); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "replacement" {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				runnerTestWrite(t, filepath.Join(path, "sentinel"), []byte("replacement"), 0600)
			}
			if mode == "symlink" {
				if err := os.Symlink(old, path); err != nil {
					t.Fatal(err)
				}
			}
			err = removeOwned(path, info)
			if mode == "exact" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("exact run not removed: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("replacement identity accepted")
			}
			if _, err := os.Stat(filepath.Join(old, "sentinel")); err != nil {
				t.Fatalf("original damaged: %v", err)
			}
			if mode == "replacement" {
				if _, err := os.Stat(filepath.Join(path, "sentinel")); err != nil {
					t.Fatalf("replacement damaged: %v", err)
				}
			}
			if mode == "symlink" {
				if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("link damaged: %v, %v", info, err)
				}
			}
		})
	}
}

func TestRunnerOwnedProcessHelper(t *testing.T) {
	mode := os.Getenv("YGG_QUALIFY_RUNNER_TEST_HELPER")
	if mode == "" {
		return
	}
	if mode != "pass" && mode != "timeout" {
		t.Fatal("unknown helper mode")
	}
	if mode == "timeout" {
		time.Sleep(30 * time.Second)
		return
	}
	if os.Getenv("YGG_QUALIFY_SENTINEL") != "isolated" {
		t.Fatal("helper environment missing")
	}
	if os.Getenv("YGG_QUALIFY_PARENT_ONLY") != "" {
		t.Fatal("parent environment leaked")
	}
	cwd, err := os.Getwd()
	if err != nil || cwd != os.Getenv("YGG_QUALIFY_EXPECT_DIR") {
		t.Fatalf("helper cwd %q: %v", cwd, err)
	}
	fmt.Fprintln(os.Stdout, "owned-helper-stdout")
	fmt.Fprintln(os.Stderr, "owned-helper-stderr")
}

func TestRunnerWaitOwned(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"pass", "timeout", "already canceled"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("YGG_QUALIFY_PARENT_ONLY", "not-for-child")
			env := []string{"YGG_QUALIFY_RUNNER_TEST_HELPER=" + mode, "YGG_QUALIFY_SENTINEL=isolated", "YGG_QUALIFY_EXPECT_DIR=" + dir, "HOME=" + dir, "TMPDIR=" + dir, "GOMAXPROCS=2"}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if mode == "timeout" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 250*time.Millisecond)
				defer cancel()
			}
			if mode == "already canceled" {
				cancel()
			}
			var stdout, stderr bytes.Buffer
			exit, interrupted, stopped := waitOwned(ctx, binary, []string{"-test.run=^TestRunnerOwnedProcessHelper$", "-test.count=1", "-test.timeout=10s"}, dir, env, &stdout, &stderr)
			if !stopped {
				t.Fatal("owned helper stop not confirmed")
			}
			if mode == "pass" {
				if exit != 0 || interrupted || !strings.Contains(stdout.String(), "owned-helper-stdout") || !strings.Contains(stderr.String(), "owned-helper-stderr") {
					t.Fatalf("helper exit=%d interrupted=%v stdout=%q stderr=%q", exit, interrupted, stdout.String(), stderr.String())
				}
			} else if !interrupted || exit == 0 {
				t.Fatalf("deadline not honored: exit=%d interrupted=%v", exit, interrupted)
			}
			if mode == "already canceled" && (stdout.Len() != 0 || stderr.Len() != 0) {
				t.Fatal("canceled call launched helper")
			}
		})
	}
}
