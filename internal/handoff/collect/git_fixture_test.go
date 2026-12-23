//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

func init() {
	if handled, code := worktree.RunProcessAnchor(os.Args[1:]); handled {
		os.Exit(code)
	}
}

func collectGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=Collect Fixture", "GIT_AUTHOR_EMAIL=collect@example.invalid", "GIT_COMMITTER_NAME=Collect Fixture", "GIT_COMMITTER_EMAIL=collect@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("owned fixture git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Real Git and lifecycle creation are SETUP ONLY. Recover itself has no writer
// seam. This is a local fixture, not Start/native or remote round-trip qualification.
func TestCollectRealLifecyclePreservesUnrelatedDirtyIndex(t *testing.T) {
	in, _, d, _ := collectFixture(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required for owned checkout fixture")
	}
	collectGit(t, in.Profile.SourceDir, "init", "-b", "main")
	collectGit(t, in.Profile.SourceDir, "add", "--", "a.txt", "d.txt", "mode.txt")
	collectGit(t, in.Profile.SourceDir, "-c", "commit.gpgsign=false", "commit", "-m", "owned fixture")
	// Replace only the exact synthetic fixture checkout made by collectFixture.
	for _, name := range []string{"a.txt", "d.txt", "mode.txt"} {
		if err := os.Remove(filepath.Join(in.LocalReady.WorktreePath, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(in.LocalReady.WorktreePath); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	e := worktree.Engine{StateRoot: in.Profile.LifecycleStateRoot, DataRoot: in.Profile.LifecycleDataRoot}
	params, _ := json.Marshal(worktree.CreateParams{BranchMode: "new", Branch: "collect-fixture", Path: in.LocalReady.WorktreePath, Base: "HEAD"})
	preview := e.Handle(ctx, worktree.Request{Version: worktree.Version, RequestID: "collect-fixture-preview", Action: "create", SourceDir: in.Profile.SourceDir, OperationID: in.OperationID, Params: params})
	if preview.Error != nil || preview.Plan == nil {
		t.Fatalf("lifecycle setup preview: %+v", preview)
	}
	req, err := worktree.SavedPlanRequest(*preview.Plan, in.OperationID, "collect-fixture-create")
	if err != nil {
		t.Fatal(err)
	}
	created := e.Handle(ctx, req)
	if created.Error != nil || created.Disposition != "succeeded" || created.Receipt == nil || created.Checkout == nil || created.Checkout.CheckoutID == nil {
		t.Fatalf("lifecycle setup create: %+v", created)
	}
	rc := created.Receipt
	proof := start.CheckoutProof{RepoID: rc.RepoID, NamespaceID: rc.NamespaceID, CheckoutID: rc.CheckoutID, CheckoutRef: rc.CheckoutRef, Path: created.Checkout.Path, Branch: created.Checkout.Branch, BaseCommit: created.Checkout.Head}
	open := d.openReady
	d.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, ack bool) (*start.ReadyInspection, error) {
		ready, err := open(ctx, p, id, r, ack)
		if ready != nil {
			ready.Checkout = proof
		}
		return ready, err
	}
	d.discover = worktree.Discover
	d.registry = worktree.ObserveRegistry
	collectWrite(t, filepath.Join(proof.Path, "unrelated.txt"), []byte("staged fixture"))
	collectGit(t, proof.Path, "add", "--", "unrelated.txt")
	collectWrite(t, filepath.Join(proof.Path, "unrelated.txt"), []byte("unstaged fixture"))
	collectWrite(t, filepath.Join(proof.Path, "untracked.txt"), []byte("untracked fixture"))
	index := collectGit(t, proof.Path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Lstat(index)
	if err != nil {
		t.Fatal(err)
	}
	r, err := collectRun(t, in, d)
	if err != nil || r.Disposition != "recovery_verified_review_clean" {
		t.Fatalf("%+v %+v %v", r, r.Review, err)
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Lstat(index)
	if err != nil || !bytes.Equal(before, after) || collectStatIdentity(beforeInfo) != collectStatIdentity(afterInfo) {
		t.Fatal("collect refreshed/changed unrelated index", err)
	}
	data, err := os.ReadFile(filepath.Join(proof.Path, "unrelated.txt"))
	if err != nil || string(data) != "unstaged fixture" {
		t.Fatal("collect changed unrelated working edits", err)
	}
}
