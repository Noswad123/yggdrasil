package remotecollect

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

func TestOpenTransferExactPrefixAndNoPayloadReads(t *testing.T) {
	r := testRequest()
	for _, kind := range []string{"payload", "zero", "all-deleted"} {
		t.Run(kind, func(t *testing.T) {
			c := unchanged(r.Baseline, r.CaptureID)
			contents := map[string]string{"a": ""}
			switch kind {
			case "payload":
				contents["a"] = strings.Repeat("x", 256<<10)
				c.Files = []handoff.File{testFile("a", contents["a"])}
				c.Changes = []handoff.Change{{Path: "a", Action: handoff.Modify}}
			case "all-deleted":
				c.Files = []handoff.File{}
				c.Changes = []handoff.Change{{Path: "a", Action: handoff.Delete}}
			}
			wire, wantHeader := testEnvelope(t, r, c, contents)
			hb, _ := json.Marshal(wantHeader)
			plain := wire[len(Magic)+4+len(hb):]
			n := int(binary.BigEndian.Uint32(plain[len(transfer.Magic):]))
			// Whitespace/key formatting must survive replay, not be re-encoded.
			var pretty bytes.Buffer
			must(t, json.Indent(&pretty, plain[len(transfer.Magic)+4:len(transfer.Magic)+4+n], "", "  "))
			var raw bytes.Buffer
			raw.WriteString(transfer.Magic)
			must(t, binary.Write(&raw, binary.BigEndian, uint32(pretty.Len())))
			raw.Write(pretty.Bytes())
			prefixLen := raw.Len()
			raw.Write(plain[len(transfer.Magic)+4+n:])
			envelope := frameHeader(hb, raw.Bytes())
			for _, partial := range []bool{false, true} {
				in := &countedReader{in: bytes.NewReader(envelope)}
				var source io.Reader = in
				if partial {
					source = iotest.OneByteReader(source)
				}
				h, stream, err := OpenTransfer(context.Background(), source, testExpected(r), r.Baseline, r.CurrentApproval)
				must(t, err)
				if !reflect.DeepEqual(h, wantHeader) || in.n != len(Magic)+4+len(hb)+prefixLen {
					t.Fatal("header changed or payload/terminal read ahead", in.n)
				}
				got, err := io.ReadAll(stream)
				must(t, err)
				if !bytes.Equal(got, raw.Bytes()) {
					t.Fatal("original transport prefix lost")
				}
				m, err := handoff.ReturnedExport(r.Baseline, c, r.CurrentApproval)
				must(t, err)
				md, _ := m.Digest()
				_, err = transfer.Verify(context.Background(), bytes.NewReader(got), transfer.Expected{OperationID: m.OperationID, WorkspaceID: m.WorkspaceID, Incarnation: m.Incarnation, PolicyDigest: m.PolicyDigest, ManifestDigest: md})
				must(t, err)
			}
		})
	}
}

func TestOpenTransferStrictHeadersAndExpected(t *testing.T) {
	r := testRequest()
	wire, h := testEnvelope(t, r, unchanged(r.Baseline, r.CaptureID), nil)
	hb, _ := json.Marshal(h)
	plain := wire[len(Magic)+4+len(hb):]
	n := int(binary.BigEndian.Uint32(plain[len(transfer.Magic):]))
	mb := plain[len(transfer.Magic)+4 : len(transfer.Magic)+4+n]
	for name, mutate := range invalidJSONMutations() {
		t.Run(name, func(t *testing.T) {
			// Reuse capture-string mutations on the nested export's identity.
			bodyHeader := bytes.ReplaceAll(mb, []byte(`"operation_id"`), []byte(`"capture_id"`))
			bodyHeader = bytes.ReplaceAll(mutate(bodyHeader), []byte(`"capture_id"`), []byte(`"operation_id"`))
			for _, input := range [][]byte{frameHeader(mutate(hb), plain), frameHeader(hb, transferFrameForTest(bodyHeader))} {
				if _, stream, err := OpenTransfer(context.Background(), bytes.NewReader(input), testExpected(r), r.Baseline, r.CurrentApproval); err == nil || stream != nil {
					t.Fatal("malformed outer/nested header accepted")
				}
			}
		})
	}
	for _, field := range []string{"OperationID", "WorkspaceID", "Incarnation", "CaptureID", "BaselineDigest", "WorkspaceReceiptDigest", "CurrentPolicyDigest"} {
		e := testExpected(r)
		reflect.ValueOf(&e).Elem().FieldByName(field).SetString("invalid")
		in := &countedReader{in: bytes.NewReader(wire)}
		if _, _, err := OpenTransfer(context.Background(), in, e, r.Baseline, r.CurrentApproval); err == nil || in.n != 0 {
			t.Fatal("invalid expected metadata read input", field)
		}
	}
	for _, change := range []func(*Header){
		func(h *Header) { h.CaptureID = r.Baseline.OperationID },
		func(h *Header) { h.CurrentPolicyDigest = r.Baseline.PolicyDigest },
	} {
		x := h
		change(&x)
		b, _ := json.Marshal(x)
		if _, _, err := OpenTransfer(context.Background(), bytes.NewReader(frameHeader(b, plain)), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
			t.Fatal("unexpected capture or policy accepted")
		}
	}
	for cut := 0; cut < len(wire)-len(transfer.End); cut++ {
		if _, _, err := OpenTransfer(context.Background(), bytes.NewReader(wire[:cut]), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
			t.Fatal("truncated header accepted", cut)
		}
	}
	// Body truncation/trailing bytes belong to the unchanged consumer, not OpenTransfer.
	for _, body := range [][]byte{wire[:len(wire)-1], append(append([]byte{}, wire...), 'x')} {
		_, stream, err := OpenTransfer(context.Background(), bytes.NewReader(body), testExpected(r), r.Baseline, r.CurrentApproval)
		must(t, err)
		d, err := transfer.Open(context.Background(), stream, transfer.Expected{OperationID: r.Baseline.OperationID, WorkspaceID: r.Baseline.WorkspaceID, Incarnation: r.Baseline.Incarnation, PolicyDigest: r.CurrentApproval.Digest, ManifestDigest: h.ReturnManifestDigest})
		must(t, err)
		must(t, d.ReadFile(io.Discard))
		if _, err := d.Finish(); err == nil {
			t.Fatal("consumer accepted incomplete/trailing body")
		}
	}
}

func transferFrameForTest(manifest []byte) []byte {
	var b bytes.Buffer
	b.WriteString(transfer.Magic)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(manifest)))
	b.Write(manifest)
	return b.Bytes()
}

func TestOpenTransferRecordingAndNestedPreflightBounds(t *testing.T) {
	r := testRequest()
	wire, h := testEnvelope(t, r, unchanged(r.Baseline, r.CaptureID), nil)
	hb, _ := json.Marshal(h)
	plain := wire[len(Magic)+4+len(hb):]
	n := int(binary.BigEndian.Uint32(plain[len(transfer.Magic):]))
	mb := plain[len(transfer.Magic)+4 : len(transfer.Magic)+4+n]
	for _, size := range []uint32{0, handoff.MaxManifestBytes + 1, ^uint32(0)} {
		var p bytes.Buffer
		p.WriteString(transfer.Magic)
		must(t, binary.Write(&p, binary.BigEndian, size))
		if _, _, err := OpenTransfer(context.Background(), bytes.NewReader(frameHeader(hb, p.Bytes())), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
			t.Fatal("unbounded transfer manifest")
		}
	}
	for _, input := range [][]byte{
		frameHeader(bytes.Replace(hb, []byte(`"files":[`), []byte(`"files":[`+strings.Repeat(`{},`, 600_000)), 1), plain),
		frameHeader(hb, transferFrameForTest(bytes.Replace(mb, []byte(`"files":[`), []byte(`"files":[`+strings.Repeat(`{},`, 600_000)), 1))),
		frameHeader(bytes.Replace(hb, []byte(`"changes":[]`), []byte(`"changes":[`+strings.Repeat(`{},`, 599_999)+`{}]`), 1), plain),
	} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, _, err := OpenTransfer(context.Background(), bytes.NewReader(input), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
			t.Fatal("nested inventory preflight bypassed")
		}
		runtime.ReadMemStats(&after)
		if after.TotalAlloc-before.TotalAlloc > 24<<20 {
			t.Fatal("nested preflight materialized default-valued entries", after.TotalAlloc-before.TotalAlloc)
		}
	}
	// A tiny valid header must not allocate the maximum recording budget, and
	// a huge declared payload must not cause payload allocation or reads.
	c := unchanged(r.Baseline, r.CaptureID)
	c.Files = []handoff.File{testFile("a", "")}
	c.Files[0].Size = handoff.MaxFileBytes
	c.Changes = []handoff.Change{{Path: "a", Action: handoff.Modify}}
	m, err := handoff.ReturnedExport(r.Baseline, c, r.CurrentApproval)
	must(t, err)
	h = makeHeader(r, c, m)
	hb, _ = json.Marshal(h)
	mb, _ = json.Marshal(m)
	input := frameHeader(hb, transferFrameForTest(mb))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _, err = OpenTransfer(context.Background(), bytes.NewReader(input), testExpected(r), r.Baseline, r.CurrentApproval)
	runtime.ReadMemStats(&after)
	must(t, err)
	if after.TotalAlloc-before.TotalAlloc > 2<<20 {
		t.Fatal("tiny metadata allocated a maximum-size buffer or payload", after.TotalAlloc-before.TotalAlloc)
	}
	recorder := &recordingReader{in: failureReader{}}
	if _, err := recorder.Read(make([]byte, handoff.MaxManifestBytes+len(transfer.Magic)+5)); err == nil || cap(recorder.prefix) != 0 {
		t.Fatal("recording allocated beyond its hard cap")
	}
}
