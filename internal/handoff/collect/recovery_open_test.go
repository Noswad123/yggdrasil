package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func recoveryOpenSaved(t *testing.T, in Inputs, base handoff.Export, kind string) Result {
	t.Helper()
	pd, e := in.Policy.Digest(in.Profile)
	if e != nil {
		t.Fatal(e)
	}
	m, e := ReturnExport(RecoverySpec{base, in.Collection, handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}})
	if e != nil {
		t.Fatal(e)
	}
	md, e := m.Digest()
	if e != nil {
		t.Fatal(e)
	}
	rr := RecoveryReceipt{Contract: "ygg.handoff.recovery.v1", Disposition: "verified", OperationID: in.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, CaptureID: in.Collection.CaptureID, Directory: filepath.Join(in.RecoveryRoot, "collect-"+in.Collection.CaptureID), BaselineDigest: in.Collection.BaselineDigest, CollectionDigest: collectDigest(in.Collection), PolicyDigest: pd, ManifestDigest: md, Files: len(m.Files)}
	for _, f := range m.Files {
		rr.Bytes += f.Size
	}
	r := Result{Contract: "ygg.handoff.collect-result.v1", Version: 1, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, Recovery: &rr, Disposition: "recovery_verified_local_unknown"}
	if kind == "nil-review" {
		return r
	}
	old := map[string]handoff.File{}
	for _, f := range base.Files {
		old[f.Path] = f
	}
	obs := make([]handoff.Observation, len(in.Collection.Changes))
	for i, c := range in.Collection.Changes {
		o := handoff.Observation{Path: c.Path, State: handoff.Absent}
		if f, ok := old[c.Path]; ok {
			o.State = handoff.Present
			o.File = &f
		}
		obs[i] = o
	}
	switch kind {
	case "unknown":
		obs[0] = handoff.Observation{Path: obs[0].Path, State: handoff.Unknown}
	case "conflict":
		f := collectTestFile(obs[0].Path, "local", handoff.Regular)
		obs[0].File = &f
	}
	r.Review, e = buildCollectReport(base, in.Collection, handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}, obs, "")
	if e != nil && !errors.Is(e, ErrUnknown) && !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	switch kind {
	case "clean":
		r.Disposition = "recovery_verified_review_clean"
	case "conflict":
		r.Disposition = "recovery_verified_conflicts"
	}
	return r
}

func recoveryOpenEnvelope(t *testing.T, r Result, remote bool, code string) []byte {
	t.Helper()
	contract := "ygg.handoff.collect-cli.v1"
	if remote {
		contract = "ygg.handoff.collect-remote-cli.v1"
	}
	m := map[string]any{"contract": contract, "version": 1, "disposition": r.Disposition, "warning": "fixture evidence only", "preview": nil, "result": r, "error": nil}
	if remote {
		m["review"] = nil
	}
	if code != "" {
		m["error"] = map[string]string{"code": code, "message": "fixture post-verification status"}
	}
	b, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestRecoveryOpenDecodeSavedResults(t *testing.T) {
	in, base := collectTestInputs()
	for _, kind := range []string{"clean", "conflict", "unknown", "nil-review"} {
		for _, remote := range []bool{false, true} {
			r := recoveryOpenSaved(t, in, base, kind)
			code := ""
			if kind == "conflict" {
				code = "conflict"
			}
			if kind == "unknown" || kind == "nil-review" {
				code = "local_unknown"
			}
			data := recoveryOpenEnvelope(t, r, remote, code)
			got, e := DecodeCollectResult(bytes.NewReader(data))
			if e != nil || collectDigest(got) != collectDigest(r) {
				t.Fatalf("%s remote=%v: %v", kind, remote, e)
			}
		}
	}
	for _, code := range []string{"local_unknown", "canceled", "timeout", "bounds"} {
		r := recoveryOpenSaved(t, in, base, "nil-review")
		if _, e := DecodeCollectResult(bytes.NewReader(recoveryOpenEnvelope(t, r, true, code))); e != nil {
			t.Fatal(code, e)
		}
	}
}

func TestRecoveryOpenDecodeClosedSchema(t *testing.T) {
	in, base := collectTestInputs()
	r := recoveryOpenSaved(t, in, base, "clean")
	data := recoveryOpenEnvelope(t, r, false, "")
	plain, _ := json.Marshal(r)
	bad := map[string][]byte{
		"plain-result":       plain,
		"trailing":           append(append([]byte{}, data...), []byte(" {}")...),
		"oversize":           bytes.Repeat([]byte(" "), MaxApplyBytes+1),
		"duplicate-top":      []byte(strings.Replace(string(data), `"version":1`, `"version":1,"version":1`, 1)),
		"case-top":           []byte(strings.Replace(string(data), `"version":1`, `"Version":1`, 1)),
		"unknown-top":        bytesReplaceLast(data, `,"extra":0}`),
		"surrogate-value":    []byte(strings.Replace(string(data), "fixture evidence only", `\ud800`, 1)),
		"surrogate-key":      []byte(strings.Replace(string(data), `"warning"`, `"\ud800"`, 1)),
		"invalid-utf8":       []byte(strings.Replace(string(data), "fixture evidence only", string([]byte{0xff}), 1)),
		"preview-authority":  []byte(strings.Replace(string(data), `"preview":null`, `"preview":{}`, 1)),
		"case-result":        []byte(strings.Replace(string(data), `"source_applied":false`, `"Source_applied":false`, 1)),
		"missing-false":      []byte(strings.Replace(string(data), `"source_applied":false,`, "", 1)),
		"duplicate-nested":   []byte(strings.Replace(string(data), `"source_applied":false`, `"source_applied":false,"source_applied":false`, 1)),
		"unknown-nested":     []byte(strings.Replace(string(data), `"source_applied":false`, `"source_applied":false,"extra":0`, 1)),
		"null-rows":          []byte(strings.Replace(string(data), `"rows":[`, `"rows":null,"bad":[`, 1)),
		"missing-zero-count": []byte(strings.Replace(string(data), `"unknown":0,`, "", 1)),
		"missing-zero-size":  []byte(strings.Replace(string(data), `"size":3,`, "", 1)),
		"missing-null-file":  []byte(strings.Replace(string(data), `"baseline":null,`, "", 1)),
		"nonverified":        []byte(strings.Replace(string(data), `"disposition":"verified"`, `"disposition":"publication_unknown"`, 1)),
		"source-applied":     []byte(strings.Replace(string(data), `"source_applied":false`, `"source_applied":true`, 1)),
	}
	for _, key := range []string{"contract", "version", "disposition", "operation_id", "workspace_id", "incarnation", "capture_id", "directory", "baseline_digest", "collection_digest", "policy_digest", "manifest_digest", "files", "bytes"} {
		if key == "version" {
			continue
		}
		copy := r
		rr := *r.Recovery
		copy.Recovery = &rr
		var fields map[string]any
		b, _ := json.Marshal(copy)
		_ = json.Unmarshal(b, &fields)
		receipt := fields["recovery"].(map[string]any)
		delete(receipt, key)
		var envelope map[string]any
		_ = json.Unmarshal(data, &envelope)
		envelope["result"] = fields
		b, _ = json.Marshal(envelope)
		bad["missing-receipt-"+key] = b
	}
	for name, b := range bad {
		t.Run(name, func(t *testing.T) {
			if _, e := DecodeCollectResult(bytes.NewReader(b)); e == nil {
				t.Fatal("accepted invalid saved evidence")
			}
		})
	}
	unknown := recoveryOpenSaved(t, in, base, "nil-review")
	for _, code := range []string{"publication_unknown", "recovery", "receiver", "collect", "conflict", "storage", "local_ready"} {
		if _, e := DecodeCollectResult(bytes.NewReader(recoveryOpenEnvelope(t, unknown, true, code))); e == nil {
			t.Fatal("accepted", code)
		}
	}
	if _, e := DecodeCollectResult(bytes.NewReader(recoveryOpenEnvelope(t, r, false, "conflict"))); e == nil {
		t.Fatal("clean result with error")
	}
	if _, e := DecodeCollectResult(bytes.NewReader(recoveryOpenEnvelope(t, unknown, false, ""))); e == nil {
		t.Fatal("unknown result without nonzero-status evidence")
	}
	if _, e := DecodeCollectResult(nil); e == nil {
		t.Fatal("nil reader")
	}
}

func TestRecoveryOpenDecodeEarlyRows(t *testing.T) {
	in, base := collectTestInputs()
	r := recoveryOpenSaved(t, in, base, "clean")
	b, _ := json.Marshal(r)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(b, &fields)
	var report map[string]json.RawMessage
	_ = json.Unmarshal(fields["review"], &report)
	report["rows"] = []byte("[" + strings.Repeat("{},", handoff.MaxChanges) + "{}]")
	fields["review"], _ = json.Marshal(report)
	b, _ = json.Marshal(fields)
	var got Result
	if e := recoveryClosedDecode(b, &got); e == nil || got.Review != nil {
		t.Fatal("materialized invalid row inventory", e)
	}
}

func TestRecoveryOpenAdmissionNoIO(t *testing.T) {
	for _, acks := range [][2]bool{{false, false}, {false, true}, {true, false}} {
		if r, e := OpenRecovery(context.Background(), ApplyInputs{}, acks[0], acks[1]); r != nil || !errors.Is(e, ErrApplyApproval) {
			t.Fatal(r, e)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := OpenRecovery(ctx, ApplyInputs{}, true, true); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if _, e := OpenRecovery(nil, ApplyInputs{}, true, true); e == nil {
		t.Fatal("nil context")
	}
	in, base := collectTestInputs()
	r := recoveryOpenSaved(t, in, base, "clean")
	a := ApplyInputs{Profile: in.Profile, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, LocalReady: in.LocalReady, Policy: in.Policy, RecoveryRoot: in.RecoveryRoot, CollectResult: r}
	if e := ValidateApplyInputs(a); e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"no-saved-result", "no-receipt", "old-marker-only", "wrong-op", "wrong-capture", "wrong-directory", "applied", "partial", "policy", "root-alias", "rows-bound"} {
		copy := a
		result := a.CollectResult
		receipt := *result.Recovery
		result.Recovery = &receipt
		copy.CollectResult = result
		switch kind {
		case "no-saved-result", "old-marker-only":
			copy.CollectResult = Result{}
		case "no-receipt":
			copy.CollectResult.Recovery = nil
		case "wrong-op":
			copy.OperationID = collectTestCheckout
		case "wrong-capture":
			copy.CaptureID = collectTestCheckout
		case "wrong-directory":
			copy.CollectResult.Recovery.Directory += "-other"
		case "applied":
			copy.CollectResult.SourceApplied = true
		case "partial":
			copy.CollectResult.Recovery.Disposition = "partial"
		case "policy":
			copy.Policy.Revision = 0
		case "root-alias":
			copy.RecoveryRoot = copy.Profile.SourceDir
		case "rows-bound":
			report := *copy.CollectResult.Review
			report.Rows = make([]Row, handoff.MaxChanges+1)
			copy.CollectResult.Review = &report
		}
		if e := ValidateApplyInputs(copy); e == nil {
			t.Fatal("accepted", kind)
		}
	}
}

type recoveryOpenFailWriter struct{ n int }

func (w *recoveryOpenFailWriter) Write(p []byte) (int, error) {
	w.n++
	if len(p) > 0 {
		return 1, io.ErrClosedPipe
	}
	return 0, io.ErrClosedPipe
}
