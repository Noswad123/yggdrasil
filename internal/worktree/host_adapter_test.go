package worktree

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func hostAdapterTestCall() hostCall {
	return hostCall{Version: 1, NamespaceID: "11111111-1111-4111-8111-111111111111", OperationID: "22222222-2222-4222-8222-222222222222", CheckoutID: "33333333-3333-4333-8333-333333333333", RepoID: strings.Repeat("a", 64), CheckoutRef: strings.Repeat("b", 64), IntentDigest: strings.Repeat("c", 64), RootIdentityDigest: strings.Repeat("d", 64), Destination: hostDestination{AdapterID: "synthetic", EndpointID: "explicit", HostInstance: "incarnation-1"}}
}

func hostAdapterTestCaps(dest hostDestination, profile hostReferenceProfile) hostCapabilities {
	return hostCapabilities{Version: 1, Destination: dest, Platforms: []string{"linux", "darwin"}, Modes: []string{"create"}, References: profile}
}

func hostAdapterTestBinding(call hostCall) hostBinding {
	return hostBinding{Destination: call.Destination, AssociationRevision: "association-1", References: hostReferences{Pane: "opaque/pane:1"}}
}

func TestHostCapabilitiesValidation(t *testing.T) {
	dest := hostAdapterTestCall().Destination
	for name, edit := range map[string]func(*hostCapabilities){
		"version":              func(c *hostCapabilities) { c.Version = 2 },
		"endpoint echo":        func(c *hostCapabilities) { c.Destination.EndpointID = "other" },
		"instance echo":        func(c *hostCapabilities) { c.Destination.HostInstance = "other" },
		"missing platforms":    func(c *hostCapabilities) { c.Platforms = nil },
		"unsupported platform": func(c *hostCapabilities) { c.Platforms = []string{"windows"} },
		"duplicate platforms":  func(c *hostCapabilities) { c.Platforms = []string{"linux", "linux"} },
		"missing modes":        func(c *hostCapabilities) { c.Modes = nil },
		"unsupported mode":     func(c *hostCapabilities) { c.Modes = []string{"focus"} },
		"too many modes":       func(c *hostCapabilities) { c.Modes = []string{"create", "reuse", "create"} },
		"duplicate modes":      func(c *hostCapabilities) { c.Modes = []string{"create", "create"} },
	} {
		t.Run(name, func(t *testing.T) {
			caps := hostAdapterTestCaps(dest, hostReferenceProfile{})
			edit(&caps)
			if validateHostCapabilities(caps, dest) == nil {
				t.Fatal("malformed historical capabilities accepted")
			}
		})
	}
	for _, platform := range []string{"linux", "darwin"} {
		caps := hostAdapterTestCaps(dest, hostReferenceProfile{})
		caps.Platforms = []string{platform}
		if err := validateHostCapabilities(caps, dest); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHostTokensAndCalls(t *testing.T) {
	if !hostToken("aZ09-_.:/@", 128) || !hostToken(strings.Repeat("x", 128), 128) {
		t.Fatal("legal opaque token rejected")
	}
	for _, s := range []string{"", strings.Repeat("x", 129), "a b", "a\n", "a\x00", "\u00e9", "<", ">", "&", "\"", "\\"} {
		if hostToken(s, 128) {
			t.Fatalf("unsafe token accepted: %q", s)
		}
	}
	for name, edit := range map[string]func(*hostCall){
		"version":        func(c *hostCall) { c.Version = 0 },
		"namespace":      func(c *hostCall) { c.NamespaceID = "not-uuid" },
		"operation":      func(c *hostCall) { c.OperationID = "not-uuid" },
		"checkout":       func(c *hostCall) { c.CheckoutID = "not-uuid" },
		"repo":           func(c *hostCall) { c.RepoID = strings.Repeat("A", 64) },
		"ref":            func(c *hostCall) { c.CheckoutRef = "ref" },
		"intent":         func(c *hostCall) { c.IntentDigest = "" },
		"root":           func(c *hostCall) { c.RootIdentityDigest = strings.Repeat("g", 64) },
		"adapter bound":  func(c *hostCall) { c.Destination.AdapterID = strings.Repeat("x", 65) },
		"endpoint bound": func(c *hostCall) { c.Destination.EndpointID = strings.Repeat("x", 129) },
		"instance bound": func(c *hostCall) { c.Destination.HostInstance = strings.Repeat("x", 129) },
	} {
		t.Run(name, func(t *testing.T) {
			call := hostAdapterTestCall()
			edit(&call)
			if validateHostCall(call) == nil || hostPresentationResultFits(call, hostReferenceProfile{}) {
				t.Fatal("malformed identity accepted")
			}
		})
	}
}

func TestHostReferenceProfilesExact(t *testing.T) {
	call := hostAdapterTestCall()
	for mask := 0; mask < 32; mask++ {
		p := hostReferenceProfile{mask&1 != 0, mask&2 != 0, mask&4 != 0, mask&8 != 0, mask&16 != 0}
		b := hostBinding{Destination: call.Destination, AssociationRevision: "revision"}
		refs := []*string{&b.References.Workspace, &b.References.Tab, &b.References.Pane, &b.References.Terminal, &b.References.RuntimeGeneration}
		for i, ref := range refs {
			if mask&(1<<i) != 0 {
				*ref = "opaque"
			}
		}
		if err := validateHostBinding(b, call.Destination, p); err != nil {
			t.Fatalf("profile %d: %v", mask, err)
		}
		for _, ref := range refs {
			original := *ref
			if original == "" {
				*ref = "unsupported"
			} else {
				*ref = ""
			}
			if validateHostBinding(b, call.Destination, p) == nil {
				t.Fatalf("profile %d accepted wrong refs", mask)
			}
			*ref = original
		}
		if !hostPresentationResultFits(call, p) {
			t.Fatalf("profile %d lacks result headroom", mask)
		}
	}
	for _, edit := range []func(*hostBinding){
		func(b *hostBinding) { b.AssociationRevision = "" },
		func(b *hostBinding) { b.AssociationRevision = strings.Repeat("x", 129) },
		func(b *hostBinding) { b.Destination.HostInstance = "other" },
		func(b *hostBinding) { b.References.Pane = "<unsafe>" },
		func(b *hostBinding) { b.References.Pane = strings.Repeat("x", 129) },
	} {
		b := hostAdapterTestBinding(call)
		edit(&b)
		if validateHostBinding(b, call.Destination, hostReferenceProfile{Pane: true}) == nil {
			t.Fatal("malformed binding accepted")
		}
	}
}

func TestHostPresentationReplyTruthTable(t *testing.T) {
	call := hostAdapterTestCall()
	p := hostReferenceProfile{Pane: true}
	binding := hostAdapterTestBinding(call)
	for _, outcome := range []string{"succeeded", "failed", "unknown", "invalid"} {
		for _, settled := range []bool{false, true} {
			for _, effect := range []string{"created", "reused", "none", "unknown", "invalid"} {
				for _, bound := range []bool{false, true} {
					r := hostPresentationReply{Version: 1, Call: call, Outcome: outcome, Settled: settled, Effect: effect}
					if bound {
						r.Binding = &binding
					}
					want := outcome == "succeeded" && settled && (effect == "created" || effect == "reused") && bound || outcome == "failed" && settled && effect == "none" && !bound || outcome == "unknown" && !settled && effect == "unknown" && !bound
					if got := validateHostPresentationReply(r, call, p) == nil; got != want {
						t.Fatalf("reply %+v: valid=%v want %v", r, got, want)
					}
				}
			}
		}
	}
	for name, edit := range map[string]func(*hostPresentationReply){
		"version":             func(r *hostPresentationReply) { r.Version = 2 },
		"operation":           func(r *hostPresentationReply) { r.Call.OperationID = call.CheckoutID },
		"checkout":            func(r *hostPresentationReply) { r.Call.CheckoutID = call.OperationID },
		"ref":                 func(r *hostPresentationReply) { r.Call.CheckoutRef = strings.Repeat("e", 64) },
		"endpoint":            func(r *hostPresentationReply) { r.Call.Destination.EndpointID = "other" },
		"binding incarnation": func(r *hostPresentationReply) { r.Binding.Destination.HostInstance = "other" },
		"required ref":        func(r *hostPresentationReply) { r.Binding.References.Pane = "" },
		"unsupported ref":     func(r *hostPresentationReply) { r.Binding.References.Tab = "extra" },
	} {
		t.Run(name, func(t *testing.T) {
			b := binding
			r := hostPresentationReply{Version: 1, Call: call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &b}
			edit(&r)
			if validateHostPresentationReply(r, call, p) == nil {
				t.Fatal("malformed reply accepted")
			}
		})
	}
}

func TestHostPresentationObservationDoesNotSettleAbsence(t *testing.T) {
	call := hostAdapterTestCall()
	p := hostReferenceProfile{}
	unknown := hostPresentationReply{Version: 1, Call: call, Outcome: "unknown", Effect: "unknown"}
	for _, state := range []string{"fresh", "absent", "unavailable", "stale", "unknown"} {
		o := hostPresentationObservation{Version: 1, Call: call, State: state}
		if state == "fresh" {
			o.Reply = &unknown
		}
		if err := validateHostPresentationObservation(o, call, p); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		bad := o
		if state == "fresh" {
			bad.Reply = nil
		} else {
			bad.Reply = &unknown
		}
		if validateHostPresentationObservation(bad, call, p) == nil {
			t.Fatal("reply/state contradiction accepted")
		}
		bad = o
		bad.Call.CheckoutRef = strings.Repeat("e", 64)
		if validateHostPresentationObservation(bad, call, p) == nil {
			t.Fatal("wrong outer echo accepted")
		}
	}
}

func TestHostMaximumResultAndClosedJSON(t *testing.T) {
	call := hostAdapterTestCall()
	call.Destination = hostDestination{strings.Repeat("x", 64), strings.Repeat("x", 128), strings.Repeat("x", 128)}
	max := strings.Repeat("x", 128)
	p := hostReferenceProfile{true, true, true, true, true}
	b := hostBinding{Destination: call.Destination, AssociationRevision: max, References: hostReferences{max, max, max, max, max}}
	r := hostPresentationReply{Version: 1, Call: call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &b}
	if !hostPresentationResultFits(call, p) {
		t.Fatal("maximal valid result does not fit")
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(`,"result":`)+len(encoded) > maxHostResultBytes || strings.Contains(string(encoded), `\u`) {
		t.Fatalf("result exceeds framed bound or escapes: %d", len(encoded))
	}
	if err := validateHostPresentationReply(r, call, p); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"path"`) {
		t.Fatal("result persisted request path")
	}
	var decoded hostPresentationReply
	if err := strictJSON(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, r) {
		t.Fatalf("round trip: %v", err)
	}
	for _, suffix := range []string{`,"native_payload":{}}`, `,"error":"arbitrary"}`} {
		bad := append(append([]byte(nil), encoded[:len(encoded)-1]...), suffix...)
		if strictJSON(bad, &decoded) == nil {
			t.Fatal("unknown reply field accepted")
		}
	}
	for _, raw := range []string{`{"workspace":null}`, `{"workspace":false,"extra":false}`, `{"workspace":false,"workspace":true}`} {
		var profile hostReferenceProfile
		if strictJSON([]byte(raw), &profile) == nil {
			t.Fatalf("non-closed profile accepted: %s", raw)
		}
	}
	encoded, err = json.Marshal(hostReferenceProfile{})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"workspace":false,"tab":false,"pane":false,"terminal":false,"runtime_generation":false}` {
		t.Fatalf("false flags omitted: %s", encoded)
	}
}

func TestHostBindingObservations(t *testing.T) {
	call := hostAdapterTestCall()
	p := hostReferenceProfile{Pane: true}
	binding := hostAdapterTestBinding(call)
	for _, state := range []string{"absent", "fresh", "unavailable", "stale", "unknown"} {
		obs := hostBindingObservation{Version: 1, Call: call, State: state}
		if state == "absent" || state == "fresh" {
			obs.TopologyRevision = "current-topology"
		}
		if state == "fresh" {
			obs.Binding = &binding
		}
		if err := validateHostBindingObservation(obs, call, p); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		bad := obs
		bad.Call.OperationID = call.CheckoutID
		if validateHostBindingObservation(bad, call, p) == nil {
			t.Fatal("wrong call accepted")
		}
		if state == "absent" || state == "fresh" {
			bad = obs
			bad.TopologyRevision = ""
			if validateHostBindingObservation(bad, call, p) == nil {
				t.Fatal("missing current topology accepted")
			}
		}
		bad = obs
		if state == "fresh" {
			bad.Binding = nil
		} else {
			bad.Binding = &binding
		}
		if validateHostBindingObservation(bad, call, p) == nil {
			t.Fatal("state/binding contradiction accepted")
		}
	}
	for _, edit := range []func(*hostBindingObservation){
		func(o *hostBindingObservation) { o.Version = 2 },
		func(o *hostBindingObservation) { o.State = "closed" },
		func(o *hostBindingObservation) { o.TopologyRevision = "bad&token" },
		func(o *hostBindingObservation) { o.Binding = &hostBinding{} },
	} {
		obs := hostBindingObservation{Version: 1, Call: call, State: "fresh", TopologyRevision: "topology", Binding: &binding}
		edit(&obs)
		if validateHostBindingObservation(obs, call, p) == nil {
			t.Fatal("bad binding observation accepted")
		}
	}
}

func TestHostRemovalExactClosure(t *testing.T) {
	call := hostAdapterTestCall()
	p := hostReferenceProfile{Pane: true}
	b := hostAdapterTestBinding(call)
	req := hostRemovalRequest{Call: call, Binding: b}
	base := hostRemovalObservation{Version: 1, Call: call, Binding: b, State: "closed", TopologyRevision: "current-topology", BindingCount: 1}
	for _, count := range []int{1, 128} {
		o := base
		o.BindingCount = count
		if err := validateHostRemovalObservation(o, req, p); err != nil {
			t.Fatal(err)
		}
	}
	for name, edit := range map[string]func(*hostRemovalObservation){
		"version":              func(o *hostRemovalObservation) { o.Version = 0 },
		"operation":            func(o *hostRemovalObservation) { o.Call.OperationID = call.CheckoutID },
		"checkout":             func(o *hostRemovalObservation) { o.Call.CheckoutID = call.OperationID },
		"destination":          func(o *hostRemovalObservation) { o.Call.Destination.EndpointID = "other" },
		"association revision": func(o *hostRemovalObservation) { o.Binding.AssociationRevision = "association-2" },
		"reference":            func(o *hostRemovalObservation) { o.Binding.References.Pane = "other" },
		"binding instance":     func(o *hostRemovalObservation) { o.Binding.Destination.HostInstance = "other" },
		"topology missing":     func(o *hostRemovalObservation) { o.TopologyRevision = "" },
		"topology malformed":   func(o *hostRemovalObservation) { o.TopologyRevision = "a&b" },
		"zero count":           func(o *hostRemovalObservation) { o.BindingCount = 0 },
		"negative count":       func(o *hostRemovalObservation) { o.BindingCount = -1 },
		"excess count":         func(o *hostRemovalObservation) { o.BindingCount = 129 },
		"extra targets":        func(o *hostRemovalObservation) { o.ExtraTargets = true },
		"state":                func(o *hostRemovalObservation) { o.State = "fresh" },
	} {
		t.Run(name, func(t *testing.T) {
			o := base
			edit(&o)
			if validateHostRemovalObservation(o, req, p) == nil {
				t.Fatal("unsafe closure accepted")
			}
		})
	}
	for _, state := range []string{"open", "unavailable", "stale", "unknown"} {
		o := base
		o.State = state
		if err := validateHostRemovalObservation(o, req, p); err != nil {
			t.Fatal(err)
		}
	}
	badReq := req
	badReq.Binding.Destination.EndpointID = "other"
	if validateHostRemovalObservation(base, badReq, p) == nil {
		t.Fatal("mismatched request binding accepted")
	}
}

func TestHostRemovalUnboundContract(t *testing.T) {
	call := hostAdapterTestCall()
	profile := hostReferenceProfile{Pane: true, RuntimeGeneration: true}
	req := hostRemovalRequest{Call: call}
	base := hostRemovalObservation{Version: 1, Call: call, State: "unbound", TopologyRevision: "topology"}
	if err := validateHostRemovalObservation(base, req, profile); err != nil {
		t.Fatal("unbound proof must not fabricate promised reference IDs", err)
	}
	for name, edit := range map[string]func(*hostRemovalObservation){
		"uncorrelated":     func(o *hostRemovalObservation) { o.Call.OperationID = call.CheckoutID },
		"destination":      func(o *hostRemovalObservation) { o.Call.Destination.HostInstance = "restarted" },
		"binding":          func(o *hostRemovalObservation) { o.Binding = hostAdapterTestBinding(call) },
		"count":            func(o *hostRemovalObservation) { o.BindingCount = 1 },
		"extra":            func(o *hostRemovalObservation) { o.ExtraTargets = true },
		"missing revision": func(o *hostRemovalObservation) { o.TopologyRevision = "" },
		"bad revision":     func(o *hostRemovalObservation) { o.TopologyRevision = "bad&revision" },
		"closed":           func(o *hostRemovalObservation) { o.State = "closed" },
		"open":             func(o *hostRemovalObservation) { o.State = "open" },
	} {
		t.Run(name, func(t *testing.T) {
			obs := base
			edit(&obs)
			if validateHostRemovalObservation(obs, req, profile) == nil {
				t.Fatal("invalid zero-binding proof accepted")
			}
		})
	}
	unknown := base
	unknown.State, unknown.TopologyRevision = "unknown", ""
	if err := validateHostRemovalObservation(unknown, req, profile); err != nil {
		t.Fatal("a zero-binding unknown describes failure, never positive authority", err)
	}
	bound := hostRemovalRequest{Call: call, Binding: hostAdapterTestBinding(call)}
	obs := base
	obs.Binding = bound.Binding
	if validateHostRemovalObservation(obs, bound, hostReferenceProfile{Pane: true}) == nil {
		t.Fatal("unbound observation accepted a nonzero request binding")
	}
}
