//go:build linux || darwin

package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func removalFixture(t *testing.T) (*Manager, string, string, AttachmentConsent) {
	t.Helper()
	m, base := setup(t)
	requireInit(t, m)
	for _, p := range []string{"local/settings", "vault/entry", "spare"} {
		writeTest(t, m.source(p), "private removal fixture")
	}
	for _, p := range []string{"local/settings", "vault", "spare"} {
		requireTrack(t, m, p)
	}
	target := attachmentGuardTarget(t, m, base)
	for _, p := range []string{"local/settings", "vault"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(target, p)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(m.central(p), filepath.Join(target, p)); err != nil {
			t.Fatal(err)
		}
	}
	return m, base, target, attachmentGuardCapture(t, m)
}

// Snapshot all fixture bytes and lstat metadata, without following source links.
// This includes store history/config, both indices, excludes, and lock absence.
func removalTree(t *testing.T, root string) map[string]string {
	t.Helper()
	result := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		id, err := removalStatWitness(st)
		if err != nil {
			return err
		}
		var value string
		if st.Mode()&os.ModeSymlink != 0 {
			value, err = os.Readlink(p)
		} else if !d.IsDir() {
			var b []byte
			b, err = os.ReadFile(p)
			value = string(b)
		}
		result[p] = guardDigest(id, value)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func removalUnchanged(t *testing.T, base string, check func()) {
	t.Helper()
	before := removalTree(t, base)
	check()
	if !reflect.DeepEqual(before, removalTree(t, base)) {
		t.Fatal("read-only removal guard changed fixture metadata or bytes")
	}
}

func removalSession(t *testing.T) *AttachmentSession {
	t.Helper()
	s := NewAttachmentSession(context.Background())
	t.Cleanup(s.Close)
	s.beforeMutation = func(string) { t.Fatal("read guard invoked mutation callback") }
	s.afterMutation = func(string) { t.Fatal("read guard invoked effect callback") }
	s.beforeRelease = func(string) { t.Fatal("read guard acquired a lease") }
	return s
}

func TestRemovalProtectionExactLinksAndMissingRoots(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "linked", true: "missing"}[missing], func(t *testing.T) {
			m, base, target, consent := removalFixture(t)
			if missing {
				for _, p := range []string{"local/settings", "vault"} {
					if err := os.Remove(filepath.Join(target, p)); err != nil {
						t.Fatal(err)
					}
				}
			}
			s := removalSession(t)
			removalUnchanged(t, base, func() {
				first, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
				if err != nil || len(first.Digest()) != 64 || len(first.CanonicalDigest()) != 64 {
					t.Fatalf("preflight: %v", err)
				}
				for _, p := range []string{"local/settings", "vault"} {
					if first.IsApprovedLink(p) != !missing {
						t.Fatal("incorrect exact link classification")
					}
				}
				for _, p := range []string{"", "spare", "vault/", "vault//", "vault/entry", "vaultish", "local", "./vault", "local/../vault", filepath.Join(target, "vault")} {
					if first.IsApprovedLink(p) {
						t.Fatal("non-exact path approved")
					}
				}
				last, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
				if err != nil || first.Digest() != last.Digest() || first.CanonicalDigest() != last.CanonicalDigest() {
					t.Fatalf("stable metadata changed descriptor: %v", err)
				}
				if err = s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, last.CanonicalDigest()); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
	if (RemovalProtection{}).IsApprovedLink("vault") || (RemovalProtection{}).CanonicalDigest() != "" {
		t.Fatal("zero descriptor approves a link or supplies a canonical baseline")
	}
}

func TestRemovalProtectionRefusesUnsafeMappingsWithoutEffects(t *testing.T) {
	for _, mutation := range []string{"file", "directory", "detached-directory", "wrong-link", "relative-link", "dangling-link", "parent-link", "tracked", "tracked-alias", "tracked-descendant", "canonical-link", "canonical-missing", "canonical-child-link", "canonical-alias"} {
		t.Run(mutation, func(t *testing.T) {
			m, base, target, consent := removalFixture(t)
			p := filepath.Join(target, "local/settings")
			switch mutation {
			case "detached-directory":
				p = filepath.Join(target, "vault")
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				writeTest(t, filepath.Join(p, "entry"), "detached directory copy")
			case "file", "directory", "wrong-link", "relative-link", "dangling-link":
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				switch mutation {
				case "file":
					writeTest(t, p, "detached")
				case "directory":
					if err := os.Mkdir(p, 0700); err != nil {
						t.Fatal(err)
					}
				default:
					link := m.central("spare")
					if mutation == "dangling-link" {
						link = filepath.Join(base, "does-not-exist")
					} else if mutation == "relative-link" {
						var err error
						link, err = filepath.Rel(filepath.Dir(p), m.central("local/settings"))
						if err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Symlink(link, p); err != nil {
						t.Fatal(err)
					}
				}
			case "parent-link":
				parent := filepath.Dir(p)
				if err := os.Rename(parent, parent+"-saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(parent+"-saved", parent); err != nil {
					t.Fatal(err)
				}
			case "tracked":
				gitTest(t, target, "add", "-f", "local/settings")
			case "tracked-alias":
				if err := os.Link(p, filepath.Join(target, "local/alias")); err != nil {
					t.Fatal(err)
				}
				gitTest(t, target, "add", "-f", "local/alias")
			case "tracked-descendant":
				// A tracked descendant claims the entire configured directory.
				oid := gitTest(t, target, "rev-parse", "HEAD:public.txt")
				gitTest(t, target, "update-index", "--add", "--cacheinfo", "100644,"+oid+",vault/tracked")
			case "canonical-link", "canonical-missing":
				if err := os.Remove(m.central("local/settings")); err != nil {
					t.Fatal(err)
				}
				if mutation == "canonical-link" {
					if err := os.Symlink(m.central("spare"), m.central("local/settings")); err != nil {
						t.Fatal(err)
					}
				}
			case "canonical-child-link":
				if err := os.Symlink(m.central("spare"), m.central("vault/unsafe")); err != nil {
					t.Fatal(err)
				}
			case "canonical-alias":
				if err := os.Remove(m.central("spare")); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(m.central("local/settings"), m.central("spare")); err != nil {
					t.Fatal(err)
				}
			}
			s := removalSession(t)
			removalUnchanged(t, base, func() {
				result, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
				if err != ErrAttachmentBlocked || result.Digest() != "" || result.CanonicalDigest() != "" || result.IsApprovedLink("vault") {
					t.Fatalf("unsafe mapping accepted or unsafe error: %v", err)
				}
			})
		})
	}
}

func TestRemovalProtectionConsentAndControlDrift(t *testing.T) {
	for _, mutation := range []string{"consent", "config-bytes", "config-inode", "root", "lock", "marker", "authorized-marker"} {
		t.Run(mutation, func(t *testing.T) {
			m, base, target, consent := removalFixture(t)
			s := removalSession(t)
			protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(m.root, "config.json")
			want := ErrAttachmentConsentChanged
			switch mutation {
			case "consent":
				consent.MappingCount++
			case "config-bytes":
				writeTest(t, p, readTest(t, p)+"\n")
			case "config-inode":
				body := readTest(t, p)
				if err := os.Rename(p, p+".saved"); err != nil {
					t.Fatal(err)
				}
				writeTest(t, p, body)
			case "root":
				if err := os.Rename(m.root, m.root+".saved"); err != nil {
					t.Fatal(err)
				}
			case "lock":
				writeTest(t, filepath.Join(m.root, "lock"), "unowned lease")
				want = ErrAttachmentBusy
			case "marker", "authorized-marker":
				writeTest(t, filepath.Join(m.common, "hooks", ".ygg-post-checkout.json"), "marker")
				if mutation == "authorized-marker" {
					s.budget.allowManaged = &ManagedHookBinding{}
				}
				want = ErrAttachmentBlocked
			}
			removalUnchanged(t, base, func() {
				if _, err := s.CheckProtectedRemoval(target, m.dataRoot, consent); err != want {
					t.Fatalf("preflight drift: %v", err)
				}
				if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != want {
					t.Fatalf("survivor drift: %v", err)
				}
			})
		})
	}
}

func TestRemovalProtectionAbsentCannotAdoptInitializedStore(t *testing.T) {
	m, base := setup(t)
	target := attachmentGuardTarget(t, m, base)
	consent := attachmentGuardCapture(t, m)
	s := removalSession(t)
	var canonicalDigest string
	removalUnchanged(t, base, func() {
		p, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
		if err != nil || p.Digest() == "" || p.IsApprovedLink("anything") {
			t.Fatalf("absent preflight: %v", err)
		}
		canonicalDigest = p.CanonicalDigest()
		if err = s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, canonicalDigest); err != nil {
			t.Fatal(err)
		}
	})
	requireInit(t, m)
	removalUnchanged(t, base, func() {
		if _, err := s.CheckProtectedRemoval(target, m.dataRoot, consent); err != ErrAttachmentConsentChanged {
			t.Fatalf("adopted new store: %v", err)
		}
		if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, canonicalDigest); err != ErrAttachmentConsentChanged {
			t.Fatalf("survivor adopted new store: %v", err)
		}
	})
}

func TestRemovalProtectionMetadataReplacementChangesDigest(t *testing.T) {
	for _, replacement := range []string{"link", "source", "canonical", "canonical-child"} {
		t.Run(replacement, func(t *testing.T) {
			m, base, target, consent := removalFixture(t)
			s := removalSession(t)
			first, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(target, "local/settings")
			switch replacement {
			case "link":
				if err = os.Rename(p, p+".saved"); err == nil {
					err = os.Symlink(m.central("local/settings"), p)
				}
			case "source":
				if err = os.Rename(target, target+".saved"); err == nil {
					err = os.Mkdir(target, 0700)
				}
				if err == nil {
					writeTest(t, filepath.Join(target, ".git"), readTest(t, filepath.Join(target+".saved", ".git")))
				}
			case "canonical", "canonical-child":
				p = m.central("local/settings")
				if replacement == "canonical-child" {
					p = m.central("vault/entry")
				}
				body := readTest(t, p)
				if err = os.Rename(p, p+".saved"); err == nil {
					writeTest(t, p, body)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			removalUnchanged(t, base, func() {
				last, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
				if err != nil || first.Digest() == last.Digest() {
					t.Fatalf("replacement did not change descriptor: %v", err)
				}
				canonicalChanged := replacement == "canonical" || replacement == "canonical-child"
				if (first.CanonicalDigest() != last.CanonicalDigest()) != canonicalChanged {
					t.Fatal("canonical digest includes source/link state or misses canonical replacement")
				}
			})
		})
	}
}

func TestRemovalSurvivorsIgnoreDetachedSourceButValidateCanonicalNodes(t *testing.T) {
	m, base, target, consent := removalFixture(t)
	for _, p := range []string{"local/settings", "vault"} {
		if err := os.Remove(m.source(p)); err != nil {
			t.Fatal(err)
		}
	}
	writeTest(t, m.source("local/settings"), "local copy")
	writeTest(t, m.source("vault/entry"), "local directory copy")
	s := removalSession(t)
	protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	removalUnchanged(t, base, func() {
		if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != nil {
			t.Fatalf("local source copies affected survivors: %v", err)
		}
	})
	if err := os.Symlink(m.central("spare"), m.central("vault/unsafe")); err != nil {
		t.Fatal(err)
	}
	removalUnchanged(t, base, func() {
		if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != ErrAttachmentBlocked {
			t.Fatalf("unsafe canonical subtree survived: %v", err)
		}
	})
}

func TestRemovalSurvivorsRequirePreRemovalCanonicalBaseline(t *testing.T) {
	for _, mutation := range []string{"same-bytes-new-inode", "directory-child-deleted", "mtime", "mode", "in-place-write"} {
		t.Run(mutation, func(t *testing.T) {
			m, base, target, consent := removalFixture(t)
			s := removalSession(t)
			protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.RemoveAll(target); err != nil {
				t.Fatal(err)
			}
			p := m.central("local/settings")
			before, err := os.Lstat(p)
			if err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "same-bytes-new-inode":
				body := readTest(t, p)
				if err = os.Rename(p, p+".saved"); err != nil {
					t.Fatal(err)
				}
				writeTest(t, p, body)
				// Preserve size, mode and mtime so the inode is the decisive witness.
				if err = os.Chtimes(p, before.ModTime(), before.ModTime()); err != nil {
					t.Fatal(err)
				}
				after, err := os.Lstat(p)
				if err != nil || os.SameFile(before, after) {
					t.Fatal("fixture did not replace the canonical inode")
				}
			case "directory-child-deleted":
				if err = os.Remove(m.central("vault/entry")); err != nil {
					t.Fatal(err)
				}
			case "mtime":
				changed := before.ModTime().Add(time.Hour)
				if err = os.Chtimes(p, changed, changed); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err = os.Chmod(p, 0400); err != nil {
					t.Fatal(err)
				}
			case "in-place-write":
				writeTest(t, p, "changed canonical bytes with a different size")
			}
			removalUnchanged(t, base, func() {
				// Repeated postchecks see stable, structurally valid metadata, but
				// neither may rebase the carried pre-removal canonical witness.
				for i := 0; i < 2; i++ {
					if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != ErrAttachmentConsentChanged {
						t.Fatalf("stable post-removal drift blessed: %v", err)
					}
				}
			})
		})
	}
}

func TestRemovalCanonicalDigestIndependentOfSelectedWorktree(t *testing.T) {
	m, base, target, consent := removalFixture(t)
	s := removalSession(t)
	removalUnchanged(t, base, func() {
		protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
		if err != nil {
			t.Fatal(err)
		}
		// The original source also has a linked spare root, absent in target.
		source, err := s.CheckProtectedRemoval(m.worktree, m.dataRoot, consent)
		if err != nil {
			t.Fatal(err)
		}
		if protection.CanonicalDigest() != source.CanonicalDigest() || protection.Digest() == source.Digest() {
			t.Fatal("canonical baseline depends on selection or whole digest lost target identity")
		}
		if err = s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRemovalSurvivorsRejectInvalidCanonicalBaseline(t *testing.T) {
	m, base, target, consent := removalFixture(t)
	s := removalSession(t)
	protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
	if err != nil {
		t.Fatal(err)
	}
	removalUnchanged(t, base, func() {
		for _, baseline := range []string{"", protection.CanonicalDigest()[:63], protection.CanonicalDigest() + "0", "g" + protection.CanonicalDigest()[1:], strings.Repeat("0", 64)} {
			if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, baseline); err != ErrAttachmentConsentChanged {
				t.Fatalf("invalid or mismatched canonical baseline accepted: %v", err)
			}
		}
	})
}

func TestRemovalProtectionNoPrivateGitIncludesOrHooks(t *testing.T) {
	m, base, target, consent := removalFixture(t)
	outside := filepath.Join(base, "invalid-include")
	writeTest(t, outside, "not a git configuration [")
	config := filepath.Join(m.private(), ".git", "config")
	writeTest(t, config, readTest(t, config)+"\n[include]\n\tpath = "+outside+"\n")
	marker := filepath.Join(base, "hook-executed")
	hook := filepath.Join(m.common, "hooks", "post-checkout")
	writeTest(t, hook, "#!/bin/sh\n: > '"+marker+"'\n")
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	probe := t.TempDir()
	trace := filepath.Join(probe, "git-trace")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// Observe every subprocess, reject private Git and any private lease, and
	// permit only the existing source-discovery/ownership read probes.
	writeTest(t, filepath.Join(probe, "git"), `#!/bin/sh
test ! -e "$REMOVAL_LOCK" || exit 91
command=
for arg do
    case "$arg" in
        "--git-dir=$REMOVAL_PRIVATE"|"--work-tree=$REMOVAL_PRIVATE_TREE") exit 92 ;;
        rev-parse|worktree|ls-files|ls-tree|symbolic-ref|show-ref) command=$arg ;;
    esac
done
test -n "$command" || exit 93
printf '%s\n' "$@" >> "$REMOVAL_TRACE"
exec "$REMOVAL_REAL_GIT" "$@"
`)
	if err = os.Chmod(filepath.Join(probe, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REMOVAL_LOCK", filepath.Join(m.root, "lock"))
	t.Setenv("REMOVAL_PRIVATE", filepath.Join(m.private(), ".git"))
	t.Setenv("REMOVAL_PRIVATE_TREE", m.private())
	t.Setenv("REMOVAL_TRACE", trace)
	t.Setenv("REMOVAL_REAL_GIT", realGit)
	t.Setenv("PATH", probe)
	s := removalSession(t)
	removalUnchanged(t, base, func() {
		protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(readTest(t, trace), "ls-files") || strings.Contains(readTest(t, trace), m.private()) {
		t.Fatal("missing read probes or unexpected private Git execution")
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal("hook executed")
	}
}

func TestRemovalProtectionSharedLimitsAndSafeErrors(t *testing.T) {
	m, base, target, consent := removalFixture(t)
	s := removalSession(t)
	before := s.budget.nodes
	protection, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
	if err != nil {
		t.Fatal(err)
	}
	if s.budget.nodes <= before {
		t.Fatal("guard did not charge shared budget")
	}
	s.budget.nodes = guardNodes
	removalUnchanged(t, base, func() {
		if _, err := s.CheckProtectedRemoval(target, m.dataRoot, consent); err != ErrAttachmentLimit {
			t.Fatalf("preflight limit: %v", err)
		}
		if err := s.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); err != ErrAttachmentLimit {
			t.Fatalf("survivor limit: %v", err)
		}
	})
	canceled := removalSession(t)
	canceled.Close()
	if _, err := canceled.CheckProtectedRemoval(target, m.dataRoot, consent); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if err := canceled.CheckRemovalSurvivors(m.worktree, m.dataRoot, consent, protection.CanonicalDigest()); !errors.Is(err, context.Canceled) {
		t.Fatalf("survivor cancellation: %v", err)
	}
	clean := removalSession(t)
	if _, err := clean.CheckProtectedRemoval(filepath.Join(base, "private-name-absent"), m.dataRoot, consent); err == nil || strings.Contains(err.Error(), base) || strings.Contains(err.Error(), "private-name") {
		t.Fatal("unsafe discovery error")
	}
}

func TestRemovalProtectionRefusesDriftBetweenScans(t *testing.T) {
	m, _, target, consent := removalFixture(t)
	probe := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// The second discovery substitutes an equal-text, different-inode link.
	// Fault injection stays outside production code and mutation callbacks.
	writeTest(t, filepath.Join(probe, "git"), `#!/bin/sh
case " $* " in
    *" worktree list "*)
        if test -e "$REMOVAL_SEEN"; then
            mv "$REMOVAL_LINK" "$REMOVAL_LINK.saved" || exit 91
            ln -s "$REMOVAL_CENTRAL" "$REMOVAL_LINK" || exit 92
        else
            : > "$REMOVAL_SEEN"
        fi ;;
esac
exec "$REMOVAL_REAL_GIT" "$@"
`)
	if err = os.Chmod(filepath.Join(probe, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REMOVAL_REAL_GIT", realGit)
	t.Setenv("REMOVAL_SEEN", filepath.Join(probe, "seen"))
	t.Setenv("REMOVAL_LINK", filepath.Join(target, "local/settings"))
	t.Setenv("REMOVAL_CENTRAL", m.central("local/settings"))
	t.Setenv("PATH", probe+string(os.PathListSeparator)+os.Getenv("PATH"))
	s := removalSession(t)
	removalUnchanged(t, m.root, func() {
		p, err := s.CheckProtectedRemoval(target, m.dataRoot, consent)
		if err != ErrAttachmentConsentChanged || p.Digest() != "" || p.IsApprovedLink("local/settings") {
			t.Fatalf("blessed a replacement between scans: %v", err)
		}
	})
}
