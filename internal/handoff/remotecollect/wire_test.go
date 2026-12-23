package remotecollect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/transfer"
)

func testFile(path, data string) handoff.File {
	sum := sha256.Sum256([]byte(data))
	return handoff.File{Path: path, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular}
}

func testRequest() Request {
	b := handoff.Export{Contract: handoff.Contract, Version: handoff.Version,
		OperationID: "11111111-1111-4111-8111-111111111111", WorkspaceID: "22222222-2222-4222-8222-222222222222",
		Incarnation: "33333333-3333-4333-8333-333333333333", PolicyDigest: strings.Repeat("a", 64), Files: []handoff.File{testFile("a", "")}}
	d, _ := b.Digest()
	receipt := destination.WorkspaceReceipt{Contract: "ygg.handoff.workspace-receipt.v1", Version: 1, Disposition: "receiver_ready",
		OperationID: b.OperationID, WorkspaceID: b.WorkspaceID, Incarnation: b.Incarnation, PolicyDigest: b.PolicyDigest, ManifestDigest: d,
		DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest(), Files: 1, Bytes: 0}
	return Request{Root: destination.RootRef{Path: "/owned/root", Identity: "1:2:3"}, Baseline: b, Receipt: receipt,
		CaptureID: "44444444-4444-4444-8444-444444444444", CurrentApproval: handoff.Approval{Approved: true, Digest: strings.Repeat("b", 64), Paths: []string{"a", "new"}},
		Excluded: []string{}, Confirmed: true, AcknowledgedWorkspace: true, Quiescent: true}
}

func testExpected(r Request) Expected {
	d, _ := r.Baseline.Digest()
	rd, _ := destination.WorkspaceReceiptDigest(r.Baseline, r.Receipt)
	return Expected{OperationID: r.Baseline.OperationID, WorkspaceID: r.Baseline.WorkspaceID, Incarnation: r.Baseline.Incarnation,
		CaptureID: r.CaptureID, BaselineDigest: d, WorkspaceReceiptDigest: rd, CurrentPolicyDigest: r.CurrentApproval.Digest}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testEnvelope(t *testing.T, r Request, c handoff.Collection, contents map[string]string) ([]byte, Header) {
	t.Helper()
	m, err := handoff.ReturnedExport(r.Baseline, c, r.CurrentApproval)
	must(t, err)
	h := makeHeader(r, c, m)
	var out bytes.Buffer
	must(t, writeHeader(context.Background(), &out, h))
	must(t, transfer.Encode(context.Background(), &out, m, func(f handoff.File) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(contents[f.Path])), nil
	}))
	return out.Bytes(), h
}

func frameHeader(b, suffix []byte) []byte {
	var out bytes.Buffer
	out.WriteString(Magic)
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	out.Write(n[:])
	out.Write(b)
	out.Write(suffix)
	return out.Bytes()
}

func TestWireRoundTripDefensiveCopiesAndEOF(t *testing.T) {
	r := testRequest()
	c := unchanged(r.Baseline, r.CaptureID)
	c.Files = []handoff.File{testFile("a", ""), testFile("new", "payload")}
	c.Changes = []handoff.Change{{Path: "new", Action: handoff.Add}}
	b, h := testEnvelope(t, r, c, map[string]string{"a": "", "new": "payload"})
	d, err := Open(context.Background(), bytes.NewReader(b), testExpected(r), r.Baseline, r.CurrentApproval)
	must(t, err)
	hc := d.Header()
	hc.Collection.Files[0].Path = "mutated"
	cc := d.Collection()
	cc.Changes[0].Path = "mutated"
	m := d.Manifest()
	m.Files[0].Path = "mutated"
	if !reflect.DeepEqual(d.Header(), h) || d.Manifest().PolicyDigest != r.CurrentApproval.Digest {
		t.Fatal("mutable decoder metadata")
	}
	must(t, d.ReadFile(io.Discard))
	var out bytes.Buffer
	must(t, d.ReadFile(&out))
	if out.String() != "payload" {
		t.Fatal("wrong payload")
	}
	v, err := d.Finish()
	must(t, err)
	if v.Contract != VerificationContract || v.Disposition != "capture_stream_verified" || v.CaptureID != r.CaptureID || v.HeaderDigest != canonicalDigest(h) || v.Transfer.Disposition != "stream_verified" {
		t.Fatalf("wrong verification: %+v", v)
	}
	if _, err := d.Finish(); err != ErrState {
		t.Fatal("finish reusable")
	}
	if d.ReadFile(io.Discard) != ErrState {
		t.Fatal("read after finish")
	}
	for _, suffix := range [][]byte{[]byte("x"), []byte("{}"), b} {
		d, err := Open(context.Background(), bytes.NewReader(append(append([]byte{}, b...), suffix...)), testExpected(r), r.Baseline, r.CurrentApproval)
		must(t, err)
		must(t, d.ReadFile(io.Discard))
		must(t, d.ReadFile(io.Discard))
		if v, err := d.Finish(); err == nil || v != (Verified{}) {
			t.Fatal("trailing bytes verified")
		}
	}
}

type countedReader struct {
	in *bytes.Reader
	n  int
}

func (r *countedReader) Read(b []byte) (int, error) { n, err := r.in.Read(b); r.n += n; return n, err }

func TestWireExactReadsAndTrustedExpectedBeforeIO(t *testing.T) {
	r := testRequest()
	c := unchanged(r.Baseline, r.CaptureID)
	b, _ := testEnvelope(t, r, c, nil)
	in := &countedReader{in: bytes.NewReader(b)}
	d, err := Open(context.Background(), in, testExpected(r), r.Baseline, r.CurrentApproval)
	must(t, err)
	if in.n != len(b)-len(transfer.End) {
		t.Fatal("header read ahead into stream terminal")
	}
	must(t, d.ReadFile(io.Discard))
	_, err = d.Finish()
	must(t, err)
	for _, field := range []string{"OperationID", "WorkspaceID", "Incarnation", "CaptureID", "BaselineDigest", "WorkspaceReceiptDigest", "CurrentPolicyDigest"} {
		t.Run(field, func(t *testing.T) {
			e := testExpected(r)
			reflect.ValueOf(&e).Elem().FieldByName(field).SetString("invalid")
			in := &countedReader{in: bytes.NewReader(b)}
			if _, err := Open(context.Background(), in, e, r.Baseline, r.CurrentApproval); err == nil || in.n != 0 {
				t.Fatal("invalid trusted expected consumed input")
			}
		})
	}
}

func TestWireTamperPoisonAndBounds(t *testing.T) {
	r := testRequest()
	b, h := testEnvelope(t, r, unchanged(r.Baseline, r.CaptureID), nil)
	headerBytes, _ := json.Marshal(h)
	suffix := b[len(Magic)+4+len(headerBytes):]
	for n := 0; n < reflect.TypeOf(h).NumField()-1; n++ {
		name := reflect.TypeOf(h).Field(n).Name
		t.Run(name, func(t *testing.T) {
			x := h
			v := reflect.ValueOf(&x).Elem().Field(n)
			if v.Kind() == reflect.String {
				v.SetString(v.String() + "0")
			} else {
				v.SetInt(2)
			}
			data, _ := json.Marshal(x)
			if _, err := Open(context.Background(), bytes.NewReader(frameHeader(data, suffix)), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
				t.Fatal("tampered header accepted")
			}
		})
	}
	for name, mutate := range invalidJSONMutations() {
		t.Run(name, func(t *testing.T) {
			if _, err := Open(context.Background(), bytes.NewReader(frameHeader(mutate(headerBytes), suffix)), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
				t.Fatal("invalid header accepted")
			}
		})
	}
	for _, size := range []uint32{0, MaxHeaderBytes + 1, ^uint32(0)} {
		var framed bytes.Buffer
		framed.WriteString(Magic)
		must(t, binary.Write(&framed, binary.BigEndian, size))
		if _, err := Open(context.Background(), &framed, testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
			t.Fatal("bad length accepted")
		}
	}
	tooMany := bytes.Replace(headerBytes, []byte(`"files":[`), []byte(`"files":[`+strings.Repeat(`{},`, handoff.MaxFiles)), 1)
	if _, err := Open(context.Background(), bytes.NewReader(frameHeader(tooMany, suffix)), testExpected(r), r.Baseline, r.CurrentApproval); err == nil {
		t.Fatal("oversized inventory accepted")
	}
	for _, fault := range []string{"early-finish", "nil-sink", "extra-read", "bad-footer", "truncated", "EOF-error"} {
		t.Run(fault, func(t *testing.T) {
			data := append([]byte{}, b...)
			if fault == "bad-footer" {
				data[len(data)-1] ^= 1
			}
			if fault == "truncated" {
				data = data[:len(data)-1]
			}
			var in io.Reader = bytes.NewReader(data)
			if fault == "EOF-error" {
				in = io.MultiReader(in, failureReader{})
			}
			d, err := Open(context.Background(), in, testExpected(r), r.Baseline, r.CurrentApproval)
			must(t, err)
			switch fault {
			case "early-finish":
				_, err = d.Finish()
			case "nil-sink":
				err = d.ReadFile(nil)
			case "extra-read":
				must(t, d.ReadFile(io.Discard))
				err = d.ReadFile(io.Discard)
			default:
				must(t, d.ReadFile(io.Discard))
				_, err = d.Finish()
			}
			if err == nil {
				t.Fatal("fault verified")
			}
			if d.ReadFile(io.Discard) != ErrState {
				t.Fatal("failure did not poison")
			}
			if _, err := d.Finish(); err != ErrState {
				t.Fatal("failed decoder finished")
			}
		})
	}
}

type failureReader struct{}

func (failureReader) Read([]byte) (int, error) { return 0, errors.New("private diagnostic /secret") }

type mutatingReader struct {
	io.Reader
	once func()
}

func (r *mutatingReader) Read(b []byte) (int, error) {
	if r.once != nil {
		f := r.once
		r.once = nil
		f()
	}
	return r.Reader.Read(b)
}

func TestWireSnapshotsTrustedInputsBeforeReading(t *testing.T) {
	r := testRequest()
	b, _ := testEnvelope(t, r, unchanged(r.Baseline, r.CaptureID), nil)
	e := testExpected(r)
	in := &mutatingReader{Reader: bytes.NewReader(b), once: func() { r.Baseline.Files[0].Path = "changed"; r.CurrentApproval.Paths[0] = "revoked" }}
	d, err := Open(context.Background(), in, e, r.Baseline, r.CurrentApproval)
	must(t, err)
	must(t, d.ReadFile(io.Discard))
	_, err = d.Finish()
	must(t, err)
}

func invalidJSONMutations() map[string]func([]byte) []byte {
	return map[string]func([]byte) []byte{
		"duplicate": func(b []byte) []byte { return append([]byte(`{"version":1,`), b[1:]...) },
		"case":      func(b []byte) []byte { return bytes.Replace(b, []byte(`"version"`), []byte(`"Version"`), 1) },
		"null":      func(b []byte) []byte { return bytes.Replace(b, []byte(`"version":1`), []byte(`"version":null`), 1) },
		"unknown":   func(b []byte) []byte { return append([]byte(`{"unknown":0,`), b[1:]...) },
		"trailing":  func(b []byte) []byte { return append(append([]byte{}, b...), []byte(` {}`)...) },
		"surrogate": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"capture_id":"`), []byte(`"capture_id":"\ud800`), 1)
		},
		"utf8": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"capture_id":"`), []byte{'"', 'c', 'a', 'p', 't', 'u', 'r', 'e', '_', 'i', 'd', '"', ':', '"', 0xff}, 1)
		},
	}
}

// Remove each field recursively, including required zero file sizes/counts.
func assertRequired(t *testing.T, b []byte, reject func([]byte) bool) {
	t.Helper()
	var walk func([]byte, []string)
	walk = func(original []byte, path []string) {
		var root any
		must(t, json.Unmarshal(original, &root))
		var node any = root
		for _, p := range path {
			if p == "[]" {
				node = node.([]any)[0]
			} else {
				node = node.(map[string]any)[p]
			}
		}
		object, ok := node.(map[string]any)
		if !ok {
			return
		}
		for key, value := range object {
			delete(object, key)
			data, _ := json.Marshal(root)
			if !reject(data) {
				t.Fatalf("missing required %v.%s accepted", path, key)
			}
			object[key] = value
			switch v := value.(type) {
			case map[string]any:
				walk(original, append(append([]string{}, path...), key))
			case []any:
				if len(v) > 0 {
					if _, ok := v[0].(map[string]any); ok {
						walk(original, append(append([]string{}, path...), key, "[]"))
					}
				}
			}
		}
	}
	walk(b, nil)
}

func TestHeaderEveryFieldRequired(t *testing.T) {
	r := testRequest()
	c := unchanged(r.Baseline, r.CaptureID)
	c.Files = append([]handoff.File{}, c.Files...)
	c.Files = append(c.Files, testFile("new", "new"))
	c.Changes = []handoff.Change{{Path: "new", Action: handoff.Add}}
	b, h := testEnvelope(t, r, c, map[string]string{"new": "new"})
	header, _ := json.Marshal(h)
	suffix := b[len(Magic)+4+len(header):]
	assertRequired(t, header, func(data []byte) bool {
		_, err := Open(context.Background(), bytes.NewReader(frameHeader(data, suffix)), testExpected(r), r.Baseline, r.CurrentApproval)
		return err != nil
	})
}

func TestWirePayloadManifestAndCollectionTamper(t *testing.T) {
	r := testRequest()
	c := unchanged(r.Baseline, r.CaptureID)
	c.Files = []handoff.File{testFile("a", "payload")}
	c.Changes = []handoff.Change{{Path: "a", Action: handoff.Modify}}
	b, h := testEnvelope(t, r, c, map[string]string{"a": "payload"})
	data, _ := json.Marshal(h)
	suffix := b[len(Magic)+4+len(data):]
	for _, fault := range []string{"payload", "transfer-manifest", "delta-omitted", "unapproved-inventory", "capture-substitution", "collection-alias"} {
		t.Run(fault, func(t *testing.T) {
			changed := append([]byte{}, b...)
			switch fault {
			case "payload":
				changed[len(changed)-len(transfer.End)-1] ^= 1
			case "transfer-manifest":
				changed = frameHeader(data, bytes.Replace(suffix, []byte(r.CurrentApproval.Digest), []byte(strings.Repeat("c", 64)), 1))
			case "delta-omitted":
				x := h
				x.Collection = cloneCollection(h.Collection)
				x.Collection.Changes = []handoff.Change{}
				x.CollectionDigest = canonicalDigest(x.Collection)
				raw, _ := json.Marshal(x)
				changed = frameHeader(raw, suffix)
			case "unapproved-inventory":
				x := h
				x.Collection = cloneCollection(h.Collection)
				x.Collection.Files[0].Path = "unapproved"
				x.Collection.Changes = []handoff.Change{{Path: "a", Action: handoff.Delete}, {Path: "unapproved", Action: handoff.Add}}
				x.CollectionDigest = canonicalDigest(x.Collection)
				raw, _ := json.Marshal(x)
				changed = frameHeader(raw, suffix)
			case "capture-substitution":
				x := h
				x.CaptureID = "55555555-5555-4555-8555-555555555555"
				x.Collection = cloneCollection(h.Collection)
				x.Collection.CaptureID = x.CaptureID
				x.CollectionDigest = canonicalDigest(x.Collection)
				raw, _ := json.Marshal(x)
				changed = frameHeader(raw, suffix)
			case "collection-alias":
				raw := bytes.Replace(data, []byte(`"collection":`), []byte(`"Collection":`), 1)
				changed = frameHeader(raw, suffix)
			}
			d, err := Open(context.Background(), bytes.NewReader(changed), testExpected(r), r.Baseline, r.CurrentApproval)
			if err != nil {
				return
			}
			if err := d.ReadFile(io.Discard); err != nil {
				return
			}
			if _, err := d.Finish(); err == nil {
				t.Fatal("tampered stream verified")
			}
		})
	}
	// Open consumes neither payload nor terminal frame, even for a nonempty file.
	in := &countedReader{in: bytes.NewReader(b)}
	_, err := Open(context.Background(), in, testExpected(r), r.Baseline, r.CurrentApproval)
	must(t, err)
	if in.n != len(b)-len(transfer.End)-len("payload") {
		t.Fatal("Open read ahead into source bytes")
	}
}
