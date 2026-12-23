package remotecollect

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
)

func testIntent() Intent {
	r := testRequest()
	return Intent{Contract: IntentContract, Version: Version, RootPath: r.Root.Path, RootIdentity: r.Root.Identity,
		Receipt: r.Receipt, Baseline: r.Baseline, CaptureID: r.CaptureID, PolicyDigest: r.CurrentApproval.Digest, Paths: r.CurrentApproval.Paths, Excluded: r.Excluded}
}

func TestIntentPureRoundTripAndConsent(t *testing.T) {
	i := testIntent()
	b, _ := json.Marshal(i)
	decoded, err := DecodeIntent(bytes.NewReader(b))
	must(t, err)
	if !reflect.DeepEqual(i, decoded) {
		t.Fatal("intent changed")
	}
	d, err := i.Digest()
	must(t, err)
	if d != canonicalDigest(i) {
		t.Fatal("noncanonical digest")
	}
	r, err := i.Authorize(d, true, true)
	must(t, err)
	must(t, r.Validate())
	i.Paths[0] = "changed"
	i.Baseline.Files[0].Path = "changed"
	if r.CurrentApproval.Paths[0] != "a" || r.Baseline.Files[0].Path != "a" {
		t.Fatal("authorized request aliases intent")
	}
	i = testIntent()
	for _, flags := range []struct {
		d          string
		ack, quiet bool
	}{{"", true, true}, {strings.Repeat("0", 64), true, true}, {d, false, true}, {d, true, false}} {
		if r, err := i.Authorize(flags.d, flags.ack, flags.quiet); err == nil || r.Confirmed {
			t.Fatal("missing consent manufactured authority")
		}
	}
	if _, err := DecodeIntent(failureReader{}); err != ErrIO {
		t.Fatal("raw input error exposed")
	}
}

func TestIntentStrictShapeBoundsAndRequired(t *testing.T) {
	i := testIntent()
	b, _ := json.Marshal(i)
	for name, mutate := range invalidJSONMutations() {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeIntent(bytes.NewReader(mutate(b))); err == nil {
				t.Fatal("invalid intent accepted")
			}
		})
	}
	assertRequired(t, b, func(data []byte) bool { _, err := DecodeIntent(bytes.NewReader(data)); return err != nil })
	for _, bad := range [][]byte{
		bytes.Replace(b, []byte(`"paths":["a","new"]`), []byte(`"paths":null`), 1),
		bytes.Replace(b, []byte(`"paths":["a","new"]`), []byte(`"paths":[`+strings.Repeat(`"",`, handoff.MaxFiles)+`""]`), 1),
		bytes.Replace(b, []byte(`"paths":["a","new"]`), []byte(`"paths":[`+strings.Repeat(`{},`, handoff.MaxFiles)+`{}]`), 1),
		bytes.Replace(b, []byte(`"files":[`), []byte(`"files":[`+strings.Repeat(`{},`, handoff.MaxFiles)), 1),
		[]byte(strings.Repeat(" ", MaxIntentBytes+1)),
	} {
		if _, err := DecodeIntent(bytes.NewReader(bad)); err == nil {
			t.Fatal("oversized or malformed intent accepted")
		}
	}
	// Empty arrays and zero receipt counts are still required, not defaults.
	i.Baseline.Files = []handoff.File{}
	i.Receipt.Files = 0
	i.Receipt.ManifestDigest, _ = i.Baseline.Digest()
	i.Paths = []string{}
	b, _ = json.Marshal(i)
	_, err := DecodeIntent(bytes.NewReader(b))
	must(t, err)
	assertRequired(t, b, func(data []byte) bool { _, err := DecodeIntent(bytes.NewReader(data)); return err != nil })
}

func TestRequestPolicyAndFlags(t *testing.T) {
	for name, mutate := range map[string]func(*Request){
		"confirm":          func(r *Request) { r.Confirmed = false },
		"ack":              func(r *Request) { r.AcknowledgedWorkspace = false },
		"quiescent":        func(r *Request) { r.Quiescent = false },
		"approved":         func(r *Request) { r.CurrentApproval.Approved = false },
		"revoked-baseline": func(r *Request) { r.CurrentApproval.Paths = []string{"new"} },
		"nil-paths":        func(r *Request) { r.CurrentApproval.Paths = nil },
		"nil-exclusions":   func(r *Request) { r.Excluded = nil },
		"unsorted":         func(r *Request) { r.CurrentApproval.Paths = []string{"new", "a"} },
		"case-collision":   func(r *Request) { r.CurrentApproval.Paths = []string{"A", "a"} },
		"exclude":          func(r *Request) { r.Excluded = []string{"A"} },
		"exclude-prefix": func(r *Request) {
			r.CurrentApproval.Paths = []string{"a", "cache/item"}
			r.Excluded = []string{"CACHE"}
		},
		"capture-id":  func(r *Request) { r.CaptureID = r.Baseline.OperationID },
		"root":        func(r *Request) { r.Root.Path = "/unsafe/../root" },
		"identity":    func(r *Request) { r.Root.Identity = "1:2" },
		"receipt":     func(r *Request) { r.Receipt.Bytes++ },
		"digest":      func(r *Request) { r.CurrentApproval.Digest = "bad" },
		"count":       func(r *Request) { r.CurrentApproval.Paths = make([]string, handoff.MaxFiles+1) },
		"policy-text": func(r *Request) { r.Excluded = []string{strings.Repeat("x", MaxPolicyBytes)} },
	} {
		t.Run(name, func(t *testing.T) {
			r := testRequest()
			mutate(&r)
			if r.Validate() == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	must(t, testRequest().Validate())
}
