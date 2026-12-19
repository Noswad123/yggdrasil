//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yggdrasil/internal/store"
)

type leftoverFixture struct {
	root, storage string
	e             Engine
	origin        Receipt
	m             *store.Manager
}

// Interrupt the real owned invocation after durable proof, then release healthy
// ownership. No manually assembled current appearance grants recovery authority.
func newLeftoverFixture(t *testing.T, initialized, published bool) leftoverFixture {
	t.Helper()
	var f leftoverFixture
	if initialized {
		f.root, f.e, f.storage, f.m = attachmentFixture(t)
	} else {
		f.root, f.e, f.storage = checkpointFixture(t)
	}
	createWrite(t, filepath.Join(f.root, "ordinary"), "original\n", 0600)
	fixtureGit(t, f.root, "add", "ordinary")
	fixtureGit(t, f.root, "-c", "commit.gpgsign=false", "commit", "-m", "leftover fixture")
	req := createRequest(t, f.e, checkpointRequest(t, f.root, "create", CreateParams{BranchMode: "new", Branch: "leftover-owned", Path: filepath.Join(f.storage, "leftover")}))
	cut := errors.New("fixture coordinator interruption")
	hooks := createHooks{}
	if published {
		hooks.afterRegistry = func() error { return cut }
	} else {
		hooks.afterSettledCreate = func() error { return cut }
	}
	got := f.e.createReviewedWithHooks(fixtureContext(t), req, hooks)
	if got.Receipt == nil || got.Error == nil || got.Error.Code != "coordinator_interrupted" {
		t.Fatalf("cut not reached: %+v", got)
	}
	f.origin = *got.Receipt
	if !leftoverOriginEligible(f.origin) || f.origin.Phases.Git.State != "unknown" || f.origin.PendingPhase != "git" || f.origin.CheckoutID != "" {
		t.Fatalf("not a settled pending create: %+v", f.origin)
	}
	reg, err := ObserveRegistry(fixtureContext(t), f.e, f.root)
	if err != nil || len(reg.Entries) != map[bool]int{false: 0, true: 1}[published] {
		t.Fatalf("unexpected publication: %+v %v", reg, err)
	}
	return f
}

func (f leftoverFixture) params() RemoveParams {
	ref := f.origin.SettledCreate.CheckoutRef
	return RemoveParams{OriginOperationID: f.origin.OperationID, CheckoutRef: ref, Mode: "recover_leftover", QuiescenceAck: &QuiescenceAck{CheckoutRef: ref, Confirmed: true}}
}

func TestLeftoverRealSettledCreateRecovery(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		for _, published := range []bool{false, true} {
			name := map[bool]string{false: "pre-registry", true: "pre-ACK"}[published] + map[bool]string{false: "-unconfigured", true: "-private"}[initialized]
			t.Run(name, func(t *testing.T) {
				f := newLeftoverFixture(t, initialized, published)
				var private map[string]removalAdmissionNode
				if initialized {
					private = removalAdmissionSnapshot(t, f.e.DataRoot)
				}
				createWrite(t, filepath.Join(f.origin.Plan.Path, "ordinary"), "discard only after force\n", 0600)
				params := f.params()
				if _, err := f.e.reviewLeftoverRemoval(fixtureContext(t), f.root, arc47OtherOperation, params, nil); err == nil {
					t.Fatal("ordinary dirty loss bypassed force")
				}
				params.Force = true
				refs := fixtureGit(t, f.root, "show-ref", "--head")
				review, err := f.e.reviewLeftoverRemoval(fixtureContext(t), f.root, arc47OtherOperation, params, nil)
				if err != nil || review.SettledCreateDigest != settledCreateDigest(f.origin) {
					t.Fatalf("review: %+v %v", review, err)
				}
				got, err := f.e.applyLeftoverRemoval(fixtureContext(t), review, nil)
				removalExecPositive(t, got, err)
				if got.OriginReceipt == nil || !leftoverRecovered(*got.OriginReceipt) || got.OriginReceipt.PendingPhase != "git" || got.OriginReceipt.Phases.Git.State != "unknown" || got.OriginReceipt.Status != f.origin.Status || got.OriginReceipt.WorkerEpoch != f.origin.WorkerEpoch {
					t.Fatalf("origin outcome rewritten or proof absent: %+v", got.OriginReceipt)
				}
				if refs != fixtureGit(t, f.root, "show-ref", "--head") {
					t.Fatal("recovery modified branch refs")
				}
				createAbsent(t, f.origin.Plan.Path)
				if initialized && !reflect.DeepEqual(private, removalAdmissionSnapshot(t, f.e.DataRoot)) {
					t.Fatal("recovery changed canonical private data")
				}
				// Reappearance cannot turn a historical apply into another deletion.
				if err := os.Mkdir(f.origin.Plan.Path, 0700); err != nil {
					t.Fatal(err)
				}
				marker := filepath.Join(f.origin.Plan.Path, "replacement")
				createWrite(t, marker, "survive replay", 0600)
				again, err := f.e.applyLeftoverRemoval(fixtureContext(t), review, nil)
				if err != nil || !again.Historical || again.ObservedGit != nil || again.OriginReceipt == nil || !leftoverRecovered(*again.OriginReceipt) {
					t.Fatalf("historical replay: %+v %v", again, err)
				}
				if string(attachmentRead(t, marker)) != "survive replay" {
					t.Fatal("historical replay touched replacement")
				}
			})
		}
	}
}

func TestLeftoverPrivateOriginPublicationReusesProvenSurvival(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "published", true: "origin-publication-interrupted"}[interrupted], func(t *testing.T) {
			f := newLeftoverFixture(t, true, false)
			review, frozen, err := f.e.reviewRemovalAuthority(fixtureContext(t), f.root, arc47OtherOperation, f.params(), nil)
			if err != nil {
				t.Fatal(err)
			}
			l := reconciliationAcquire(t, f.root, f.e)
			var session *removalExecSession
			got, err := l.applyProtectedRemovalWithHooks(fixtureContext(t), review, frozen, removalHooks{
				newSession: func(ctx context.Context) removalGuardSession {
					if session != nil {
						t.Fatal("executor reset the cumulative private-guard budget")
					}
					session = &removalExecSession{removalGuardSession: store.NewAttachmentSession(ctx), t: t}
					return session
				},
				afterACK: func() error {
					if session == nil || session.checks != 3 || session.survivors != 1 {
						t.Fatal("child ACK did not follow the shared admission/start guards and one successful survivor check")
					}
					child, _, err := l.load(review.Plan.OperationID)
					if err != nil || child.Status != "complete" || child.Phases.Git.State != "succeeded" {
						t.Fatal("origin publication reached without a confirmed successful child ACK", err)
					}
					parent, _, err := l.load(f.origin.OperationID)
					if err != nil || validateSettledCreateEvidence(parent) != nil || parent.LeftoverRecovery != nil || settledCreateDigest(parent) != settledCreateDigest(f.origin) {
						t.Fatal("child ACK changed original settled invocation evidence", err)
					}
					if interrupted {
						return ErrStateBlocked
					}
					return nil
				},
			})
			if session == nil || session.checks != 3 || session.survivors != 1 || session.closed != 1 {
				t.Fatal("origin publication retraversed survivors or replaced/leaked the bounded guard session")
			}
			if !interrupted {
				removalExecPositive(t, got, err)
				if got.OriginReceipt == nil || !leftoverRecovered(*got.OriginReceipt) {
					t.Fatal("successful private removal did not publish permanent origin proof")
				}
				return
			}
			if !errors.Is(err, ErrStateBlocked) || got.Receipt == nil || got.Receipt.Status != "complete" || got.Receipt.Phases.Git.State != "succeeded" || !got.TargetAbsent || !got.RegistryRetired || got.OriginReceipt != nil {
				t.Fatalf("origin publication failure discarded known removal evidence: %+v %v", got, err)
			}
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			replay, err := f.e.applyLeftoverRemoval(fixtureContext(t), review, nil)
			if err != nil || !replay.Historical || replay.ObservedGit != nil || replay.Receipt == nil || replay.Receipt.Phases.Git.State != "succeeded" || replay.OriginReceipt == nil || leftoverRecovered(*replay.OriginReceipt) {
				t.Fatalf("interrupted private origin publication resumed or lost successful child evidence: %+v %v", replay, err)
			}
		})
	}
}

func TestSettledCreateEvidenceSurvivesObservationHistory(t *testing.T) {
	for _, published := range []bool{false, true} {
		t.Run(map[bool]string{false: "pre-registry", true: "pre-ACK"}[published], func(t *testing.T) {
			f := newLeftoverFixture(t, false, published)
			beforeScope, beforeProof := settledCreateScope(f.origin), settledCreateDigest(f.origin)
			preview, err := previewReconciliation(fixtureContext(t), f.e, f.root, f.origin.OperationID, reconciliationAttemptA)
			if err != nil {
				t.Fatal(err)
			}
			l := reconciliationAcquire(t, f.root, f.e)
			if _, err := l.applyReconciliation(fixtureContext(t), preview); err != nil {
				t.Fatal(err)
			}
			observed, _, err := l.load(f.origin.OperationID)
			if err != nil || observed.Revision != f.origin.Revision+1 || observed.OwnerEpoch != l.owner.Epoch() || observed.OwnerEpoch == f.origin.OwnerEpoch || observed.LatestReconciliation == nil {
				t.Fatal("fixture did not publish a new revision/owner/reconciliation history", err)
			}
			if observed.WorkerEpoch != f.origin.WorkerEpoch || settledCreateScope(observed) != beforeScope || settledCreateDigest(observed) != beforeProof || validateSettledCreateEvidence(observed) != nil {
				t.Fatal("observation history invalidated the frozen settled invocation")
			}
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			review, err := f.e.reviewLeftoverRemoval(fixtureContext(t), f.root, arc47OtherOperation, f.params(), nil)
			if err != nil || review.ParentRevision != observed.Revision || review.SettledCreateDigest != beforeProof {
				t.Fatalf("recovery could not review the revised origin with unchanged settled proof: %+v %v", review, err)
			}
		})
	}
}

func TestLeftoverRefusesUnqualifiedCurrentAppearance(t *testing.T) {
	for _, mutation := range []string{"legacy-no-proof", "root-replaced", "admin-replaced", "missing-registration", "hook-lock"} {
		t.Run(mutation, func(t *testing.T) {
			f := newLeftoverFixture(t, false, false)
			params := f.params()
			snapshot, err := Discover(fixtureContext(t), f.origin.Plan.Path)
			if err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "legacy-no-proof":
				l := reconciliationAcquire(t, f.root, f.e)
				err := l.owner.withOwner(func() error {
					r, file, err := l.load(f.origin.OperationID)
					if err != nil {
						return err
					}
					r.SettledCreate = nil
					return l.save(r, &file)
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := l.owner.Close(); err != nil {
					t.Fatal(err)
				}
			case "root-replaced":
				if err := os.Rename(f.origin.Plan.Path, f.origin.Plan.Path+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.origin.Plan.Path, 0700); err != nil {
					t.Fatal(err)
				}
			case "admin-replaced":
				admin := snapshot.Repository.GitDir
				if err := os.Rename(admin, admin+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(admin, 0700); err != nil {
					t.Fatal(err)
				}
			case "missing-registration":
				if err := os.Rename(snapshot.Repository.GitDir, snapshot.Repository.GitDir+"-missing"); err != nil {
					t.Fatal(err)
				}
			case "hook-lock":
				createWrite(t, filepath.Join(snapshot.Repository.CommonDir, managedHookLockName), "stale", 0600)
			}
			if _, err := f.e.reviewLeftoverRemoval(fixtureContext(t), f.root, arc47OtherOperation, params, nil); err == nil {
				t.Fatal("unqualified current appearance admitted recovery")
			}
		})
	}
}

func TestLeftoverHostUnknownCannotBecomeOperatorProof(t *testing.T) {
	f := newLeftoverFixture(t, false, false)
	l := reconciliationAcquire(t, f.root, f.e)
	checker := removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
		w := removalAdmissionWitness(req)
		w.State = "unknown"
		return w, nil
	})
	p := f.params()
	p.Force = true
	if _, err := l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, p, checker); err == nil {
		t.Fatal("operator acknowledgement bypassed unknown host")
	}
}

func TestSettledCreateNeverProvesFailedOrUncertainInvocation(t *testing.T) {
	for _, outcome := range []string{"nonzero", "cleanup-uncertain", "replaced-root"} {
		t.Run(outcome, func(t *testing.T) {
			root, e, storage := checkpointFixture(t)
			req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Branch: "not-settled", Path: filepath.Join(storage, "target")}))
			got := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{run: func(ctx context.Context, repo Repository, plan Plan) gitCreateResult {
				r := runCreateGit(ctx, repo, plan)
				if !r.ExitedOK || !r.directCleanupKnown() {
					t.Fatal("fixture Git failed")
				}
				switch outcome {
				case "nonzero":
					r.ExitedOK = false
				case "cleanup-uncertain":
					r.PipeUncertain = true
				case "replaced-root":
					if err := os.Rename(plan.Path, plan.Path+"-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(plan.Path, 0700); err != nil {
						t.Fatal(err)
					}
				}
				return r
			}})
			if got.Receipt == nil || got.Receipt.SettledCreate != nil || got.Receipt.LeftoverRecovery != nil || got.Receipt.Phases.Git.State != "unknown" {
				t.Fatalf("weak create minted proof: %+v", got)
			}
		})
	}
}

func TestLeftoverPermanentProofRequiresJoinedChild(t *testing.T) {
	f := newLeftoverFixture(t, false, false)
	r := f.origin
	hash := digest("invented child")
	r.LeftoverRecovery = &leftoverRecoveryProof{Version: 1, OperationID: arc47OtherOperation, IntentDigest: hash, PlanDigest: hash, SettledDigest: settledCreateDigest(r), CheckoutRef: r.SettledCreate.CheckoutRef, RootAbsent: true, AdminAbsent: true, GitAbsent: true, BranchPreserved: true, CanonicalPreserved: true}
	if validateLeftoverRecoveryProof(r) != nil {
		t.Fatal("fixture proof is not shape-valid")
	}
	reg, err := ObserveRegistry(fixtureContext(t), f.e, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if validateLeftoverRecoveryRelations(reg, []Receipt{r}) == nil {
		t.Fatal("standalone flag released origin without joined successful child/tombstone")
	}
	data, err := marshalState(r)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope["leftover_recovery"], &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"version", "root_absent", "admin_absent", "git_absent", "branch_preserved", "canonical_preserved"} {
		for _, value := range []string{"", "null", "1.5", "\"true\""} {
			copy := make(map[string]json.RawMessage, len(fields))
			for k, v := range fields {
				copy[k] = v
			}
			if value == "" {
				delete(copy, field)
			} else {
				copy[field] = json.RawMessage(value)
			}
			envelope["leftover_recovery"], _ = json.Marshal(copy)
			encoded, _ := json.Marshal(envelope)
			if validateCreateRecoveryEncoding(encoded) == nil {
				t.Fatalf("accepted recovery %s=%s", field, value)
			}
		}
	}
}

func TestLeftoverExemptionDoesNotCoverUnrelatedPendingGit(t *testing.T) {
	f := newLeftoverFixture(t, false, false)
	l := reconciliationAcquire(t, f.root, f.e)
	err := l.owner.withOwner(func() error {
		other := f.origin
		other.OperationID, other.ProposedCheckoutID = reconciliationAttemptB, registryProposal
		other.SettledCreate = nil
		other.Plan.OperationID = other.OperationID
		other.Plan.Path, other.Plan.Branch = filepath.Join(f.storage, "unrelated"), "unrelated-pending"
		params, err := marshalState(CreateParams{BranchMode: "new", Branch: other.Plan.Branch, Path: other.Plan.Path})
		if err != nil {
			return err
		}
		other.Intent.Params = params
		other.Intent, other.IntentDigest, err = canonicalIntent(other.Intent)
		if err != nil {
			return err
		}
		other.Plan.OriginalIntentDigest = other.IntentDigest
		other.Plan.Digest, err = planDigest(other.Plan)
		if err != nil {
			return err
		}
		// Synthetic unknown execution evidence has no settled witness and is
		// deliberately fenced, even though its path and branch do not overlap.
		return l.save(other, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.reviewLeftoverRemoval(fixtureContext(t), f.root, arc47OtherOperation, f.params(), nil); !errors.Is(err, ErrOperationBusy) {
		t.Fatalf("unrelated pending Git bypassed: %v", err)
	}
	if _, err := os.Lstat(f.origin.Plan.Path); err != nil {
		t.Fatal("review touched original root", err)
	}
}

func TestLeftoverInterruptedPublicationNeverDeletesAgain(t *testing.T) {
	for _, stage := range []string{"retired-before-ACK", "ACK-before-proof"} {
		t.Run(stage, func(t *testing.T) {
			f := newLeftoverFixture(t, false, false)
			review, frozen, err := f.e.reviewRemovalAuthority(fixtureContext(t), f.root, arc47OtherOperation, f.params(), nil)
			if err != nil {
				t.Fatal(err)
			}
			l := reconciliationAcquire(t, f.root, f.e)
			cut := errors.New("cut before permanent proof")
			hooks := removalHooks{}
			if stage == "retired-before-ACK" {
				hooks.afterTombstone = func() error { return cut }
			} else {
				hooks.afterACK = func() error { return cut }
			}
			got, err := l.applyProtectedRemovalWithHooks(fixtureContext(t), review, frozen, hooks)
			if err == nil || got.Receipt == nil || !got.RegistryRetired {
				t.Fatalf("cut not observed: %+v %v", got, err)
			}
			if err := l.owner.Close(); err != nil {
				t.Fatal(err)
			}
			l = reconciliationAcquire(t, f.root, f.e)
			parent, _, err := l.load(f.origin.OperationID)
			if err != nil || parent.LeftoverRecovery != nil || parent.PendingPhase != "git" {
				t.Fatalf("cut released origin: %+v %v", parent, err)
			}
			calls := 0
			replay, err := l.applyProtectedRemovalWithHooks(fixtureContext(t), review, nil, removalHooks{run: func(context.Context, Repository, Plan, func(func() error) error) gitCreateResult {
				calls++
				return gitCreateResult{}
			}})
			if err != nil || !replay.Historical || calls != 0 || replay.OriginReceipt == nil || leftoverRecovered(*replay.OriginReceipt) {
				t.Fatalf("interrupted replay resumed: %+v %v calls=%d", replay, err, calls)
			}
		})
	}
}

func TestCreateRecoveryEncodingRequiresLosslessScalars(t *testing.T) {
	f := newLeftoverFixture(t, false, false)
	data, err := marshalState(f.origin)
	if err != nil || validateCreateRecoveryEncoding(data) != nil {
		t.Fatal("valid settled encoding rejected", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	var proof map[string]json.RawMessage
	if err := json.Unmarshal(envelope["settled_create"], &proof); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"version", "started", "exited_ok", "cleanup_known"} {
		for _, raw := range []string{"", "null", "1.0", "\"true\""} {
			copy := make(map[string]json.RawMessage, len(proof))
			for k, v := range proof {
				copy[k] = v
			}
			if raw == "" {
				delete(copy, field)
			} else {
				copy[field] = json.RawMessage(raw)
			}
			envelope["settled_create"], _ = json.Marshal(copy)
			bad, _ := json.Marshal(envelope)
			if validateCreateRecoveryEncoding(bad) == nil {
				t.Fatalf("accepted %s=%s", field, raw)
			}
		}
	}
}

func TestSettledCreateScopeAndCapacityBounds(t *testing.T) {
	f := newLeftoverFixture(t, false, false)
	r := f.origin
	wire, err := marshalState(r.SettledCreate)
	if err != nil || len(wire) > maxSettledCreateBytes {
		t.Fatalf("unbounded settled proof: %d %v", len(wire), err)
	}
	for name, mutate := range map[string]func(*Receipt){
		"worker":   func(r *Receipt) { r.WorkerEpoch = reconciliationAttemptB },
		"plan":     func(r *Receipt) { r.Plan.Path += "replacement" },
		"intent":   func(r *Receipt) { r.Intent.DataRoot += "replacement" },
		"proposal": func(r *Receipt) { r.ProposedCheckoutID = reconciliationAttemptB },
		"consent":  func(r *Receipt) { c := *r.AttachmentConsent; c.Initialized = !c.Initialized; r.AttachmentConsent = &c },
	} {
		copy := r
		mutate(&copy)
		if validateSettledCreateEvidence(copy) == nil {
			t.Fatalf("settled scope ignored %s", name)
		}
	}
	base := withoutCreateRecoveryGrowth(r)
	before, _ := marshalState(base)
	// Model an exact immutable 56 KiB admission shape without changing its
	// serialized escaping overhead. Main validates this through shared admission.
	base.Plan.Warnings = append(base.Plan.Warnings, "")
	withWarning, _ := marshalState(base)
	padding := MaxReceiptBytes - receiptRecoveryHeadroom - len(withWarning) - 1
	if padding < 0 {
		t.Fatal("fixture already exceeds admission")
	}
	base.Plan.Warnings[len(base.Plan.Warnings)-1] = strings.Repeat("x", padding)
	if !createRecoveryGrowthBound(base) {
		t.Fatalf("proof/recovery/reconciliation outgrew headroom, original=%d", len(before))
	}
	if !reflect.DeepEqual(withoutCreateRecoveryGrowth(r).Plan, r.Plan) {
		t.Fatal("growth normalization changed immutable plan")
	}
}
