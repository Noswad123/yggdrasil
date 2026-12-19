//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/hookbridge"
	"yggdrasil/internal/store"
)

func hookBridgeBinary(t *testing.T) string {
	t.Helper()
	path := os.Getenv("YGG_TEST_BINARY")
	if path == "" {
		t.Skip("set YGG_TEST_BINARY to an owned, built ygg CLI to exercise managed hooks")
	}
	if !filepath.IsAbs(path) {
		t.Fatal("YGG_TEST_BINARY must be absolute")
	}
	canonical, err := CanonicalPath(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		t.Fatal("YGG_TEST_BINARY must name an executable regular CLI file", err)
	}
	return canonical
}

func hookBridgeInstall(t *testing.T, root string, m *store.Manager, executable string) store.HookStatus {
	t.Helper()
	// checkpointFixture intentionally disables hooks; only this owned repository
	// opts back into native hooks before installing the managed wrapper.
	fixtureGit(t, root, "config", "--unset-all", "core.hooksPath")
	status, err := m.InstallHooks(executable, false)
	if err != nil || status.State != "installed" {
		t.Fatalf("install managed hook: %+v %v", status, err)
	}
	return status
}

func TestARC47HookBridgeDefersPrivateLinksUntilCoordinatorAttach(t *testing.T) {
	binary := hookBridgeBinary(t)
	root, e, storage, m := attachmentFixture(t)
	hookBridgeInstall(t, root, m, binary)
	beforePrivate := fixtureFiles(t, m.Root())
	head := fixtureGit(t, root, "rev-parse", "HEAD")
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	registered, attaching := 0, 0
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		afterRegistry: func() error {
			registered++
			createAbsent(t, filepath.Join(req.Plan.Path, ".env.arc47"), filepath.Join(req.Plan.Path, "local", "directory"))
			if got := registryCheckout(t, root, req.Plan.Path); got.Head != req.Plan.BaseCommit {
				t.Fatal("native checkout did not reach registration")
			}
			attachmentLinks(t, root, m)
			checkpointUnchanged(t, m.Root(), beforePrivate)
			return nil
		},
		beforeAttachment: func() {
			attaching++
			createAbsent(t, filepath.Join(req.Plan.Path, ".env.arc47"), filepath.Join(req.Plan.Path, "local", "directory"))
		},
	})
	record := attachmentSucceeded(t, r, "succeeded", 2)
	if registered != 1 || attaching != 1 || record.ManagedHookDigest == "" {
		t.Fatal("managed hook admission or coordinator attachment boundary was omitted")
	}
	attachmentLinks(t, root, m)
	attachmentLinks(t, req.Plan.Path, m)
	checkpointUnchanged(t, m.Root(), beforePrivate)
	if fixtureGit(t, root, "rev-parse", "HEAD") != head {
		t.Fatal("managed creation changed source HEAD")
	}
	createAbsent(t, filepath.Join(root, ".git", managedHookLockName))
}

func TestARC47HookBridgeOldPeerRefusesBeforeGit(t *testing.T) {
	hookBridgeBinary(t)
	root, e, storage, m := attachmentFixture(t)
	peer := filepath.Join(storage, "old-peer")
	marker := filepath.Join(storage, "peer-called")
	createWrite(t, peer, "#!/bin/sh\nprintf '%s\\n' called > "+createQuote(marker)+"\nprintf '%s\\n' 'old ygg: no hook-bridge capability'\n", 0700)
	hookBridgeInstall(t, root, m, peer)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
	beforePrivate := fixtureFiles(t, m.Root())
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		beforeAcquire: func() { t.Fatal("old peer reached persistent admission") },
		run: func(context.Context, Repository, Plan) gitCreateResult {
			t.Fatal("old peer started Git")
			return gitCreateResult{}
		},
	})
	checkpointError(t, r, "attachment_unavailable")
	if string(attachmentRead(t, marker)) != "called\n" {
		t.Fatal("old peer was not capability-probed")
	}
	createAbsent(t, req.Plan.Path, e.StateRoot, filepath.Join(root, ".git", managedHookLockName))
	attachmentLinks(t, root, m)
	checkpointUnchanged(t, m.Root(), beforePrivate)
}

func TestARC47HookBridgeDriftBeforeGitPreventsNativeEffect(t *testing.T) {
	binary := hookBridgeBinary(t)
	for _, kind := range []string{"same-path-peer", "core.hooksPath", "wrapper"} {
		t.Run(kind, func(t *testing.T) {
			root, e, storage, m := attachmentFixture(t)
			// The tiny owned forwarding peer is replaceable; never modify or copy
			// the supplied CLI or the Go test executable.
			peer := filepath.Join(storage, "peer")
			createWrite(t, peer, "#!/bin/sh\nexec "+createQuote(binary)+" \"$@\"\n", 0700)
			status := hookBridgeInstall(t, root, m, peer)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "target")}))
			beforePrivate := fixtureFiles(t, m.Root())
			drifted := false
			r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
				beforeGit: func() {
					drifted = true
					switch kind {
					case "same-path-peer":
						source, err := os.Open(peer)
						if err != nil {
							t.Fatal(err)
						}
						defer source.Close()
						replacement := filepath.Join(storage, "replacement-peer")
						out, err := os.OpenFile(replacement, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
						if err != nil {
							t.Fatal(err)
						}
						_, copyErr := io.Copy(out, source)
						closeErr := out.Close()
						if copyErr != nil || closeErr != nil {
							t.Fatal("copy owned peer", copyErr, closeErr)
						}
						if err := os.Rename(replacement, peer); err != nil {
							t.Fatal(err)
						}
					case "core.hooksPath":
						fixtureGit(t, root, "config", "core.hooksPath", os.DevNull)
					case "wrapper":
						createWrite(t, status.Path, string(attachmentRead(t, status.Path))+"# fixture drift\n", 0755)
					}
				},
				run: func(context.Context, Repository, Plan) gitCreateResult {
					t.Fatal("changed managed hook started Git")
					return gitCreateResult{}
				},
				beforeAttachment: func() { t.Fatal("changed hook reached attachment") },
			})
			if !drifted || r.Disposition != "partial" || r.Error == nil || r.Error.Code != "pre_execution_guard_changed" || r.Receipt == nil || r.Receipt.ManagedHookDigest == "" || r.Receipt.PendingPhase != "" || r.Receipt.Phases.Git.State != "failed" || r.Receipt.Phases.Attachment.State != "not_attempted" || r.Receipt.CheckoutID != "" {
				t.Fatalf("hook drift lost known no-native result: %+v", r)
			}
			createAbsent(t, req.Plan.Path, filepath.Join(root, ".git", managedHookLockName))
			if strings.Contains(fixtureGit(t, root, "worktree", "list", "--porcelain"), req.Plan.Path) {
				t.Fatal("hook drift registered a checkout")
			}
			attachmentLinks(t, root, m)
			checkpointUnchanged(t, m.Root(), beforePrivate)
		})
	}
}

func TestARC47HookBridgeOriginalStdinExitAndNativeRejection(t *testing.T) {
	binary := hookBridgeBinary(t)
	root, e, storage, m := attachmentFixture(t)
	target := filepath.Join(storage, "target")
	log := filepath.Join(storage, "original-stdin")
	order := filepath.Join(storage, "original-before-bridge")
	peer := filepath.Join(storage, "peer")
	createWrite(t, peer, "#!/bin/sh\nif [ \"${1-}\" != hook-bridge ]; then\n  [ -f "+createQuote(log)+" ] || exit 98\n  printf '%s\\n' original-first > "+createQuote(order)+"\nfi\nexec "+createQuote(binary)+" \"$@\"\n", 0700)
	hook := filepath.Join(root, ".git", "hooks", "post-checkout")
	createWrite(t, hook, "#!/bin/sh\n[ ! -e "+createQuote(filepath.Join(target, ".env.arc47"))+" ] || exit 99\nIFS= read -r line || :\nprintf '%s' \"$line\" > "+createQuote(log)+"\nexit 23\n", 0755)
	status := hookBridgeInstall(t, root, m, peer)
	if !status.Original {
		t.Fatal("installer did not preserve original hook")
	}
	// Exercise stdin independently: native worktree add supplies no payload.
	// An explicitly present empty context must not fall back to legacy attach.
	env, err := mutationEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(fixtureContext(t), status.Path, "old", "new", "1")
	cmd.Dir = root
	cmd.Env = append(hookbridge.Scrub(env), hookbridge.EnvKey+"=")
	cmd.Stdin = strings.NewReader("owned stdin payload\n")
	cmd.WaitDelay = 100 * time.Millisecond
	var output mutationOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("wrapper lost original exit: %v", err)
	}
	if string(attachmentRead(t, log)) != "owned stdin payload" {
		t.Fatal("bridge consumed original hook stdin")
	}
	if string(attachmentRead(t, order)) != "original-first\n" {
		t.Fatal("bridge ran before original hook")
	}
	for _, path := range []string{log, order} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	beforePrivate := fixtureFiles(t, m.Root())
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: target}))
	registered := 0
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{
		afterRegistry: func() error {
			registered++
			createAbsent(t, filepath.Join(target, ".env.arc47"), filepath.Join(target, "local", "directory"))
			return nil
		},
		beforeAttachment: func() { t.Fatal("parent attached after original hook rejected Git") },
	})
	if registered != 1 || r.Disposition != "unknown" || r.Error == nil || r.Error.Code != "git_command_failed_after_registration" || r.Receipt == nil || r.Receipt.ManagedHookDigest == "" || r.Receipt.Phases.Attachment.State != "not_attempted" || r.Receipt.PendingPhase != "git" || r.Receipt.CheckoutID == "" {
		t.Fatalf("original rejection lost native failure/registration evidence: %+v", r)
	}
	createAbsent(t, filepath.Join(target, ".env.arc47"), filepath.Join(target, "local", "directory"))
	if string(attachmentRead(t, order)) != "original-first\n" {
		t.Fatal("native managed hook did not run original before bridge")
	}
	attachmentLinks(t, root, m)
	checkpointUnchanged(t, m.Root(), beforePrivate)
}
