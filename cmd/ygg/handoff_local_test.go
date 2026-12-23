package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

func handoffLocalTestDecode(t *testing.T, out *bytes.Buffer) handoffResponse {
	t.Helper()
	if out.Len() == 0 || out.Len() > start.MaxPreviewBytes || !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
		t.Fatal("missing, unbounded or unterminated local JSON response")
	}
	d := json.NewDecoder(bytes.NewReader(out.Bytes()))
	d.DisallowUnknownFields()
	var response handoffResponse
	if err := d.Decode(&response); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatalf("expected exactly one JSON envelope: %v", err)
	}
	if response.Contract != "ygg.handoff.cli.v1" || response.Version != 1 || response.Plan != nil || (!strings.Contains(response.Warning, "No SSH") && response.Warning != handoffWarning) {
		t.Fatalf("invalid local envelope: %+v", response)
	}
	want := "refused"
	if response.Local != nil {
		want = response.Local.Disposition
	}
	if response.Disposition != want {
		t.Fatalf("local disposition lost: %+v", response)
	}
	return response
}

func handoffLocalTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func handoffLocalTestHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func handoffLocalTestFixture(t *testing.T) (string, start.Profile, string, start.PreviewPlan) {
	t.Helper()
	profileFile, p := handoffTestProfile(t)
	profileDigest, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	policyDigest, err := p.PolicyDigest()
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	commit := strings.Repeat("b", 40)
	params := worktree.CreateParams{BranchMode: "new", Branch: "feature/local-synthetic", Base: commit, Path: filepath.Join(p.WorktreeParent, "synthetic")}
	inner := worktree.Plan{
		Version: worktree.Version, Action: "create", OperationID: handoffTestOperationID,
		OriginalIntentDigest: hash, RepoID: "synthetic-repo", SourceDir: p.SourceDir,
		InventoryRevision: hash, Path: params.Path, BranchMode: params.BranchMode,
		Branch: params.Branch, BaseCommit: commit, ParentPath: p.WorktreeParent,
		ParentIdentity: "synthetic-parent", Warnings: []string{},
		Evidence: handoffLocalTestJSON(t, struct {
			Version        int                   `json:"version"`
			InternalDigest string                `json:"internal_digest"`
			Create         worktree.CreateParams `json:"create"`
		}{worktree.Version, hash, params}),
	}
	// The lifecycle digest hashes the JSON-encoded list of digest parts.
	inner.Digest = handoffLocalTestHash(handoffLocalTestJSON(t, []string{string(handoffLocalTestJSON(t, inner))}))
	decoded, err := worktree.DecodeSavedPlan(bytes.NewReader(handoffLocalTestJSON(t, inner)))
	if err != nil || !reflect.DeepEqual(decoded, inner) {
		t.Fatalf("invalid synthetic lifecycle plan: %v", err)
	}
	plan := start.PreviewPlan{
		Contract: start.PreviewContract, Version: start.Version, Disposition: "preview_only",
		OperationID: handoffTestOperationID, ProfileID: p.ID, ProfileRevision: p.Revision,
		ProfileDigest: profileDigest, PolicyDigest: policyDigest,
		Source: start.SourceProof{RepoID: inner.RepoID, SourceDir: p.SourceDir,
			CheckoutRef: "synthetic-checkout", InventoryRevision: hash, Head: commit, BaseCommit: commit, TreeDigest: hash},
		OperationRoot: p.OperationRoot, Remote: p.Remote, Worktree: inner,
		Files:    []start.DeclaredFile{{Path: p.Policy.Paths[0], GitMode: "100644", BlobOID: strings.Repeat("c", 40), Size: 0}},
		Warnings: []string{"Synthetic review only; no source repository exists."},
	}
	plan.Digest = handoffLocalTestHash(handoffLocalTestJSON(t, plan))
	data := handoffLocalTestJSON(t, plan)
	preview, err := start.DecodePreview(bytes.NewReader(data))
	if err != nil || !reflect.DeepEqual(preview, plan) {
		t.Fatalf("invalid synthetic Start preview: %v", err)
	}
	planFile := filepath.Join(filepath.Dir(profileFile), "reviewed-plan.json")
	if err := os.WriteFile(planFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	return profileFile, p, planFile, plan
}

func handoffLocalTestArgs(profileFile, planFile, digest string) []string {
	return []string{"start", "--profile", profileFile, "--plan-file", planFile, "--confirm-plan", digest, "--execute-local", "--quiescent", "--json"}
}

func TestHandoffLocalApprovalBeforeIO(t *testing.T) {
	// Missing paths distinguish parser admission from profile/plan IO failures.
	base := handoffLocalTestArgs("/not-read/private-profile", "/not-read/private-plan", strings.Repeat("a", 64))
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no-action", nil, "request"},
		{"wrong-action", []string{"apply"}, "request"},
		{"missing-local", append(append([]string{}, base[:7]...), "--quiescent"), "approval"},
		{"false-local", append(append([]string{}, base...), "--execute-local=false"), "approval"},
		{"missing-quiescence", append([]string{}, base[:8]...), "approval"},
		{"false-quiescence", append(append([]string{}, base...), "--quiescent=false"), "approval"},
		{"missing-profile", handoffLocalTestArgs("", "/not-read/private-plan", strings.Repeat("a", 64)), "approval"},
		{"missing-plan", handoffLocalTestArgs("/not-read/private-profile", "", strings.Repeat("a", 64)), "approval"},
		{"missing-confirmation", handoffLocalTestArgs("/not-read/private-profile", "/not-read/private-plan", ""), "approval"},
		{"short-confirmation", handoffLocalTestArgs("/not-read/private-profile", "/not-read/private-plan", "abc"), "approval"},
		{"nonhex-confirmation", handoffLocalTestArgs("/not-read/private-profile", "/not-read/private-plan", strings.Repeat("z", 64)), "approval"},
		{"positional", append(append([]string{}, base...), "extra"), "approval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			code := runHandoffLocal(tc.args, &out, &stderr, func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
				t.Fatal("unapproved arguments reached local callback")
				return start.LocalResult{}, nil
			})
			response := handoffLocalTestDecode(t, &out)
			if code != 2 || stderr.Len() != 0 || response.Local != nil || response.Error == nil || response.Error.Code != tc.want {
				t.Fatalf("code=%d response=%+v stderr=%s", code, response, &stderr)
			}
			if strings.Contains(out.String(), "/not-read") {
				t.Fatal("private input leaked")
			}
		})
	}
}

func TestHandoffLocalSavedReviewAdmission(t *testing.T) {
	for _, kind := range []string{"confirmation", "profile-binding", "writable", "symlink", "hardlink", "directory", "incomplete", "digest", "trailing-json", "nested-plan"} {
		t.Run(kind, func(t *testing.T) {
			profileFile, p, planFile, plan := handoffLocalTestFixture(t)
			confirm, want := plan.Digest, "request"
			data := handoffLocalTestJSON(t, plan)
			switch kind {
			case "confirmation":
				confirm, want = strings.Repeat("f", 64), "approval"
			case "profile-binding":
				p.Revision++
				handoffTestWriteProfile(t, profileFile, p)
				want = "stale"
			case "writable":
				if err := os.Chmod(planFile, 0620); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				link := planFile + ".link"
				if err := os.Symlink(planFile, link); err != nil {
					t.Fatal(err)
				}
				planFile = link
			case "hardlink":
				if err := os.Link(planFile, planFile+".link"); err != nil {
					t.Fatal(err)
				}
			case "directory":
				planFile = filepath.Dir(planFile)
			case "incomplete":
				data = bytes.Replace(data, []byte(`,"committed_size":0`), nil, 1)
			case "digest":
				data = bytes.ReplaceAll(data, []byte(plan.Digest), []byte(strings.Repeat("f", 64)))
				want = "stale"
			case "trailing-json":
				data = append(data, []byte(` {}`)...)
			case "nested-plan":
				plan.Worktree.Action = "remove"
				plan.Digest = ""
				plan.Digest = handoffLocalTestHash(handoffLocalTestJSON(t, plan))
				confirm = plan.Digest
				data = handoffLocalTestJSON(t, plan)
			}
			if kind == "incomplete" || kind == "digest" || kind == "trailing-json" || kind == "nested-plan" {
				if err := os.WriteFile(planFile, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			code := runHandoffLocal(handoffLocalTestArgs(profileFile, planFile, confirm), &out, &stderr, func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
				t.Fatal("invalid saved review reached local callback")
				return start.LocalResult{}, nil
			})
			response := handoffLocalTestDecode(t, &out)
			if code != 1 || stderr.Len() != 0 || response.Local != nil || response.Error == nil || response.Error.Code != want {
				t.Fatalf("code=%d response=%+v stderr=%s", code, response, &stderr)
			}
		})
	}
}

func TestHandoffLocalCallbackBinding(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		t.Run(fmt.Sprintf("envelope=%t", wrapped), func(t *testing.T) {
			profileFile, expected, planFile, reviewed := handoffLocalTestFixture(t)
			if wrapped {
				data := handoffLocalTestJSON(t, handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "preview_only", Warning: handoffWarning, Plan: &reviewed})
				if err := os.WriteFile(planFile, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			var callbackContext context.Context
			result := start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: reviewed.OperationID, WorktreePath: reviewed.Worktree.Path, Git: "succeeded", Payload: "succeeded"}
			var out, stderr bytes.Buffer
			code := runHandoffLocal(handoffLocalTestArgs(profileFile, planFile, reviewed.Digest), &out, &stderr, func(ctx context.Context, p start.Profile, plan start.PreviewPlan, approval start.LocalApproval) (start.LocalResult, error) {
				calls++
				callbackContext = ctx
				deadline, ok := ctx.Deadline()
				if !ok || ctx.Err() != nil || time.Until(deadline) <= 0 || time.Until(deadline) > 15*time.Minute {
					t.Fatal("local callback lacks bounded live context")
				}
				want := start.LocalApproval{Confirmed: true, Quiescent: true, PlanDigest: reviewed.Digest, ProfileDigest: reviewed.ProfileDigest, PolicyDigest: reviewed.PolicyDigest}
				if !reflect.DeepEqual(p, expected) || !reflect.DeepEqual(plan, reviewed) || approval != want {
					t.Fatal("reviewed profile, complete plan or approval binding changed")
				}
				return result, nil
			})
			response := handoffLocalTestDecode(t, &out)
			if code != 0 || calls != 1 || stderr.Len() != 0 || response.Error != nil || !reflect.DeepEqual(response.Local, &result) {
				t.Fatalf("code=%d calls=%d response=%+v", code, calls, response)
			}
			if callbackContext.Err() != context.Canceled {
				t.Fatal("callback context not canceled after return")
			}
			entries, err := os.ReadDir(filepath.Dir(profileFile))
			if err != nil || len(entries) != 2 {
				t.Fatalf("parser created source/state/payload artifacts: %v %v", entries, err)
			}
		})
	}
}

func TestHandoffLocalRetainsSanitizedOutcomes(t *testing.T) {
	profileFile, _, planFile, plan := handoffLocalTestFixture(t)
	for _, tc := range []struct {
		disposition string
		err         error
		want        string
	}{
		{"partial", start.ErrLocalUnknown, "unknown"},
		{"unknown", start.ErrLocalUnknown, "unknown"},
		{"existing_operation", start.ErrOperation, "existing_operation"},
		{"partial", errors.New("native-secret"), "local_start"},
		{"partial", payload.ErrPublication, "publication_unknown"},
		{"partial", payload.ErrIO, "payload"},
		{"unknown", nil, "unknown"},
	} {
		t.Run(tc.disposition+"/"+tc.want, func(t *testing.T) {
			result := start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: tc.disposition,
				OperationID: plan.OperationID, OperationPath: filepath.Join(filepath.Dir(planFile), "retained-operation"),
				WorktreePath: plan.Worktree.Path, Git: "succeeded", Payload: "unknown",
				LifecycleDisposition: "succeeded", LifecycleHistorical: true}
			calls := 0
			var out, stderr bytes.Buffer
			code := runHandoffLocal(handoffLocalTestArgs(profileFile, planFile, plan.Digest), &out, &stderr, func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
				calls++
				if tc.err == nil {
					return result, nil
				}
				return result, fmt.Errorf("native-secret /private/native-detail: %w", tc.err)
			})
			response := handoffLocalTestDecode(t, &out)
			if code != 1 || calls != 1 || stderr.Len() != 0 || response.Error == nil || response.Error.Code != tc.want || !reflect.DeepEqual(response.Local, &result) {
				t.Fatalf("code=%d calls=%d response=%+v", code, calls, response)
			}
			if strings.Contains(out.String()+stderr.String(), "native-secret") || strings.Contains(out.String(), "/private/native-detail") {
				t.Fatal("native backend error details leaked")
			}
		})
	}
}

func TestHandoffLocalRejectsOverrides(t *testing.T) {
	for _, option := range []string{"--command", "--ssh", "--ssh-host", "--options", "--env", "--catalog", "--platform", "--execute-fn", "--preview-fn", "--data-root", "--state-root", "-C", "--apply"} {
		t.Run(option, func(t *testing.T) {
			args := append(handoffLocalTestArgs("/not-read/profile", "/not-read/plan", strings.Repeat("a", 64)), option, "override")
			var out, stderr bytes.Buffer
			code := runHandoffLocal(args, &out, &stderr, func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
				t.Fatal("override reached local callback")
				return start.LocalResult{}, nil
			})
			response := handoffLocalTestDecode(t, &out)
			if code != 2 || stderr.Len() != 0 || response.Error == nil || response.Error.Code != "approval" || response.Local != nil {
				t.Fatalf("code=%d response=%+v", code, response)
			}
		})
	}
	for _, prefix := range [][]string{{"-C", "."}, {"--data-root", "/not-read"}, {"--state-root", "/not-read"}} {
		var out, stderr bytes.Buffer
		args := append(append([]string{}, prefix...), "handoff")
		args = append(args, handoffLocalTestArgs("/not-read/profile", "/not-read/plan", strings.Repeat("a", 64))...)
		code := run(args, &out, &stderr)
		response := handoffLocalTestDecode(t, &out)
		if code != 2 || stderr.Len() != 0 || response.Error == nil || response.Error.Code != "usage" || response.Local != nil {
			t.Fatalf("global override accepted: code=%d response=%+v", code, response)
		}
	}
}

func TestHandoffLocalUnsupportedDispatch(t *testing.T) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		t.Skip("never invoke the production local executor on its supported platform")
	}
	profileFile, _, planFile, plan := handoffLocalTestFixture(t)
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	for _, localFlag := range []string{"--execute-local", "--execute-local=true"} {
		args := handoffLocalTestArgs(profileFile, planFile, plan.Digest)
		args[7] = localFlag
		var out, stderr bytes.Buffer
		code := run(append([]string{"handoff"}, args...), &out, &stderr)
		response := handoffLocalTestDecode(t, &out)
		if code != 1 || stderr.Len() != 0 || response.Error == nil || response.Error.Code != "unsupported" || response.Local != nil {
			t.Fatalf("platform/dispatch gate bypassed: code=%d response=%+v", code, response)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(profileFile))
	if err != nil || len(entries) != 2 {
		t.Fatalf("unsupported dispatch created artifacts: %v %v", entries, err)
	}
}

func TestHandoffLocalOutputBoundDoesNotClaimReady(t *testing.T) {
	profileFile, _, planFile, plan := handoffLocalTestFixture(t)
	var out bytes.Buffer
	code := runHandoffLocal(handoffLocalTestArgs(profileFile, planFile, plan.Digest), &out, io.Discard,
		func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
			return start.LocalResult{OperationID: plan.OperationID, Disposition: "local_ready", OperationPath: strings.Repeat("x", start.MaxPreviewBytes)}, nil
		})
	var response handoffResponse
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if code != 1 || out.Len() > start.MaxPreviewBytes || response.Disposition != "unknown" || response.Local != nil || response.Error == nil || response.Error.Code != "bounds" {
		t.Fatalf("oversized acknowledgement became success/refusal: %d %+v", code, response)
	}
}
