package coordinator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/transfer"
)

func planTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type planFixture struct {
	root     string
	m        handoff.Export
	ack      payload.Receipt
	expected transfer.Expected
	req      Request
}

// Only explicit owned retained records are constructed. No capture, original
// source tree, process, native root inspection, or hardware is involved.
func newPlanFixture(t *testing.T) planFixture {
	t.Helper()
	if !destination.SupportedPlatform() {
		t.Skip("fixture negotiation requires the current Linux capability producer")
	}
	tmp := os.Getenv("TMPDIR")
	physical, err := filepath.EvalSymlinks(tmp)
	if tmp == "" || err != nil || !filepath.IsAbs(tmp) || physical == "/tmp" || strings.HasPrefix(physical, "/tmp/") || physical == "/dev/shm" || strings.HasPrefix(physical, "/dev/shm/") {
		t.Skip("parent must supply verified disk-backed TMPDIR outside /tmp and /dev/shm")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("synthetic retained bytes\n")
	sum := sha256.Sum256(body)
	f := planFixture{root: root, m: handoff.Export{Contract: handoff.Contract, Version: 1,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222", Incarnation: "33333333-3333-4333-8333-333333333333",
		PolicyDigest: strings.Repeat("a", 64), Files: []handoff.File{{Path: "synthetic", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular}}}}
	op := filepath.Join(root, f.m.OperationID)
	retained := filepath.Join(op, "payload")
	files := filepath.Join(retained, "files")
	for _, dir := range []string{root, op, retained, files} {
		if dir != root {
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	digest, err := f.m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.expected = transfer.Expected{OperationID: f.m.OperationID, WorkspaceID: f.m.WorkspaceID, Incarnation: f.m.Incarnation, PolicyDigest: f.m.PolicyDigest, ManifestDigest: digest}
	f.ack = payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: f.m.OperationID, Directory: retained, ManifestDigest: digest, Files: 1, Bytes: int64(len(body))}
	records := map[string][]byte{
		filepath.Join(files, "000000.bin"):       body,
		filepath.Join(retained, "manifest.json"): planTestJSON(t, f.m),
		filepath.Join(retained, "ready.json"):    planTestJSON(t, f.ack),
		filepath.Join(op, "payload-result.json"): planTestJSON(t, struct {
			Receipt   payload.Receipt `json:"receipt"`
			Succeeded bool            `json:"succeeded"`
		}{f.ack, true}),
	}
	for name, data := range records {
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.req = Request{AttemptID: "44444444-4444-4444-8444-444444444444", ProfileDigest: strings.Repeat("b", 64),
		Peer: PeerIdentity{ID: "synthetic-peer", HelperDigest: strings.Repeat("c", 64)}, Root: destination.RootRef{Path: "/synthetic/remote", Identity: "0:1:2"},
		JournalRoot: filepath.Join(root, "journal-must-not-exist"), LocalRoots: []string{root}}
	return f
}

func (f planFixture) inspect(t *testing.T) *payload.Retained {
	t.Helper()
	r, err := payload.InspectRetained(context.Background(), f.root, f.ack, f.expected)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

type planPeer struct {
	t            *testing.T
	req          Request
	identities   int
	controls     []ControlRequest
	capabilities int
	driftAt      int
	caps         func(map[string]any)
	inspection   func(*helper.ReceiveResponse)
	result       func(*ControlResult)
	hook         func(context.Context, ControlRequest)
	err          error
}

func (p *planPeer) Identity(ctx context.Context) (PeerIdentity, error) {
	p.identities++
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 2*ControlTimeout {
		p.t.Fatal("identity context not bounded to preview")
	}
	id := p.req.Peer
	if p.driftAt == p.identities {
		id.HelperDigest = strings.Repeat("d", 64)
	}
	return id, nil
}

func (p *planPeer) Control(ctx context.Context, req ControlRequest) (ControlResult, error) {
	p.controls = append(p.controls, req)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > ControlTimeout {
		p.t.Fatal("control context not bounded")
	}
	if p.hook != nil {
		p.hook(ctx, req)
	}
	if p.err != nil {
		return ControlResult{}, p.err
	}
	result := ControlResult{EOF: true, Exit: helper.ProcessExit{Known: true}}
	switch req.Kind {
	case "capabilities":
		if req.Root != "" {
			p.t.Fatal("private metadata sent in capabilities control")
		}
		p.capabilities++
		var out bytes.Buffer
		if helper.Run(ctx, []string{"capabilities"}, nil, &out) != 0 {
			return ControlResult{}, errors.New("capability producer failed")
		}
		result.Output = out.Bytes()
		if p.caps != nil {
			var envelope map[string]any
			if err := json.Unmarshal(result.Output, &envelope); err != nil {
				p.t.Fatal(err)
			}
			p.caps(envelope["capabilities"].(map[string]any))
			result.Output = planTestJSON(p.t, envelope)
		}
	case "inspect-root":
		if req.Root != p.req.Root.Path {
			p.t.Fatal("unexpected remote path")
		}
		response := helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1, Disposition: "root_inspected", Inspection: &helper.RootInspection{
			Identity: p.req.Root.Identity, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}}
		if p.inspection != nil {
			p.inspection(&response)
		}
		result.Output = planTestJSON(p.t, response)
	default:
		p.t.Fatal("unexpected control", req)
	}
	if p.result != nil {
		p.result(&result)
	}
	return result, nil
}

func (p *planPeer) StartReceive(context.Context, destination.ReceiveApproval) (Session, error) {
	p.t.Fatal("preview attempted native execution")
	return nil, ErrQualification
}

func TestPreviewEnforcesAdvertisedReplyBytes(t *testing.T) {
	for _, kind := range []string{"capabilities", "inspection"} {
		t.Run(kind, func(t *testing.T) {
			f := newPlanFixture(t)
			source := f.inspect(t)
			peer := &planPeer{t: t, req: f.req}
			peer.caps = func(c map[string]any) {
				if kind == "capabilities" {
					c["max_response_bytes"] = 1
				} else {
					c["max_response_bytes"] = 2048
				}
			}
			peer.result = func(r *ControlResult) {
				if kind == "inspection" && peer.controls[len(peer.controls)-1].Kind == "inspect-root" {
					r.Output = append(r.Output, bytes.Repeat([]byte(" "), 4096)...)
				}
			}
			if plan, err := Preview(context.Background(), f.req, source, peer); !errors.Is(err, ErrNegotiation) || plan.Contract != "" {
				t.Fatalf("accepted reply over advertised cap: %+v %v", plan, err)
			}
		})
	}
}

// Observe only our tiny owned fixture, including metadata changes and additions.
func planSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	state := make(map[string]string)
	err := filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String() + info.ModTime().String()
		if !entry.IsDir() {
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			value += string(data)
		}
		state[name] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestPreviewMetadataFrozenAndRepeatable(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	before := planSnapshot(t, f.root)
	p := &planPeer{t: t, req: f.req}
	plan, err := Preview(context.Background(), f.req, r, p)
	if err != nil || ValidatePlan(plan) != nil {
		t.Fatal("preview failed", err)
	}
	if p.identities != 2 || p.capabilities != 1 || len(p.controls) != 2 || p.controls[1].Kind != "inspect-root" {
		t.Fatal("negotiation controls changed", p)
	}
	if plan.Disposition != "review_only" || plan.ExecutionQualification != "blocked_native_qualification" || plan.Source != r.Ref() || plan.PolicyDigest != f.m.PolicyDigest || plan.ManifestDigest != f.expected.ManifestDigest || plan.Files != 1 || plan.Bytes != f.ack.Bytes {
		t.Fatal("plan not bound to local source", plan)
	}
	canonical := plan
	canonical.Digest = ""
	sum := sha256.Sum256(planTestJSON(t, canonical))
	if plan.Digest != hex.EncodeToString(sum[:]) || len(planTestJSON(t, plan)) > MaxPlanBytes {
		t.Fatal("canonical digest or bound changed")
	}
	f.req.LocalRoots[0] = "/mutated"
	if plan.LocalRoots[0] != f.root {
		t.Fatal("request aliases plan")
	}
	request := PlanRequest(plan)
	request.LocalRoots[0] = "/mutated-again"
	if plan.LocalRoots[0] != f.root || ValidatePlan(plan) != nil {
		t.Fatal("rerun request aliases plan")
	}
	repeated, err := Preview(context.Background(), PlanRequest(plan), r, &planPeer{t: t, req: PlanRequest(plan)})
	if err != nil || !reflect.DeepEqual(repeated, plan) {
		t.Fatal("preview consumed source or changed plan", err)
	}
	if !reflect.DeepEqual(before, planSnapshot(t, f.root)) {
		t.Fatal("preview wrote source or journal")
	}
}

func TestPreviewRejectsRequestBeforeTransport(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	for name, change := range map[string]func(*Request){
		"attempt":             func(r *Request) { r.AttemptID = "not-uuid" },
		"operation-attempt":   func(r *Request) { r.AttemptID = f.m.OperationID },
		"workspace-attempt":   func(r *Request) { r.AttemptID = f.m.WorkspaceID },
		"incarnation-attempt": func(r *Request) { r.AttemptID = f.m.Incarnation },
		"profile":             func(r *Request) { r.ProfileDigest = "" },
		"peer-digest":         func(r *Request) { r.Peer.HelperDigest = strings.Repeat("A", 64) },
		"peer-id":             func(r *Request) { r.Peer.ID = "peer/unsafe" },
		"peer-id-bound":       func(r *Request) { r.Peer.ID = strings.Repeat("a", 65) },
		"root-path":           func(r *Request) { r.Root.Path = "/remote/../root" },
		"root-id":             func(r *Request) { r.Root.Identity = "0:0:1" },
		"journal":             func(r *Request) { r.JournalRoot = "relative" },
		"journal-clean":       func(r *Request) { r.JournalRoot += "/" },
		"journal-nul":         func(r *Request) { r.JournalRoot = "/bad\x00path" },
		"roots-nil":           func(r *Request) { r.LocalRoots = nil },
		"roots-bound":         func(r *Request) { r.LocalRoots = make([]string, 9) },
		"roots-relative":      func(r *Request) { r.LocalRoots = []string{"relative"} },
		"roots-portable":      func(r *Request) { r.LocalRoots = []string{"/bad\\path"} },
	} {
		t.Run(name, func(t *testing.T) {
			req := f.req
			change(&req)
			p := &planPeer{t: t, req: f.req}
			if _, err := Preview(context.Background(), req, r, p); err == nil || p.identities != 0 || len(p.controls) != 0 {
				t.Fatal("invalid request reached peer", err)
			}
		})
	}
	for _, source := range []*payload.Retained{nil, {}} {
		p := &planPeer{t: t, req: f.req}
		if _, err := Preview(context.Background(), f.req, source, p); err == nil || p.identities != 0 {
			t.Fatal("invalid retained source reached peer")
		}
	}
	req := f.req
	req.LocalRoots = []string{}
	if _, err := Preview(context.Background(), req, r, &planPeer{t: t, req: req}); err != nil {
		t.Fatal("explicit empty exclusions rejected", err)
	}
}

func TestPreviewRejectsCapabilityPolicyVersionsToolsAndLimits(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	for _, test := range []struct {
		field string
		value any
	}{
		{"transfer_version", 2}, {"manifest_contract", "other"}, {"verification_contract", "other"}, {"receive_contract", "other"},
		{"actual_eof_required", false}, {"destination_receive", false}, {"source_apply", true}, {"os", "darwin"}, {"arch", "386"},
		{"receive_qualification", "qualified"}, {"receive_qualification", "unsupported"},
		{"destination_policy_digest", strings.Repeat("d", 64)}, {"staging_policy_digest", strings.Repeat("e", 64)},
		{"max_manifest_bytes", 1}, {"max_manifest_bytes", handoff.MaxManifestBytes + 1}, {"max_files", 0}, {"max_files", handoff.MaxFiles + 1},
		{"max_file_bytes", 1}, {"max_file_bytes", handoff.MaxFileBytes + 1}, {"max_total_bytes", 1}, {"max_total_bytes", handoff.MaxTotalBytes + 1},
		{"max_response_bytes", 0}, {"max_response_bytes", helper.MaxResponseBytes + 1}, {"attempt_seconds", 0}, {"attempt_seconds", 901},
		{"commands", []string{"capabilities", "verify-stream", "inspect-root"}},
		{"commands", []string{"capabilities", "verify-stream", "inspect-root", "receive", "execute"}},
		{"commands", []string{"capabilities", "verify-stream", "receive", "receive"}},
		{"source_apply", nil},
	} {
		t.Run(test.field+"/"+string(planTestJSON(t, test.value)), func(t *testing.T) {
			p := &planPeer{t: t, req: f.req, caps: func(c map[string]any) { c[test.field] = test.value }}
			if plan, err := Preview(context.Background(), f.req, r, p); err == nil || plan.Digest != "" || len(p.controls) != 1 {
				t.Fatal("incompatible caps accepted or inspection attempted", err)
			}
		})
	}
	p := &planPeer{t: t, req: f.req, caps: func(c map[string]any) { delete(c, "source_apply") }}
	if _, err := Preview(context.Background(), f.req, r, p); err == nil {
		t.Fatal("missing false capability accepted")
	}
	// Positive limits may be smaller than local maxima, if this actual manifest fits.
	p = &planPeer{t: t, req: f.req, caps: func(c map[string]any) {
		c["max_files"] = 1
		c["max_file_bytes"], c["max_total_bytes"] = f.ack.Bytes, f.ack.Bytes
		c["max_manifest_bytes"] = len(planTestJSON(t, f.m))
	}}
	if _, err := Preview(context.Background(), f.req, r, p); err != nil {
		t.Fatal("exact actual manifest limits rejected", err)
	}
}

func TestPreviewRejectsControlAndInspectionDrift(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	for _, drift := range []int{1, 2} {
		p := &planPeer{t: t, req: f.req, driftAt: drift}
		if _, err := Preview(context.Background(), f.req, r, p); err == nil || (drift == 1 && len(p.controls) != 0) {
			t.Fatal("identity drift accepted", err)
		}
	}
	for name, change := range map[string]func(*ControlResult){
		"bound":        func(r *ControlResult) { r.Output = bytes.Repeat([]byte(" "), helper.MaxResponseBytes+1) },
		"eof":          func(r *ControlResult) { r.EOF = false },
		"unknown-exit": func(r *ControlResult) { r.Exit.Known = false },
		"exit":         func(r *ControlResult) { r.Exit.Code = 1 },
		"trailing":     func(r *ControlResult) { r.Output = append(r.Output, []byte("{}")...) },
	} {
		for _, phase := range []string{"capabilities", "inspect-root"} {
			t.Run(name+"/"+phase, func(t *testing.T) {
				p := &planPeer{t: t, req: f.req}
				p.result = func(r *ControlResult) {
					if p.controls[len(p.controls)-1].Kind == phase {
						change(r)
					}
				}
				if _, err := Preview(context.Background(), f.req, r, p); err == nil {
					t.Fatal("invalid control accepted")
				}
			})
		}
	}
	for name, change := range map[string]func(*helper.ReceiveResponse){
		"disposition":        func(r *helper.ReceiveResponse) { r.Disposition = "failed" },
		"missing":            func(r *helper.ReceiveResponse) { r.Inspection = nil },
		"identity":           func(r *helper.ReceiveResponse) { r.Inspection.Identity = "0:1:3" },
		"qualified":          func(r *helper.ReceiveResponse) { r.Inspection.BackingQualified = true },
		"destination-policy": func(r *helper.ReceiveResponse) { r.Inspection.DestinationPolicyDigest = strings.Repeat("e", 64) },
		"staging-policy":     func(r *helper.ReceiveResponse) { r.Inspection.StagingPolicyDigest = strings.Repeat("f", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Preview(context.Background(), f.req, r, &planPeer{t: t, req: f.req, inspection: change}); err == nil {
				t.Fatal("inspection drift accepted")
			}
		})
	}
	if _, err := Preview(context.Background(), f.req, r, &planPeer{t: t, req: f.req, err: errors.New("synthetic control failure")}); err == nil {
		t.Fatal("control error accepted")
	}
}

func TestPreviewContextBoundsAndCancellation(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	if _, err := Preview(nil, f.req, r, &planPeer{t: t, req: f.req}); err == nil {
		t.Fatal("nil context accepted")
	}
	for _, phase := range []string{"before", "capabilities", "inspect-root"} {
		ctx, cancel := context.WithCancel(context.Background())
		p := &planPeer{t: t, req: f.req}
		if phase == "before" {
			cancel()
		} else {
			p.hook = func(_ context.Context, req ControlRequest) {
				if req.Kind == phase {
					cancel()
				}
			}
		}
		plan, err := Preview(ctx, f.req, r, p)
		cancel()
		if !errors.Is(err, context.Canceled) || plan.Digest != "" || (phase == "before" && p.identities != 0) {
			t.Fatal("cancelled preview returned plan", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p := &planPeer{t: t, req: f.req, hook: func(child context.Context, _ ControlRequest) {
		parentDeadline, _ := ctx.Deadline()
		childDeadline, _ := child.Deadline()
		if childDeadline.After(parentDeadline) {
			t.Fatal("caller deadline extended")
		}
	}}
	if _, err := Preview(ctx, f.req, r, p); err != nil {
		t.Fatal(err)
	}
}

func TestValidatePlanClosedSemanticShape(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	plan, err := Preview(context.Background(), f.req, r, &planPeer{t: t, req: f.req})
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*SendPlan){
		"contract":          func(p *SendPlan) { p.Contract = "other" },
		"version":           func(p *SendPlan) { p.Version = 2 },
		"disposition":       func(p *SendPlan) { p.Disposition = "ready" },
		"qualification":     func(p *SendPlan) { p.ExecutionQualification = "qualified" },
		"source-path":       func(p *SendPlan) { p.Source.Path = "relative" },
		"source-id":         func(p *SendPlan) { p.Source.Identity = "0:1:2" },
		"operation-id":      func(p *SendPlan) { p.OperationID = p.WorkspaceID },
		"attempt-id":        func(p *SendPlan) { p.AttemptID = p.Incarnation },
		"manifest":          func(p *SendPlan) { p.ManifestDigest = "" },
		"policy":            func(p *SendPlan) { p.PolicyDigest = "" },
		"files":             func(p *SendPlan) { p.Files = -1 },
		"files-bound":       func(p *SendPlan) { p.Files = p.Capabilities.MaxFiles + 1 },
		"bytes":             func(p *SendPlan) { p.Bytes = -1 },
		"empty-bytes":       func(p *SendPlan) { p.Files = 0 },
		"bytes-bound":       func(p *SendPlan) { p.Bytes = p.Capabilities.MaxTotalBytes + 1 },
		"per-file-bound":    func(p *SendPlan) { p.Capabilities.MaxFileBytes = 1 },
		"inspection":        func(p *SendPlan) { p.Inspection.Identity = "0:1:3" },
		"qualified-backing": func(p *SendPlan) { p.Inspection.BackingQualified = true },
		"nil-roots":         func(p *SendPlan) { p.LocalRoots = nil },
		"path-bound":        func(p *SendPlan) { p.JournalRoot = "/" + strings.Repeat("a", handoff.MaxPathBytes) },
		"commands-bound":    func(p *SendPlan) { p.Capabilities.Commands = make([]string, 9) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := plan
			change(&bad)
			if _, err := PlanDigest(bad); err == nil || ValidatePlan(bad) == nil {
				t.Fatal("invalid semantic shape accepted")
			}
		})
	}
	changed := plan
	changed.ProfileDigest = strings.Repeat("f", 64)
	if ValidatePlan(changed) == nil {
		t.Fatal("digest did not bind profile")
	}
	changed.Digest = ""
	if digest, err := PlanDigest(changed); err != nil || digest == plan.Digest {
		t.Fatal("digest cannot be recomputed independently", err)
	}
	changed = plan
	changed.Capabilities.Commands = append([]string{}, plan.Capabilities.Commands...)
	changed.Capabilities.Commands[0] = "other"
	if plan.Capabilities.Commands[0] != "capabilities" || ValidatePlan(changed) == nil {
		t.Fatal("capability command mutation not detected")
	}
}

func TestFreshExecuteApprovalExactHandleBinding(t *testing.T) {
	f := newPlanFixture(t)
	r := f.inspect(t)
	plan, err := Preview(context.Background(), f.req, r, &planPeer{t: t, req: f.req})
	if err != nil {
		t.Fatal(err)
	}
	requested := ExecuteApproval{Confirmed: true, Quiescent: true, PlanDigest: plan.Digest, ProfileDigest: plan.ProfileDigest,
		Source: payload.ExportApproval{Confirmed: true, Quiescent: true, AcknowledgedLocalStart: true, RootRef: r.Ref(), Expected: f.expected,
			Source: handoff.Approval{Approved: true, Digest: f.m.PolicyDigest, Paths: []string{"synthetic"}}}}
	before := planSnapshot(t, f.root)
	grant, err := NewFreshExecuteApproval(plan, r, requested)
	if err != nil || grant.inspection != r {
		t.Fatal("fresh exact approval rejected", err)
	}
	requested.Source.Source.Paths[0] = "changed"
	if grant.Source.Source.Paths[0] != "synthetic" {
		t.Fatal("approval aliases caller paths")
	}
	for name, change := range map[string]func(*ExecuteApproval){
		"confirmation":    func(a *ExecuteApproval) { a.Confirmed = false },
		"quiescence":      func(a *ExecuteApproval) { a.Quiescent = false },
		"plan":            func(a *ExecuteApproval) { a.PlanDigest = strings.Repeat("e", 64) },
		"profile":         func(a *ExecuteApproval) { a.ProfileDigest = strings.Repeat("f", 64) },
		"source":          func(a *ExecuteApproval) { a.Source.AcknowledgedLocalStart = false },
		"source-identity": func(a *ExecuteApproval) { a.Source.RootRef.Identity = strings.Repeat("d", 64) },
		"source-manifest": func(a *ExecuteApproval) { a.Source.Expected.ManifestDigest = strings.Repeat("d", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := grant
			change(&bad)
			if _, err := NewFreshExecuteApproval(plan, r, bad); err == nil {
				t.Fatal("inexact consent accepted")
			}
		})
	}
	second := f.inspect(t)
	if second.Ref() != r.Ref() {
		t.Fatal("same retained snapshot changed ref")
	}
	if _, err := NewFreshExecuteApproval(plan, second, grant); err == nil {
		t.Fatal("grant rebound to another handle")
	}
	outerUnbound := grant
	outerUnbound.inspection = nil
	if _, err := NewFreshExecuteApproval(plan, second, outerUnbound); err == nil {
		t.Fatal("nested export grant rebound to another handle")
	}
	for _, change := range []func(*SendPlan){
		func(p *SendPlan) { p.Source.Identity = strings.Repeat("d", 64) },
		func(p *SendPlan) { p.ManifestDigest = strings.Repeat("d", 64) },
		func(p *SendPlan) { p.PolicyDigest = strings.Repeat("d", 64) },
		func(p *SendPlan) { p.Bytes++ },
	} {
		changed := plan
		change(&changed)
		changed.Digest, err = PlanDigest(changed)
		if err != nil {
			t.Fatal(err)
		}
		approval := grant
		approval.PlanDigest = changed.Digest
		if _, err := NewFreshExecuteApproval(changed, r, approval); err == nil {
			t.Fatal("approval accepted locally mismatched source plan")
		}
	}
	if _, err := NewFreshExecuteApproval(plan, nil, grant); err == nil {
		t.Fatal("nil source approved")
	}
	if _, err := Preview(context.Background(), f.req, r, &planPeer{t: t, req: f.req}); err != nil {
		t.Fatal("approval consumed source", err)
	}
	if !reflect.DeepEqual(before, planSnapshot(t, f.root)) {
		t.Fatal("approval or preview wrote source/journal")
	}
}
