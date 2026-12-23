package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/destination"
)

type reportWriterFunc func([]byte) (int, error)

func (f reportWriterFunc) Write(data []byte) (int, error) { return f(data) }
func TestReportCancellationDuringFullWriteReturnsFailureOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	writes := 0
	code := writeReport(ctx, reportWriterFunc(func(data []byte) (int, error) { writes++; n, err := out.Write(data); cancel(); return n, err }), report{Format: bundleFormat, Status: "fixtures_passed_pending_owner_review", Cleanup: "verified_removed", Fixtures: []outcome{}}, 0)
	if code == 0 || writes != 1 || out.Len() == 0 || out.Len() > maxReport {
		t.Fatal("canceled report write acknowledged or repeated")
	}
}

func runnerTestOptions() options {
	return options{Root: "/owned/private-fixture", Profile: "btrfs", Quiescent: true, Run: true,
		RootIdentity: "1:2:3", DestinationPolicy: destination.PolicyDigest(), StagingPolicy: destination.StagingPolicyDigest()}
}

func runnerTestArgs(o options) []string {
	a := []string{"--root=" + o.Root, "--profile=" + o.Profile, "--quiescent"}
	if o.Run {
		a = append(a, "--run", "--confirm-root="+o.RootIdentity, "--confirm-destination-policy="+o.DestinationPolicy, "--confirm-staging-policy="+o.StagingPolicy)
	}
	return a
}

func runnerTestPassed() []outcome {
	names := []string{"admission", "receive-typescript", "stage-python", "reject-header", "reject-grant", "retain-truncated", "retain-trailing", "refuse-replay"}
	out := make([]outcome, len(names))
	for i, name := range names {
		out[i] = outcome{Name: name, Status: "passed"}
	}
	return out
}

// Every dependency is fake, including platform and bundle validation. No live
// platform probe, filesystem proof, selected root, or executable is accessed.
func runnerTestDeps(t *testing.T, o options) (dependencies, *[]string) {
	t.Helper()
	calls := &[]string{}
	mark := func(s string) { *calls = append(*calls, s) }
	run := &ownedRun{Name: "dq-fake-owned-run"}
	return dependencies{
		platform: func() (platform, error) {
			mark("platform")
			return platform{OS: "linux", Arch: "arm64", UID: 1000, EUID: 1000}, nil
		},
		bundle: func(ctx context.Context, dir, exe, arch string) (bundleInfo, error) {
			mark("bundle")
			if dir != "fake-bundle" || exe != "fake-executable" || arch != "arm64" {
				t.Fatal("bundle arguments")
			}
			return bundleInfo{SourceDigest: "source", BinaryDigest: "binary"}, nil
		},
		preflight: func(ctx context.Context, root, profile string) (observation, error) {
			mark("preflight")
			if root != o.Root || profile != o.Profile {
				t.Fatal("preflight arguments")
			}
			return observation{RootIdentity: o.RootIdentity, Filesystem: o.Profile, Profile: profileName(o.Profile)}, nil
		},
		create: func(ctx context.Context, got options) (*ownedRun, error) {
			mark("create")
			if got != o {
				t.Fatal("create options changed")
			}
			return run, nil
		},
		fixtures: func(ctx context.Context, got *ownedRun) ([]outcome, error) {
			mark("fixtures")
			if got != run {
				t.Fatal("run adopted")
			}
			return runnerTestPassed(), nil
		},
		cleanup: func(ctx context.Context, got *ownedRun) error {
			mark("cleanup")
			if got != run || ctx.Err() != nil {
				t.Fatal("cleanup ownership/context")
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("cleanup unbounded")
			}
			return nil
		},
	}, calls
}

func TestRunnerParseBeforeIO(t *testing.T) {
	o := runnerTestOptions()
	valid := runnerTestArgs(o)
	if got, err := parseOptions(valid); err != nil || got != o {
		t.Fatalf("valid flags: %+v %v", got, err)
	}
	for _, args := range [][]string{
		nil, {}, {"--root=/owned", "--profile=btrfs"},
		{"--root=/owned", "--profile=btrfs", "--preflight"},
		{"--root=", "--profile=btrfs", "--quiescent"},
		{"--root=relative", "--profile=btrfs", "--quiescent"},
		{"--root=/owned", "--profile=ext4", "--quiescent"},
		append(append([]string{}, valid...), "--run"),
		append(append([]string{}, valid...), "--preflight"),
		append(append([]string{}, valid...), "--root=/other"),
		append(append([]string{}, valid...), "-quiescent=true"),
		append(append([]string{}, valid...), "positional"),
		append(append([]string{}, valid...), "--unknown"),
	} {
		if _, err := parseOptions(args); err == nil {
			t.Errorf("accepted invalid arguments: %q", args)
		}
	}
	for _, field := range []string{"root", "destination", "staging"} {
		bad := o
		switch field {
		case "root":
			bad.RootIdentity = ""
		case "destination":
			bad.DestinationPolicy = "wrong"
		case "staging":
			bad.StagingPolicy = "wrong"
		}
		if _, err := parseOptions(runnerTestArgs(bad)); err == nil {
			t.Errorf("accepted missing/wrong %s confirmation", field)
		}
	}
	preflight := []string{"--root=" + o.Root, "--profile=btrfs", "--quiescent"}
	for _, flag := range []string{"--confirm-root=1:2:3", "--confirm-destination-policy=" + o.DestinationPolicy, "--confirm-staging-policy=" + o.StagingPolicy} {
		if _, err := parseOptions(append(append([]string{}, preflight...), flag)); err == nil {
			t.Errorf("accepted preflight confirmation %s", flag)
		}
	}
}

func TestRunnerDefaultAndExplicitPreflightNeverCreate(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		o := runnerTestOptions()
		o.Run = false
		args := runnerTestArgs(o)
		if explicit {
			args = append(args, "--preflight")
		}
		parsed, err := parseOptions(args)
		if err != nil {
			t.Fatal(err)
		}
		d, calls := runnerTestDeps(t, parsed)
		r, code := qualify(context.Background(), "fake-bundle", "fake-executable", parsed, d)
		if code != 0 || r.Status != "preflight_only_no_fixtures_run" || r.Cleanup != "not_created" || len(r.Fixtures) != 0 || r.RunID != "" {
			t.Fatalf("preflight report: %+v code=%d", r, code)
		}
		if !reflect.DeepEqual(*calls, []string{"platform", "bundle", "preflight"}) {
			t.Fatal("preflight wrote", *calls)
		}
	}
}

func TestRunnerExactFixtureResults(t *testing.T) {
	for _, kind := range []string{"pass", "missing", "extra", "reordered", "failed", "not_run", "unknown-status", "code"} {
		t.Run(kind, func(t *testing.T) {
			o := runnerTestOptions()
			d, calls := runnerTestDeps(t, o)
			fixtures := d.fixtures
			d.fixtures = func(ctx context.Context, run *ownedRun) ([]outcome, error) {
				out, err := fixtures(ctx, run)
				switch kind {
				case "missing":
					out = out[:7]
				case "extra":
					out = append(out, outcome{Name: "extra", Status: "passed"})
				case "reordered":
					out[0], out[1] = out[1], out[0]
				case "failed", "not_run":
					out[0].Status = kind
				case "unknown-status":
					out[0].Status = "success"
				case "code":
					out[0].Code = "refused"
				}
				return out, err
			}
			r, code := qualify(context.Background(), "fake-bundle", "fake-executable", o, d)
			if r.Cleanup != "verified_removed" || (*calls)[len(*calls)-1] != "cleanup" {
				t.Fatal("cleanup missing")
			}
			if kind == "pass" {
				if code != 0 || r.Status != "fixtures_passed_pending_owner_review" || !reflect.DeepEqual(r.Fixtures, runnerTestPassed()) {
					t.Fatalf("success: %+v %d", r, code)
				}
			} else if code == 0 || r.ErrorCode != "fixtures" {
				t.Fatalf("invalid fixture set passed: %+v", r)
			}
		})
	}
}

func TestRunnerCreatedErrorAndIndependentCleanup(t *testing.T) {
	for _, creationError := range []bool{false, true} {
		for _, cleanupError := range []bool{false, true} {
			o := runnerTestOptions()
			d, calls := runnerTestDeps(t, o)
			secret := errors.New("private native detail /operator/secret-root")
			create, cleanup := d.create, d.cleanup
			if creationError {
				d.create = func(ctx context.Context, o options) (*ownedRun, error) { r, _ := create(ctx, o); return r, secret }
			}
			want := runnerTestPassed()
			want[0] = outcome{Name: "admission", Status: "failed", Code: "changed"}
			for i := 1; i < len(want); i++ {
				want[i].Status = "not_run"
			}
			fixtures := d.fixtures
			d.fixtures = func(ctx context.Context, r *ownedRun) ([]outcome, error) {
				_, _ = fixtures(ctx, r)
				return want, destination.ErrChanged
			}
			d.cleanup = func(ctx context.Context, r *ownedRun) error {
				if err := cleanup(ctx, r); err != nil {
					t.Fatal(err)
				}
				if cleanupError {
					return secret
				}
				return nil
			}
			r, code := qualify(context.Background(), "fake-bundle", "fake-executable", o, d)
			if code == 0 || (*calls)[len(*calls)-1] != "cleanup" {
				t.Fatal("created run error skipped cleanup")
			}
			if creationError {
				if len(r.Fixtures) != 0 {
					t.Fatal("fixtures ran after create error")
				}
			} else if !reflect.DeepEqual(r.Fixtures, want) {
				t.Fatal("cleanup overwrote fixture outcomes")
			}
			if cleanupError {
				if r.Cleanup != "retained_cleanup_unconfirmed" || r.Status != "cleanup_failed" || r.ErrorCode != "cleanup" {
					t.Fatalf("cleanup failure hidden: %+v", r)
				}
			} else if r.Cleanup != "verified_removed" {
				t.Fatal("cleanup result missing")
			}
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "private native") || strings.Contains(string(data), "/operator/") || strings.Contains(string(data), o.Root) {
				t.Fatal("report leaked private path/error")
			}
		}
	}
}

func TestRunnerRefusalsDoNotWrite(t *testing.T) {
	for _, kind := range []string{"nil-context", "canceled", "cancel-preflight", "root-echo", "destination-policy", "staging-policy", "empty-root", "preflight-error", "bundle-error", "unsupported-os", "unsupported-arch", "root-user", "euid"} {
		t.Run(kind, func(t *testing.T) {
			o := runnerTestOptions()
			d, calls := runnerTestDeps(t, o)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "nil-context":
				ctx = nil
			case "canceled":
				cancel()
			case "root-echo":
				o.RootIdentity = "1:2:4"
			case "destination-policy":
				o.DestinationPolicy = "changed"
			case "staging-policy":
				o.StagingPolicy = "changed"
			case "cancel-preflight", "empty-root", "preflight-error":
				preflight := d.preflight
				d.preflight = func(ctx context.Context, root, profile string) (observation, error) {
					obs, err := preflight(ctx, root, profile)
					if kind == "cancel-preflight" {
						cancel()
						return obs, err
					}
					if kind == "empty-root" {
						return observation{}, errRefused
					}
					return observation{}, destination.ErrChanged
				}
			case "bundle-error":
				d.bundle = func(context.Context, string, string, string) (bundleInfo, error) { return bundleInfo{}, errBundle }
			default:
				d.platform = func() (platform, error) {
					p := platform{OS: "linux", Arch: "amd64", UID: 1000, EUID: 1000}
					switch kind {
					case "unsupported-os":
						p.OS = "darwin"
					case "unsupported-arch":
						p.Arch = "386"
					case "root-user":
						p.UID = 0
						p.EUID = 0
					case "euid":
						p.EUID = 1001
					}
					return p, nil
				}
			}
			r, code := qualify(ctx, "fake-bundle", "fake-executable", o, d)
			if code == 0 || r.Cleanup != "not_created" || r.RunID != "" || len(r.Fixtures) != 0 {
				t.Fatalf("refusal wrote: %+v", r)
			}
			for _, call := range *calls {
				if call == "create" || call == "fixtures" || call == "cleanup" {
					t.Fatal("write on refusal", *calls)
				}
			}
		})
	}
}

func TestRunnerCancellationStillCleansQuiescentRun(t *testing.T) {
	o := runnerTestOptions()
	d, calls := runnerTestDeps(t, o)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fixtures := d.fixtures
	d.fixtures = func(ctx context.Context, r *ownedRun) ([]outcome, error) {
		out, err := fixtures(ctx, r)
		cancel()
		return out, err
	}
	r, code := qualify(ctx, "fake-bundle", "fake-executable", o, d)
	if code == 0 || r.ErrorCode != "canceled" || r.Status != "fixtures_incomplete" || r.Cleanup != "verified_removed" || (*calls)[len(*calls)-1] != "cleanup" {
		t.Fatalf("cancellation cleanup: %+v", r)
	}
}

func TestRunnerCancellationDuringSuccessfulCleanupCannotPass(t *testing.T) {
	o := runnerTestOptions()
	d, calls := runnerTestDeps(t, o)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleanup := d.cleanup
	d.cleanup = func(cleanupCtx context.Context, run *ownedRun) error {
		if err := cleanup(cleanupCtx, run); err != nil {
			return err
		}
		if ctx.Err() != nil {
			t.Fatal("original context canceled before cleanup")
		}
		cancel()
		if cleanupCtx.Err() != nil {
			t.Fatal("original cancellation propagated to detached cleanup context")
		}
		return nil
	}
	r, code := qualify(ctx, "fake-bundle", "fake-executable", o, d)
	if code != 1 || r.Cleanup != "verified_removed" || r.Status != "fixtures_incomplete" || r.ErrorCode != "canceled" {
		t.Fatalf("cleanup cancellation reported a pass: %+v code=%d", r, code)
	}
	if !reflect.DeepEqual(r.Fixtures, runnerTestPassed()) {
		t.Fatal("cleanup cancellation altered fixture outcomes", r.Fixtures)
	}
	if !reflect.DeepEqual(*calls, []string{"platform", "bundle", "preflight", "create", "fixtures", "cleanup"}) {
		t.Fatal("unexpected runner calls", *calls)
	}
}
