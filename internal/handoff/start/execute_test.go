package start

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/handoff/capture"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/storageproof"
	"yggdrasil/internal/worktree"
)

func init() {
	if handled, code := worktree.RunProcessAnchor(os.Args[1:]); handled {
		os.Exit(code)
	}
}

func localFixture(t *testing.T, python bool) (Profile, PreviewPlan, LocalApproval, localDeps) {
	t.Helper()
	p := startFixture(t, python)
	if err := os.Mkdir(p.OperationRoot, 0700); err != nil {
		t.Fatal(err)
	}
	plan, err := preview(context.Background(), p, Args{fixtureOperation, "feature/local-owned", "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	a := LocalApproval{Confirmed: true, Quiescent: true, PlanDigest: plan.Digest, ProfileDigest: plan.ProfileDigest, PolicyDigest: plan.PolicyDigest}
	d := localDeps{storage: func(ctx context.Context, path string) (storageproof.Info, error) {
		if path != p.OperationRoot {
			t.Fatal("storage probe escaped explicit owned fixture")
		}
		return storageproof.Info{Filesystem: "synthetic-physical", PhysicalDisks: []string{"owned-fixture"}}, nil
	},
		free: func(string) (uint64, error) { return 8 << 30, nil },
		apply: func(ctx context.Context, e worktree.Engine, r worktree.Request) worktree.Response {
			return e.Handle(ctx, r)
		},
		publish: func(ctx context.Context, op *payload.Operation, s capture.Selection, a capture.Approval, w, i string) (payload.Receipt, error) {
			return op.Build(ctx, s, a, w, i)
		}}
	return p, plan, a, d
}

func TestSavedStartPlanCompleteAndBound(t *testing.T) {
	p, plan, _, _ := localFixture(t, false)
	_ = p
	plain, _ := json.Marshal(plan)
	for _, wrapped := range []bool{false, true} {
		data := plain
		if wrapped {
			data, _ = json.Marshal(struct {
				Contract    string      `json:"contract"`
				Version     int         `json:"version"`
				Disposition string      `json:"disposition"`
				Warning     string      `json:"warning"`
				Plan        PreviewPlan `json:"plan"`
				Error       any         `json:"error"`
			}{"ygg.handoff.cli.v1", 1, "preview_only", "local review only", plan, nil})
		}
		decoded, err := DecodePreview(bytes.NewReader(data))
		if err != nil || !reflect.DeepEqual(decoded, plan) {
			t.Fatalf("saved plan wrapped=%t: %v", wrapped, err)
		}
	}
	for _, kind := range []string{"digest", "target", "duplicate", "missing-zero-size", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			data := append([]byte{}, plain...)
			switch kind {
			case "digest":
				data = bytes.Replace(data, []byte(plan.Digest), []byte("0000000000000000000000000000000000000000000000000000000000000000"), 1)
			case "target":
				data = bytes.Replace(data, []byte(plan.Worktree.Path), []byte("/not/approved"), 1)
			case "duplicate":
				data = append([]byte(`{"version":1,`), data[1:]...)
			case "missing-zero-size":
				data = bytes.Replace(data, []byte(`"version":1,`), nil, 1)
			case "truncated":
				data = data[:len(data)-1]
			}
			if _, err := DecodePreview(bytes.NewReader(data)); err == nil {
				t.Fatal("invalid saved review accepted")
			}
		})
	}
}

func TestLocalStartCreatesAndRetainsOwnedPayload(t *testing.T) {
	for _, python := range []bool{false, true} {
		t.Run(map[bool]string{false: "typescript", true: "python"}[python], func(t *testing.T) {
			p, plan, a, d := localFixture(t, python)
			result, err := executeLocal(context.Background(), p, plan, a, d)
			if err != nil || result.Disposition != "local_ready" || result.Git != "succeeded" || result.Payload != "succeeded" || result.PayloadReceipt == nil {
				t.Fatalf("local Start: %+v %v", result, err)
			}
			for _, name := range []string{"intent.json", "create-started.json", "create-result.json", "payload-started.json", "payload-result.json", "payload/manifest.json", "payload/ready.json", "payload/files/000000.bin"} {
				if _, err := os.Stat(filepath.Join(result.OperationPath, name)); err != nil {
					t.Fatalf("missing retained evidence %s: %v", name, err)
				}
			}
			old, err := os.ReadFile(filepath.Join(p.SourceDir, p.Policy.Paths[0]))
			if err != nil {
				t.Fatal(err)
			}
			retained, err := os.ReadFile(filepath.Join(result.OperationPath, "payload", "files", "000000.bin"))
			if err != nil || !bytes.Equal(old, retained) {
				t.Fatal("retained payload differs")
			}
			if fixtureGit(t, result.WorktreePath, "rev-parse", "HEAD") != plan.Source.BaseCommit {
				t.Fatal("created checkout base changed")
			}
			second, err := executeLocal(context.Background(), p, plan, a, d)
			if !errors.Is(err, ErrOperation) || second.Disposition != "existing_operation" {
				t.Fatalf("replayed operation: %+v %v", second, err)
			}
		})
	}
}

func TestLocalStartAdmissionRefusesBeforeEffects(t *testing.T) {
	for _, kind := range []string{"unconfirmed", "quiescence", "profile", "plan", "storage", "capacity", "private-store", "ordinary-hook", "reference-transaction", "post-index-change", "managed-marker", "custom-hook", "smudge-filter"} {
		t.Run(kind, func(t *testing.T) {
			p, plan, a, d := localFixture(t, false)
			calls := 0
			d.apply = func(context.Context, worktree.Engine, worktree.Request) worktree.Response {
				calls++
				t.Fatal("refusal invoked lifecycle apply")
				return worktree.Response{}
			}
			switch kind {
			case "unconfirmed":
				a.Confirmed = false
			case "quiescence":
				a.Quiescent = false
			case "profile":
				p.Revision++
			case "plan":
				a.PlanDigest = "wrong"
			case "storage":
				d.storage = func(context.Context, string) (storageproof.Info, error) { return storageproof.Info{}, ErrStorage }
			case "capacity":
				d.free = func(string) (uint64, error) { return 1, nil }
			case "private-store":
				root := filepath.Join(p.LifecycleDataRoot, plan.Source.RepoID)
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "config.json"), []byte("must never parse private fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "ordinary-hook", "reference-transaction", "post-index-change", "managed-marker":
				name := "post-checkout"
				if kind == "reference-transaction" || kind == "post-index-change" {
					name = kind
				}
				if kind == "managed-marker" {
					name = ".ygg-post-checkout.json"
				}
				if err := os.WriteFile(filepath.Join(p.SourceDir, ".git", "hooks", name), []byte("fixture must not execute"), 0700); err != nil {
					t.Fatal(err)
				}
			case "custom-hook":
				fixtureGit(t, p.SourceDir, "config", "--local", "core.hooksPath", filepath.Join(filepath.Dir(p.SourceDir), "unapproved-hooks"))
			case "smudge-filter":
				fixtureGit(t, p.SourceDir, "config", "--local", "filter.fixture.smudge", "unapproved-application")
				// Configuration alone is now admitted when inactive. An active
				// working attribute must still refuse before status or effects.
				if err := os.WriteFile(filepath.Join(p.SourceDir, ".gitattributes"), []byte("* filter=fixture\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := executeLocal(context.Background(), p, plan, a, d)
			if err == nil || calls != 0 || result.Git != "" && result.Git != "not_attempted" {
				t.Fatalf("unsafe admission accepted: %+v %v calls%d", result, err, calls)
			}
			if _, err := os.Lstat(plan.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refusal created target")
			}
		})
	}
}

func TestLocalStartHistoricalAndUnknownNeverPublish(t *testing.T) {
	for _, disposition := range []string{"succeeded", "partial", "unknown", "refused"} {
		t.Run(disposition, func(t *testing.T) {
			p, plan, a, d := localFixture(t, false)
			publishes := 0
			d.apply = func(context.Context, worktree.Engine, worktree.Request) worktree.Response {
				return worktree.Response{Disposition: disposition, Historical: disposition == "succeeded"}
			}
			d.publish = func(context.Context, *payload.Operation, capture.Selection, capture.Approval, string, string) (payload.Receipt, error) {
				publishes++
				t.Fatal("uncertain lifecycle outcome advanced payload")
				return payload.Receipt{}, nil
			}
			result, err := executeLocal(context.Background(), p, plan, a, d)
			if err == nil || publishes != 0 || result.Payload != "not_attempted" || result.PayloadReceipt != nil {
				t.Fatalf("false continuation: %+v %v", result, err)
			}
			if _, err := os.Stat(filepath.Join(result.OperationPath, "create-result.json")); err != nil {
				t.Fatal("lost lifecycle outcome evidence")
			}
		})
	}
}

func TestLocalPayloadFailurePreservesCheckoutAndEvidence(t *testing.T) {
	p, plan, a, d := localFixture(t, false)
	d.publish = func(context.Context, *payload.Operation, capture.Selection, capture.Approval, string, string) (payload.Receipt, error) {
		return payload.Receipt{}, payload.ErrIO
	}
	result, err := executeLocal(context.Background(), p, plan, a, d)
	if err == nil || result.Disposition != "partial" || result.Git != "succeeded" || result.Payload != "unknown" {
		t.Fatalf("partial outcome flattened: %+v %v", result, err)
	}
	if _, err := os.Stat(result.WorktreePath); err != nil {
		t.Fatal("successful checkout removed")
	}
	if _, err := os.Stat(filepath.Join(result.OperationPath, "payload-result.json")); err != nil {
		t.Fatal("payload failure evidence lost")
	}
}
