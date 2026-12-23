package helper

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

// Fixtures deliberately do not marshal ReceiveResponse, StageWire, or receipts:
// producer tags/defaults must not silently define what these tests accept.
func receiveWireFixture(t *testing.T, nonempty bool) (handoff.Export, ReceiptExpectation, map[string]any) {
	t.Helper()
	m := handoff.Export{
		Contract: handoff.Contract, Version: 1,
		OperationID:  "11111111-1111-4111-8111-111111111111",
		WorkspaceID:  "22222222-2222-4222-8222-222222222222",
		Incarnation:  "33333333-3333-4333-8333-333333333333",
		PolicyDigest: strings.Repeat("a", 64), Files: []handoff.File{},
	}
	count, total := 0, int64(0)
	if nonempty {
		m.Files = []handoff.File{
			{Path: "empty", Size: 0, SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", Mode: handoff.Regular},
			{Path: "source", Size: 7, SHA256: strings.Repeat("c", 64), Mode: handoff.Executable},
		}
		count, total = 2, 7
	}
	digest, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	e := ReceiptExpectation{
		Transfer: transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID,
			Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: digest},
		DestinationPolicyDigest: strings.Repeat("d", 64), StagingPolicyDigest: strings.Repeat("e", 64),
	}
	wire := map[string]any{
		"contract": "ygg.handoff.receive-helper.v1", "version": 1, "disposition": "receiver_ready",
		"inspection": nil, "error": nil,
		"staging": map[string]any{
			"contract": "ygg.handoff.destination-stage.v1", "disposition": "receiver_ready",
			"namespace": "workspace-" + m.WorkspaceID, "creation": "created",
			"transfer": "verified", "publication": "acknowledged",
			"receipt": map[string]any{
				"contract": "ygg.handoff.workspace-receipt.v1", "version": 1, "disposition": "receiver_ready",
				"operation_id": m.OperationID, "workspace_id": m.WorkspaceID, "incarnation": m.Incarnation,
				"policy_digest": m.PolicyDigest, "manifest_digest": digest,
				"destination_policy_digest": e.DestinationPolicyDigest, "staging_policy_digest": e.StagingPolicyDigest,
				"files": count, "bytes": total,
			},
		},
	}
	return m, e, wire
}

func receiveWireJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func receiveWireStage(w map[string]any) map[string]any {
	return w["staging"].(map[string]any)
}

func receiveWireReceipt(w map[string]any) map[string]any {
	return receiveWireStage(w)["receipt"].(map[string]any)
}

func receiveWireUnknown(t *testing.T, receipt destination.WorkspaceReceipt, err error) {
	t.Helper()
	if receipt != (destination.WorkspaceReceipt{}) || err != ErrReceiveUnknown || err.Error() != "receive outcome unknown" {
		t.Fatalf("failure must return only an empty receipt and the generic sentinel: %#v, %v", receipt, err)
	}
}

func TestReceiveWireAcceptLocalManifest(t *testing.T) {
	for _, nonempty := range []bool{false, true} {
		t.Run(map[bool]string{false: "zero", true: "nonzero"}[nonempty], func(t *testing.T) {
			m, e, w := receiveWireFixture(t, nonempty)
			r, err := AcceptReceive(strings.NewReader(receiveWireJSON(t, w)), m, e, ProcessExit{Known: true})
			if err != nil || r.OperationID != m.OperationID || r.WorkspaceID != m.WorkspaceID || r.Incarnation != m.Incarnation || r.Files != len(m.Files) || r.Bytes != map[bool]int64{false: 0, true: 7}[nonempty] {
				t.Fatalf("independent fixture rejected or changed: %#v, %v", r, err)
			}
			if r.DestinationPolicyDigest != e.DestinationPolicyDigest || r.StagingPolicyDigest != e.StagingPolicyDigest || r.ManifestDigest != e.Transfer.ManifestDigest {
				t.Fatal("receipt no longer matches local expectation")
			}
		})
	}
}

func TestReceiveWireRejectMismatches(t *testing.T) {
	cases := []struct {
		level string
		key   string
		value any
	}{
		{"root", "contract", "other"}, {"root", "version", 2}, {"root", "disposition", "root_inspected"},
		{"root", "inspection", map[string]any{"identity": "0:1:2", "destination_policy_digest": strings.Repeat("d", 64), "staging_policy_digest": strings.Repeat("e", 64), "backing_qualified": false}},
		{"root", "error", map[string]any{"code": "native", "message": "/private/input"}},
		{"root", "staging", nil},
		{"stage", "contract", "other"}, {"stage", "disposition", "partial"},
		{"stage", "namespace", "workspace-other"}, {"stage", "namespace", "../workspace"},
		{"stage", "creation", "existing_workspace"}, {"stage", "transfer", "unverified"},
		{"stage", "publication", "publication_unknown"}, {"stage", "receipt", nil},
		{"receipt", "contract", "other"}, {"receipt", "version", 2}, {"receipt", "disposition", "partial"},
		{"receipt", "operation_id", "44444444-4444-4444-8444-444444444444"},
		{"receipt", "workspace_id", "44444444-4444-4444-8444-444444444444"},
		{"receipt", "incarnation", "44444444-4444-4444-8444-444444444444"},
		{"receipt", "policy_digest", strings.Repeat("f", 64)},
		{"receipt", "manifest_digest", strings.Repeat("f", 64)},
		{"receipt", "destination_policy_digest", strings.Repeat("f", 64)},
		{"receipt", "staging_policy_digest", strings.Repeat("f", 64)},
		{"receipt", "files", 0}, {"receipt", "files", 3}, {"receipt", "files", -1},
		{"receipt", "bytes", 0}, {"receipt", "bytes", 8}, {"receipt", "bytes", -1},
	}
	for _, tc := range cases {
		t.Run(tc.level+"/"+tc.key+"/"+receiveWireJSON(t, tc.value), func(t *testing.T) {
			m, e, w := receiveWireFixture(t, true)
			object := w
			if tc.level == "stage" {
				object = receiveWireStage(w)
			} else if tc.level == "receipt" {
				object = receiveWireReceipt(w)
			}
			object[tc.key] = tc.value
			r, err := AcceptReceive(strings.NewReader(receiveWireJSON(t, w)), m, e, ProcessExit{Known: true})
			receiveWireUnknown(t, r, err)
		})
	}
}

type receiveWireUnread struct{ reads int }

func (r *receiveWireUnread) Read([]byte) (int, error) {
	r.reads++
	return 0, errors.New("private native detail")
}

func TestReceiveWireValidateBeforeReading(t *testing.T) {
	changes := map[string]func(*handoff.Export, *ReceiptExpectation){
		"invalid manifest":     func(m *handoff.Export, _ *ReceiptExpectation) { m.Version = 0 },
		"local counts changed": func(m *handoff.Export, _ *ReceiptExpectation) { m.Files[1].Size++ },
		"operation": func(_ *handoff.Export, e *ReceiptExpectation) {
			e.Transfer.OperationID = "44444444-4444-4444-8444-444444444444"
		},
		"workspace": func(_ *handoff.Export, e *ReceiptExpectation) {
			e.Transfer.WorkspaceID = "44444444-4444-4444-8444-444444444444"
		},
		"incarnation": func(_ *handoff.Export, e *ReceiptExpectation) {
			e.Transfer.Incarnation = "44444444-4444-4444-8444-444444444444"
		},
		"policy":                func(_ *handoff.Export, e *ReceiptExpectation) { e.Transfer.PolicyDigest = strings.Repeat("f", 64) },
		"manifest":              func(_ *handoff.Export, e *ReceiptExpectation) { e.Transfer.ManifestDigest = strings.Repeat("f", 64) },
		"invalid identity":      func(_ *handoff.Export, e *ReceiptExpectation) { e.Transfer.OperationID = "not-an-id" },
		"destination empty":     func(_ *handoff.Export, e *ReceiptExpectation) { e.DestinationPolicyDigest = "" },
		"destination uppercase": func(_ *handoff.Export, e *ReceiptExpectation) { e.DestinationPolicyDigest = strings.Repeat("D", 64) },
		"staging short":         func(_ *handoff.Export, e *ReceiptExpectation) { e.StagingPolicyDigest = "abc" },
		"staging nonhex":        func(_ *handoff.Export, e *ReceiptExpectation) { e.StagingPolicyDigest = strings.Repeat("g", 64) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			m, e, _ := receiveWireFixture(t, true)
			change(&m, &e)
			in := new(receiveWireUnread)
			r, err := AcceptReceive(in, m, e, ProcessExit{Known: true})
			receiveWireUnknown(t, r, err)
			if in.reads != 0 {
				t.Fatal("untrusted input read before local validation")
			}
		})
	}
	for _, exit := range []ProcessExit{{}, {Code: 0}, {Code: 1}, {Known: true, Code: 1}, {Known: true, Code: -1}, {Known: true, Code: 255}} {
		m, e, w := receiveWireFixture(t, false)
		r, err := AcceptReceive(strings.NewReader(receiveWireJSON(t, w)), m, e, exit)
		receiveWireUnknown(t, r, err)
	}
}

func TestReceiveWireRequiredFields(t *testing.T) {
	for _, level := range []string{"root", "stage", "receipt", "inspection", "error"} {
		_, _, sample := receiveWireFixture(t, false)
		object := sample
		switch level {
		case "stage":
			object = receiveWireStage(sample)
		case "receipt":
			object = receiveWireReceipt(sample)
		case "inspection":
			object = map[string]any{"identity": "0:1:2", "destination_policy_digest": strings.Repeat("d", 64), "staging_policy_digest": strings.Repeat("e", 64), "backing_qualified": false}
		case "error":
			object = map[string]any{"code": "refused", "message": "Unavailable."}
		}
		for key := range object {
			for _, mutation := range []string{"missing", "null", "alias", "unknown", "duplicate", "array"} {
				t.Run(level+"/"+key+"/"+mutation, func(t *testing.T) {
					_, _, w := receiveWireFixture(t, false)
					var target map[string]any
					switch level {
					case "root":
						target = w
					case "stage":
						target = receiveWireStage(w)
					case "receipt":
						target = receiveWireReceipt(w)
					case "inspection", "error":
						target = make(map[string]any)
						for k, v := range object {
							target[k] = v
						}
						w["disposition"], w["staging"] = "refused", nil
						w[level] = target
					}
					value := target[key]
					// These are the only nullable wire slots.
					if mutation == "null" && (level == "root" && (key == "inspection" || key == "staging" || key == "error") || level == "stage" && key == "receipt") {
						return
					}
					if mutation == "missing" || mutation == "alias" {
						delete(target, key)
					}
					switch mutation {
					case "null":
						target[key] = nil
					case "alias":
						target[strings.ToUpper(key)] = value
					case "unknown":
						target["unknown_field"] = true
					case "array":
						target[key] = []any{}
					}
					text := receiveWireJSON(t, w)
					if mutation == "duplicate" {
						needle := receiveWireJSON(t, key) + ":" + receiveWireJSON(t, value)
						text = strings.Replace(text, needle, needle+","+needle, 1)
					}
					if result, err := DecodeReceiveResponse(strings.NewReader(text)); err != ErrReceiveUnknown || result.Contract != "" {
						t.Fatalf("malformed response accepted: %#v, %v", result, err)
					}
				})
			}
		}
	}
}

func TestReceiveWireFailureObservations(t *testing.T) {
	for _, disposition := range []string{"failed", "refused", "partial", "publication_unknown", "existing_workspace"} {
		t.Run(disposition, func(t *testing.T) {
			m, e, w := receiveWireFixture(t, true)
			w["disposition"] = disposition
			w["error"] = map[string]any{"code": "native", "message": "/private/native/details"}
			s := receiveWireStage(w)
			s["disposition"], s["publication"], s["receipt"] = disposition, "unknown", nil
			text := receiveWireJSON(t, w)
			decoded, err := DecodeReceiveResponse(strings.NewReader(text))
			if err != nil || decoded.Staging == nil || decoded.Staging.Receipt != nil || decoded.Error == nil || decoded.Error.Message != "/private/native/details" {
				t.Fatalf("failure observations lost: %#v, %v", decoded, err)
			}
			r, err := AcceptReceive(strings.NewReader(text), m, e, ProcessExit{Known: true})
			receiveWireUnknown(t, r, err)
			// Even a complete embedded receipt cannot turn a failure into an ACK.
			_, _, ready := receiveWireFixture(t, true)
			w["staging"], w["error"] = ready["staging"], nil
			r, err = AcceptReceive(strings.NewReader(receiveWireJSON(t, w)), m, e, ProcessExit{Known: true})
			receiveWireUnknown(t, r, err)
		})
	}
	_, _, w := receiveWireFixture(t, false)
	w["disposition"], w["staging"], w["error"] = "refused", nil, nil
	if _, err := DecodeReceiveResponse(strings.NewReader(receiveWireJSON(t, w))); err != nil {
		t.Fatal("explicit inactive null slots rejected", err)
	}
}

func TestReceiveWireRootInspection(t *testing.T) {
	changes := map[string]any{
		"identity": "0:0:2", "destination_policy_digest": strings.Repeat("D", 64),
		"staging_policy_digest": "bad", "backing_qualified": true,
	}
	for _, key := range []string{"", "identity", "destination_policy_digest", "staging_policy_digest", "backing_qualified"} {
		t.Run(key, func(t *testing.T) {
			m, e, w := receiveWireFixture(t, false)
			i := map[string]any{"identity": "0:1:abcdef", "destination_policy_digest": strings.Repeat("f", 64), "staging_policy_digest": strings.Repeat("a", 64), "backing_qualified": false}
			w["disposition"], w["inspection"], w["staging"] = "root_inspected", i, nil
			if key != "" {
				i[key] = changes[key]
			}
			text := receiveWireJSON(t, w)
			decoded, err := DecodeReceiveResponse(strings.NewReader(text))
			if key == "" {
				if err != nil || decoded.Inspection == nil || decoded.Inspection.BackingQualified {
					t.Fatalf("inspection rejected: %#v, %v", decoded, err)
				}
			} else if err != ErrReceiveUnknown {
				t.Fatal("invalid inspection accepted", err)
			}
			r, err := AcceptReceive(strings.NewReader(text), m, e, ProcessExit{Known: true})
			receiveWireUnknown(t, r, err)
		})
	}
	for _, identity := range []string{"", "1", "1:2", "1:2:3:4", "01:2:3", "0:1:0", "0:A:2", "-1:2:3", "0:10000000000000000:2"} {
		if receiveRootIdentity(identity) {
			t.Fatalf("invalid root identity accepted: %q", identity)
		}
	}
}

type receiveWireErrorReader struct{}

func (receiveWireErrorReader) Read([]byte) (int, error) {
	return 0, errors.New("/private native failure")
}

type receiveWireStalledReader struct{}

func (receiveWireStalledReader) Read([]byte) (int, error) { return 0, nil }

func TestReceiveWireFramingAndBounds(t *testing.T) {
	m, e, w := receiveWireFixture(t, false)
	good := receiveWireJSON(t, w)
	for end := 0; end < len(good); end++ {
		if _, err := DecodeReceiveResponse(strings.NewReader(good[:end])); err != ErrReceiveUnknown {
			t.Fatalf("truncated prefix %d accepted: %v", end, err)
		}
	}
	bad := []string{
		"", "null", "[]", "{}", good[:len(good)-1], good + "{}", good + " null", good + "x",
		strings.Replace(good, `"version":1`, `"version":1.0`, 1),
		strings.Replace(good, `"version":1`, `"version":1e0`, 1),
		strings.Replace(good, `"version":1`, `"version":9223372036854775808`, 1),
		strings.Replace(good, `"files":0`, `"files":0.5`, 1),
		strings.Replace(good, `"bytes":0`, `"bytes":9223372036854775808`, 1),
		strings.Replace(good, `"bytes":0`, `"bytes":"0"`, 1),
		strings.Replace(good, `"receiver_ready"`, `"\ud800"`, 1),
		strings.Replace(good, `"receiver_ready"`, "\"\xff\"", 1),
		good + strings.Repeat(" ", MaxResponseBytes-len(good)+1),
		strings.Repeat(" ", MaxResponseBytes+1) + good,
	}
	for i, text := range bad {
		if result, err := DecodeReceiveResponse(strings.NewReader(text)); err != ErrReceiveUnknown || result.Contract != "" {
			t.Fatalf("case %d accepted: %#v, %v", i, result, err)
		}
		r, err := AcceptReceive(strings.NewReader(text), m, e, ProcessExit{Known: true})
		receiveWireUnknown(t, r, err)
	}
	for _, text := range []string{good + "\n \t", strings.Repeat(" ", MaxResponseBytes-len(good)) + good, good + strings.Repeat(" ", MaxResponseBytes-len(good))} {
		if _, err := DecodeReceiveResponse(strings.NewReader(text)); err != nil {
			t.Fatal("valid bounded whitespace rejected", err)
		}
	}
	for _, in := range []io.Reader{nil, receiveWireErrorReader{}, receiveWireStalledReader{}, io.MultiReader(strings.NewReader(good), receiveWireErrorReader{}), io.MultiReader(strings.NewReader(good), receiveWireStalledReader{})} {
		r, err := AcceptReceive(in, m, e, ProcessExit{Known: true})
		receiveWireUnknown(t, r, err)
	}
}

func TestReceiveWireReceiptNullIsSerialized(t *testing.T) {
	data := receiveWireJSON(t, StageWire{})
	if !strings.Contains(data, `"receipt":null`) {
		t.Fatal("receipt must be a required nullable member")
	}
}
