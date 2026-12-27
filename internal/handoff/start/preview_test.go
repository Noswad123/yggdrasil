package start

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fixtureOperation = "12345678-1234-4234-8234-123456789abc"

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false",
		"-c", "user.name=synthetic-fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	command.Dir = dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("synthetic Git %s: %v %s", args[0], err, output)
	}
	return strings.TrimSpace(string(output))
}

func startFixture(t *testing.T, python bool) Profile {
	t.Helper()
	// Native admission intentionally sees native config. Keep fixture observation
	// isolated from the developer's real global settings and user attributes.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(base, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "worktrees"), 0700); err != nil {
		t.Fatal(err)
	}
	path := "src/main.ts"
	content := "export const fixture = true;\n"
	if python {
		path = "package/main.py"
		content = "def fixture():\n    return True\n"
	}
	full := filepath.Join(source, path)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, source, "init", "-b", "main")
	fixtureGit(t, source, "add", "--", path)
	fixtureGit(t, source, "commit", "-m", "owned synthetic baseline")
	p := Profile{Contract: ProfileContract, Version: Version, ID: "synthetic-project", Revision: 1,
		SourceDir: source, WorktreeParent: filepath.Join(base, "worktrees"), OperationRoot: filepath.Join(base, "payloads"),
		LifecycleStateRoot: filepath.Join(base, "lifecycle"), LifecycleDataRoot: filepath.Join(base, "private-data"),
		Remote: Remote{SSHHost: "builder.example", AddressFamily: "ipv4", Root: "/approved/remote/source"},
		Policy: Policy{Paths: []string{path}, Excluded: []string{"node_modules", "private"}}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	return p
}

func requirePreviewFailure(t *testing.T, p Profile, err error, plan PreviewPlan, want error) {
	t.Helper()
	if !reflect.DeepEqual(plan, PreviewPlan{}) || !errors.Is(err, want) {
		t.Fatalf("plan=%+v error=%v want zero/%v", plan, err, want)
	}
}

func TestStartPreviewTwoSyntheticLayouts(t *testing.T) {
	for _, python := range []bool{false, true} {
		t.Run(map[bool]string{false: "typescript", true: "python"}[python], func(t *testing.T) {
			p := startFixture(t, python)
			before, _ := json.Marshal(p)
			index, err := os.ReadFile(filepath.Join(p.SourceDir, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			args := Args{fixtureOperation, "feature/synthetic-handoff", "HEAD"}
			plan, err := preview(context.Background(), p, args)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Contract != PreviewContractV2 || plan.Version != PreviewVersionV2 || plan.RootCreation == nil || plan.RootCreation.Disposition != "will_create" || plan.Disposition != "preview_only" || plan.Worktree.Path != filepath.Join(p.WorktreeParent, "handoff-"+fixtureOperation) || plan.Worktree.BranchMode != "new" || plan.Worktree.BaseCommit != fixtureGit(t, p.SourceDir, "rev-parse", "HEAD") {
				t.Fatalf("preview mismatch: %+v", plan)
			}
			if plan.Source.RepoID != plan.Worktree.RepoID || plan.Source.CheckoutRef == "" || plan.Source.Head != plan.Source.BaseCommit || plan.ProfileDigest == "" || plan.PolicyDigest == "" || len(plan.Digest) != 64 || len(plan.Files) != 1 || plan.Files[0].Path != p.Policy.Paths[0] || !objectID.MatchString(plan.Files[0].BlobOID) || plan.Files[0].GitMode != "100644" || len(plan.Worktree.Evidence) == 0 {
				t.Fatalf("unbound preview: %+v", plan)
			}
			after, _ := json.Marshal(p)
			if string(before) != string(after) {
				t.Fatal("profile mutated")
			}
			current, err := os.ReadFile(filepath.Join(p.SourceDir, ".git", "index"))
			if err != nil || sha256.Sum256(index) != sha256.Sum256(current) {
				t.Fatal("preview changed index bytes")
			}
			for _, path := range []string{p.OperationRoot, p.LifecycleStateRoot, p.LifecycleDataRoot, plan.Worktree.Path} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("preview wrote operational/target path: %s %v", path, err)
				}
			}
			listing := fixtureGit(t, p.SourceDir, "worktree", "list", "--porcelain")
			if strings.Count(listing, "worktree ") != 1 {
				t.Fatal("preview created a checkout")
			}
			p.Policy.Paths[0] = "different.py"
			if plan.Files[0].Path == "different.py" {
				t.Fatal("plan retained caller slice")
			}
		})
	}
}

func TestStartRefusesDirtySourceWithoutWrites(t *testing.T) {
	for _, kind := range []string{"tracked", "untracked", "staged", "deleted"} {
		t.Run(kind, func(t *testing.T) {
			p := startFixture(t, false)
			file := filepath.Join(p.SourceDir, p.Policy.Paths[0])
			switch kind {
			case "deleted":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			case "untracked":
				if err := os.WriteFile(filepath.Join(p.SourceDir, "new-source.ts"), []byte("untracked"), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(file, []byte("modified"), 0600); err != nil {
					t.Fatal(err)
				}
				if kind == "staged" {
					fixtureGit(t, p.SourceDir, "add", "--", p.Policy.Paths[0])
				}
			}
			plan, err := preview(context.Background(), p, Args{fixtureOperation, "feature/dirty", "HEAD"})
			requirePreviewFailure(t, p, err, plan, ErrDirty)
		})
	}
}

func TestStartRefusesUnsafeSelectionAndIndex(t *testing.T) {
	for _, kind := range []string{"assume-unchanged", "skip-worktree", "grafts", "replace-ref", "missing-policy-path", "symlink", "branch-exists"} {
		t.Run(kind, func(t *testing.T) {
			p := startFixture(t, false)
			file := filepath.Join(p.SourceDir, p.Policy.Paths[0])
			branch := "feature/safe"
			switch kind {
			case "assume-unchanged":
				fixtureGit(t, p.SourceDir, "update-index", "--assume-unchanged", "--", p.Policy.Paths[0])
			case "skip-worktree":
				fixtureGit(t, p.SourceDir, "update-index", "--skip-worktree", "--", p.Policy.Paths[0])
			case "grafts":
				if err := os.WriteFile(filepath.Join(p.SourceDir, ".git", "info", "grafts"), []byte("synthetic unsupported history\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "replace-ref":
				old := fixtureGit(t, p.SourceDir, "rev-parse", "HEAD")
				fixtureGit(t, p.SourceDir, "commit", "--allow-empty", "-m", "second fixture")
				head := fixtureGit(t, p.SourceDir, "rev-parse", "HEAD")
				fixtureGit(t, p.SourceDir, "update-ref", "refs/replace/"+head, old)
			case "missing-policy-path":
				p.Policy.Paths = []string{"missing.ts"}
			case "symlink":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("other.ts", file); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, p.SourceDir, "add", "--", p.Policy.Paths[0])
				fixtureGit(t, p.SourceDir, "commit", "-m", "owned symbolic fixture")
			case "branch-exists":
				branch = "main"
			}
			plan, err := preview(context.Background(), p, Args{fixtureOperation, branch, "HEAD"})
			if err == nil || !reflect.DeepEqual(plan, PreviewPlan{}) {
				t.Fatalf("unsafe source accepted: %+v %v", plan, err)
			}
			if kind == "assume-unchanged" || kind == "skip-worktree" || kind == "grafts" || kind == "replace-ref" {
				if !errors.Is(err, ErrIndex) {
					t.Fatalf("wrong index refusal: %v", err)
				}
			}
		})
	}
}

func TestStartDetectsSourceDrift(t *testing.T) {
	for _, kind := range []string{"dirty", "head", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			p := startFixture(t, false)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			plan, err := previewWithCheckpoint(ctx, p, Args{fixtureOperation, "feature/drift", "HEAD"}, func() {
				switch kind {
				case "dirty":
					if err := os.WriteFile(filepath.Join(p.SourceDir, p.Policy.Paths[0]), []byte("later"), 0600); err != nil {
						t.Fatal(err)
					}
				case "head":
					fixtureGit(t, p.SourceDir, "commit", "--allow-empty", "-m", "new source head")
				case "canceled":
					cancel()
				}
			})
			if err == nil || !reflect.DeepEqual(plan, PreviewPlan{}) {
				t.Fatalf("drift not refused: %+v %v", plan, err)
			}
		})
	}
}

func TestStartPublicPlatformAndPureRequestGuards(t *testing.T) {
	p := startFixture(t, false)
	args := Args{fixtureOperation, "feature/platform", "HEAD"}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		plan, err := Preview(context.Background(), p, args)
		requirePreviewFailure(t, p, err, plan, ErrUnsupported)
	}
	plan, err := Preview(nil, p, args)
	requirePreviewFailure(t, p, err, plan, ErrRequest)
	args.OperationID = "not-an-operation"
	plan, err = preview(context.Background(), p, args)
	requirePreviewFailure(t, p, err, plan, ErrRequest)
	p = startFixture(t, true)
	p.OperationRoot = strings.ToUpper(p.SourceDir) + "/private-output"
	if err := p.Validate(); err == nil {
		t.Fatal("case-equivalent local roots conceal overlap")
	}
}

func TestStartFilterPreflightNeverExecutesPrograms(t *testing.T) {
	for _, kind := range []string{"clean", "process", "clean-dirty", "attribute-only", "cached-attribute", "external-attributes", "unselected-attribute"} {
		t.Run(kind, func(t *testing.T) {
			p := startFixture(t, false)
			marker := filepath.Join(filepath.Dir(p.SourceDir), "filter-executed")
			program := filepath.Join(filepath.Dir(p.SourceDir), "owned-filter.sh")
			// Intentionally harmless owned fixture if mistakenly invoked. Do not run
			// it to prove reachability; the required assertion is zero executions.
			text := "#!/bin/sh\nprintf filter-ran > '" + marker + "'\ncat\n"
			if err := os.WriteFile(program, []byte(text), 0700); err != nil {
				t.Fatal(err)
			}
			attributes := p.Policy.Paths[0] + " filter=owned\n"
			if kind == "unselected-attribute" {
				attributes = "unselected.bin filter=owned\n"
				if err := os.WriteFile(filepath.Join(p.SourceDir, "unselected.bin"), []byte("owned unselected fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, p.SourceDir, "add", "--", "unselected.bin")
			}
			if err := os.WriteFile(filepath.Join(p.SourceDir, ".gitattributes"), []byte(attributes), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, p.SourceDir, "add", "--", ".gitattributes")
			fixtureGit(t, p.SourceDir, "commit", "-m", "owned attribute declaration")
			switch kind {
			case "clean", "clean-dirty":
				fixtureGit(t, p.SourceDir, "config", "--local", "filter.owned.clean", "/bin/sh '"+program+"'")
			case "process":
				fixtureGit(t, p.SourceDir, "config", "--local", "filter.owned.process", "/bin/sh '"+program+"'")
			case "cached-attribute":
				if err := os.WriteFile(filepath.Join(p.SourceDir, ".gitattributes"), []byte("# working declaration removed\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "external-attributes":
				fixtureGit(t, p.SourceDir, "config", "--local", "core.attributesFile", filepath.Join(filepath.Dir(p.SourceDir), "outside-attributes"))
			}
			file := filepath.Join(p.SourceDir, p.Policy.Paths[0])
			future := time.Now().Add(10 * time.Second)
			if err := os.Chtimes(file, future, future); err != nil {
				t.Fatal(err)
			}
			if kind == "clean-dirty" {
				if err := os.WriteFile(file, []byte("modified fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := preview(context.Background(), p, Args{fixtureOperation, "feature/filter-refusal", "HEAD"})
			want := ErrFilters
			if kind == "external-attributes" {
				want = ErrHelpers
			}
			requirePreviewFailure(t, p, err, plan, want)
			if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("filter program ran during refusal: %v", err)
			}
		})
	}
}

func TestStartRefusesGitlinksBeforeNestedStatus(t *testing.T) {
	p := startFixture(t, false)
	head := fixtureGit(t, p.SourceDir, "rev-parse", "HEAD")
	fixtureGit(t, p.SourceDir, "update-index", "--add", "--cacheinfo", "160000,"+head+",nested-module")
	plan, err := preview(context.Background(), p, Args{fixtureOperation, "feature/gitlink-refusal", "HEAD"})
	requirePreviewFailure(t, p, err, plan, ErrIndex)
}
