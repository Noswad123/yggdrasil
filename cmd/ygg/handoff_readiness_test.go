package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/start"
)

func readinessTestResult(plan start.PreviewPlan) start.ReadinessResult {
	return start.ReadinessResult{Contract: "ygg.handoff.start-readiness.v1", Disposition: "local_checks_passed", OperationID: plan.OperationID, PlanDigest: plan.Digest, LocalChecks: "sample", RemoteSend: "qualification_blocked", SourceApply: "qualification_blocked"}
}

func readinessTestDecode(t *testing.T, out *bytes.Buffer) handoffReadinessResponse {
	t.Helper()
	var response handoffReadinessResponse
	d := json.NewDecoder(bytes.NewReader(out.Bytes()))
	d.DisallowUnknownFields()
	if err := d.Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Contract != "ygg.handoff.start-readiness-cli.v1" {
		t.Fatal(response)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatal("extra output", err)
	}
	return response
}

func TestHandoffReadinessParserAndDistinctContract(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		profile, p, file, plan := handoffLocalTestFixture(t)
		if wrapped {
			data := handoffLocalTestJSON(t, handoffResponse{Contract: "ygg.handoff.cli.v1", Version: 1, Disposition: "preview_only", Warning: handoffWarning, Plan: &plan})
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"start", "--check-readiness", "--profile", profile, "--machine", p.Remote.SSHHost, "--plan-file", file, "--json"}
		var out, stderr bytes.Buffer
		calls := 0
		code := runHandoffReadiness(args, &out, &stderr, func(ctx context.Context, got start.Profile, saved start.PreviewPlan) (start.ReadinessResult, error) {
			calls++
			if _, ok := ctx.Deadline(); !ok || saved.Digest != plan.Digest {
				t.Fatal("unbounded or wrong input")
			}
			return readinessTestResult(saved), nil
		})
		response := readinessTestDecode(t, &out)
		if code != 0 || calls != 1 || response.Result == nil || response.Error != nil {
			t.Fatalf("%d %+v", code, response)
		}
		if _, err := start.DecodePreview(bytes.NewReader(out.Bytes())); err == nil {
			t.Fatal("readiness promoted to saved preview")
		}
	}
}

func TestHandoffReadinessRejectsMixedArgumentsBeforeIO(t *testing.T) {
	for _, extra := range [][]string{{"--execute-local"}, {"--interactive"}, {"--confirm-plan", strings.Repeat("a", 64)}, {"--quiescent"}, {"--branch", "new"}, {"--base", "HEAD"}, {"--operation-id", handoffTestOperationID}, {"--check-readiness=false"}, {"operand"}} {
		args := append([]string{"start", "--check-readiness", "--profile", "/not-read", "--machine", "fixture", "--plan-file", "/not-read"}, extra...)
		var out, stderr bytes.Buffer
		code := runHandoffReadiness(args, &out, &stderr, func(context.Context, start.Profile, start.PreviewPlan) (start.ReadinessResult, error) {
			t.Fatal("mixed flags reached API")
			return start.ReadinessResult{}, nil
		})
		response := readinessTestDecode(t, &out)
		if code != 2 || response.Result != nil || response.Error == nil || response.Error.Code != "usage" {
			t.Fatalf("%v: %d %+v", extra, code, response)
		}
	}
	for _, args := range [][]string{{"start", "--profile", "--check-readiness"}, {"start", "--plan-file=--check-readiness"}, {"start", "--", "--check-readiness"}} {
		if handoffReadinessSelected(args) {
			t.Fatal("operand selected readiness", args)
		}
	}
	if !handoffReadinessSelected([]string{"start", "--interactive", "--check-readiness"}) {
		t.Fatal("mixed flags escaped readiness parser")
	}
}

func TestHandoffReadinessFailureDropsResultAndBounds(t *testing.T) {
	for _, kind := range []string{"failure", "bounds", "drift", "short"} {
		t.Run(kind, func(t *testing.T) {
			profile, p, file, _ := handoffLocalTestFixture(t)
			args := []string{"start", "--check-readiness", "--profile", profile, "--machine", p.Remote.SSHHost, "--plan-file", file}
			var out, stderr bytes.Buffer
			var writer io.Writer = &out
			if kind == "short" {
				writer = readinessShortWriter{}
			}
			code := runHandoffReadiness(args, writer, &stderr, func(_ context.Context, _ start.Profile, plan start.PreviewPlan) (start.ReadinessResult, error) {
				result := readinessTestResult(plan)
				switch kind {
				case "failure":
					return result, errors.Join(start.ErrOperation, start.ErrHelpers)
				case "bounds":
					result.Warnings = []string{strings.Repeat("x", start.MaxPreviewBytes)}
				case "drift":
					p.Revision++
					handoffTestWriteProfile(t, profile, p)
				}
				return result, nil
			})
			if code != 1 {
				t.Fatal("failure succeeded", code)
			}
			if kind == "short" {
				if stderr.Len() == 0 {
					t.Fatal("missing output error")
				}
				return
			}
			response := readinessTestDecode(t, &out)
			if response.Result != nil || response.Error == nil {
				t.Fatal("partial readiness", response)
			}
			if kind == "failure" && response.Error.Code != "helpers" {
				t.Fatal("category priority changed")
			}
		})
	}
}

type readinessShortWriter struct{}

func (readinessShortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestReadinessPlanFileSafety(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "writable", "directory", "bounds", "readiness-result"} {
		t.Run(kind, func(t *testing.T) {
			_, _, file, plan := handoffLocalTestFixture(t)
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(file, file+".link")
				file += ".link"
			case "hardlink":
				err = os.Link(file, file+".link")
			case "writable":
				err = os.Chmod(file, 0622)
			case "directory":
				file = filepath.Dir(file)
			case "bounds":
				err = os.WriteFile(file, []byte(strings.Repeat("x", start.MaxPreviewBytes+1)), 0600)
			case "readiness-result":
				err = os.WriteFile(file, handoffLocalTestJSON(t, readinessTestResult(plan)), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readHandoffReadinessPlan(file); err == nil {
				t.Fatal("unsafe plan accepted", kind)
			}
		})
	}
}
