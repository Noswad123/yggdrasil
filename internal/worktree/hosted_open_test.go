//go:build linux || darwin

package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

const hostedExecID = "a1111111-1111-4111-8111-111111111111"
const hostedExecNextID = "a2222222-2222-4222-8222-222222222222"
const hostedExecSiblingID = "a3333333-3333-4333-8333-333333333333"
const hostedExecObservationID = "a4444444-4444-4444-8444-444444444444"

// All callbacks are synchronous; no host, socket, session, or process adapter is used.
type hostedExecAdapter struct {
	caps         func(context.Context, hostDestination) (hostCapabilities, error)
	binding      func(context.Context, hostBindingRequest) (hostBindingObservation, error)
	present      func(context.Context, hostPresentRequest) (hostPresentationReply, error)
	presentation func(context.Context, hostPresentationRequest) (hostPresentationObservation, error)
	removal      func(context.Context, hostRemovalRequest) (hostRemovalObservation, error)
}

var _ hostAdapter = (*hostedExecAdapter)(nil)

func (a *hostedExecAdapter) Capabilities(ctx context.Context, d hostDestination) (hostCapabilities, error) {
	return a.caps(ctx, d)
}
func (a *hostedExecAdapter) InspectBinding(ctx context.Context, r hostBindingRequest) (hostBindingObservation, error) {
	return a.binding(ctx, r)
}
func (a *hostedExecAdapter) Present(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
	return a.present(ctx, r)
}
func (a *hostedExecAdapter) InspectPresentation(ctx context.Context, r hostPresentationRequest) (hostPresentationObservation, error) {
	return a.presentation(ctx, r)
}
func (a *hostedExecAdapter) CheckRemoval(ctx context.Context, r hostRemovalRequest) (hostRemovalObservation, error) {
	return a.removal(ctx, r)
}

type hostedExecFixture struct {
	root        string
	e           Engine
	parent      Receipt
	dest        hostDestination
	a           *hostedExecAdapter
	catalog     *hostCatalog
	trace       []string
	requests    []hostPresentRequest
	pending     Receipt
	pendingFile StateFile
	ns          Namespace
}

func hostedExecNew(t *testing.T, initialized bool) *hostedExecFixture {
	t.Helper()
	f := &hostedExecFixture{dest: hostDestination{AdapterID: "synthetic", EndpointID: "fixture", HostInstance: "instance-v1"}}
	f.root, f.e, f.parent = hostedStateFixture(t, initialized)
	var err error
	f.ns, err = ObserveNamespace(fixtureContext(t), f.e, f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.a = &hostedExecAdapter{}
	f.a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
		f.unlocked(t, ctx, "capabilities")
		if d != f.dest {
			t.Fatal("capability destination changed")
		}
		return hostCapabilities{Version: 1, Destination: d, Platforms: []string{runtime.GOOS}, Modes: []string{"create"}, References: hostReferenceProfile{Workspace: true, RuntimeGeneration: true}}, nil
	}
	f.a.binding = func(ctx context.Context, r hostBindingRequest) (hostBindingObservation, error) {
		f.unlocked(t, ctx, "binding")
		return hostBindingObservation{Version: 1, Call: r.Call, State: "absent", TopologyRevision: "topology-v1"}, nil
	}
	f.a.present = func(ctx context.Context, r hostPresentRequest) (hostPresentationReply, error) {
		f.unlocked(t, ctx, "present")
		f.requests = append(f.requests, r)
		if validateHostPresentRequest(r) != nil || r.Path != f.parent.Plan.Path || r.Mode != "create" || r.ExpectedTopologyRevision != "topology-v1" {
			t.Fatalf("uncorrelated presentation: %+v", r)
		}
		o, err := AcquireOwner(ctx, f.e, f.root, false)
		if err != nil {
			t.Fatal(err)
		}
		err = o.withOwner(func() error {
			var err error
			f.pending, f.pendingFile, err = NewLedger(o).load(r.Call.OperationID)
			return err
		})
		closeErr := o.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("pending observation: %v; release: %v", err, closeErr)
		}
		p := f.pending
		call, err := hostedOpenCall(p)
		if err != nil || call != r.Call || p.Status != "applying" || p.PendingPhase != "presentation" || !uuidPattern.MatchString(p.WorkerEpoch) || p.Phases.Presentation.State != "unknown" || p.Phases.Git.State != "not_attempted" || p.Phases.Attachment.State != "not_attempted" || p.Phases.Setup.State != "not_requested" || p.HostedOpen.Result != nil {
			t.Fatalf("Present preceded durable presentation-only pending: %+v %v", p, err)
		}
		return hostedExecSuccess(r), nil
	}
	f.a.presentation = func(ctx context.Context, _ hostPresentationRequest) (hostPresentationObservation, error) {
		f.unlocked(t, ctx, "presentation-observation")
		t.Fatal("coordinator must not poll or retry the host")
		return hostPresentationObservation{}, ErrStateBlocked
	}
	f.a.removal = func(ctx context.Context, _ hostRemovalRequest) (hostRemovalObservation, error) {
		f.unlocked(t, ctx, "removal")
		t.Fatal("generic host removal must not be wired into the coordinator")
		return hostRemovalObservation{}, ErrStateBlocked
	}
	f.catalog, err = newHostCatalog([]hostEndpoint{{Destination: f.dest, Adapter: f.a}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *hostedExecFixture) unlocked(t *testing.T, ctx context.Context, event string) {
	t.Helper()
	f.trace = append(f.trace, event)
	createAbsent(t, filepath.Join(f.e.DataRoot, f.ns.RepoID, "lock"), filepath.Join(f.ns.CommonDir, managedHookLockName))
	o, err := AcquireOwner(ctx, f.e, f.root, false)
	if err != nil {
		t.Fatalf("%s called with common ownership held: %v", event, err)
	}
	if err := o.Close(); err != nil {
		t.Fatalf("%s callback owner failed healthy close: %v", event, err)
	}
}

func hostedExecSuccess(r hostPresentRequest) hostPresentationReply {
	return hostPresentationReply{Version: 1, Call: r.Call, Outcome: "succeeded", Settled: true, Effect: "created", Binding: &hostBinding{Destination: r.Call.Destination, AssociationRevision: "association-v1", References: hostReferences{Workspace: "workspace-fixture", RuntimeGeneration: "runtime-fixture"}}}
}

func (f *hostedExecFixture) review(t *testing.T, id string) hostedOpenReview {
	t.Helper()
	r, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, id, f.parent.CheckoutID, f.dest, f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func hostedExecRead(t *testing.T, f *hostedExecFixture, id string) Receipt {
	t.Helper()
	r, err := InspectOperation(fixtureContext(t), f.e, f.root, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func hostedExecUnchanged(t *testing.T, before, after map[string]removalAdmissionNode) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("host presentation changed filesystem entry count: %d -> %d", len(before), len(after))
	}
	for path, b := range before {
		a, ok := after[path]
		if !ok || !os.SameFile(b.info, a.info) || b.info.Mode() != a.info.Mode() || b.data != a.data {
			t.Fatalf("host presentation changed bytes, identity, or permissions of %q", path)
		}
		// Healthy ownership probes create/remove a lock in the common directory.
		// Directory timestamps are not immutable Git/configuration evidence.
		if !b.info.IsDir() && (b.info.Size() != a.info.Size() || !b.info.ModTime().Equal(a.info.ModTime())) {
			t.Fatalf("host presentation changed file metadata of %q", path)
		}
	}
}

func hostedExecReplay(t *testing.T, f *hostedExecFixture, review hostedOpenReview, want Receipt) {
	t.Helper()
	before := append([]string(nil), f.trace...)
	files := removalAdmissionSnapshot(t, f.ns.Root)
	got, err := f.e.applyHostedOpen(fixtureContext(t), review, nil)
	if err != nil || !got.Historical || got.ObservedHost != nil || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, want) || !reflect.DeepEqual(before, f.trace) {
		t.Fatalf("exact replay consulted host or lost historical evidence: %+v %v", got, err)
	}
	removalAdmissionUnchanged(t, files, removalAdmissionSnapshot(t, f.ns.Root))
}

func TestHostedExecSuccessReleasesEveryCallbackAndRetainsEpoch(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "unconfigured", true: "attached"}[initialized], func(t *testing.T) {
			f := hostedExecNew(t, initialized)
			before := removalAdmissionSnapshot(t, f.root, f.parent.Plan.Path)
			if initialized {
				beforeStore := removalAdmissionSnapshot(t, f.e.DataRoot)
				defer func() { removalAdmissionUnchanged(t, beforeStore, removalAdmissionSnapshot(t, f.e.DataRoot)) }()
			}
			review := f.review(t, hostedExecID)
			got, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog)
			if err != nil || got.Historical || got.Receipt == nil || got.ObservedHost == nil || got.ObservedHost.Outcome != "succeeded" {
				t.Fatalf("presentation: %+v %v", got, err)
			}
			r := *got.Receipt
			if r.Status != "complete" || r.PendingPhase != "" || r.Phases.Presentation.State != "succeeded" || r.WorkerEpoch != f.pending.WorkerEpoch || r.OwnerEpoch == r.WorkerEpoch || r.Revision != f.pending.Revision+1 || !reflect.DeepEqual(r.HostedOpen.Result, got.ObservedHost) {
				t.Fatalf("ACK lost worker identity or overstated evidence: %+v", r)
			}
			if !reflect.DeepEqual(f.trace, []string{"capabilities", "binding", "capabilities", "binding", "present"}) || len(f.requests) != 1 {
				t.Fatalf("unexpected host calls: %v", f.trace)
			}
			hostedExecUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.parent.Plan.Path))
			if !reflect.DeepEqual(hostedExecRead(t, f, f.parent.OperationID), f.parent) {
				t.Fatal("presentation changed parent Git/attachment history")
			}
			hostedExecReplay(t, f, review, r)
		})
	}
}

func TestHostedExecACKAllowsUnrelatedRegistryAndParentObservation(t *testing.T) {
	f := hostedExecNew(t, false)
	review := f.review(t, hostedExecID)
	original := f.a.present
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		reply, err := original(ctx, req)
		sibling := checkpointRequest(t, f.root, "create", CreateParams{BranchMode: "new", Branch: "hosted-exec-sibling", Path: filepath.Join(filepath.Dir(f.e.StateRoot), "hosted-sibling")})
		sibling.OperationID = hostedExecSiblingID
		createCompleted(t, f.e.createReviewed(ctx, createRequest(t, f.e, sibling)))
		preview, observeErr := previewReconciliation(ctx, f.e, f.root, f.parent.OperationID, hostedExecObservationID)
		if observeErr != nil {
			t.Fatal(observeErr)
		}
		o, acquireErr := AcquireOwner(ctx, f.e, f.root, false)
		if acquireErr != nil {
			t.Fatal(acquireErr)
		}
		_, applyErr := NewLedger(o).applyReconciliation(ctx, preview)
		closeErr := o.Close()
		if applyErr != nil || closeErr != nil {
			t.Fatalf("parent observation: %v; close: %v", applyErr, closeErr)
		}
		file, readErr := readNamespaceReceipt(f.ns, req.Call.OperationID)
		if readErr != nil || !sameStateFile(file, f.pendingFile) {
			t.Fatalf("unrelated progress changed exact pending guard: %v", readErr)
		}
		return reply, err
	}
	got, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog)
	if err != nil || got.Receipt == nil || got.Receipt.Status != "complete" || got.Receipt.WorkerEpoch != f.pending.WorkerEpoch || got.Receipt.OwnerEpoch == f.pending.WorkerEpoch || len(f.requests) != 1 {
		t.Fatalf("directed ACK rejected legitimate unrelated progress: %+v %v", got, err)
	}
	parent := hostedExecRead(t, f, f.parent.OperationID)
	if parent.Revision <= f.parent.Revision || parent.LatestReconciliation == nil || !reflect.DeepEqual(parent.Phases, f.parent.Phases) {
		t.Fatal("parent observation did not advance independently")
	}
	continuity, err := hostedParentContinuity(parent)
	if err != nil || continuity != review.Evidence.ParentContinuityDigest {
		t.Fatalf("legitimate parent observation changed immutable continuity: %v", err)
	}
}

func TestHostedExecUnknownRepliesFenceAllEndpoints(t *testing.T) {
	for _, kind := range []string{"unknown", "error", "echo", "missing-reference", "extra-reference", "host-instance", "oversize", "unsettled-success"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			original := f.a.present
			f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
				r, err := original(ctx, req)
				switch kind {
				case "unknown":
					r = hostPresentationReply{Version: 1, Call: req.Call, Outcome: "unknown", Effect: "unknown"}
				case "error":
					err = errors.New("synthetic lost reply")
				case "echo":
					r.Call.OperationID = hostedExecNextID
				case "missing-reference":
					r.Binding.References.Workspace = ""
				case "extra-reference":
					r.Binding.References.Pane = "unadvertised"
				case "host-instance":
					r.Binding.Destination.HostInstance = "restarted"
				case "oversize":
					r.Binding.References.Workspace = strings.Repeat("x", maxHostResultBytes+1)
				case "unsettled-success":
					r.Settled = false
				}
				return r, err
			}
			got, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog)
			if err != nil || got.Receipt == nil || got.ObservedHost == nil || got.ObservedHost.Outcome != "unknown" || got.Receipt.Status != "uncertain" || got.Receipt.PendingPhase != "presentation" || got.Receipt.Phases.Presentation.State != "unknown" {
				t.Fatalf("unsafe reply was not durably unknown: %+v %v", got, err)
			}
			hostedExecReplay(t, f, review, *got.Receipt)
			before := append([]string(nil), f.trace...)
			other := f.dest
			other.EndpointID = "other-endpoint"
			for _, dest := range []hostDestination{f.dest, other} {
				if _, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecNextID, f.parent.CheckoutID, dest, f.catalog); !errors.Is(err, ErrOperationBusy) {
					t.Fatalf("unknown failed to fence endpoint %q: %v", dest.EndpointID, err)
				}
			}
			if len(f.requests) != 1 || !reflect.DeepEqual(before, f.trace) || !reflect.DeepEqual(hostedExecRead(t, f, f.parent.OperationID), f.parent) {
				t.Fatal("unknown retried a host or lost original creation")
			}
		})
	}
}

func TestHostedExecSettledFailureNeedsNewExplicitOperation(t *testing.T) {
	f := hostedExecNew(t, false)
	review := f.review(t, hostedExecID)
	original := f.a.present
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		_, err := original(ctx, req)
		return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "failed", Settled: true, Effect: "none"}, err
	}
	failed, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog)
	if err != nil || failed.Receipt == nil || failed.Receipt.Status != "complete" || failed.Receipt.PendingPhase != "" || failed.Receipt.ErrorCode != "host_failed" {
		t.Fatalf("settled no-effect failure: %+v %v", failed, err)
	}
	hostedExecReplay(t, f, review, *failed.Receipt)
	f.a.present = original
	next := f.review(t, hostedExecNextID)
	success, err := f.e.applyHostedOpen(fixtureContext(t), next, f.catalog)
	if err != nil || success.Receipt == nil || success.Receipt.Phases.Presentation.State != "succeeded" || len(f.requests) != 2 {
		t.Fatalf("explicit new operation did not succeed: %+v %v", success, err)
	}
	hostedExecReplay(t, f, review, *failed.Receipt)
}

func TestHostedExecAdmissionDriftDoesNotPrepareOrPresent(t *testing.T) {
	for _, kind := range []string{"profile", "restarted", "fresh-binding", "empty-catalog", "nil-catalog", "reuse"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			catalog := f.catalog
			switch kind {
			case "profile", "reuse":
				original := f.a.caps
				f.a.caps = func(ctx context.Context, d hostDestination) (hostCapabilities, error) {
					c, err := original(ctx, d)
					if kind == "reuse" {
						c.Modes = []string{"reuse"}
					} else {
						c.References.Tab = true
					}
					return c, err
				}
			case "restarted":
				d := f.dest
				d.HostInstance = "instance-v2"
				var err error
				catalog, err = newHostCatalog([]hostEndpoint{{Destination: d, Adapter: f.a}})
				if err != nil {
					t.Fatal(err)
				}
			case "fresh-binding":
				original := f.a.binding
				f.a.binding = func(ctx context.Context, req hostBindingRequest) (hostBindingObservation, error) {
					o, err := original(ctx, req)
					o.State, o.Binding = "fresh", hostedExecSuccess(hostPresentRequest{Call: req.Call}).Binding
					return o, err
				}
			case "empty-catalog":
				catalog = &hostCatalog{}
			case "nil-catalog":
				catalog = nil
			}
			before := removalAdmissionSnapshot(t, f.ns.Root, f.parent.Plan.Path)
			got, err := f.e.applyHostedOpen(fixtureContext(t), review, catalog)
			if err == nil || got.Receipt != nil || got.ObservedHost != nil || len(f.requests) != 0 {
				t.Fatalf("admission drift executed: %+v %v", got, err)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.ns.Root, f.parent.Plan.Path))
		})
	}
}

func TestHostedExecPendingAndReleaseFailuresNeverPresent(t *testing.T) {
	for _, kind := range []string{"pending-sync", "pending-publication", "poison-release", "replace-lock"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			hooks := hostedOpenHooks{}
			failure := errors.New("synthetic pending failure")
			if strings.HasPrefix(kind, "pending-") {
				hooks.afterPrepared = func(o *Owner) {
					if kind == "pending-sync" {
						o.hooks.fileSync = func(*os.File) error { return failure }
					} else {
						o.hooks.publish = func(string, string, bool) error { return failure }
					}
				}
			} else {
				hooks.beforeRelease = func(o *Owner) {
					if kind == "poison-release" {
						o.poisoned = true
						return
					}
					path := filepath.Join(o.repo.CommonDir, ownerLockName)
					if err := os.Rename(path, path+".hosted-owned-original"); err != nil {
						t.Fatal(err)
					}
					createWrite(t, path, string(o.lock.Data), 0600)
				}
			}
			got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hooks)
			if err == nil || got.Receipt == nil || got.ObservedHost != nil || len(f.requests) != 0 {
				t.Fatalf("failed release/publication reached Present: %+v %v", got, err)
			}
			want := "applying"
			if strings.HasPrefix(kind, "pending-") {
				want = "prepared"
			}
			if got.Receipt.Status != want {
				t.Fatalf("last confirmed publication = %q, want %q", got.Receipt.Status, want)
			}
		})
	}
}

func TestHostedExecACKRejectsPhysicalAndDirectedTargetChanges(t *testing.T) {
	for _, kind := range []string{"same-bytes-new-inode", "revision", "worker", "parent-immutable", "retired", "root-replacement"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			hooks := hostedOpenHooks{afterPresent: func() {
				if kind == "root-replacement" {
					path := f.parent.Plan.Path
					if err := os.Rename(path, path+".hosted-owned-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					return
				}
				o, err := AcquireOwner(fixtureContext(t), f.e, f.root, false)
				if err != nil {
					t.Fatal(err)
				}
				err = o.withOwner(func() error {
					if kind == "retired" {
						reg, file, _, _, err := readRegistryScope(o.ns)
						if err != nil {
							return err
						}
						for i := range reg.Entries {
							if reg.Entries[i].ID == f.parent.CheckoutID {
								reg.Entries[i].Retired = true
							}
						}
						reg.Revision++
						if err := NewRegistry(o).save(reg, &file); err != nil {
							return err
						}
						_, _, _, _, err = readRegistryScope(o.ns)
						return err
					}
					id := hostedExecID
					if kind == "parent-immutable" {
						id = f.parent.OperationID
					}
					r, file, err := NewLedger(o).load(id)
					if err != nil {
						return err
					}
					data := file.Data
					switch kind {
					case "revision":
						r.Revision++
					case "worker":
						r.WorkerEpoch = hostedExecNextID
					case "parent-immutable":
						r.AttachmentConsent.Initialized = true
					}
					if kind != "same-bytes-new-inode" {
						data, err = marshalState(r)
						if err != nil {
							return err
						}
					}
					path := filepath.Join(o.ns.Root, "operations", id+".json")
					backup := filepath.Join(filepath.Dir(f.e.StateRoot), "hosted-owned-original-"+id+".json")
					if err := os.Rename(path, backup); err != nil {
						return err
					}
					if err := os.WriteFile(path, data, 0600); err != nil {
						return err
					}
					if kind == "same-bytes-new-inode" {
						replaced, err := readNamespaceReceipt(o.ns, id)
						if err != nil || replaced.Identity == file.Identity || string(replaced.Data) != string(file.Data) {
							t.Fatalf("replacement did not preserve bytes and change physical identity: %v", err)
						}
					}
					return nil
				})
				closeErr := o.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("owned metadata mutation: %v; close: %v", err, closeErr)
				}
			}}
			got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hooks)
			if err == nil || got.ObservedHost == nil || got.ObservedHost.Outcome != "succeeded" || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, f.pending) || len(f.requests) != 1 {
				t.Fatalf("stale ACK fabricated completion or lost observed success: %+v %v", got, err)
			}
		})
	}
}

func TestHostedExecACKPublicationFailureRetainsObservedReply(t *testing.T) {
	for _, kind := range []string{"file-sync", "directory-sync", "ambiguous-rename"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			failure := errors.New("synthetic ACK publication failure")
			hooks := hostedOpenHooks{beforeACK: func(o *Owner) {
				switch kind {
				case "file-sync":
					o.hooks.fileSync = func(*os.File) error { return failure }
				case "directory-sync":
					o.hooks.dirSync = func(string) error { return failure }
				case "ambiguous-rename":
					o.hooks.publish = func(from, to string, _ bool) error {
						if err := os.Rename(from, to); err != nil {
							return err
						}
						return failure
					}
				}
			}}
			got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hooks)
			if err == nil || got.ObservedHost == nil || got.ObservedHost.Outcome != "succeeded" || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, f.pending) || len(f.requests) != 1 {
				t.Fatalf("publication failure erased observation or confirmed uncertain write: %+v %v", got, err)
			}
			// A poisoned owner fence is retained; even a fresh operation cannot present.
			if _, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog); err == nil || len(f.requests) != 1 {
				t.Fatal("uncertain ACK publication permitted a second Present")
			}
		})
	}
}

func TestHostedExecCancellationHasNoDetachedACK(t *testing.T) {
	for _, stage := range []string{"before-present", "inside-present", "after-present"} {
		t.Run(stage, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			ctx, cancel := context.WithCancel(fixtureContext(t))
			defer cancel()
			hooks := hostedOpenHooks{}
			switch stage {
			case "before-present":
				hooks.beforePresent = cancel
			case "after-present":
				hooks.afterPresent = cancel
			case "inside-present":
				original := f.a.present
				f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
					r, _ := original(ctx, req)
					cancel()
					<-ctx.Done()
					return r, ctx.Err()
				}
			}
			got, err := f.e.applyHostedOpenWithHooks(ctx, review, f.catalog, hooks)
			if err == nil || got.Receipt == nil || got.Receipt.Status != "applying" || got.Receipt.PendingPhase != "presentation" {
				t.Fatalf("cancellation fabricated settlement: %+v %v", got, err)
			}
			if stage == "before-present" {
				if got.ObservedHost != nil || len(f.requests) != 0 {
					t.Fatal("canceled pending operation called Present")
				}
			} else if got.ObservedHost == nil || len(f.requests) != 1 || stage == "inside-present" && got.ObservedHost.Outcome != "unknown" {
				t.Fatal("canceled synchronous reply was not retained conservatively")
			}
			durable := hostedExecRead(t, f, hostedExecID)
			if !reflect.DeepEqual(durable, *got.Receipt) {
				t.Fatal("canceled call published a detached ACK")
			}
			hostedExecReplay(t, f, review, durable)
			if _, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecNextID, f.parent.CheckoutID, f.dest, f.catalog); !errors.Is(err, ErrOperationBusy) {
				t.Fatalf("canceled pending failed to fence new operation: %v", err)
			}
		})
	}
}

func TestHostedExecACKBusyRetainsPending(t *testing.T) {
	f := hostedExecNew(t, false)
	review := f.review(t, hostedExecID)
	var held *Owner
	defer func() {
		if held != nil {
			if err := held.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hostedOpenHooks{afterPresent: func() {
		var err error
		held, err = AcquireOwner(fixtureContext(t), f.e, f.root, false)
		if err != nil {
			t.Fatal(err)
		}
	}})
	if !errors.Is(err, ErrOperationBusy) || got.ObservedHost == nil || got.ObservedHost.Outcome != "succeeded" || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, f.pending) {
		t.Fatalf("busy ACK lost pending or observation: %+v %v", got, err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	held = nil
	hostedExecReplay(t, f, review, f.pending)
}

func TestHostedExecRetainedPreparedReplaySkipsFreshTargetAndCatalog(t *testing.T) {
	f := hostedExecNew(t, true)
	review := f.review(t, hostedExecID)
	o, err := AcquireOwner(fixtureContext(t), f.e, f.root, false)
	if err != nil {
		t.Fatal(err)
	}
	prepared, _ := hostedStatePrepare(t, NewLedger(o), review, f.parent)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	// Keep the repository usable for normal owner acquisition, but make fresh
	// target admission impossible. Replay must return only the retained receipt.
	if err := os.Rename(f.parent.Plan.Path, f.parent.Plan.Path+".hosted-owned-original"); err != nil {
		t.Fatal(err)
	}
	hostedExecReplay(t, f, review, prepared)
	if len(f.requests) != 0 {
		t.Fatal("prepared replay resumed presentation")
	}
}

func TestHostedExecPublicOpenAndRemovalRemainConservative(t *testing.T) {
	for _, outcome := range []string{"succeeded", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			f := hostedExecNew(t, false)
			before := removalAdmissionSnapshot(t, f.root, f.ns.Root, f.parent.Plan.Path)
			opened := f.e.Handle(fixtureContext(t), checkpointRequest(t, f.root, "open", OpenParams{CheckoutID: f.parent.CheckoutID}))
			if opened.Error != nil || opened.Checkout == nil || opened.Checkout.Path != f.parent.Plan.Path || len(f.trace) != 0 {
				t.Fatalf("public standalone open inferred a host: %+v", opened)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.ns.Root, f.parent.Plan.Path))
			review := f.review(t, hostedExecID)
			if outcome == "unknown" {
				original := f.a.present
				f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
					_, err := original(ctx, req)
					return hostPresentationReply{Version: 1, Call: req.Call, Outcome: "unknown", Effect: "unknown"}, err
				}
			}
			if _, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog); err != nil {
				t.Fatal(err)
			}
			o, err := AcquireOwner(fixtureContext(t), f.e, f.root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := o.Close(); err != nil {
					t.Error(err)
				}
			}()
			for _, force := range []bool{false, true} {
				p := RemoveParams{CheckoutID: f.parent.CheckoutID, CheckoutRef: f.parent.CheckoutRef, Force: force, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: f.parent.CheckoutRef, Confirmed: true}}
				calls := 0
				_, err := NewLedger(o).reviewProtectedRemoval(fixtureContext(t), hostedExecNextID, p, removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
					calls++
					return removalAdmissionWitness(req), nil
				}))
				if err == nil || calls != 0 {
					t.Fatalf("hosted %s bypassed removal fence (force=%v calls=%d): %v", outcome, force, calls, err)
				}
			}
			createAbsent(t, filepath.Join(f.ns.Root, "operations", hostedExecNextID+".json"))
		})
	}
}

func TestHostedExecFinalInvocationFenceRefusesReplacements(t *testing.T) {
	for _, kind := range []string{"root-with-cloned-marker", "same-bytes-marker", "same-bytes-pending"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, false)
			review := f.review(t, hostedExecID)
			var pending Receipt
			var preserved map[string]removalAdmissionNode
			var preservedRoots []string
			got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hostedOpenHooks{beforePresent: func() {
				f.unlocked(t, fixtureContext(t), "before-present-guard")
				pending = hostedExecRead(t, f, hostedExecID)
				if pending.Status != "applying" || pending.PendingPhase != "presentation" || pending.HostedOpen.Result != nil {
					t.Fatal("replacement hook preceded durable pending")
				}
				path := f.parent.Plan.Path
				if kind == "same-bytes-pending" {
					path = filepath.Join(f.ns.Root, "operations", hostedExecID+".json")
				} else if kind == "same-bytes-marker" {
					path = filepath.Join(path, ".git")
				}
				before, statErr := os.Lstat(path)
				if statErr != nil {
					t.Fatal(statErr)
				}
				backup := filepath.Join(filepath.Dir(f.e.StateRoot), "hosted-before-present-original")
				if err := os.Rename(path, backup); err != nil {
					t.Fatal(err)
				}
				if kind == "root-with-cloned-marker" {
					if err := os.Mkdir(path, before.Mode().Perm()); err != nil {
						t.Fatal(err)
					}
					marker := attachmentRead(t, filepath.Join(backup, ".git"))
					createWrite(t, filepath.Join(path, ".git"), string(marker), 0600)
					createWrite(t, filepath.Join(path, "foreign-sentinel"), "owned replacement must survive\n", 0600)
				} else {
					data := attachmentRead(t, backup)
					createWrite(t, path, string(data), before.Mode().Perm())
					if string(attachmentRead(t, path)) != string(data) {
						t.Fatal("replacement failed to preserve exact bytes")
					}
				}
				after, statErr := os.Lstat(path)
				if statErr != nil || os.SameFile(before, after) {
					t.Fatalf("replacement did not change physical identity: %v", statErr)
				}
				preservedRoots = []string{f.parent.Plan.Path, backup}
				if kind == "same-bytes-pending" {
					preservedRoots = append(preservedRoots, path)
				}
				preserved = removalAdmissionSnapshot(t, preservedRoots...)
			}})
			if err == nil || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, pending) || got.ObservedHost != nil || len(f.requests) != 0 {
				t.Fatalf("final invocation fence presented a replacement or lost pending: %+v %v", got, err)
			}
			hostedExecReplay(t, f, review, pending)
			beforeCalls := append([]string(nil), f.trace...)
			if _, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecNextID, f.parent.CheckoutID, f.dest, f.catalog); err == nil {
				t.Fatal("replacement or pending history admitted a fresh presentation")
			}
			if len(f.requests) != 0 || !reflect.DeepEqual(beforeCalls, f.trace) {
				t.Fatal("historical replay or fresh admission resumed Present")
			}
			removalAdmissionUnchanged(t, preserved, removalAdmissionSnapshot(t, preservedRoots...))
		})
	}
}

func TestHostedExecReplyFreezesProducerRetainedBinding(t *testing.T) {
	f := hostedExecNew(t, false)
	review := f.review(t, hostedExecID)
	original := f.a.present
	var producer *hostBinding
	var expected hostPresentationReply
	f.a.present = func(ctx context.Context, req hostPresentRequest) (hostPresentationReply, error) {
		reply, err := original(ctx, req)
		producer = reply.Binding
		captured := *producer
		expected = reply
		expected.Binding = &captured
		return reply, err
	}
	got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hostedOpenHooks{afterPresent: func() {
		f.unlocked(t, fixtureContext(t), "after-present-producer-mutation")
		producer.AssociationRevision = "association-valid-after-present"
		producer.References.Workspace = "workspace-valid-after-present"
		producer.References.RuntimeGeneration = "runtime-valid-after-present"
		mutated := expected
		mutated.Binding = producer
		if err := validateHostPresentationReply(mutated, expected.Call, review.Evidence.Profile.References); err != nil {
			t.Fatalf("producer mutation was not a valid alternate reply: %v", err)
		}
	}})
	if err != nil || got.Receipt == nil || got.Receipt.Status != "complete" || got.ObservedHost == nil || !reflect.DeepEqual(*got.ObservedHost, expected) || !reflect.DeepEqual(got.Receipt.HostedOpen.Result, &expected) || len(f.requests) != 1 {
		t.Fatalf("producer mutation escaped the reply snapshot: %+v %v", got, err)
	}
	producer.AssociationRevision = "association-valid-after-return"
	producer.References.Workspace = "workspace-valid-after-return"
	producer.References.RuntimeGeneration = "runtime-valid-after-return"
	if got.ObservedHost.Binding == producer || got.Receipt.HostedOpen.Result.Binding == producer || !reflect.DeepEqual(*got.ObservedHost, expected) || !reflect.DeepEqual(got.Receipt.HostedOpen.Result, &expected) {
		t.Fatal("returned observation or final receipt aliases the producer binding")
	}
	durable := hostedExecRead(t, f, hostedExecID)
	if !reflect.DeepEqual(durable.HostedOpen.Result, &expected) {
		t.Fatal("ACK persisted producer mutations instead of the captured reply")
	}
	hostedExecReplay(t, f, review, durable)
}

func TestHostedExecACKRejectsSchemaValidReadyParentRewrites(t *testing.T) {
	for _, kind := range []string{"worker-epoch", "attachment-phase-and-effects"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedExecNew(t, kind == "attachment-phase-and-effects")
			review := f.review(t, hostedExecID)
			parentPath := filepath.Join(f.ns.Root, "operations", f.parent.OperationID+".json")
			originalParent := attachmentRead(t, parentPath)
			t.Cleanup(func() {
				if err := os.WriteFile(parentPath, originalParent, 0600); err != nil {
					t.Errorf("restore owned parent metadata: %v", err)
				}
			})
			got, err := f.e.applyHostedOpenWithHooks(fixtureContext(t), review, f.catalog, hostedOpenHooks{afterPresent: func() {
				f.unlocked(t, fixtureContext(t), "after-present-parent-rewrite")
				var rewritten Receipt
				if err := strictJSON(originalParent, &rewritten); err != nil {
					t.Fatal(err)
				}
				if kind == "worker-epoch" {
					if rewritten.WorkerEpoch == hostedExecNextID {
						t.Fatal("fixture worker already equals replacement")
					}
					rewritten.WorkerEpoch = hostedExecNextID
					if rewritten.SettledCreate != nil {
						rewritten.SettledCreate.WorkerEpoch = rewritten.WorkerEpoch
						rewritten.SettledCreate.ReceiptScopeDigest = settledCreateScope(rewritten)
					}
				} else {
					if rewritten.Phases.Attachment.State != "succeeded" || rewritten.AttachmentEffects == nil || !rewritten.AttachmentEffects.Changed {
						t.Fatal("fixture lacks successful attachment effects to rewrite")
					}
					rewritten.Phases.Attachment.State = "already_attached"
					rewritten.AttachmentEffects = &AttachmentEffects{Changed: false, LinksCreated: 0, ReleaseHealthy: true}
				}
				if !hostedOpenParentReady(rewritten) || !reflect.DeepEqual(rewritten.Plan, f.parent.Plan) || !reflect.DeepEqual(rewritten.Intent, f.parent.Intent) || rewritten.IntentDigest != f.parent.IntentDigest {
					t.Fatal("rewrite changed plan/intent or stopped being ready")
				}
				data, err := marshalState(rewritten)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := decodeReceipt(f.ns, rewritten.OperationID, StateFile{Data: data}); err != nil {
					t.Fatalf("parent rewrite is not independently schema-valid: %v", err)
				}
				continuity, err := hostedParentContinuity(rewritten)
				if err != nil || continuity == review.Evidence.ParentContinuityDigest {
					t.Fatalf("parent rewrite failed to change immutable continuity: %v", err)
				}
				// Deliberate raw fixture corruption, not a legitimate ledger update.
				// No owner or adapter call is active while replacing these bytes.
				createWrite(t, parentPath, string(data), 0600)
				if _, _, _, _, err := readRegistryScope(f.ns); !errors.Is(err, ErrStateBlocked) {
					t.Fatalf("continuity mismatch did not block coherent scope: %v", err)
				}
			}})
			if err == nil || got.Receipt == nil || !reflect.DeepEqual(*got.Receipt, f.pending) || got.ObservedHost == nil || len(f.requests) != 1 {
				t.Fatalf("schema-valid parent rewrite acknowledged or lost observation: %+v %v", got, err)
			}
			expected := hostedExecSuccess(f.requests[0])
			if !reflect.DeepEqual(*got.ObservedHost, expected) {
				t.Fatal("refused ACK changed the original validated host success")
			}
			file, readErr := readNamespaceReceipt(f.ns, hostedExecID)
			if readErr != nil || !sameStateFile(file, f.pendingFile) {
				t.Fatalf("refused ACK replaced the last durable pending receipt: %v", readErr)
			}
			beforeCalls := append([]string(nil), f.trace...)
			if _, err := f.e.applyHostedOpen(fixtureContext(t), review, f.catalog); err == nil {
				t.Fatal("incoherent parent scope allowed exact replay")
			}
			if _, err := f.e.reviewHostedOpen(fixtureContext(t), f.root, hostedExecNextID, f.parent.CheckoutID, f.dest, f.catalog); err == nil {
				t.Fatal("incoherent parent scope admitted a new operation")
			}
			if len(f.requests) != 1 || !reflect.DeepEqual(beforeCalls, f.trace) {
				t.Fatal("parent continuity failure retried the host")
			}
		})
	}
}
