package main

import (
	"bytes"
	"context"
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

	"yggdrasil/internal/handoff/start"
)

const handoffTestOperationID = "12345678-1234-4123-8123-123456789abc"

func handoffTestProfile(t *testing.T) (string, start.Profile) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := start.Profile{
		Contract: start.ProfileContract, Version: start.Version, ID: "cli-test", Revision: 1,
		SourceDir: filepath.Join(root, "source"), WorktreeParent: filepath.Join(root, "worktrees"),
		OperationRoot: filepath.Join(root, "operations"), LifecycleStateRoot: filepath.Join(root, "state"),
		LifecycleDataRoot: filepath.Join(root, "data"),
		Remote:            start.Remote{SSHHost: "declared-only.invalid", AddressFamily: "auto", Root: "/declared-remote"},
		Policy:            start.Policy{Paths: []string{"selected.txt"}, Excluded: []string{}},
	}
	filename := filepath.Join(root, "profile.json")
	handoffTestWriteProfile(t, filename, p)
	return filename, p
}

func handoffTestWriteProfile(t *testing.T, filename string, p start.Profile) {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func handoffTestDecode(t *testing.T, out *bytes.Buffer) handoffResponse {
	t.Helper()
	if out.Len() > start.MaxPreviewBytes {
		t.Fatal("response exceeds 1 MiB")
	}
	d := json.NewDecoder(out)
	d.DisallowUnknownFields()
	var response handoffResponse
	if err := d.Decode(&response); err != nil {
		t.Fatal(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatalf("expected one JSON response, got %v", err)
	}
	wantDisposition := "preview_only"
	if response.Error != nil {
		wantDisposition = "refused"
	}
	if response.Contract != "ygg.handoff.cli.v1" || response.Version != 1 || response.Disposition != wantDisposition || !strings.Contains(response.Warning, "does not create or send") {
		t.Fatalf("invalid envelope: %+v", response)
	}
	return response
}

func TestHandoffHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"--help"}, {"start", "--help"}} {
		var out, stderr bytes.Buffer
		code := runHandoffWithPreview(args, &out, &stderr, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
			t.Fatal("help called preview")
			return start.PreviewPlan{}, nil
		})
		response := handoffTestDecode(t, &out)
		if code != 0 || stderr.Len() != 0 || response.Help != handoffHelp+"\n"+handoffReadinessHelp || response.Plan != nil || response.Error != nil {
			t.Fatalf("help %v: code=%d response=%+v stderr=%s", args, code, response, &stderr)
		}
	}
}

func TestHandoffMainDispatchBeforePrivateStore(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "relative-invalid-private-root")
	var out, stderr bytes.Buffer
	if code := run([]string{"handoff", "help"}, &out, &stderr); code != 0 {
		t.Fatalf("handoff help entered private-store handling: %d %s", code, stderr.String())
	}
	response := handoffTestDecode(t, &out)
	if response.Help == "" || response.Plan != nil {
		t.Fatal("missing safe help")
	}
	for _, args := range [][]string{{"-C", ".", "handoff", "help"}, {"--data-root", "/not/read", "handoff", "help"}, {"--state-root", "/not/read", "handoff", "help"}} {
		out.Reset()
		stderr.Reset()
		if code := run(args, &out, &stderr); code != 2 {
			t.Fatalf("global redirect accepted: %d", code)
		}
		response := handoffTestDecode(t, &out)
		if response.Disposition != "refused" || response.Plan != nil || response.Error == nil || response.Error.Code != "usage" {
			t.Fatalf("global rejection not JSON-only/zero-plan: %+v", response)
		}
	}
}

func TestHandoffUsageRefusesBeforeProfileIO(t *testing.T) {
	for _, args := range [][]string{
		nil, {"unknown", "--profile", "/not-read"}, {"apply"}, {"help", "extra"},
		{"start"}, {"start", "--profile", "/not-read"}, {"start", "--branch", "topic"},
		{"start", "--profile", "/not-read", "--branch", "topic", "--apply=false"},
		{"start", "--profile", "/not-read", "--branch", "topic", "extra"},
		{"start", "--profile", "/not-read", "--branch", "topic", "--base="},
		{"start", "--profile", "/not-read", "--branch", "topic", "--operation-id="},
		{"start", "--profile", "/not-read", "--branch", "topic", "--operation-id", "not-a-uuid"},
		{"start", "--profile", "/not-read", "--branch", "bad branch"},
	} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			var out, stderr bytes.Buffer
			code := runHandoffWithPreview(args, &out, &stderr, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
				t.Fatal("invalid arguments reached preview")
				return start.PreviewPlan{}, nil
			})
			response := handoffTestDecode(t, &out)
			if code != 2 || response.Error == nil || response.Error.Code != "usage" || response.Plan != nil || stderr.Len() != 0 {
				t.Fatalf("code=%d response=%+v stderr=%s", code, response, &stderr)
			}
		})
	}
	for _, option := range []string{"--apply", "--ssh", "--options", "--env", "--catalog", "--command", "--platform", "--preview-fn", "--data-root", "--state-root", "-C"} {
		var out bytes.Buffer
		if code := runHandoff([]string{"start", "--profile", "/not-read", "--branch", "topic", option, "override"}, &out, io.Discard); code != 2 {
			t.Fatalf("override %s returned %d", option, code)
		}
	}
}

func TestHandoffExplicitProfileErrors(t *testing.T) {
	filename, _ := handoffTestProfile(t)
	for _, malformed := range []bool{false, true} {
		selected := filename + ".missing-secret"
		if malformed {
			selected = filename
			if err := os.WriteFile(filename, []byte(`{"secret":"never disclose"}`), 0600); err != nil {
				t.Fatal(err)
			}
		}
		var out, stderr bytes.Buffer
		code := runHandoffWithPreview([]string{"start", "--profile", selected, "--branch", "topic"}, &out, &stderr, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
			t.Fatal("invalid profile reached preview")
			return start.PreviewPlan{}, nil
		})
		if strings.Contains(out.String()+stderr.String(), selected) || strings.Contains(out.String(), "never disclose") {
			t.Fatal("profile error leaked private input")
		}
		response := handoffTestDecode(t, &out)
		if code != 1 || response.Error == nil || response.Error.Code != "profile" || response.Plan != nil {
			t.Fatalf("code=%d response=%+v", code, response)
		}
	}
}

func TestHandoffPreviewBindingAndNoWrites(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		filename, expected := handoffTestProfile(t)
		args := []string{"start", "--profile", filename, "--branch", "topic", "--json"}
		base := "HEAD"
		if explicit {
			base = "refs/heads/base"
			args = append(args, "--base", base, "--operation-id", handoffTestOperationID)
		}
		calls := 0
		var requested start.Args
		var out, stderr bytes.Buffer
		code := runHandoffWithPreview(args, &out, &stderr, func(ctx context.Context, p start.Profile, request start.Args) (start.PreviewPlan, error) {
			calls++
			requested = request
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 10*time.Second || ctx.Err() != nil {
				t.Fatal("missing bounded live context")
			}
			if !reflect.DeepEqual(p, expected) || request.Branch != "topic" || request.Base != base || !handoffOperationID.MatchString(request.OperationID) || explicit && request.OperationID != handoffTestOperationID {
				t.Fatalf("profile/request changed: %+v %+v", p, request)
			}
			digest, err := p.Digest()
			if err != nil {
				t.Fatal(err)
			}
			return start.PreviewPlan{Contract: start.PreviewContract, Version: start.Version, Disposition: "preview_only", ProfileDigest: digest, OperationID: request.OperationID}, nil
		})
		response := handoffTestDecode(t, &out)
		if code != 0 || calls != 1 || stderr.Len() != 0 || response.Error != nil || response.Plan == nil || response.Plan.OperationID != requested.OperationID {
			t.Fatalf("code=%d calls=%d response=%+v", code, calls, response)
		}
		entries, err := os.ReadDir(filepath.Dir(filename))
		if err != nil || len(entries) != 1 || entries[0].Name() != "profile.json" {
			t.Fatalf("preview created source/state metadata: %v %v", entries, err)
		}
	}
}

func TestHandoffStaleProfileRefused(t *testing.T) {
	for _, changeFile := range []bool{false, true} {
		filename, _ := handoffTestProfile(t)
		var out bytes.Buffer
		code := runHandoffWithPreview([]string{"start", "--profile", filename, "--branch", "topic"}, &out, io.Discard, func(_ context.Context, p start.Profile, _ start.Args) (start.PreviewPlan, error) {
			digest, err := p.Digest()
			if err != nil {
				t.Fatal(err)
			}
			if changeFile {
				p.Revision++
				handoffTestWriteProfile(t, filename, p)
			} else {
				digest = "wrong-profile-digest"
			}
			return start.PreviewPlan{ProfileDigest: digest, Source: start.SourceProof{SourceDir: "partial-secret-source"}}, nil
		})
		if strings.Contains(out.String(), "partial-secret-source") {
			t.Fatal("stale plan leaked")
		}
		response := handoffTestDecode(t, &out)
		if code != 1 || response.Error == nil || response.Error.Code != "stale" || response.Plan != nil {
			t.Fatalf("code=%d response=%+v", code, response)
		}
	}
}

func TestHandoffProfileRecheckUsesCanonicalDigest(t *testing.T) {
	filename, _ := handoffTestProfile(t)
	var out bytes.Buffer
	code := runHandoffWithPreview([]string{"start", "--profile", filename, "--branch", "topic"}, &out, io.Discard, func(_ context.Context, p start.Profile, _ start.Args) (start.PreviewPlan, error) {
		digest, err := p.Digest()
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		return start.PreviewPlan{ProfileDigest: digest}, nil
	})
	response := handoffTestDecode(t, &out)
	if code != 0 || response.Error != nil || response.Plan == nil {
		t.Fatalf("format-only profile edit refused: code=%d response=%+v", code, response)
	}
}

func TestHandoffProfileRejectsExecutableFields(t *testing.T) {
	for _, field := range []string{"apply", "ssh", "options", "env", "catalog", "command", "approved"} {
		filename, p := handoffTestProfile(t)
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data[:len(data)-1], []byte(fmt.Sprintf(",%q:true}", field))...)
		if err := os.WriteFile(filename, data, 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := runHandoffWithPreview([]string{"start", "--profile", filename, "--branch", "topic"}, &out, io.Discard, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
			t.Fatal("executable/authority profile field reached preview")
			return start.PreviewPlan{}, nil
		})
		response := handoffTestDecode(t, &out)
		if code != 1 || response.Error == nil || response.Error.Code != "profile" || response.Plan != nil {
			t.Fatalf("field %s: code=%d response=%+v", field, code, response)
		}
	}
}

func TestHandoffSanitizedFailures(t *testing.T) {
	filename, _ := handoffTestProfile(t)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{start.ErrDirty, "dirty"}, {start.ErrIndex, "index"}, {start.ErrSource, "source"},
		{start.ErrFilters, "filters"},
		{start.ErrProfile, "profile"}, {errors.Join(start.ErrProfile, start.ErrPolicy), "policy"},
		{start.ErrUnsupported, "unsupported"}, {start.ErrStale, "stale"},
		{errors.Join(start.ErrProfile, start.ErrBounds), "bounds"}, {start.ErrRequest, "request"},
		{start.ErrLifecycle, "lifecycle"}, {context.DeadlineExceeded, "timeout"}, {context.Canceled, "canceled"},
		{errors.New("native-secret"), "preview"},
	} {
		var out, stderr bytes.Buffer
		code := runHandoffWithPreview([]string{"start", "--profile", filename, "--branch", "topic"}, &out, &stderr, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
			return start.PreviewPlan{Source: start.SourceProof{SourceDir: "partial-secret-source"}}, fmt.Errorf("native-secret: %w", tc.err)
		})
		if strings.Contains(out.String()+stderr.String(), "secret") || strings.Contains(out.String(), filename) {
			t.Fatal("error leaked native details or partial plan")
		}
		response := handoffTestDecode(t, &out)
		if code != 1 || response.Error == nil || response.Error.Code != tc.code || response.Plan != nil {
			t.Fatalf("%s: code=%d response=%+v", tc.code, code, response)
		}
	}
}

func TestHandoffOutputBound(t *testing.T) {
	filename, _ := handoffTestProfile(t)
	var out bytes.Buffer
	code := runHandoffWithPreview([]string{"start", "--profile", filename, "--branch", "topic"}, &out, io.Discard, func(_ context.Context, p start.Profile, _ start.Args) (start.PreviewPlan, error) {
		digest, err := p.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return start.PreviewPlan{ProfileDigest: digest, Warnings: []string{strings.Repeat("x", start.MaxPreviewBytes)}}, nil
	})
	response := handoffTestDecode(t, &out)
	if code != 1 || response.Error == nil || response.Error.Code != "bounds" || response.Plan != nil {
		t.Fatalf("code=%d response=%+v", code, response)
	}
}

func TestHandoffDeclaredPolicyDoesNotAuthorizeProduction(t *testing.T) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		t.Skip("production execution is forbidden; native positive coverage uses only the fake callback")
	}
	filename, _ := handoffTestProfile(t)
	var out bytes.Buffer
	code := runHandoff([]string{"start", "--profile", filename, "--branch", "topic", "--operation-id", handoffTestOperationID}, &out, io.Discard)
	response := handoffTestDecode(t, &out)
	if code != 1 || response.Error == nil || response.Error.Code != "unsupported" || response.Plan != nil {
		t.Fatalf("declared policy bypassed platform gate: code=%d response=%+v", code, response)
	}
	entries, err := os.ReadDir(filepath.Dir(filename))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unsupported preview created metadata: %v %v", entries, err)
	}
}
