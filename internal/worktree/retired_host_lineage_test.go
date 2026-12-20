//go:build linux || darwin

package worktree

import (
	"errors"
	"testing"
)

func TestRetiredHostReuseReverseUUIDPreservesOriginAndRejectsCorruptLineage(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	created := retiredHostReceipt(t, l, parent, hostedExecID, "succeeded", nil)
	originalCall, err := hostedOpenCall(created)
	if err != nil {
		t.Fatal(err)
	}
	binding := *created.HostedOpen.Result.Binding
	history := []Receipt{created}
	source := created.OperationID
	for _, id := range []string{"02222222-2222-4222-8222-222222222222", "01111111-1111-4111-8111-111111111111"} {
		r := retiredHostReceipt(t, l, parent, id, "succeeded", func(p *hostedOpenParams) {
			copy := binding
			p.Mode, p.SourceHostedOperationID, p.ExpectedBinding = "reuse", source, &copy
		})
		history = append(history, r)
		source = id
	}
	reg, _, _, _, err := readRegistryScope(l.owner.ns)
	if err != nil || validateHostedOpenRelations(reg, append([]Receipt{parent}, history...)) != nil {
		t.Fatal("valid retained reuse lineage refused", err)
	}
	for _, records := range [][]Receipt{history, {history[2], history[1], history[0]}, {history[1], history[0], history[2]}} {
		bindings, err := retainedHostBindings(records, parent.CheckoutID, parent.CheckoutRef)
		if err != nil || len(bindings) != 1 || bindings[0].Call != originalCall || bindings[0].Binding != binding {
			t.Fatalf("enumeration changed authoritative origin: %+v %v", bindings, err)
		}
	}
	for _, kind := range []string{"missing-source", "cycle", "root", "binding", "independent-create", "wrong-ref", "cross-source", "profile"} {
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
			case "wrong-ref":
				p.CheckoutRef, changed.Plan.CheckoutRef = digest("other-incarnation"), digest("other-incarnation")
			case "cross-source":
				changed.Intent.SourceDir += "-other"
				changed.Plan.SourceDir = changed.Intent.SourceDir
			case "profile":
				changed.HostedOpen.Profile.References.Tab = true
				p.ExpectedBinding.References.Tab = "extra-tab"
				changed.HostedOpen.Result.Binding.References.Tab = "extra-tab"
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
			if _, err := retainedHostBindings(records, parent.CheckoutID, parent.CheckoutRef); !errors.Is(err, ErrStateBlocked) {
				t.Fatalf("%s ancestry accepted: %v", kind, err)
			}
			if kind == "root" {
				if err := validateHostedOpenRelations(reg, append([]Receipt{parent}, records...)); !errors.Is(err, ErrStateBlocked) {
					t.Fatalf("joined historical relations accepted changed reuse root: %v", err)
				}
			}
		})
	}
}

func TestRetiredHostRetryKeepsFailureContinuityAndRejectsCycles(t *testing.T) {
	root, e, parent := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	failed := retiredHostReceipt(t, l, parent, hostedExecID, "failed", nil)
	hash, err := hostedParentContinuity(failed)
	if err != nil {
		t.Fatal(err)
	}
	retry := retiredHostReceipt(t, l, parent, hostedExecNextID, "succeeded", func(p *hostedOpenParams) { p.RetryOfOperationID, p.RetryOfDigest = failed.OperationID, hash })
	p, err := decodeHostedOpenParams(retry.Intent)
	if err != nil || validateHostedLineage(retry, p, map[string]Receipt{failed.OperationID: failed}) != nil {
		t.Fatal("valid retained retry lineage refused", err)
	}
	for _, kind := range []string{"missing", "worker", "unknown", "source-cycle", "retry-cycle"} {
		changed := hostedStateClone(t, failed)
		records := map[string]Receipt{changed.OperationID: changed}
		switch kind {
		case "missing":
			delete(records, changed.OperationID)
		case "worker":
			changed.WorkerEpoch = hostedExecObservationID
			records[changed.OperationID] = changed
		case "unknown":
			changed.HostedOpen.Result.Settled = false
			records[changed.OperationID] = changed
		default:
			fp, err := decodeHostedOpenParams(changed.Intent)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "source-cycle" {
				fp.Mode, fp.SourceHostedOperationID, fp.ExpectedBinding = "reuse", retry.OperationID, retry.HostedOpen.Result.Binding
			} else {
				fp.RetryOfOperationID, fp.RetryOfDigest = retry.OperationID, hash
			}
			changed.Intent.Params = hostedStateJSON(t, fp)
			if validateHostedAncestry([]Receipt{changed, retry}) == nil {
				t.Fatal("cross-kind source/retry cycle accepted", kind)
			}
			continue
		}
		if validateHostedLineage(retry, p, records) == nil {
			t.Fatal("retry accepted rewritten/missing failure provenance", kind)
		}
	}
}
