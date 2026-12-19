//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func removalBridgeParams(parent Receipt) RemoveParams {
	return RemoveParams{CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: parent.CheckoutRef, Confirmed: true}}
}

// The existing fixture proves that callbacks can acquire common ownership and
// that neither common-hook nor private-store leases are held during IPC.
func removalBridgeClosed(t *testing.T, f *hostedExecFixture) Receipt {
	t.Helper()
	got, err := f.e.applyHostedOpen(fixtureContext(t), f.review(t, hostedExecID), f.catalog)
	if err != nil || got.Receipt == nil || got.ObservedHost == nil || got.ObservedHost.Binding == nil {
		t.Fatalf("hosted setup: %+v %v", got, err)
	}
	r := *got.Receipt
	call, err := hostedOpenCall(r)
	if err != nil {
		t.Fatal(err)
	}
	binding := *r.HostedOpen.Result.Binding
	f.a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "removal-binding")
		if req.Call != call {
			t.Fatal("known binding inspection did not use the original call")
		}
		return hostBindingObservation{Version: 1, Call: req.Call, State: "fresh", TopologyRevision: "closed-topology", Binding: &binding}, nil
	}
	f.a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
		f.unlocked(t, ctx, "removal-closure")
		if req.Call != call || req.Binding != binding {
			t.Fatal("closure did not use exact retained call and binding")
		}
		return hostRemovalObservation{Version: 1, Call: req.Call, Binding: req.Binding, State: "closed", TopologyRevision: "closed-topology", BindingCount: 1}, nil
	}
	return r
}

func TestRemovalBridgeStandaloneReadOnlyAndRealApply(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-private-store", true: "owned-private-store"}[initialized], func(t *testing.T) {
			f := removalAdmissionNew(t, initialized)
			if err := f.l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			before := removalAdmissionSnapshot(t, f.root, f.storage)
			var private map[string]removalAdmissionNode
			if initialized {
				private = removalAdmissionSnapshot(t, f.e.DataRoot)
			}
			refs := fixtureGit(t, f.root, "show-ref", "--head")
			review, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, f.params(), nil)
			if err != nil || !reconciliationHash(review.HostDigest) {
				t.Fatalf("standalone review: %+v %v", review, err)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
			got, err := f.e.applyRemoval(fixtureContext(t), review, nil)
			removalExecPositive(t, got, err)
			createAbsent(t, f.parent.Plan.Path)
			if fixtureGit(t, f.root, "show-ref", "--head") != refs {
				t.Fatal("removal changed branch refs")
			}
			if initialized {
				removalAdmissionUnchanged(t, private, removalAdmissionSnapshot(t, f.e.DataRoot))
			} else {
				createAbsent(t, f.e.DataRoot)
			}
			again, err := f.e.applyRemoval(fixtureContext(t), review, &hostCatalog{entries: map[[2]string]hostEndpoint{{"invalid", "unused"}: {}}})
			if err != nil || !again.Historical || again.ObservedGit != nil || again.Receipt == nil || !reflect.DeepEqual(*again.Receipt, *got.Receipt) {
				t.Fatalf("historical replay consulted fresh host/target: %+v %v", again, err)
			}
		})
	}
}

func TestRemovalBridgeKnownClosedReleasesLeasesAndPreservesPrivate(t *testing.T) {
	f := hostedExecNew(t, true)
	removalBridgeClosed(t, f)
	private := removalAdmissionSnapshot(t, f.e.DataRoot)
	refs := fixtureGit(t, f.root, "show-ref", "--head")
	review, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, removalBridgeParams(f.parent), f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.e.applyRemoval(fixtureContext(t), review, f.catalog)
	removalExecPositive(t, got, err)
	removalAdmissionUnchanged(t, private, removalAdmissionSnapshot(t, f.e.DataRoot))
	if fixtureGit(t, f.root, "show-ref", "--head") != refs {
		t.Fatal("closed-host removal changed branch refs")
	}
	trace := append([]string(nil), f.trace...)
	if _, err := f.e.applyRemoval(fixtureContext(t), review, nil); err != nil || !reflect.DeepEqual(trace, f.trace) {
		t.Fatal("historical replay called host", err)
	}
}

func TestRemovalBridgeKnownSuccessRequiresSealedCurrentSet(t *testing.T) {
	f := hostedExecNew(t, false)
	r := removalBridgeClosed(t, f)
	p := removalBridgeParams(f.parent)
	for _, catalog := range []*hostCatalog{nil, {entries: map[[2]string]hostEndpoint{}}} {
		if _, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, p, catalog); err == nil {
			t.Fatal("known binding accepted missing endpoint")
		}
	}
	_, frozen, err := f.e.reviewRemovalAuthority(fixtureContext(t), f.root, arc47OtherOperation, p, f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	_, _, records, _, err := readRegistryScope(f.ns)
	if err != nil {
		t.Fatal(err)
	}
	if !removalAuthorityCovers(records, f.parent.CheckoutID, f.parent.CheckoutRef, frozen) {
		t.Fatal("fresh sealed authority did not cover known binding")
	}
	if removalAuthorityCovers(records, f.parent.CheckoutID, f.parent.CheckoutRef, removalHostCheckFunc(removalExecHost)) {
		t.Fatal("legacy checker bypassed known hosted success")
	}
	if _, err := frozen.CheckRemoval(fixtureContext(t), frozen.request); err == nil {
		t.Fatal("direct legacy call fabricated a host witness")
	}
	if got, err := checkRemovalHost(fixtureContext(t), frozen, frozen.request); err != nil || got != frozen.aggregateDigest {
		t.Fatal("sealed path did not return canonical aggregate", err)
	}
	wrong := frozen.request
	wrong.OperationID = hostedExecNextID
	if _, err := checkRemovalHost(fixtureContext(t), frozen, wrong); err == nil {
		t.Fatal("sealed authority accepted another operation")
	}
	ctx, cancel := context.WithCancel(fixtureContext(t))
	cancel()
	if _, err := frozen.check(ctx, frozen.request); err == nil {
		t.Fatal("canceled local authority accepted")
	}
	for _, record := range records {
		if record.OperationID != r.OperationID {
			continue
		}
		changed := append([]Receipt(nil), records...)
		for i := range changed {
			if changed[i].OperationID == r.OperationID {
				copyEvidence := *changed[i].HostedOpen
				copyResult := *copyEvidence.Result
				copyBinding := *copyResult.Binding
				copyBinding.AssociationRevision = "new-association"
				copyResult.Binding = &copyBinding
				copyEvidence.Result = &copyResult
				changed[i].HostedOpen = &copyEvidence
			}
		}
		if removalAuthorityCovers(changed, f.parent.CheckoutID, f.parent.CheckoutRef, frozen) {
			t.Fatal("changed retained binding reused old authority")
		}
	}
}

func TestRemovalBridgeClosureRefusals(t *testing.T) {
	for _, kind := range []string{"open", "unknown", "stale", "unavailable", "error", "extra", "count", "revision", "binding", "restarted", "profile", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			removalBridgeClosed(t, f)
			original := f.a.removal
			f.a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
				o, err := original(ctx, req)
				switch kind {
				case "open", "unknown", "stale", "unavailable":
					o.State = kind
				case "error":
					err = errors.New("unavailable")
				case "extra":
					o.ExtraTargets = true
				case "count":
					o.BindingCount = 2
				case "revision":
					o.TopologyRevision = "newer-topology"
				case "binding":
					o.Binding.AssociationRevision = "newer-association"
				}
				return o, err
			}
			if kind == "restarted" {
				d := f.dest
				d.HostInstance = "instance-v2"
				f.catalog, _ = newHostCatalog([]hostEndpoint{{Destination: d, Adapter: f.a}})
			}
			if kind == "profile" {
				caps := f.a.caps
				f.a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
					p, err := caps(ctx, d)
					p.References.Terminal = true
					return p, err
				}
			}
			ctx := fixtureContext(t)
			if kind == "canceled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			params := removalBridgeParams(f.parent)
			params.Force = true
			if _, err := f.e.reviewRemoval(ctx, f.root, arc47OtherOperation, params, f.catalog); err == nil {
				t.Fatal("force/ack bypassed unsafe host observation")
			}
			createAbsent(t, filepath.Join(f.ns.Root, "operations", arc47OtherOperation+".json"))
			if _, err := os.Stat(f.parent.Plan.Path); err != nil {
				t.Fatal("refusal deleted target", err)
			}
		})
	}
}

func removalBridgeUnbound(t *testing.T, f *hostedExecFixture, dest hostDestination) *hostedExecAdapter {
	t.Helper()
	a := &hostedExecAdapter{}
	a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		f.unlocked(t, ctx, "unbound-capabilities")
		return hostCapabilities{Version: 1, Destination: d, Platforms: []string{runtime.GOOS}, Modes: []string{"create"}, References: hostReferenceProfile{Pane: true}}, nil
	}
	a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "unbound-binding")
		if req.Call.OperationID != arc47OtherOperation || req.Call.Destination != dest || req.Call.CheckoutID != f.parent.CheckoutID || req.Call.CheckoutRef != f.parent.CheckoutRef {
			t.Fatal("unbound proof not correlated with removal target")
		}
		return hostBindingObservation{Version: 1, Call: req.Call, State: "absent", TopologyRevision: "empty-topology"}, nil
	}
	a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
		f.unlocked(t, ctx, "unbound-removal")
		if req.Binding != (hostBinding{}) {
			t.Fatal("unbound request fabricated a binding")
		}
		return hostRemovalObservation{Version: 1, Call: req.Call, State: "unbound", TopologyRevision: "empty-topology"}, nil
	}
	a.present = func(context.Context, hostPresentRequest) (hostPresentationReply, error) {
		t.Fatal("removal presented a target")
		return hostPresentationReply{}, ErrStateBlocked
	}
	a.presentation = func(context.Context, hostPresentationRequest) (hostPresentationObservation, error) {
		t.Fatal("removal polled presentation settlement")
		return hostPresentationObservation{}, ErrStateBlocked
	}
	return a
}

func TestRemovalBridgeConfiguredUnboundAndUnrecordedBinding(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "positive-unbound", true: "unrecorded-binding"}[fresh], func(t *testing.T) {
			f := hostedExecNew(t, false)
			a := removalBridgeUnbound(t, f, f.dest)
			if fresh {
				original := a.binding
				a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
					o, err := original(ctx, req)
					o.State = "fresh"
					o.Binding = &hostBinding{Destination: req.Call.Destination, AssociationRevision: "unrecorded", References: hostReferences{Pane: "pane"}}
					return o, err
				}
			}
			catalog, err := newHostCatalog([]hostEndpoint{{Destination: f.dest, Adapter: a}})
			if err != nil {
				t.Fatal(err)
			}
			review, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, removalBridgeParams(f.parent), catalog)
			if fresh {
				if err == nil {
					t.Fatal("unrecorded binding was adopted as removal authority")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := f.e.applyRemoval(fixtureContext(t), review, catalog)
			removalExecPositive(t, got, err)
		})
	}
}

func TestRemovalBridgeQueriesOtherConfiguredEndpoints(t *testing.T) {
	f := hostedExecNew(t, false)
	removalBridgeClosed(t, f)
	dest := f.dest
	dest.EndpointID = "other-endpoint"
	a := removalBridgeUnbound(t, f, dest)
	catalog, err := newHostCatalog([]hostEndpoint{{Destination: dest, Adapter: a}, {Destination: f.dest, Adapter: f.a}})
	if err != nil {
		t.Fatal(err)
	}
	p := removalBridgeParams(f.parent)
	review, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, p, catalog)
	if err != nil {
		t.Fatal(err)
	}
	original := a.removal
	a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
		o, err := original(ctx, req)
		o.ExtraTargets = true
		return o, err
	}
	if _, err := f.e.applyRemoval(fixtureContext(t), review, catalog); err == nil {
		t.Fatal("unknown topology at non-caller endpoint was ignored")
	}
	createAbsent(t, filepath.Join(f.ns.Root, "operations", arc47OtherOperation+".json"))
}

func TestRemovalBridgeApplyRejectsChangedHostDigest(t *testing.T) {
	f := hostedExecNew(t, false)
	removalBridgeClosed(t, f)
	review, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, removalBridgeParams(f.parent), f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	binding, removal := f.a.binding, f.a.removal
	f.a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		o, err := binding(ctx, req)
		o.TopologyRevision = "changed-topology"
		return o, err
	}
	f.a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
		o, err := removal(ctx, req)
		o.TopologyRevision = "changed-topology"
		return o, err
	}
	if _, err := f.e.applyRemoval(fixtureContext(t), review, f.catalog); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("changed coherent host topology reused old review: %v", err)
	}
	createAbsent(t, filepath.Join(f.ns.Root, "operations", arc47OtherOperation+".json"))
}

func TestRemovalBridgeReuseReverseUUIDPreservesOrigin(t *testing.T) {
	f := hostedExecNew(t, false)
	caps := f.a.caps
	f.a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		p, err := caps(ctx, d)
		p.Modes = []string{"create", "reuse"}
		return p, err
	}
	created := removalBridgeClosed(t, f)
	originalCall, err := hostedOpenCall(created)
	if err != nil {
		t.Fatal(err)
	}
	binding := *created.HostedOpen.Result.Binding
	closedInspect, closedRemoval := f.a.binding, f.a.removal
	f.a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "reuse-inspect")
		return hostBindingObservation{Version: 1, Call: req.Call, State: "fresh", TopologyRevision: "reuse-topology", Binding: &binding}, nil
	}
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "reuse-present")
		return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "succeeded", Settled: true, Effect: "reused", Binding: &binding}, nil
	}
	sourceID := created.OperationID
	history := []Receipt{created}
	for _, id := range []string{"02222222-2222-4222-8222-222222222222", "01111111-1111-4111-8111-111111111111"} {
		review, err := f.e.reviewHostedReuse(fixtureContext(t), f.root, id, f.parent.CheckoutID, f.dest, f.catalog, sourceID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog)
		if err != nil || got.Receipt == nil {
			t.Fatal(err)
		}
		history = append(history, *got.Receipt)
		sourceID = id
	}
	for _, records := range [][]Receipt{history, {history[2], history[1], history[0]}, {history[1], history[0], history[2]}} {
		bindings, err := retainedHostBindings(records, f.parent.CheckoutID, f.parent.CheckoutRef)
		if err != nil || len(bindings) != 1 || bindings[0].Call != originalCall || bindings[0].Binding != binding {
			t.Fatalf("enumeration changed authoritative origin: %+v %v", bindings, err)
		}
	}
	for _, kind := range []string{"missing-source", "cycle", "root", "binding", "independent-create"} {
		t.Run(kind, func(t *testing.T) {
			changed := hostedStateClone(t, history[1])
			p, err := decodeHostedOpenParams(changed.Intent)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing-source":
				p.SourceHostedOperationID = hostedExecObservationID
			case "cycle":
				p.SourceHostedOperationID = history[2].OperationID
			case "root":
				changed.HostedOpen.RootIdentityDigest = digest("different-root")
			case "binding":
				p.ExpectedBinding.AssociationRevision = "different-association"
				changed.HostedOpen.Result.Binding.AssociationRevision = "different-association"
			case "independent-create":
				p.Mode, p.SourceHostedOperationID, p.ExpectedBinding = "create", "", nil
				changed.HostedOpen.Result.Effect = "created"
			}
			changed.Intent.Params = hostedStateJSON(t, p)
			hostedStateRehash(t, &changed)
			changed.HostedOpen.Result.Call, err = hostedOpenCall(changed)
			if err != nil || validateHostedOpenReceipt(changed) != nil {
				t.Fatal("inconsistent ancestry fixture is not independently valid", err)
			}
			records := []Receipt{created, changed}
			if kind == "cycle" {
				records = append(records, history[2])
			}
			if _, err := retainedHostBindings(records, f.parent.CheckoutID, f.parent.CheckoutRef); !errors.Is(err, ErrStateBlocked) {
				t.Fatalf("%s ancestry accepted: %v", kind, err)
			}
		})
	}
	f.a.binding = closedInspect
	checks := 0
	f.a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
		checks++
		if req.Call != originalCall {
			t.Fatal("reuse replaced the original retained source call")
		}
		return closedRemoval(ctx, req)
	}
	if _, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, removalBridgeParams(f.parent), f.catalog); err != nil || checks != 1 {
		t.Fatalf("reuse was not deduplicated to one complete endpoint proof: checks=%d err=%v", checks, err)
	}
}

func TestRemovalBridgeMultipleKnownEndpointsUseEndpointCounts(t *testing.T) {
	f := hostedExecNew(t, false)
	removalBridgeClosed(t, f)
	dest := f.dest
	dest.EndpointID = "second-known"
	a := &hostedExecAdapter{}
	a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		f.unlocked(t, ctx, "second-capabilities")
		return hostCapabilities{Version: 1, Destination: d, Platforms: []string{runtime.GOOS}, Modes: []string{"create"}}, nil
	}
	a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "second-inspect")
		return hostBindingObservation{Version: 1, Call: req.Call, State: "absent", TopologyRevision: "second-topology"}, nil
	}
	binding := hostBinding{Destination: dest, AssociationRevision: "second-association"}
	a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "second-present")
		return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &binding}, nil
	}
	catalog, err := newHostCatalog([]hostEndpoint{{Destination: dest, Adapter: a}, {Destination: f.dest, Adapter: f.a}})
	if err != nil {
		t.Fatal(err)
	}
	hosted, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecNextID, f.parent.CheckoutID, dest, catalog)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.e.applyHostedOpen(fixtureContext(t), hosted, catalog)
	if err != nil || got.Receipt == nil {
		t.Fatalf("second hosted setup: %+v %v", got, err)
	}
	call, err := hostedOpenCall(*got.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "second-closed-inspect")
		if req.Call != call {
			t.Fatal("second endpoint lost original call")
		}
		return hostBindingObservation{Version: 1, Call: req.Call, State: "fresh", TopologyRevision: "second-closed", Binding: &binding}, nil
	}
	a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
		f.unlocked(t, ctx, "second-closed")
		return hostRemovalObservation{Version: 1, Call: req.Call, Binding: req.Binding, State: "closed", TopologyRevision: "second-closed", BindingCount: 1}, nil
	}
	p := removalBridgeParams(f.parent)
	if _, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, p, catalog); err != nil {
		t.Fatal("per-endpoint counts were confused with global binding count", err)
	}
	if _, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, p, f.catalog); err == nil {
		t.Fatal("second known endpoint was omitted")
	}
}

func TestRemovalBridgeCallbackMutationInvalidatesCapture(t *testing.T) {
	for _, kind := range []string{"required-binding", "target-root", "namespace-control"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			hosted := removalBridgeClosed(t, f)
			original := f.a.removal
			f.a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
				obs, err := original(ctx, req)
				switch kind {
				case "required-binding":
					hosted.HostedOpen.Result.Binding.AssociationRevision = "changed-during-callback"
					data, err := marshalState(hosted)
					if err != nil {
						t.Fatal(err)
					}
					createWrite(t, filepath.Join(f.ns.Root, "operations", hosted.OperationID+".json"), string(data), 0600)
				case "target-root":
					if err := os.Rename(f.parent.Plan.Path, f.parent.Plan.Path+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(f.parent.Plan.Path, 0700); err != nil {
						t.Fatal(err)
					}
				case "namespace-control":
					if err := os.Rename(f.ns.Root, f.ns.Root+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(f.ns.Root, 0700); err != nil {
						t.Fatal(err)
					}
				}
				return obs, err
			}
			if _, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, removalBridgeParams(f.parent), f.catalog); err == nil {
				t.Fatal("callback mutation refreshed the baseline instead of invalidating it")
			}
			if _, err := os.Stat(f.parent.Plan.Path); err != nil {
				t.Fatal("refusal deleted target", err)
			}
		})
	}
}

func TestRemovalBridgeSettledFailureVersusUnresolvedHistory(t *testing.T) {
	for _, outcome := range []string{"failed", "unknown", "pending"} {
		t.Run(outcome, func(t *testing.T) {
			f := hostedExecNew(t, false)
			if outcome == "pending" {
				hostedRecoveryPending(t, f)
			} else {
				present := f.a.present
				f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
					reply, err := present(ctx, req)
					reply.Outcome, reply.Binding = outcome, nil
					if outcome == "failed" {
						reply.Settled, reply.Effect = true, "none"
					} else {
						reply.Settled, reply.Effect = false, "unknown"
					}
					return reply, err
				}
				if _, err := f.e.applyHostedOpen(fixtureContext(t), f.review(t, hostedExecID), f.catalog); err != nil {
					t.Fatal(err)
				}
			}
			// No catalog is positively unbound only when retained calls settled none.
			_, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, removalBridgeParams(f.parent), nil)
			if (err == nil) != (outcome == "failed") {
				t.Fatalf("settlement boundary %s: %v", outcome, err)
			}
		})
	}
}

func TestRemovalBridgeAckStillRequiredBeforeHostCalls(t *testing.T) {
	f := hostedExecNew(t, false)
	for _, kind := range []string{"missing", "unconfirmed", "wrong-ref", "wrong-mode"} {
		p := removalBridgeParams(f.parent)
		switch kind {
		case "missing":
			p.QuiescenceAck = nil
		case "unconfirmed":
			p.QuiescenceAck.Confirmed = false
		case "wrong-ref":
			p.QuiescenceAck.CheckoutRef = digest("another target")
		case "wrong-mode":
			p.Mode = "detected_quiescent"
		}
		p.Force = true
		trace := append([]string(nil), f.trace...)
		if _, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, p, f.catalog); err == nil || !reflect.DeepEqual(trace, f.trace) {
			t.Fatalf("%s bypassed explicit ack or called host: %v", kind, err)
		}
	}
}

// Exercise the aggregator's per-endpoint contract separately from retained
// lineage admission, which currently refuses distinct bindings at one endpoint.
func TestRemovalBridgeEndpointAggregationRequiresCompleteCoherentTopology(t *testing.T) {
	f := hostedExecNew(t, false)
	removalBridgeClosed(t, f)
	p := removalBridgeParams(f.parent)
	capture, err := captureRemovalBridge(fixtureContext(t), f.e, f.root, arc47OtherOperation, p)
	if err != nil || len(capture.bindings) != 1 {
		t.Fatalf("capture: %+v %v", capture, err)
	}
	second := capture.bindings[0]
	second.Call.OperationID = hostedExecNextID
	second.Binding.AssociationRevision = "second-association"
	second.Binding.References.Workspace = "second-workspace"
	capture.bindings = append(capture.bindings, second)
	for _, kind := range []string{"coherent", "incomplete-count", "split-inspect-revision", "split-removal-revision"} {
		t.Run(kind, func(t *testing.T) {
			f.a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
				f.unlocked(t, ctx, "aggregate-inspect")
				var expected hostBinding
				for _, retained := range capture.bindings {
					if retained.Call == req.Call {
						expected = retained.Binding
					}
				}
				revision := "complete-topology"
				if kind == "split-inspect-revision" && req.Call == second.Call {
					revision = "later-topology"
				}
				return hostBindingObservation{Version: 1, Call: req.Call, State: "fresh", TopologyRevision: revision, Binding: &expected}, nil
			}
			f.a.removal = func(ctx context.Context, req hostRemovalRequest) (hostRemovalObservation, error) {
				f.unlocked(t, ctx, "aggregate-closure")
				count, revision := 2, "complete-topology"
				if kind == "incomplete-count" {
					count = 1
				}
				if kind == "split-removal-revision" && req.Call == second.Call {
					revision = "later-topology"
				}
				return hostRemovalObservation{Version: 1, Call: req.Call, Binding: req.Binding, State: "closed", TopologyRevision: revision, BindingCount: count}, nil
			}
			proof, err := collectRemovalAuthority(fixtureContext(t), f.e, capture, arc47OtherOperation, p, f.catalog)
			if (err == nil) != (kind == "coherent") || err == nil && proof == nil {
				t.Fatalf("%s topology: proof=%+v err=%v", kind, proof, err)
			}
		})
	}
}
