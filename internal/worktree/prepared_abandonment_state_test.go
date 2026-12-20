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

// abandonmentFixture returns a healthy held owner and an actually persisted,
// unstarted record. All repositories, stores and targets belong to this test.
func abandonmentFixture(t *testing.T, kind string) (root string, e Engine, l *Ledger, r Receipt) {
	t.Helper()
	switch kind {
	case "create", "create-proposal":
		var o *Owner
		root, e, o, l = arc47Owner(t)
		intent, plan := arc47Plan(t, root, e, checkpointOperationID)
		if kind == "create" {
			r = arc47Prepare(t, l, intent, plan)
			if _, err := readNamespaceRegistry(o.ns); err != ErrOperationNotFound {
				t.Fatal("legacy generic prepare allocated registry", err)
			}
		} else {
			reg, err := NewRegistry(o).Ensure()
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := l.PrepareCreate(intent, plan, reg.ID, reconciliationAttemptA)
			if err != nil || prepared.Historical {
				t.Fatal("proposal prepare", err)
			}
			r = prepared.Receipt
		}
	case "attachment_retry":
		var parent Receipt
		root, e, l, parent = retryParentFixture(t)
		r, _ = retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	case "remove":
		f := removalAdmissionNew(t, false)
		root, e, l = f.root, f.e, f.l
		review, err := l.reviewProtectedRemoval(fixtureContext(t), reconciliationAttemptA, f.params(), removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
			return removalAdmissionWitness(req), nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		r, _ = removalStatePrepare(t, f, review)
	default:
		t.Fatalf("unknown abandonment fixture kind %q", kind)
	}
	if l.owner.validate() != nil || !preparedUnstarted(r) || r.Status != "prepared" || r.Phases != emptyPhases() || !reflect.DeepEqual(r, arc47Read(t, l.owner, r.OperationID)) {
		t.Fatal("fixture did not retain a healthy owner and pristine prepared record")
	}
	return root, e, l, r
}

func abandonmentStateApply(t *testing.T, l *Ledger, r Receipt) Receipt {
	t.Helper()
	p, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationAttemptB)
	if err != nil {
		t.Fatal("review abandonment", err)
	}
	result, err := l.applyPreparedAbandonment(fixtureContext(t), p)
	if err != nil || result.Historical {
		t.Fatal("apply abandonment", err)
	}
	got := arc47Read(t, l.owner, r.OperationID)
	if got.PreparedAbandonment == nil || !reflect.DeepEqual(*got.PreparedAbandonment, result.Evidence) {
		t.Fatal("result is not the persisted permanent proof")
	}
	return got
}

func TestPreparedAbandonmentStateEligibilityMatrix(t *testing.T) {
	for _, kind := range []string{"create", "create-proposal", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			_, _, _, r := abandonmentFixture(t, kind)
			if r.Phases.Setup.State != "not_requested" || !preparedUnstarted(r) {
				t.Fatal("honest empty phase facts were not eligible")
			}
			for name, mutate := range map[string]func(*Receipt){
				"post-git":              func(r *Receipt) { r.Phases.Git.State = "succeeded" },
				"worker":                func(r *Receipt) { r.WorkerEpoch = r.OwnerEpoch },
				"pending":               func(r *Receipt) { r.PendingPhase = "git" },
				"effects":               func(r *Receipt) { r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true} },
				"error":                 func(r *Receipt) { r.ErrorCode = "attachment_blocked" },
				"published-id":          func(r *Receipt) { r.CheckoutID = reconciliationAttemptB },
				"published-ref":         func(r *Receipt) { r.CheckoutRef = "published" },
				"unknown":               func(r *Receipt) { r.Phases.Git.State = "unknown" },
				"attachment":            func(r *Receipt) { r.Phases.Attachment.State = "unknown" },
				"setup":                 func(r *Receipt) { r.Phases.Setup.State = "not_attempted" },
				"presentation":          func(r *Receipt) { r.Phases.Presentation.State = "succeeded" },
				"applying":              func(r *Receipt) { r.Status = "applying" },
				"uncertain":             func(r *Receipt) { r.Status = "uncertain" },
				"terminal":              func(r *Receipt) { r.Status = "complete" },
				"proof-pointer":         func(r *Receipt) { r.PreparedAbandonment = &preparedAbandonmentProof{} },
				"unknown-kind":          func(r *Receipt) { r.Intent.Action = "other" },
				"legacy-unbound-remove": func(r *Receipt) { r.Intent.Action, r.Removal = "remove", nil },
			} {
				t.Run(name, func(t *testing.T) {
					bad := removalStateClone(t, r)
					mutate(&bad)
					if preparedUnstarted(bad) {
						t.Fatal("effectful or unbound envelope became abandonment authority")
					}
				})
			}
		})
	}
}

func TestPreparedAbandonmentStateTerminalPreservesOriginalFacts(t *testing.T) {
	for _, kind := range []string{"create", "create-proposal", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, kind)
			reg, registryFile, records, _, err := readRegistryScope(l.owner.ns)
			if err != nil {
				t.Fatal(err)
			}
			parents := map[string]StateFile{}
			for _, record := range records {
				if record.OperationID != r.OperationID {
					file, err := readNamespaceReceipt(l.owner.ns, record.OperationID)
					if err != nil {
						t.Fatal(err)
					}
					parents[record.OperationID] = file
				}
			}
			var targetIdentity string
			if kind == "remove" {
				targetIdentity, err = PathIdentity(r.Plan.Path)
				if err != nil {
					t.Fatal(err)
				}
			} else if r.Intent.Action == "create" {
				createAbsent(t, r.Plan.Path)
				if r.CheckoutID != "" || r.CheckoutRef != "" || len(reg.Entries) != 0 {
					t.Fatal("prepared create already has an actual checkout")
				}
			}
			before := removalAdmissionSnapshot(t, root, filepath.Dir(e.DataRoot))
			// Existing reserved finalization is independent of custom new-admission limits.
			l.limits = ledgerLimits{1, 1, 1, 1}
			got := abandonmentStateApply(t, l, r)
			want := removalStateClone(t, r)
			want.Status, want.ErrorCode, want.Revision = "complete", preparedAbandonmentCode, r.Revision+1
			want.OwnerEpoch, want.PreparedAbandonment = l.owner.epoch, got.PreparedAbandonment
			if !reflect.DeepEqual(got, want) || got.Phases != emptyPhases() || got.WorkerEpoch != "" || got.PendingPhase != "" || got.AttachmentEffects != nil {
				t.Fatal("metadata abandonment fabricated worker, phase, effects, or changed original bindings")
			}
			proof := retryStateJSON(t, got.PreparedAbandonment)
			if len(proof)+len(`,"prepared_abandonment":`) > 1536 || maxPreparedAbandonmentBytes != 1536 {
				t.Fatal("whole permanent proof field exceeded its reservation")
			}
			afterReg, afterFile, afterRecords, _, err := readRegistryScope(l.owner.ns)
			if err != nil || !reflect.DeepEqual(reg, afterReg) || registryFile.Identity != afterFile.Identity || !bytes.Equal(registryFile.Data, afterFile.Data) || len(afterRecords) != len(records) {
				t.Fatal("abandonment allocated registry entries/tombstones or appended a receipt", err)
			}
			for id, original := range parents {
				file, err := readNamespaceReceipt(l.owner.ns, id)
				if err != nil || !sameStateFile(original, file) || !bytes.Equal(original.Data, file.Data) {
					t.Fatal("abandonment rewrote original parent identity or bytes", err)
				}
			}
			if kind == "remove" {
				identity, err := PathIdentity(r.Plan.Path)
				if err != nil || identity != targetIdentity || afterReg.Entries[0].Retired {
					t.Fatal("abandoned removal retired or replaced the still-present target", err)
				}
			}
			// Only the one receipt publication may change, not Git/store/target data.
			after := removalAdmissionSnapshot(t, root, filepath.Dir(e.DataRoot))
			receiptPath := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
			delete(before, receiptPath)
			delete(after, receiptPath)
			// Atomic replacement changes the operations directory's timestamp.
			delete(before, filepath.Dir(receiptPath))
			delete(after, filepath.Dir(receiptPath))
			removalAdmissionUnchanged(t, before, after)
		})
	}
}

func TestPreparedAbandonmentStateCommonAndDirectTypedValidation(t *testing.T) {
	for _, kind := range []string{"create", "create-proposal", "attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			_, _, l, prepared := abandonmentFixture(t, kind)
			r := abandonmentStateApply(t, l, prepared)
			validators := map[string]func(Receipt) error{
				"common": func(r Receipt) error {
					_, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: retryStateJSON(t, r)})
					return err
				},
			}
			if kind == "attachment_retry" {
				validators["direct-retry"] = validateAttachmentRetryReceipt
			}
			if kind == "remove" {
				validators["direct-remove"] = validateRemovalReceipt
			}
			for name, validate := range validators {
				t.Run(name, func(t *testing.T) {
					if err := validate(r); err != nil {
						t.Fatal("valid terminal proof rejected", err)
					}
					for field, mutate := range map[string]func(*Receipt){
						"version": func(r *Receipt) { r.PreparedAbandonment.Review.Version++ },
						"mode":    func(r *Receipt) { r.PreparedAbandonment.Review.Mode = "resume" },
						"reason":  func(r *Receipt) { r.PreparedAbandonment.Review.Reason = "automatic" },
						"kind":    func(r *Receipt) { r.PreparedAbandonment.Review.Kind = "foreign" },
						"kind-binding": func(r *Receipt) {
							r.PreparedAbandonment.Review.Kind = "create"
							if r.Intent.Action == "create" {
								r.PreparedAbandonment.Review.Kind = "remove"
							}
						},
						"namespace":               func(r *Receipt) { r.PreparedAbandonment.Review.NamespaceID = reconciliationAttemptB },
						"repo":                    func(r *Receipt) { r.PreparedAbandonment.Review.RepoID = digest("other repo") },
						"operation":               func(r *Receipt) { r.PreparedAbandonment.Review.OperationID = reconciliationAttemptB },
						"original-intent":         func(r *Receipt) { r.PreparedAbandonment.Review.OriginalIntentDigest = digest("other intent") },
						"attempt":                 func(r *Receipt) { r.PreparedAbandonment.Review.AttemptID = r.OperationID },
						"attempt-uuid":            func(r *Receipt) { r.PreparedAbandonment.Review.AttemptID = "bad" },
						"receipt-identity":        func(r *Receipt) { r.PreparedAbandonment.Review.ReceiptIdentityDigest = "bad" },
						"receipt-digest":          func(r *Receipt) { r.PreparedAbandonment.Review.ReceiptDigest = strings.Repeat("A", 64) },
						"scope":                   func(r *Receipt) { r.PreparedAbandonment.Review.ScopeDigest = "" },
						"intent-hash":             func(r *Receipt) { r.PreparedAbandonment.IntentDigest = digest("wrong proof") },
						"expected-zero":           func(r *Receipt) { r.PreparedAbandonment.Review.ExpectedRevision = 0 },
						"expected-max":            func(r *Receipt) { r.PreparedAbandonment.Review.ExpectedRevision = math.MaxUint64 },
						"applied":                 func(r *Receipt) { r.PreparedAbandonment.AppliedRevision++ },
						"future-applied":          func(r *Receipt) { r.Revision = r.PreparedAbandonment.AppliedRevision - 1 },
						"publishing-epoch":        func(r *Receipt) { r.PreparedAbandonment.PublishingEpoch = "bad" },
						"owner-epoch":             func(r *Receipt) { r.OwnerEpoch = "bad" },
						"state-prepared":          func(r *Receipt) { r.Status = "prepared" },
						"state-applying":          func(r *Receipt) { r.Status = "applying" },
						"state-uncertain":         func(r *Receipt) { r.Status = "uncertain" },
						"worker":                  func(r *Receipt) { r.WorkerEpoch = r.OwnerEpoch },
						"pending":                 func(r *Receipt) { r.PendingPhase = "git" },
						"effects":                 func(r *Receipt) { r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true} },
						"phase-git":               func(r *Receipt) { r.Phases.Git.State = "failed" },
						"phase-attachment":        func(r *Receipt) { r.Phases.Attachment.State = "succeeded" },
						"phase-setup":             func(r *Receipt) { r.Phases.Setup.State = "not_attempted" },
						"phase-presentation":      func(r *Receipt) { r.Phases.Presentation.State = "succeeded" },
						"code":                    func(r *Receipt) { r.ErrorCode = "" },
						"checkout-id":             func(r *Receipt) { r.CheckoutID = reconciliationAttemptB },
						"checkout-ref":            func(r *Receipt) { r.CheckoutRef = "fabricated" },
						"dangling-reconciliation": func(r *Receipt) { r.LatestReconciliation = &reconciliationRecord{} },
						"original-plan":           func(r *Receipt) { r.Plan.Digest = digest("wrong plan") },
						"original-binding":        func(r *Receipt) { r.IntentDigest = digest("wrong original") },
					} {
						t.Run(field, func(t *testing.T) {
							bad := removalStateClone(t, r)
							mutate(&bad)
							// Rehash structurally valid reviews to exercise binding checks too.
							if field != "intent-hash" {
								if hash, err := preparedAbandonmentIntent(bad.PreparedAbandonment.Review); err == nil {
									bad.PreparedAbandonment.IntentDigest = hash
								}
							}
							if err := validate(bad); err != ErrStateBlocked {
								t.Fatal("malformed terminal proof accepted", err)
							}
						})
					}
					withoutProof := removalStateClone(t, r)
					withoutProof.PreparedAbandonment = nil
					if err := validate(withoutProof); err != ErrStateBlocked {
						t.Fatal("empty terminal facts accepted without proof", err)
					}
				})
			}
			base, err := preparedAbandonmentBase(r)
			if err != nil || !reflect.DeepEqual(base.Removal, prepared.Removal) || !bytes.Equal(base.Intent.Params, prepared.Intent.Params) || !reflect.DeepEqual(base.AttachmentConsent, prepared.AttachmentConsent) {
				t.Fatal("base reconstruction stripped typed immutable parent bindings", err)
			}
			if kind == "remove" {
				bad := removalStateClone(t, r)
				bad.Removal.CreationOperationID = "bad"
				if validateRemovalReceipt(bad) != ErrStateBlocked {
					t.Fatal("direct wrapper stripped invalid removal parent reference")
				}
			}
			if kind == "attachment_retry" {
				bad := removalStateClone(t, r)
				p, err := decodeAttachmentRetryParams(bad.Intent)
				if err != nil {
					t.Fatal(err)
				}
				p.ParentOperationID = bad.OperationID
				bad = retryStateRebind(t, bad, p)
				bad.PreparedAbandonment.Review.OriginalIntentDigest = bad.IntentDigest
				bad.PreparedAbandonment.IntentDigest, err = preparedAbandonmentIntent(bad.PreparedAbandonment.Review)
				if err != nil || validateAttachmentRetryReceipt(bad) != ErrStateBlocked {
					t.Fatal("direct wrapper stripped self-referential retry parent", err)
				}
			}
		})
	}
}

func TestPreparedAbandonmentStateClosedProofEncodingAndLegacyReads(t *testing.T) {
	_, _, l, old := abandonmentFixture(t, "create")
	oldFile, err := readNamespaceReceipt(l.owner.ns, old.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decodeReceipt(l.owner.ns, old.OperationID, oldFile); err != nil || !reflect.DeepEqual(got, old) {
		t.Fatal("legacy receipt without proof stopped decoding", err)
	}
	unchanged, err := readNamespaceReceipt(l.owner.ns, old.OperationID)
	if err != nil || !sameStateFile(oldFile, unchanged) || !bytes.Equal(oldFile.Data, unchanged.Data) {
		t.Fatal("legacy read rewrote old receipt", err)
	}
	r := abandonmentStateApply(t, l, old)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(retryStateJSON(t, r), &envelope); err != nil {
		t.Fatal(err)
	}
	var proof, review map[string]json.RawMessage
	if err := json.Unmarshal(envelope["prepared_abandonment"], &proof); err != nil || len(proof) != 4 {
		t.Fatal("proof must have exactly four fields", err)
	}
	if err := json.Unmarshal(proof["review"], &review); err != nil || len(review) != 13 {
		t.Fatal("review must have exactly thirteen required fields", err)
	}
	before := fixtureFiles(t, l.owner.ns.Root)
	for level, fields := range map[string]map[string]json.RawMessage{"proof": proof, "review": review} {
		for name := range fields {
			for _, change := range []string{"missing", "null", "case", "alias", "duplicate", "unknown"} {
				t.Run(level+"/"+name+"/"+change, func(t *testing.T) {
					copy := make(map[string]json.RawMessage, len(fields)+1)
					for k, v := range fields {
						copy[k] = v
					}
					switch change {
					case "missing":
						delete(copy, name)
					case "null":
						copy[name] = json.RawMessage("null")
					case "case":
						delete(copy, name)
						copy[strings.ToUpper(name)] = fields[name]
					case "alias":
						copy[strings.ToUpper(name)] = fields[name]
					case "unknown":
						copy["extra"] = json.RawMessage("true")
					}
					raw := retryStateJSON(t, copy)
					if change == "duplicate" {
						raw = append(append(raw[:len(raw)-1], ','), []byte(string(retryStateJSON(t, name))+":"+string(fields[name])+"}")...)
					}
					p := make(map[string]json.RawMessage, len(proof))
					for k, v := range proof {
						p[k] = v
					}
					if level == "review" {
						p["review"] = raw
						raw = retryStateJSON(t, p)
					}
					envelope["prepared_abandonment"] = raw
					if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: retryStateJSON(t, envelope)}); err != ErrStateBlocked {
						t.Fatal("non-closed or incomplete proof decoded", err)
					}
				})
			}
		}
	}
	for _, raw := range []string{"null", "{}", "[]"} {
		envelope["prepared_abandonment"] = json.RawMessage(raw)
		if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: retryStateJSON(t, envelope)}); err != ErrStateBlocked {
			t.Fatal("invalid explicit proof treated as absent", raw, err)
		}
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestPreparedAbandonmentStateProposalReservationsAndRetainedSlots(t *testing.T) {
	root, e, l, r := abandonmentFixture(t, "create-proposal")
	reg, file, records, _, err := readRegistryScope(l.owner.ns)
	if err != nil || len(records) != 1 || len(reg.Entries) != 0 || r.CheckoutID != "" {
		t.Fatal("fixture must have one unpublished proposal, not an actual checkout", err)
	}
	lowerRegistry := NewRegistry(l.owner)
	lowerRegistry.limits.entries = 1
	if err := lowerRegistry.reserve(reg, records, ""); err != nil {
		t.Fatal("existing proposal did not reserve exactly one entry", err)
	}
	if err := lowerRegistry.reserve(reg, records, reconciliationAttemptB); err != ErrCapacityExceeded {
		t.Fatal("second proposal bypassed pending reservation", err)
	}
	intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
	plan.Path, plan.ParentPath, plan.Branch = r.Plan.Path, r.Plan.ParentPath, r.Plan.Branch
	intent.Params = append(json.RawMessage(nil), r.Intent.Params...)
	var hash string
	intent, hash, err = canonicalIntent(intent)
	if err != nil {
		t.Fatal(err)
	}
	plan.OriginalIntentDigest = hash
	plan.Digest, err = planDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prepare(intent, plan); err != ErrOperationBusy {
		t.Fatal("active prepared path/branch did not conflict", err)
	}
	abandonmentStateApply(t, l, r)
	afterReg, afterFile, records, _, err := readRegistryScope(l.owner.ns)
	if err != nil || len(records) != 1 || !reflect.DeepEqual(reg, afterReg) || !sameStateFile(file, afterFile) {
		t.Fatal("abandonment freed retained slot or allocated registry history", err)
	}
	if err := lowerRegistry.reserve(afterReg, records, reconciliationAttemptB); err != nil {
		t.Fatal("abandoned unpublished proposal did not free pending entry reservation", err)
	}
	l.limits.active = 1
	if err := l.capacity(records); err != nil {
		t.Fatal("terminal abandonment retained active reservation", err)
	}
	l.limits.records = 1
	if err := l.capacity(records); err != ErrCapacityExceeded {
		t.Fatal("retained receipt count was freed", err)
	}
	l.limits.records = MaxReceiptRecords
	overhead := int64(len(l.owner.manifest.Data) + len(l.owner.pin.Data) + len(l.owner.lock.Data) + MaxRegistryBytes + maxPlacementPreferencesBytes + MaxUIPreferencesBytes)
	l.limits.totalBytes = overhead + MaxReceiptBytes
	if err := l.capacity(records); err != ErrCapacityExceeded {
		t.Fatal("abandonment freed retained full 64 KiB slot", err)
	}
	l.limits.totalBytes = MaxLifecycleMetadata
	if _, err := l.PrepareCreate(intent, plan, reg.ID, r.ProposedCheckoutID); err != ErrOperationConflict {
		t.Fatal("original proposed UUID was reused after abandonment", err)
	}
	prepared, err := l.PrepareCreate(intent, plan, reg.ID, reconciliationAttemptB)
	if err != nil || prepared.Historical || prepared.Receipt.ProposedCheckoutID == r.ProposedCheckoutID {
		t.Fatal("different proposal could not use freed placement/active reservation", err)
	}
	_, _, records, _, err = readRegistryScope(l.owner.ns)
	if err != nil || len(records) != 2 {
		t.Fatal("new proposal erased abandoned retained history", err)
	}
	if err := lowerRegistry.reserve(reg, records, "55555555-5555-4555-8555-555555555555"); err != ErrCapacityExceeded {
		t.Fatal("fresh proposal did not consume the one freed pending reservation", err)
	}
}

func TestPreparedAbandonmentStateRetryHistoryAndFreshAttempt(t *testing.T) {
	_, _, l, r := abandonmentFixture(t, "attachment_retry")
	p, err := decodeAttachmentRetryParams(r.Intent)
	if err != nil {
		t.Fatal(err)
	}
	parent := arc47Read(t, l.owner, p.ParentOperationID)
	if err := attachmentRetryHistory([]Receipt{r}, parent.OperationID); err != ErrOperationBusy {
		t.Fatal("unstarted attempt should still block before abandonment", err)
	}
	abandoned := abandonmentStateApply(t, l, r)
	if err := attachmentRetryHistory([]Receipt{abandoned}, parent.OperationID); err != nil {
		t.Fatal("valid abandoned retry blocked new UUID", err)
	}
	for name, mutate := range map[string]func(*Receipt){
		"success": func(r *Receipt) {
			r.Status, r.Phases.Attachment.State, r.WorkerEpoch = "complete", "succeeded", r.OwnerEpoch
			r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true}
		},
		"already-attached": func(r *Receipt) {
			r.Status, r.Phases.Attachment.State, r.WorkerEpoch = "complete", "already_attached", r.OwnerEpoch
			r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true}
		},
		"unknown": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State, r.WorkerEpoch = "uncertain", "attachment", "unknown", r.OwnerEpoch
		},
		"unsafe": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State, r.WorkerEpoch = "uncertain", "attachment", "unknown", r.OwnerEpoch
			r.ErrorCode = "attachment_blocked"
			r.AttachmentEffects = &AttachmentEffects{Changed: true, LinksCreated: 1, ReleaseHealthy: true}
		},
		"unhealthy": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State, r.WorkerEpoch = "uncertain", "attachment", "unknown", r.OwnerEpoch
			r.ErrorCode = "attachment_blocked"
			r.AttachmentEffects = &AttachmentEffects{}
		},
		"prepared": func(*Receipt) {},
	} {
		t.Run(name, func(t *testing.T) {
			other := removalStateClone(t, r)
			other.OperationID, other.Plan.OperationID = arc47OtherOperation, arc47OtherOperation
			other.Plan.Digest, err = planDigest(other.Plan)
			if err != nil {
				t.Fatal(err)
			}
			mutate(&other)
			if err := validateReceipt(l.owner.ns, other, other.OperationID); err != nil {
				t.Fatal("history fixture must be independently valid retained evidence", err)
			}
			want := ErrOperationBusy
			if name == "success" || name == "already-attached" {
				want = ErrOperationConflict
			}
			for _, history := range [][]Receipt{{abandoned, other}, {other, abandoned}} {
				if err := attachmentRetryHistory(history, parent.OperationID); err != want {
					t.Fatal("valid abandoned retry hid other retained blocking evidence", err)
				}
			}
		})
	}
	bad := removalStateClone(t, abandoned)
	bad.PreparedAbandonment.IntentDigest = digest("bad proof")
	if err := attachmentRetryHistory([]Receipt{bad}, parent.OperationID); err != ErrStateBlocked {
		t.Fatal("history skipped invalid abandonment pointer", err)
	}
	if err := l.owner.withOwner(func() error {
		_, file, err := l.load(r.OperationID)
		if err != nil {
			return err
		}
		_, _, _, err = l.beginAttachmentRetryLocked(abandoned, file)
		if err == nil {
			t.Fatal("abandoned retry resumed an old prepared attempt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fresh, _ := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, arc47OtherOperation))
	if fresh.OperationID == r.OperationID || !preparedUnstarted(fresh) {
		t.Fatal("fresh retry UUID was not admitted independently")
	}
}

func TestPreparedAbandonmentStateBadRegistryBackrefBlocksWithoutRepair(t *testing.T) {
	_, _, l, r := abandonmentFixture(t, "create-proposal")
	reg, file, _, _, err := readRegistryScope(l.owner.ns)
	if err != nil {
		t.Fatal(err)
	}
	reg.Entries = append(reg.Entries, CheckoutRegistration{ID: r.ProposedCheckoutID, OperationID: r.OperationID,
		Path: r.Plan.Path, Branch: r.Plan.Branch, Head: r.Plan.BaseCommit, CheckoutRef: digest("bad unstarted registration")})
	if err := l.owner.withOwner(func() error { return NewRegistry(l.owner).save(reg, &file) }); err != nil {
		t.Fatal(err)
	}
	before := fixtureFiles(t, l.owner.ns.Root)
	if _, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationAttemptB); err != ErrStateBlocked {
		t.Fatal("registration against not-attempted Git was repaired or blessed", err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestPreparedAbandonmentStateHistoricalParentRelations(t *testing.T) {
	for _, kind := range []string{"attachment_retry", "remove"} {
		t.Run(kind, func(t *testing.T) {
			root, e, l, r := abandonmentFixture(t, kind)
			var parentID string
			if r.Removal != nil {
				parentID = r.Removal.CreationOperationID
			} else {
				p, err := decodeAttachmentRetryParams(r.Intent)
				if err != nil {
					t.Fatal(err)
				}
				parentID = p.ParentOperationID
			}
			parent := arc47Read(t, l.owner, parentID)
			abandoned := abandonmentStateApply(t, l, r)
			preview := reconciliationPreviewAfterClose(t, root, e, l.owner, arc47OtherOperation)
			l = reconciliationAcquire(t, root, e)
			reconciliationApply(t, l, preview, parent)
			if err := l.owner.withOwner(func() error {
				reg, file, records, _, err := readRegistryScope(l.owner.ns)
				if err != nil {
					return err
				}
				if len(records) != 2 || !reflect.DeepEqual(arc47Read(t, l.owner, r.OperationID), abandoned) {
					t.Fatal("later parent reconciliation changed permanent abandonment")
				}
				reg.Entries[0].Retired = true
				reg.Revision++
				if err := NewRegistry(l.owner).save(reg, &file); err != nil {
					return err
				}
				_, _, _, _, err = readRegistryScope(l.owner.ns)
				return err
			}); err != nil {
				t.Fatal("historical parent reconciliation/retirement corrupted typed relations", err)
			}
		})
	}
}

func TestPreparedAbandonmentStateExactHeadroomWithExistingObservation(t *testing.T) {
	root, e, l, r := abandonmentFixture(t, "create")
	// Grow only an owned metadata fixture, not request data or a thousand records.
	r.Plan.Warnings = append(r.Plan.Warnings, "")
	var err error
	r.Plan.Digest, err = planDigest(r.Plan)
	if err != nil {
		t.Fatal(err)
	}
	encoded := retryStateJSON(t, r)
	padding := (56 << 10) - len(encoded) - 1
	if padding <= 0 {
		t.Fatal("fixture already exceeds immutable admission budget")
	}
	r.Plan.Warnings[len(r.Plan.Warnings)-1] = strings.Repeat("w", padding)
	r.Plan.Digest, err = planDigest(r.Plan)
	if err != nil || len(retryStateJSON(t, r))+1 != 56<<10 || !receiptAdmissionFits(r) {
		t.Fatal("exact 56 KiB immutable base was refused", err)
	}
	if err := l.owner.withOwner(func() error {
		_, file, err := l.load(r.OperationID)
		if err != nil {
			return err
		}
		return l.save(r, &file)
	}); err != nil {
		t.Fatal(err)
	}
	preview := reconciliationPreviewAfterClose(t, root, e, l.owner, reconciliationAttemptA)
	l = reconciliationAcquire(t, root, e)
	reconciliationApply(t, l, preview, r)
	r = arc47Read(t, l.owner, r.OperationID)
	if !preparedUnstarted(r) || r.LatestReconciliation == nil {
		t.Fatal("observation alone changed unstarted eligibility")
	}
	got := abandonmentStateApply(t, l, r)
	if !reflect.DeepEqual(got.LatestReconciliation, r.LatestReconciliation) || !receiptAdmissionFits(got) || !receiptLifecycleGrowthBound(got) {
		t.Fatal("occupied proof/observation slots were counted as immutable admission or stripped")
	}
	encoded = retryStateJSON(t, got)
	if len(encoded)+1 > 64<<10 {
		t.Fatal("56 KiB base plus both permanent slots exceeded 64 KiB")
	}
	base, err := preparedAbandonmentBase(got)
	if err != nil || !reflect.DeepEqual(base.LatestReconciliation, r.LatestReconciliation) {
		t.Fatal("base reconstruction discarded existing reconciliation", err)
	}
	// Worker growth and abandonment are alternatives, not an additive charge.
	plain := removalStateClone(t, r)
	plain.Revision, plain.Status, plain.WorkerEpoch, plain.PendingPhase = 1, "prepared", "", ""
	plain.Phases = emptyPhases()
	plain.CheckoutID, plain.CheckoutRef, plain.ErrorCode = "", "", ""
	plain.AttachmentEffects, plain.LatestReconciliation, plain.PreparedAbandonment = nil, nil, nil
	before := len(retryStateJSON(t, plain))
	mutable := removalStateClone(t, plain)
	mutable.Revision, mutable.Status, mutable.PendingPhase = math.MaxUint64, "uncertain", "attachment"
	mutable.WorkerEpoch = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	mutable.CheckoutID, mutable.CheckoutRef, mutable.ErrorCode = mutable.WorkerEpoch, strings.Repeat("&", 256), strings.Repeat("&", 128)
	mutable.Phases.Git.State, mutable.Phases.Attachment.State = "succeeded", "already_attached"
	mutable.AttachmentEffects = &AttachmentEffects{Changed: true, LinksCreated: 128, ReleaseHealthy: false}
	nonabandoned := len(retryStateJSON(t, mutable)) - before + 64
	bound := nonabandoned
	if maxPreparedAbandonmentBytes+512 > bound {
		bound = maxPreparedAbandonmentBytes + 512
	}
	if bound > receiptRecoveryHeadroom-maxReconciliationBytes || !receiptLifecycleGrowthBound(plain) {
		t.Fatal("max(nonabandoned, whole proof+512) no longer fits lifecycle reserve")
	}
	if nonabandoned+maxPreparedAbandonmentBytes+512 <= receiptRecoveryHeadroom-maxReconciliationBytes {
		t.Fatal("fixture does not distinguish max growth from incorrect additive accounting")
	}
	// A later observation revision cannot append or replace the abandonment slot.
	proof := retryStateJSON(t, got.PreparedAbandonment)
	got.Revision++
	if !preparedAbandoned(got) || !bytes.Equal(proof, retryStateJSON(t, got.PreparedAbandonment)) {
		t.Fatal("permanent proof depended on current observation revision")
	}
}

func TestPreparedAbandonmentStateRevisionBoundary(t *testing.T) {
	for _, revision := range []uint64{math.MaxUint64 - 1, math.MaxUint64} {
		t.Run(map[bool]string{true: "last-transition", false: "exhausted"}[revision == math.MaxUint64-1], func(t *testing.T) {
			_, _, l, r := abandonmentFixture(t, "create")
			r.Revision = revision
			if err := l.owner.withOwner(func() error {
				_, file, err := l.load(r.OperationID)
				if err != nil {
					return err
				}
				return l.save(r, &file)
			}); err != nil {
				t.Fatal(err)
			}
			if revision == math.MaxUint64 {
				before := fixtureFiles(t, l.owner.ns.Root)
				if _, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationAttemptB); err != ErrOperationConflict {
					t.Fatal("max expected revision was accepted", err)
				}
				checkpointUnchanged(t, l.owner.ns.Root, before)
				return
			}
			got := abandonmentStateApply(t, l, r)
			if got.Revision != math.MaxUint64 || got.PreparedAbandonment.AppliedRevision != math.MaxUint64 || !preparedAbandoned(got) {
				t.Fatal("last nonoverflowing terminal publication rejected")
			}
			before := fixtureFiles(t, l.owner.ns.Root)
			preview, err := l.reviewPreparedAbandonment(fixtureContext(t), r.OperationID, reconciliationAttemptB)
			if err != nil {
				t.Fatal("terminal maximum revision could not recover original review", err)
			}
			result, err := l.applyPreparedAbandonment(fixtureContext(t), preview)
			if err != nil || !result.Historical || !reflect.DeepEqual(result.Evidence, *got.PreparedAbandonment) {
				t.Fatal("terminal maximum revision could not replay without overflow", err)
			}
			checkpointUnchanged(t, l.owner.ns.Root, before)
		})
	}
}

func TestPreparedAbandonmentStateLegacyCreateDoesNotInitializeStore(t *testing.T) {
	_, e, l, r := abandonmentFixture(t, "create")
	abandonmentStateApply(t, l, r)
	if _, err := os.Lstat(e.DataRoot); !os.IsNotExist(err) {
		t.Fatal("metadata-only abandonment initialized a private store", err)
	}
}
