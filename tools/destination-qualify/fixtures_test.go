package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

// The parent owns validation and supplies private disk-backed TMPDIR storage.
// No test invokes native admission, staging, receive, helpers, or a proof probe.
func testFixtureRun(t *testing.T, profile string) *ownedRun {
	t.Helper()
	dir := testBundleDirectory(t)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	i, err := destination.InspectRoot(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	ref := i.Ref()
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	o := options{Root: dir, Profile: profile, RootIdentity: ref.Identity, Run: true, Quiescent: true, DestinationPolicy: destination.PolicyDigest(), StagingPolicy: destination.StagingPolicyDigest()}
	run, err := createRunWith(context.Background(), o, func(context.Context, string, string) (observation, error) {
		return observation{RootIdentity: ref.Identity, Filesystem: profile, Profile: profileName(profile)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if run.root != nil {
			_ = run.root.Close()
		}
		if run.parent != nil {
			_ = run.parent.Close()
		}
	})
	return run
}

func testFixtureSnapshot(t *testing.T, profile string, m handoff.Export, a destination.Approval) destination.Snapshot {
	t.Helper()
	req, err := destination.PlanResources(m, 4096)
	if err != nil {
		t.Fatal(err)
	}
	return destination.Snapshot{Root: a.Root, Namespace: fixtureNamespace, ManifestDigest: a.ManifestDigest, DestinationPolicyDigest: destination.PolicyDigest(), Filesystem: profile, Profile: profileName(profile), Requirements: req, Capacity: destination.Capacity{AllocationUnit: 4096}}
}

type testFixtureCalls struct {
	inspect, admit, stage, receive int
	roots                          map[string]destination.RootRef
}

func testFixtureAPI(t *testing.T, run *ownedRun) (fixtureAPI, *testFixtureCalls) {
	t.Helper()
	calls := &testFixtureCalls{roots: make(map[string]destination.RootRef)}
	api := fixtureAPI{
		inspect: func(ctx context.Context, name string) (*destination.Inspection, error) {
			calls.inspect++
			if filepath.Dir(name) != run.Path {
				t.Fatal("inspection escaped owned case root")
			}
			if len(run.allowed) == 0 {
				t.Fatal("inspection preceded registration")
			}
			i, err := destination.InspectRoot(ctx, name)
			if err == nil {
				calls.roots[name] = i.Ref()
			}
			return i, err
		},
		admit: func(ctx context.Context, i *destination.Inspection, m handoff.Export, a destination.Approval) (*destination.Admission, destination.Snapshot, error) {
			calls.admit++
			e, err := fixtureExpected(m)
			if err != nil {
				t.Fatal(err)
			}
			if !a.Approved || !a.Quiescent || a.Root != i.Ref() || calls.roots[a.Root.Path] != a.Root || a.ManifestDigest != e.ManifestDigest || a.DestinationPolicyDigest != destination.PolicyDigest() {
				t.Fatal("admission grant mismatch")
			}
			if ctx.Err() != nil {
				return nil, destination.Snapshot{}, ctx.Err()
			}
			// A nil admission is intentional: the fake stage never uses a native FD.
			return nil, testFixtureSnapshot(t, run.profile, m, a), nil
		},
		stage: func(ctx context.Context, a *destination.Admission, m handoff.Export, grant destination.StageApproval, in io.Reader) (destination.StageResult, error) {
			calls.stage++
			e, err := fixtureExpected(m)
			if err != nil {
				t.Fatal(err)
			}
			if a != nil || !grant.Confirmed || !grant.Quiescent || grant.Root != calls.roots[grant.Root.Path] || grant.ManifestDigest != e.ManifestDigest || grant.DestinationPolicyDigest != destination.PolicyDigest() || grant.StagingPolicyDigest != destination.StagingPolicyDigest() {
				t.Fatal("stage grant mismatch")
			}
			decoder, err := transfer.Open(ctx, in, e)
			if err != nil {
				return testFixtureRefused(), err
			}
			if !reflect.DeepEqual(decoder.Manifest(), m) {
				t.Fatal("stage manifest mismatch")
			}
			return testFixtureWrite(t, ctx, run, grant.Root, decoder)
		},
		receive: func(ctx context.Context, a destination.ReceiveApproval, in io.Reader) (destination.StageResult, error) {
			calls.receive++
			if a.Root != calls.roots[a.Root.Path] {
				t.Fatal("receive root was not independently inspected")
			}
			if err := a.Validate(); err != nil {
				return testFixtureRefused(), err
			}
			d, err := transfer.Open(ctx, in, a.Expected)
			if err != nil {
				return testFixtureRefused(), err
			}
			if _, err := os.Lstat(filepath.Join(a.Root.Path, fixtureNamespace)); err == nil {
				return testFixtureRefused(), destination.ErrNamespace
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			return testFixtureWrite(t, ctx, run, a.Root, d)
		},
	}
	return api, calls
}

func testFixtureRefused() destination.StageResult {
	return destination.StageResult{Contract: fixtureStageContract, Disposition: "refused", Creation: "not_attempted", Transfer: "not_attempted", Publication: "not_attempted"}
}

// This is an API fake that writes bounded inert evidence, not a native-stage
// backend. Every created node must already have a compiled cleanup rule.
func testFixtureWrite(t *testing.T, ctx context.Context, run *ownedRun, ref destination.RootRef, decoder *transfer.Decoder) (destination.StageResult, error) {
	t.Helper()
	m := decoder.Manifest()
	base := filepath.Join(ref.Path, fixtureNamespace)
	check := func(name string, directory bool, executable bool) {
		t.Helper()
		relative, err := filepath.Rel(run.Path, name)
		if err != nil {
			t.Fatal(err)
		}
		rule, ok := run.allowed[filepath.ToSlash(relative)]
		if !ok || rule.Directory != directory || rule.Executable != executable {
			t.Fatalf("unregistered fixture node %q", relative)
		}
	}
	for _, name := range []string{"intent.json", "manifest.json", "verified.json", ".ready-staging.json", "ready.json"} {
		check(filepath.Join(base, name), false, false)
	}
	mkdir := func(name string) {
		t.Helper()
		check(name, true, false)
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, data string) {
		t.Helper()
		check(name, false, false)
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mkdir(base)
	controls, err := fixtureControls(m, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range controls {
		write(filepath.Join(base, name), data)
	}
	mkdir(filepath.Join(base, "source"))
	result := destination.StageResult{Contract: fixtureStageContract, Disposition: "partial", Namespace: fixtureNamespace, Creation: "created", Transfer: "incomplete", Publication: "not_attempted"}
	for _, file := range m.Files {
		name := filepath.Join(base, "source", filepath.FromSlash(file.Path))
		parent := filepath.Dir(name)
		if _, err := os.Lstat(parent); errors.Is(err, os.ErrNotExist) {
			mkdir(parent)
		} else if err != nil {
			t.Fatal(err)
		}
		check(name, false, file.Mode == handoff.Executable)
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		readErr := decoder.ReadFile(f)
		if readErr == nil && file.Mode == handoff.Executable {
			if err := f.Chmod(0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if readErr != nil {
			return result, readErr
		}
	}
	if _, err := decoder.Finish(); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	controls, err = fixtureControls(m, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"verified.json", "ready.json"} {
		write(filepath.Join(base, name), controls[name])
	}
	receipt, err := fixtureReceipt(m)
	if err != nil {
		t.Fatal(err)
	}
	result.Disposition = "receiver_ready"
	result.Transfer = "verified"
	result.Publication = "acknowledged"
	result.Receipt = &receipt
	return result, nil
}

func TestFixturesAPIOnlySuite(t *testing.T) {
	for _, profile := range []string{"xfs", "btrfs"} {
		t.Run(profile, func(t *testing.T) {
			run := testFixtureRun(t, profile)
			api, calls := testFixtureAPI(t, run)
			out, err := runFixturesWith(context.Background(), run, api)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"admission", "receive-typescript", "stage-python", "reject-header", "reject-grant", "retain-truncated", "retain-trailing", "refuse-replay"}
			if len(out) != len(want) || !reflect.DeepEqual(want, fixtureIDs) {
				t.Fatal("fixture inventory mismatch")
			}
			for i, result := range out {
				if result != (outcome{Name: want[i], Status: "passed"}) {
					t.Fatalf("outcome %d: %+v", i, result)
				}
			}
			if calls.inspect != 7 || calls.admit != 2 || calls.stage != 1 || calls.receive != 6 {
				t.Fatalf("unexpected API calls: %+v", calls)
			}
			for _, name := range []string{"reject-header", "reject-grant", "admission"} {
				entries, err := os.ReadDir(filepath.Join(run.Path, name))
				if err != nil || len(entries) != 0 {
					t.Fatalf("refused case changed: %s, %v", name, err)
				}
			}
			for _, name := range []string{"retain-truncated", "retain-trailing"} {
				base := filepath.Join(run.Path, name, fixtureNamespace)
				if _, err := os.Stat(filepath.Join(base, "source")); err != nil {
					t.Fatal("partial namespace was removed", err)
				}
				for _, control := range []string{"ready.json", "verified.json", ".ready-staging.json"} {
					if _, err := os.Lstat(filepath.Join(base, control)); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("partial published control", control, err)
					}
				}
			}
			tree, err := fixtureTree(context.Background(), run, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(tree) > 512 || len(run.allowed) > 512 {
				t.Fatal("node budget exceeded")
			}
			var total int
			for _, node := range tree {
				total += len(node.Data)
			}
			if total > 1<<20 {
				t.Fatal("suite byte budget exceeded")
			}
		})
	}
}

func TestFixturesStopAndSanitize(t *testing.T) {
	for failAt := 0; failAt < 8; failAt++ {
		t.Run(strconv.Itoa(failAt), func(t *testing.T) {
			run := testFixtureRun(t, "btrfs")
			api, calls := testFixtureAPI(t, run)
			inspect, receive := api.inspect, api.receive
			secret := errors.New("native error containing " + run.Path)
			api.inspect = func(ctx context.Context, name string) (*destination.Inspection, error) {
				if filepath.Base(name) == fixtureIDs[failAt] {
					return nil, secret
				}
				return inspect(ctx, name)
			}
			api.receive = func(ctx context.Context, a destination.ReceiveApproval, in io.Reader) (destination.StageResult, error) {
				if failAt == 7 && calls.receive == 5 {
					return testFixtureRefused(), secret
				}
				return receive(ctx, a, in)
			}
			out, err := runFixturesWith(context.Background(), run, api)
			if !errors.Is(err, secret) {
				t.Fatalf("lost actual API error: %v", err)
			}
			for i, result := range out {
				status := "passed"
				if i == failAt {
					status = "failed"
				}
				if i > failAt {
					status = "not_run"
				}
				if result.Status != status || result.Name != fixtureIDs[i] || i == failAt && result.Code != "refused" || i != failAt && result.Code != "" {
					t.Fatalf("unexpected stop outcome %+v", result)
				}
			}
			data, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte(run.Path)) || bytes.Contains(data, []byte("native error")) {
				t.Fatal("report leaked native error")
			}
			wantReceive := 0
			for _, index := range []int{1, 3, 4, 5, 6} {
				if index < failAt {
					wantReceive++
				}
			}
			if calls.inspect != failAt || calls.receive != wantReceive {
				t.Fatal("API called after failure")
			}
		})
	}
}

func TestFixturesSnapshotExactProfile(t *testing.T) {
	for _, mutation := range []string{"filesystem", "profile", "root", "manifest", "policy", "requirements"} {
		t.Run(mutation, func(t *testing.T) {
			run := testFixtureRun(t, "btrfs")
			api, calls := testFixtureAPI(t, run)
			admit := api.admit
			api.admit = func(ctx context.Context, i *destination.Inspection, m handoff.Export, a destination.Approval) (*destination.Admission, destination.Snapshot, error) {
				admission, snapshot, err := admit(ctx, i, m, a)
				switch mutation {
				case "filesystem":
					snapshot.Filesystem = "xfs"
				case "profile":
					snapshot.Profile = profileName("xfs")
				case "root":
					snapshot.Root.Path = run.Path
				case "manifest":
					snapshot.ManifestDigest = strings.Repeat("0", 64)
				case "policy":
					snapshot.DestinationPolicyDigest = strings.Repeat("0", 64)
				case "requirements":
					snapshot.Requirements.Files++
				}
				return admission, snapshot, err
			}
			out, err := runFixturesWith(context.Background(), run, api)
			if err == nil || out[0].Status != "failed" || calls.inspect != 1 || calls.admit != 1 || calls.stage != 0 || calls.receive != 0 {
				t.Fatal("snapshot mismatch accepted")
			}
		})
	}
}

func TestFixturesSuccessEvidenceIsExact(t *testing.T) {
	for _, mutation := range []string{"receipt", "disposition", "control", "mode", "bytes", "extra", "git", "hardlink", "symlink"} {
		t.Run(mutation, func(t *testing.T) {
			run := testFixtureRun(t, "xfs")
			api, calls := testFixtureAPI(t, run)
			receive := api.receive
			api.receive = func(ctx context.Context, a destination.ReceiveApproval, in io.Reader) (destination.StageResult, error) {
				result, err := receive(ctx, a, in)
				if err != nil {
					return result, err
				}
				base := filepath.Join(a.Root.Path, fixtureNamespace)
				source := filepath.Join(base, "source", "src", "message.ts")
				switch mutation {
				case "receipt":
					result.Receipt.PolicyDigest = strings.Repeat("0", 64)
				case "disposition":
					result.Disposition = "publication_unknown"
				case "control":
					err = os.WriteFile(filepath.Join(base, "intent.json"), []byte("{}"), 0600)
				case "mode":
					err = os.Chmod(source, 0700)
				case "bytes":
					err = os.WriteFile(source, []byte("changed\n"), 0600)
				case "extra":
					err = os.WriteFile(filepath.Join(base, "extra"), nil, 0600)
				case "git":
					err = os.Mkdir(filepath.Join(base, "source", ".git"), 0700)
				case "hardlink":
					err = os.Link(filepath.Join(base, "ready.json"), filepath.Join(base, ".ready-staging.json"))
				case "symlink":
					err = os.Symlink("manifest.json", filepath.Join(base, ".ready-staging.json"))
				}
				if err != nil {
					t.Fatal(err)
				}
				return result, nil
			}
			out, err := runFixturesWith(context.Background(), run, api)
			if err == nil || out[1].Status != "failed" || out[2].Status != "not_run" || calls.receive != 1 || calls.stage != 0 {
				t.Fatal("invalid success evidence accepted")
			}
			if mutation == "hardlink" {
				if _, err := os.Lstat(filepath.Join(run.Path, "receive-typescript", fixtureNamespace, ".ready-staging.json")); err != nil {
					t.Fatal("uncertain publication evidence removed", err)
				}
			}
		})
	}
}

func TestFixturesReplayComparesWholeOwnedTree(t *testing.T) {
	for _, mutation := range []string{"bytes", "identity", "other-case", "result"} {
		t.Run(mutation, func(t *testing.T) {
			run := testFixtureRun(t, "btrfs")
			api, calls := testFixtureAPI(t, run)
			receive := api.receive
			api.receive = func(ctx context.Context, a destination.ReceiveApproval, in io.Reader) (destination.StageResult, error) {
				replay := calls.receive == 5
				result, err := receive(ctx, a, in)
				if !replay {
					return result, err
				}
				if !errors.Is(err, destination.ErrNamespace) {
					t.Fatal("fake replay did not refuse")
				}
				name := filepath.Join(a.Root.Path, fixtureNamespace, "source", "src", "message.ts")
				switch mutation {
				case "bytes":
					if err := os.WriteFile(name, []byte("changed\n"), 0600); err != nil {
						t.Fatal(err)
					}
				case "identity":
					data, err := os.ReadFile(name)
					if err != nil {
						t.Fatal(err)
					}
					// Rename an independently created inode over the old name.
					temporary := name + ".replacement"
					if err := os.WriteFile(temporary, data, 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(temporary, name); err != nil {
						t.Fatal(err)
					}
				case "other-case":
					if err := os.WriteFile(filepath.Join(run.Path, "retain-trailing", fixtureNamespace, "intent.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				case "result":
					result.Disposition = "existing_workspace"
				}
				return result, err
			}
			out, err := runFixturesWith(context.Background(), run, api)
			if err == nil || out[7].Status != "failed" || calls.receive != 6 {
				t.Fatal("replay mutation accepted or replay retried")
			}
		})
	}
}

func TestFixturesRejectFalseNegativeEvidence(t *testing.T) {
	for _, mutation := range []string{"header-state", "grant-consumed", "truncated-error", "truncated-state", "truncated-ready", "trailing-bytes"} {
		t.Run(mutation, func(t *testing.T) {
			run := testFixtureRun(t, "xfs")
			api, calls := testFixtureAPI(t, run)
			receive := api.receive
			failAt := 5
			if mutation == "header-state" {
				failAt = 3
			}
			if mutation == "grant-consumed" {
				failAt = 4
			}
			if mutation == "trailing-bytes" {
				failAt = 6
			}
			api.receive = func(ctx context.Context, a destination.ReceiveApproval, in io.Reader) (destination.StageResult, error) {
				result, err := receive(ctx, a, in)
				if filepath.Base(a.Root.Path) != fixtureIDs[failAt] {
					return result, err
				}
				switch mutation {
				case "header-state":
					result.Creation = "created"
				case "grant-consumed":
					var one [1]byte
					if _, err := in.Read(one[:]); err != nil {
						t.Fatal(err)
					}
				case "truncated-error":
					err = transfer.ErrTrailing
				case "truncated-state":
					result.Transfer = "verified"
				case "truncated-ready":
					if err := os.WriteFile(filepath.Join(a.Root.Path, fixtureNamespace, "ready.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				case "trailing-bytes":
					if err := os.WriteFile(filepath.Join(a.Root.Path, fixtureNamespace, "source", "src", "message.ts"), []byte("changed\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return result, err
			}
			out, err := runFixturesWith(context.Background(), run, api)
			if err == nil || out[failAt].Status != "failed" || out[failAt+1].Status != "not_run" {
				t.Fatal("invalid refusal or retained evidence accepted")
			}
			if calls.receive != failAt-1 {
				t.Fatal("API called after invalid negative evidence")
			}
		})
	}
}

func TestFixtureFramesAndBounds(t *testing.T) {
	ctx := context.Background()
	for _, sources := range [][]fixtureSource{nil, fixtureSources(false), fixtureSources(true)} {
		m, err := fixtureManifest(sources)
		if err != nil {
			t.Fatal(err)
		}
		if m.OperationID != "11111111-1111-4111-8111-111111111111" || m.WorkspaceID != "22222222-2222-4222-8222-222222222222" || m.Incarnation != "33333333-3333-4333-8333-333333333333" || len(m.Files) > 4 {
			t.Fatal("fixed identities or count changed")
		}
		e, err := fixtureExpected(m)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := fixtureFrame(ctx, m, sources)
		if err != nil {
			t.Fatal(err)
		}
		verified, err := transfer.Verify(ctx, bytes.NewReader(frame), e)
		if err != nil || verified.Files != len(sources) || verified.Bytes > 64<<10 {
			t.Fatal("invalid fixture frame", err)
		}
		if len(sources) == 0 {
			continue
		}
		headerLen := len(transfer.Magic) + 4 + int(binary.BigEndian.Uint32(frame[len(transfer.Magic):len(transfer.Magic)+4]))
		cut := headerLen + int(m.Files[0].Size)/2
		if cut <= headerLen || cut >= headerLen+int(m.Files[0].Size) {
			t.Fatal("truncation is not inside first source")
		}
		if _, err := transfer.Verify(ctx, bytes.NewReader(frame[:cut]), e); !errors.Is(err, transfer.ErrTruncated) {
			t.Fatal("wrong truncation error", err)
		}
		if _, err := transfer.Verify(ctx, bytes.NewReader(append(frame, 1)), e); !errors.Is(err, transfer.ErrTrailing) {
			t.Fatal("wrong trailing error", err)
		}
	}
	if _, err := fixtureManifest([]fixtureSource{{"big.ts", strings.Repeat("x", (64<<10)+1), handoff.Regular}}); err == nil {
		t.Fatal("oversized fixture accepted")
	}
	if _, err := fixtureManifest(make([]fixtureSource, 5)); err == nil {
		t.Fatal("excess files accepted")
	}
}

func TestFixturesCanceledAndInvalidInputs(t *testing.T) {
	run := testFixtureRun(t, "xfs")
	api, calls := testFixtureAPI(t, run)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := runFixturesWith(ctx, run, api)
	if !errors.Is(err, context.Canceled) || out[0].Code != "canceled" || calls.inspect != 0 {
		t.Fatal("canceled suite made API calls")
	}
	for _, bad := range []string{"", "XFS", "ext4"} {
		run.profile = bad
		out, err := runFixturesWith(context.Background(), run, api)
		if err == nil || out[0].Status != "failed" || out[1].Status != "not_run" || calls.inspect != 0 {
			t.Fatal("invalid profile used native fallback")
		}
	}
	if _, err := runFixturesWith(nil, run, api); err == nil {
		t.Fatal("nil context accepted")
	}
	if _, err := runFixturesWith(context.Background(), nil, api); err == nil {
		t.Fatal("nil ownership accepted")
	}
}
