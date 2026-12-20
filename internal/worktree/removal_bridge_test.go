//go:build linux || darwin

package worktree

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func retiredHostUnchanged(t *testing.T, before, after map[string]removalAdmissionNode) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatal("retired request changed filesystem entries")
	}
	for path, b := range before {
		a, ok := after[path]
		if !ok || !os.SameFile(b.info, a.info) || b.info.Mode() != a.info.Mode() || b.data != a.data {
			t.Fatalf("retired request changed bytes, identity or mode of %q", path)
		}
		// A refused native apply may create/remove its common coordination lock.
		if !b.info.IsDir() && (b.info.Size() != a.info.Size() || !b.info.ModTime().Equal(a.info.ModTime())) {
			t.Fatalf("retired request rewrote file metadata of %q", path)
		}
	}
}

func removalBridgeParams(parent Receipt) RemoveParams {
	return RemoveParams{CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: parent.CheckoutRef, Confirmed: true}}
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
			review, err := f.e.reviewRemoval(fixtureContext(t), f.root, arc47OtherOperation, f.params())
			if err != nil || !reconciliationHash(review.HostDigest) {
				t.Fatalf("standalone review: %+v %v", review, err)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
			got, err := f.e.applyRemoval(fixtureContext(t), review)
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
			again, err := f.e.applyRemoval(fixtureContext(t), review)
			if err != nil || !again.Historical || again.ObservedGit != nil || again.Receipt == nil || !reflect.DeepEqual(*again.Receipt, *got.Receipt) {
				t.Fatalf("historical replay consulted fresh target: %+v %v", again, err)
			}
		})
	}
}

func TestRetiredKnownAndUnknownBindingsBlockNativeRemoval(t *testing.T) {
	for _, state := range []string{"prepared", "applying", "unknown", "succeeded", "failed"} {
		t.Run(state, func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, false)
			// A pre-history saved native removal must not authorize later history.
			review, err := e.reviewRemoval(fixtureContext(t), root, publicRemoveID, removalBridgeParams(parent))
			if err != nil {
				t.Fatal(err)
			}
			l := reconciliationAcquire(t, root, e)
			r := retiredHostReceipt(t, l, parent, hostedExecID, state, nil)
			retiredHostSave(t, l, r)
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			before := removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path)
			for _, force := range []bool{false, true} {
				params := removalBridgeParams(parent)
				params.Force = force
				_, err := e.reviewRemoval(fixtureContext(t), root, publicRemoveID, params)
				if (err == nil) != (state == "failed") {
					t.Fatalf("force/ack bypassed %s host evidence: force=%v err=%v", state, force, err)
				}
				leftover := params
				leftover.CheckoutID, leftover.OriginOperationID, leftover.Mode = "", parent.OperationID, "recover_leftover"
				if _, err := e.reviewLeftoverRemoval(fixtureContext(t), root, publicRemoveID, leftover); err == nil {
					t.Fatal("leftover mode converted hosted history into recovery authority")
				}
			}
			if state != "failed" {
				if got, err := e.applyRemoval(fixtureContext(t), review); err == nil || got.ObservedGit != nil || got.Receipt != nil {
					t.Fatal("old native saved review bypassed later host history", got, err)
				}
				l = reconciliationAcquire(t, root, e)
				if _, err := l.reviewProtectedRemoval(fixtureContext(t), publicRemoveID, removalBridgeParams(parent), removalHostCheckFunc(removalExecHost)); err == nil {
					t.Fatal("synthetic legacy checker bypassed retained host history")
				}
				if err := l.owner.Close(); err != nil {
					t.Fatal(err)
				}
			}
			retiredHostUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path))
			createAbsent(t, filepath.Join(l.owner.ns.Root, "operations", publicRemoveID+".json"))
		})
	}
}

func TestRetiredMalformedFailureCannotClearHostComponent(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	r := retiredHostReceipt(t, l, parent, hostedExecID, "failed", nil)
	for name, edit := range map[string]func(*Receipt){
		"unsettled": func(r *Receipt) { r.HostedOpen.Result.Settled = false },
		"unknown":   func(r *Receipt) { r.HostedOpen.Result.Effect = "unknown" },
		"binding": func(r *Receipt) {
			r.HostedOpen.Result.Binding = &hostBinding{Destination: hostStateDest, AssociationRevision: "association", References: hostReferences{Workspace: "workspace"}}
		},
		"wrong-ref": func(r *Receipt) { r.HostedOpen.Result.Call.CheckoutRef = digest("another incarnation") },
	} {
		bad := hostedStateClone(t, r)
		edit(&bad)
		if !hostedOpenRemovalBlocked([]Receipt{bad}, parent.CheckoutID) || removalAuthorityCovers([]Receipt{bad}, parent.CheckoutID, parent.CheckoutRef, removalHostCheckFunc(removalExecHost)) {
			t.Fatal("invalid failed/no-effect evidence cleared host component", name)
		}
		if _, err := retainedHostBindings([]Receipt{bad}, parent.CheckoutID, parent.CheckoutRef); err == nil {
			t.Fatal("invalid history admitted retained binding enumeration", name)
		}
	}
}

func TestRetiredSettledNoEffectHistoryAllowsActualNativeRemoval(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "unconfigured", true: "attached"}[initialized], func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, initialized)
			l := reconciliationAcquire(t, root, e)
			failed := retiredHostReceipt(t, l, parent, hostedExecID, "failed", nil)
			retiredHostSave(t, l, failed)
			if !hostedSettledFailure(failed) || hostedOpenRemovalBlocked([]Receipt{failed}, parent.CheckoutID) {
				t.Fatal("validated settled failure did not clear only the host component")
			}
			path := filepath.Join(l.owner.ns.Root, "operations", failed.OperationID+".json")
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			history := removalAdmissionSnapshot(t, path)
			var private map[string]removalAdmissionNode
			if initialized {
				private = removalAdmissionSnapshot(t, e.DataRoot)
			}
			refs := fixtureGit(t, root, "show-ref", "--head")
			review, err := e.reviewRemoval(fixtureContext(t), root, publicRemoveID, removalBridgeParams(parent))
			if err != nil {
				t.Fatal("native removal refused validated no-effect history", err)
			}
			got, err := e.applyRemoval(fixtureContext(t), review)
			removalExecPositive(t, got, err)
			if got.Historical {
				t.Fatal("fixture did not execute native removal")
			}
			createAbsent(t, parent.Plan.Path)
			if refs != fixtureGit(t, root, "show-ref", "--head") {
				t.Fatal("native removal changed branch refs")
			}
			reg, err := ObserveRegistry(fixtureContext(t), e, root)
			if err != nil || len(reg.Entries) != 1 || !reg.Entries[0].Retired {
				t.Fatal("native removal lost its permanent tombstone", reg, err)
			}
			retained, err := e.readHistoricalOperation(fixtureContext(t), root, failed.OperationID)
			if err != nil || !reflect.DeepEqual(retained, failed) {
				t.Fatal("native removal rewrote failed host history", err)
			}
			removalAdmissionUnchanged(t, history, removalAdmissionSnapshot(t, path))
			if initialized {
				removalAdmissionUnchanged(t, private, removalAdmissionSnapshot(t, e.DataRoot))
			} else {
				createAbsent(t, e.DataRoot)
			}
		})
	}
}
