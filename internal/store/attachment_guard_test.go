//go:build linux || darwin

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func attachmentGuardFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	m, base := setup(t)
	requireInit(t, m)
	return m, base
}

func attachmentGuardCapture(t *testing.T, m *Manager) AttachmentConsent {
	t.Helper()
	c, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func attachmentGuardTarget(t *testing.T, m *Manager, base string) string {
	t.Helper()
	target := filepath.Join(base, "target")
	gitTest(t, m.worktree, "worktree", "add", "--detach", target)
	return target
}

func TestAttachmentGuardEmptyVersionsAndZeroWriteValidation(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(string(rune('0'+version)), func(t *testing.T) {
			m, _ := attachmentGuardFixture(t)
			var wire any
			if version == 1 {
				wire = struct {
					Version int      `json:"version"`
					Common  string   `json:"source_common_dir"`
					Paths   []string `json:"managed_paths"`
				}{1, m.common, []string{}}
			} else {
				wire = struct {
					Version  int       `json:"version"`
					Common   string    `json:"source_common_dir"`
					Mappings []mapping `json:"mappings"`
				}{2, m.common, []mapping{}}
			}
			b, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			writeTest(t, filepath.Join(m.root, "config.json"), string(b))
			before, err := os.Lstat(filepath.Join(m.root, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			c := attachmentGuardCapture(t, m)
			if !c.Initialized || c.MappingCount != 0 {
				t.Fatal("incorrect empty consent")
			}
			if err = ValidateAttachmentConsent(context.Background(), m.worktree, m.dataRoot, c); err != nil {
				t.Fatal(err)
			}
			after, err := os.Lstat(filepath.Join(m.root, "config.json"))
			if err != nil || !os.SameFile(before, after) || before.ModTime() != after.ModTime() {
				t.Fatal("validation rewrote config")
			}
			if _, err = os.Lstat(filepath.Join(m.root, "lock")); !os.IsNotExist(err) {
				t.Fatal("validation created lock")
			}
			if err = ValidateConsentScope(c, m.common, m.dataRoot, c.CommonIdentity); err != nil {
				t.Fatal(err)
			}
			if err = ValidateConsentScope(c, m.common, m.dataRoot+"-other", c.CommonIdentity); !errors.Is(err, ErrAttachmentConsentChanged) {
				t.Fatal("scope substitution accepted")
			}
		})
	}
}

func TestAttachmentGuardFileDirectoryAndAlreadyAttached(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "directory"}[directory], func(t *testing.T) {
			m, base := attachmentGuardFixture(t)
			p := "local/settings"
			leaf := p
			if directory {
				leaf += "/entry"
			}
			writeTest(t, m.source(leaf), "private fixture value")
			requireTrack(t, m, p)
			c := attachmentGuardCapture(t, m)
			if c.MappingCount != 1 {
				t.Fatal("incorrect mapping count")
			}
			target := attachmentGuardTarget(t, m, base)
			r, err := AttachApproved(context.Background(), target, m.dataRoot, c)
			if err != nil || r.Outcome != "succeeded" || !r.Changed || r.LinksCreated != 1 || !r.ReleaseHealthy {
				t.Fatalf("attachment: %+v %v", r, err)
			}
			r, err = AttachApproved(context.Background(), target, m.dataRoot, c)
			if err != nil || r.Outcome != "already_attached" || r.Changed || !r.AlreadyAttached || !r.ReleaseHealthy {
				t.Fatalf("repeat: %+v %v", r, err)
			}
		})
	}
}

func TestAttachmentGuardAbsentAndPartialStore(t *testing.T) {
	m, _ := setup(t)
	c := attachmentGuardCapture(t, m)
	if c.Initialized {
		t.Fatal("absent store reported initialized")
	}
	if err := os.MkdirAll(m.root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
		t.Fatal("partial store accepted")
	}
}

func TestAttachmentGuardManagedMarkers(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		for _, marker := range []string{".ygg-post-checkout.json", "post-checkout.ygg-original"} {
			t.Run(marker+map[bool]string{false: "-absent", true: "-initialized"}[initialized], func(t *testing.T) {
				m, _ := setup(t)
				if initialized {
					requireInit(t, m)
				}
				c := attachmentGuardCapture(t, m)
				writeTest(t, filepath.Join(m.common, "hooks", marker), "marker")
				if _, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
					t.Fatal("marker accepted on capture")
				}
				if err := ValidateAttachmentConsent(context.Background(), m.worktree, m.dataRoot, c); !errors.Is(err, ErrAttachmentBlocked) {
					t.Fatal("late marker accepted")
				}
			})
		}
	}
}

func TestAttachmentGuardConfigSchema(t *testing.T) {
	for _, body := range []string{
		`{"version":2,"mappings":[]}`,
		`{"version":2,"source_common_dir":COMMON}`,
		`{"Version":2,"source_common_dir":COMMON,"mappings":[]}`,
		`{"version":2,"version":2,"source_common_dir":COMMON,"mappings":[]}`,
		`{"version":2,"source_common_dir":COMMON,"mappings":null}`,
		`{"version":2,"source_common_dir":COMMON,"mappings":[],"extra":1}`,
		`{"version":2,"source_common_dir":COMMON,"mappings":[{"path":"a","kind":"file","Path":"b"}]}`,
		`{"version":2,"source_common_dir":COMMON,"mappings":[{"path":"\ud800","kind":"file"}]}`,
		`{"version":1,"source_common_dir":COMMON,"managed_paths":[],"mappings":[]}`,
	} {
		t.Run(guardDigest(body)[:8], func(t *testing.T) {
			m, _ := attachmentGuardFixture(t)
			common, err := json.Marshal(m.common)
			if err != nil {
				t.Fatal(err)
			}
			wire := strings.ReplaceAll(body, "COMMON", string(common))
			writeTest(t, filepath.Join(m.root, "config.json"), wire)
			if _, err = CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatal("invalid schema accepted")
			}
			if readTest(t, filepath.Join(m.root, "config.json")) != wire {
				t.Fatal("invalid config overwritten")
			}
		})
	}
}

func TestAttachmentGuardConsentDrift(t *testing.T) {
	for _, mutation := range []string{"bytes", "identity", "root"} {
		t.Run(mutation, func(t *testing.T) {
			m, base := attachmentGuardFixture(t)
			c := attachmentGuardCapture(t, m)
			target := attachmentGuardTarget(t, m, base)
			p := filepath.Join(m.root, "config.json")
			switch mutation {
			case "bytes":
				writeTest(t, p, readTest(t, p)+"\n")
			case "identity":
				b := readTest(t, p)
				if err := os.Rename(p, p+".old"); err != nil {
					t.Fatal(err)
				}
				writeTest(t, p, b)
			case "root":
				if err := os.Rename(m.dataRoot, m.dataRoot+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(m.dataRoot, 0700); err != nil {
					t.Fatal(err)
				}
			}
			r, err := AttachApproved(context.Background(), target, m.dataRoot, c)
			if err == nil || r.Changed || r.LinksCreated != 0 || r.Outcome != "failed" {
				t.Fatalf("drift: %+v %v", r, err)
			}
		})
	}
}

func TestAttachmentGuardMutationFenceRefusesConfigDrift(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("local/settings"), "fixture")
	requireTrack(t, m, "local/settings")
	c := attachmentGuardCapture(t, m)
	target := attachmentGuardTarget(t, m, base)
	s := NewAttachmentSession(context.Background())
	defer s.Close()
	s.beforeMutation = func(effect string) {
		if effect == "parent" {
			writeTest(t, filepath.Join(m.root, "config.json"), readTest(t, filepath.Join(m.root, "config.json"))+"\n")
		}
	}
	r, err := s.Attach(target, m.dataRoot, c)
	if !errors.Is(err, ErrAttachmentConsentChanged) || r.Changed || r.LinksCreated != 0 {
		t.Fatalf("fence: %+v %v", r, err)
	}
	if _, err = os.Lstat(filepath.Join(target, "local")); !os.IsNotExist(err) {
		t.Fatal("parent created before fence")
	}
}

func TestAttachmentGuardCancelAfterEffects(t *testing.T) {
	for _, effect := range []string{"parent", "exclude", "link"} {
		t.Run(effect, func(t *testing.T) {
			m, base := attachmentGuardFixture(t)
			writeTest(t, m.source("local/settings"), "fixture")
			requireTrack(t, m, "local/settings")
			c := attachmentGuardCapture(t, m)
			target := attachmentGuardTarget(t, m, base)
			// Track already installed the common exclude; remove it in this
			// disposable fixture to exercise the exclude mutation boundary.
			if effect == "exclude" {
				if err := os.Remove(filepath.Join(m.common, "info", "exclude")); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := NewAttachmentSession(ctx)
			defer s.Close()
			s.afterMutation = func(at string) {
				if at == effect {
					cancel()
				}
			}
			r, err := s.Attach(target, m.dataRoot, c)
			if !errors.Is(err, context.Canceled) || !r.Changed || r.Outcome != "unknown" || !r.ReleaseHealthy {
				t.Fatalf("cancellation: %+v %v", r, err)
			}
			if effect != "link" && r.LinksCreated != 0 {
				t.Fatal("continued after cancellation")
			}
		})
	}
}

func TestAttachmentGuardForeignLockPreserved(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	c := attachmentGuardCapture(t, m)
	s := NewAttachmentSession(context.Background())
	defer s.Close()
	s.beforeRelease = func(p string) {
		if err := os.Rename(p, p+".original"); err != nil {
			t.Fatal(err)
		}
		writeTest(t, p, "foreign lock")
	}
	r, err := s.Attach(m.worktree, m.dataRoot, c)
	if err == nil || r.ReleaseHealthy || r.Outcome != "unknown" {
		t.Fatalf("release: %+v %v", r, err)
	}
	if !bytes.Equal([]byte(readTest(t, filepath.Join(m.root, "lock"))), []byte("foreign lock")) {
		t.Fatal("foreign lock changed")
	}
}

func TestAttachmentGuardPrivateGitRedirect(t *testing.T) {
	for _, name := range []string{"commondir", "objects/info/alternates"} {
		t.Run(filepath.Base(name), func(t *testing.T) {
			m, _ := attachmentGuardFixture(t)
			writeTest(t, filepath.Join(m.private(), ".git", filepath.FromSlash(name)), m.common+"\n")
			if _, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
				t.Fatal("private redirect accepted")
			}
		})
	}
}

func TestAttachmentGuardConflictDoesNotWrite(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("local/settings"), "fixture")
	requireTrack(t, m, "local/settings")
	c := attachmentGuardCapture(t, m)
	target := attachmentGuardTarget(t, m, base)
	writeTest(t, filepath.Join(target, "local/settings"), "foreign fixture")
	r, err := AttachApproved(context.Background(), target, m.dataRoot, c)
	if err == nil || r.Changed || r.LinksCreated != 0 || r.Outcome != "failed" {
		t.Fatalf("conflict: %+v %v", r, err)
	}
}

func TestAttachmentGuardUnsafeTargets(t *testing.T) {
	for _, conflict := range []string{"tracked", "main-index", "nested", "canonical-link", "canonical-alias"} {
		t.Run(conflict, func(t *testing.T) {
			m, base := attachmentGuardFixture(t)
			writeTest(t, m.source("local/settings"), "fixture")
			requireTrack(t, m, "local/settings")
			c := attachmentGuardCapture(t, m)
			target := attachmentGuardTarget(t, m, base)
			switch conflict {
			case "tracked":
				writeTest(t, filepath.Join(target, "local/settings"), "public fixture")
				gitTest(t, target, "add", "-f", "local/settings")
				if err := os.Remove(filepath.Join(target, "local/settings")); err != nil {
					t.Fatal(err)
				}
			case "main-index":
				gitTest(t, m.worktree, "update-index", "--add", "--cacheinfo", "100644,"+gitTest(t, m.worktree, "rev-parse", "HEAD:public.txt")+",local/settings")
			case "nested":
				writeTest(t, filepath.Join(target, "local/.git"), "gitdir: invalid-fixture\n")
			case "canonical-link":
				if err := os.Remove(m.central("local/settings")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(base, "absent"), m.central("local/settings")); err != nil {
					t.Fatal(err)
				}
			case "canonical-alias":
				// Replace the mapping with a directory, then give its subtree
				// portable normalization/case aliases. No file values are read.
				if err := os.Remove(m.central("local/settings")); err != nil {
					t.Fatal(err)
				}
				writeTest(t, filepath.Join(m.central("local/settings"), "A"), "one")
				writeTest(t, filepath.Join(m.central("local/settings"), "a"), "two")
				if err := m.save(configuration{Version: 2, CommonDir: m.common, Paths: []string{"local/settings"}, Mappings: []mapping{{Path: "local/settings", Kind: "directory"}}}); err != nil {
					t.Fatal(err)
				}
			}
			r, err := AttachApproved(context.Background(), target, m.dataRoot, c)
			if err == nil || r.Changed || r.LinksCreated != 0 || r.Outcome != "failed" {
				t.Fatalf("unsafe target: %+v %v", r, err)
			}
		})
	}
}

func TestAttachmentGuardExcludeOnlyVerificationFailure(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("local/settings"), "fixture")
	requireTrack(t, m, "local/settings")
	c := attachmentGuardCapture(t, m)
	target := attachmentGuardTarget(t, m, base)
	if err := os.Remove(filepath.Join(m.common, "info", "exclude")); err != nil {
		t.Fatal(err)
	}
	s := NewAttachmentSession(context.Background())
	defer s.Close()
	s.afterMutation = func(effect string) {
		if effect == "exclude" {
			writeTest(t, filepath.Join(target, ".gitignore"), "!local/settings\n")
		}
	}
	r, err := s.Attach(target, m.dataRoot, c)
	if err == nil || !r.Changed || r.LinksCreated != 0 || r.Outcome != "unknown" || !r.ReleaseHealthy {
		t.Fatalf("exclude failure: %+v %v", r, err)
	}
}

func TestAttachmentGuardBusyAndCanceled(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	c := attachmentGuardCapture(t, m)
	writeTest(t, filepath.Join(m.root, "lock"), "foreign")
	r, err := AttachApproved(context.Background(), m.worktree, m.dataRoot, c)
	if !errors.Is(err, ErrAttachmentBusy) || r.Changed || r.Outcome != "failed" {
		t.Fatalf("busy: %+v %v", r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = CaptureAttachmentConsent(ctx, m.worktree, m.dataRoot); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled capture did not stop")
	}
}

func TestAttachmentGuardCaptureDoesNotApproveBusyStore(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	writeTest(t, filepath.Join(m.root, "lock"), "legacy writer")
	if _, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBusy) {
		t.Fatal("busy capture was treated as approved consent", err)
	}
}

func TestAttachmentGuardPrivateConfigIncludesAreNeverExecuted(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	outside := filepath.Join(base, "foreign-config")
	writeTest(t, outside, "INVALID_FOREIGN_CONFIGURATION_DO_NOT_PARSE")
	configPath := filepath.Join(m.private(), ".git", "config")
	old, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeTest(t, configPath, string(old)+"\n[include]\n\tpath = "+outside+"\n")
	before := readTest(t, outside)
	if _, err := CaptureAttachmentConsent(context.Background(), m.worktree, m.dataRoot); err != nil {
		t.Fatal("metadata-only qualification executed private Git config", err)
	}
	if readTest(t, outside) != before {
		t.Fatal("external config changed")
	}
}

func TestAttachmentGuardPrivateAndSourceGitMustBePhysicallyDistinct(t *testing.T) {
	if err := distinctAttachmentRepositories("device:inode:dir", "device:inode:dir"); err != ErrAttachmentBlocked {
		t.Fatal("physical repository alias was approved", err)
	}
	if err := distinctAttachmentRepositories("device:source:dir", "device:private:dir"); err != nil {
		t.Fatal("distinct physical repositories refused", err)
	}
}

func TestAttachmentGuardDoesNotPublishOrRemoveForeignStagingReplacement(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("private-name"), "DUMMY")
	requireTrack(t, m, "private-name")
	c := attachmentGuardCapture(t, m)
	target := attachmentGuardTarget(t, m, base)
	// Remove only the synthetic pre-existing rule so guarded attachment needs
	// an exclude replacement and exposes its staging boundary.
	exclude := filepath.Join(m.common, "info", "exclude")
	writeTest(t, exclude, "# owned fixture\n")
	s := NewAttachmentSession(context.Background())
	defer s.Close()
	foreign := ""
	s.beforeMutation = func(effect string) {
		if effect != "exclude-replace" {
			return
		}
		entries, err := os.ReadDir(filepath.Dir(exclude))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".ygg-write-") {
				foreign = filepath.Join(filepath.Dir(exclude), entry.Name())
				if err := os.Rename(foreign, filepath.Join(t.TempDir(), "original-staging")); err != nil {
					t.Fatal(err)
				}
				writeTest(t, foreign, "FOREIGN_STAGING_BYTES")
				return
			}
		}
		t.Fatal("no owned staging file at replacement boundary")
	}
	r, err := s.Attach(target, m.dataRoot, c)
	if err == nil || r.Outcome != "unknown" || !r.Changed || foreign == "" {
		t.Fatal("foreign staging was accepted", r, err)
	}
	if readTest(t, foreign) != "FOREIGN_STAGING_BYTES" || readTest(t, exclude) != "# owned fixture\n" {
		t.Fatal("foreign file was published or cleaned up")
	}
}

func TestAttachmentGuardV1File(t *testing.T) {
	m, _ := attachmentGuardFixture(t)
	writeTest(t, m.central("legacy"), "fixture")
	b, err := json.Marshal(struct {
		Version int      `json:"version"`
		Common  string   `json:"source_common_dir"`
		Paths   []string `json:"managed_paths"`
	}{1, m.common, []string{"legacy"}})
	if err != nil {
		t.Fatal(err)
	}
	writeTest(t, filepath.Join(m.root, "config.json"), string(b))
	c := attachmentGuardCapture(t, m)
	if c.MappingCount != 1 {
		t.Fatal("v1 file was not recognized")
	}
	if err = ValidateAttachmentConsent(context.Background(), m.worktree, m.dataRoot, c); err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentGuardGitRunsOutsideStoreLock(t *testing.T) {
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("local/settings"), "fixture")
	requireTrack(t, m, "local/settings")
	c := attachmentGuardCapture(t, m)
	target := attachmentGuardTarget(t, m, base)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "guard-bin")
	if err = os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/bin/sh\nif test -e \"$YGG_GUARD_TEST_LOCK\"; then exit 97; fi\nexec \"$YGG_GUARD_REAL_GIT\" \"$@\"\n"
	if err = os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YGG_GUARD_TEST_LOCK", filepath.Join(m.root, "lock"))
	t.Setenv("YGG_GUARD_REAL_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r, err := AttachApproved(context.Background(), target, m.dataRoot, c)
	if err != nil || r.LinksCreated != 1 || !r.ReleaseHealthy {
		t.Fatalf("Git lock boundary: %+v %v", r, err)
	}
}
