//go:build linux || darwin

package worktree

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func kernelOwner(t *testing.T) (string, Engine, *Owner) {
	t.Helper()
	root, e, _ := checkpointFixture(t)
	o, err := AcquireOwner(fixtureContext(t), e, root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	return root, e, o
}

func TestOwnershipAbsentObservationHasNoEffects(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	before := fixtureFiles(t, storage)
	for _, acquire := range []bool{false, true} {
		var err error
		if acquire {
			_, err = AcquireOwner(fixtureContext(t), e, root, false)
		} else {
			_, err = ObserveNamespace(fixtureContext(t), e, root)
		}
		if !errors.Is(err, ErrNamespaceAbsent) {
			t.Fatalf("absence: %v", err)
		}
	}
	checkpointUnchanged(t, storage, before)
	if _, err := os.Lstat(filepath.Join(root, ".git", ownerLockName)); !os.IsNotExist(err) {
		t.Fatal("absent read created lock")
	}
}

func TestOwnershipInitializationSyncFailuresRetainFence(t *testing.T) {
	for _, boundary := range []string{"lock-file", "lock-directory", "namespace-file", "pin-file", "operations-directory", "final-common-directory"} {
		t.Run(boundary, func(t *testing.T) {
			root, e, _ := checkpointFixture(t)
			s, err := Discover(fixtureContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			injected := errors.New("initialization sync failure")
			hooks := secureIOHooks{}
			hooks.fileSync = func(f *os.File) error {
				name := filepath.Base(f.Name())
				if boundary == "lock-file" && name == ownerLockName || boundary == "namespace-file" && name == "namespace.json" || boundary == "pin-file" && name == ownerPinName {
					return injected
				}
				return f.Sync()
			}
			commonCalls := 0
			hooks.dirSync = func(path string) error {
				if path == s.Repository.CommonDir {
					commonCalls++
					if boundary == "lock-directory" && commonCalls == 1 || boundary == "final-common-directory" && commonCalls == 2 {
						return injected
					}
				}
				if boundary == "operations-directory" && filepath.Base(path) == "operations" {
					return injected
				}
				return syncDirectory(path)
			}
			if o, err := acquireOwnerWithHooks(fixtureContext(t), e, root, true, hooks); o != nil || err != ErrStateBlocked {
				t.Fatal("uncertain initialization returned an owner", err)
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != ErrOperationBusy {
				t.Fatal("failed initialization dropped the common fence", err)
			}
			if boundary == "operations-directory" || boundary == "final-common-directory" {
				for _, path := range []string{filepath.Join(e.StateRoot, s.Repository.ID, "namespace.json"), filepath.Join(s.Repository.CommonDir, ownerPinName)} {
					if _, err := os.Stat(path); err != nil {
						t.Fatal("fixture did not reach visible paired manifests", err)
					}
				}
			}
		})
	}
}

func TestOwnershipInitializeReacquireAndCrossRootFence(t *testing.T) {
	root, e, o := kernelOwner(t)
	ns, epoch := o.Namespace(), o.Epoch()
	other := e
	other.StateRoot = filepath.Join(t.TempDir(), "other")
	if _, err := AcquireOwner(fixtureContext(t), other, root, true); !errors.Is(err, ErrOperationBusy) {
		t.Fatalf("cross-root lock: %v", err)
	}
	if _, err := ObserveNamespace(fixtureContext(t), e, root); !errors.Is(err, ErrOperationBusy) {
		t.Fatalf("observe lock: %v", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	observed, err := ObserveNamespace(fixtureContext(t), e, root)
	if err != nil || observed != ns {
		t.Fatalf("namespace changed: %v", err)
	}
	if _, err := AcquireOwner(fixtureContext(t), other, root, true); !errors.Is(err, ErrStateBlocked) {
		t.Fatalf("pin: %v", err)
	}
	next, err := AcquireOwner(fixtureContext(t), e, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if next.Namespace() != ns || next.Epoch() == epoch {
		t.Fatal("immutable namespace / fresh epoch violated")
	}
	if err := o.withOwner(func() error { t.Fatal("closed owner entered"); return nil }); !errors.Is(err, ErrStateBlocked) {
		t.Fatal(err)
	}
}

func TestOwnershipReplacementRefusesAndPreservesForeignLock(t *testing.T) {
	for _, part := range []string{"root", "operations", "pin", "lock"} {
		t.Run(part, func(t *testing.T) {
			_, _, o := kernelOwner(t)
			p := o.ns.Root
			switch part {
			case "operations":
				p = filepath.Join(p, "operations")
			case "pin":
				p = filepath.Join(o.ns.CommonDir, ownerPinName)
			case "lock":
				p = filepath.Join(o.ns.CommonDir, ownerLockName)
			}
			if err := os.Rename(p, p+".saved"); err != nil {
				t.Fatal(err)
			}
			if part == "root" || part == "operations" {
				if err := os.Mkdir(p, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(p, []byte(o.epoch+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := o.withOwner(func() error { t.Fatal("replaced scope accepted"); return nil }); !errors.Is(err, ErrStateBlocked) {
				t.Fatal(err)
			}
			if err := o.Close(); !errors.Is(err, ErrStateBlocked) {
				t.Fatalf("close: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(o.ns.CommonDir, ownerLockName)); err != nil {
				t.Fatal("lock removed", err)
			}
		})
	}
}

func TestOwnershipPartialInitializationIsNotAdopted(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	s, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.StateRoot, s.Repository.ID)
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireOwner(fixtureContext(t), e, root, true); !errors.Is(err, ErrStateBlocked) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Repository.CommonDir, ownerLockName)); !os.IsNotExist(err) {
		t.Fatal("partial namespace acquired a lock")
	}
}

func TestOwnershipPreferencesOnlyObservationHasNoEffects(t *testing.T) {
	for _, text := range []string{`{"version":1}`, `{"malformed":`} {
		t.Run(text, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			path := placementWrite(t, e, s, text)
			beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
			if _, _, _, err := loadNamespace(e, s.Repository); err != ErrNamespaceAbsent {
				t.Fatalf("safe seed was not namespace absence: %v", err)
			}
			if _, err := ObserveNamespace(fixtureContext(t), e, root); err != ErrNamespaceAbsent {
				t.Fatalf("seed observation parsed placement semantics: %v", err)
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrNamespaceAbsent {
				t.Fatalf("seed read admission: %v", err)
			}
			listed := e.Handle(fixtureContext(t), checkpointRequest(t, root, "list", ListParams{}))
			if listed.Error != nil || listed.Page == nil || len(listed.Page.Items) != 1 {
				t.Fatalf("seed blocked read-only inventory: %+v", listed)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeState)
			createAbsent(t, filepath.Join(filepath.Dir(path), "namespace.json"), filepath.Join(filepath.Dir(path), "operations"), filepath.Join(s.Repository.CommonDir, ownerPinName), filepath.Join(s.Repository.CommonDir, ownerLockName))
		})
	}
}

func TestOwnershipUnsafeOrPartialPreferenceSeedsRefuseBeforeGit(t *testing.T) {
	for _, kind := range []string{"malformed", "empty", "extra", "namespace", "operations", "ui-only", "placement-and-ui", "file_mode", "root_mode", "symlink", "hardlink", "oversize", "directory"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "topic"}))
			path := placementWrite(t, e, s, `{"version":1}`)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "malformed":
				createWrite(t, path, `{"version":`, 0600)
			case "empty":
				must(os.Remove(path))
			case "extra":
				createWrite(t, filepath.Join(filepath.Dir(path), "unknown"), "", 0600)
			case "namespace":
				createWrite(t, filepath.Join(filepath.Dir(path), "namespace.json"), "{}", 0600)
			case "operations":
				must(os.Mkdir(filepath.Join(filepath.Dir(path), "operations"), 0700))
			case "ui-only", "placement-and-ui":
				createWrite(t, filepath.Join(filepath.Dir(path), "ui-preferences.json"), `{"version":1}`, 0600)
				if kind == "ui-only" {
					must(os.Remove(path))
				}
			case "file_mode":
				must(os.Chmod(path, 0644))
			case "root_mode":
				must(os.Chmod(filepath.Dir(path), 0755))
			case "symlink":
				target := filepath.Join(storage, "saved-preferences")
				must(os.Rename(path, target))
				must(os.Symlink(target, path))
			case "hardlink":
				must(os.Link(path, filepath.Join(storage, "linked-preferences")))
			case "oversize":
				createWrite(t, path, strings.Repeat(" ", maxPlacementPreferencesBytes+1), 0600)
			case "directory":
				must(os.Remove(path))
				must(os.Mkdir(path, 0700))
			}
			beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
			if kind != "malformed" {
				if _, _, _, err := loadNamespace(e, s.Repository); err != ErrStateBlocked {
					t.Fatalf("unsafe/partial seed treated as absent: %v", err)
				}
				if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != ErrStateBlocked {
					t.Fatalf("unsafe/partial seed adopted: %v", err)
				}
			}
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeGit: func() { t.Fatal("invalid seed reached Git") }})
			if r.Error == nil || r.Receipt != nil || r.Historical {
				t.Fatalf("invalid default-placement create admitted: %+v", r)
			}
			checkpointUnchanged(t, root, beforeRepo)
			checkpointUnchanged(t, storage, beforeState)
			createAbsent(t, req.Plan.Path, filepath.Join(s.Repository.CommonDir, ownerPinName), filepath.Join(s.Repository.CommonDir, ownerLockName))
		})
	}
}

func TestOwnershipPreferenceSeedRevalidatedUnderFence(t *testing.T) {
	for _, kind := range []string{"extra-entry", "replacement", "late-seed"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, s := placementFixture(t)
			path := filepath.Join(e.StateRoot, s.Repository.ID, "preferences.json")
			if kind != "late-seed" {
				placementWrite(t, e, s, `{"version":1}`)
			}
			hooks := secureIOHooks{fileSync: func(f *os.File) error {
				if filepath.Base(f.Name()) == ownerLockName {
					switch kind {
					case "replacement":
						if err := os.Rename(filepath.Dir(path), filepath.Join(storage, "retained-seed")); err != nil {
							t.Fatal(err)
						}
						placementWrite(t, e, s, `{"version":1}`)
					case "late-seed":
						placementWrite(t, e, s, `{"version":1}`)
					case "extra-entry":
						createWrite(t, filepath.Join(filepath.Dir(path), "foreign"), "preserve", 0600)
					}
				}
				return f.Sync()
			}}
			if o, err := acquireOwnerWithHooks(fixtureContext(t), e, root, true, hooks); o != nil || err != ErrStateBlocked {
				t.Fatal("changed seed was initialized under the fence", err)
			}
			createAbsent(t, filepath.Join(filepath.Dir(path), "namespace.json"), filepath.Join(filepath.Dir(path), "operations"), filepath.Join(s.Repository.CommonDir, ownerPinName))
			if kind != "extra-entry" {
				if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != ErrOperationBusy {
					t.Fatal("uncaptured seed identity dropped the retained fence", err)
				}
			} else {
				createAbsent(t, filepath.Join(s.Repository.CommonDir, ownerLockName))
			}
		})
	}
}

func TestOwnershipPreferenceSeedSyncFailuresRetainFenceAndFile(t *testing.T) {
	for _, boundary := range []string{"namespace.json", ownerPinName, "operations", "root"} {
		t.Run(boundary, func(t *testing.T) {
			root, e, _, s := placementFixture(t)
			path := placementWrite(t, e, s, `{"version":1}`+"\n")
			before, err := readPrivateFile(path, maxPlacementPreferencesBytes)
			if err != nil {
				t.Fatal(err)
			}
			injected := errors.New("seed initialization sync failure")
			hooks := secureIOHooks{
				fileSync: func(f *os.File) error {
					if filepath.Base(f.Name()) == boundary {
						return injected
					}
					return f.Sync()
				},
				dirSync: func(dir string) error {
					if boundary == "operations" && dir == filepath.Join(filepath.Dir(path), "operations") || boundary == "root" && dir == filepath.Dir(path) {
						return injected
					}
					return syncDirectory(dir)
				},
			}
			if o, err := acquireOwnerWithHooks(fixtureContext(t), e, root, true, hooks); o != nil || err != ErrStateBlocked {
				t.Fatal("uncertain seed initialization returned owner", err)
			}
			after, err := readPrivateFile(path, maxPlacementPreferencesBytes)
			if err != nil || !sameStateFile(before, after) {
				t.Fatal("sync failure changed preferences inode or bytes", err)
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != ErrOperationBusy {
				t.Fatal("seed initialization failure dropped fence", err)
			}
		})
	}
}

func TestOwnershipPreferencesDoNotHideMissingPin(t *testing.T) {
	root, e, storage, s := placementFixture(t)
	placementWrite(t, e, s, `{"version":1}`)
	o, err := AcquireOwner(fixtureContext(t), e, root, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.Repository.CommonDir, ownerPinName)); err != nil {
		t.Fatal(err)
	}
	beforeRepo, beforeState := fixtureFiles(t, root), fixtureFiles(t, storage)
	if _, err := ObserveNamespace(fixtureContext(t), e, root); err != ErrStateBlocked {
		t.Fatal("unpinned metadata was reinterpreted as preferences-only absence", err)
	}
	if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != ErrStateBlocked {
		t.Fatal("unpinned namespace was adopted", err)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeState)
	createAbsent(t, filepath.Join(s.Repository.CommonDir, ownerLockName), filepath.Join(s.Repository.CommonDir, ownerPinName))
}

func TestOwnershipMalformedAndMissingPinnedStateIsPreserved(t *testing.T) {
	for _, kind := range []string{"unknown-version", "malformed-pin", "missing-root", "recreated-root", "missing-operations", "recreated-operations", "root-mode", "operations-mode", "manifest-mode"} {
		t.Run(kind, func(t *testing.T) {
			root, e, o := kernelOwner(t)
			if err := o.Close(); err != nil {
				t.Fatal(err)
			}
			ns := o.ns
			manifest, pin := filepath.Join(ns.Root, "namespace.json"), filepath.Join(ns.CommonDir, ownerPinName)
			var err error
			switch kind {
			case "unknown-version":
				ns.Version = 2
				var data []byte
				data, err = json.Marshal(ns)
				if err == nil {
					err = os.WriteFile(manifest, data, 0600)
				}
				if err == nil {
					err = os.WriteFile(pin, data, 0600)
				}
			case "malformed-pin":
				err = os.WriteFile(pin, []byte("unknown private bytes"), 0600)
			case "missing-root":
				err = os.Rename(ns.Root, ns.Root+".saved")
			case "recreated-root":
				err = os.Rename(ns.Root, ns.Root+".saved")
				if err == nil {
					err = os.Mkdir(ns.Root, 0700)
				}
				if err == nil {
					err = os.Mkdir(filepath.Join(ns.Root, "operations"), 0700)
				}
				if err == nil {
					var data []byte
					data, err = os.ReadFile(pin)
					if err == nil {
						err = os.WriteFile(manifest, data, 0600)
					}
				}
			case "missing-operations":
				err = os.Remove(filepath.Join(ns.Root, "operations"))
			case "recreated-operations":
				p := filepath.Join(ns.Root, "operations")
				err = os.Rename(p, p+".saved")
				if err == nil {
					err = os.Mkdir(p, 0700)
				}
				if err == nil {
					err = os.Remove(p + ".saved")
				}
			case "root-mode":
				err = os.Chmod(ns.Root, 0755)
			case "operations-mode":
				err = os.Chmod(filepath.Join(ns.Root, "operations"), 0755)
			case "manifest-mode":
				err = os.Chmod(manifest, 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(pin)
			if err != nil {
				t.Fatal(err)
			}
			for _, create := range []bool{false, true} {
				if _, err := AcquireOwner(fixtureContext(t), e, root, create); err != ErrStateBlocked {
					t.Fatalf("unsafe state adopted: %v", err)
				}
			}
			if _, err := ObserveNamespace(fixtureContext(t), e, root); err != ErrStateBlocked {
				t.Fatal(err)
			}
			after, err := os.ReadFile(pin)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("pin repaired")
			}
			if _, err := os.Lstat(filepath.Join(ns.CommonDir, ownerLockName)); !os.IsNotExist(err) {
				t.Fatal("unsafe state acquired lock")
			}
		})
	}
}

func TestOwnershipStaleAndMalformedLocksAreNeverBroken(t *testing.T) {
	for _, contents := range []string{checkpointOperationID + "\n", "stale malformed lock"} {
		t.Run(contents[:5], func(t *testing.T) {
			root, e, _ := checkpointFixture(t)
			s, err := Discover(fixtureContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(s.Repository.CommonDir, ownerLockName)
			if err := os.WriteFile(p, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			want := ErrStateBlocked
			if contents == checkpointOperationID+"\n" {
				want = ErrOperationBusy
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, true); err != want {
				t.Fatal(err)
			}
			if _, err := ObserveNamespace(fixtureContext(t), e, root); err != want {
				t.Fatal(err)
			}
			data, err := os.ReadFile(p)
			if err != nil || string(data) != contents {
				t.Fatal("stale lock broken")
			}
		})
	}
}

func TestOwnershipProtectedRootOverlapsRefuseWithoutEffects(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	for _, roots := range []Engine{
		{StateRoot: root, DataRoot: e.DataRoot},
		{StateRoot: e.StateRoot, DataRoot: filepath.Join(root, ".git")},
		{StateRoot: e.StateRoot, DataRoot: filepath.Join(e.StateRoot, "data")},
	} {
		if _, err := AcquireOwner(fixtureContext(t), roots, root, true); err != ErrStateBlocked {
			t.Fatal(err)
		}
		if _, err := ObserveNamespace(fixtureContext(t), roots, root); err != ErrStateBlocked {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, ".git", ownerLockName)); !os.IsNotExist(err) {
		t.Fatal("overlap created lock")
	}
}
