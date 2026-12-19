//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func removalStateJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func removalStateReview(t *testing.T, f removalAdmissionFixture) protectedRemovalReview {
	t.Helper()
	r, err := f.l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, f.params(), removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
		return removalAdmissionWitness(req), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func removalStatePrepare(t *testing.T, f removalAdmissionFixture, review protectedRemovalReview) (Receipt, StateFile) {
	t.Helper()
	var r Receipt
	var file StateFile
	if err := f.l.owner.withOwner(func() error {
		var err error
		r, file, err = f.l.prepareRemovalLocked(review, f.parent)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r, file
}

func removalStateBegin(t *testing.T, l *Ledger, r Receipt, file StateFile) (WorkerTicket, Receipt, StateFile) {
	t.Helper()
	var ticket WorkerTicket
	var pending Receipt
	var pendingFile StateFile
	if err := l.owner.withOwner(func() error {
		var err error
		ticket, pending, pendingFile, err = l.beginRemovalLocked(r, file)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ticket, pending, pendingFile
}

func removalStateClone(t *testing.T, r Receipt) Receipt {
	t.Helper()
	var copy Receipt
	if err := json.Unmarshal(removalStateJSON(t, r), &copy); err != nil {
		t.Fatal(err)
	}
	return copy
}

func removalStateRehash(t *testing.T, r *Receipt) {
	t.Helper()
	var err error
	r.Intent, r.IntentDigest, err = canonicalIntent(r.Intent)
	if err != nil {
		t.Fatal(err)
	}
	r.Plan.OriginalIntentDigest = r.IntentDigest
	r.Plan.Digest, err = planDigest(r.Plan)
	if err != nil {
		t.Fatal(err)
	}
}

func TestRemovalStateRequiredClosedEvidence(t *testing.T) {
	f := removalAdmissionNew(t, false)
	r, _ := removalStatePrepare(t, f, removalStateReview(t, f))
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(removalStateJSON(t, r), &envelope); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope["removal"], &fields); err != nil || len(fields) != 16 {
		t.Fatal("removal must encode exactly sixteen required fields", err)
	}
	if string(fields["dirty"]) != "false" || string(fields["loss_entries"]) != "0" {
		t.Fatal("clean loss evidence was omitted")
	}
	for name := range fields {
		for _, kind := range []string{"missing", "null", "case", "duplicate"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				copy := make(map[string]json.RawMessage, len(fields))
				for k, v := range fields {
					copy[k] = v
				}
				switch kind {
				case "missing":
					delete(copy, name)
				case "null":
					copy[name] = json.RawMessage("null")
				case "case":
					delete(copy, name)
					copy[strings.ToUpper(name)] = fields[name]
				}
				raw := removalStateJSON(t, copy)
				if kind == "duplicate" {
					raw = append(append(raw[:len(raw)-1], ','), []byte(string(removalStateJSON(t, name))+":"+string(fields[name])+"}")...)
				}
				envelope["removal"] = raw
				if _, err := decodeReceipt(f.l.owner.ns, r.OperationID, StateFile{Data: removalStateJSON(t, envelope)}); err != ErrStateBlocked {
					t.Fatal("incomplete or non-closed removal evidence decoded", err)
				}
			})
		}
	}
	for _, raw := range []string{"null", "{}", "[]"} {
		envelope["removal"] = json.RawMessage(raw)
		if _, err := decodeReceipt(f.l.owner.ns, r.OperationID, StateFile{Data: removalStateJSON(t, envelope)}); err != ErrStateBlocked {
			t.Fatal("explicit invalid removal became legacy metadata", raw, err)
		}
	}
	fields["extra"] = json.RawMessage("true")
	envelope["removal"] = removalStateJSON(t, fields)
	if _, err := decodeReceipt(f.l.owner.ns, r.OperationID, StateFile{Data: removalStateJSON(t, envelope)}); err != ErrStateBlocked {
		t.Fatal("unknown evidence field accepted", err)
	}
}

func TestRemovalStateBindingAndGitOnlyShape(t *testing.T) {
	f := removalAdmissionNew(t, false)
	r, _ := removalStatePrepare(t, f, removalStateReview(t, f))
	for name, mutate := range map[string]func(*Receipt){
		"version":                 func(r *Receipt) { r.Removal.Version++ },
		"registry UUID":           func(r *Receipt) { r.Removal.RegistryID = "invalid" },
		"target UUID":             func(r *Receipt) { r.Removal.CheckoutID = reconciliationAttemptB },
		"creation self reference": func(r *Receipt) { r.Removal.CreationOperationID = r.OperationID },
		"zero parent revision":    func(r *Receipt) { r.Removal.ParentRevision = 0 },
		"max parent revision":     func(r *Receipt) { r.Removal.ParentRevision = math.MaxUint64 },
		"parent identity":         func(r *Receipt) { r.Removal.ParentIdentityDigest = "bad" },
		"parent bytes":            func(r *Receipt) { r.Removal.ParentReceiptDigest = "bad" },
		"scope":                   func(r *Receipt) { r.Removal.ReviewScopeDigest = "bad" },
		"protection":              func(r *Receipt) { r.Removal.ProtectionDigest = "bad" },
		"host":                    func(r *Receipt) { r.Removal.HostDigest = "bad" },
		"loss":                    func(r *Receipt) { r.Removal.LossDigest = "bad" },
		"root":                    func(r *Receipt) { r.Removal.TargetRootIdentity = "" },
		"negative loss":           func(r *Receipt) { r.Removal.LossEntries = -1 },
		"excess loss":             func(r *Receipt) { r.Removal.LossEntries = 4097 },
		"dirty mismatch":          func(r *Receipt) { r.Removal.Dirty = true },
		"dirty without force":     func(r *Receipt) { r.Removal.Dirty, r.Removal.LossEntries = true, 1 },
		"mode":                    func(r *Receipt) { r.Plan.Mode = "automatic" },
		"force":                   func(r *Receipt) { r.Plan.Force = true },
		"ack absent":              func(r *Receipt) { r.Plan.QuiescenceAck = nil },
		"ack unconfirmed":         func(r *Receipt) { r.Plan.QuiescenceAck.Confirmed = false },
		"ack ref":                 func(r *Receipt) { r.Plan.QuiescenceAck.CheckoutRef = "other" },
		"target ref":              func(r *Receipt) { r.Plan.CheckoutRef = "other" },
		"creation registry slot":  func(r *Receipt) { r.RegistryID, r.ProposedCheckoutID = f.parent.RegistryID, f.parent.CheckoutID },
		"creation checkout slot": func(r *Receipt) {
			r.RegistryID, r.ProposedCheckoutID, r.CheckoutID, r.CheckoutRef = f.parent.RegistryID, f.parent.CheckoutID, f.parent.CheckoutID, f.parent.CheckoutRef
		},
		"consent absent":     func(r *Receipt) { r.AttachmentConsent = nil },
		"managed hook":       func(r *Receipt) { r.ManagedHookDigest = digest("hook") },
		"reconciliation":     func(r *Receipt) { r.LatestReconciliation = &reconciliationRecord{} },
		"attachment effects": func(r *Receipt) { r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true} },
		"attachment phase":   func(r *Receipt) { r.Phases.Attachment.State = "unconfigured" },
		"setup":              func(r *Receipt) { r.Phases.Setup.State = "succeeded" },
		"presentation":       func(r *Receipt) { r.Phases.Presentation.State = "succeeded" },
		"prepared worker":    func(r *Receipt) { r.WorkerEpoch = f.l.owner.epoch },
		"prepared error":     func(r *Receipt) { r.ErrorCode = "removal_not_started" },
	} {
		t.Run(name, func(t *testing.T) {
			copy := removalStateClone(t, r)
			mutate(&copy)
			removalStateRehash(t, &copy)
			if _, err := decodeReceipt(f.l.owner.ns, copy.OperationID, StateFile{Data: removalStateJSON(t, copy)}); err != ErrStateBlocked {
				t.Fatal("invalid typed binding decoded after recomputing digests", err)
			}
		})
	}
}

func TestRemovalStateRoundTripAndGenericBoundary(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent store", true: "initialized store"}[initialized], func(t *testing.T) {
			f := removalAdmissionNew(t, initialized)
			parentFile, err := readNamespaceReceipt(f.l.owner.ns, f.parent.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			registryFile, err := readNamespaceRegistry(f.l.owner.ns)
			if err != nil {
				t.Fatal(err)
			}
			review := removalStateReview(t, f)
			r, file := removalStatePrepare(t, f, review)
			if r.Version != 1 || r.Intent.Action != "remove" || r.Phases != emptyPhases() || r.Status != "prepared" || r.Removal == nil || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.AttachmentConsent == f.parent.AttachmentConsent || !reflect.DeepEqual(r.AttachmentConsent, f.parent.AttachmentConsent) {
				t.Fatalf("typed removal lost consent or acquired creation authority: %+v", r)
			}
			if !reflect.DeepEqual(r, arc47Read(t, f.l.owner, r.OperationID)) || r.Removal.ParentReceiptDigest != digest(string(parentFile.Data)) || r.Removal.ParentIdentityDigest != digest("removal-parent", parentFile.Identity) || r.Removal.ReviewScopeDigest != review.ScopeDigest {
				t.Fatal("prepared receipt lost reviewed physical witnesses")
			}
			for _, phase := range []string{"git", "attachment"} {
				if _, _, err := f.l.BeginPhase(r.OperationID, r.Revision, phase); err != ErrOperationConflict {
					t.Fatal("generic begin admitted typed removal", phase, err)
				}
			}
			ticket, pending, pendingFile := removalStateBegin(t, f.l, r, file)
			if ticket.Phase != "git" || ticket.Revision != pending.Revision || ticket.ReceiptIdentity != pendingFile.Identity || ticket.ReceiptDigest != digest(string(pendingFile.Data)) || pending.PendingPhase != "git" || pending.Phases.Git.State != "unknown" || pending.Status != "applying" || pending.Revision != r.Revision+1 || pending.Phases.Attachment.State != "not_attempted" {
				t.Fatalf("typed begin did not bind one physical Git worker: %+v %+v", ticket, pending)
			}
			if _, err := f.l.FinishPhase(ticket, "succeeded"); err != ErrOperationConflict {
				t.Fatal("generic finish accepted typed worker", err)
			}
			if err := f.l.owner.withOwner(func() error {
				_, err := f.l.finishRemovalLocked(ticket, pendingFile, "succeeded", "")
				return err
			}); err != ErrOperationConflict {
				t.Fatal("success was published without registry retirement", err)
			}
			var final Receipt
			if err := f.l.owner.withOwner(func() error {
				var err error
				final, err = f.l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if final.Status != "complete" || final.PendingPhase != "" || final.Phases.Git.State != "failed" || final.ErrorCode != "removal_not_started" || !reflect.DeepEqual(final, arc47Read(t, f.l.owner, r.OperationID)) {
				t.Fatal("known pre-command refusal did not round trip")
			}
			if err := f.l.owner.withOwner(func() error {
				_, err := f.l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
				return err
			}); err != ErrStaleReceipt {
				t.Fatal("old worker ACK survived publication", err)
			}
			afterParent, err := readNamespaceReceipt(f.l.owner.ns, f.parent.OperationID)
			if err != nil || !sameStateFile(parentFile, afterParent) || !bytes.Equal(parentFile.Data, afterParent.Data) {
				t.Fatal("removal rewrote creation parent", err)
			}
			afterRegistry, err := readNamespaceRegistry(f.l.owner.ns)
			if err != nil || !sameStateFile(registryFile, afterRegistry) {
				t.Fatal("pre-command failure changed registry", err)
			}
			if initialized {
				attachmentLinks(t, f.parent.Plan.Path, f.m)
			} else {
				createAbsent(t, f.e.DataRoot)
			}
		})
	}
}

func TestRemovalStateUnsafeFailureAndUnknownRemainFenced(t *testing.T) {
	f := removalAdmissionNew(t, false)
	intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
	other := arc47Prepare(t, f.l, intent, plan)
	r, file := removalStatePrepare(t, f, removalStateReview(t, f))
	ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
	for _, code := range []string{"", "removal_command_failed", "removal_cleanup_unconfirmed", "arbitrary"} {
		before := fixtureFiles(t, f.l.owner.ns.Root)
		if err := f.l.owner.withOwner(func() error {
			_, err := f.l.finishRemovalLocked(ticket, pendingFile, "failed", code)
			return err
		}); err != ErrOperationConflict {
			t.Fatal("post-start ambiguity became known failure", code, err)
		}
		checkpointUnchanged(t, f.l.owner.ns.Root, before)
	}
	if err := f.l.owner.withOwner(func() error {
		final, err := f.l.finishRemovalLocked(ticket, pendingFile, "unknown", "removal_command_failed")
		if err == nil && (final.Status != "uncertain" || final.PendingPhase != "git" || final.Phases.Git.State != "unknown") {
			t.Fatal("unknown outcome erased global Git fence")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.l.BeginPhase(other.OperationID, other.Revision, "git"); err != ErrOperationBusy {
		t.Fatal("unrelated Git launch ignored uncertain removal", err)
	}
}

func TestRemovalStateFreshTransitionsRequireExactParent(t *testing.T) {
	for _, transition := range []string{"prepare", "begin", "finalize"} {
		for _, drift := range []string{"revision", "identity", "bytes"} {
			t.Run(transition+"/"+drift, func(t *testing.T) {
				f := removalAdmissionNew(t, false)
				review := removalStateReview(t, f)
				var r Receipt
				var file StateFile
				var ticket WorkerTicket
				if transition != "prepare" {
					r, file = removalStatePrepare(t, f, review)
				}
				if transition == "finalize" {
					ticket, r, file = removalStateBegin(t, f.l, r, file)
				}
				if err := f.l.owner.withOwner(func() error {
					parent, parentFile, err := f.l.load(f.parent.OperationID)
					if err != nil {
						return err
					}
					path := filepath.Join(f.l.owner.ns.Root, "operations", parent.OperationID+".json")
					switch drift {
					case "revision":
						parent.Revision++
						if err := f.l.save(parent, &parentFile); err != nil {
							return err
						}
					case "identity":
						if err := os.Rename(path, filepath.Join(f.storage, "held-parent.json")); err != nil {
							return err
						}
						createWrite(t, path, string(parentFile.Data), 0600)
					case "bytes":
						createWrite(t, path, string(parentFile.Data)+"\n", 0600)
					}
					_, changedFile, err := f.l.load(parent.OperationID)
					if err != nil {
						return err
					}
					if drift == "identity" && (changedFile.Identity == parentFile.Identity || !bytes.Equal(changedFile.Data, parentFile.Data)) || drift == "bytes" && (changedFile.Identity != parentFile.Identity || bytes.Equal(changedFile.Data, parentFile.Data)) {
						t.Fatal("fixture did not isolate requested witness drift")
					}
					if _, _, _, _, err := readRegistryScope(f.l.owner.ns); err != nil {
						return err
					}
					before := fixtureFiles(t, f.l.owner.ns.Root)
					switch transition {
					case "prepare":
						_, _, err = f.l.prepareRemovalLocked(review, f.parent)
					case "begin":
						_, _, _, err = f.l.beginRemovalLocked(r, file)
					case "finalize":
						_, err = f.l.finishRemovalLocked(ticket, file, "failed", "removal_not_started")
					}
					if err != ErrStaleReceipt {
						t.Fatal("fresh transition adopted changed parent witness", err)
					}
					checkpointUnchanged(t, f.l.owner.ns.Root, before)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestRemovalStatePrepareUsesReviewedFullScope(t *testing.T) {
	f := removalAdmissionNew(t, false)
	review := removalStateReview(t, f)
	intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
	arc47Prepare(t, f.l, intent, plan)
	before := fixtureFiles(t, f.l.owner.ns.Root)
	if err := f.l.owner.withOwner(func() error {
		_, _, err := f.l.prepareRemovalLocked(review, f.parent)
		return err
	}); err != ErrStaleReceipt {
		t.Fatal("new unrelated receipt did not invalidate reviewed full scope", err)
	}
	checkpointUnchanged(t, f.l.owner.ns.Root, before)
}

func TestRemovalStatePendingReplacementIsNotWorkerAuthority(t *testing.T) {
	f := removalAdmissionNew(t, false)
	r, file := removalStatePrepare(t, f, removalStateReview(t, f))
	ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
	if err := f.l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.l.owner.ns.Root, "operations", r.OperationID+".json")
	if err := os.Rename(path, filepath.Join(f.storage, "held-pending.json")); err != nil {
		t.Fatal(err)
	}
	createWrite(t, path, string(pendingFile.Data), 0600)
	f.l = reconciliationAcquire(t, f.root, f.e)
	before := fixtureFiles(t, f.l.owner.ns.Root)
	if err := f.l.owner.withOwner(func() error {
		_, err := f.l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
		return err
	}); err != ErrStaleReceipt {
		t.Fatal("same-byte pending replacement adopted old worker ticket", err)
	}
	checkpointUnchanged(t, f.l.owner.ns.Root, before)
}

func TestRemovalStateRelationsBlockBadAssociations(t *testing.T) {
	for _, kind := range []string{"missing parent", "original intent", "original plan", "consent", "registry", "checkout", "future revision", "registry association"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			r, _ := removalStatePrepare(t, f, removalStateReview(t, f))
			if err := f.l.owner.withOwner(func() error {
				switch kind {
				case "missing parent":
					r.Removal.CreationOperationID = reconciliationAttemptB
				case "original intent":
					r.Removal.CreationIntentDigest = digest("different intent")
				case "original plan":
					r.Removal.CreationPlanDigest = digest("different plan")
				case "consent":
					r.AttachmentConsent.ConfigDigest = digest("different original consent")
				case "registry":
					r.Removal.RegistryID = reconciliationAttemptB
				case "checkout":
					r.Removal.CheckoutID = reconciliationAttemptB
					var p RemoveParams
					if err := json.Unmarshal(r.Intent.Params, &p); err != nil {
						return err
					}
					p.CheckoutID = reconciliationAttemptB
					r.Intent.Params = removalStateJSON(t, p)
					removalStateRehash(t, &r)
				case "future revision":
					r.Removal.ParentRevision++
				case "registry association":
					reg, _, _, _, err := readRegistryScope(f.l.owner.ns)
					if err != nil {
						return err
					}
					reg.Entries[0].OperationID = reconciliationAttemptB
					createWrite(t, filepath.Join(f.l.owner.ns.Root, "operations", "checkouts.json"), string(removalStateJSON(t, reg)), 0600)
				}
				// Owned fixture corruption tests the collection reader, not admission.
				createWrite(t, filepath.Join(f.l.owner.ns.Root, "operations", r.OperationID+".json"), string(removalStateJSON(t, r)), 0600)
				_, _, _, _, err := readRegistryScope(f.l.owner.ns)
				return err
			}); err != ErrStateBlocked {
				t.Fatal("bad removal association did not fence collection", err)
			}
		})
	}
}

func TestRemovalStateRetirementAndReservedFinalization(t *testing.T) {
	f := removalAdmissionNew(t, false)
	parentFile, err := readNamespaceReceipt(f.l.owner.ns, f.parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	reg, registryFile, _, _, err := readRegistryScope(f.l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	// A retained tombstone has no current target to inspect. Keep it alongside
	// the live registration to prove retirement preserves unrelated history.
	if err := f.l.owner.withOwner(func() error {
		other := removalStateClone(t, f.parent)
		// This synthetic historical tombstone represents a legacy create, not
		// another invocation bearing the live fixture's settled identity witness.
		other.SettledCreate = nil
		other.OperationID, other.Plan.OperationID = reconciliationAttemptA, reconciliationAttemptA
		other.ProposedCheckoutID = "55555555-5555-4555-8555-555555555555"
		other.CheckoutID, other.CheckoutRef = other.ProposedCheckoutID, digest("retired historical checkout")
		other.Plan.Path = filepath.Join(f.storage, "absent-historical-checkout")
		other.Plan.ParentPath, other.Plan.Branch = f.storage, "retired-historical-branch"
		other.Intent.Params = removalStateJSON(t, CreateParams{BranchMode: "new", Branch: other.Plan.Branch, Path: other.Plan.Path})
		removalStateRehash(t, &other)
		if err := f.l.save(other, nil); err != nil {
			return err
		}
		reg.Entries = append(reg.Entries, CheckoutRegistration{ID: other.CheckoutID, OperationID: other.OperationID, Path: other.Plan.Path, CheckoutRef: other.CheckoutRef, Branch: other.Plan.Branch, Head: other.Plan.BaseCommit, Retired: true})
		reg.Revision++
		if err := NewRegistry(f.l.owner).save(reg, &registryFile); err != nil {
			return err
		}
		registryFile = f.l.owner.lastPublication
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Two retained creation slots and one newly admitted removal slot.
	f.l.limits.records, f.l.limits.active = 3, 1
	review := removalStateReview(t, f)
	r, file := removalStatePrepare(t, f, review)
	ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
	f.l.limits = ledgerLimits{1, 1, 1, 1}
	if err := f.l.owner.withOwner(func() error {
		before := fixtureFiles(t, f.l.owner.ns.Root)
		_, _, err := f.l.retireRemovalRegistryLocked(ticket, pendingFile, registryFile)
		if err != ErrStateBlocked {
			t.Fatal("root-present retirement was treated as absence proof", err)
		}
		checkpointUnchanged(t, f.l.owner.ns.Root, before)
		// Only this fixture-owned target is removed. Install before synchronous Git;
		// confirm both root and Git registration absence before committing the permit.
		if err := f.l.owner.installRemovalAbsenceLocked(ticket, r.Plan.Path, r.Removal.TargetRootIdentity); err != nil {
			return err
		}
		fixtureGit(t, f.root, "worktree", "remove", r.Plan.Path)
		createAbsent(t, r.Plan.Path)
		snapshot, err := Discover(fixtureContext(t), f.root)
		if err != nil {
			return err
		}
		for _, checkout := range snapshot.Checkouts {
			if checkout.Path == r.Plan.Path || checkout.CheckoutRef == r.Plan.CheckoutRef {
				t.Fatal("Git registration survived owned fixture removal")
			}
		}
		if err := f.l.owner.commitRemovalAbsenceLocked(ticket); err != nil {
			return err
		}
		retired, _, err := f.l.retireRemovalRegistryLocked(ticket, pendingFile, registryFile)
		if err != nil {
			return err
		}
		want := reg
		want.Entries = append([]CheckoutRegistration(nil), reg.Entries...)
		want.Revision++
		for i := range want.Entries {
			if want.Entries[i].ID == f.parent.CheckoutID {
				want.Entries[i].Retired = true
			}
		}
		if !reflect.DeepEqual(retired, want) {
			t.Fatal("retirement changed more than target tombstone and registry revision")
		}
		_, _, records, _, err := readRegistryScope(f.l.owner.ns)
		if err != nil || len(records) != 3 {
			t.Fatal("pending plus retired must remain readable", err)
		}
		final, err := f.l.finishRemovalLocked(ticket, pendingFile, "succeeded", "")
		if err != nil {
			return err
		}
		if final.Status != "complete" || final.PendingPhase != "" || final.Phases.Git.State != "succeeded" {
			t.Fatal("reserved final ACK did not complete")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fixtureGit(t, f.root, "rev-parse", "refs/heads/"+f.parent.Plan.Branch) != f.parent.Plan.BaseCommit {
		t.Fatal("retirement deleted or moved creation branch")
	}
	afterParent, err := readNamespaceReceipt(f.l.owner.ns, f.parent.OperationID)
	if err != nil || !sameStateFile(parentFile, afterParent) || !bytes.Equal(parentFile.Data, afterParent.Data) {
		t.Fatal("retirement rewrote original parent", err)
	}
	createAbsent(t, f.e.DataRoot)
	// Later reconciliation updates only observation/revision fields. Historical
	// removal remains readable without probing the now-absent target.
	preview := reconciliationPreviewAfterClose(t, f.root, f.e, f.l.owner, reconciliationAttemptB)
	f.l = reconciliationAcquire(t, f.root, f.e)
	reconciliationApply(t, f.l, preview, f.parent)
	current := arc47Read(t, f.l.owner, f.parent.OperationID)
	wantParent := f.parent
	wantParent.Revision, wantParent.OwnerEpoch, wantParent.LatestReconciliation = current.Revision, current.OwnerEpoch, current.LatestReconciliation
	if current.Revision != f.parent.Revision+1 || current.LatestReconciliation == nil || !reflect.DeepEqual(current, wantParent) {
		t.Fatal("later reconciliation changed stable creation facts")
	}
	if _, _, _, _, err := readRegistryScope(f.l.owner.ns); err != nil {
		t.Fatal("retired historical success rejected later parent reconciliation", err)
	}
	f.l.limits = ledgerLimits{1, 1, 1, 1}
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	historical, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(func(context.Context, removalHostRequest) (removalHostWitness, error) {
		t.Fatal("retired historical replay reached current host authority")
		return removalHostWitness{}, ErrStateBlocked
	}), removalHooks{
		newSession: func(context.Context) removalGuardSession {
			t.Fatal("retired historical replay probed current private protection")
			return nil
		},
		run: func(context.Context, Repository, Plan, func(func() error) error) gitCreateResult {
			t.Fatal("retired historical replay resumed Git")
			return gitCreateResult{}
		},
	})
	if err != nil || !historical.Historical || !historical.RegistryRetired || historical.Receipt == nil || !reflect.DeepEqual(*historical.Receipt, arc47Read(t, f.l.owner, r.OperationID)) {
		t.Fatal("retired historical replay was not the retained receipt copy", err)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
}

func TestRemovalStateCapacityLoweredRefusesNewAdmission(t *testing.T) {
	for _, kind := range []string{"records", "active", "total bytes", "active bytes"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			if kind == "active" {
				intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
				arc47Prepare(t, f.l, intent, plan)
				f.l.limits.active = 1
			}
			review := removalStateReview(t, f)
			switch kind {
			case "records":
				f.l.limits.records = 1
			case "total bytes":
				f.l.limits.totalBytes = 1
			case "active bytes":
				f.l.limits.activeBytes = MaxReceiptBytes - 1
			}
			before := fixtureFiles(t, f.l.owner.ns.Root)
			if err := f.l.owner.withOwner(func() error {
				_, _, err := f.l.prepareRemovalLocked(review, f.parent)
				return err
			}); err != ErrCapacityExceeded {
				t.Fatal("new removal bypassed common receipt reservations", err)
			}
			checkpointUnchanged(t, f.l.owner.ns.Root, before)
		})
	}
}

func TestRemovalStateRetirementRejectsUnreviewedRegistryReplacement(t *testing.T) {
	f := removalAdmissionNew(t, false)
	r, file := removalStatePrepare(t, f, removalStateReview(t, f))
	ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
	if err := f.l.owner.withOwner(func() error {
		registryFile, err := readNamespaceRegistry(f.l.owner.ns)
		if err != nil {
			return err
		}
		path := filepath.Join(f.l.owner.ns.Root, "operations", "checkouts.json")
		if err := os.Rename(path, filepath.Join(f.storage, "held-registry.json")); err != nil {
			return err
		}
		createWrite(t, path, string(registryFile.Data), 0600)
		before := fixtureFiles(t, f.l.owner.ns.Root)
		_, _, err = f.l.retireRemovalRegistryLocked(ticket, pendingFile, registryFile)
		if err != ErrStaleReceipt {
			t.Fatal("same-byte registry replacement escaped physical witness", err)
		}
		checkpointUnchanged(t, f.l.owner.ns.Root, before)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRemovalStateHistoricalDecodeDoesNotClaimRetirementProof(t *testing.T) {
	f := removalAdmissionNew(t, false)
	r, _ := removalStatePrepare(t, f, removalStateReview(t, f))
	for _, state := range []string{"prepared", "applying", "uncertain", "succeeded", "failed"} {
		t.Run(state, func(t *testing.T) {
			copy := removalStateClone(t, r)
			if state != "prepared" {
				copy.WorkerEpoch = f.l.owner.epoch
				copy.Status, copy.PendingPhase, copy.Phases.Git.State = state, "git", "unknown"
			}
			if state == "uncertain" {
				copy.ErrorCode = "removal_retirement_unconfirmed"
			}
			if state == "succeeded" || state == "failed" {
				copy.Status, copy.PendingPhase, copy.Phases.Git.State = "complete", "", state
				if state == "failed" {
					copy.ErrorCode = "removal_not_started"
				}
			}
			decoded, err := decodeReceipt(f.l.owner.ns, copy.OperationID, StateFile{Data: removalStateJSON(t, copy)})
			if err != nil || !reflect.DeepEqual(decoded, copy) {
				t.Fatal("valid historical Git-only shape did not decode", err)
			}
			reg, _, _, _, err := readRegistryScope(f.l.owner.ns)
			if err != nil {
				t.Fatal(err)
			}
			if state == "succeeded" {
				if err := validateRemovalRelations(reg, []Receipt{f.parent, copy}); err != ErrStateBlocked {
					t.Fatal("structural success became live registry retirement proof", err)
				}
				reg.Entries[0].Retired = true
			}
			if err := validateRemovalRelations(reg, []Receipt{f.parent, copy}); err != nil {
				t.Fatal("historical association required current target probes", err)
			}
		})
	}
	for name, mutate := range map[string]func(*Receipt){
		"pending attachment":      func(r *Receipt) { r.PendingPhase = "attachment" },
		"unknown without pending": func(r *Receipt) { r.PendingPhase = "" },
		"applying error":          func(r *Receipt) { r.ErrorCode = "removal_not_started" },
		"unknown code":            func(r *Receipt) { r.Status, r.ErrorCode = "uncertain", "foreign_code" },
		"failed after command": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Git.State, r.ErrorCode = "complete", "", "failed", "removal_command_failed"
		},
		"success with error": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Git.State, r.ErrorCode = "complete", "", "succeeded", "removal_not_started"
		},
	} {
		t.Run(name, func(t *testing.T) {
			copy := removalStateClone(t, r)
			copy.Status, copy.PendingPhase, copy.Phases.Git.State, copy.WorkerEpoch = "applying", "git", "unknown", f.l.owner.epoch
			mutate(&copy)
			if _, err := decodeReceipt(f.l.owner.ns, copy.OperationID, StateFile{Data: removalStateJSON(t, copy)}); err != ErrStateBlocked {
				t.Fatal("invalid Git lifecycle shape decoded", err)
			}
		})
	}
}

func TestRemovalStateOwnPublicationsChangeOnlyFullScope(t *testing.T) {
	f := removalAdmissionNew(t, false)
	review := removalStateReview(t, f)
	if err := f.l.owner.withOwner(func() error {
		before, err := readAttachmentRetryScope(f.l.owner, f.parent.OperationID, review.Plan.OperationID)
		if err != nil {
			return err
		}
		if before.fullDigest != review.ScopeDigest || before.attempt != nil {
			t.Fatal("review is not bound to current full scope")
		}
		r, file, err := f.l.prepareRemovalLocked(review, f.parent)
		if err != nil {
			return err
		}
		prepared, err := readAttachmentRetryScope(f.l.owner, f.parent.OperationID, r.OperationID)
		if err != nil {
			return err
		}
		_, pending, pendingFile, err := f.l.beginRemovalLocked(r, file)
		if err != nil {
			return err
		}
		applying, err := readAttachmentRetryScope(f.l.owner, f.parent.OperationID, r.OperationID)
		if err != nil {
			return err
		}
		if prepared.fullDigest == before.fullDigest || applying.fullDigest == prepared.fullDigest || prepared.externalDigest != before.externalDigest || applying.externalDigest != before.externalDigest || prepared.restDigest != before.restDigest || applying.restDigest != before.restDigest || applying.attempt == nil || !reflect.DeepEqual(*applying.attempt, pending) || !sameStateFile(applying.attemptFile, pendingFile) {
			t.Fatal("own prepared/pending publications changed external evidence or escaped full-scope fencing")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRemovalStatePendingRetiredStillFencesGlobalGit(t *testing.T) {
	f := removalAdmissionNew(t, false)
	intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
	other := arc47Prepare(t, f.l, intent, plan)
	r, file := removalStatePrepare(t, f, removalStateReview(t, f))
	removalStateBegin(t, f.l, r, file)
	if err := f.l.owner.withOwner(func() error {
		reg, registryFile, _, _, err := readRegistryScope(f.l.owner.ns)
		if err != nil {
			return err
		}
		// Historical metadata fixture only, not a claim of physical deletion.
		reg.Entries[0].Retired = true
		reg.Revision++
		if err := NewRegistry(f.l.owner).save(reg, &registryFile); err != nil {
			return err
		}
		_, _, _, _, err = readRegistryScope(f.l.owner.ns)
		return err
	}); err != nil {
		t.Fatal("pending plus retired collection was unreadable", err)
	}
	if _, _, err := f.l.BeginPhase(other.OperationID, other.Revision, "git"); err != ErrOperationBusy {
		t.Fatal("retirement erased pending global Git fence", err)
	}
}

func TestRemovalStateRetryReceiptCannotBeCreationParent(t *testing.T) {
	root, e, l, parent := retryParentFixture(t)
	f := removalAdmissionFixture{root: root, storage: filepath.Dir(e.DataRoot), e: e, l: l, parent: parent}
	r, _ := removalStatePrepare(t, f, removalStateReview(t, f))
	// Free the target reservation through the typed pre-command refusal before
	// admitting a real retry in this same registry scope.
	if err := l.owner.withOwner(func() error {
		_, file, err := l.load(r.OperationID)
		if err != nil {
			return err
		}
		ticket, _, pendingFile, err := l.beginRemovalLocked(r, file)
		if err != nil {
			return err
		}
		r, err = l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	retry, _ := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	if retry.Intent.Action != attachmentRetryAction {
		t.Fatal("fixture is not a real typed retry")
	}
	r.Removal.CreationOperationID = retry.OperationID
	r.Removal.CreationIntentDigest, r.Removal.CreationPlanDigest = retry.IntentDigest, retry.Plan.Digest
	if removalParentMatches(r, retry) {
		t.Fatal("typed retry became original creation authority")
	}
	if err := f.l.owner.withOwner(func() error {
		createWrite(t, filepath.Join(f.l.owner.ns.Root, "operations", r.OperationID+".json"), string(removalStateJSON(t, r)), 0600)
		_, _, _, _, err := readRegistryScope(f.l.owner.ns)
		return err
	}); err != ErrStateBlocked {
		t.Fatal("retry parent reference was accepted by collection reader", err)
	}
}

func TestRemovalStateLegacyUnboundRemoveRemainsMetadataOnly(t *testing.T) {
	f := removalAdmissionNew(t, false)
	review := removalStateReview(t, f)
	legacy, err := f.l.Prepare(review.Intent, review.Plan)
	if err != nil || legacy.Historical || legacy.Receipt.Removal != nil {
		t.Fatal("optional unreleased v1 evidence broke legacy metadata", err)
	}
	ticket, _, err := f.l.BeginPhase(legacy.Receipt.OperationID, legacy.Receipt.Revision, "git")
	if err != nil {
		t.Fatal("legacy generic metadata begin was removed", err)
	}
	if _, err := f.l.FinishPhase(ticket, "succeeded"); err != nil {
		t.Fatal("legacy generic metadata finish was removed", err)
	}
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	result, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, nil, removalHooks{
		newSession: func(context.Context) removalGuardSession {
			t.Fatal("legacy metadata reached fresh protection authority")
			return nil
		},
	})
	if err != ErrOperationConflict || result.Receipt != nil || result.Historical {
		t.Fatal("legacy unbound success became executor permission", err)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
}

func TestRemovalStateMaxRegistryRevisionRefusesBeforeLaunch(t *testing.T) {
	f := removalAdmissionNew(t, false)
	if err := f.l.owner.withOwner(func() error {
		reg, file, _, _, err := readRegistryScope(f.l.owner.ns)
		if err != nil {
			return err
		}
		reg.Revision = math.MaxUint64
		return NewRegistry(f.l.owner).save(reg, &file)
	}); err != nil {
		t.Fatal(err)
	}
	review := removalStateReview(t, f)
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	result, err := f.l.applyProtectedRemovalWithHooks(fixtureContext(t), review, removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
		return removalAdmissionWitness(req), nil
	}), removalHooks{
		afterPrepared: func() { t.Fatal("exhausted tombstone revision admitted a receipt") },
		run: func(context.Context, Repository, Plan, func(func() error) error) gitCreateResult {
			t.Fatal("exhausted tombstone revision reached Git launch")
			return gitCreateResult{}
		},
	})
	if err != ErrCapacityExceeded || result.Receipt != nil {
		t.Fatal("registry revision exhaustion was not a prelaunch capacity refusal", err)
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
}

// The caller holds owner.mu; a refused no-start ACK must publish nothing.
func removalStateNoStartRefusedLocked(t *testing.T, l *Ledger, ticket WorkerTicket, pendingFile StateFile, want error) {
	t.Helper()
	before := fixtureFiles(t, l.owner.ns.Root)
	registryFile, err := readNamespaceRegistry(l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
	if err != want || !reflect.DeepEqual(got, Receipt{}) {
		t.Fatalf("unsafe no-start ACK: receipt=%+v error=%v, want empty receipt and %v", got, err, want)
	}
	pending, file, err := l.load(ticket.OperationID)
	if err != nil || !sameStateFile(file, pendingFile) || !bytes.Equal(file.Data, pendingFile.Data) || pending.Status != "applying" || pending.PendingPhase != "git" || pending.Phases.Git.State != "unknown" || pending.Revision != ticket.Revision || pending.ErrorCode != "" {
		t.Fatal("refused no-start ACK changed pending receipt bytes, identity or Git fence", err)
	}
	afterRegistry, err := readNamespaceRegistry(l.owner.ns)
	if err != nil || !sameStateFile(registryFile, afterRegistry) || !bytes.Equal(registryFile.Data, afterRegistry.Data) {
		t.Fatal("refused no-start ACK changed registry or retirement evidence", err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestRemovalStateNoStartRequiresExplicitPermitRevocation(t *testing.T) {
	f := removalAdmissionNew(t, false)
	intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
	other := arc47Prepare(t, f.l, intent, plan)
	r, file := removalStatePrepare(t, f, removalStateReview(t, f))
	ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
	if err := f.l.owner.withOwner(func() error {
		if err := f.l.owner.installRemovalAbsenceLocked(ticket, r.Plan.Path, r.Removal.TargetRootIdentity); err != nil {
			return err
		}
		permit := f.l.owner.removalPermit
		removalStateNoStartRefusedLocked(t, f.l, ticket, pendingFile, ErrStateBlocked)
		if permit == nil || f.l.owner.removalPermit != permit || validateAncestors(f.l.owner.ancestors) != nil {
			t.Fatal("no-start refusal revoked the permit or lost the still-present original root")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.l.BeginPhase(other.OperationID, other.Revision, "git"); err != ErrOperationBusy {
		t.Fatal("active permit refusal cleared global pending Git fence", err)
	}
	if err := f.l.owner.withOwner(func() error {
		// No Git command has started; only explicit revocation enables this ACK.
		if err := f.l.owner.revokeRemovalAbsenceLocked(ticket); err != nil {
			return err
		}
		final, err := f.l.finishRemovalLocked(ticket, pendingFile, "failed", "removal_not_started")
		if err != nil {
			return err
		}
		if f.l.owner.removalPermit != nil || final.Status != "complete" || final.PendingPhase != "" || final.Phases.Git.State != "failed" || final.ErrorCode != "removal_not_started" {
			t.Fatal("explicitly revoked no-start attempt did not finalize")
		}
		reg, registryFile, _, _, err := readRegistryScope(f.l.owner.ns)
		if err != nil {
			return err
		}
		// Later retirement is historical metadata, not a fresh failed ACK.
		reg.Entries[0].Retired = true
		reg.Revision++
		if err := NewRegistry(f.l.owner).save(reg, &registryFile); err != nil {
			return err
		}
		_, _, records, _, err := readRegistryScope(f.l.owner.ns)
		if err != nil {
			return err
		}
		for _, record := range records {
			if record.OperationID == final.OperationID {
				if !reflect.DeepEqual(record, final) {
					t.Fatal("later retirement changed historical failed receipt")
				}
				return nil
			}
		}
		t.Fatal("historical failed receipt disappeared after later retirement")
		return nil
	}); err != nil {
		t.Fatal("historical failed receipt rejected later retirement", err)
	}
}

func TestRemovalStateNoStartCannotAcknowledgeCommittedAbsence(t *testing.T) {
	for _, kind := range []string{"missing root without retirement", "retired", "foreign root"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
			other := arc47Prepare(t, f.l, intent, plan)
			r, file := removalStatePrepare(t, f, removalStateReview(t, f))
			ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
			// Keep the deleted directory inode alive so a foreign replacement cannot
			// accidentally reuse the reviewed root identity.
			root, err := os.Open(r.Plan.Path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			original, err := root.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if err := f.l.owner.withOwner(func() error {
				registryFile, err := readNamespaceRegistry(f.l.owner.ns)
				if err != nil {
					return err
				}
				if err := f.l.owner.installRemovalAbsenceLocked(ticket, r.Plan.Path, r.Removal.TargetRootIdentity); err != nil {
					return err
				}
				fixtureGit(t, f.root, "worktree", "remove", r.Plan.Path)
				createAbsent(t, r.Plan.Path)
				snapshot, err := Discover(fixtureContext(t), f.root)
				if err != nil {
					return err
				}
				for _, checkout := range snapshot.Checkouts {
					if checkout.Path == r.Plan.Path || checkout.CheckoutRef == r.Plan.CheckoutRef {
						t.Fatal("owned Git removal left target registration present")
					}
				}
				if err := f.l.owner.commitRemovalAbsenceLocked(ticket); err != nil {
					return err
				}
				if f.l.owner.removalPermit != nil || validateAncestors(f.l.owner.ancestors) != nil {
					t.Fatal("fixture did not commit a healthy exact absence")
				}
				if kind == "retired" {
					if _, _, err := f.l.retireRemovalRegistryLocked(ticket, pendingFile, registryFile); err != nil {
						return err
					}
				}
				if kind == "foreign root" {
					if err := os.Mkdir(r.Plan.Path, original.Mode().Perm()); err != nil {
						return err
					}
					if err := os.Chmod(r.Plan.Path, original.Mode().Perm()); err != nil {
						return err
					}
					if err := os.Chtimes(r.Plan.Path, original.ModTime(), original.ModTime()); err != nil {
						return err
					}
					replacement, err := os.Lstat(r.Plan.Path)
					if err != nil || replacement.Mode() != original.Mode() || !replacement.ModTime().Equal(original.ModTime()) || os.SameFile(original, replacement) {
						t.Fatal("fixture did not create a foreign root with matching mode and timestamp", err)
					}
				}
				removalStateNoStartRefusedLocked(t, f.l, ticket, pendingFile, ErrOperationConflict)
				reg, _, _, _, err := readRegistryScope(f.l.owner.ns)
				if err != nil {
					return err
				}
				if reg.Entries[0].Retired != (kind == "retired") {
					t.Fatal("refused no-start ACK changed expected retirement state")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.l.BeginPhase(other.OperationID, other.Revision, "git"); err != ErrOperationBusy {
				t.Fatal("refused post-removal no-start ACK cleared global pending Git fence", err)
			}
		})
	}
}

func TestRemovalStateNoStartRequiresUnretiredRegistration(t *testing.T) {
	f := removalAdmissionNew(t, false)
	r, file := removalStatePrepare(t, f, removalStateReview(t, f))
	ticket, _, pendingFile := removalStateBegin(t, f.l, r, file)
	if err := f.l.owner.withOwner(func() error {
		reg, registryFile, _, _, err := readRegistryScope(f.l.owner.ns)
		if err != nil {
			return err
		}
		// Isolate the registration guard while the original root is still present.
		reg.Entries[0].Retired = true
		reg.Revision++
		if err := NewRegistry(f.l.owner).save(reg, &registryFile); err != nil {
			return err
		}
		identity, err := PathIdentity(r.Plan.Path)
		if err != nil || identity != r.Removal.TargetRootIdentity || f.l.owner.removalPermit != nil || validateAncestors(f.l.owner.ancestors) != nil {
			t.Fatal("fixture did not isolate retired registration from root/permit guards", err)
		}
		removalStateNoStartRefusedLocked(t, f.l, ticket, pendingFile, ErrOperationConflict)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
