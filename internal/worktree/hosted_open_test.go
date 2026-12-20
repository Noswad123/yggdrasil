//go:build linux || darwin

package worktree

import (
	"path/filepath"
	"testing"
)

func TestRetiredHostedGenericWritersCannotResumeHistory(t *testing.T) {
	for _, state := range []string{"prepared", "applying", "unknown", "succeeded", "failed"} {
		root, e, parent := hostedStateFixture(t, false)
		l := reconciliationAcquire(t, root, e)
		r := retiredHostReceipt(t, l, parent, hostedExecID, state, nil)
		retiredHostSave(t, l, r)
		before := removalAdmissionSnapshot(t, l.owner.ns.Root, parent.Plan.Path)
		if _, err := l.Prepare(r.Intent, r.Plan); err != ErrOperationConflict {
			t.Fatal("generic prepare minted hosted authority", err)
		}
		for _, phase := range []string{"git", "attachment", "presentation"} {
			if _, _, err := l.BeginPhase(r.OperationID, r.Revision, phase); err != ErrOperationConflict {
				t.Fatal("generic begin minted hosted worker", phase, err)
			}
		}
		file, err := readNamespaceReceipt(l.owner.ns, r.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		ticket := WorkerTicket{NamespaceID: r.NamespaceID, OperationID: r.OperationID, OriginEpoch: r.WorkerEpoch, Revision: r.Revision, Phase: "presentation", ReceiptIdentity: file.Identity, ReceiptDigest: digest(string(file.Data))}
		if _, err := l.FinishPhase(ticket, "succeeded"); err != ErrOperationConflict {
			t.Fatal("delayed generic ticket acknowledged retired host history", err)
		}
		if phaseSlot(&r.Phases, "presentation") != nil || preparedUnstarted(r) {
			t.Fatal("presentation acquired generic phase/abandonment authority")
		}
		if _, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, hostedExecNextID); err == nil {
			t.Fatal("retired kind admitted prepared abandonment")
		}
		removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, l.owner.ns.Root, parent.Plan.Path))
	}
}

func TestRetiredHostedInspectionValidatesRootsSourceAndJoinedSchemas(t *testing.T) {
	for _, change := range []string{"data-root", "state-root", "source", "registry-version", "parent-continuity"} {
		t.Run(change, func(t *testing.T) {
			root, e, parent := hostedStateFixture(t, false)
			l := reconciliationAcquire(t, root, e)
			choices := OpenParams{CheckoutID: parent.CheckoutID, Presentation: retiredPresentation()}
			r := retiredHostReceipt(t, l, parent, hostedExecID, "succeeded", func(p *hostedOpenParams) { p.Public = &publicHostedIntent{Action: "open", Params: choices} })
			retiredHostSave(t, l, r)
			ns := l.owner.ns
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			source := root
			switch change {
			case "data-root":
				e.DataRoot += "-other"
			case "state-root":
				e.StateRoot += "-other"
			case "source":
				source = parent.Plan.Path
			case "registry-version":
				reg, err := ObserveRegistry(fixtureContext(t), e, root)
				if err != nil {
					t.Fatal(err)
				}
				reg.Version = 99
				createWrite(t, filepath.Join(ns.Root, "operations", "checkouts.json"), string(hostedStateJSON(t, reg)), 0600)
			case "parent-continuity":
				parent.WorkerEpoch = hostedExecNextID
				hostedStateRehash(t, &parent)
				if _, err := decodeReceipt(ns, parent.OperationID, StateFile{Data: hostedStateJSON(t, parent)}); err != nil {
					t.Fatal("parent corruption must remain independently schema-valid", err)
				}
				createWrite(t, filepath.Join(ns.Root, "operations", parent.OperationID+".json"), string(hostedStateJSON(t, parent)), 0600)
			}
			before := removalAdmissionSnapshot(t, root, ns.Root, parent.Plan.Path)
			replay := checkpointRequest(t, source, "open", choices)
			replay.OperationID, replay.Apply = r.OperationID, true
			if got := e.Handle(fixtureContext(t), replay); got.Error == nil {
				t.Fatal("historical replay bypassed roots/source/schema join", change, got)
			}
			inspect := checkpointRequest(t, source, "operation.inspect", InspectParams{OperationID: r.OperationID})
			if got := e.Handle(fixtureContext(t), inspect); got.Error == nil || got.Disposition != "refused" || got.Receipt != nil || got.PresentationReceipt != nil {
				t.Fatal("direct hosted inspection bypassed roots/source/schema join", change, got)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, ns.Root, parent.Plan.Path))
		})
	}
}
