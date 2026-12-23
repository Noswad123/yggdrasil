//go:build linux || darwin

package collect

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/storageproof"
)

func TestCollectPhysicalRootsStandalone(t *testing.T) {
	for _, name := range []string{"source", "checkouts", "operations", "state", "data", "recovery"} {
		t.Run(name, func(t *testing.T) {
			root := collectFixtureRoot(t)
			roots := []string{}
			for _, leaf := range []string{"source", "checkouts", "operations", "state", "data", "recovery"} {
				roots = append(roots, filepath.Join(root, leaf))
			}
			if err := collectPhysicalRoots(roots); err != nil {
				t.Fatalf("absent roots with physical ancestors refused: %v", err)
			}
			physical := filepath.Join(root, "moved")
			if err := os.Mkdir(physical, 0700); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(root, name)
			if err := os.Symlink(physical, alias); err != nil {
				t.Fatal(err)
			}
			if err := collectPhysicalRoots(roots); !errors.Is(err, ErrFile) {
				t.Fatalf("aliased protected root accepted: %v", err)
			}
			if err := collectPhysicalRoots([]string{filepath.Join(alias, "absent", "leaf")}); !errors.Is(err, ErrFile) {
				t.Fatalf("aliased ancestor of absent root accepted: %v", err)
			}
			// Exercise SDK admission without LoadInputs or any baseline/store setup.
			in, _ := collectTestInputs()
			in.Profile.SourceDir = roots[0]
			in.Profile.WorktreeParent = roots[1]
			in.Profile.OperationRoot = roots[2]
			in.Profile.LifecycleStateRoot = roots[3]
			in.Profile.LifecycleDataRoot = roots[4]
			in.RecoveryRoot = roots[5]
			in.LocalReady.OperationPath = filepath.Join(in.Profile.OperationRoot, in.OperationID)
			in.LocalReady.WorktreePath = filepath.Join(in.Profile.WorktreeParent, "handoff-"+in.OperationID)
			in.LocalReady.PayloadReceipt.Directory = filepath.Join(in.LocalReady.OperationPath, "payload")
			in.Stream.Path = filepath.Join(root, "returned.stream")
			if name == "source" || name == "checkouts" {
				in.RecoveryRoot = physical
			}
			r, err := collectRun(t, in, collectNoEffects(t, defaultCollectDeps()))
			if !errors.Is(err, ErrFile) || r.Recovery != nil {
				t.Fatalf("standalone SDK alias bypass: %+v %v", r, err)
			}
		})
	}
}

func collectSavedFiles(t *testing.T, in Inputs) (profile, ready, policy, collection string) {
	t.Helper()
	root := filepath.Dir(in.Stream.Path)
	profile = filepath.Join(root, "selected-profile.json")
	ready = filepath.Join(root, "selected-ready.json")
	policy = filepath.Join(root, "selected-policy.json")
	collection = filepath.Join(root, "selected-collection.json")
	write := func(name string, v any) {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		collectWrite(t, name, data)
	}
	write(profile, in.Profile)
	write(policy, in.Policy)
	write(collection, in.Collection)
	write(ready, struct {
		Contract    string            `json:"contract"`
		Version     int               `json:"version"`
		Disposition string            `json:"disposition"`
		Warning     string            `json:"warning"`
		Local       start.LocalResult `json:"local_start"`
		Plan        any               `json:"plan"`
		Error       any               `json:"error"`
	}{"ygg.handoff.cli.v1", 1, "local_ready", "fixture only", in.LocalReady, nil, nil})
	return
}

func collectNoEffects(t *testing.T, d collectDeps) collectDeps {
	t.Helper()
	d.openReady = func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error) {
		t.Fatal("aliased roots reached baseline inspection")
		return nil, ErrLocalReady
	}
	d.checkStorage = func(context.Context, string) (storageproof.Info, error) {
		t.Fatal("aliased roots reached storage")
		return storageproof.Info{}, ErrStorage
	}
	d.openStream = func(StreamRef) (io.ReadCloser, error) {
		t.Fatal("aliased roots reached stream open")
		return nil, ErrFile
	}
	d.retain = func(context.Context, string, RecoverySpec, io.ReadCloser) (RecoveryReceipt, error) {
		t.Fatal("aliased roots reached recovery namespace creation")
		return RecoveryReceipt{}, ErrRecovery
	}
	return d
}

func TestCollectRecoverRejectsProtectedRootAliases(t *testing.T) {
	for _, name := range []string{"source", "checkouts", "operations", "state", "data", "recovery"} {
		t.Run(name, func(t *testing.T) {
			in, _, d, _ := collectFixture(t)
			alias := filepath.Join(filepath.Dir(in.Stream.Path), name)
			physical := alias + "-moved"
			if err := os.Rename(alias, physical); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(physical, alias); err != nil {
				t.Fatal(err)
			}
			// The physical recovery root looks lexically disjoint from the
			// historical alias, but is actually the protected source/worktree root.
			if name == "source" || name == "checkouts" {
				in.RecoveryRoot = physical
			}
			if _, err := Preview(in); err != nil {
				t.Fatalf("offline preview performed a physical-root check: %v", err)
			}
			r, err := collectRun(t, in, collectNoEffects(t, d))
			if !errors.Is(err, ErrFile) || r.Disposition != "refused" || r.Recovery != nil {
				t.Fatalf("%+v %v", r, err)
			}
			if _, err := os.Lstat(filepath.Join(in.RecoveryRoot, "collect-"+in.Collection.CaptureID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("aliased root acquired recovery namespace: %v", err)
			}
		})
	}
}

func TestCollectRecoverRechecksRootsAfterLoad(t *testing.T) {
	in, _, d, _ := collectFixture(t)
	profile, ready, policy, collection := collectSavedFiles(t, in)
	loaded, err := LoadInputs(profile, in.Profile.Remote.SSHHost, in.OperationID, ready, policy, collection, in.Stream.Path, in.RecoveryRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(in.Profile.SourceDir, in.Profile.SourceDir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(in.Profile.SourceDir+"-moved", in.Profile.SourceDir); err != nil {
		t.Fatal(err)
	}
	r, err := collectRun(t, loaded, collectNoEffects(t, d))
	if !errors.Is(err, ErrFile) || r.Recovery != nil {
		t.Fatalf("loaded inputs bypassed fresh root fence: %+v %v", r, err)
	}
}

func TestCollectMissingSourceWithPhysicalAncestors(t *testing.T) {
	in, _, d, _ := collectFixture(t)
	if err := os.Rename(in.Profile.SourceDir, in.Profile.SourceDir+"-saved"); err != nil {
		t.Fatal(err)
	}
	profile, ready, policy, collection := collectSavedFiles(t, in)
	loaded, err := LoadInputs(profile, in.Profile.Remote.SSHHost, in.OperationID, ready, policy, collection, in.Stream.Path, in.RecoveryRoot)
	if err != nil {
		t.Fatalf("absent original source blocked offline input acquisition: %v", err)
	}
	r, err := collectRun(t, loaded, d)
	if err != nil || r.Disposition != "recovery_verified_review_clean" {
		t.Fatalf("absent original source blocked checkout-only recovery: %+v %v", r, err)
	}
}

type collectRootFenceStream struct {
	io.ReadCloser
	closes *int
}

func (s collectRootFenceStream) Close() error { *s.closes++; return s.ReadCloser.Close() }

func TestCollectRechecksRootsBeforeStreamAndNamespace(t *testing.T) {
	for _, stage := range []string{"storage", "stream"} {
		t.Run(stage, func(t *testing.T) {
			in, _, d, _ := collectFixture(t)
			aliasSource := func() {
				t.Helper()
				if err := os.Rename(in.Profile.SourceDir, in.Profile.SourceDir+"-moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(in.Profile.SourceDir+"-moved", in.Profile.SourceDir); err != nil {
					t.Fatal(err)
				}
			}
			closes := 0
			if stage == "storage" {
				d.free = func(string) (uint64, error) { aliasSource(); return 4 << 30, nil }
				d.openStream = func(StreamRef) (io.ReadCloser, error) {
					t.Fatal("storage-stage alias reached stream open")
					return nil, ErrFile
				}
			} else {
				open := d.openStream
				d.openStream = func(ref StreamRef) (io.ReadCloser, error) {
					stream, err := open(ref)
					if err != nil {
						return nil, err
					}
					aliasSource()
					return collectRootFenceStream{stream, &closes}, nil
				}
			}
			d.retain = func(context.Context, string, RecoverySpec, io.ReadCloser) (RecoveryReceipt, error) {
				t.Fatal("changed root reached namespace creation")
				return RecoveryReceipt{}, ErrRecovery
			}
			r, err := collectRun(t, in, d)
			if !errors.Is(err, ErrFile) || r.Recovery != nil {
				t.Fatalf("late root alias bypass: %+v %v", r, err)
			}
			if stage == "stream" && closes != 1 {
				t.Fatalf("opened stream closed %d times", closes)
			}
		})
	}
}
