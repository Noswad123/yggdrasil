package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/payload"
	"yggdrasil/internal/handoff/start"
)

const (
	collectTestOperation   = "11111111-1111-4111-8111-111111111111"
	collectTestWorkspace   = "22222222-2222-4222-8222-222222222222"
	collectTestIncarnation = "33333333-3333-4333-8333-333333333333"
	collectTestCapture     = "44444444-4444-4444-8444-444444444444"
	collectTestCheckout    = "55555555-5555-4555-8555-555555555555"
)

func collectTestFile(path, data, mode string) handoff.File {
	s := sha256.Sum256([]byte(data))
	return handoff.File{Path: path, Size: int64(len(data)), SHA256: hex.EncodeToString(s[:]), Mode: mode}
}

// Deliberately nonexistent paths: Preview must never inspect any of them.
func collectTestInputs() (Inputs, handoff.Export) {
	p := start.Profile{Contract: start.ProfileContract, Version: 1, ID: "fixture", Revision: 1, SourceDir: "/collect-offline/source", WorktreeParent: "/collect-offline/checkouts", OperationRoot: "/collect-offline/operations", LifecycleStateRoot: "/collect-offline/state", LifecycleDataRoot: "/collect-offline/data", Remote: start.Remote{SSHHost: "fixture-host", AddressFamily: "auto", Root: "/collect-offline/source"}, Policy: start.Policy{Paths: []string{"a.txt", "d.txt", "mode.txt"}, Excluded: []string{}}}
	policy, _ := p.PolicyDigest()
	base := handoff.Export{Contract: handoff.Contract, Version: 1, OperationID: collectTestOperation, WorkspaceID: collectTestWorkspace, Incarnation: collectTestIncarnation, PolicyDigest: policy, Files: []handoff.File{collectTestFile("a.txt", "old", handoff.Regular), collectTestFile("d.txt", "gone", handoff.Regular), collectTestFile("mode.txt", "run", handoff.Regular)}}
	bd, _ := base.Digest()
	c := handoff.Collection{Contract: handoff.Contract, Version: 1, OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: collectTestCapture, BaselineDigest: bd, Files: []handoff.File{collectTestFile("a.txt", "new", handoff.Regular), collectTestFile("m.txt", "add", handoff.Regular), collectTestFile("mode.txt", "run", handoff.Executable)}, Changes: []handoff.Change{{Path: "a.txt", Action: handoff.Modify}, {Path: "d.txt", Action: handoff.Delete}, {Path: "m.txt", Action: handoff.Add}, {Path: "mode.txt", Action: handoff.Modify}}}
	op := filepath.Join(p.OperationRoot, base.OperationID)
	r := start.LocalResult{Contract: "ygg.handoff.local-start.v1", Disposition: "local_ready", OperationID: base.OperationID, OperationPath: op, WorktreePath: filepath.Join(p.WorktreeParent, "handoff-"+base.OperationID), Git: "succeeded", Payload: "succeeded", LifecycleDisposition: "succeeded", PayloadReceipt: &payload.Receipt{Contract: "ygg.handoff.payload.v1", OperationID: base.OperationID, Directory: filepath.Join(op, "payload"), ManifestDigest: bd, Files: 3, Bytes: 10}}
	return Inputs{Profile: p, OperationID: base.OperationID, LocalReady: r, Policy: Policy{Contract: PolicyContract, Version: 1, ProfileID: p.ID, Revision: 2, Paths: []string{"a.txt", "d.txt", "m.txt", "mode.txt"}, Excluded: []string{}}, Collection: c, Stream: StreamRef{Path: "/collect-offline/input/stream", Identity: strings.Repeat("a", 64), Size: 123}, RecoveryRoot: "/collect-offline/recovery"}, base
}

func TestCollectPolicyClosed(t *testing.T) {
	in, _ := collectTestInputs()
	b, _ := json.Marshal(in.Policy)
	if _, err := DecodePolicy(b, in.Profile); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"contract", "version", "profile_id", "revision", "paths", "excluded"} {
		t.Run("missing-"+key, func(t *testing.T) {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(b, &fields)
			delete(fields, key)
			data, _ := json.Marshal(fields)
			if _, err := DecodePolicy(data, in.Profile); !errors.Is(err, ErrPolicy) {
				t.Fatal(err)
			}
		})
	}
	for name, data := range map[string][]byte{
		"unknown":   bytesReplaceLast(b, `,"unknown":0}`),
		"duplicate": bytesReplaceLast(b, `,"revision":2}`),
		"case":      []byte(strings.Replace(string(b), `"revision"`, `"Revision"`, 1)),
		"null":      []byte(strings.Replace(string(b), `"excluded":[]`, `"excluded":null`, 1)),
		"zero":      []byte(strings.Replace(string(b), `"revision":2`, `"revision":0`, 1)),
		"float":     []byte(strings.Replace(string(b), `"version":1`, `"version":1.0`, 1)),
		"trailing":  append(append([]byte{}, b...), []byte(` {}`)...),
		"bound":     []byte(strings.Repeat(" ", MaxPolicyBytes+1)),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodePolicy(data, in.Profile); !errors.Is(err, ErrPolicy) {
				t.Fatal(err)
			}
		})
	}
	for _, paths := range [][]string{nil, {}, {"a.txt", "a.txt"}, {"b.txt", "a.txt"}, {"A.txt", "a.txt"}, {"a", "a/b"}, {"../x"}} {
		p := in.Policy
		p.Paths = paths
		if err := p.Validate(in.Profile); !errors.Is(err, ErrPolicy) {
			t.Fatalf("paths %v: %v", paths, err)
		}
	}
	p := in.Policy
	p.Paths = []string{"src/a"}
	p.Excluded = []string{"src"}
	if err := p.Validate(in.Profile); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	p = in.Policy
	p.Paths = make([]string, handoff.MaxFiles+1)
	if err := p.Validate(in.Profile); !errors.Is(err, ErrBounds) {
		t.Fatal(err)
	}
	p = in.Policy
	p.ProfileID = "other"
	if err := p.Validate(in.Profile); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	before, _ := in.Profile.Digest()
	p = in.Policy
	p.Paths = []string{"new.txt"}
	_ = p.Validate(in.Profile)
	after, _ := in.Profile.Digest()
	if before != after {
		t.Fatal("policy validation mutated historical profile")
	}
}

func bytesReplaceLast(b []byte, suffix string) []byte { return []byte(string(b[:len(b)-1]) + suffix) }

func TestCollectOfflinePreviewAndApproval(t *testing.T) {
	in, _ := collectTestInputs()
	p, err := Preview(in)
	if err != nil || p.Disposition != "offline_preview" || p.SourceApplied || !p.NoSourceApplied || !p.UnverifiedLineage || !collectHash.MatchString(p.Digest) {
		t.Fatalf("%+v %v", p, err)
	}
	for name, change := range map[string]func(*Inputs){
		"policy":  func(i *Inputs) { i.Policy.Revision++ },
		"stream":  func(i *Inputs) { i.Stream.Identity = strings.Repeat("b", 64) },
		"machine": func(i *Inputs) { i.Profile.Remote.SSHHost = "other-host" },
		"root":    func(i *Inputs) { i.RecoveryRoot += "-new" },
	} {
		t.Run(name, func(t *testing.T) {
			copy := in
			change(&copy)
			next, err := Preview(copy)
			if err != nil || next.Digest == p.Digest {
				t.Fatal(err)
			}
		})
	}
	// Empty dependencies would panic if confirmation ever crossed the I/O boundary.
	for _, a := range []struct {
		digest     string
		ack, quiet bool
		want       error
	}{{"", true, true, ErrApproval}, {p.Digest, false, true, ErrApproval}, {p.Digest, true, false, ErrApproval}, {strings.Repeat("f", 64), true, true, ErrStale}} {
		r, err := recoverCollect(context.Background(), in, a.digest, a.ack, a.quiet, collectDeps{})
		if !errors.Is(err, a.want) || r.Disposition != "refused" || r.Recovery != nil {
			t.Fatalf("%+v %v", r, err)
		}
	}
	if _, err := recoverCollect(nil, in, p.Digest, true, true, collectDeps{}); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := recoverCollect(ctx, in, p.Digest, true, true, collectDeps{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		if r, err := Recover(context.Background(), in, p.Digest, true, true); !errors.Is(err, ErrUnsupported) || r.Recovery != nil {
			t.Fatalf("%+v %v", r, err)
		}
	}
	for _, root := range []string{in.Profile.SourceDir, filepath.Dir(in.Profile.SourceDir), in.Profile.WorktreeParent + "/sub", strings.ToUpper(in.Profile.OperationRoot)} {
		copy := in
		copy.RecoveryRoot = root
		if _, err := Preview(copy); err == nil {
			t.Fatal("overlapping recovery root accepted")
		}
	}
	copy := in
	copy.Stream.Path = in.Profile.SourceDir + "/stream"
	if _, err := Preview(copy); err == nil {
		t.Fatal("protected stream accepted")
	}
	copy = in
	copy.Collection.Files = make([]handoff.File, handoff.MaxFiles+1)
	if _, err := Preview(copy); err == nil {
		t.Fatal("unbounded collection accepted")
	}
}

func TestCollectReportAllRowsAndUnknownPrecedence(t *testing.T) {
	in, base := collectTestInputs()
	pd, _ := in.Policy.Digest(in.Profile)
	a := handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}
	obs := []handoff.Observation{{Path: "a.txt", State: handoff.Absent}, {Path: "d.txt", State: handoff.Unknown}, {Path: "m.txt", State: handoff.Present, File: &in.Collection.Files[1]}, {Path: "mode.txt", State: handoff.Present, File: &base.Files[2]}}
	r, err := buildCollectReport(base, in.Collection, a, obs, "")
	if !errors.Is(err, ErrUnknown) || r == nil || r.Unknown != 1 || r.Conflicts != 2 || r.Clean != 1 || len(r.Rows) != 4 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.Rows[0].Reason != "local_missing" || r.Rows[2].Reason != "local_exists" || r.SourceApplied {
		t.Fatal(r)
	}
	obs[3].Path = "wrong"
	if r, err := buildCollectReport(base, in.Collection, a, obs, ""); r != nil || !errors.Is(err, handoff.ErrInvalidObservation) {
		t.Fatalf("%+v %v", r, err)
	}
}
