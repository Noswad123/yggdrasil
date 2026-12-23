//go:build linux || darwin

package send

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"

	"yggdrasil/internal/handoff/coordinator"
)

// Visit every actual object, including objects in arrays, without changing the
// fixture being traversed. Required false/zero/empty-string slots are included.
func testJSONObjects(t *testing.T, root any, check func(*testing.T, map[string]any)) {
	t.Helper()
	var walk func(any, string)
	walk = func(value any, prefix string) {
		switch value := value.(type) {
		case map[string]any:
			t.Run(prefix+"object", func(t *testing.T) { check(t, value) })
			keys := make([]string, 0, len(value))
			for key := range value {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				walk(value[key], prefix+key+"/")
			}
		case []any:
			for _, item := range value {
				walk(item, prefix+"item/")
			}
		}
	}
	walk(root, "")
}

func TestDecodeReviewPlainAndExactCLIEnvelope(t *testing.T) {
	r := testReview(t, testInputs("/send-saved-offline"))
	for name, data := range map[string][]byte{"plain": testJSON(t, r), "cli": testCLIEnvelope(t, r)} {
		t.Run(name, func(t *testing.T) {
			got, err := DecodeReview(bytes.NewReader(data))
			if err != nil || !reflect.DeepEqual(got, r) {
				t.Fatal("complete review rejected", err)
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, data, "", "  "); err != nil {
				t.Fatal(err)
			}
			got, err = DecodeReview(&pretty)
			if err != nil || !reflect.DeepEqual(got, r) {
				t.Fatal("whitespace/key order changed canonical review", err)
			}
			padded := append(append([]byte{}, data...), bytes.Repeat([]byte(" "), MaxReviewBytes-len(data))...)
			if _, err := DecodeReview(bytes.NewReader(padded)); err != nil {
				t.Fatal("exact acquisition bound rejected", err)
			}
			if got, err := DecodeReview(bytes.NewReader(append(padded, ' '))); err == nil || !reflect.DeepEqual(got, Review{}) {
				t.Fatal("over-bound whitespace accepted", err)
			}
		})
	}
	if r.Preview.Bytes != 0 || r.Preview.LocalReady.LifecycleHistorical || r.Plan.Capabilities.SourceApply || r.Plan.Inspection.BackingQualified {
		t.Fatal("fixture must exercise required zeros")
	}
	if r.Digest != testReviewHash(t, r) || r.Preview.Digest != testReviewHash(t, r.Preview) {
		t.Fatal("independent canonical digest oracle disagrees")
	}
	without := r
	without.Digest = ""
	if testSHA(testJSON(t, without)) == r.Digest {
		t.Fatal("digest accidentally includes empty digest member")
	}
	decoded, err := DecodeReview(bytes.NewReader(testJSON(t, r)))
	if err != nil {
		t.Fatal(err)
	}
	decoded.Preview.Paths[0] = "mutated"
	decoded.Plan.LocalRoots[0] = "/mutated"
	decoded.Plan.Capabilities.Commands[0] = "mutated"
	decoded.Preview.LocalReady.PayloadReceipt.Bytes = 9
	if r.Preview.Paths[0] != "synthetic.txt" || r.Plan.Capabilities.Commands[0] != "capabilities" || r.Preview.LocalReady.PayloadReceipt.Bytes != 0 {
		t.Fatal("decoded review aliases its producer")
	}
}

func TestDecodeReviewRequiresEveryNestedField(t *testing.T) {
	r := testReview(t, testInputs("/send-saved-required"))
	for name, data := range map[string][]byte{"plain": testJSON(t, r), "cli": testCLIEnvelope(t, r)} {
		t.Run(name, func(t *testing.T) {
			var root any
			if err := json.Unmarshal(data, &root); err != nil {
				t.Fatal(err)
			}
			testJSONObjects(t, root, func(t *testing.T, object map[string]any) {
				keys := make([]string, 0, len(object))
				for key := range object {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					original := object[key]
					for _, kind := range []string{"missing", "null", "case-alias"} {
						if kind == "null" && original == nil {
							continue
						}
						t.Run(key+"/"+kind, func(t *testing.T) {
							switch kind {
							case "missing":
								delete(object, key)
							case "null":
								object[key] = nil
							case "case-alias":
								delete(object, key)
								object[strings.ToUpper(key)] = original
							}
							changed := testJSON(t, root)
							delete(object, strings.ToUpper(key))
							object[key] = original
							if got, err := DecodeReview(bytes.NewReader(changed)); err == nil || !reflect.DeepEqual(got, Review{}) {
								t.Fatal("incomplete closed review accepted", err)
							}
						})
					}
				}
				object["unexpected"] = false
				changed := testJSON(t, root)
				delete(object, "unexpected")
				if got, err := DecodeReview(bytes.NewReader(changed)); err == nil || !reflect.DeepEqual(got, Review{}) {
					t.Fatal("unknown nested field accepted", err)
				}
			})
		})
	}
}

func TestDecodeReviewRejectsAmbiguousAndNoncanonicalJSON(t *testing.T) {
	r := testReview(t, testInputs("/send-saved-malformed"))
	plain := testJSON(t, r)
	cli := testCLIEnvelope(t, r)
	for name, data := range map[string][]byte{
		"empty": {}, "array": []byte(`[]`), "null": []byte(`null`), "truncated": plain[:len(plain)-1],
		"trailing":           append(append([]byte{}, plain...), []byte(" {}")...),
		"duplicate-top":      append([]byte(`{"version":1,`), plain[1:]...),
		"duplicate-escaped":  append([]byte(`{"\u0076ersion":1,`), plain[1:]...),
		"duplicate-nested":   bytes.Replace(plain, []byte(`"source_apply":false`), []byte(`"source_apply":false,"source_apply":false`), 1),
		"lossy-key":          append([]byte(`{"\ud800":false,`), plain[1:]...),
		"invalid-utf8-key":   append([]byte{'{', '"', 0xff, '"', ':', '0', ','}, plain[1:]...),
		"lossy-value":        bytes.Replace(cli, []byte(`review only; execution qualification blocked`), []byte(`\ud800`), 1),
		"invalid-utf8-value": bytes.Replace(cli, []byte(`review only; execution qualification blocked`), []byte{0xff}, 1),
		"empty-warning":      bytes.Replace(cli, []byte(`"warning":"review only; execution qualification blocked"`), []byte(`"warning":""`), 1),
		"success-help":       append([]byte(`{"help":"extra",`), cli[1:]...),
		"error-object":       bytes.Replace(cli, []byte(`"error":null`), []byte(`"error":{}`), 1),
		"preview-object":     bytes.Replace(cli, []byte(`"preview":null`), []byte(`"preview":{}`), 1),
		"result-object":      bytes.Replace(cli, []byte(`"result":null`), []byte(`"result":{}`), 1),
		"review-null":        bytes.Replace(cli, []byte(`"review":{`), []byte(`"review":null,"unused":{`), 1),
		"wrong-disposition":  bytes.Replace(cli, []byte(`"disposition":"review_only"`), []byte(`"disposition":"qualification_blocked"`), 1),
		"optional-empty":     bytes.Replace(plain, []byte(`"git":"succeeded"`), []byte(`"lifecycle_error_code":"","git":"succeeded"`), 1),
		"fractional-version": bytes.Replace(plain, []byte(`"version":1`), []byte(`"version":1.0`), 1),
		"exponent-zero":      bytes.Replace(plain, []byte(`"bytes":0`), []byte(`"bytes":0e0`), 1),
		"oversize":           bytes.Repeat([]byte(" "), MaxReviewBytes+1),
		"nested-null":        bytes.Replace(plain, []byte(`"source_apply":false`), []byte(`"source_apply":null`), 1),
		"wrong-array-type":   bytes.Replace(plain, []byte(`"paths":["synthetic.txt"]`), []byte(`"paths":[false]`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := DecodeReview(bytes.NewReader(data)); err == nil || !reflect.DeepEqual(got, Review{}) {
				t.Fatal("malformed review accepted", err)
			}
		})
	}
	if _, err := DecodeReview(nil); !errors.Is(err, ErrRequest) {
		t.Fatal("nil reader accepted", err)
	}
	if got, err := DecodeReview(io.MultiReader(bytes.NewReader(plain), testFailReader{})); err == nil || !reflect.DeepEqual(got, Review{}) {
		t.Fatal("reader error after complete document accepted", err)
	}
}

type testFailReader struct{}

func (testFailReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestReviewBindingsRemainRequiredWithRecomputedDigests(t *testing.T) {
	in := testInputs("/send-saved-cross-bindings")
	for name, change := range map[string]func(*coordinator.SendPlan){
		"attempt": func(p *coordinator.SendPlan) { p.AttemptID = testOther }, "operation": func(p *coordinator.SendPlan) { p.OperationID = testOther },
		"profile": func(p *coordinator.SendPlan) { p.ProfileDigest = strings.Repeat("f", 64) }, "policy": func(p *coordinator.SendPlan) { p.PolicyDigest = strings.Repeat("f", 64) },
		"journal": func(p *coordinator.SendPlan) { p.JournalRoot += "-other" }, "roots": func(p *coordinator.SendPlan) { p.LocalRoots[0] += "-other" },
		"remote-root": func(p *coordinator.SendPlan) { p.Root.Path += "-other" }, "helper": func(p *coordinator.SendPlan) { p.Peer.HelperDigest = strings.Repeat("f", 64) },
		"source-root": func(p *coordinator.SendPlan) { p.Source.Path += "-other" }, "manifest": func(p *coordinator.SendPlan) { p.ManifestDigest = strings.Repeat("f", 64) },
		"count": func(p *coordinator.SendPlan) { p.Files++ }, "bytes": func(p *coordinator.SendPlan) { p.Bytes++ },
	} {
		t.Run(name, func(t *testing.T) {
			r := testReview(t, in)
			change(&r.Plan)
			var err error
			r.Plan.Digest, err = coordinator.PlanDigest(r.Plan)
			if err != nil {
				t.Fatal("cross-binding test must have a valid nested plan", err)
			}
			r.Digest = testReviewHash(t, r)
			if ValidateReview(r) == nil {
				t.Fatal("cross-binding ignored")
			}
			if got, err := DecodeReview(bytes.NewReader(testJSON(t, r))); err == nil || !reflect.DeepEqual(got, Review{}) {
				t.Fatal("rehashed mismatched plan accepted", err)
			}
		})
	}
	for name, change := range map[string]func(*Review){
		"review-digest":  func(r *Review) { r.Digest = strings.Repeat("0", 64) },
		"preview-digest": func(r *Review) { r.Preview.Digest = strings.Repeat("0", 64) },
		"config-digest":  func(r *Review) { r.Preview.ConfigDigest = strings.Repeat("0", 64) },
		"ready-digest":   func(r *Review) { r.Preview.LocalReadyDigest = strings.Repeat("0", 64) },
		"plan-digest":    func(r *Review) { r.Plan.Digest = strings.Repeat("0", 64) },
		"qualification":  func(r *Review) { r.Plan.ExecutionQualification = "qualified" },
		"backing":        func(r *Review) { r.Plan.Inspection.BackingQualified = true },
		"current-config": func(r *Review) { r.Preview.Transport.HomeDir += "-changed" },
		"ready-zero":     func(r *Review) { r.Preview.LocalReady.LifecycleHistorical = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := testReview(t, in)
			change(&r)
			if ValidateReview(r) == nil {
				t.Fatal("invalid evidence or digest accepted")
			}
			if _, err := DecodeReview(bytes.NewReader(testJSON(t, r))); err == nil {
				t.Fatal("invalid saved evidence accepted")
			}
		})
	}
}
