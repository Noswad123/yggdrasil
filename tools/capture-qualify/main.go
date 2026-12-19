package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"yggdrasil/internal/strictjson"
)

var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var testPattern = regexp.MustCompile(`^Test[A-Za-z0-9_]+$`)

var requiredMembers = map[string]bool{
	"README.md": false, "qualify-macos": true,
	"qualify-darwin-arm64": true, "qualify-darwin-amd64": true,
	"capture-darwin-arm64.test": true, "capture-darwin-amd64.test": true,
	"THIRD_PARTY_NOTICES.md": false, "GO_LICENSE.txt": false, "SOURCE.json": false,
}

type binding struct {
	suite, source string
	tests         []string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 240*time.Second)
	defer cancel()
	run := false
	if len(os.Args) == 2 && os.Args[1] == "--run" {
		run = true
	} else if len(os.Args) > 1 && !(len(os.Args) == 2 && os.Args[1] == "--preflight") {
		emit(report{Format: bundleFormat, Status: "usage_error", Error: "use --preflight (default) or --run", Cleanup: "not_created"}, 2)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		emit(report{Format: bundleFormat, Status: "preflight_failed", Error: "cannot identify qualification executable", Cleanup: "not_created"}, 1)
		return
	}
	deps := dependencies{platform: probePlatform, disk: verifyDisk, run: runFixture, remove: removeOwned, socketPath: checkSocketPath}
	result, code := qualify(ctx, filepath.Dir(executable), run, binding{expectedSuiteHash, expectedSourceHash, strings.Split(expectedTestsCSV, ",")}, deps)
	emit(result, code)
}

func emit(result report, code int) {
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		os.Exit(1)
	}
	os.Exit(code)
}

func qualify(ctx context.Context, dir string, doRun bool, bound binding, deps dependencies) (result report, code int) {
	result = report{Format: bundleFormat, Status: "preflight_failed", Cleanup: "not_created"}
	code = 1
	platform, err := deps.platform(ctx)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.Platform = platform
	if os.Geteuid() == 0 {
		result.Error = "do not run qualification as root or with sudo"
		return
	}
	if platform.OS != "darwin" || platform.Arch != "arm64" && platform.Arch != "amd64" {
		result.Error = "native macOS arm64/amd64 required"
		return
	}
	manifest, err := verifyBundle(dir, platform.Arch, bound)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.SourceDigest = manifest.SourceDigest
	result.SuiteSHA256 = bound.suite
	base, ancestor, err := cacheLocation(dir)
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.Disk, err = deps.disk(ctx, ancestor)
	if err != nil {
		result.Error = err.Error()
		return
	}
	if !doRun {
		result.Status = "preflight_only_no_tests_run"
		return result, 0
	}
	if err := ctx.Err(); err != nil {
		result.Error = "qualification canceled before fixture creation"
		return
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		result.Error = "cannot prepare owned cache root"
		return
	}
	if _, err := existingAncestor(base); err != nil {
		result.Error = "cache directory identity/permissions refused"
		return
	}
	run, err := os.MkdirTemp(base, "yc-")
	if err != nil {
		result.Error = "cannot create unique owned run"
		return
	}
	result.RunID = filepath.Base(run)
	info, err := os.Lstat(run)
	if err != nil {
		result.Error = "cannot identify newly owned run"
		result.Cleanup = "retained_identity_unknown"
		return
	}
	result.RunID = filepath.Base(run)
	result.Cleanup = "pending"
	stopped := true
	defer func() {
		if !stopped {
			result.Cleanup = "retained_child_stop_unconfirmed"
			result.Status = "cleanup_blocked"
			if code == 0 {
				code = 1
			}
			return
		}
		if err := deps.remove(run, info); err != nil {
			result.Cleanup = "failed_retained_owned_run"
			result.Status = "cleanup_failed"
			result.Error = "owned-run cleanup failed; inspect the recorded cache run before retry"
			if code == 0 {
				code = 1
			}
			return
		}
		result.Cleanup = "verified_removed"
	}()
	// Revalidate the actual newly created location, not only its old ancestor.
	if _, err := deps.disk(ctx, run); err != nil {
		result.Error = err.Error()
		return
	}
	// Long fixture paths cause Darwin Unix-socket cases to skip. Never silently
	// redirect into /tmp; fail before executing and let the operator choose a
	// shorter existing physical XDG_CACHE_HOME for this invocation if needed.
	pathCheck := deps.socketPath
	if pathCheck == nil {
		pathCheck = checkSocketPath
	}
	if err := pathCheck(run); err != nil {
		result.Error = err.Error()
		return
	}
	for _, name := range []string{"tmp", "home", "config", "state", "cache"} {
		if err := os.Mkdir(filepath.Join(run, name), 0700); err != nil {
			result.Error = "cannot create isolated fixture subdirectories"
			return
		}
	}
	result.Status = "running"
	stopped = false
	suite := deps.run(ctx, filepath.Join(dir, "capture-darwin-"+platform.Arch+".test"), run, bound.tests)
	stopped = suite.Stopped
	result.Tests = &suite
	switch {
	case suite.Interrupted:
		result.Status = "interrupted"
		code = 130
	case suite.Exit != 0 || len(suite.Failed) > 0:
		result.Status = "fixtures_failed"
		code = 1
	case suite.Truncated || len(suite.Skipped) > 0 || len(suite.Missing) > 0:
		result.Status = "fixtures_incomplete_needs_review"
		code = 3
	default:
		result.Status = "fixtures_passed_pending_owner_review"
		code = 0
	}
	return
}

func verifyBundle(dir, arch string, bound binding) (manifest, error) {
	var result manifest
	if !hashPattern.MatchString(bound.suite) || !hashPattern.MatchString(bound.source) || len(bound.tests) == 0 {
		return result, errors.New("qualification build binding missing")
	}
	if _, err := existingAncestor(dir); err != nil {
		return result, errors.New("bundle directory ownership or path refused")
	}
	data, err := readBounded(filepath.Join(dir, "manifest.json"), maxMetadata)
	if err != nil || strictjson.Decode(data, &result) != nil {
		return manifest{}, errors.New("bundle manifest invalid")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || len(fields) != 8 {
		return manifest{}, errors.New("bundle manifest fields incomplete")
	}
	var files []map[string]json.RawMessage
	if json.Unmarshal(fields["files"], &files) != nil {
		return manifest{}, errors.New("bundle member fields incomplete")
	}
	for _, file := range files {
		if len(file) != 4 {
			return manifest{}, errors.New("bundle member fields incomplete")
		}
	}
	if result.Format != bundleFormat || result.SourceDigest != bound.source || result.PublicCaptureEnabled || !result.Uncommitted || len(result.Files) != len(requiredMembers) || strings.Join(result.Tests, ",") != strings.Join(bound.tests, ",") {
		return manifest{}, errors.New("bundle identity, gate or suite listing mismatch")
	}
	for i, name := range result.Tests {
		if !testPattern.MatchString(name) || i > 0 && result.Tests[i-1] >= name {
			return manifest{}, errors.New("bundle test listing invalid")
		}
	}
	seen := map[string]bool{}
	var total int64
	for _, entry := range result.Files {
		executable, ok := requiredMembers[entry.Name]
		if !ok || seen[entry.Name] || entry.Executable != executable || entry.Size < 0 || entry.Size > maxFile || !hashPattern.MatchString(entry.SHA256) {
			return manifest{}, errors.New("bundle member listing invalid")
		}
		seen[entry.Name] = true
		total += entry.Size
		if total > maxBundle {
			return manifest{}, errors.New("bundle byte limit exceeded")
		}
		digest, size, err := hashMember(filepath.Join(dir, entry.Name), executable)
		if err != nil || size != entry.Size || digest != entry.SHA256 {
			return manifest{}, fmt.Errorf("bundle member integrity refused: %s", entry.Name)
		}
		if entry.Name == "capture-darwin-"+arch+".test" && digest != bound.suite {
			return manifest{}, errors.New("fixture binary does not match compiled runner binding")
		}
		if entry.Name == "SOURCE.json" && digest != bound.source {
			return manifest{}, errors.New("source snapshot does not match compiled runner binding")
		}
	}
	return result, nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	file, info, err := openMember(path, false)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info.Size() > limit {
		return nil, errors.New("metadata limit exceeded")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("metadata read refused")
	}
	after, err := file.Stat()
	if err != nil || !sameMember(info, after) {
		return nil, errors.New("metadata changed")
	}
	return data, nil
}

func hashMember(path string, executable bool) (string, int64, error) {
	file, info, err := openMember(path, executable)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	if info.Size() > maxFile {
		return "", 0, errors.New("member limit exceeded")
	}
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.LimitReader(file, maxFile+1), make([]byte, 64<<10))
	if err != nil || n != info.Size() || n > maxFile {
		return "", 0, errors.New("member read refused")
	}
	after, err := file.Stat()
	if err != nil || !sameMember(info, after) {
		return "", 0, errors.New("member changed")
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func sameMember(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime() == b.ModTime()
}

func openMember(path string, executable bool) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return nil, nil, errors.New("unsafe bundle member")
	}
	uid, links, err := fileOwner(info)
	if err != nil || uid != uint32(os.Geteuid()) || links != 1 || executable && info.Mode().Perm()&0100 == 0 {
		return nil, nil, errors.New("bundle member authority refused")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, errors.New("cannot open bundle member")
	}
	opened, err := file.Stat()
	if err != nil || !sameMember(info, opened) {
		file.Close()
		return nil, nil, errors.New("bundle member replaced")
	}
	return file, opened, nil
}

func cacheLocation(bundle string) (string, string, error) {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", errors.New("home cache location unavailable")
		}
		base = filepath.Join(home, ".cache")
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) != base || len(base) > 2048 {
		return "", "", errors.New("cache path must be explicit absolute clean spelling")
	}
	base = filepath.Join(base, "agent-test-runs")
	if rel, err := filepath.Rel(bundle, base); err == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
		return "", "", errors.New("fixture cache must be outside bundle")
	}
	ancestor, err := existingAncestor(base)
	return base, ancestor, err
}

// Walk known directory components with Lstat. This is a cooperative local runner,
// not a hostile-same-user filesystem sandbox; identity checks still fail closed.
func existingAncestor(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("unclean directory path")
	}
	current := string(os.PathSeparator)
	last := current
	for _, part := range strings.Split(strings.TrimPrefix(path, current), string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("directory path unavailable or linked")
		}
		last = current
	}
	info, err := os.Lstat(last)
	if err != nil {
		return "", errors.New("directory ancestor unavailable")
	}
	uid, _, err := fileOwner(info)
	if err != nil || uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
		return "", errors.New("directory ancestor not safely owned")
	}
	return last, nil
}

func removeOwned(path string, expected os.FileInfo) error {
	if cleanupUnsafe.Load() {
		return errors.New("owned child teardown unconfirmed; refusing cleanup")
	}
	current, err := os.Lstat(path)
	if err != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(current, expected) {
		return errors.New("owned run identity changed; refusing cleanup")
	}
	if err := os.RemoveAll(path); err != nil {
		return errors.New("cannot remove owned run")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("owned run still present")
	}
	return nil
}

func sortedKeys(values map[string]bool) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func checkSocketPath(run string) error {
	if len(filepath.Join(run, "tmp", "cap-1234567890", "o", "r", "x.py")) >= 104 {
		return errors.New("cache path too long for complete socket fixtures; use a shorter verified disk-backed XDG_CACHE_HOME")
	}
	return nil
}
