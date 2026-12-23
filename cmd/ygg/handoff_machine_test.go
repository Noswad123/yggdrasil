package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/start"
)

func handoffSelectionProfile(p start.Profile) start.SelectionProfile {
	return start.SelectionProfile{
		Contract: start.SelectionProfileContract, Version: start.SelectionProfileVersion,
		ID: p.ID, Revision: p.Revision, SourceDir: p.SourceDir,
		WorktreeParent: p.WorktreeParent, OperationRoot: p.OperationRoot,
		LifecycleStateRoot: p.LifecycleStateRoot, LifecycleDataRoot: p.LifecycleDataRoot,
		Policy: p.Policy, Destinations: []start.Remote{
			p.Remote,
			{SSHHost: "second.invalid", AddressFamily: "ipv6", Root: "/second-workspaces"},
		},
	}
}

func handoffWriteSelection(t *testing.T, filename string, p start.SelectionProfile) {
	t.Helper()
	if err := os.WriteFile(filename, handoffLocalTestJSON(t, p), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffMachinePreviewBinding(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		filename, original := handoffTestProfile(t)
		selected := handoffSelectionProfile(original)
		if !legacy {
			handoffWriteSelection(t, filename, selected)
		}
		for _, remote := range selected.Destinations {
			expected := original
			expected.Remote = remote
			calls := 0
			var out bytes.Buffer
			code := runHandoffWithPreview([]string{"start", "--profile", filename, "--machine=" + remote.SSHHost, "--branch", "topic"}, &out, io.Discard,
				func(_ context.Context, p start.Profile, _ start.Args) (start.PreviewPlan, error) {
					calls++
					if !reflect.DeepEqual(p, expected) {
						t.Fatal("selector did not resolve the exact profile")
					}
					digest, err := p.Digest()
					if err != nil {
						t.Fatal(err)
					}
					return start.PreviewPlan{ProfileDigest: digest, Remote: p.Remote}, nil
				})
			response := handoffTestDecode(t, &out)
			if legacy && remote != original.Remote {
				if code != 1 || calls != 0 || response.Error == nil || response.Error.Code != "machine" || response.Plan != nil {
					t.Fatal("legacy selector redirected the profile")
				}
			} else if code != 0 || calls != 1 || response.Error != nil || response.Plan == nil || response.Plan.Remote != remote {
				t.Fatalf("selected machine lost: code=%d response=%+v", code, response)
			}
		}
		entries, err := os.ReadDir(filepath.Dir(filename))
		if err != nil || len(entries) != 1 {
			t.Fatal("machine selection created filesystem state", err)
		}
	}
}

func TestHandoffMachineSelectionRefused(t *testing.T) {
	filename, original := handoffTestProfile(t)
	handoffWriteSelection(t, filename, handoffSelectionProfile(original))
	for _, suffix := range [][]string{nil, {"--machine=unknown.invalid"}, {"--machine=" + strings.ToUpper(original.Remote.SSHHost)}} {
		var out bytes.Buffer
		args := append([]string{"start", "--profile", filename, "--branch", "topic"}, suffix...)
		code := runHandoffWithPreview(args, &out, io.Discard, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
			t.Fatal("invalid selection reached planner")
			return start.PreviewPlan{}, nil
		})
		response := handoffTestDecode(t, &out)
		if code != 1 || response.Error == nil || response.Error.Code != "machine" || response.Plan != nil || strings.Contains(response.Error.Message, original.Remote.SSHHost) {
			t.Fatalf("selection refusal: code=%d response=%+v", code, response)
		}
	}
}

func TestHandoffMachineSyntaxBeforeIO(t *testing.T) {
	for _, suffix := range [][]string{
		{"--machine="}, {"--machine", "user@host"}, {"--machine", "-oProxyCommand=private"},
		{"--machine", "host command"}, {"--machine", strings.Repeat("a", 129)},
		{"--machine=a", "--machine=b"}, {"--machine", "a", "-machine=a"},
		{"-machine=a", "--machine", "a"},
	} {
		for _, local := range []bool{false, true} {
			var out bytes.Buffer
			if local {
				args := append(handoffLocalTestArgs("/not-read/profile", "/not-read/plan", strings.Repeat("a", 64)), suffix...)
				code := runHandoffLocal(args, &out, io.Discard, func(context.Context, start.Profile, start.PreviewPlan, start.LocalApproval) (start.LocalResult, error) {
					t.Fatal("bad selector reached executor")
					return start.LocalResult{}, nil
				})
				r := handoffLocalTestDecode(t, &out)
				if code != 2 || r.Error == nil || r.Error.Code != "approval" {
					t.Fatalf("invalid local selector read profile: code=%d response=%+v", code, r)
				}
			} else {
				args := append([]string{"start", "--profile", "/not-read/profile", "--branch", "topic"}, suffix...)
				code := runHandoffWithPreview(args, &out, io.Discard, func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
					t.Fatal("bad selector reached planner")
					return start.PreviewPlan{}, nil
				})
				r := handoffTestDecode(t, &out)
				if code != 2 || r.Error == nil || r.Error.Code != "usage" {
					t.Fatalf("invalid selector read profile: code=%d response=%+v", code, r)
				}
			}
		}
	}
}

func TestHandoffMachinePreviewRecheck(t *testing.T) {
	for _, change := range []string{"selected-root", "selected-family", "removed-selected", "revision", "unselected", "invalid-unselected", "reordered"} {
		t.Run(change, func(t *testing.T) {
			filename, original := handoffTestProfile(t)
			selected := handoffSelectionProfile(original)
			handoffWriteSelection(t, filename, selected)
			var out bytes.Buffer
			code := runHandoffWithPreview([]string{"start", "--profile", filename, "--machine", original.Remote.SSHHost, "--branch", "topic"}, &out, io.Discard,
				func(_ context.Context, p start.Profile, _ start.Args) (start.PreviewPlan, error) {
					digest, err := p.Digest()
					if err != nil {
						t.Fatal(err)
					}
					switch change {
					case "selected-root":
						selected.Destinations[0].Root += "-changed"
					case "selected-family":
						selected.Destinations[0].AddressFamily = "ipv4"
					case "removed-selected":
						selected.Destinations = selected.Destinations[1:]
					case "revision":
						selected.Revision++
					case "unselected":
						selected.Destinations[1].Root += "-changed"
					case "invalid-unselected":
						selected.Destinations[1].Root = "relative"
					case "reordered":
						selected.Destinations[0], selected.Destinations[1] = selected.Destinations[1], selected.Destinations[0]
					}
					handoffWriteSelection(t, filename, selected)
					return start.PreviewPlan{ProfileDigest: digest, Remote: p.Remote}, nil
				})
			r := handoffTestDecode(t, &out)
			if change == "unselected" || change == "reordered" {
				if code != 0 || r.Error != nil || r.Plan == nil || r.Plan.Remote != original.Remote {
					t.Fatal("unselected intent changed selected plan", r)
				}
			} else if code != 1 || r.Error == nil || r.Error.Code != "stale" || r.Plan != nil {
				t.Fatal("selected intent change returned a plan", r)
			}
		})
	}
}

func TestHandoffMachineLocalSavedPlanBinding(t *testing.T) {
	for _, change := range []string{"same", "other-machine", "selected-root", "selected-family", "revision", "policy", "unselected", "reordered", "added-unselected", "removed-unselected", "removed-selected", "invalid-unselected", "missing-machine", "legacy-same", "legacy-mismatch"} {
		t.Run(change, func(t *testing.T) {
			filename, original, planFile, reviewed := handoffLocalTestFixture(t)
			selected := handoffSelectionProfile(original)
			machine := original.Remote.SSHHost
			switch change {
			case "other-machine", "legacy-mismatch":
				machine = selected.Destinations[1].SSHHost
			case "selected-root":
				selected.Destinations[0].Root += "-changed"
			case "selected-family":
				selected.Destinations[0].AddressFamily = "ipv4"
			case "unselected":
				selected.Destinations[1].Root += "-changed"
			case "revision":
				selected.Revision++
			case "policy":
				selected.Policy.Excluded = []string{"private"}
			case "reordered":
				selected.Destinations[0], selected.Destinations[1] = selected.Destinations[1], selected.Destinations[0]
			case "added-unselected":
				selected.Destinations = append(selected.Destinations, start.Remote{SSHHost: "third.invalid", AddressFamily: "auto", Root: "/third-workspaces"})
			case "removed-unselected":
				selected.Destinations = selected.Destinations[:1]
			case "removed-selected":
				selected.Destinations = selected.Destinations[1:]
			case "invalid-unselected":
				selected.Destinations[1].Root = "relative"
			}
			if !strings.HasPrefix(change, "legacy-") {
				handoffWriteSelection(t, filename, selected)
			}
			args := handoffLocalTestArgs(filename, planFile, reviewed.Digest)
			if change != "missing-machine" {
				args = append(args, "--machine", machine)
			}
			calls := 0
			var out bytes.Buffer
			code := runHandoffLocal(args, &out, io.Discard, func(_ context.Context, p start.Profile, plan start.PreviewPlan, approval start.LocalApproval) (start.LocalResult, error) {
				calls++
				if !reflect.DeepEqual(p, original) || !reflect.DeepEqual(plan, reviewed) || approval.ProfileDigest != reviewed.ProfileDigest || approval.PlanDigest != reviewed.Digest {
					t.Fatal("selected profile lost saved-plan binding")
				}
				return start.LocalResult{Disposition: "local_ready", OperationID: reviewed.OperationID}, nil
			})
			r := handoffLocalTestDecode(t, &out)
			switch change {
			case "same", "unselected", "reordered", "added-unselected", "removed-unselected", "legacy-same":
				if code != 0 || calls != 1 || r.Error != nil || r.Local == nil {
					t.Fatalf("matching saved selection refused: code=%d response=%+v", code, r)
				}
			default:
				want := "stale"
				if change == "missing-machine" || change == "legacy-mismatch" || change == "removed-selected" {
					want = "machine"
				}
				if change == "invalid-unselected" {
					want = "profile"
				}
				if code != 1 || calls != 0 || r.Error == nil || r.Error.Code != want || r.Local != nil {
					t.Fatalf("cross-machine review admitted: code=%d response=%+v", code, r)
				}
			}
		})
	}
}

func TestHandoffMachineInvalidUnselectedBeforePreview(t *testing.T) {
	filename, original := handoffTestProfile(t)
	selected := handoffSelectionProfile(original)
	selected.Destinations[1].AddressFamily = "invalid"
	handoffWriteSelection(t, filename, selected)
	var out bytes.Buffer
	code := runHandoffWithPreview([]string{"start", "--profile", filename, "--machine", original.Remote.SSHHost, "--branch", "topic"}, &out, io.Discard,
		func(context.Context, start.Profile, start.Args) (start.PreviewPlan, error) {
			t.Fatal("invalid unselected destination reached planner")
			return start.PreviewPlan{}, nil
		})
	r := handoffTestDecode(t, &out)
	if code != 1 || r.Error == nil || r.Error.Code != "profile" || r.Plan != nil {
		t.Fatal("invalid unselected destination accepted", r)
	}
}

func TestHandoffMachineDoesNotBypassPlatform(t *testing.T) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		t.Skip("never invoke the production producer on its supported platform")
	}
	filename, original, planFile, reviewed := handoffLocalTestFixture(t)
	handoffWriteSelection(t, filename, handoffSelectionProfile(original))
	for _, local := range []bool{false, true} {
		var args []string
		if local {
			args = handoffLocalTestArgs(filename, planFile, reviewed.Digest)
		} else {
			args = []string{"start", "--profile", filename, "--branch", "topic"}
		}
		args = append(args, "--machine", original.Remote.SSHHost)
		var out bytes.Buffer
		code := runHandoff(args, &out, io.Discard)
		var r handoffResponse
		if local {
			r = handoffLocalTestDecode(t, &out)
		} else {
			r = handoffTestDecode(t, &out)
		}
		if code != 1 || r.Error == nil || r.Error.Code != "unsupported" || r.Plan != nil || r.Local != nil {
			t.Fatal("machine selection bypassed platform gate", r)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(filename))
	if err != nil || len(entries) != 2 {
		t.Fatal("unsupported invocation created state", err)
	}
}
