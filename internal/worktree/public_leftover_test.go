//go:build linux || darwin

package worktree

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPublicLeftoverSavedPlanRecoveryAndReleasedFence(t *testing.T) {
	for _, published := range []bool{false, true} {
		name := "before-registry"
		if published {
			name = "before-create-ACK"
		}
		t.Run(name, func(t *testing.T) {
			f := newLeftoverFixture(t, false, published)
			req := checkpointRequest(t, f.root, "remove", f.params())
			req.OperationID = arc47OtherOperation
			before := removalAdmissionSnapshot(t, f.root, f.storage)
			preview := f.e.Handle(fixtureContext(t), req)
			if preview.Error != nil || preview.Plan == nil || preview.Plan.Mode != "recover_leftover" {
				t.Fatal("public recovery preview", preview.Error)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
			apply := publicSavedApply(t, preview)
			changed := apply
			params := f.params()
			params.OriginOperationID = publicRemoveID
			changed.Params, _ = json.Marshal(params)
			checkpointError(t, f.e.Handle(fixtureContext(t), changed), "operation_conflict")
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
			result := f.e.Handle(fixtureContext(t), apply)
			if result.Error != nil || result.Disposition != "succeeded" || result.Receipt == nil || result.RecoveryOriginReceipt == nil || !leftoverRecovered(*result.RecoveryOriginReceipt) || result.Phases.Git.State != "succeeded" {
				t.Fatalf("public recovery: %+v", result)
			}
			if result.RecoveryOriginReceipt.Phases.Git.State != "unknown" || result.RecoveryOriginReceipt.WorkerEpoch != f.origin.WorkerEpoch {
				t.Fatal("cleanup rewrote original execution history")
			}
			createAbsent(t, f.origin.Plan.Path)
			// Joined child/tombstone proof releases only the logical active fence.
			// The retained original must not indefinitely block unrelated Git work.
			next := checkpointRequest(t, f.root, "create", CreateParams{BranchMode: "new", Branch: "after-recovery", Path: filepath.Join(f.storage, "next-checkout")})
			next.OperationID = publicRemoveID
			created := f.e.Handle(fixtureContext(t), publicSavedApply(t, f.e.Handle(fixtureContext(t), next)))
			if created.Error != nil || created.Phases.Git.State != "succeeded" {
				t.Fatal("permanent joined proof did not release the original fence", created.Error)
			}
			// A new filesystem appearance never makes historical cleanup run again.
			marker := filepath.Join(f.origin.Plan.Path, "replacement")
			if err := os.Mkdir(f.origin.Plan.Path, 0700); err != nil {
				t.Fatal(err)
			}
			createWrite(t, marker, "keep replacement", 0600)
			replay := f.e.Handle(fixtureContext(t), apply)
			if replay.Error != nil || !replay.Historical || !reflect.DeepEqual(replay.Receipt, result.Receipt) || !reflect.DeepEqual(replay.RecoveryOriginReceipt, result.RecoveryOriginReceipt) || string(attachmentRead(t, marker)) != "keep replacement" {
				t.Fatal("historical cleanup changed target or evidence", replay.Error)
			}
		})
	}
}

func TestPublicLeftoverReplayRejectsBrokenRecoveryJoin(t *testing.T) {
	for _, broken := range []string{"missing-tombstone", "live-tombstone", "wrong-child", "missing-child"} {
		t.Run(broken, func(t *testing.T) {
			f := newLeftoverFixture(t, false, false)
			req := checkpointRequest(t, f.root, "remove", f.params())
			req.OperationID = arc47OtherOperation
			apply := publicSavedApply(t, f.e.Handle(fixtureContext(t), req))
			result := f.e.Handle(fixtureContext(t), apply)
			if result.Error != nil || result.RecoveryOriginReceipt == nil {
				t.Fatal("fixture recovery failed", result.Error)
			}
			ns, err := ObserveNamespace(fixtureContext(t), f.e, f.root)
			if err != nil {
				t.Fatal(err)
			}
			switch broken {
			case "missing-tombstone", "live-tombstone":
				reg, err := ObserveRegistry(fixtureContext(t), f.e, f.root)
				if err != nil {
					t.Fatal(err)
				}
				if broken == "missing-tombstone" {
					reg.Entries = []CheckoutRegistration{}
				} else {
					reg.Entries[0].Retired = false
				}
				reg.Revision++
				data, err := marshalState(reg)
				if err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(ns.Root, "operations", "checkouts.json"), string(data)+"\n", 0600)
			case "wrong-child":
				origin := *result.RecoveryOriginReceipt
				proof := *origin.LeftoverRecovery
				proof.OperationID = publicRemoveID
				origin.LeftoverRecovery = &proof
				origin.Revision++
				data, err := marshalState(origin)
				if err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(ns.Root, "operations", origin.OperationID+".json"), string(data)+"\n", 0600)
			case "missing-child":
				if err := os.Remove(filepath.Join(ns.Root, "operations", req.OperationID+".json")); err != nil {
					t.Fatal(err)
				}
			}
			before := removalAdmissionSnapshot(t, f.root, f.storage)
			replay := f.e.Handle(fixtureContext(t), apply)
			wantCode, wantDisposition := "outcome_unknown", "unknown"
			if broken == "missing-child" {
				wantCode, wantDisposition = "state_blocked", "refused"
			}
			if replay.Error == nil || replay.Error.Code != wantCode || replay.Disposition != wantDisposition || replay.RecoveryOriginReceipt != nil {
				t.Fatal("public replay accepted a broken child/origin/tombstone relation", replay.Error, replay.Disposition)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
		})
	}
}
