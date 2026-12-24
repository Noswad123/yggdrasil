package start

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

func configureInactiveFixtureDriver(t *testing.T, p Profile) (string, string, []byte) {
	t.Helper()
	marker := filepath.Join(filepath.Dir(p.SourceDir), "helper-invoked")
	program := filepath.Join(filepath.Dir(p.SourceDir), "owned-filter.sh")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf invoked > '"+marker+"'\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(os.Getenv("HOME"), ".gitconfig")
	config := []byte("[filter \"lfs\"]\n clean = /bin/sh '" + program + "'\n smudge = /bin/sh '" + program + "'\n process = /bin/sh '" + program + "'\n required = true\n")
	if err := os.WriteFile(global, config, 0600); err != nil {
		t.Fatal(err)
	}
	return marker, global, config
}

func TestLocalStartInactiveGlobalFiltersEndToEnd(t *testing.T) {
	p, plan, approval, deps := localFixture(t, false)
	marker, configPath, config := configureInactiveFixtureDriver(t, p)
	localPath := filepath.Join(p.SourceDir, ".git", "config")
	localBefore, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(p.SourceDir, ".git", "index")
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	// Force status to reconsider stat data, rather than relying on cached clean
	// observations as accidental evidence that a clean driver never ran.
	future := time.Now().Add(10 * time.Second)
	if err := os.Chtimes(filepath.Join(p.SourceDir, p.Policy.Paths[0]), future, future); err != nil {
		t.Fatal(err)
	}
	fresh, err := preview(context.Background(), p, Args{plan.OperationID, plan.Worktree.Branch, plan.Source.BaseCommit})
	if err != nil || fresh.Digest != plan.Digest {
		t.Fatalf("inactive preview: %v %+v", err, ReadinessIssues(err))
	}
	if _, err := checkReadiness(context.Background(), p, plan, deps); err != nil {
		t.Fatalf("inactive readiness: %v %+v", err, ReadinessIssues(err))
	}
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err != nil || result.Disposition != "local_ready" || result.Git != "succeeded" || result.Payload != "succeeded" {
		t.Fatalf("inactive Start: %+v %v %+v", result, err, ReadinessIssues(err))
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("configured helper executed", err)
	}
	for path, before := range map[string][]byte{configPath: config, localPath: localBefore, indexPath: indexBefore} {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("Start changed configuration or original source index", path, err)
		}
	}
}

func TestLocalStartFinalNativePolicyDriftRefuses(t *testing.T) {
	for _, kind := range []string{"replacement", "attributes", "grafts"} {
		t.Run(kind, func(t *testing.T) {
			p, plan, approval, deps := localFixture(t, false)
			var replacement string
			if kind == "replacement" {
				readinessWrite(t, filepath.Join(p.SourceDir, "unselected.bin"), "inert fixture\n")
				readinessWrite(t, filepath.Join(p.SourceDir, ".gitattributes"), "unselected.bin filter=lfs\n")
				fixtureGit(t, p.SourceDir, "add", "--", ".gitattributes", "unselected.bin")
				fixtureGit(t, p.SourceDir, "commit", "-m", "owned replacement candidate")
				replacement = fixtureGit(t, p.SourceDir, "rev-parse", "HEAD")
				fixtureGit(t, p.SourceDir, "reset", "--hard", plan.Source.BaseCommit)
			}
			marker, _, _ := configureInactiveFixtureDriver(t, p)
			attrs := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "attributes")
			if err := os.MkdirAll(filepath.Dir(attrs), 0700); err != nil {
				t.Fatal(err)
			}
			calls := 0
			deps.apply = func(ctx context.Context, engine worktree.Engine, req worktree.Request) worktree.Response {
				return engine.WithCreateAdmission(func(ctx context.Context, repo worktree.Repository, reviewed worktree.Plan) error {
					calls++
					// Use the real production assessment at both lifecycle boundaries.
					// Only this fixture callback injects drift after the first sample.
					if err := checkoutProcessing(ctx, repo, reviewed.BaseCommit); err != nil {
						return err
					}
					if calls == 1 {
						switch kind {
						case "replacement":
							fixtureGit(t, p.SourceDir, "update-ref", "refs/replace/"+plan.Source.BaseCommit, replacement)
						case "grafts":
							readinessWrite(t, filepath.Join(repo.CommonDir, "info", "grafts"), "inert unsupported history\n")
						case "attributes":
							readinessWrite(t, attrs, "* filter=lfs\n")
						}
					}
					return nil
				}).Handle(ctx, req)
			}
			deps.publish = nil // no uncertain lifecycle result may reach publication
			result, err := executeLocal(context.Background(), p, plan, approval, deps)
			if err == nil || calls != 2 || result.Disposition == "local_ready" || result.Git != "failed" || result.Payload != "not_attempted" || result.LifecycleErrorCode != "pre_execution_guard_changed" {
				t.Fatalf("unsafe drift: calls=%d result=%+v error=%v", calls, result, err)
			}
			for _, path := range []string{marker, plan.Worktree.Path} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("final refusal started checkout/helper", path, err)
				}
			}
			if branches := fixtureGit(t, p.SourceDir, "branch", "--list", plan.Worktree.Branch); branches != "" {
				t.Fatal("final refusal created branch", branches)
			}
			if _, err := os.Stat(filepath.Join(result.OperationPath, "create-result.json")); err != nil {
				t.Fatal("lost no-start lifecycle evidence", err)
			}
		})
	}
}
