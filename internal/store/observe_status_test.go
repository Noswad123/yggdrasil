//go:build linux || darwin

package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestObserveStatusOwnershipSnapshotNormalRepository(t *testing.T) {
	statusCleanGit(t)
	m, base := attachmentGuardFixture(t)
	// setup already owns public.txt: use 206 additional flat root entries to
	// exercise the worst case (no shared pathname prefix to prune).
	for i := 0; i < 206; i++ {
		writeTest(t, m.source(fmt.Sprintf("public-%03d", i)), "public")
	}
	gitTest(t, m.worktree, "add", ".")
	gitTest(t, m.worktree, "commit", "-m", "207 public files")
	for _, p := range []string{"private-a", "private-b", "private-c"} {
		writeTest(t, m.source(p), "private")
		requireTrack(t, m, p)
	}
	linked := attachmentGuardTarget(t, m, base)
	for _, source := range []string{m.worktree, linked} {
		before := statusMetadata(t, base)
		got, err := ObserveStatus(context.Background(), source, m.dataRoot)
		if err != nil || got.State != "observed" || len(got.Files) != 3 {
			t.Fatalf("normal repository hit bound: %v %v", got, err)
		}
		want := "linked"
		if source == linked {
			want = "missing"
		}
		for _, f := range got.Files {
			if f.State != want {
				t.Fatalf("unexpected mapping state: %v", f)
			}
		}
		if !reflect.DeepEqual(before, statusMetadata(t, base)) {
			t.Fatal("ownership snapshot changed metadata")
		}
	}
	// Independent main/selected indices and HEADs must still protect ownership.
	gitTest(t, m.worktree, "add", "-f", "private-a")
	writeTest(t, filepath.Join(linked, "private-b"), "selected public")
	gitTest(t, linked, "add", "-f", "private-b")
	gitTest(t, linked, "commit", "-m", "selected ownership")
	gitTest(t, linked, "rm", "--cached", "private-b") // HEAD guards staged deletion.
	got, err := ObserveStatus(context.Background(), linked, m.dataRoot)
	if err != nil || len(got.Files) != 3 || got.Files[0].State != "tracked" || got.Files[1].State != "tracked" || got.Files[2].State != "missing" {
		t.Fatalf("independent ownership lost: %v %v", got, err)
	}
}

func TestObserveStatusProbeReplacementFences(t *testing.T) {
	for _, replace := range []string{"source", "root", "config"} {
		t.Run(replace, func(t *testing.T) {
			statusCleanGit(t)
			m, _ := attachmentGuardFixture(t)
			writeTest(t, m.source("secret"), "private")
			requireTrack(t, m, "secret")
			g := guardBudget{ctx: context.Background()}
			pinned, err := g.manager(m.worktree, m.dataRoot)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = g.observeStatusUsing(pinned, func(p *Manager) ([]string, error) {
				names, err := g.statusOwnership(p)
				if err != nil {
					return nil, err
				}
				switch replace {
				case "config":
					path := filepath.Join(m.root, "config.json")
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(path, path+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, b, 0600); err != nil {
						t.Fatal(err)
					}
				case "root":
					if err := os.Rename(m.root, m.root+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(m.root, 0700); err != nil {
						t.Fatal(err)
					}
				case "source":
					if err := os.Rename(m.worktree, m.worktree+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(m.worktree, 0700); err != nil {
						t.Fatal(err)
					}
				}
				return names, nil
			})
			if err == nil {
				t.Fatal("probe-time replacement escaped fence")
			}
		})
	}
}

func TestObserveStatusOwnershipAliasesAndBounds(t *testing.T) {
	statusCleanGit(t)
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("caf\u00e9"), "private")
	requireTrack(t, m, "caf\u00e9")
	linked := attachmentGuardTarget(t, m, base)
	blob := gitTest(t, m.worktree, "hash-object", "-w", "public.txt")
	gitTest(t, linked, "update-index", "--add", "--cacheinfo", "100644", blob, "cafe\u0301")
	got, err := ObserveStatus(context.Background(), linked, m.dataRoot)
	if err != nil || !reflect.DeepEqual(got.Files, []FileStatus{{"caf\u00e9", "tracked"}}) {
		t.Fatalf("absent normalized alias lost ownership: %v %v", got, err)
	}
	g := guardBudget{ctx: context.Background()}
	pinned, err := g.manager(linked, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	g.nodes = guardNodes
	if _, err := g.statusOwnership(pinned); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("ownership acquisition escaped session node bound")
	}
}

// Metadata snapshot deliberately does not open mapped bodies or Git objects.
func statusMetadata(t *testing.T, root string) map[string]any {
	t.Helper()
	out := map[string]any{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		id, err := guardIdentity(st)
		if err != nil {
			return err
		}
		link := ""
		if st.Mode()&os.ModeSymlink != 0 {
			link, err = os.Readlink(p)
			if err != nil {
				return err
			}
		}
		out[p] = []any{id, st.Mode(), st.Size(), st.ModTime(), link}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func statusCleanGit(t *testing.T) {
	t.Helper()
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestObserveStatusAbsentMainAndLinkedNoWrites(t *testing.T) {
	statusCleanGit(t)
	m, base := setup(t)
	linked := attachmentGuardTarget(t, m, base)
	for _, source := range []string{m.worktree, linked} {
		before := statusMetadata(t, base)
		got, err := ObserveStatus(context.Background(), source, m.dataRoot)
		if err != nil || got.State != "unconfigured" || got.Files != nil {
			t.Fatalf("unexpected absence observation: %v %v", got, err)
		}
		if !reflect.DeepEqual(before, statusMetadata(t, base)) {
			t.Fatal("read changed filesystem metadata")
		}
	}
}

func TestObserveStatusConfiguredMetadataOnly(t *testing.T) {
	statusCleanGit(t)
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("secret"), "private body")
	requireTrack(t, m, "secret")
	linked := attachmentGuardTarget(t, m, base)
	// Mutation-consent markers and hostile private Git config are never consulted.
	writeTest(t, filepath.Join(m.common, "hooks", ".ygg-post-checkout.json"), "not mutation consent")
	writeTest(t, filepath.Join(m.private(), ".git", "config"), "[include]\npath = /must-not-read\n")
	// A noncanonical descendant must not be traversed by the metadata observer.
	writeTest(t, filepath.Join(m.private(), ".git", "objects", "opaque"), "not history")
	if err := os.Chmod(m.central("secret"), 0); err != nil {
		t.Fatal(err)
	}
	check := func(source, want string) {
		t.Helper()
		before := statusMetadata(t, base)
		got, err := ObserveStatus(context.Background(), source, m.dataRoot)
		if err != nil || got.State != "observed" || !reflect.DeepEqual(got.Files, []FileStatus{{"secret", want}}) {
			t.Fatalf("wanted %s: %v %v", want, got, err)
		}
		if !reflect.DeepEqual(before, statusMetadata(t, base)) {
			t.Fatal("observation wrote metadata")
		}
	}
	check(m.worktree, "linked")
	check(linked, "missing")
	writeTest(t, filepath.Join(linked, "secret"), "conflict")
	check(linked, "conflict")
	gitTest(t, linked, "add", "-f", "secret")
	check(linked, "tracked")
	if err := os.Remove(m.central("secret")); err != nil {
		t.Fatal(err)
	}
	check(m.worktree, "store-missing")
}

func TestObserveStatusDirectoryAndHistoryAreOpaque(t *testing.T) {
	statusCleanGit(t)
	m, base := attachmentGuardFixture(t)
	writeTest(t, m.source("local/child"), "private body")
	requireTrack(t, m, "local")
	for _, p := range []string{filepath.Join(m.central("local"), "opaque"), filepath.Join(m.private(), ".git", "objects", "opaque")} {
		if err := os.Symlink("/must-not-traverse", p); err != nil {
			t.Fatal(err)
		}
	}
	writeTest(t, filepath.Join(m.private(), ".git", "config"), "[include]\npath = /must-not-read\n")
	before := statusMetadata(t, base)
	got, err := ObserveStatus(context.Background(), m.worktree, m.dataRoot)
	if err != nil || !reflect.DeepEqual(got.Files, []FileStatus{{"local", "linked"}}) {
		t.Fatalf("opaque descendants affected root status: %v %v", got, err)
	}
	if !reflect.DeepEqual(before, statusMetadata(t, base)) {
		t.Fatal("opaque observation wrote metadata")
	}
}

func TestObserveStatusMalformedLimitAndSourceReplacement(t *testing.T) {
	statusCleanGit(t)
	m, _ := attachmentGuardFixture(t)
	config := filepath.Join(m.root, "config.json")
	writeTest(t, config, "not configuration")
	if _, err := ObserveStatus(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
		t.Fatal("malformed store not blocked")
	}
	writeTest(t, config, strings.Repeat(" ", guardConfigBytes+1))
	if _, err := ObserveStatus(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentLimit) {
		t.Fatal("configuration limit ignored")
	}
	g := guardBudget{ctx: context.Background()}
	pinned, err := g.manager(m.worktree, m.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.worktree, m.worktree+"-retained"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.worktree, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.observeStatus(pinned); err == nil {
		t.Fatal("replaced source accepted")
	}
}

func TestObserveStatusPartialBusyMalformedAndCanceled(t *testing.T) {
	statusCleanGit(t)
	m, _ := setup(t)
	if err := os.MkdirAll(m.root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveStatus(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBlocked) {
		t.Fatal("partial store was not blocked")
	}
	writeTest(t, filepath.Join(m.root, "lock"), "held")
	before := statusMetadata(t, m.root)
	if _, err := ObserveStatus(context.Background(), m.worktree, m.dataRoot); !errors.Is(err, ErrAttachmentBusy) {
		t.Fatal("busy store was not distinguished")
	}
	if !reflect.DeepEqual(before, statusMetadata(t, m.root)) {
		t.Fatal("busy observation changed store")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ObserveStatus(ctx, m.worktree, m.dataRoot); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
}
