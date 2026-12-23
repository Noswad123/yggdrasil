//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/peer"
	rc "yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/sshpeer"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/handoff/transfer"
)

func remoteJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func remoteTestInputs(t *testing.T, local Inputs, base handoff.Export, ref payload.RootRef) RemoteInputs {
	t.Helper()
	root := filepath.Dir(local.RecoveryRoot)
	c := send.Config{Contract: send.ConfigContract, Version: 1, Machine: local.Profile.Remote.SSHHost, SSHPath: filepath.Join(root, "ssh"), SSHDigest: strings.Repeat("a", 64), RemoteHelperPath: "/owned/send-helper", RemoteHelperDigest: strings.Repeat("b", 64), WorkDir: filepath.Join(root, "send-work"), HomeDir: root, JournalRoot: filepath.Join(root, "journal")}
	v, err := send.Preview(send.Inputs{Profile: local.Profile, OperationID: local.OperationID, AttemptID: "88888888-8888-4888-8888-888888888888", LocalReady: local.LocalReady, Transport: c})
	if err != nil {
		t.Fatal(err)
	}
	caps := helper.Capabilities{Commands: []string{"capabilities", "verify-stream", "inspect-root", "receive"}, TransferVersion: transfer.Version, ManifestContract: handoff.Contract, VerificationContract: transfer.VerificationContract, ActualEOFRequired: true, DestinationReceive: true, MaxManifestBytes: handoff.MaxManifestBytes, MaxFiles: handoff.MaxFiles, MaxFileBytes: handoff.MaxFileBytes, MaxTotalBytes: handoff.MaxTotalBytes, MaxResponseBytes: helper.MaxResponseBytes, AttemptSeconds: 900, OS: "linux", Arch: "amd64", ReceiveContract: helper.ReceiveContract, ReceiveQualification: "synthetic_only_native_pending", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
	plan := coordinator.SendPlan{Contract: coordinator.PlanContract, Version: 1, Disposition: "review_only", AttemptID: v.AttemptID, ProfileDigest: v.ProfileDigest, Peer: peer.Identity{ID: "old-peer", HelperDigest: c.RemoteHelperDigest}, Root: destination.RootRef{Path: local.Profile.Remote.Root, Identity: "1:2:3"}, JournalRoot: c.JournalRoot, LocalRoots: append(collectRoots(local.Profile), c.WorkDir), Source: ref, OperationID: local.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, ManifestDigest: local.LocalReady.PayloadReceipt.ManifestDigest, PolicyDigest: v.PolicyDigest, Files: v.Files, Bytes: v.Bytes, Capabilities: caps, Inspection: helper.RootInspection{Identity: "1:2:3", DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}, ExecutionQualification: "blocked_native_qualification"}
	plan.Digest, err = coordinator.PlanDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	sr := send.Review{Contract: send.ReviewContract, Version: 1, Disposition: "review_only", Preview: v, Plan: plan}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(remoteJSON(t, sr), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "digest")
	sr.Digest = collectDigest(fields)
	if err = send.ValidateReview(sr); err != nil {
		t.Fatal(err)
	}
	r := destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready", OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: base.PolicyDigest, ManifestDigest: plan.ManifestDigest, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), Files: v.Files, Bytes: v.Bytes}
	return RemoteInputs{Profile: local.Profile, OperationID: local.OperationID, CaptureID: local.Collection.CaptureID, LocalReady: local.LocalReady, Policy: local.Policy, WorkspaceReceipt: r, SendReview: sr, Transport: RemoteConfig{Contract: RemoteConfigContract, Version: 1, Machine: c.Machine, SSHPath: c.SSHPath, SSHDigest: c.SSHDigest, RemoteCollectHelperPath: "/owned/collect-helper", RemoteCollectHelperDigest: strings.Repeat("c", 64), WorkDir: filepath.Join(root, "collect-work"), HomeDir: root}, RecoveryRoot: local.RecoveryRoot}
}

func remoteOfflineInputs(t *testing.T) RemoteInputs {
	local, base := collectTestInputs()
	return remoteTestInputs(t, local, base, payload.RootRef{Path: local.Profile.OperationRoot, Identity: strings.Repeat("d", 64)})
}

func TestRemotePreviewOfflineAndBindings(t *testing.T) {
	in := remoteOfflineInputs(t)
	p, err := PreviewRemote(in)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files != nil || p.Bytes != nil || p.SourceApplied || p.ReadinessCurrent || p.SourceRootAvailabilityVerified || p.ReturnedCollectionKnown {
		t.Fatal("preview invented capture/readiness")
	}
	if p.ExecutionQualification != "candidate_native_validation_pending" {
		t.Fatal("candidate recovery was mislabeled as a hard-blocked send attempt")
	}
	if err = validateRemotePreview(p); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*RemoteInputs){
		"machine":           func(i *RemoteInputs) { i.Transport.Machine = "another-host" },
		"overlap":           func(i *RemoteInputs) { i.Transport.WorkDir = i.Profile.SourceDir },
		"recovery-ancestor": func(i *RemoteInputs) { i.RecoveryRoot = filepath.Dir(i.Profile.SourceDir) },
		"old-ready":         func(i *RemoteInputs) { i.LocalReady.PayloadReceipt.ManifestDigest = strings.Repeat("e", 64) },
		"receipt-count":     func(i *RemoteInputs) { i.WorkspaceReceipt.Files++ },
		"root-expectation":  func(i *RemoteInputs) { i.SendReview.Plan.Root.Identity = "4:5:6" },
		"revocation":        func(i *RemoteInputs) { i.Policy.Paths = i.Policy.Paths[1:] },
		"same-capture":      func(i *RemoteInputs) { i.CaptureID = i.OperationID },
	} {
		t.Run(name, func(t *testing.T) {
			i := remoteOfflineInputs(t)
			mutate(&i)
			if _, err := PreviewRemote(i); err == nil {
				t.Fatal("accepted changed record")
			}
		})
	}
	// The old send helper is intentionally different from the new collect helper.
	if in.SendReview.Plan.Peer.HelperDigest == in.Transport.RemoteCollectHelperDigest {
		t.Fatal("fixture failed to separate helpers")
	}
}

func TestRemoteRecoverBudgetIncludesBaselineAcquisition(t *testing.T) {
	in, _, d, _ := remoteRetainedFixture(t)
	review := remoteReviewed(t, in, d)
	called := false
	d.local.openReady = func(ctx context.Context, _ start.Profile, _ string, _ start.LocalResult, _ bool) (*start.ReadyInspection, error) {
		called = true
		deadline, ok := ctx.Deadline()
		remaining := time.Until(deadline)
		if !ok || remaining <= 0 || remaining > rc.MaxDuration {
			t.Fatal("baseline acquisition did not share the disclosed attempt budget")
		}
		return nil, ErrLocalReady
	}
	if _, err := recoverRemote(context.Background(), in, review, review.Digest, true, true, true, d); !called || !errors.Is(err, ErrLocalReady) {
		t.Fatalf("unexpected baseline admission: called=%v err=%v", called, err)
	}
}

func TestRemoteConsentBeforeDependencies(t *testing.T) {
	in := remoteOfflineInputs(t)
	p, err := PreviewRemote(in)
	if err != nil {
		t.Fatal(err)
	}
	d := remoteDeps{local: collectDeps{openReady: func(context.Context, start.Profile, string, start.LocalResult, bool) (*start.ReadyInspection, error) {
		t.Fatal("opened baseline before ACK")
		return nil, nil
	}}, newPeer: func(context.Context, start.Profile, sshpeer.CollectConfig) (remotePeer, error) {
		t.Fatal("constructed peer before ACK")
		return nil, nil
	}}
	for _, acks := range [][2]bool{{false, false}, {true, false}, {false, true}} {
		if _, err = reviewRemote(context.Background(), in, p.Digest, acks[0], acks[1], d); !errors.Is(err, ErrApproval) {
			t.Fatal(err)
		}
	}
	if _, err = reviewRemote(context.Background(), in, "wrong", true, true, d); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = reviewRemote(ctx, in, p.Digest, true, true, d); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type remoteTypedPeer struct {
	id                           peer.Identity
	wire                         []byte
	exit                         helper.ProcessExit
	starts, controls             int
	mutate                       func(*collecthelper.Response)
	inputErr, outputErr, waitErr error
	cancel                       context.CancelFunc
}

func (p *remoteTypedPeer) Identity(context.Context) (peer.Identity, error) { return p.id, nil }
func (p *remoteTypedPeer) Capabilities(context.Context) (peer.ControlResult, error) {
	p.controls++
	c := expectedRemoteCapabilities("amd64")
	r := collecthelper.Response{Contract: collecthelper.Contract, Version: 1, Disposition: "capabilities", Capabilities: &c}
	if p.mutate != nil {
		p.mutate(&r)
	}
	b, e := json.Marshal(r)
	return peer.ControlResult{Output: b, EOF: true, Exit: helper.ProcessExit{Known: true}}, e
}
func (p *remoteTypedPeer) Review(ctx context.Context, i rc.Intent) (peer.ControlResult, error) {
	p.controls++
	b, _ := json.Marshal(i)
	var out bytes.Buffer
	if collecthelper.Run(ctx, []string{"review"}, bytes.NewReader(b), &out, io.Discard) != 0 {
		return peer.ControlResult{}, ErrRequest
	}
	if p.mutate != nil {
		var r collecthelper.Response
		if json.Unmarshal(out.Bytes(), &r) != nil {
			return peer.ControlResult{}, ErrRequest
		}
		p.mutate(&r)
		out.Reset()
		_ = json.NewEncoder(&out).Encode(r)
	}
	return peer.ControlResult{Output: out.Bytes(), EOF: true, Exit: helper.ProcessExit{Known: true}}, nil
}
func (p *remoteTypedPeer) StartCapture(context.Context, rc.Intent, string, bool, bool) (peer.Session, error) {
	p.starts++
	return &remoteBufferSession{in: remoteBufferInput{closeErr: p.inputErr}, out: &remoteBufferOutput{ReadCloser: io.NopCloser(bytes.NewReader(p.wire)), closeErr: p.outputErr}, exit: p.exit, waitErr: p.waitErr, cancel: p.cancel}, nil
}

type remoteBufferInput struct {
	bytes.Buffer
	closeErr error
}

func (s *remoteBufferInput) Close() error { return s.closeErr }

type remoteBufferOutput struct {
	io.ReadCloser
	closeErr error
}

func (s *remoteBufferOutput) Close() error { return errors.Join(s.ReadCloser.Close(), s.closeErr) }

type remoteBufferSession struct {
	in      remoteBufferInput
	out     io.ReadCloser
	exit    helper.ProcessExit
	waitErr error
	cancel  context.CancelFunc
}

func (s *remoteBufferSession) Input() io.WriteCloser { return &s.in }
func (s *remoteBufferSession) Output() io.ReadCloser { return s.out }
func (s *remoteBufferSession) Wait(context.Context) (helper.ProcessExit, error) {
	if s.cancel != nil {
		s.cancel()
	}
	return s.exit, s.waitErr
}
func (s *remoteBufferSession) Abort(context.Context) error { return s.out.Close() }

func remoteRetainedFixture(t *testing.T) (RemoteInputs, handoff.Export, remoteDeps, *remoteTypedPeer) {
	t.Helper()
	local, base, cd, _ := collectFixture(t)
	ready, err := cd.openReady(context.Background(), local.Profile, local.OperationID, local.LocalReady, true)
	if err != nil {
		t.Fatal(err)
	}
	ref := ready.Retained.Ref()
	if err = ready.Retained.Close(); err != nil {
		t.Fatal(err)
	}
	in := remoteTestInputs(t, local, base, ref)
	p := &remoteTypedPeer{id: peer.Identity{ID: strings.Repeat("f", 64), HelperDigest: in.Transport.RemoteCollectHelperDigest}, exit: helper.ProcessExit{Known: true}}
	d := remoteDeps{local: cd, preflight: preflightRemoteRecovery, newPeer: func(context.Context, start.Profile, sshpeer.CollectConfig) (remotePeer, error) { return p, nil }}
	return in, base, d, p
}

func remoteReviewed(t *testing.T, in RemoteInputs, d remoteDeps) RemoteReview {
	t.Helper()
	p, e := PreviewRemote(in)
	if e != nil {
		t.Fatal(e)
	}
	r, e := reviewRemote(context.Background(), in, p.Digest, true, true, d)
	if e != nil {
		t.Fatal(e)
	}
	return r
}

func TestRemoteReviewRoundTripStrictAndAuthority(t *testing.T) {
	in, _, d, p := remoteRetainedFixture(t)
	r := remoteReviewed(t, in, d)
	if p.starts != 0 {
		t.Fatal("review captured")
	}
	b := remoteJSON(t, r)
	if _, e := DecodeRemoteReview(bytes.NewReader(b)); e != nil {
		t.Fatal(e)
	}
	envelope := map[string]any{"contract": "ygg.handoff.collect-remote-cli.v1", "version": 1, "disposition": "review_only", "warning": "not ACK or source existence proof", "preview": nil, "review": r, "result": nil, "error": nil}
	if _, e := DecodeRemoteReview(bytes.NewReader(remoteJSON(t, envelope))); e != nil {
		t.Fatal(e)
	}
	envelope["help"] = ""
	if _, e := DecodeRemoteReview(bytes.NewReader(remoteJSON(t, envelope))); e == nil {
		t.Fatal("accepted help")
	}
	for _, bad := range [][]byte{append(append([]byte{}, b...), []byte(" {}")...), bytes.Replace(b, []byte(`"source_applied":false,`), nil, 1), bytes.Replace(b, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1), bytes.Replace(b, []byte(`"preview":`), []byte(`"Preview":`), 1), bytes.Repeat([]byte(" "), MaxRemoteReviewBytes+1)} {
		if _, e := DecodeRemoteReview(bytes.NewReader(bad)); e == nil {
			t.Fatal("accepted incomplete/nonclosed document")
		}
	}
	for name, mutate := range map[string]func(*RemoteReview){
		"root":         func(r *RemoteReview) { r.Intent.RootIdentity = "4:5:6" },
		"policy":       func(r *RemoteReview) { r.HelperReview.CurrentPolicyDigest = strings.Repeat("a", 64) },
		"paths":        func(r *RemoteReview) { r.HelperReview.ApprovedPaths = []string{"other"} },
		"caps":         func(r *RemoteReview) { r.Capabilities.NativeAccepted = true },
		"source-write": func(r *RemoteReview) { r.Capabilities.SourceApply = true },
	} {
		t.Run(name, func(t *testing.T) {
			owned, e := remoteReviewSnapshot(r)
			if e != nil {
				t.Fatal(e)
			}
			mutate(&owned)
			owned.Digest = ""
			owned.Digest = collectDigest(owned)
			if ValidateRemoteReview(owned) == nil {
				t.Fatal("digest laundered authority mismatch")
			}
		})
	}
}

func remoteTestWire(t *testing.T, i rc.Intent, c handoff.Collection, data map[string]string) []byte {
	t.Helper()
	spec := RecoverySpec{Baseline: i.Baseline, Collection: c, Approval: handoff.Approval{Approved: true, Digest: i.PolicyDigest, Paths: i.Paths}}
	m, e := ReturnExport(spec)
	if e != nil {
		t.Fatal(e)
	}
	md, _ := m.Digest()
	bd, _ := i.Baseline.Digest()
	rd, e := destination.WorkspaceReceiptDigest(i.Baseline, i.Receipt)
	if e != nil {
		t.Fatal(e)
	}
	h := rc.Header{Contract: rc.Contract, Version: 1, BaselineDigest: bd, WorkspaceReceiptDigest: rd, CurrentPolicyDigest: i.PolicyDigest, CaptureID: i.CaptureID, CollectionDigest: collectDigest(c), ReturnManifestDigest: md, Collection: c}
	hb := remoteJSON(t, h)
	var wire bytes.Buffer
	wire.WriteString(rc.Magic)
	if e = binary.Write(&wire, binary.BigEndian, uint32(len(hb))); e != nil {
		t.Fatal(e)
	}
	wire.Write(hb)
	if e = transfer.Encode(context.Background(), &wire, m, func(f handoff.File) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data[f.Path])), nil }); e != nil {
		t.Fatal(e)
	}
	return wire.Bytes()
}

func TestRemoteRecoverActualRetain(t *testing.T) {
	for _, kind := range []string{"large", "empty-file", "all-deleted", "no-change", "bad-exit", "input-close", "output-close", "diagnostic-wait", "canceled", "dirty", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			in, base, d, p := remoteRetainedFixture(t)
			r := remoteReviewed(t, in, d)
			data := map[string]string{"a.txt": "old", "d.txt": "gone", "mode.txt": "run"}
			c := handoff.Collection{Contract: handoff.Contract, Version: 1, OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: in.CaptureID, BaselineDigest: in.WorkspaceReceipt.ManifestDigest, Files: append([]handoff.File{}, base.Files...), Changes: []handoff.Change{}}
			if kind == "all-deleted" {
				c.Files = []handoff.File{}
				for _, f := range base.Files {
					c.Changes = append(c.Changes, handoff.Change{Path: f.Path, Action: handoff.Delete})
				}
			} else if kind != "no-change" {
				body := strings.Repeat("x", 70<<10)
				if kind == "empty-file" {
					body = ""
				}
				data["a.txt"] = body
				for n := range c.Files {
					if c.Files[n].Path == "a.txt" {
						c.Files[n] = collectTestFile("a.txt", body, handoff.Regular)
					}
				}
				c.Changes = []handoff.Change{{Path: "a.txt", Action: handoff.Modify}}
			}
			p.wire = remoteTestWire(t, r.Intent, c, data)
			if kind == "bad-exit" {
				p.exit.Code = 9
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "input-close":
				p.inputErr = ErrRecovery
			case "output-close":
				p.outputErr = ErrRecovery
			case "diagnostic-wait":
				p.waitErr = errors.New("stderr cleanup failed")
			case "canceled":
				p.cancel = cancel
			}
			if kind == "dirty" {
				collectWrite(t, filepath.Join(in.LocalReady.WorktreePath, "a.txt"), []byte("local dirty bytes"))
			}
			if kind == "unknown" {
				d.local.discover = nil
			}
			got, e := recoverRemote(ctx, in, r, r.Digest, true, true, true, d)
			if p.starts != 1 {
				t.Fatalf("starts=%d err=%v", p.starts, e)
			}
			if kind == "bad-exit" || kind == "input-close" || kind == "output-close" || kind == "diagnostic-wait" || kind == "canceled" {
				if e == nil || got.Recovery != nil && got.Recovery.Disposition == "verified" {
					t.Fatal("nonzero producer became ready")
				}
				if _, se := os.Lstat(filepath.Join(in.RecoveryRoot, "collect-"+in.CaptureID, "ready.json")); !errors.Is(se, os.ErrNotExist) {
					t.Fatal(se)
				}
				return
			}
			if got.Recovery == nil || got.Recovery.Disposition != "verified" || got.SourceApplied || got.Review == nil {
				t.Fatalf("lost verified receipt/report: %+v %v", got, e)
			}
			if kind == "dirty" || kind == "unknown" {
				if e == nil {
					t.Fatal("invented clean checkout")
				}
			} else if e != nil {
				t.Fatal(e)
			}
			if kind == "dirty" {
				b, se := os.ReadFile(filepath.Join(in.LocalReady.WorktreePath, "a.txt"))
				if se != nil || string(b) != "local dirty bytes" {
					t.Fatal("changed local dirty file")
				}
			}
		})
	}
}

func TestRemoteRecoverPreflightAndPlatform(t *testing.T) {
	for _, kind := range []string{"existing", "privacy", "changed-config", "missing-quiescence", "public-platform"} {
		t.Run(kind, func(t *testing.T) {
			in, _, d, p := remoteRetainedFixture(t)
			r := remoteReviewed(t, in, d)
			p.controls = 0
			switch kind {
			case "existing":
				if e := os.Mkdir(remoteDirectory(in.RecoveryRoot, in.CaptureID), 0700); e != nil {
					t.Fatal(e)
				}
			case "privacy":
				d.preflight = func(context.Context, string, string) error { return ErrRecoveryPrivacy }
			case "changed-config":
				in.Transport.SSHDigest = strings.Repeat("1", 64)
			}
			var e error
			if kind == "public-platform" {
				if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
					t.Skip("public platform is supported")
				}
				_, e = RecoverRemote(context.Background(), in, r, r.Digest, true, true, true)
				if !errors.Is(e, ErrUnsupported) {
					t.Fatal(e)
				}
			} else {
				_, e = recoverRemote(context.Background(), in, r, r.Digest, true, true, kind != "missing-quiescence", d)
			}
			if e == nil || p.starts != 0 || p.controls != 0 {
				t.Fatalf("preflight contacted source: %v starts=%d controls=%d", e, p.starts, p.controls)
			}
		})
	}
}

func TestRemoteHelperEchoMismatchRefused(t *testing.T) {
	for _, field := range []string{"root", "policy", "paths", "caps", "helper"} {
		t.Run(field, func(t *testing.T) {
			in, _, d, p := remoteRetainedFixture(t)
			if field == "helper" {
				p.id.HelperDigest = strings.Repeat("2", 64)
			}
			p.mutate = func(r *collecthelper.Response) {
				if r.Capabilities != nil && field == "caps" {
					r.Capabilities.ZeroExitRequired = false
				}
				if r.Review == nil {
					return
				}
				switch field {
				case "root":
					r.Review.RootIdentity = "7:8:9"
				case "policy":
					r.Review.CurrentPolicyDigest = strings.Repeat("2", 64)
				case "paths":
					r.Review.ApprovedPaths = []string{"other"}
				}
			}
			preview, e := PreviewRemote(in)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = reviewRemote(context.Background(), in, preview.Digest, true, true, d); e == nil || p.starts != 0 {
				t.Fatal("accepted mismatched helper echo")
			}
		})
	}
}
