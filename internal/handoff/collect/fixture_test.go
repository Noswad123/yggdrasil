//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/handoff/transfer"
	"yggdrasil/internal/worktree"
)

func collectFixtureRoot(t *testing.T) string {
	t.Helper()
	if os.Getenv("TMPDIR") == "" {
		t.Skip("parent must supply verified disk-backed TMPDIR and cleanup")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return physical
}

func collectWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func collectEncode(t *testing.T, m handoff.Export) []byte {
	t.Helper()
	contents := map[string]string{}
	for _, data := range []string{"old", "gone", "run", "new", "add", ""} {
		contents[collectTestFile("fixture", data, handoff.Regular).SHA256] = data
	}
	var buf bytes.Buffer
	if err := transfer.Encode(context.Background(), &buf, m, func(f handoff.File) (io.ReadCloser, error) {
		data, ok := contents[f.SHA256]
		if !ok {
			return nil, ErrRequest
		}
		return io.NopCloser(strings.NewReader(data)), nil
	}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func collectFixture(t *testing.T) (Inputs, handoff.Export, collectDeps, start.CheckoutProof) {
	t.Helper()
	if runtime.GOOS == "darwin" && runtime.GOARCH != "arm64" {
		t.Skip("capture fixtures require Linux or Darwin arm64")
	}
	in, _ := collectTestInputs()
	root := collectFixtureRoot(t)
	p := &in.Profile
	p.SourceDir = filepath.Join(root, "source")
	p.WorktreeParent = filepath.Join(root, "checkouts")
	p.OperationRoot = filepath.Join(root, "operations")
	p.LifecycleStateRoot = filepath.Join(root, "state")
	p.LifecycleDataRoot = filepath.Join(root, "data")
	in.RecoveryRoot = filepath.Join(root, "recovery")
	for _, dir := range append(collectRoots(*p), in.RecoveryRoot) {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	in.LocalReady.OperationPath = filepath.Join(p.OperationRoot, in.OperationID)
	in.LocalReady.WorktreePath = filepath.Join(p.WorktreeParent, "handoff-"+in.OperationID)
	if err := os.Mkdir(in.LocalReady.WorktreePath, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"a.txt": "old", "d.txt": "gone", "mode.txt": "run"} {
		collectWrite(t, filepath.Join(p.SourceDir, name), []byte(data))
		collectWrite(t, filepath.Join(in.LocalReady.WorktreePath, name), []byte(data))
	}
	ctx := context.Background()
	op, err := payload.Begin(p.OperationRoot, in.OperationID, struct {
		Fixture bool `json:"fixture"`
	}{true})
	if err != nil {
		t.Fatalf("begin baseline payload fixture: %v", err)
	}
	t.Cleanup(func() { _ = op.Close() })
	ref, err := capture.InspectRoot(p.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	pd, _ := p.PolicyDigest()
	selected := capture.Selection{Root: ref, Paths: p.Policy.Paths, Excluded: p.Policy.Excluded}
	approved := capture.Approval{Approved: true, Root: ref, PolicyDigest: pd, Paths: p.Policy.Paths, Excluded: p.Policy.Excluded}
	pr, err := op.Build(ctx, selected, approved, collectTestWorkspace, collectTestIncarnation)
	if err != nil {
		t.Fatalf("build baseline payload fixture: %v", err)
	}
	// Build publishes the payload, but the caller must separately record its
	// successful result before InspectRetained can accept the acknowledgment.
	if err := op.Record("payload-result.json", struct {
		Receipt   payload.Receipt `json:"receipt"`
		Succeeded bool            `json:"succeeded"`
	}{pr, true}); err != nil {
		t.Fatalf("record baseline payload fixture success: %v", err)
	}
	in.LocalReady.PayloadReceipt = &pr
	expected := transfer.Expected{OperationID: in.OperationID, WorkspaceID: collectTestWorkspace, Incarnation: collectTestIncarnation, PolicyDigest: pd, ManifestDigest: pr.ManifestDigest}
	retained, err := payload.InspectRetained(ctx, p.OperationRoot, pr, expected)
	if err != nil {
		t.Fatalf("inspect acknowledged baseline payload fixture: %v", err)
	}
	base := retained.Manifest()
	if err := retained.Close(); err != nil {
		t.Fatal(err)
	}
	in.Collection.BaselineDigest = pr.ManifestDigest
	proof := start.CheckoutProof{RepoID: "fixture-repo", NamespaceID: "fixture-namespace", CheckoutID: collectTestCheckout, CheckoutRef: "fixture-ref", Path: in.LocalReady.WorktreePath, Branch: "fixture-branch", BaseCommit: strings.Repeat("a", 40)}
	d := defaultCollectDeps()
	d.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, ack bool) (*start.ReadyInspection, error) {
		if !ack {
			return nil, start.ErrApproval
		}
		retained, err := payload.InspectRetained(ctx, p.OperationRoot, *r.PayloadReceipt, expected)
		if err != nil {
			return nil, err
		}
		return &start.ReadyInspection{Expected: expected, Retained: retained, Checkout: proof}, nil
	}
	d.checkStorage = func(context.Context, string) (storageproof.Info, error) {
		return storageproof.Info{Filesystem: "apfs", Mount: root, PhysicalDisks: []string{"disk0"}}, nil
	}
	d.free = func(string) (uint64, error) { return 4 << 30, nil }
	d.discover = func(_ context.Context, path string) (worktree.Snapshot, error) {
		if path != proof.Path {
			t.Fatal("discovered original source or unrelated path")
		}
		return worktree.Snapshot{Repository: worktree.Repository{ID: proof.RepoID}, Checkouts: []worktree.Checkout{{Path: proof.Path, CheckoutRef: proof.CheckoutRef, Branch: proof.Branch, Head: proof.BaseCommit, Available: true}}}, nil
	}
	d.registry = func(_ context.Context, e worktree.Engine, path string) (worktree.RegistryState, error) {
		if path != proof.Path || e.StateRoot != p.LifecycleStateRoot || e.DataRoot != p.LifecycleDataRoot {
			t.Fatal("incorrect lifecycle scope")
		}
		return worktree.RegistryState{RepoID: proof.RepoID, NamespaceID: proof.NamespaceID, Entries: []worktree.CheckoutRegistration{{ID: proof.CheckoutID, OperationID: in.OperationID, Path: proof.Path, CheckoutRef: proof.CheckoutRef, Branch: proof.Branch, Head: proof.BaseCommit}}}, nil
	}
	collectFixtureStream(t, &in, base)
	return in, base, d, proof
}

func collectFixtureStream(t *testing.T, in *Inputs, base handoff.Export) {
	t.Helper()
	pd, err := in.Policy.Digest(in.Profile)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ReturnExport(RecoverySpec{Baseline: base, Collection: in.Collection, Approval: handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}})
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(filepath.Dir(in.RecoveryRoot), "returned.stream")
	collectWrite(t, name, collectEncode(t, m))
	in.Stream, err = InspectStream(name)
	if err != nil {
		t.Fatal(err)
	}
}

func collectRun(t *testing.T, in Inputs, d collectDeps) (Result, error) {
	t.Helper()
	p, err := Preview(in)
	if err != nil {
		t.Fatal(err)
	}
	return recoverCollect(context.Background(), in, p.Digest, true, true, d)
}

func TestCollectFixtureRecoveryReview(t *testing.T) {
	for _, kind := range []string{"clean", "content-conflict", "missing", "add-exists", "mode-conflict", "unknown", "conflict-and-unknown", "all-deleted", "unchanged", "zero-byte"} {
		t.Run(kind, func(t *testing.T) {
			in, base, d, proof := collectFixture(t)
			want := "recovery_verified_review_clean"
			var wantErr error
			switch kind {
			case "content-conflict":
				collectWrite(t, filepath.Join(proof.Path, "a.txt"), []byte("local"))
				want = "recovery_verified_conflicts"
				wantErr = ErrConflict
			case "missing":
				if err := os.Remove(filepath.Join(proof.Path, "d.txt")); err != nil {
					t.Fatal(err)
				}
				want = "recovery_verified_conflicts"
				wantErr = ErrConflict
			case "add-exists":
				collectWrite(t, filepath.Join(proof.Path, "m.txt"), []byte("local"))
				want = "recovery_verified_conflicts"
				wantErr = ErrConflict
			case "mode-conflict":
				if err := os.Chmod(filepath.Join(proof.Path, "mode.txt"), 0700); err != nil {
					t.Fatal(err)
				}
				want = "recovery_verified_conflicts"
				wantErr = ErrConflict
			case "unknown", "conflict-and-unknown":
				if kind == "conflict-and-unknown" {
					collectWrite(t, filepath.Join(proof.Path, "a.txt"), []byte("local"))
				}
				if err := os.Symlink("a.txt", filepath.Join(proof.Path, "m.txt")); err != nil {
					t.Fatal(err)
				}
				want = "recovery_verified_local_unknown"
				wantErr = ErrUnknown
			case "all-deleted":
				in.Collection.Files = []handoff.File{}
				in.Collection.Changes = []handoff.Change{{Path: "a.txt", Action: handoff.Delete}, {Path: "d.txt", Action: handoff.Delete}, {Path: "mode.txt", Action: handoff.Delete}}
				collectFixtureStream(t, &in, base)
			case "unchanged":
				in.Collection.Files = append([]handoff.File{}, base.Files...)
				in.Collection.Changes = []handoff.Change{}
				collectFixtureStream(t, &in, base)
			case "zero-byte":
				in.Collection.Files[1] = collectTestFile("m.txt", "", handoff.Regular)
				collectFixtureStream(t, &in, base)
			}
			before := map[string][]byte{}
			for _, f := range base.Files {
				data, err := os.ReadFile(filepath.Join(in.Profile.SourceDir, f.Path))
				if err != nil {
					t.Fatal(err)
				}
				before[f.Path] = data
			}
			r, err := collectRun(t, in, d)
			if r.Disposition != want || (wantErr == nil && err != nil) || (wantErr != nil && !errors.Is(err, wantErr)) || r.Recovery == nil || r.Recovery.Disposition != "verified" || r.SourceApplied || r.Review == nil || len(r.Review.Rows) != len(in.Collection.Changes) {
				t.Fatalf("%+v review=%+v err=%v", r, r.Review, err)
			}
			if kind == "conflict-and-unknown" && (r.Review.Unknown != 1 || r.Review.Conflicts != 1) {
				t.Fatal(r.Review)
			}
			for path, data := range before {
				after, err := os.ReadFile(filepath.Join(in.Profile.SourceDir, path))
				if err != nil || !bytes.Equal(data, after) {
					t.Fatal("original source changed", err)
				}
			}
			if _, err := os.Stat(filepath.Join(r.Recovery.Directory, "ready.json")); err != nil {
				t.Fatal(err)
			}
			// No adoption/replay of an existing recovery, even after a clean review.
			r2, err := collectRun(t, in, d)
			if !errors.Is(err, ErrRecoveryExists) || r2.Disposition != "refused" {
				t.Fatalf("replayed: %+v %v", r2, err)
			}
		})
	}
}

func TestCollectCurrentPolicyRefusesBeforeStreamOrRecovery(t *testing.T) {
	for _, kind := range []string{"revoke-baseline", "unapproved-add", "wrong-workspace", "wrong-incarnation"} {
		t.Run(kind, func(t *testing.T) {
			in, _, d, _ := collectFixture(t)
			switch kind {
			case "revoke-baseline":
				in.Policy.Paths = []string{"a.txt", "m.txt", "mode.txt"}
			case "unapproved-add":
				in.Policy.Paths = []string{"a.txt", "d.txt", "mode.txt"}
			case "wrong-workspace":
				in.Collection.WorkspaceID = "66666666-6666-4666-8666-666666666666"
			case "wrong-incarnation":
				in.Collection.Incarnation = "66666666-6666-4666-8666-666666666666"
			}
			d.checkStorage = func(context.Context, string) (storageproof.Info, error) {
				t.Fatal("policy refusal reached storage")
				return storageproof.Info{}, ErrStorage
			}
			d.openStream = func(StreamRef) (io.ReadCloser, error) { t.Fatal("policy refusal opened stream"); return nil, ErrFile }
			r, err := collectRun(t, in, d)
			if err == nil || r.Recovery != nil || r.Disposition != "refused" {
				t.Fatalf("%+v %v", r, err)
			}
			entries, err := os.ReadDir(in.RecoveryRoot)
			if err != nil || len(entries) != 0 {
				t.Fatal("refusal wrote recovery", err)
			}
		})
	}
}

func TestCollectLineageFences(t *testing.T) {
	for _, kind := range []string{"repo", "namespace", "branch", "head", "ref", "checkout-id", "re-registered", "retired", "root-replaced", "after-branch", "observe-error"} {
		t.Run(kind, func(t *testing.T) {
			in, _, d, proof := collectFixture(t)
			discover, registry, observe := d.discover, d.registry, d.observe
			d.discover = func(ctx context.Context, path string) (worktree.Snapshot, error) {
				s, err := discover(ctx, path)
				switch kind {
				case "repo":
					s.Repository.ID = "other"
				case "branch":
					s.Checkouts[0].Branch = "other"
				case "head":
					s.Checkouts[0].Head = strings.Repeat("b", 40)
				case "ref":
					s.Checkouts[0].CheckoutRef = "other"
				}
				return s, err
			}
			d.registry = func(ctx context.Context, e worktree.Engine, path string) (worktree.RegistryState, error) {
				r, err := registry(ctx, e, path)
				switch kind {
				case "namespace":
					r.NamespaceID = "other"
				case "checkout-id":
					r.Entries[0].ID = "other"
				case "re-registered":
					r.Entries[0].OperationID = ""
					r.Entries[0].RegistrationOperationID = collectTestCapture
					r.Entries[0].OriginKind = "register_existing"
				case "retired":
					r.Entries[0].Retired = true
				}
				return r, err
			}
			d.observe = func(ctx context.Context, s capture.Selection, a capture.Approval) ([]handoff.Observation, error) {
				if kind == "observe-error" {
					return nil, errors.New("private path must not escape")
				}
				o, err := observe(ctx, s, a)
				if kind == "root-replaced" {
					if err := os.Rename(proof.Path, proof.Path+"-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(proof.Path, 0700); err != nil {
						t.Fatal(err)
					}
				}
				return o, err
			}
			// Dependencies are values: mutate a shared flag for the after fence.
			if kind == "after-branch" {
				changed := false
				d.discover = func(ctx context.Context, path string) (worktree.Snapshot, error) {
					s, err := discover(ctx, path)
					if changed {
						s.Checkouts[0].Branch = "changed"
					}
					return s, err
				}
				d.observe = func(ctx context.Context, s capture.Selection, a capture.Approval) ([]handoff.Observation, error) {
					o, err := observe(ctx, s, a)
					changed = true
					return o, err
				}
			}
			r, err := collectRun(t, in, d)
			if !errors.Is(err, ErrUnknown) || r.Disposition != "recovery_verified_local_unknown" || r.Recovery == nil || r.Recovery.Disposition != "verified" || r.Review == nil || r.Review.Unknown != 4 {
				t.Fatalf("%+v %+v %v", r, r.Review, err)
			}
			if strings.Contains(err.Error(), "private path") {
				t.Fatal("raw diagnostic escaped")
			}
		})
	}
}

type collectCloseFault struct{ io.ReadCloser }

func (r collectCloseFault) Close() error {
	_ = r.ReadCloser.Close()
	return errors.New("private close diagnostic")
}

func TestCollectStreamFailuresPreservePartial(t *testing.T) {
	for _, kind := range []string{"before-open", "during-read", "named-replacement", "close", "trailing", "storage", "headroom", "storage-root-replaced"} {
		t.Run(kind, func(t *testing.T) {
			in, _, d, _ := collectFixture(t)
			open := d.openStream
			switch kind {
			case "before-open":
				collectWrite(t, in.Stream.Path, []byte("changed"))
			case "during-read", "named-replacement", "close":
				d.openStream = func(ref StreamRef) (io.ReadCloser, error) {
					r, err := open(ref)
					if err != nil {
						return nil, err
					}
					if kind == "close" {
						return collectCloseFault{r}, nil
					}
					if kind == "during-read" {
						collectWrite(t, ref.Path, []byte("changed"))
					} else {
						if err := os.Rename(ref.Path, ref.Path+"-original"); err != nil {
							t.Fatal(err)
						}
						collectWrite(t, ref.Path, []byte("replacement"))
					}
					return r, nil
				}
			case "trailing":
				f, err := os.OpenFile(in.Stream.Path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.Write([]byte("trailing"))
				ce := f.Close()
				if err != nil || ce != nil {
					t.Fatal(err, ce)
				}
				in.Stream, err = InspectStream(in.Stream.Path)
				if err != nil {
					t.Fatal(err)
				}
			case "storage":
				d.checkStorage = func(context.Context, string) (storageproof.Info, error) { return storageproof.Info{}, ErrStorage }
			case "headroom":
				d.free = func(string) (uint64, error) { return (2 << 30) - 1, nil }
			case "storage-root-replaced":
				d.free = func(root string) (uint64, error) {
					if err := os.Rename(root, root+"-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(root, 0700); err != nil {
						t.Fatal(err)
					}
					return 4 << 30, nil
				}
			}
			r, err := collectRun(t, in, d)
			if err == nil || (r.Recovery != nil && r.Recovery.Disposition == "verified") {
				t.Fatalf("%+v %v", r, err)
			}
			if _, err := os.Lstat(filepath.Join(in.RecoveryRoot, "collect-"+in.Collection.CaptureID, "ready.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed stream published readiness", err)
			}
		})
	}
}

func TestCollectPreservesUncertainRecoveryReceipt(t *testing.T) {
	for _, disposition := range []string{"partial", "publication_unknown"} {
		t.Run(disposition, func(t *testing.T) {
			in, _, d, _ := collectFixture(t)
			d.retain = func(_ context.Context, root string, spec RecoverySpec, stream io.ReadCloser) (RecoveryReceipt, error) {
				if err := stream.Close(); err != nil {
					t.Fatal(err)
				}
				return RecoveryReceipt{Contract: "ygg.handoff.recovery.v1", Disposition: disposition, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, Directory: filepath.Join(root, "collect-"+in.Collection.CaptureID)}, errors.Join(ErrRecoveryPublication, errors.New("private failure details"))
			}
			d.discover = func(context.Context, string) (worktree.Snapshot, error) {
				t.Fatal("uncertain recovery reached local review")
				return worktree.Snapshot{}, ErrLocalReview
			}
			r, err := collectRun(t, in, d)
			if !errors.Is(err, ErrRecoveryPublication) || r.Disposition != disposition || r.Recovery == nil || r.Recovery.Disposition != disposition || r.Review != nil || strings.Contains(err.Error(), "private failure") {
				t.Fatalf("%+v %v", r, err)
			}
		})
	}
}

func TestCollectInvalidObservationsNeverEraseVerifiedRecovery(t *testing.T) {
	in, _, d, _ := collectFixture(t)
	d.observe = func(context.Context, capture.Selection, capture.Approval) ([]handoff.Observation, error) {
		return []handoff.Observation{}, nil
	}
	r, err := collectRun(t, in, d)
	if !errors.Is(err, ErrUnknown) || !errors.Is(err, handoff.ErrInvalidObservation) || r.Disposition != "recovery_verified_local_unknown" || r.Recovery == nil || r.Recovery.Disposition != "verified" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestCollectNoChangesStillRequiresLineageAndExistingRoot(t *testing.T) {
	for _, kind := range []string{"lineage", "absent-root"} {
		t.Run(kind, func(t *testing.T) {
			in, base, d, _ := collectFixture(t)
			in.Collection.Files = append([]handoff.File{}, base.Files...)
			in.Collection.Changes = []handoff.Change{}
			collectFixtureStream(t, &in, base)
			if kind == "lineage" {
				d.discover = func(context.Context, string) (worktree.Snapshot, error) { return worktree.Snapshot{}, ErrLocalReview }
			} else {
				if err := os.Remove(in.RecoveryRoot); err != nil {
					t.Fatal(err)
				}
			}
			r, err := collectRun(t, in, d)
			if kind == "lineage" {
				if !errors.Is(err, ErrUnknown) || r.Recovery == nil || r.Recovery.Disposition != "verified" || r.Review == nil || r.Review.Disposition != "unknown" || len(r.Review.Rows) != 0 {
					t.Fatalf("%+v %v", r, err)
				}
			} else {
				if !errors.Is(err, ErrStorage) || r.Recovery != nil {
					t.Fatalf("%+v %v", r, err)
				}
				if _, err := os.Lstat(in.RecoveryRoot); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing recovery root was created", err)
				}
			}
		})
	}
}

func TestCollectInputAcquisition(t *testing.T) {
	in, _, _, _ := collectFixture(t)
	root := filepath.Dir(in.RecoveryRoot)
	profile, ready, policy, collection := filepath.Join(root, "profile.json"), filepath.Join(root, "ready.json"), filepath.Join(root, "policy.json"), filepath.Join(root, "collection.json")
	writeJSON := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		collectWrite(t, name, b)
	}
	writeJSON(profile, in.Profile)
	writeJSON(policy, in.Policy)
	writeJSON(collection, in.Collection)
	writeJSON(ready, struct {
		Contract    string            `json:"contract"`
		Version     int               `json:"version"`
		Disposition string            `json:"disposition"`
		Warning     string            `json:"warning"`
		Local       start.LocalResult `json:"local_start"`
		Plan        any               `json:"plan"`
		Error       any               `json:"error"`
	}{"ygg.handoff.cli.v1", 1, "local_ready", "fixture only", in.LocalReady, nil, nil})
	load := func(machine string) (Inputs, error) {
		return LoadInputs(profile, machine, in.OperationID, ready, policy, collection, in.Stream.Path, in.RecoveryRoot)
	}
	loaded, err := load(in.Profile.Remote.SSHHost)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Preview(in)
	got, _ := Preview(loaded)
	if p.Digest != got.Digest {
		t.Fatal("input acquisition changed intent")
	}
	if _, err := load(""); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	for _, kind := range []string{"symlink", "hardlink", "writable", "fifo", "bounds"} {
		t.Run(kind, func(t *testing.T) {
			name := filepath.Join(root, "unsafe-"+kind)
			switch kind {
			case "symlink":
				if err := os.Symlink(policy, name); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(policy, name); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(name) })
			case "writable":
				collectWrite(t, name, []byte("{}"))
				if err := os.Chmod(name, 0666); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := unix.Mkfifo(name, 0600); err != nil {
					t.Fatal(err)
				}
			case "bounds":
				collectWrite(t, name, bytes.Repeat([]byte(" "), MaxPolicyBytes+1))
			}
			if _, err := LoadInputs(profile, in.Profile.Remote.SSHHost, in.OperationID, ready, name, collection, in.Stream.Path, in.RecoveryRoot); err == nil {
				t.Fatal("unsafe policy acquired")
			}
		})
	}
}
