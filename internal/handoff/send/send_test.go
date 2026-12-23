//go:build linux || darwin

package send

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
)

func TestProbeExactlyThreeBoundedMetadataControls(t *testing.T) {
	f := newRetainedFixture(t)
	v, err := Preview(f.in)
	if err != nil {
		t.Fatal(err)
	}
	p := newTestPeer(t, f.in)
	d := f.deps(t, p)
	open := d.openReady
	d.openReady = func(ctx context.Context, profile start.Profile, op string, r start.LocalResult, ack bool) (*start.ReadyInspection, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 90*time.Second {
			t.Fatal("overall probe is not bounded to 90 seconds")
		}
		return open(ctx, profile, op, r, ack)
	}
	p.identity = func(n int, id peer.Identity) (peer.Identity, error) {
		if len(f.opened) != 1 {
			t.Fatal("peer constructed before retained inspection")
		}
		if !errors.Is(f.opened[0].ValidateExport(payload.ExportApproval{}), payload.ErrExportApproval) {
			t.Fatal("probe granted export or consumed metadata handle")
		}
		return id, nil
	}
	before := testSnapshot(t, f.base)
	r, err := probe(context.Background(), f.in, v.Digest, true, d)
	if err != nil || ValidateReview(r) != nil {
		t.Fatal("approved metadata probe failed", err)
	}
	want := []peer.ControlRequest{{Kind: "inspect-root", Root: f.in.Profile.Remote.Root}, {Kind: "capabilities"}, {Kind: "inspect-root", Root: f.in.Profile.Remote.Root}}
	if !reflect.DeepEqual(p.controls, want) || p.identities != 3 || p.starts != 0 || f.opens != 1 || f.peers != 1 {
		t.Fatal("probe control sequence changed", p.controls, p.identities, f.opens, f.peers)
	}
	if !reflect.DeepEqual(r.Preview, v) || r.Plan.Root.Identity != "0:1:2" || r.Plan.Source != f.opened[0].Ref() || r.Plan.JournalRoot != f.in.Transport.JournalRoot || !reflect.DeepEqual(r.Plan.LocalRoots, localRoots(f.in)) || r.Plan.ExecutionQualification != "blocked_native_qualification" {
		t.Fatal("review not bound to exact selections", r)
	}
	if !reflect.DeepEqual(before, testSnapshot(t, f.base)) {
		t.Fatal("probe modified retained payload, checkout, or created a journal")
	}
	f.assertClosed(t)
}

func TestProbeRootIdentityComesOnlyFromBootstrapResponse(t *testing.T) {
	f := newRetainedFixture(t)
	// The same spelling is legal in separate local and remote namespaces.
	f.in.Profile.Remote.Root = f.in.Profile.OperationRoot
	p := newTestPeer(t, f.in)
	p.control = func(_ context.Context, _ int, req peer.ControlRequest, result *peer.ControlResult) error {
		if req.Kind == "inspect-root" {
			var response helper.ReceiveResponse
			if err := json.Unmarshal(result.Output, &response); err != nil {
				t.Fatal(err)
			}
			response.Inspection.Identity = "0:ff:aa"
			result.Output = testJSON(t, response)
		}
		return nil
	}
	v, err := Preview(f.in)
	if err != nil {
		t.Fatal(err)
	}
	r, err := probe(context.Background(), f.in, v.Digest, true, f.deps(t, p))
	if err != nil || r.Plan.Root.Identity != "0:ff:aa" || r.Plan.Root.Path != f.in.Profile.Remote.Root {
		t.Fatal("root identity inferred locally instead of observed", err)
	}
	f.assertClosed(t)
}

func TestProbeRejectsInvalidControlsAndAlwaysCloses(t *testing.T) {
	cases := []struct {
		name   string
		at     int
		change func(*testing.T, *peer.ControlResult)
	}{
		{"bootstrap-eof", 1, func(_ *testing.T, r *peer.ControlResult) { r.EOF = false }},
		{"bootstrap-unknown-exit", 1, func(_ *testing.T, r *peer.ControlResult) { r.Exit.Known = false }},
		{"bootstrap-exit", 1, func(_ *testing.T, r *peer.ControlResult) { r.Exit.Code = 1 }},
		{"bootstrap-bounds", 1, func(_ *testing.T, r *peer.ControlResult) { r.Output = make([]byte, helper.MaxResponseBytes+1) }},
		{"bootstrap-trailing", 1, func(_ *testing.T, r *peer.ControlResult) { r.Output = append(r.Output, []byte(" {}")...) }},
		{"bootstrap-disposition", 1, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Disposition = "refused" })
		}},
		{"bootstrap-missing", 1, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection = nil })
		}},
		{"bootstrap-backing", 1, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.BackingQualified = true })
		}},
		{"bootstrap-identity", 1, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.Identity = "/not-an-identity" })
		}},
		{"bootstrap-destination-policy", 1, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.DestinationPolicyDigest = strings.Repeat("e", 64) })
		}},
		{"bootstrap-staging-policy", 1, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.StagingPolicyDigest = strings.Repeat("e", 64) })
		}},
		{"caps-version", 2, func(t *testing.T, r *peer.ControlResult) {
			testChangeCaps(t, r, func(c *helper.Capabilities) { c.TransferVersion = 2 })
		}},
		{"caps-policy", 2, func(t *testing.T, r *peer.ControlResult) {
			testChangeCaps(t, r, func(c *helper.Capabilities) { c.DestinationPolicyDigest = strings.Repeat("e", 64) })
		}},
		{"caps-qualified", 2, func(t *testing.T, r *peer.ControlResult) {
			testChangeCaps(t, r, func(c *helper.Capabilities) { c.ReceiveQualification = "qualified" })
		}},
		{"caps-source-apply", 2, func(t *testing.T, r *peer.ControlResult) {
			testChangeCaps(t, r, func(c *helper.Capabilities) { c.SourceApply = true })
		}},
		{"caps-manifest-limit", 2, func(t *testing.T, r *peer.ControlResult) {
			testChangeCaps(t, r, func(c *helper.Capabilities) { c.MaxManifestBytes = 1 })
		}},
		{"caps-byte-limit", 2, func(t *testing.T, r *peer.ControlResult) {
			testChangeCaps(t, r, func(c *helper.Capabilities) { c.MaxTotalBytes = 1 })
		}},
		{"caps-eof", 2, func(_ *testing.T, r *peer.ControlResult) { r.EOF = false }},
		{"caps-exit", 2, func(_ *testing.T, r *peer.ControlResult) { r.Exit.Code = 1 }},
		{"caps-required-false", 2, func(_ *testing.T, r *peer.ControlResult) {
			r.Output = []byte(strings.Replace(string(r.Output), `"source_apply":false,`, "", 1))
		}},
		{"reinspection-identity", 3, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.Identity = "0:1:3" })
		}},
		{"reinspection-policy", 3, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.StagingPolicyDigest = strings.Repeat("e", 64) })
		}},
		{"reinspection-backing", 3, func(t *testing.T, r *peer.ControlResult) {
			testChangeInspection(t, r, func(v *helper.ReceiveResponse) { v.Inspection.BackingQualified = true })
		}},
		{"reinspection-eof", 3, func(_ *testing.T, r *peer.ControlResult) { r.EOF = false }},
		{"reinspection-unknown-exit", 3, func(_ *testing.T, r *peer.ControlResult) { r.Exit.Known = false }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f := newRetainedFixture(t)
			p := newTestPeer(t, f.in)
			p.control = func(_ context.Context, n int, _ peer.ControlRequest, r *peer.ControlResult) error {
				if n == test.at {
					test.change(t, r)
				}
				return nil
			}
			v, err := Preview(f.in)
			if err != nil {
				t.Fatal(err)
			}
			before := testSnapshot(t, f.base)
			r, err := probe(context.Background(), f.in, v.Digest, true, f.deps(t, p))
			if err == nil || !reflect.DeepEqual(r, Review{}) || len(p.controls) != test.at || p.starts != 0 {
				t.Fatal("invalid metadata produced review or extra effects", err, p.controls)
			}
			f.assertClosed(t)
			if !reflect.DeepEqual(before, testSnapshot(t, f.base)) {
				t.Fatal("refusal changed owned fixture")
			}
		})
	}
}

func testChangeInspection(t *testing.T, r *peer.ControlResult, change func(*helper.ReceiveResponse)) {
	t.Helper()
	var v helper.ReceiveResponse
	if err := json.Unmarshal(r.Output, &v); err != nil {
		t.Fatal(err)
	}
	change(&v)
	r.Output = testJSON(t, v)
}
func testChangeCaps(t *testing.T, r *peer.ControlResult, change func(*helper.Capabilities)) {
	t.Helper()
	var v helper.Response
	if err := json.Unmarshal(r.Output, &v); err != nil {
		t.Fatal(err)
	}
	change(v.Capabilities)
	r.Output = testJSON(t, v)
}

func TestProbeIdentityDriftCancellationAndDependencyErrors(t *testing.T) {
	for _, at := range []int{1, 2, 3} {
		t.Run("identity-"+string(rune('0'+at)), func(t *testing.T) {
			f := newRetainedFixture(t)
			p := newTestPeer(t, f.in)
			p.identity = func(n int, id peer.Identity) (peer.Identity, error) {
				if n == at {
					id.ID = "changed-peer"
				}
				return id, nil
			}
			v, err := Preview(f.in)
			if err != nil {
				t.Fatal(err)
			}
			r, err := probe(context.Background(), f.in, v.Digest, true, f.deps(t, p))
			if err == nil || !reflect.DeepEqual(r, Review{}) || p.starts != 0 {
				t.Fatal("peer drift accepted", err)
			}
			wantControls := 1
			if at == 3 {
				wantControls = 3
			}
			if len(p.controls) != wantControls {
				t.Fatal("identity drift did not stop at boundary", p.controls)
			}
			f.assertClosed(t)
		})
	}
	for _, at := range []int{1, 2, 3} {
		t.Run("cancel-"+string(rune('0'+at)), func(t *testing.T) {
			f := newRetainedFixture(t)
			p := newTestPeer(t, f.in)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.control = func(_ context.Context, n int, _ peer.ControlRequest, _ *peer.ControlResult) error {
				if n == at {
					cancel()
				}
				return nil
			}
			v, err := Preview(f.in)
			if err != nil {
				t.Fatal(err)
			}
			r, err := probe(ctx, f.in, v.Digest, true, f.deps(t, p))
			if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(r, Review{}) || len(p.controls) != at {
				t.Fatal("cancellation did not stop controls", err, p.controls)
			}
			f.assertClosed(t)
		})
	}
	for _, kind := range []string{"open-error", "open-nil", "open-no-retained", "peer-error", "peer-nil", "identity-error", "helper-drift", "control-error"} {
		t.Run(kind, func(t *testing.T) {
			f := newRetainedFixture(t)
			p := newTestPeer(t, f.in)
			d := f.deps(t, p)
			open := d.openReady
			privateErr := errors.New("/synthetic/private/path must not escape")
			switch kind {
			case "open-error":
				d.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, a bool) (*start.ReadyInspection, error) {
					v, err := open(ctx, p, id, r, a)
					if err != nil {
						return v, err
					}
					return v, errors.Join(start.ErrStorage, privateErr)
				}
			case "open-nil":
				d.openReady = func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error) {
					return nil, nil
				}
			case "open-no-retained":
				d.openReady = func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error) {
					return &start.ReadyInspection{}, nil
				}
			case "peer-error":
				d.newPeer = func(context.Context, start.Profile, sshpeer.Config) (peer.Transport, error) {
					return nil, errors.Join(sshpeer.ErrArtifact, privateErr)
				}
			case "peer-nil":
				d.newPeer = func(context.Context, start.Profile, sshpeer.Config) (peer.Transport, error) { return nil, nil }
			case "identity-error":
				p.identity = func(int, peer.Identity) (peer.Identity, error) { return peer.Identity{}, privateErr }
			case "helper-drift":
				p.identity = func(_ int, id peer.Identity) (peer.Identity, error) {
					id.HelperDigest = strings.Repeat("f", 64)
					return id, nil
				}
			case "control-error":
				p.control = func(context.Context, int, peer.ControlRequest, *peer.ControlResult) error { return privateErr }
			}
			v, err := Preview(f.in)
			if err != nil {
				t.Fatal(err)
			}
			r, err := probe(context.Background(), f.in, v.Digest, true, d)
			if err == nil || strings.Contains(err.Error(), "private/path") || !reflect.DeepEqual(r, Review{}) || p.starts != 0 {
				t.Fatal("dependency refusal leaked data or review", err)
			}
			if kind == "open-error" && (!errors.Is(err, start.ErrStorage) || f.peers != 0) {
				t.Fatal("Start classification lost or peer constructed", err)
			}
			if kind == "peer-error" && !errors.Is(err, sshpeer.ErrArtifact) {
				t.Fatal("artifact classification lost", err)
			}
			f.assertClosed(t)
		})
	}
}

func TestProbeRejectsMetadataAndKnownAttemptCollisionsBeforePeer(t *testing.T) {
	for _, kind := range []string{"workspace-attempt", "incarnation-attempt", "expected-policy", "expected-manifest", "expected-workspace"} {
		t.Run(kind, func(t *testing.T) {
			f := newRetainedFixture(t)
			if kind == "workspace-attempt" {
				f.in.AttemptID = testWorkspace
			}
			if kind == "incarnation-attempt" {
				f.in.AttemptID = testIncarnation
			}
			p := newTestPeer(t, f.in)
			d := f.deps(t, p)
			open := d.openReady
			d.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, a bool) (*start.ReadyInspection, error) {
				v, err := open(ctx, p, id, r, a)
				if err != nil {
					return v, err
				}
				switch kind {
				case "expected-policy":
					v.Expected.PolicyDigest = strings.Repeat("f", 64)
				case "expected-manifest":
					v.Expected.ManifestDigest = strings.Repeat("f", 64)
				case "expected-workspace":
					v.Expected.WorkspaceID = testOther
				}
				return v, nil
			}
			v, err := Preview(f.in)
			if err != nil {
				t.Fatal(err)
			}
			r, err := probe(context.Background(), f.in, v.Digest, true, d)
			if !errors.Is(err, ErrStale) || !reflect.DeepEqual(r, Review{}) || f.peers != 0 || len(p.controls) != 0 {
				t.Fatal("known metadata mismatch reached peer", err)
			}
			f.assertClosed(t)
		})
	}
}

func TestExecuteUsesPublicClosedQualificationBeforeEffects(t *testing.T) {
	f := newRetainedFixture(t)
	review := f.review(t)
	p := newTestPeer(t, f.in)
	before := testSnapshot(t, f.base)
	opens, peers := f.opens, f.peers
	result, err := execute(context.Background(), f.in, review, review.Digest, true, true, f.deps(t, p))
	if !errors.Is(err, coordinator.ErrQualification) || result.Disposition != "qualification_blocked" || result.Receipt != nil || result.Contract != coordinator.ResultContract || result.OperationID != f.in.OperationID || result.AttemptID != f.in.AttemptID {
		t.Fatal("public coordinator gate was not reached closed", result, err)
	}
	if result.Receive != "not_attempted" || result.Sender != "not_attempted" || result.Reply != "not_attempted" || result.HalfClose != "not_attempted" {
		t.Fatal("blocked result claimed effects", result)
	}
	if p.identities != 1 || len(p.controls) != 0 || p.starts != 0 || f.opens != opens+1 || f.peers != peers+1 {
		t.Fatal("execute negotiated or skipped fresh inspection", p.identities, p.controls, f.opens, f.peers)
	}
	if _, err := os.Lstat(f.in.Transport.JournalRoot); !os.IsNotExist(err) {
		t.Fatal("closed gate created or probed into journal effects", err)
	}
	if !reflect.DeepEqual(before, testSnapshot(t, f.base)) {
		t.Fatal("closed gate changed checkout or payload")
	}
	f.assertClosed(t)
}

func TestExecuteGateDoesNotOpenBlobAfterMetadataInspection(t *testing.T) {
	f := newRetainedFixture(t)
	review := f.review(t)
	p := newTestPeer(t, f.in)
	d := f.deps(t, p)
	newPeer := d.newPeer
	// A real retained handle is reopened while the blob exists. Remove access
	// only AFTER that metadata inspection. Export/blob opening would now fail,
	// but the fixed public qualification gate must still be the returned error.
	backup := filepath.Join(f.base, "held-owned-blob")
	d.newPeer = func(ctx context.Context, p start.Profile, c sshpeer.Config) (peer.Transport, error) {
		if err := os.Rename(f.blob, backup); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Rename(backup, f.blob); err != nil {
				t.Error(err)
			}
		})
		return newPeer(ctx, p, c)
	}
	result, err := execute(context.Background(), f.in, review, review.Digest, true, true, d)
	if !errors.Is(err, coordinator.ErrQualification) || result.Disposition != "qualification_blocked" || result.Receipt != nil || len(p.controls) != 0 || p.starts != 0 {
		t.Fatal("execution touched blob/transport before qualification", result, err)
	}
	f.assertClosed(t)
}

func TestExecuteRejectsFreshSourceRefAndPeerDrift(t *testing.T) {
	for _, kind := range []string{"reviewed-source-identity", "replaced-files-directory", "peer-id", "peer-helper", "peer-error", "open-error"} {
		t.Run(kind, func(t *testing.T) {
			f := newRetainedFixture(t)
			review := f.review(t)
			p := newTestPeer(t, f.in)
			d := f.deps(t, p)
			peers := f.peers
			switch kind {
			case "reviewed-source-identity":
				review.Plan.Source.Identity = strings.Repeat("f", 64)
				var err error
				review.Plan.Digest, err = coordinator.PlanDigest(review.Plan)
				if err != nil {
					t.Fatal(err)
				}
				review.Digest = testReviewHash(t, review)
			case "replaced-files-directory":
				files := filepath.Dir(f.blob)
				body, err := os.ReadFile(f.blob)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(files, filepath.Join(f.base, "retired-files")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(files, 0700); err != nil {
					t.Fatal(err)
				}
				testWrite(t, f.blob, body)
			case "peer-id":
				p.identity = func(_ int, id peer.Identity) (peer.Identity, error) { id.ID = "changed-peer"; return id, nil }
			case "peer-helper":
				p.identity = func(_ int, id peer.Identity) (peer.Identity, error) {
					id.HelperDigest = strings.Repeat("f", 64)
					return id, nil
				}
			case "peer-error":
				p.identity = func(int, peer.Identity) (peer.Identity, error) { return peer.Identity{}, sshpeer.ErrArtifact }
			case "open-error":
				open := d.openReady
				d.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, a bool) (*start.ReadyInspection, error) {
					v, err := open(ctx, p, id, r, a)
					if err != nil {
						return v, err
					}
					return v, start.ErrLocalUnknown
				}
			}
			if err := ValidateReview(review); err != nil {
				t.Fatal("drift test requires structurally valid review", err)
			}
			result, err := execute(context.Background(), f.in, review, review.Digest, true, true, d)
			if err == nil || errors.Is(err, coordinator.ErrQualification) || result.Receipt != nil || len(p.controls) != 0 || p.starts != 0 {
				t.Fatal("stale source/peer reached gate or effects", result, err)
			}
			if (kind == "reviewed-source-identity" || kind == "replaced-files-directory" || kind == "open-error") && f.peers != peers {
				t.Fatal("source drift constructed peer")
			}
			if kind == "open-error" && !errors.Is(err, start.ErrLocalUnknown) {
				t.Fatal("Start uncertain classification lost", err)
			}
			f.assertClosed(t)
		})
	}
}

func TestProbeHonorsShorterCallerDeadlineWithoutSleeping(t *testing.T) {
	f := newRetainedFixture(t)
	p := newTestPeer(t, f.in)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	parent, _ := ctx.Deadline()
	p.control = func(ctx context.Context, _ int, _ peer.ControlRequest, _ *peer.ControlResult) error {
		deadline, ok := ctx.Deadline()
		if !ok || deadline.After(parent) {
			t.Fatal("caller deadline extended")
		}
		return nil
	}
	v, err := Preview(f.in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probe(ctx, f.in, v.Digest, true, f.deps(t, p)); err != nil {
		t.Fatal(err)
	}
	f.assertClosed(t)
}
