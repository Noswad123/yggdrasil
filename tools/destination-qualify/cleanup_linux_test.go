//go:build linux && (amd64 || arm64)

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/destination"
)

// Only metadata inspection is real. No admission, filesystem proof, ioctl,
// native fixture API, or consumer worker is invoked by these tests.
func cleanupTestRun(t *testing.T) *ownedRun {
	t.Helper()
	parent := testBundleDirectory(t)
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	i, err := destination.InspectRoot(context.Background(), parent)
	if err != nil {
		t.Fatal(err)
	}
	ref := i.Ref()
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	o := options{Root: parent, Profile: "btrfs", Run: true, Quiescent: true, RootIdentity: ref.Identity,
		DestinationPolicy: destination.PolicyDigest(), StagingPolicy: destination.StagingPolicyDigest()}
	r, err := createRunWith(context.Background(), o, func(ctx context.Context, root, profile string) (observation, error) {
		if root != parent || profile != "btrfs" {
			t.Fatal("unexpected fake preflight")
		}
		return observation{RootIdentity: ref.Identity, Filesystem: profile, Profile: profileName(profile)}, ctx.Err()
	})
	if r != nil {
		t.Cleanup(func() {
			if r.root != nil {
				if err := r.root.Close(); err != nil {
					t.Error(err)
				}
				r.root = nil
			}
			if r.parent != nil {
				if err := r.parent.Close(); err != nil {
					t.Error(err)
				}
				r.parent = nil
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func cleanupTestFile(t *testing.T, r *ownedRun, name string, executable bool) string {
	t.Helper()
	if err := r.allow(name, pathRule{Executable: executable}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.Path, name)
	mode := os.FileMode(0600)
	if executable {
		mode = 0700
	}
	testBundleWrite(t, p, []byte("inert owned fixture\n"), mode)
	cleanupTestRecordOrigin(t, r, name)
	return p
}

func cleanupTestRecordOrigin(t *testing.T, r *ownedRun, name string) {
	t.Helper()
	fd, err := unix.Open(filepath.Join(r.Path, name), unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "cleanup-test-origin")
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := r.recordOrigin(filepath.ToSlash(name), f); err != nil {
		t.Fatal(err)
	}
}

func cleanupTestDirectory(t *testing.T, r *ownedRun, name string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(r.Path, name), 0700); err != nil {
		t.Fatal(err)
	}
	cleanupTestRecordOrigin(t, r, name)
}

func cleanupTestClosed(t *testing.T, files ...*os.File) {
	t.Helper()
	for _, f := range files {
		if f == nil {
			continue
		}
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("owned handle not closed: %v", err)
		}
	}
}

func TestCleanupOwnedRunSuccess(t *testing.T) {
	r := cleanupTestRun(t)
	parent, root := r.parent, r.root
	if _, err := r.makeDir(context.Background(), "case"); err != nil {
		t.Fatal(err)
	}
	cleanupTestFile(t, r, "case/data", false)
	cleanupTestFile(t, r, "case/tool", true)
	sibling := filepath.Join(r.Parent, "sibling")
	testBundleWrite(t, sibling, []byte("not owned"), 0600)
	if err := cleanupOwnedRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	cleanupTestClosed(t, parent, root)
	if r.parent != nil || r.root != nil {
		t.Fatal("closed handles retained")
	}
	if _, err := os.Lstat(r.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run retained: %v", err)
	}
	if data, err := os.ReadFile(sibling); err != nil || string(data) != "not owned" {
		t.Fatal("sibling changed", err)
	}
	if s, err := os.Stat(r.Parent); err != nil || !s.IsDir() {
		t.Fatal("selected root removed", err)
	}
}

func TestCleanupRefusesWholeTreeBeforeUnlink(t *testing.T) {
	for _, kind := range []string{"unknown-file", "unknown-directory", "symlink", "fifo", "hardlink", "ready-alias", "mode000", "directory-mode", "executable-mode", "special-mode", "root-mode", "parent-mode", "mount-drift", "owner-drift", "missing-identity", "parent-identity", "nil-root", "nil-parent", "closed-root", "closed-parent", "canceled", "nil-context", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			r := cleanupTestRun(t)
			parent, root := r.parent, r.root
			sentinel := cleanupTestFile(t, r, "sentinel", false)
			bad := filepath.Join(r.Path, "bad")
			ctx := context.Background()
			var err error
			switch kind {
			case "unknown-file":
				testBundleWrite(t, bad, nil, 0600)
			case "unknown-directory":
				err = os.Mkdir(bad, 0700)
			case "symlink":
				r.allowed["bad"] = pathRule{}
				err = os.Symlink("sentinel", bad)
			case "fifo":
				r.allowed["bad"] = pathRule{}
				err = unix.Mkfifo(bad, 0600)
			case "hardlink":
				r.allowed["bad"] = pathRule{}
				err = os.Link(sentinel, bad)
			case "ready-alias":
				ready := cleanupTestFile(t, r, "ready.json", false)
				r.allowed[".ready-staging.json"] = pathRule{}
				err = os.Link(ready, filepath.Join(r.Path, ".ready-staging.json"))
			case "mode000":
				cleanupTestFile(t, r, "bad", false)
				err = os.Chmod(bad, 0000)
			case "directory-mode":
				r.allowed["bad"] = pathRule{Directory: true}
				err = os.Mkdir(bad, 0755)
			case "executable-mode":
				cleanupTestFile(t, r, "bad", false)
				err = os.Chmod(bad, 0700)
			case "special-mode":
				cleanupTestFile(t, r, "bad", false)
				err = os.Chmod(bad, 0600|os.ModeSetuid)
			case "root-mode":
				err = os.Chmod(r.Path, 0000)
				t.Cleanup(func() {
					if err := os.Chmod(r.Path, 0700); err != nil {
						t.Error(err)
					}
				})
			case "parent-mode":
				err = os.Chmod(r.Parent, 0755)
			case "mount-drift":
				r.rootID.Mount++
			case "owner-drift":
				r.rootID.UID++
			case "missing-identity":
				r.rootID = objectID{}
			case "parent-identity":
				r.parentID = objectID{}
			case "nil-root":
				err = r.root.Close()
				r.root = nil
				r.rootID = objectID{}
			case "nil-parent":
				err = r.parent.Close()
				r.parent = nil
			case "closed-root":
				err = r.root.Close()
			case "closed-parent":
				err = r.parent.Close()
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "nil-context":
				ctx = nil
			case "oversize":
				r.allowed["bad"] = pathRule{}
				testBundleWrite(t, bad, nil, 0600)
				err = os.Truncate(bad, (4<<20)+1)
				if err == nil {
					cleanupTestRecordOrigin(t, r, "bad")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := cleanupOwnedRun(ctx, r); !errors.Is(err, errCleanup) {
				t.Fatalf("unsafe tree accepted: %v", err)
			}
			cleanupTestClosed(t, parent, root)
			if kind == "root-mode" {
				if err := os.Chmod(r.Path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Lstat(sentinel); err != nil {
				t.Fatal("known sentinel deleted before scan refusal", err)
			}
			if _, err := os.Lstat(r.Path); err != nil {
				t.Fatal("run deleted on refusal", err)
			}
		})
	}
}

func TestCleanupNamedReplacementsRetained(t *testing.T) {
	for _, replaceParent := range []bool{false, true} {
		t.Run(map[bool]string{false: "run", true: "selected-root"}[replaceParent], func(t *testing.T) {
			r := cleanupTestRun(t)
			parent, root := r.parent, r.root
			cleanupTestFile(t, r, "sentinel", false)
			old, named := r.Path+"-held", r.Path
			if replaceParent {
				old, named = r.Parent+"-held", r.Parent
			}
			if err := os.Rename(named, old); err != nil {
				t.Fatal(err)
			}
			// Keep framework teardown responsible for its original exact fixture.
			t.Cleanup(func() {
				if err := os.Remove(filepath.Join(named, "replacement")); err != nil {
					t.Error(err)
				}
				if err := os.Remove(named); err != nil {
					t.Error(err)
				}
				if err := os.Rename(old, named); err != nil {
					t.Error(err)
				}
			})
			if err := os.Mkdir(named, 0700); err != nil {
				t.Fatal(err)
			}
			testBundleWrite(t, filepath.Join(named, "replacement"), nil, 0600)
			if err := cleanupOwnedRun(context.Background(), r); !errors.Is(err, errCleanup) {
				t.Fatalf("replacement adopted: %v", err)
			}
			cleanupTestClosed(t, parent, root)
			sentinel := filepath.Join(old, "sentinel")
			if replaceParent {
				sentinel = filepath.Join(old, r.Name, "sentinel")
			}
			for _, p := range []string{sentinel, filepath.Join(named, "replacement")} {
				if _, err := os.Lstat(p); err != nil {
					t.Fatal("replacement or held tree changed", err)
				}
			}
		})
	}
}

func TestCleanupCompiledFixtureRules(t *testing.T) {
	r := cleanupTestRun(t)
	// These are the compiled fixture sources and rules, not discovered disk names.
	for _, name := range []string{"receive-typescript", "stage-python"} {
		if _, err := r.makeDir(context.Background(), name); err != nil {
			t.Fatal(err)
		}
		sources := fixtureSources(name == "stage-python")
		if err := fixtureAllow(r, name, sources); err != nil {
			t.Fatal(err)
		}
		m, err := fixtureManifest(sources)
		if err != nil {
			t.Fatal(err)
		}
		controls, err := fixtureControls(m, true)
		if err != nil {
			t.Fatal(err)
		}
		baseRelative := filepath.Join(name, fixtureNamespace)
		base := filepath.Join(r.Path, baseRelative)
		cleanupTestDirectory(t, r, baseRelative)
		cleanupTestDirectory(t, r, filepath.Join(baseRelative, "source"))
		for n, data := range controls {
			testBundleWrite(t, filepath.Join(base, n), []byte(data), 0600)
			cleanupTestRecordOrigin(t, r, filepath.Join(baseRelative, n))
		}
		for _, source := range sources {
			p := filepath.Join(base, "source", source.name)
			cleanupTestDirectory(t, r, filepath.Join(baseRelative, "source", filepath.Dir(source.name)))
			rel, err := filepath.Rel(r.Path, p)
			if err != nil {
				t.Fatal(err)
			}
			rule, ok := r.allowed[filepath.ToSlash(rel)]
			if !ok {
				t.Fatal("missing compiled source rule")
			}
			mode := os.FileMode(0600)
			if rule.Executable {
				mode = 0700
			}
			testBundleWrite(t, p, []byte(source.data), mode)
			cleanupTestRecordOrigin(t, r, rel)
		}
	}
	if err := cleanupOwnedRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupBudgetsRetainSentinel(t *testing.T) {
	for _, kind := range []string{"nodes", "depth", "sum"} {
		t.Run(kind, func(t *testing.T) {
			r := cleanupTestRun(t)
			sentinel := cleanupTestFile(t, r, "sentinel", false)
			switch kind {
			case "nodes":
				r.allowed["many"] = pathRule{Directory: true}
				cleanupTestDirectory(t, r, "many")
				for i := 0; i < 512; i++ {
					// Bypass registration limits only to exercise the scan's own bound.
					name := filepath.Join("many", "n"+strconv.Itoa(i))
					r.allowed[name] = pathRule{}
					testBundleWrite(t, filepath.Join(r.Path, name), nil, 0600)
					cleanupTestRecordOrigin(t, r, name)
				}
			case "depth":
				rel := ""
				for i := 0; i < 17; i++ {
					if rel != "" {
						rel += "/"
					}
					rel += "d"
					r.allowed[rel] = pathRule{Directory: true}
					cleanupTestDirectory(t, r, rel)
				}
			case "sum":
				for _, name := range []string{"one", "two"} {
					r.allowed[name] = pathRule{}
					p := filepath.Join(r.Path, name)
					testBundleWrite(t, p, nil, 0600)
					if err := os.Truncate(p, 3<<20); err != nil {
						t.Fatal(err)
					}
					cleanupTestRecordOrigin(t, r, name)
				}
			}
			if err := cleanupOwnedRun(context.Background(), r); !errors.Is(err, errCleanup) {
				t.Fatalf("budget accepted: %v", err)
			}
			if _, err := os.Lstat(sentinel); err != nil {
				t.Fatal("sentinel deleted", err)
			}
		})
	}
}

func TestCleanupAllowedReplacementsAndMissingOriginsRetained(t *testing.T) {
	for _, kind := range []string{"fixture-directory", "leaf", "missing-origin"} {
		t.Run(kind, func(t *testing.T) {
			r := cleanupTestRun(t)
			parent, root := r.parent, r.root
			sentinel := cleanupTestFile(t, r, "sentinel", false)
			const contents = "inert owned fixture\n"
			var retained []string
			switch kind {
			case "fixture-directory":
				casePath, err := r.makeDir(context.Background(), "case")
				if err != nil {
					t.Fatal(err)
				}
				cleanupTestFile(t, r, "case/data", false)
				held := filepath.Join(r.Parent, "held-case")
				if err := os.Rename(casePath, held); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(casePath, 0700); err != nil {
					t.Fatal(err)
				}
				replacement := filepath.Join(casePath, "data")
				testBundleWrite(t, replacement, []byte(contents), 0600)
				retained = []string{replacement, filepath.Join(held, "data")}
			case "leaf":
				named := cleanupTestFile(t, r, "data", false)
				held := filepath.Join(r.Parent, "held-data")
				if err := os.Rename(named, held); err != nil {
					t.Fatal(err)
				}
				// Keep the sealed inode alive while installing identical new bytes.
				testBundleWrite(t, named, []byte(contents), 0600)
				retained = []string{named, held}
			case "missing-origin":
				if err := r.allow("data", pathRule{}); err != nil {
					t.Fatal(err)
				}
				named := filepath.Join(r.Path, "data")
				testBundleWrite(t, named, []byte(contents), 0600)
				if _, recorded := r.origins["data"]; recorded {
					t.Fatal("untrusted leaf unexpectedly has an origin")
				}
				retained = []string{named}
			}
			if err := cleanupOwnedRun(context.Background(), r); !errors.Is(err, errCleanup) {
				t.Fatalf("untrusted allowed occupant adopted: %v", err)
			}
			cleanupTestClosed(t, parent, root)
			for _, p := range append(retained, sentinel) {
				data, err := os.ReadFile(p)
				if err != nil || string(data) != contents {
					t.Fatalf("refusal changed retained evidence %q: %q, %v", p, data, err)
				}
			}
			if _, err := os.Lstat(r.Path); err != nil {
				t.Fatal("refusal removed owned run", err)
			}
		})
	}
}

type cleanupTestContext struct {
	context.Context
	check func()
}

func (c cleanupTestContext) Err() error { c.check(); return c.Context.Err() }

func TestCleanupMidwayCancellationIsUnconfirmed(t *testing.T) {
	r := cleanupTestRun(t)
	parent, root := r.parent, r.root
	paths := []string{cleanupTestFile(t, r, "one", false), cleanupTestFile(t, r, "two", false), cleanupTestFile(t, r, "three", false)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checked := cleanupTestContext{ctx, func() {
		for _, p := range paths {
			if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
				cancel()
				return
			}
		}
	}}
	err := cleanupOwnedRun(checked, r)
	if !errors.Is(err, errCleanup) || !errors.Is(err, context.Canceled) {
		t.Fatalf("partial cleanup falsely confirmed: %v", err)
	}
	cleanupTestClosed(t, parent, root)
	remaining := 0
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			remaining++
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if remaining != 2 {
		t.Fatalf("expected exactly one unlink before cancellation, remaining=%d", remaining)
	}
	if _, err := os.Lstat(r.Path); err != nil {
		t.Fatal("canceled cleanup removed run", err)
	}
}
