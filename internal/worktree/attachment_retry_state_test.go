//go:build linux || darwin

package worktree

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// retryParentFixture owns every repository, store, and conflicting file it uses.
// The create executor runs fixture Git only, whose hooks are disabled by default.
func retryParentFixture(t *testing.T) (root string, e Engine, l *Ledger, parent Receipt) {
	t.Helper()
	root, e, storage, _ := attachmentFixture(t)
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "retry-parent")}))
	conflict := filepath.Join(req.Plan.Path, ".env.arc47")
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAttachment: func() {
		createWrite(t, conflict, "DUMMY_RETRY_OWNED_CONFLICT", 0600)
	}})
	attachmentPartial(t, r, "attachment_blocked")
	if r.Receipt == nil {
		t.Fatal("create omitted parent receipt")
	}
	parent = *r.Receipt
	if !attachmentRetryParentEligible(parent) || parent.Status != "complete" || parent.Phases.Git.State != "succeeded" || parent.AttachmentEffects == nil || parent.AttachmentEffects.Changed || parent.AttachmentEffects.LinksCreated != 0 || !parent.AttachmentEffects.ReleaseHealthy {
		t.Fatalf("fixture is not a known zero-effect attachment failure: %+v", parent)
	}
	info, err := os.Lstat(conflict)
	if err != nil || !info.Mode().IsRegular() || string(attachmentRead(t, conflict)) != "DUMMY_RETRY_OWNED_CONFLICT" {
		t.Fatalf("refusing to remove anything except owned conflict: %v", err)
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	l = reconciliationAcquire(t, root, e)
	return root, e, l, parent
}

func retryStateReview(t *testing.T, l *Ledger, parent Receipt, id string) attachmentRetryReview {
	t.Helper()
	var review attachmentRetryReview
	if err := l.owner.withOwner(func() error {
		s, err := readAttachmentRetryScope(l.owner, parent.OperationID, id)
		if err != nil {
			return err
		}
		review, err = newAttachmentRetryReview(parent, s.parentFile, s.fullDigest, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return review
}

func retryStatePrepare(t *testing.T, l *Ledger, parent Receipt, review attachmentRetryReview) (Receipt, StateFile) {
	t.Helper()
	var r Receipt
	var f StateFile
	if err := l.owner.withOwner(func() error {
		var err error
		r, f, err = l.prepareAttachmentRetryLocked(review, parent)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r, f
}

func retryStateBegin(t *testing.T, l *Ledger, r Receipt, f StateFile) (WorkerTicket, Receipt, StateFile) {
	t.Helper()
	var ticket WorkerTicket
	var pending Receipt
	var file StateFile
	if err := l.owner.withOwner(func() error {
		var err error
		ticket, pending, file, err = l.beginAttachmentRetryLocked(r, f)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ticket, pending, file
}

func retryStateJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func retryStateRebind(t *testing.T, r Receipt, p attachmentRetryParams) Receipt {
	t.Helper()
	r.Intent.Params = retryStateJSON(t, p)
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
	return r
}

func TestAttachmentRetryStateStrictParams(t *testing.T) {
	_, _, l, parent := retryParentFixture(t)
	review := retryStateReview(t, l, parent, reconciliationAttemptA)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(review.Intent.Params, &fields); err != nil || len(fields) != 13 {
		t.Fatal("retry params must have exactly 13 fields", err)
	}
	if _, err := decodeAttachmentRetryParams(review.Intent); err != nil {
		t.Fatal(err)
	}
	for name := range fields {
		for _, change := range []string{"missing", "null", "case", "duplicate"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				copy := make(map[string]json.RawMessage, len(fields))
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
				}
				intent := review.Intent
				intent.Params = retryStateJSON(t, copy)
				if change == "duplicate" {
					intent.Params = append(append(intent.Params[:len(intent.Params)-1], ','), []byte(string(retryStateJSON(t, name))+":"+string(fields[name])+"}")...)
				}
				if _, err := decodeAttachmentRetryParams(intent); err == nil {
					t.Fatal("invalid params decoded")
				}
				if _, _, err := canonicalIntent(intent); err == nil {
					t.Fatal("canonicalization accepted invalid params")
				}
			})
		}
	}
	for name, value := range map[string]any{
		"unknown": true, "version": 2, "stage": "git", "parent_operation_id": "not-a-uuid",
		"registry_id": "not-a-uuid", "checkout_id": "not-a-uuid", "checkout_ref": "",
		"expected_parent_revision": uint64(0),
		"parent_intent_digest":     "BAD", "parent_plan_digest": strings.Repeat("A", 64),
		"parent_identity_digest": "", "parent_receipt_digest": strings.Repeat("z", 64),
		"review_scope_digest": strings.Repeat("a", 63), "consent_digest": strings.Repeat("a", 65),
	} {
		t.Run("invalid/"+name, func(t *testing.T) {
			copy := make(map[string]json.RawMessage, len(fields)+1)
			for k, v := range fields {
				copy[k] = v
			}
			copy[name] = retryStateJSON(t, value)
			intent := review.Intent
			intent.Params = retryStateJSON(t, copy)
			if _, err := decodeAttachmentRetryParams(intent); err == nil {
				t.Fatal("invalid value accepted")
			}
		})
	}
}

func TestAttachmentRetryStateEffectsRequireExplicitEvidence(t *testing.T) {
	_, _, l, parent := retryParentFixture(t)
	valid := retryStateJSON(t, parent)
	if _, err := decodeReceipt(l.owner.ns, parent.OperationID, StateFile{Data: valid}); err != nil {
		t.Fatal("existing create writer's complete effects must remain readable", err)
	}
	for _, raw := range []string{
		`{"release_healthy":true}`, `{"changed":false,"release_healthy":true}`,
		`{"links_created":0,"release_healthy":true}`, `{"changed":false,"links_created":0}`,
		`{"changed":null,"links_created":0,"release_healthy":true}`,
		`{"changed":false,"links_created":null,"release_healthy":true}`,
		`{"changed":false,"links_created":0,"release_healthy":null}`,
		`{"changed":false,"links_created":0,"release_healthy":true,"extra":false}`,
		`{"changed":false,"changed":false,"links_created":0,"release_healthy":true}`,
		`{"CHANGED":false,"links_created":0,"release_healthy":true}`,
	} {
		t.Run(raw, func(t *testing.T) {
			var object map[string]json.RawMessage
			if err := json.Unmarshal(valid, &object); err != nil {
				t.Fatal(err)
			}
			object["attachment_effects"] = json.RawMessage(raw)
			if _, err := decodeReceipt(l.owner.ns, parent.OperationID, StateFile{Data: retryStateJSON(t, object)}); err == nil {
				t.Fatal("incomplete or non-closed effects became no-change proof")
			}
		})
	}
	parent.AttachmentEffects = nil
	if attachmentRetryParentEligible(parent) {
		t.Fatal("absence of effects became no-change proof")
	}
	if _, err := decodeReceipt(l.owner.ns, parent.OperationID, StateFile{Data: retryStateJSON(t, parent)}); err != nil {
		t.Fatal("legacy create receipt without effects should remain readable, not retryable", err)
	}
}

func TestAttachmentRetryStateTypedRoundTripAndGenericBoundary(t *testing.T) {
	for _, outcome := range []string{"failed", "succeeded", "already_attached", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			_, _, l, parent := retryParentFixture(t)
			beforeParent, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
			if err != nil {
				t.Fatal(err)
			}
			beforeRegistry, err := readNamespaceRegistry(l.owner.ns)
			if err != nil {
				t.Fatal(err)
			}
			review := retryStateReview(t, l, parent, reconciliationAttemptA)
			if _, err := l.Prepare(review.Intent, review.Plan); err != ErrOperationConflict {
				t.Fatal("generic prepare admitted retry", err)
			}
			r, f := retryStatePrepare(t, l, parent, review)
			if r.Phases != emptyPhases() || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.ManagedHookDigest != "" || r.LatestReconciliation != nil || r.AttachmentEffects != nil || r.AttachmentConsent == parent.AttachmentConsent || !reflect.DeepEqual(r.AttachmentConsent, parent.AttachmentConsent) {
				t.Fatalf("retry acquired creation authority or lost copied consent: %+v", r)
			}
			p, err := decodeAttachmentRetryParams(r.Intent)
			if err != nil || p.ConsentDigest != digest(string(retryStateJSON(t, parent.AttachmentConsent))) || p.ParentReceiptDigest != digest(string(beforeParent.Data)) || p.ParentIdentityDigest != digest("attachment-retry-parent", beforeParent.Identity) {
				t.Fatal("retry omitted original consent/parent binding", err)
			}
			if !reflect.DeepEqual(r, arc47Read(t, l.owner, r.OperationID)) {
				t.Fatal("prepared retry did not round trip")
			}
			for _, phase := range []string{"git", "attachment"} {
				if _, _, err := l.BeginPhase(r.OperationID, r.Revision, phase); err != ErrOperationConflict {
					t.Fatal("generic begin admitted retry", phase, err)
				}
			}
			fabricated := WorkerTicket{OperationID: r.OperationID, Phase: "attachment"}
			if _, err := l.FinishPhase(fabricated, "succeeded"); err != ErrOperationConflict {
				t.Fatal("generic finish accepted fabricated retry ticket", err)
			}
			ticket, pending, pendingFile := retryStateBegin(t, l, r, f)
			if pending.PendingPhase != "attachment" || pending.Phases.Git.State != "not_attempted" || pending.Phases.Attachment.State != "unknown" || pending.Status != "applying" {
				t.Fatalf("incorrect pending retry: %+v", pending)
			}
			if _, err := l.FinishPhase(ticket, "succeeded"); err != ErrOperationConflict {
				t.Fatal("generic finish accepted typed ticket", err)
			}
			code := ""
			if outcome == "failed" || outcome == "unknown" {
				code = "attachment_blocked"
			}
			effects := AttachmentEffects{ReleaseHealthy: true}
			var final Receipt
			if err := l.owner.withOwner(func() error {
				var err error
				final, err = l.finishAttachmentRetryLocked(ticket, pendingFile, outcome, effects, code)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if final.Phases.Git.State != "not_attempted" || final.Phases.Setup.State != "not_requested" || final.Phases.Presentation.State != "not_attempted" || final.Phases.Attachment.State != outcome || !reflect.DeepEqual(final, arc47Read(t, l.owner, final.OperationID)) {
				t.Fatalf("final retry did not round trip: %+v", final)
			}
			if outcome == "unknown" {
				if final.PendingPhase != "attachment" || final.Status != "uncertain" {
					t.Fatal("unknown outcome cleared pending evidence")
				}
			} else if final.Status != "complete" || final.PendingPhase != "" {
				t.Fatal("known outcome did not finish")
			}
			if err := l.owner.withOwner(func() error {
				_, err := l.finishAttachmentRetryLocked(ticket, pendingFile, outcome, effects, code)
				return err
			}); err != ErrStaleReceipt {
				t.Fatal("old ACK survived revision change", err)
			}
			afterParent, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
			if err != nil || !sameStateFile(beforeParent, afterParent) || !bytes.Equal(beforeParent.Data, afterParent.Data) {
				t.Fatal("typed retry rewrote parent identity or bytes", err)
			}
			afterRegistry, err := readNamespaceRegistry(l.owner.ns)
			if err != nil || !sameStateFile(beforeRegistry, afterRegistry) {
				t.Fatal("typed retry allocated or rewrote registry", err)
			}
		})
	}
}

func TestAttachmentRetryStateUnsafeEffectsRemainPending(t *testing.T) {
	for _, effects := range []AttachmentEffects{{Changed: true, LinksCreated: 1, ReleaseHealthy: true}, {ReleaseHealthy: false}} {
		t.Run(string(retryStateJSON(t, effects)), func(t *testing.T) {
			_, _, l, parent := retryParentFixture(t)
			r, f := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
			ticket, _, pendingFile := retryStateBegin(t, l, r, f)
			if err := l.owner.withOwner(func() error {
				_, err := l.finishAttachmentRetryLocked(ticket, pendingFile, "failed", effects, "attachment_blocked")
				return err
			}); err != ErrOperationConflict {
				t.Fatal("unsafe failure was labeled known no-effect", err)
			}
			if err := l.owner.withOwner(func() error {
				_, err := l.finishAttachmentRetryLocked(ticket, pendingFile, "unknown", effects, "attachment_blocked")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			got := arc47Read(t, l.owner, r.OperationID)
			if got.Status != "uncertain" || got.PendingPhase != "attachment" || got.Phases.Git.State != "not_attempted" || !reflect.DeepEqual(got.AttachmentEffects, &effects) {
				t.Fatalf("unsafe effects lost pending evidence: %+v", got)
			}
		})
	}
}

func TestAttachmentRetryStateParentEligibility(t *testing.T) {
	_, _, _, parent := retryParentFixture(t)
	for name, mutate := range map[string]func(*Receipt){
		"retry-parent":       func(r *Receipt) { r.Intent.Action = attachmentRetryAction },
		"prepared":           func(r *Receipt) { r.Status = "prepared" },
		"pending":            func(r *Receipt) { r.PendingPhase = "attachment" },
		"git-failed":         func(r *Receipt) { r.Phases.Git.State = "failed" },
		"git-unknown":        func(r *Receipt) { r.Phases.Git.State = "unknown" },
		"attachment-success": func(r *Receipt) { r.Phases.Attachment.State = "succeeded" },
		"attachment-unknown": func(r *Receipt) { r.Phases.Attachment.State = "unknown" },
		"nil-effects":        func(r *Receipt) { r.AttachmentEffects = nil },
		"changed":            func(r *Receipt) { r.AttachmentEffects.Changed = true },
		"links":              func(r *Receipt) { r.AttachmentEffects.LinksCreated = 1 },
		"unhealthy":          func(r *Receipt) { r.AttachmentEffects.ReleaseHealthy = false },
		"no-code":            func(r *Receipt) { r.ErrorCode = "" },
		"wrong-code":         func(r *Receipt) { r.ErrorCode = "git_command_failed" },
		"nil-consent":        func(r *Receipt) { r.AttachmentConsent = nil },
		"uninitialized":      func(r *Receipt) { r.AttachmentConsent.Initialized = false },
		"registry":           func(r *Receipt) { r.RegistryID = "bad" },
		"checkout":           func(r *Receipt) { r.CheckoutID = "bad" },
		"ref":                func(r *Receipt) { r.CheckoutRef = "" },
		"managed-hook":       func(r *Receipt) { r.ManagedHookDigest = strings.Repeat("a", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			r := parent
			effects, consent := *parent.AttachmentEffects, *parent.AttachmentConsent
			r.AttachmentEffects, r.AttachmentConsent = &effects, &consent
			mutate(&r)
			if attachmentRetryParentEligible(r) {
				t.Fatal("ineligible parent accepted")
			}
		})
	}
}

func TestAttachmentRetryStateHistoryFoldsAllRecords(t *testing.T) {
	_, _, l, parent := retryParentFixture(t)
	r, _ := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	clean := r
	clean.Status, clean.WorkerEpoch, clean.Phases.Attachment.State, clean.ErrorCode = "complete", l.owner.epoch, "failed", "attachment_blocked"
	clean.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true}
	clean.OperationID, clean.Plan.OperationID = reconciliationAttemptB, reconciliationAttemptB
	var err error
	clean.Plan.Digest, err = planDigest(clean.Plan)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Receipt){
		"clean":    func(*Receipt) {},
		"prepared": func(candidate *Receipt) { *candidate = r },
		"pending": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State = "applying", "attachment", "unknown"
			r.AttachmentEffects, r.ErrorCode = nil, ""
		},
		"unknown": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State = "uncertain", "attachment", "unknown"
		},
		"partial": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State = "uncertain", "attachment", "unknown"
			r.AttachmentEffects = &AttachmentEffects{Changed: true, LinksCreated: 1, ReleaseHealthy: true}
		},
		"missing-effects": func(r *Receipt) { r.AttachmentEffects = nil },
		"unhealthy": func(r *Receipt) {
			r.Status, r.PendingPhase, r.Phases.Attachment.State = "uncertain", "attachment", "unknown"
			r.AttachmentEffects = &AttachmentEffects{}
		},
		"succeeded":        func(r *Receipt) { r.Phases.Attachment.State, r.ErrorCode = "succeeded", "" },
		"already_attached": func(r *Receipt) { r.Phases.Attachment.State, r.ErrorCode = "already_attached", "" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := clean
			mutate(&candidate)
			candidate.OperationID, candidate.Plan = r.OperationID, r.Plan
			want := ErrOperationBusy
			if name == "clean" {
				want = nil
			}
			if name == "succeeded" || name == "already_attached" {
				want = ErrOperationConflict
			}
			// Later clean failure must not erase any earlier blocking evidence.
			for _, records := range [][]Receipt{{candidate, clean}, {clean, candidate}} {
				if err := attachmentRetryHistory(records, parent.OperationID); err != want {
					t.Fatalf("history returned %v, want %v", err, want)
				}
			}
		})
	}
	busy, success := r, clean
	success.Phases.Attachment.State, success.ErrorCode = "succeeded", ""
	success.OperationID, success.Plan.OperationID = arc47OtherOperation, arc47OtherOperation
	success.Plan.Digest, err = planDigest(success.Plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, records := range [][]Receipt{{busy, success, clean}, {success, clean, busy}} {
		if err := attachmentRetryHistory(records, parent.OperationID); err != ErrOperationConflict {
			t.Fatal("busy/failed records hid retained success", err)
		}
	}
}

func TestAttachmentRetryStateReceiptPhaseAndAuthorityConstraints(t *testing.T) {
	_, _, l, parent := retryParentFixture(t)
	r, _ := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	for name, mutate := range map[string]func(*Receipt){
		"git-succeeded":        func(r *Receipt) { r.Phases.Git.State = "succeeded" },
		"git-unknown":          func(r *Receipt) { r.Phases.Git.State = "unknown" },
		"setup":                func(r *Receipt) { r.Phases.Setup.State = "succeeded" },
		"presentation":         func(r *Receipt) { r.Phases.Presentation.State = "succeeded" },
		"registry-id":          func(r *Receipt) { r.RegistryID = parent.RegistryID },
		"proposal-id":          func(r *Receipt) { r.ProposedCheckoutID = parent.CheckoutID },
		"checkout-id":          func(r *Receipt) { r.CheckoutID = parent.CheckoutID },
		"checkout-ref":         func(r *Receipt) { r.CheckoutRef = parent.CheckoutRef },
		"managed-digest":       func(r *Receipt) { r.ManagedHookDigest = strings.Repeat("a", 64) },
		"reconciliation":       func(r *Receipt) { r.LatestReconciliation = &reconciliationRecord{} },
		"no-consent":           func(r *Receipt) { r.AttachmentConsent = nil },
		"effects-before-begin": func(r *Receipt) { r.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: true} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := r
			mutate(&bad)
			if _, err := decodeReceipt(l.owner.ns, r.OperationID, StateFile{Data: retryStateJSON(t, bad)}); err == nil {
				t.Fatal("retry receipt accepted forbidden phase or creation authority")
			}
		})
	}
}

func TestAttachmentRetryStateRegistryRelationsFailClosed(t *testing.T) {
	for _, change := range []string{"missing-parent", "retry-parent", "intent-digest", "plan-digest", "consent", "creation-id", "entry-ref", "checkout-id", "checkout-ref", "registry-id", "future-parent-revision"} {
		t.Run(change, func(t *testing.T) {
			_, _, l, parent := retryParentFixture(t)
			r, _ := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
			p, err := decodeAttachmentRetryParams(r.Intent)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.owner.withOwner(func() error {
				switch change {
				case "missing-parent":
					path := filepath.Join(l.owner.ns.Root, "operations", parent.OperationID+".json")
					if err := os.Rename(path, filepath.Join(t.TempDir(), "owned-parent.json")); err != nil {
						return err
					}
				case "entry-ref":
					reg, file, _, _, err := readRegistryScope(l.owner.ns)
					if err != nil {
						return err
					}
					reg.Entries[0].CheckoutRef += "-bad-ref"
					if err := NewRegistry(l.owner).save(reg, &file); err != nil {
						return err
					}
				default:
					switch change {
					case "retry-parent":
						// A locally valid retry cannot serve as a create parent.
						other := r
						other.OperationID, other.Plan.OperationID = reconciliationAttemptB, reconciliationAttemptB
						other.Plan.Digest, err = planDigest(other.Plan)
						if err != nil {
							return err
						}
						if err := l.save(other, nil); err != nil {
							return err
						}
						p.ParentOperationID = other.OperationID
					case "intent-digest":
						p.ParentIntentDigest = digest("wrong original intent")
					case "plan-digest":
						p.ParentPlanDigest = digest("wrong parent plan")
					case "consent":
						consent := *r.AttachmentConsent
						consent.ConfigDigest = digest("wrong consent")
						r.AttachmentConsent = &consent
						p.ConsentDigest = digest(string(retryStateJSON(t, consent)))
					case "creation-id":
						r.ProposedCheckoutID = reconciliationAttemptB
					case "checkout-id":
						p.CheckoutID = reconciliationAttemptB
					case "checkout-ref":
						p.CheckoutRef += "-bad-ref"
					case "registry-id":
						p.RegistryID = reconciliationAttemptB
					case "future-parent-revision":
						p.ExpectedParentRevision = parent.Revision + 1
					}
					r = retryStateRebind(t, r, p)
					// Raw owned-fixture corruption exercises the reader, not writer admission.
					createWrite(t, filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json"), string(retryStateJSON(t, r)), 0600)
				}
				_, _, _, _, err := readRegistryScope(l.owner.ns)
				return err
			}); err != ErrStateBlocked {
				t.Fatal("cross-kind corruption did not block scope", err)
			}
		})
	}
}

func TestAttachmentRetryStateHistoricalParentReconciliationAndRetirement(t *testing.T) {
	root, e, l, parent := retryParentFixture(t)
	r, _ := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	preview := reconciliationPreviewAfterClose(t, root, e, l.owner, reconciliationAttemptB)
	l = reconciliationAcquire(t, root, e)
	reconciliationApply(t, l, preview, parent)
	current := arc47Read(t, l.owner, parent.OperationID)
	want := parent
	want.Revision, want.OwnerEpoch, want.LatestReconciliation = current.Revision, current.OwnerEpoch, current.LatestReconciliation
	if current.Revision != parent.Revision+1 || current.LatestReconciliation == nil || !reflect.DeepEqual(current, want) {
		t.Fatal("parent reconciliation changed original creation facts")
	}
	if err := l.owner.withOwner(func() error {
		reg, file, records, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		if len(records) != 2 {
			t.Fatal("retry disappeared after parent reconciliation")
		}
		reg.Entries[0].Retired = true
		reg.Revision++
		if err := NewRegistry(l.owner).save(reg, &file); err != nil {
			return err
		}
		_, _, records, _, err = readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		if len(records) != 2 {
			t.Fatal("retirement invalidated retained retry evidence")
		}
		s, err := readAttachmentRetryScope(l.owner, parent.OperationID, r.OperationID)
		if err == nil && (s.attempt == nil || !reflect.DeepEqual(*s.attempt, r) || !s.entry.Retired) {
			t.Fatal("historical scope required obsolete physical parent bytes")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentRetryStateCombinedCapacityAndReservedFinalization(t *testing.T) {
	for _, limit := range []string{"records", "active"} {
		t.Run(limit, func(t *testing.T) {
			root, e, l, parent := retryParentFixture(t)
			review := retryStateReview(t, l, parent, reconciliationAttemptA)
			if limit == "records" {
				l.limits.records = 1 // The retained create parent consumes this slot.
			} else {
				intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
				arc47Prepare(t, l, intent, plan)
				l.limits.active = 1
				review = retryStateReview(t, l, parent, reconciliationAttemptA)
			}
			before := fixtureFiles(t, l.owner.ns.Root)
			if err := l.owner.withOwner(func() error {
				_, _, err := l.prepareAttachmentRetryLocked(review, parent)
				return err
			}); err != ErrCapacityExceeded {
				t.Fatal("combined ledger limit did not refuse new retry slot", err)
			}
			createAbsent(t, filepath.Join(l.owner.ns.Root, "operations", review.Plan.OperationID+".json"))
			checkpointUnchanged(t, l.owner.ns.Root, before)
		})
	}
	_, _, l, parent := retryParentFixture(t)
	var before attachmentRetryScope
	if err := l.owner.withOwner(func() error {
		var err error
		before, err = readAttachmentRetryScope(l.owner, parent.OperationID, reconciliationAttemptA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r, f := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	ticket, _, pendingFile := retryStateBegin(t, l, r, f)
	l.limits.records, l.limits.active = 2, 1
	if err := l.owner.withOwner(func() error {
		records, err := l.all()
		if err != nil {
			return err
		}
		_, _, scanned, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		scope, err := readAttachmentRetryScope(l.owner, parent.OperationID, r.OperationID)
		if err != nil {
			return err
		}
		if len(records) != 2 || len(scanned) != 2 || len(scope.records) != 2 || scope.fullDigest == before.fullDigest || scope.externalDigest != before.externalDigest {
			t.Fatal("retry was not counted/hashed as combined retained evidence")
		}
		if err := l.capacity(records); err != ErrCapacityExceeded {
			t.Fatal("new slot admitted at full combined capacity", err)
		}
		_, err = l.finishAttachmentRetryLocked(ticket, pendingFile, "failed", AttachmentEffects{ReleaseHealthy: true}, "attachment_blocked")
		return err
	}); err != nil {
		t.Fatal("reserved retry finalization failed at capacity", err)
	}
}

func TestAttachmentRetryStatePlacementAndGlobalGitConflicts(t *testing.T) {
	for _, direction := range []string{"generic-over-retry", "retry-over-pending-git"} {
		t.Run(direction, func(t *testing.T) {
			root, e, l, parent := retryParentFixture(t)
			review := retryStateReview(t, l, parent, reconciliationAttemptA)
			intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
			if direction == "generic-over-retry" {
				retryStatePrepare(t, l, parent, review)
				var params CreateParams
				if err := json.Unmarshal(intent.Params, &params); err != nil {
					t.Fatal(err)
				}
				params.Path, plan.Path = review.Plan.Path, review.Plan.Path
				intent.Params = retryStateJSON(t, params)
				var err error
				intent, plan.OriginalIntentDigest, err = canonicalIntent(intent)
				if err != nil {
					t.Fatal(err)
				}
				plan.Digest, err = planDigest(plan)
				if err != nil {
					t.Fatal(err)
				}
				before := fixtureFiles(t, l.owner.ns.Root)
				if _, err := l.Prepare(intent, plan); err != ErrOperationBusy {
					t.Fatal("generic create ignored active retry placement", err)
				}
				checkpointUnchanged(t, l.owner.ns.Root, before)
			} else {
				other := arc47Prepare(t, l, intent, plan)
				arc47Begin(t, l, other, "git")
				review = retryStateReview(t, l, parent, reconciliationAttemptA)
				before := fixtureFiles(t, l.owner.ns.Root)
				if err := l.owner.withOwner(func() error {
					_, _, err := l.prepareAttachmentRetryLocked(review, parent)
					return err
				}); err != ErrOperationBusy {
					t.Fatal("typed retry ignored another receipt's pending Git", err)
				}
				checkpointUnchanged(t, l.owner.ns.Root, before)
			}
		})
	}
}

func TestAttachmentRetryStateTypedTicketRejectsSameBytesReplacement(t *testing.T) {
	root, e, l, parent := retryParentFixture(t)
	r, f := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
	ticket, _, pendingFile := retryStateBegin(t, l, r, f)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(l.owner.ns.Root, "operations", r.OperationID+".json")
	if err := os.Rename(path, filepath.Join(t.TempDir(), "owned-pending.json")); err != nil {
		t.Fatal(err)
	}
	createWrite(t, path, string(pendingFile.Data), 0600)
	l = reconciliationAcquire(t, root, e)
	before := fixtureFiles(t, l.owner.ns.Root)
	if err := l.owner.withOwner(func() error {
		_, err := l.finishAttachmentRetryLocked(ticket, pendingFile, "succeeded", AttachmentEffects{ReleaseHealthy: true}, "")
		return err
	}); err != ErrStaleReceipt {
		t.Fatal("typed ticket adopted same-bytes replacement", err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestAttachmentRetryStatePrepareRejectsChangedReviewScope(t *testing.T) {
	root, e, l, parent := retryParentFixture(t)
	review := retryStateReview(t, l, parent, reconciliationAttemptA)
	intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
	arc47Prepare(t, l, intent, plan)
	if err := l.owner.withOwner(func() error {
		before := fixtureFiles(t, l.owner.ns.Root)
		r, f, err := l.prepareAttachmentRetryLocked(review, parent)
		if err != ErrStaleReceipt || !reflect.DeepEqual(r, Receipt{}) || !reflect.DeepEqual(f, StateFile{}) {
			t.Fatalf("typed prepare accepted stale scope after unrelated receipt: %+v %+v %v", r, f, err)
		}
		createAbsent(t, filepath.Join(l.owner.ns.Root, "operations", review.Plan.OperationID+".json"))
		checkpointUnchanged(t, l.owner.ns.Root, before)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentRetryStatePrepareEnforcesRetainedHistory(t *testing.T) {
	for _, outcome := range []string{"succeeded", "already_attached", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			_, _, l, parent := retryParentFixture(t)
			r, f := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
			ticket, _, pendingFile := retryStateBegin(t, l, r, f)
			code := ""
			wantErr := ErrOperationConflict
			if outcome == "unknown" {
				code, wantErr = "attachment_blocked", ErrOperationBusy
			}
			if err := l.owner.withOwner(func() error {
				_, err := l.finishAttachmentRetryLocked(ticket, pendingFile, outcome, AttachmentEffects{ReleaseHealthy: true}, code)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			// This pure review deliberately bypasses the executor's history predicate.
			review := retryStateReview(t, l, parent, reconciliationAttemptB)
			if err := l.owner.withOwner(func() error {
				before := fixtureFiles(t, l.owner.ns.Root)
				r, f, err := l.prepareAttachmentRetryLocked(review, parent)
				if err != wantErr || !reflect.DeepEqual(r, Receipt{}) || !reflect.DeepEqual(f, StateFile{}) {
					t.Fatalf("typed prepare ignored retained %s: %+v %+v %v, want %v", outcome, r, f, err, wantErr)
				}
				createAbsent(t, filepath.Join(l.owner.ns.Root, "operations", review.Plan.OperationID+".json"))
				checkpointUnchanged(t, l.owner.ns.Root, before)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttachmentRetryStatePrepareRejectsCurrentlyRetiredEntry(t *testing.T) {
	_, _, l, parent := retryParentFixture(t)
	if err := l.owner.withOwner(func() error {
		reg, file, _, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		reg.Entries[0].Retired = true
		reg.Revision++
		return NewRegistry(l.owner).save(reg, &file)
	}); err != nil {
		t.Fatal(err)
	}
	// A current scope digest alone cannot authorize a retired target.
	review := retryStateReview(t, l, parent, reconciliationAttemptA)
	if err := l.owner.withOwner(func() error {
		before := fixtureFiles(t, l.owner.ns.Root)
		r, f, err := l.prepareAttachmentRetryLocked(review, parent)
		if err != ErrOperationConflict || !reflect.DeepEqual(r, Receipt{}) || !reflect.DeepEqual(f, StateFile{}) {
			t.Fatalf("typed prepare accepted retired registration: %+v %+v %v", r, f, err)
		}
		createAbsent(t, filepath.Join(l.owner.ns.Root, "operations", review.Plan.OperationID+".json"))
		checkpointUnchanged(t, l.owner.ns.Root, before)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentRetryStateFreshTransitionsRequireReviewedParentWitness(t *testing.T) {
	for _, transition := range []string{"begin", "finalize"} {
		for _, drift := range []string{"revision", "same-bytes-replacement", "same-identity-bytes"} {
			t.Run(transition+"/"+drift, func(t *testing.T) {
				_, _, l, parent := retryParentFixture(t)
				r, f := retryStatePrepare(t, l, parent, retryStateReview(t, l, parent, reconciliationAttemptA))
				var ticket WorkerTicket
				if transition == "finalize" {
					ticket, r, f = retryStateBegin(t, l, r, f)
				}
				if err := l.owner.withOwner(func() error {
					current, parentFile, err := l.load(parent.OperationID)
					if err != nil {
						return err
					}
					path := filepath.Join(l.owner.ns.Root, "operations", parent.OperationID+".json")
					switch drift {
					case "revision":
						current.Revision++
						if err := l.save(current, &parentFile); err != nil {
							return err
						}
					case "same-bytes-replacement":
						// Retain the old inode so replacement cannot reuse its identity.
						if err := os.Rename(path, filepath.Join(t.TempDir(), "owned-reviewed-parent.json")); err != nil {
							return err
						}
						createWrite(t, path, string(parentFile.Data), 0600)
					case "same-identity-bytes":
						createWrite(t, path, string(parentFile.Data)+"\n", 0600)
					}
					changed, changedFile, err := l.load(parent.OperationID)
					if err != nil {
						return err
					}
					switch drift {
					case "revision":
						if changed.Revision != parent.Revision+1 {
							t.Fatal("parent revision drift was not published")
						}
					case "same-bytes-replacement":
						if changedFile.Identity == parentFile.Identity || !bytes.Equal(changedFile.Data, parentFile.Data) || !reflect.DeepEqual(changed, parent) {
							t.Fatal("fixture did not replace only the parent's physical identity")
						}
					case "same-identity-bytes":
						if changedFile.Identity != parentFile.Identity || bytes.Equal(changedFile.Data, parentFile.Data) || !reflect.DeepEqual(changed, parent) {
							t.Fatal("fixture did not change only the parent's physical bytes")
						}
					}
					// Retained back-references stay readable; they are not fresh authority.
					scope, err := readAttachmentRetryScope(l.owner, parent.OperationID, r.OperationID)
					if err != nil {
						return err
					}
					if scope.attempt == nil || !reflect.DeepEqual(*scope.attempt, r) || !reflect.DeepEqual(scope.parent, changed) {
						t.Fatal("parent witness drift invalidated retained historical scope")
					}
					before := fixtureFiles(t, l.owner.ns.Root)
					if transition == "begin" {
						worker, got, file, err := l.beginAttachmentRetryLocked(r, f)
						if err != ErrStaleReceipt || worker != (WorkerTicket{}) || !reflect.DeepEqual(got, Receipt{}) || !reflect.DeepEqual(file, StateFile{}) {
							t.Fatalf("fresh begin adopted changed parent witness: %+v %+v %+v %v", worker, got, file, err)
						}
					} else {
						got, err := l.finishAttachmentRetryLocked(ticket, f, "succeeded", AttachmentEffects{ReleaseHealthy: true}, "")
						if err != ErrStaleReceipt || !reflect.DeepEqual(got, Receipt{}) {
							t.Fatalf("fresh ACK adopted changed parent witness: %+v %v", got, err)
						}
					}
					retained, retainedFile, err := l.load(r.OperationID)
					if err != nil {
						return err
					}
					if !reflect.DeepEqual(retained, r) || !sameStateFile(retainedFile, f) {
						t.Fatal("stale transition minted a worker or acknowledged pending effects")
					}
					checkpointUnchanged(t, l.owner.ns.Root, before)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
