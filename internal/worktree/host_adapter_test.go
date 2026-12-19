package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// This fixture has no runtime, network, process or provider dependency.
type hostAdapterFixture struct {
	calls   []string
	caps    hostCapabilities
	err     error
	onCaps  func()
	binding hostBindingObservation
	reply   hostPresentationReply
	seen    hostPresentationObservation
	removal hostRemovalObservation
	present hostPresentRequest
	dest    hostDestination
}

var _ hostAdapter = (*hostAdapterFixture)(nil)

func (f *hostAdapterFixture) Capabilities(_ context.Context, dest hostDestination) (hostCapabilities, error) {
	f.calls = append(f.calls, "capabilities")
	f.dest = dest
	if f.onCaps != nil {
		f.onCaps()
	}
	return f.caps, f.err
}

func (f *hostAdapterFixture) InspectBinding(_ context.Context, _ hostBindingRequest) (hostBindingObservation, error) {
	f.calls = append(f.calls, "inspect_binding")
	return f.binding, f.err
}

func (f *hostAdapterFixture) Present(_ context.Context, req hostPresentRequest) (hostPresentationReply, error) {
	f.calls = append(f.calls, "present")
	f.present = req
	return f.reply, f.err
}

func (f *hostAdapterFixture) InspectPresentation(_ context.Context, _ hostPresentationRequest) (hostPresentationObservation, error) {
	f.calls = append(f.calls, "inspect_presentation")
	return f.seen, f.err
}

func (f *hostAdapterFixture) CheckRemoval(_ context.Context, _ hostRemovalRequest) (hostRemovalObservation, error) {
	f.calls = append(f.calls, "check_removal")
	return f.removal, f.err
}

func hostAdapterTestCall() hostCall {
	return hostCall{
		Version:     1,
		NamespaceID: "11111111-1111-4111-8111-111111111111",
		OperationID: "22222222-2222-4222-8222-222222222222",
		CheckoutID:  "33333333-3333-4333-8333-333333333333",
		RepoID:      strings.Repeat("a", 64), CheckoutRef: strings.Repeat("b", 64),
		IntentDigest: strings.Repeat("c", 64), RootIdentityDigest: strings.Repeat("d", 64),
		Destination: hostDestination{AdapterID: "synthetic", EndpointID: "explicit", HostInstance: "incarnation-1"},
	}
}

func hostAdapterTestCaps(dest hostDestination, profile hostReferenceProfile) hostCapabilities {
	return hostCapabilities{Version: 1, Destination: dest, Platforms: []string{"linux", "darwin"}, Modes: []string{"create"}, References: profile}
}

func hostAdapterTestBinding(call hostCall) hostBinding {
	return hostBinding{Destination: call.Destination, AssociationRevision: "association-1", References: hostReferences{Pane: "opaque/pane:1"}}
}

func TestHostCatalogExplicitRegisteredCapabilities(t *testing.T) {
	// Ambient hints must neither register nor select an adapter.
	t.Setenv("HOST_ADAPTER", "synthetic")
	t.Setenv("HOST_ENDPOINT", "ambient-not-registered")
	t.Setenv("TERM_PROGRAM", "synthetic")
	empty, err := newHostCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, catalog := range []*hostCatalog{nil, empty} {
		caps, err := catalog.capabilities(context.Background())
		if err != nil || len(caps) != 0 {
			t.Fatalf("empty catalog fabricated capabilities: %v %v", caps, err)
		}
		if _, err := catalog.resolve(hostAdapterTestCall().Destination); !errors.Is(err, ErrStateBlocked) {
			t.Fatalf("empty catalog resolved destination: %v", err)
		}
	}

	dest := hostAdapterTestCall().Destination
	other := dest
	other.EndpointID = "a-first"
	last := dest
	last.AdapterID = "z-last"
	a := &hostAdapterFixture{caps: hostAdapterTestCaps(dest, hostReferenceProfile{Pane: true})}
	b := &hostAdapterFixture{caps: hostAdapterTestCaps(other, hostReferenceProfile{})}
	z := &hostAdapterFixture{caps: hostAdapterTestCaps(last, hostReferenceProfile{Terminal: true})}
	entries := []hostEndpoint{{dest, a}, {last, z}, {other, b}}
	catalog, err := newHostCatalog(entries)
	if err != nil {
		t.Fatal(err)
	}
	entries[0] = hostEndpoint{} // Registration owns its map, not the input slice.
	caps, err := catalog.capabilities(context.Background())
	if err != nil || len(caps) != 3 {
		t.Fatalf("capabilities: %v %v", caps, err)
	}
	if caps[0].Destination != other || caps[1].Destination != dest || caps[2].Destination != last || caps[0].References != b.caps.References || caps[1].References != a.caps.References || caps[2].References != z.caps.References {
		t.Fatalf("not sorted actual registered profiles: %+v", caps)
	}
	for _, f := range []*hostAdapterFixture{a, b, z} {
		if !reflect.DeepEqual(f.calls, []string{"capabilities"}) || f.dest != f.caps.Destination {
			t.Fatalf("unexpected adapter invocation: %+v", f)
		}
	}
	caps[1].Platforms[0] = "mutated"
	if a.caps.Platforms[0] != "linux" {
		t.Fatal("returned capabilities alias adapter slice")
	}
	resolved, err := catalog.resolve(dest)
	if err != nil || resolved != a {
		t.Fatalf("explicit resolve: %v %v", resolved, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*hostDestination)
		want error
	}{
		{"missing endpoint", func(d *hostDestination) { d.EndpointID = "missing" }, ErrStateBlocked},
		{"missing adapter", func(d *hostDestination) { d.AdapterID = "missing" }, ErrStateBlocked},
		{"incarnation", func(d *hostDestination) { d.HostInstance = "incarnation-2" }, ErrPlanChanged},
		{"implicit incarnation", func(d *hostDestination) { d.HostInstance = "" }, ErrStateBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dest
			tc.edit(&d)
			if _, err := catalog.resolve(d); !errors.Is(err, tc.want) {
				t.Fatalf("resolve error %v, want %v", err, tc.want)
			}
		})
	}
}

func TestHostCatalogRejectsMalformedRegistration(t *testing.T) {
	dest := hostAdapterTestCall().Destination
	f := &hostAdapterFixture{}
	var typedNil *hostAdapterFixture
	wrongInstance := dest
	wrongInstance.HostInstance = "other"
	bad := dest
	bad.EndpointID = "bad endpoint"
	for _, entries := range [][]hostEndpoint{
		{{dest, nil}}, {{dest, typedNil}}, {{bad, f}},
		{{dest, f}, {dest, f}}, {{dest, f}, {wrongInstance, f}},
	} {
		if _, err := newHostCatalog(entries); !errors.Is(err, ErrStateBlocked) {
			t.Fatalf("accepted malformed registration: %+v %v", entries, err)
		}
	}
}

func TestHostCapabilitiesValidationAndActualCalls(t *testing.T) {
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
			f := &hostAdapterFixture{caps: hostAdapterTestCaps(dest, hostReferenceProfile{})}
			edit(&f.caps)
			catalog, err := newHostCatalog([]hostEndpoint{{dest, f}})
			if err != nil {
				t.Fatal(err)
			}
			if caps, err := catalog.capabilities(context.Background()); err == nil || caps != nil || len(f.calls) != 1 {
				t.Fatalf("malformed capabilities accepted or invented: %v %v %v", caps, err, f.calls)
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
	f := &hostAdapterFixture{caps: hostAdapterTestCaps(dest, hostReferenceProfile{})}
	catalog, err := newHostCatalog([]hostEndpoint{{dest, f}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := catalog.capabilities(ctx); !errors.Is(err, context.Canceled) || len(f.calls) != 0 {
		t.Fatalf("canceled catalog called adapter: %v %v", err, f.calls)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	f.onCaps = cancel
	if _, err := catalog.capabilities(ctx); !errors.Is(err, context.Canceled) || len(f.calls) != 1 {
		t.Fatalf("ignored cooperative cancellation: %v %v", err, f.calls)
	}
	f.onCaps = nil
	f.err = ErrStateBlocked
	if _, err := catalog.capabilities(context.Background()); !errors.Is(err, ErrStateBlocked) {
		t.Fatalf("ignored adapter error: %v", err)
	}
}

func TestHostTokensCallsAndPresentRequests(t *testing.T) {
	if !hostToken("aZ09-_.:/@", 128) || !hostToken(strings.Repeat("x", 128), 128) {
		t.Fatal("legal opaque token rejected")
	}
	for _, s := range []string{"", strings.Repeat("x", 129), "a b", "a\n", "a\x00", "é", "<", ">", "&", "\"", "\\"} {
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
	call := hostAdapterTestCall()
	req := hostPresentRequest{Call: call, Path: filepath.FromSlash("/registered/ready"), Mode: "create", ExpectedTopologyRevision: "topology-1"}
	if err := validateHostPresentRequest(req); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*hostPresentRequest){
		"relative":              func(r *hostPresentRequest) { r.Path = "relative" },
		"unclean":               func(r *hostPresentRequest) { r.Path = filepath.FromSlash("/registered/../ready") },
		"path bound":            func(r *hostPresentRequest) { r.Path = "/" + strings.Repeat("x", 4096) },
		"reuse without binding": func(r *hostPresentRequest) { r.Mode = "reuse" },
		"implicit mode":         func(r *hostPresentRequest) { r.Mode = "" },
		"create with binding":   func(r *hostPresentRequest) { binding := hostAdapterTestBinding(r.Call); r.ExpectedBinding = &binding },
		"missing topology":      func(r *hostPresentRequest) { r.ExpectedTopologyRevision = "" },
		"bad topology":          func(r *hostPresentRequest) { r.ExpectedTopologyRevision = "bad&revision" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := req
			edit(&bad)
			if validateHostPresentRequest(bad) == nil {
				t.Fatal("bad request accepted")
			}
		})
	}
}

func TestHostReferenceProfilesExact(t *testing.T) {
	call := hostAdapterTestCall()
	// Every combination, including no references, must require exactly its flags.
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
	p := hostReferenceProfile{Pane: true}
	for _, edit := range []func(*hostBinding){
		func(b *hostBinding) { b.AssociationRevision = "" },
		func(b *hostBinding) { b.AssociationRevision = strings.Repeat("x", 129) },
		func(b *hostBinding) { b.Destination.HostInstance = "other" },
		func(b *hostBinding) { b.References.Pane = "<unsafe>" },
		func(b *hostBinding) { b.References.Pane = strings.Repeat("x", 129) },
	} {
		b := hostAdapterTestBinding(call)
		edit(&b)
		if validateHostBinding(b, call.Destination, p) == nil {
			t.Fatal("malformed binding accepted")
		}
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
		if state == "fresh" && o.Reply.Settled {
			t.Fatal("unknown observation became settled")
		}
		if state != "fresh" && o.Reply != nil {
			t.Fatal("absence fabricated settlement")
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
	badReply := unknown
	badReply.Call.OperationID = call.CheckoutID
	for _, o := range []hostPresentationObservation{
		{Version: 2, Call: call, State: "absent"},
		{Version: 1, Call: call, State: "settled"},
		{Version: 1, Call: call, State: "fresh", Reply: &badReply},
	} {
		if validateHostPresentationObservation(o, call, p) == nil {
			t.Fatal("malformed observation accepted")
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
		t.Fatal("a zero-binding unknown may describe failure, never positive authority", err)
	}
	bound := hostRemovalRequest{Call: call, Binding: hostAdapterTestBinding(call)}
	obs := base
	obs.Binding = bound.Binding
	if validateHostRemovalObservation(obs, bound, hostReferenceProfile{Pane: true}) == nil {
		t.Fatal("unbound observation accepted a nonzero request binding")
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
	want := `{"workspace":false,"tab":false,"pane":false,"terminal":false,"runtime_generation":false}`
	if string(encoded) != want {
		t.Fatalf("false flags omitted: %s", encoded)
	}
	// Missing required fields in persisted JSON are a reader responsibility, not
	// recoverable from a private typed bool value after decoding.
}

func TestHostSyntheticFiveMethodContract(t *testing.T) {
	ctx := context.Background()
	call := hostAdapterTestCall()
	p := hostReferenceProfile{Pane: true}
	b := hostAdapterTestBinding(call)
	r := hostPresentationReply{Version: 1, Call: call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &b}
	f := &hostAdapterFixture{
		caps:    hostAdapterTestCaps(call.Destination, p),
		binding: hostBindingObservation{Version: 1, Call: call, State: "absent", TopologyRevision: "topology-1"},
		reply:   r,
		seen:    hostPresentationObservation{Version: 1, Call: call, State: "fresh", Reply: &r},
		removal: hostRemovalObservation{Version: 1, Call: call, Binding: b, State: "closed", TopologyRevision: "topology-2", BindingCount: 1},
	}
	catalog, err := newHostCatalog([]hostEndpoint{{call.Destination, f}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	a, err := catalog.resolve(call.Destination)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.InspectBinding(ctx, hostBindingRequest{Call: call})
	if err != nil || validateHostBindingObservation(obs, call, p) != nil {
		t.Fatalf("inspect binding: %v", err)
	}
	req := hostPresentRequest{Call: call, Path: filepath.FromSlash("/registered/ready"), Mode: "create", ExpectedTopologyRevision: obs.TopologyRevision}
	if validateHostPresentRequest(req) != nil || !hostPresentationResultFits(call, p) {
		t.Fatal("preflight failed")
	}
	reply, err := a.Present(ctx, req)
	if err != nil || validateHostPresentationReply(reply, call, p) != nil || f.present != req {
		t.Fatalf("present: %v", err)
	}
	seen, err := a.InspectPresentation(ctx, hostPresentationRequest{Call: call})
	if err != nil || validateHostPresentationObservation(seen, call, p) != nil {
		t.Fatalf("inspect presentation: %v", err)
	}
	removalReq := hostRemovalRequest{Call: call, Binding: b}
	closed, err := a.CheckRemoval(ctx, removalReq)
	if err != nil || validateHostRemovalObservation(closed, removalReq, p) != nil {
		t.Fatalf("check removal: %v", err)
	}
	want := []string{"capabilities", "inspect_binding", "present", "inspect_presentation", "check_removal"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("methods invoked: %v", f.calls)
	}
	// Validation describes the observation only; there is deliberately no
	// production removal bridge, stop/close method or execution authorization.
}
