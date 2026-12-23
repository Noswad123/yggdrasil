package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func capabilityWireFixture() map[string]any {
	return map[string]any{
		"contract": "ygg.handoff.helper.v1", "version": 1, "disposition": "capabilities", "verification": nil, "error": nil,
		"capabilities": map[string]any{
			"commands":         []string{"capabilities", "verify-stream", "inspect-root", "receive"},
			"transfer_version": 1, "manifest_contract": "ygg.handoff.v1", "verification_contract": "ygg.handoff.stream-verification.v1",
			"actual_eof_required": true, "destination_receive": true, "source_apply": false,
			"max_manifest_bytes": 8388608, "max_files": 20000, "max_file_bytes": 67108864, "max_total_bytes": 1073741824,
			"max_response_bytes": 65536, "attempt_seconds": 900, "os": "linux", "arch": "amd64",
			"receive_contract": "ygg.handoff.receive-helper.v1", "receive_qualification": "synthetic_only_native_pending",
			"destination_policy_digest": strings.Repeat("a", 64), "staging_policy_digest": strings.Repeat("b", 64),
		},
	}
}

func capabilityWireJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDecodeCapabilitiesComplete(t *testing.T) {
	wire := capabilityWireJSON(t, capabilityWireFixture())
	caps, err := DecodeCapabilities(strings.NewReader(wire))
	if err != nil || caps.SourceApply || !caps.DestinationReceive || len(caps.Commands) != 4 || caps.TransferVersion != 1 || caps.MaxFiles != 20000 {
		t.Fatalf("independent wire: %+v %v", caps, err)
	}
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"capabilities"}, nil, &out); code != 0 {
		t.Fatal("read-only capabilities failed", code)
	}
	if _, err := DecodeCapabilities(&out); err != nil {
		t.Fatal("actual producer rejected", err)
	}
	// Zero-valued required members must be present, not silently defaulted.
	w := capabilityWireFixture()
	c := w["capabilities"].(map[string]any)
	c["actual_eof_required"], c["max_files"] = false, 0
	if _, err := DecodeCapabilities(strings.NewReader(capabilityWireJSON(t, w))); err != nil {
		t.Fatal("decoder imposed coordinator compatibility policy", err)
	}
}

func TestDecodeCapabilitiesRequiredExactFields(t *testing.T) {
	for _, nested := range []bool{false, true} {
		base := capabilityWireFixture()
		fields := base
		if nested {
			fields = base["capabilities"].(map[string]any)
		}
		for name := range fields {
			for _, mutation := range []string{"missing", "null", "case", "duplicate"} {
				t.Run(name+"/"+mutation, func(t *testing.T) {
					w := capabilityWireFixture()
					f := w
					if nested {
						f = w["capabilities"].(map[string]any)
					}
					value := f[name]
					switch mutation {
					case "missing":
						delete(f, name)
					case "null":
						if name == "verification" || name == "error" {
							f[name] = map[string]any{}
						} else {
							f[name] = nil
						}
					case "case":
						delete(f, name)
						f[strings.ToUpper(name)] = value
					}
					wire := capabilityWireJSON(t, w)
					if mutation == "duplicate" {
						key := `"` + name + `":`
						wire = strings.Replace(wire, key, key+capabilityWireJSON(t, value)+","+key, 1)
					}
					if got, err := DecodeCapabilities(strings.NewReader(wire)); err == nil || !reflect.DeepEqual(got, Capabilities{}) {
						t.Fatalf("accepted %s: %+v %v", wire, got, err)
					}
				})
			}
		}
	}
}

func TestDecodeCapabilitiesBadEnvelopesAndCommands(t *testing.T) {
	for _, change := range []func(map[string]any){
		func(w map[string]any) { w["contract"] = "other" },
		func(w map[string]any) { w["version"] = 2 },
		func(w map[string]any) { w["disposition"] = "stream_verified" },
		func(w map[string]any) { w["extra"] = false },
	} {
		w := capabilityWireFixture()
		change(w)
		if _, err := DecodeCapabilities(strings.NewReader(capabilityWireJSON(t, w))); err == nil {
			t.Fatal("accepted bad envelope")
		}
	}
	for _, commands := range []any{
		nil, "receive", []any{nil}, []any{1}, []string{""}, []string{"receive", "receive"},
		[]string{"../receive"}, []string{"Receive"}, []string{"receive --root"}, []string{"-receive"},
		[]string{strings.Repeat("a", 65)}, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"},
	} {
		w := capabilityWireFixture()
		w["capabilities"].(map[string]any)["commands"] = commands
		if _, err := DecodeCapabilities(strings.NewReader(capabilityWireJSON(t, w))); err == nil {
			t.Fatalf("accepted commands: %#v", commands)
		}
	}
	wire := capabilityWireJSON(t, capabilityWireFixture())
	for _, bad := range []string{wire + "{}", wire + "x", wire[:len(wire)-1], strings.Replace(wire, `"source_apply":false`, `"source_apply":false,"source_apply":false`, 1)} {
		if _, err := DecodeCapabilities(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted malformed JSON")
		}
	}
}

type capabilityReader struct {
	data  []byte
	err   error
	reads int
}

func (r *capabilityReader) Read(p []byte) (int, error) {
	r.reads++
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestDecodeCapabilitiesActualEOFAndBound(t *testing.T) {
	wire := capabilityWireJSON(t, capabilityWireFixture())
	exact := wire + strings.Repeat(" ", MaxResponseBytes-len(wire))
	if _, err := DecodeCapabilities(strings.NewReader(exact)); err != nil {
		t.Fatal("exact byte limit rejected", err)
	}
	if _, err := DecodeCapabilities(strings.NewReader(exact + " ")); err == nil {
		t.Fatal("whitespace not counted")
	}
	for _, end := range []error{nil, errors.New("read failure"), io.ErrUnexpectedEOF} {
		r := &capabilityReader{data: []byte(wire), err: end}
		if _, err := DecodeCapabilities(r); err == nil {
			t.Fatal("accepted without actual EOF")
		}
		if end == nil && r.reads != 101 {
			t.Fatal("no-progress budget changed", r.reads)
		}
	}
	if _, err := DecodeCapabilities(nil); err == nil {
		t.Fatal("accepted nil reader")
	}
}
