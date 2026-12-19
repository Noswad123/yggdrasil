package worktree

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

const checkpointOperationID = "12345678-1234-4234-8234-123456789abc"

func TestCheckpointDecodeStrictJSON(t *testing.T) {
	valid := `{"version":1,"request_id":"r","action":"list","params":{}}`
	if _, err := DecodeRequest(strings.NewReader(valid)); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}
	cases := map[string]string{
		"duplicate top":       strings.Replace(valid, `"version":1`, `"version":1,"version":1`, 1),
		"escaped duplicate":   strings.Replace(valid, `"version":1`, `"version":1,"vers\u0069on":1`, 1),
		"case alias":          strings.Replace(valid, `"version":1`, `"VERSION":1`, 1),
		"case duplicate":      strings.Replace(valid, `"version":1`, `"version":1,"VERSION":2`, 1),
		"duplicate params":    strings.Replace(valid, `"params":{}`, `"params":{"limit":1,"limit":2}`, 1),
		"duplicate nested":    strings.Replace(valid, `"params":{}`, `"params":{"quiescence_ack":{"confirmed":true,"confirmed":false}}`, 1),
		"null envelope":       `null`,
		"null scalar":         strings.Replace(valid, `"version":1`, `"version":null`, 1),
		"null params":         strings.Replace(valid, `"params":{}`, `"params":null`, 1),
		"null nested":         strings.Replace(valid, `"params":{}`, `"params":{"limit":null}`, 1),
		"null optional":       strings.TrimSuffix(valid, "}") + `,"plan":null}`,
		"unknown envelope":    strings.TrimSuffix(valid, "}") + `,"unknown":true}`,
		"unknown expected":    strings.TrimSuffix(valid, "}") + `,"expected":{"unknown":true}}`,
		"unknown plan":        strings.TrimSuffix(valid, "}") + `,"plan":{"unknown":true}}`,
		"plan case alias":     strings.TrimSuffix(valid, "}") + `,"plan":{"VERSION":1}}`,
		"expected case alias": strings.TrimSuffix(valid, "}") + `,"expected":{"REPO_ID":"x"}}`,
		"lone high surrogate": strings.Replace(valid, `"r"`, `"\ud800"`, 1),
		"lone low surrogate":  strings.Replace(valid, `"r"`, `"\udfff"`, 1),
		"wrong version type":  strings.Replace(valid, `"version":1`, `"version":"1"`, 1),
		"wrong apply type":    strings.TrimSuffix(valid, "}") + `,"apply":"true"}`,
		"params array":        strings.Replace(valid, `"params":{}`, `"params":[]`, 1),
		"missing params":      `{"version":1,"request_id":"r","action":"list"}`,
		"empty request id":    strings.Replace(valid, `"request_id":"r"`, `"request_id":""`, 1),
		"spaced request id":   strings.Replace(valid, `"request_id":"r"`, `"request_id":"a b"`, 1),
		"long request id":     strings.Replace(valid, `"request_id":"r"`, `"request_id":"`+strings.Repeat("a", 129)+`"`, 1),
		"relative source":     strings.TrimSuffix(valid, "}") + `,"source_dir":"relative"}`,
		"oversize source":     strings.TrimSuffix(valid, "}") + `,"source_dir":"/` + strings.Repeat("a", MaxPathBytes) + `"}`,
		"trailing object":     valid + `{}`,
		"trailing scalar":     valid + `true`,
		"trailing garbage":    valid + `!`,
		"invalid UTF8":        strings.Replace(valid, `"r"`, "\"\xff\"", 1),
		"oversize":            valid + strings.Repeat(" ", MaxRequestBytes),
		"depth":               strings.Replace(valid, `"params":{}`, `"params":{"x":`+strings.Repeat("[", 33)+`0`+strings.Repeat("]", 33)+`}`, 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeRequest(strings.NewReader(raw)); err == nil {
				t.Fatal("malformed request accepted")
			}
		})
	}
	// Whitespace counts toward the byte budget but is otherwise valid JSON.
	if _, err := DecodeRequest(strings.NewReader(valid + strings.Repeat(" ", MaxRequestBytes-len(valid)))); err != nil {
		t.Fatalf("request at byte limit rejected: %v", err)
	}
	if _, err := DecodeRequest(checkpointReadError{}); err == nil {
		t.Fatal("reader error accepted")
	}
}

func TestCheckpointUnicodeEscapesWithoutLoss(t *testing.T) {
	for _, value := range []string{`"\ud83d\ude00"`, `"\\ud800"`, `"literal-�"`} {
		raw := `{"version":1,"request_id":"r","action":"open","params":{"path":` + value + `}}`
		if _, err := DecodeRequest(strings.NewReader(raw)); err != nil {
			t.Fatal("valid Unicode/escaped literal rejected", err)
		}
	}
	var params RemoveParams
	if strictJSON([]byte(`{"quiescence_ack":{"checkout_ref":"x","CONFIRMED":true}}`), &params) == nil {
		t.Fatal("nested field case alias accepted")
	}
}

type checkpointReadError struct{}

func (checkpointReadError) Read([]byte) (int, error) { return 0, errors.New("private read payload") }

func TestCheckpointCanonicalOperationIdentity(t *testing.T) {
	for _, id := range []string{checkpointOperationID, "12345678-1234-8234-b234-123456789abc"} {
		raw := `{"version":1,"request_id":"r","action":"create","params":{},"operation_id":"` + id + `"}`
		if _, err := DecodeRequest(strings.NewReader(raw)); err != nil {
			t.Fatalf("canonical UUID rejected: %v", err)
		}
	}
	for _, id := range []string{
		strings.ToUpper(checkpointOperationID), strings.ReplaceAll(checkpointOperationID, "-", ""),
		"{" + checkpointOperationID + "}", " " + checkpointOperationID,
		"00000000-0000-0000-0000-000000000000", "12345678-1234-9234-8234-123456789abc",
		"12345678-1234-4234-7234-123456789abc",
	} {
		raw := `{"version":1,"request_id":"r","action":"create","params":{},"operation_id":"` + id + `"}`
		if _, err := DecodeRequest(strings.NewReader(raw)); err == nil {
			t.Errorf("noncanonical UUID accepted: %q", id)
		}
	}
	a, err := NewOperationID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewOperationID()
	if err != nil || !uuidPattern.MatchString(a) || !uuidPattern.MatchString(b) || a == b || a[14] != '4' || b[14] != '4' {
		t.Fatal("operation allocation did not produce distinct canonical v4 UUIDs", err)
	}
}

func TestCheckpointDecodePreservesUnsupportedVersion(t *testing.T) {
	// A well-formed future version must reach Engine's unsupported_version path.
	raw := `{"version":2,"request_id":"future","action":"capabilities","params":{}}`
	req, err := DecodeRequest(strings.NewReader(raw))
	if err != nil || req.Version != 2 || req.RequestID != "future" {
		t.Fatalf("future envelope must survive decoding for structured refusal: req=%+v err=%v", req, err)
	}
}

func TestCheckpointResponseEnvelopeAndBounds(t *testing.T) {
	var out bytes.Buffer
	r := success(Request{RequestID: "read"})
	if err := EncodeResponse(&out, r); err != nil {
		t.Fatal(err)
	}
	if out.Len() > MaxResponseBytes || !bytes.HasSuffix(out.Bytes(), []byte{'\n'}) {
		t.Fatal("response is not bounded newline-terminated JSON")
	}
	d := json.NewDecoder(&out)
	var wire map[string]json.RawMessage
	if err := d.Decode(&wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"operation_id", "attempt_id", "owner_epoch"} {
		if string(wire[key]) != "null" {
			t.Errorf("pure read %s must be explicit null", key)
		}
	}
	if string(wire["contract"]) != `"ygg.worktree.v1"` || string(wire["version"]) != "1" || string(wire["request_id"]) != `"read"` {
		t.Fatal("incorrect response identity")
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		t.Fatal("encoder emitted more than one JSON value", err)
	}
	r.RequestID = strings.Repeat("x", MaxResponseBytes)
	out.Reset()
	if err := EncodeResponse(&out, r); err == nil || out.Len() != 0 {
		t.Fatal("oversize response was emitted, including partial bytes")
	}
	if err := EncodeResponse(checkpointWriteError{}, success(Request{})); err == nil {
		t.Fatal("writer failure suppressed")
	}
	for _, tc := range []struct {
		response Response
		want     int
	}{
		{success(Request{}), 0}, {Response{Disposition: "preview"}, 0},
		{failure(Request{}, "invalid_request", "safe"), 2},
		{failure(Request{}, "apply_unavailable", "safe"), 1},
	} {
		if got := ExitCode(tc.response); got != tc.want {
			t.Errorf("exit code = %d, want %d", got, tc.want)
		}
	}
}

type checkpointWriteError struct{}

func (checkpointWriteError) Write([]byte) (int, error) { return 0, errors.New("private write payload") }

func TestPublicRequestRequiresCompleteRawGuards(t *testing.T) {
	plan := Plan{Version: Version, Action: "operation.reconcile", OperationID: checkpointOperationID,
		OriginalIntentDigest: "intent", RepoID: "repo", SourceDir: "/source", InventoryRevision: "inventory", Warnings: []string{}, Digest: "digest"}
	req := Request{Version: Version, RequestID: "complete", Action: plan.Action, SourceDir: plan.SourceDir,
		Params: json.RawMessage(`{"mode":"observe"}`), Plan: &plan, Expected: &Expected{"repo", "inventory", "digest"}}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeRequest(bytes.NewReader(data)); err != nil {
		t.Fatal("complete raw guards rejected", err)
	}
	for guard, required := range map[string][]string{
		"plan":     {"version", "action", "operation_id", "original_intent_digest", "repo_id", "source_dir", "inventory_revision", "path", "warnings", "digest"},
		"expected": {"repo_id", "inventory_revision", "plan_digest"},
	} {
		for _, field := range required {
			t.Run(guard+"/"+field, func(t *testing.T) {
				var outer, nested map[string]json.RawMessage
				if json.Unmarshal(data, &outer) != nil || json.Unmarshal(outer[guard], &nested) != nil {
					t.Fatal("fixture JSON did not decode")
				}
				delete(nested, field)
				outer[guard], _ = json.Marshal(nested)
				incomplete, _ := json.Marshal(outer)
				if _, err := DecodeRequest(bytes.NewReader(incomplete)); err == nil {
					t.Fatal("missing required raw guard field accepted")
				}
			})
		}
	}
}
