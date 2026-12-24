//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/hookbridge"
)

func TestCreateAdmissionEarlyRefusalLeavesNoState(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	beforeRepo, beforeStorage := fixtureFiles(t, root), fixtureFiles(t, storage)
	calls := 0
	checked := e.WithCreateAdmission(func(ctx context.Context, repo Repository, plan Plan) error {
		calls++
		if ctx.Err() != nil || repo.SourceDir != root || !reflect.DeepEqual(plan, *req.Plan) {
			t.Fatal("admission lost resolved repository or reviewed plan")
		}
		return ErrOperationConflict
	})
	if e.createAdmission != nil {
		t.Fatal("builder mutated original engine")
	}
	checkpointError(t, checked.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		beforeAcquire: func() { t.Fatal("refusal reached lifecycle acquisition") },
		beforeGit:     func() { t.Fatal("refusal reached Git boundary") },
	}), "operation_conflict")
	if calls != 1 {
		t.Fatalf("admission calls = %d, want 1", calls)
	}
	checkpointUnchanged(t, root, beforeRepo)
	checkpointUnchanged(t, storage, beforeStorage)
	createAbsent(t, e.StateRoot, e.DataRoot, req.Plan.Path, filepath.Join(root, ".git", managedHookLockName))
}

func TestCreateAdmissionFinalDriftRefusesNativeStart(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	marker := filepath.Join(storage, "native-hook-called")
	createInstallHook(t, root, storage, "touch "+createQuote(marker))
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "admission-topic", Path: filepath.Join(storage, "target")}))
	calls, drift := 0, false
	e = e.WithCreateAdmission(func(ctx context.Context, repo Repository, plan Plan) error {
		calls++
		if calls == 2 {
			if _, err := os.Stat(filepath.Join(root, ".git", managedHookLockName)); err != nil {
				t.Fatal("final policy check is outside lifecycle hook fence", err)
			}
		}
		if drift {
			return ErrOperationConflict
		}
		return nil
	})
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeGit: func() { drift = true }})
	if calls != 2 || r.Disposition != "partial" || r.Error == nil || r.Error.Code != "pre_execution_guard_changed" || r.Receipt == nil || r.Receipt.Phases.Git.State != "failed" {
		t.Fatalf("final refusal did not retain known no-start evidence: calls=%d response=%+v", calls, r)
	}
	createAbsent(t, marker, req.Plan.Path, e.DataRoot, filepath.Join(root, ".git", managedHookLockName))
	if branches := fixtureGit(t, root, "branch", "--list", req.Plan.Branch); branches != "" {
		t.Fatalf("refusal created branch: %s", branches)
	}
	// Refused operations remain historical evidence, not a policy-driven retry.
	e = e.WithCreateAdmission(func(context.Context, Repository, Plan) error {
		t.Fatal("historical replay invoked policy")
		return nil
	})
	replay := e.createReviewed(fixtureContext(t), req)
	if !replay.Historical || !reflect.DeepEqual(replay.Receipt, r.Receipt) {
		t.Fatalf("refusal replay lost evidence: %+v", replay)
	}
}

func TestCreateAdmissionOrdinaryFlows(t *testing.T) {
	for _, mode := range []string{"ordinary", "nil", "allow"} {
		t.Run(mode, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			calls := 0
			check := func(context.Context, Repository, Plan) error { calls++; return nil }
			switch mode {
			case "nil":
				e = e.WithCreateAdmission(check).WithCreateAdmission(nil)
			case "allow":
				e = e.WithCreateAdmission(check)
			}
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			createCompleted(t, e.createReviewed(fixtureContext(t), req))
			want := 0
			if mode == "allow" {
				want = 2
			}
			if calls != want {
				t.Fatalf("admission calls = %d, want %d", calls, want)
			}
		})
	}
}

func TestCreateAdmissionRechecksEvidenceAfterPolicy(t *testing.T) {
	for _, kind := range []string{"receipt", "hook-lock"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			var owner *Owner
			calls := 0
			e = e.WithCreateAdmission(func(context.Context, Repository, Plan) error {
				calls++
				if calls == 2 {
					// Fault injection only: a policy callback must not be able to
					// invalidate evidence and authorize a native start.
					path := filepath.Join(owner.ns.Root, "operations", req.OperationID+".json")
					if kind == "hook-lock" {
						path = filepath.Join(root, ".git", managedHookLockName)
					}
					data := attachmentRead(t, path)
					if err := os.Rename(path, filepath.Join(storage, "retained-evidence")); err != nil {
						t.Fatal(err)
					}
					createWrite(t, path, string(data), 0600)
				}
				return nil
			})
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{configureOwner: func(o *Owner) { owner = o }})
			if calls != 2 || r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "state_blocked" || owner == nil || !owner.poisoned {
				t.Fatalf("callback bypassed evidence fence: calls=%d response=%+v", calls, r)
			}
			createAbsent(t, req.Plan.Path)
			if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
				t.Fatalf("invalid evidence released ownership: %v", err)
			}
		})
	}
}

func TestNativeMutationEnvironmentMatchesMutation(t *testing.T) {
	hookPeerCleanEnvironment(t)
	want, err := mutationEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	got, err := NativeMutationEnvironment()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("probe environment differs from mutation: %v, %v", got, err)
	}
	for _, key := range []string{"GIT_CONFIG_COUNT", "git_dir", "GiT_Work_Tree", hookbridge.EnvKey, strings.ToLower(hookbridge.EnvKey)} {
		for _, value := range []string{"", "inherited"} {
			t.Run(key+"/"+value, func(t *testing.T) {
				t.Setenv(key, value)
				got, err := NativeMutationEnvironment()
				if got != nil || !errors.Is(err, ErrOperationConflict) {
					t.Fatalf("inherited controlled environment admitted: %v, %v", got, err)
				}
			})
		}
	}
}

func TestCreateAdmissionNativeContextDriftInsideCallback(t *testing.T) {
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "PATH"} {
		t.Run(key, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			hookPeerCleanEnvironment(t)
			marker := filepath.Join(storage, "native-hook-called")
			helperMarker := filepath.Join(storage, "alternate-git-called")
			createInstallHook(t, root, storage, "printf native > "+createQuote(marker))
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "context-topic", Path: filepath.Join(storage, "target")}))
			snapshot, err := Discover(fixtureContext(t), root)
			if err != nil {
				t.Fatal(err)
			}
			changed := t.TempDir()
			if key == "PATH" {
				createWrite(t, filepath.Join(changed, "git"), "#!/bin/sh\nprintf helper > "+createQuote(helperMarker)+"\n", 0700)
				changed += string(os.PathListSeparator) + os.Getenv("PATH")
			}
			original, present := os.LookupEnv(key)
			calls := 0
			result := runCreateGitAdmitted(fixtureContext(t), snapshot.Repository, *req.Plan, func(start func() error) error {
				calls++
				// The command has captured context A; policy now observes B.
				t.Setenv(key, changed)
				if os.Getenv(key) != changed {
					t.Fatal("policy did not observe changed context")
				}
				return start()
			})
			if calls != 1 || result.Started || !result.AdmissionRefused || result.GroupUncertain || result.ScopeUncertain || !result.CleanupSettled {
				t.Fatalf("native context drift was not a settled refusal: calls=%d result=%+v", calls, result)
			}
			createAbsent(t, marker, helperMarker, req.Plan.Path)
			if present {
				t.Setenv(key, original)
			} else if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
			if branches := fixtureGit(t, root, "branch", "--list", req.Plan.Branch); branches != "" {
				t.Fatal("native context refusal created a branch")
			}
		})
	}
}

func TestCreateAdmissionNativeContextPrecheck(t *testing.T) {
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "PATH"} {
		t.Run(key, func(t *testing.T) {
			hookPeerCleanEnvironment(t)
			env, err := mutationEnvironment()
			if err != nil {
				t.Fatal(err)
			}
			ctx := fixtureContext(t)
			cmd := exec.CommandContext(ctx, "git", "--version")
			path, err := filepath.Abs(cmd.Path)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Env = env
			native := nativeCreateContext{env: env, gitPath: path}
			// B is already stable before the admission observer would run.
			changed := t.TempDir()
			if key == "PATH" {
				changed += string(os.PathListSeparator) + os.Getenv("PATH")
			}
			t.Setenv(key, changed)
			result := runCreateCommand(ctx, cmd, native.admission(func(func() error) error {
				t.Fatal("context-B observer reached despite captured context A")
				return nil
			}))
			if result.Started || !result.AdmissionRefused || result.ScopeUncertain {
				t.Fatalf("pre-admission context drift was not refused: %+v", result)
			}
		})
	}
}

func TestCreateAdmissionNativeLookupCWDDrift(t *testing.T) {
	hookPeerCleanEnvironment(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git, err = filepath.Abs(git)
	if err != nil {
		t.Fatal(err)
	}
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		bin := filepath.Join(dir, "bin")
		if err := os.Mkdir(bin, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
			t.Fatal(err)
		}
	}
	// Explicitly opt into exec's existing relative-PATH behavior for this test.
	// Production does not alter GODEBUG or rewrite cmd.Path.
	t.Setenv("GODEBUG", "execerrdot=0")
	t.Setenv("PATH", "bin")
	t.Chdir(first)
	pwd := os.Getenv("PWD")
	env, err := mutationEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	ctx := fixtureContext(t)
	cmd := exec.CommandContext(ctx, "git", "--version")
	if cmd.Err != nil {
		t.Fatal(cmd.Err)
	}
	path, err := filepath.Abs(cmd.Path)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = env
	native := nativeCreateContext{env: env, gitPath: path}
	result := runCreateCommand(ctx, cmd, native.admission(func(start func() error) error {
		t.Chdir(second)
		// Keep the environment byte-for-byte stable to isolate lookup's CWD
		// dependence rather than the separate environment snapshot guard.
		t.Setenv("PWD", pwd)
		return start()
	}))
	if result.Started || !result.AdmissionRefused || result.ScopeUncertain {
		t.Fatalf("relative lookup CWD drift was not refused: %+v", result)
	}
}

func TestCreateAdmissionNativeContextAllowsCarriedHook(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	hookPeerCleanEnvironment(t)
	marker := filepath.Join(storage, "carried-hook-context")
	createInstallHook(t, root, storage, "printf '%s' \"$"+hookbridge.EnvKey+"\" > "+createQuote(marker))
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "context-topic", Path: filepath.Join(storage, "target")}))
	snapshot, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	const carried = "intentional-carried-context"
	ctx := hookbridge.Carry(fixtureContext(t), carried)
	calls := 0
	result := runCreateGitAdmitted(ctx, snapshot.Repository, *req.Plan, func(start func() error) error {
		calls++
		return start()
	})
	if calls != 1 || !result.Started || !result.Reaped || !result.ExitedOK || result.AdmissionRefused || result.GroupUncertain || result.ScopeUncertain || !result.CleanupSettled {
		t.Fatalf("stable context with carried hook failed: calls=%d result=%+v", calls, result)
	}
	if data := attachmentRead(t, marker); string(data) != carried {
		t.Fatal("intentional carried hook context was lost")
	}
	if branches := fixtureGit(t, root, "branch", "--list", req.Plan.Branch); branches == "" {
		t.Fatal("stable context did not create branch")
	}
	if _, err := os.Stat(req.Plan.Path); err != nil {
		t.Fatal("stable context did not create worktree", err)
	}
}
