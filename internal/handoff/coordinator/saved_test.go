package coordinator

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

func savedPlanFixture(t *testing.T) SendPlan {
	t.Helper()
	f := newPlanFixture(t)
	source := f.inspect(t)
	peer := &planPeer{t: t, req: f.req}
	plan, err := Preview(context.Background(), f.req, source, peer)
	if err != nil {
		t.Fatal(err)
	}
	before := planSnapshot(t, f.root)
	identities, controls := peer.identities, len(peer.controls)
	t.Cleanup(func() {
		if peer.identities != identities || len(peer.controls) != controls {
			t.Error("decoding contacted transport")
		}
		if !reflect.DeepEqual(before, planSnapshot(t, f.root)) {
			t.Error("decoding changed source or journal")
		}
	})
	return plan
}

func savedPlanRefused(t *testing.T, reader io.Reader, want error) {
	t.Helper()
	plan, err := DecodeSendPlan(reader)
	if err != want || !reflect.DeepEqual(plan, SendPlan{}) {
		t.Fatalf("got plan %+v, error %v; want zero plan, %v", plan, err, want)
	}
}

func TestDecodeSendPlanRoundTrip(t *testing.T) {
	plan := savedPlanFixture(t)
	for _, empty := range []bool{false, true} {
		if empty {
			plan.Files, plan.Bytes, plan.LocalRoots = 0, 0, []string{}
			var err error
			plan.Digest, err = PlanDigest(plan)
			if err != nil {
				t.Fatal(err)
			}
		}
		data := planTestJSON(t, plan)
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, data, "", "  "); err != nil {
			t.Fatal(err)
		}
		for _, encoded := range [][]byte{data, append(pretty.Bytes(), '\n')} {
			decoded, err := DecodeSendPlan(bytes.NewReader(encoded))
			if err != nil || !reflect.DeepEqual(decoded, plan) || ValidatePlan(decoded) != nil {
				t.Fatalf("round trip changed complete plan: %+v %v", decoded, err)
			}
		}
	}
}

func TestDecodeSendPlanRequiresEveryField(t *testing.T) {
	plan := savedPlanFixture(t)
	// Explicit zero counts, false booleans, and an empty array must remain
	// required even when omission would produce the same typed Go value.
	plan.Files, plan.Bytes, plan.LocalRoots = 0, 0, []string{}
	var err error
	plan.Digest, err = PlanDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	savedPlanRefused(t, bytes.NewReader(bytes.Replace(planTestJSON(t, plan), []byte(`"bytes":0`), []byte(`"bytes":-0`), 1)), ErrRequest)
	var object map[string]any
	d := json.NewDecoder(bytes.NewReader(planTestJSON(t, plan)))
	d.UseNumber()
	if err := d.Decode(&object); err != nil {
		t.Fatal(err)
	}
	var check func(map[string]any, string)
	check = func(fields map[string]any, path string) {
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		for _, key := range keys {
			value := fields[key]
			for _, kind := range []string{"omitted", "null", "case", "duplicate", "unknown"} {
				t.Run(path+key+"/"+kind, func(t *testing.T) {
					delete(fields, key)
					switch kind {
					case "null":
						fields[key] = nil
					case "case":
						fields[strings.ToUpper(key)] = value
					case "duplicate", "unknown":
						fields[key] = value
						fields["unexpected"] = value
					}
					data := planTestJSON(t, object)
					if kind == "duplicate" {
						data = bytes.Replace(data, []byte(`"unexpected":`), append(planTestJSON(t, key), ':'), 1)
					}
					delete(fields, strings.ToUpper(key))
					delete(fields, "unexpected")
					fields[key] = value
					savedPlanRefused(t, bytes.NewReader(data), ErrRequest)
				})
			}
			if nested, ok := value.(map[string]any); ok {
				check(nested, path+key+"/")
			}
		}
	}
	check(object, "")
}

func TestDecodeSendPlanRejectsNonClosedJSON(t *testing.T) {
	data := planTestJSON(t, savedPlanFixture(t))
	for name, input := range map[string][]byte{
		"empty":               nil,
		"null":                []byte("null"),
		"array":               []byte("[]"),
		"scalar":              []byte("true"),
		"empty-object":        []byte("{}"),
		"truncated":           data[:len(data)-1],
		"trailing-value":      append(append([]byte{}, data...), []byte(" {}")...),
		"trailing-junk":       append(append([]byte{}, data...), '!'),
		"envelope":            planTestJSON(t, map[string]any{"contract": "ygg.handoff.cli.v1", "version": 1, "disposition": "review_only", "plan": json.RawMessage(data)}),
		"envelope-null-error": planTestJSON(t, map[string]any{"plan": json.RawMessage(data), "error": nil}),
		"invalid-utf8":        bytes.Replace(data, []byte("synthetic-peer"), []byte{0xff}, 1),
		"high-surrogate":      bytes.Replace(data, []byte("synthetic-peer"), []byte(`\ud800`), 1),
		"low-surrogate":       bytes.Replace(data, []byte("synthetic-peer"), []byte(`\udc00`), 1),
		"bad-escape":          bytes.Replace(data, []byte("synthetic-peer"), []byte(`\uZZZZ`), 1),
		"null-array-element":  bytes.Replace(data, []byte(`"capabilities","verify-stream"`), []byte(`null,"verify-stream"`), 1),
		"wrong-type":          bytes.Replace(data, []byte(`"version":1`), []byte(`"version":"1"`), 1),
		"fraction":            bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1.0`), 1),
		"overflow":            bytes.Replace(data, []byte(`"version":1`), []byte(`"version":9223372036854775808`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			savedPlanRefused(t, bytes.NewReader(input), ErrRequest)
		})
	}
}

type savedPlanReader struct {
	data []byte
	err  error
	read int
}

func (r *savedPlanReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	r.read += n
	return n, nil
}

func TestDecodeSendPlanAcquisitionBounds(t *testing.T) {
	savedPlanRefused(t, nil, ErrRequest)
	data := planTestJSON(t, savedPlanFixture(t))
	for _, size := range []int{MaxPlanBytes - 1, MaxPlanBytes, MaxPlanBytes + 1, MaxPlanBytes * 2} {
		reader := &savedPlanReader{data: append(append([]byte{}, data...), bytes.Repeat([]byte(" "), size-len(data))...), err: io.EOF}
		if size <= MaxPlanBytes {
			if _, err := DecodeSendPlan(reader); err != nil {
				t.Fatalf("rejected %d bytes: %v", size, err)
			}
		} else {
			savedPlanRefused(t, reader, ErrRequest)
		}
		if reader.read != min(size, MaxPlanBytes+1) {
			t.Fatalf("read %d of %d bytes", reader.read, size)
		}
	}
	fault := errors.New("saved plan read failure")
	for _, input := range [][]byte{nil, data} {
		savedPlanRefused(t, &savedPlanReader{data: input, err: fault}, ErrRequest)
	}
}

func TestDecodeSendPlanStaleAndInvalidShape(t *testing.T) {
	plan := savedPlanFixture(t)
	for name, change := range map[string]func(*SendPlan){
		"digest":         func(p *SendPlan) { p.Digest = strings.Repeat("0", 64) },
		"profile":        func(p *SendPlan) { p.ProfileDigest = strings.Repeat("f", 64) },
		"contract":       func(p *SendPlan) { p.Contract = "other" },
		"negative-bytes": func(p *SendPlan) { p.Bytes = -1 },
		"qualified":      func(p *SendPlan) { p.Inspection.BackingQualified = true },
		"source":         func(p *SendPlan) { p.Source.Path = "relative" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := plan
			change(&bad)
			savedPlanRefused(t, bytes.NewReader(planTestJSON(t, bad)), ErrStale)
		})
	}
}
