//go:build linux || darwin

package worktree

import (
	"path/filepath"
	"reflect"
	"testing"
)

func retiredCombinedParent(t *testing.T, l *Ledger, parent Receipt) Receipt {
	t.Helper()
	parent = hostedStateClone(t, parent)
	var p CreateParams
	if err := strictJSON(parent.Intent.Params, &p); err != nil {
		t.Fatal(err)
	}
	p.Presentation = retiredPresentation()
	parent.Intent.Params = hostedStateJSON(t, p)
	hostedStateRehash(t, &parent)
	if _, err := decodeReceipt(l.owner.ns, parent.OperationID, StateFile{Data: hostedStateJSON(t, parent)}); err != nil {
		t.Fatal("invalid retained combined parent fixture", err)
	}
	if err := l.owner.withOwner(func() error {
		_, file, err := l.load(parent.OperationID)
		if err != nil {
			return err
		}
		return l.save(parent, &file)
	}); err != nil {
		t.Fatal(err)
	}
	return parent
}

func TestRetiredCombinedAndRegistrationInspectWithoutCatalog(t *testing.T) {
	for _, kind := range []string{"combined", "registration"} {
		for _, childState := range []string{"absent", "prepared", "unknown", "failed", "succeeded"} {
			t.Run(kind+"/"+childState, func(t *testing.T) {
				root, e, native := hostedStateFixture(t, false)
				l := reconciliationAcquire(t, root, e)
				var parent Receipt
				var req Request
				var child *Receipt
				id := ""
				if kind == "combined" {
					parent = retiredCombinedParent(t, l, native)
					var choices CreateParams
					if err := strictJSON(parent.Intent.Params, &choices); err != nil {
						t.Fatal(err)
					}
					req = checkpointRequest(t, root, "create", choices)
					id = createPresentationID(parent.OperationID)
				} else {
					parent = retiredRegistration(t, l, native, false)
					p, err := decodeExistingRegistrationParams(parent.Intent)
					if err != nil {
						t.Fatal(err)
					}
					req = checkpointRequest(t, root, "open", p.OriginalOpen)
					id = registrationPresentationID(parent.OperationID)
				}
				req.OperationID = parent.OperationID
				if childState != "absent" {
					r := retiredHostReceipt(t, l, parent, id, childState, func(p *hostedOpenParams) {
						if kind == "combined" {
							p.CreateOrigin = &createPresentationOrigin{Version: 1, CreateOperationID: parent.OperationID, StageOperationID: id, AdmissionOperationID: id}
						} else {
							p.RegistrationOrigin = parent.OperationID
						}
					})
					retiredHostSave(t, l, r)
					child = &r
				}
				if err := l.owner.Close(); err != nil {
					t.Fatal(err)
				}
				inspect := checkpointRequest(t, root, "operation.inspect", InspectParams{OperationID: parent.OperationID})
				inspect.OperationID = ""
				apply := req
				apply.Apply = true
				before := removalAdmissionSnapshot(t, root, e.StateRoot, native.Plan.Path)
				for _, request := range []Request{req, apply, inspect} {
					got := e.Handle(fixtureContext(t), request)
					if !got.Historical || !reflect.DeepEqual(got.Receipt, &parent) || !reflect.DeepEqual(got.PresentationReceipt, child) || got.Phases == nil {
						t.Fatalf("joined historical metadata lost: %+v", got)
					}
					if child == nil && (got.Disposition != "partial" || got.Phases.Presentation.State != "not_attempted") || child != nil && got.Phases.Presentation != child.Phases.Presentation {
						t.Fatal("inspection invented or collapsed child evidence", got)
					}
				}
				removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, native.Plan.Path))
				if child == nil {
					createAbsent(t, filepath.Join(l.owner.ns.Root, "operations", id+".json"))
				}
			})
		}
	}
}

func TestRetiredComposedRecoveryCannotSubstituteNewerProof(t *testing.T) {
	for _, kind := range []string{"combined", "registration"} {
		t.Run(kind, func(t *testing.T) {
			root, e, native := hostedStateFixture(t, false)
			l := reconciliationAcquire(t, root, e)
			var parent Receipt
			var id string
			if kind == "combined" {
				parent = retiredCombinedParent(t, l, native)
				id = createPresentationID(parent.OperationID)
			} else {
				parent = retiredRegistration(t, l, native, false)
				id = registrationPresentationID(parent.OperationID)
			}
			child := retiredHostReceipt(t, l, parent, id, "unknown", func(p *hostedOpenParams) {
				if kind == "combined" {
					p.CreateOrigin = &createPresentationOrigin{Version: 1, CreateOperationID: parent.OperationID, StageOperationID: id, AdmissionOperationID: id}
				} else {
					p.RegistrationOrigin = parent.OperationID
				}
			})
			proofA := retiredRecoveryReview(t, child, hostedExecObservationID)
			old := retiredRecoveredReceipt(t, child, proofA, "absent")
			retiredHostSave(t, l, old)
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			req := checkpointRequest(t, root, "operation.reconcile", ReconcileParams{Mode: "host"})
			req.OperationID, req.AttemptID = parent.OperationID, proofA.AttemptID
			apply := publicSavedApply(t, publicPlanReply(req, child.Plan, publicPlanEvidence{AttemptID: req.AttemptID, Reconcile: &ReconcileParams{Mode: "host"}, HostRecovery: &proofA}))
			validated, err := e.readHistoricalOperation(fixtureContext(t), root, old.OperationID)
			if err != nil || !reflect.DeepEqual(validated, old) {
				t.Fatal("cannot validate original proof A", err)
			}
			evidence, err := validatePublicPlan(apply)
			if err != nil || !reflect.DeepEqual(evidence.HostRecovery, &validated.HostedOpen.Reconciliation.Review) || validateHostRecoveryRecord(validated, *validated.HostedOpen.Reconciliation) != nil {
				t.Fatal("saved replay did not validate exact proof A", err)
			}
			proofB := retiredRecoveryReview(t, validated, hostedExecNextID)
			newer := retiredRecoveredReceipt(t, validated, proofB, "fresh")
			if newer.IntentDigest != validated.IntentDigest || newer.Revision <= validated.Revision || reflect.DeepEqual(newer.HostedOpen.Reconciliation, validated.HostedOpen.Reconciliation) {
				t.Fatal("replacement did not preserve intent while advancing proof/revision")
			}
			l = reconciliationAcquire(t, root, e)
			if err := l.owner.withOwner(func() error {
				_, file, err := l.load(validated.OperationID)
				if err != nil {
					return err
				}
				if _, err := decodeReceipt(l.owner.ns, newer.OperationID, StateFile{Data: hostedStateJSON(t, newer)}); err != nil {
					return err
				}
				if err := l.save(newer, &file); err != nil {
					return err
				}
				_, _, _, _, err = readRegistryScope(l.owner.ns)
				return err
			}); err != nil {
				t.Fatal("publish schema-valid proof B fixture", err)
			}
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			before := removalAdmissionSnapshot(t, root, e.StateRoot, native.Plan.Path)
			// Model the read boundary after proof A validation, before final composition.
			got := e.publicHostStageReply(fixtureContext(t), apply, &validated, true, nil)
			if got.Error == nil || got.Disposition != "unknown" {
				t.Fatal("composed replay acknowledged a different proof", got)
			}
			if got.PresentationReceipt != nil && !reflect.DeepEqual(got.PresentationReceipt, &validated) {
				t.Fatal("proof B substituted for previously validated proof A", got)
			}
			if got.Receipt != nil && got.Receipt.OperationID == newer.OperationID && !reflect.DeepEqual(got.Receipt, &validated) {
				t.Fatal("proof B leaked through the primary receipt", got)
			}
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, native.Plan.Path))
		})
	}
}

func TestRetiredHistoryCannotBecomeNativeIntentByOmission(t *testing.T) {
	root, e, native := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	parent := retiredCombinedParent(t, l, native)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	var choices CreateParams
	if err := strictJSON(parent.Intent.Params, &choices); err != nil {
		t.Fatal(err)
	}
	before := removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path)
	for _, change := range []string{"omitted", "changed", "native-plan"} {
		p := choices
		if change == "changed" {
			p.Presentation = retiredPresentation()
			p.Presentation.EndpointID = "other"
		} else {
			p.Presentation = nil
		}
		req := checkpointRequest(t, root, "create", p)
		req.OperationID, req.Apply = parent.OperationID, true
		if change == "native-plan" {
			req.Plan = &native.Plan
			req.Expected = &Expected{RepoID: native.Plan.RepoID, InventoryRevision: native.Plan.InventoryRevision, PlanDigest: native.Plan.Digest}
		}
		got := e.Handle(fixtureContext(t), req)
		if got.Error == nil || got.Error.Code != "operation_conflict" || got.Historical || got.Receipt != nil {
			t.Fatal("retired intent became native authority by omission/change", change, got)
		}
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, e.StateRoot, parent.Plan.Path))
}

func TestCreatePresentationOriginCollisionAndTampering(t *testing.T) {
	root, e, native := hostedStateFixture(t, false)
	l := reconciliationAcquire(t, root, e)
	parent := retiredCombinedParent(t, l, native)
	id := createPresentationID(parent.OperationID)
	child := retiredHostReceipt(t, l, parent, id, "succeeded", func(p *hostedOpenParams) {
		p.CreateOrigin = &createPresentationOrigin{Version: 1, CreateOperationID: parent.OperationID, StageOperationID: id, AdmissionOperationID: id}
	})
	p, err := decodeHostedOpenParams(child.Intent)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*hostedOpenParams){
		"stripped":    func(p *hostedOpenParams) { p.CreateOrigin = nil },
		"parent":      func(p *hostedOpenParams) { p.CreateOrigin.CreateOperationID = publicRemoveID },
		"domain":      func(p *hostedOpenParams) { p.CreateOrigin.Version++ },
		"stage":       func(p *hostedOpenParams) { p.CreateOrigin.StageOperationID = publicRemoveID },
		"admission":   func(p *hostedOpenParams) { p.CreateOrigin.AdmissionOperationID = publicRemoveID },
		"destination": func(p *hostedOpenParams) { p.Destination.EndpointID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := p
			origin := *p.CreateOrigin
			changed.CreateOrigin = &origin
			edit(&changed)
			if qualifyCreatePresentationOrigin(child.OperationID, changed, parent, []Receipt{parent, child}) == nil {
				t.Fatal("changed origin was accepted")
			}
		})
	}
	if !uuidPattern.MatchString(id) || id == createPresentationID(publicRemoveID) {
		t.Fatal("stage ID is not canonical and parent-specific")
	}
	collision := parent
	collision.OperationID = id
	if validateCreatePresentationRelations([]Receipt{parent, collision}) == nil {
		t.Fatal("unrelated operation at child identity was adopted")
	}
}
