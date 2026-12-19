package worktree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	for _, e := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(e), "GIT_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@localhost",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@localhost")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture Git operation failed: %v", err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func fixtureRepository(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("physical identity unsupported")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "selected checkout")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "init", "-b", "main")
	// Native creator tests preserve effective Git configuration. Keep fixture
	// defaults explicitly inert instead of inheriting a machine-wide hook/monitor.
	fixtureGit(t, root, "config", "core.hooksPath", os.DevNull)
	fixtureGit(t, root, "config", "core.fsmonitor", "false")
	fixtureGit(t, root, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "fixture")
	canonical, err := CanonicalPath(root)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func fixtureContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestDiscoverSelectedAndLinkedIdentity(t *testing.T) {
	root := fixtureRepository(t)
	linked := filepath.Join(t.TempDir(), "linked space\ncheckout")
	fixtureGit(t, root, "worktree", "add", "-b", "linked", linked)
	ctx := fixtureContext(t)
	a, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Discover(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	canonicalRoot, _ := CanonicalPath(root)
	canonicalLinked, _ := CanonicalPath(linked)
	if a.Repository.ID != b.Repository.ID || a.Repository.CommonDir != b.Repository.CommonDir || a.Repository.GitDir == b.Repository.GitDir {
		t.Fatal("linked checkout lost repository/admin identity")
	}
	if a.Repository.SourceDir != canonicalRoot || b.Repository.SourceDir != canonicalLinked {
		t.Fatal("source did not identify selected checkout")
	}
	if a.Revision != b.Revision || !reflect.DeepEqual(a.Checkouts, b.Checkouts) || len(a.Checkouts) != 2 {
		t.Fatal("inventory depends on selected checkout")
	}
	for _, c := range a.Checkouts {
		if c.CheckoutID != nil || c.Attachment != "unknown" || c.Host != "unknown" || !c.Available || c.CheckoutRef == "" {
			t.Fatal("incorrect checkpoint metadata")
		}
		if c.Main != (c.Path == canonicalRoot) {
			t.Fatal("incorrect main identity")
		}
	}
	if err := os.Mkdir(filepath.Join(linked, "subdirectory"), 0700); err != nil {
		t.Fatal(err)
	}
	c, err := Discover(ctx, filepath.Join(linked, "subdirectory"))
	if err != nil || c.Repository.SourceDir != canonicalLinked {
		t.Fatal("nested source discovery failed", err)
	}
}

func TestDiscoverRejectsSiblingAdminRedirection(t *testing.T) {
	root := fixtureRepository(t)
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	fixtureGit(t, root, "worktree", "add", "-b", "a", a)
	fixtureGit(t, root, "worktree", "add", "-b", "b", b)
	marker, err := os.ReadFile(filepath.Join(a, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, ".git"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{root, b} {
		if _, err := Discover(fixtureContext(t), source); err == nil {
			t.Fatal("sibling Git admin was accepted as this checkout's identity")
		}
	}
}

func TestDiscoverIgnoresRedirectsAndInheritedGitControls(t *testing.T) {
	root := fixtureRepository(t)
	other := fixtureRepository(t)
	fixtureGit(t, root, "config", "core.worktree", other)
	fixtureGit(t, root, "config", "core.bare", "true")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.worktree")
	t.Setenv("GIT_CONFIG_VALUE_0", other)
	s, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := CanonicalPath(root)
	if s.Repository.SourceDir != want || s.Repository.GitDir != filepath.Join(want, ".git") || len(s.Checkouts) != 1 || s.Checkouts[0].Path != want {
		t.Fatal("Git controls redirected discovery")
	}
}

func TestDetachedLockedAndPrunable(t *testing.T) {
	root := fixtureRepository(t)
	linked := filepath.Join(t.TempDir(), "detached\nwith spaces")
	fixtureGit(t, root, "worktree", "add", "--detach", linked)
	fixtureGit(t, root, "worktree", "lock", "--reason", "reason\nwith newline", linked)
	ctx := fixtureContext(t)
	s, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	var detached Checkout
	for _, c := range s.Checkouts {
		if c.Detached {
			detached = c
		}
	}
	if !detached.Locked || !detached.Available || detached.Branch != "" {
		t.Fatal("detached/locked flags lost")
	}
	fixtureGit(t, root, "worktree", "unlock", linked)
	if err := os.RemoveAll(linked); err != nil {
		t.Fatal(err)
	}
	s, err = Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range s.Checkouts {
		if c.Detached {
			found = true
			if !c.Prunable || c.Available || c.CheckoutRef != "" || c.Main {
				t.Fatal("missing checkout remained usable")
			}
		}
	}
	if !found {
		t.Fatal("prunable registration disappeared")
	}
}

func TestReadStabilityAndPhysicalReplacement(t *testing.T) {
	root := fixtureRepository(t)
	linked := filepath.Join(t.TempDir(), "linked")
	linked, err := CanonicalPath(linked)
	if err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "worktree", "add", "-b", "linked", linked)
	ctx := fixtureContext(t)
	a, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if a.Revision != b.Revision {
		t.Fatal("ordinary reads changed revision")
	}
	// Retaining the old directory prevents immediate inode reuse.
	old := linked + "-old"
	if err := os.Rename(linked, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(linked, 0700); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(old, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	b, err = Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if a.Revision == b.Revision {
		t.Fatal("root replacement did not invalidate revision")
	}
	for i := range a.Checkouts {
		if a.Checkouts[i].Path == linked && a.Checkouts[i].CheckoutRef == b.Checkouts[i].CheckoutRef {
			t.Fatal("root replacement preserved checkout reference")
		}
	}
	admin := ""
	for _, c := range b.Checkouts {
		if c.Path == linked {
			admin = strings.TrimPrefix(strings.TrimSuffix(string(marker), "\n"), "gitdir: ")
		}
	}
	if admin == "" {
		t.Fatal("missing admin")
	}
	if err := os.Rename(admin, admin+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(admin, 0700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(admin + "-old")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(admin+"-old", e.Name()), filepath.Join(admin, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	// Do not leave a second registration in common/worktrees.
	if err := os.Rename(admin+"-old", filepath.Join(t.TempDir(), "retained-admin")); err != nil {
		t.Fatal(err)
	}
	c, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if b.Revision == c.Revision {
		t.Fatal("admin replacement did not invalidate revision")
	}
}

func TestParseInventoryBoundsAndFields(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix inventory fixtures")
	}
	oid := strings.Repeat("a", 40)
	good := "worktree /root/space\nand newline\x00HEAD " + oid + "\x00detached\x00locked reason\ntext\x00prunable missing\x00\x00"
	entries, err := parseInventory([]byte(good))
	if err != nil || len(entries) != 1 || !entries[0].Detached || !entries[0].Locked || !entries[0].Prunable || entries[0].Path != "/root/space\nand newline" {
		t.Fatal("NUL fields not preserved", err)
	}
	if _, err := parseInventory([]byte("worktree /bare\x00bare\x00\x00")); err != nil {
		t.Fatal("bare record rejected", err)
	}
	for _, raw := range [][]byte{
		nil, []byte(good[:len(good)-1]), []byte("worktree relative\x00bare\x00\x00"),
		[]byte("worktree /x\x00HEAD bad\x00detached\x00\x00"),
		[]byte("worktree /x\x00bare\x00bare\x00\x00"),
		[]byte("worktree /x\x00bare\x00detached\x00\x00"),
		[]byte("worktree /x\x00unknown payload\x00\x00"),
		[]byte("worktree /\xff\x00bare\x00\x00"),
		bytes.Repeat([]byte{'x'}, maxInventoryBytes+1),
		[]byte(good + good),
	} {
		if _, err := parseInventory(raw); err == nil {
			t.Fatal("malformed inventory accepted")
		}
	}
	var many strings.Builder
	for i := 0; i <= maxInventoryEntries; i++ {
		many.WriteString("worktree /" + strconv.Itoa(i) + "\x00bare\x00\x00")
	}
	if _, err := parseInventory([]byte(many.String())); err == nil {
		t.Fatal("entry limit not enforced")
	}
	var out boundedOutput
	if _, err := out.Write(make([]byte, maxInventoryBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write([]byte{0}); err == nil {
		t.Fatal("child output limit not enforced")
	}
	if _, err := io.Copy(&out, struct{ io.Reader }{strings.NewReader("x")}); err == nil {
		t.Fatal("io.Copy bypassed child output limit")
	}
}

func TestUnsupportedIdentity(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		t.Skip("supported platform")
	}
	if _, err := PathIdentity(t.TempDir()); err == nil {
		t.Fatal("unsupported physical identity accepted")
	}
}

func TestCanonicalPathAndIdentity(t *testing.T) {
	root := fixtureRepository(t)
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	a, err := CanonicalPath(filepath.Join(link, "missing", "child"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := CanonicalPath(filepath.Join(root, "missing", "child"))
	if a != want {
		t.Fatal("existing ancestor not canonicalized")
	}
	x, err := PathIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	y, err := PathIdentity(link)
	if err != nil || x != y {
		t.Fatal("symlink identity mismatch", err)
	}
	dangling := filepath.Join(t.TempDir(), "dangling")
	if err := os.Symlink(filepath.Join(root, "absent"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dangling, filepath.Join(dangling, "child"), "bad\x00path", "bad\xffpath"} {
		if _, err := CanonicalPath(p); err == nil {
			t.Fatal("invalid canonical path accepted")
		}
	}
}

func fixtureFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += string(b)
		}
		files[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestReadOnlyHelpersAndSafeErrors(t *testing.T) {
	root := fixtureRepository(t)
	ctx := fixtureContext(t)
	before := fixtureFiles(t, root)
	s, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	head, err := ResolveBase(ctx, s.Repository, "HEAD")
	if err != nil || !validOID(head) {
		t.Fatal("commit resolution failed", err)
	}
	if _, err := ResolveBase(ctx, s.Repository, "--help"); err == nil {
		t.Fatal("option-like base accepted")
	}
	if err := ValidateBranch(ctx, s.Repository, "new/branch"); err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{"", "--help", "bad\x00branch", "bad\xffbranch", "bad..branch", "@{-1}"} {
		if err := ValidateBranch(ctx, s.Repository, branch); err == nil {
			t.Fatal("invalid branch accepted")
		}
	}
	exists, err := BranchExists(ctx, s.Repository, "main")
	if err != nil || !exists {
		t.Fatal("existing branch not found", err)
	}
	exists, err = BranchExists(ctx, s.Repository, "missing")
	if err != nil || exists {
		t.Fatal("missing branch misreported", err)
	}
	secret := "sensitive-payload-do-not-report"
	if _, err := ResolveBase(ctx, s.Repository, secret); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("unsafe base error")
	}
	if _, err := Discover(ctx, "relative/"+secret); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("unsafe discovery error")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Discover(canceled, root); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost", err)
	}
	after := fixtureFiles(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("read probes wrote files, locks, or store data")
	}
}

func TestBareAndInvalidSources(t *testing.T) {
	root := fixtureRepository(t)
	bare := filepath.Join(t.TempDir(), "bare")
	fixtureGit(t, root, "init", "--bare", bare)
	ctx := fixtureContext(t)
	for _, source := range []string{bare, filepath.Join(root, "absent"), "relative", root + "\x00", root + "\xff"} {
		if _, err := Discover(ctx, source); err == nil {
			t.Fatal("invalid source accepted")
		}
	}
}
