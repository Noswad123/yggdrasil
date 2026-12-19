//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/store"
)

const retryExecutionAttemptA = "55555555-5555-4555-8555-555555555555"
const retryExecutionAttemptB = "66666666-6666-4666-8666-666666666666"
const retryExecutionAttemptC = "77777777-7777-4777-8777-777777777777"

// Keep this fixture independent of the state-test agent's helper. The parent
// really created its checkout and failed only on an owned attachment conflict.
func retryExecutionParent(t *testing.T) (string, Engine, *Ledger, Receipt) {
	t.Helper()
	root, e, storage, _ := attachmentFixture(t)
	marker := filepath.Join(storage, "retry-native-hook-count")
	createInstallHook(t, root, storage, "printf 'once\\n' >> "+createQuote(marker))
	t.Cleanup(func() {
		if string(attachmentRead(t, marker)) != "once\n" {
			t.Error("retry or replay reran the original foreground Git hook")
		}
	})
	req := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "retry-target")}))
	conflict := filepath.Join(req.Plan.Path, ".env.arc47")
	r := e.createReviewedWithHooks(fixtureContext(t), req, createHooks{beforeAttachment: func() {
		createWrite(t, conflict, "DUMMY_RETRY_OWNED_CONFLICT", 0600)
	}})
	attachmentPartial(t, r, "attachment_blocked")
	if r.Receipt.AttachmentEffects == nil || !attachmentRetryParentEligible(*r.Receipt) {
		t.Fatal("real conflict did not retain known, healthy no-effect evidence")
	}
	if string(attachmentRead(t, marker)) != "once\n" {
		t.Fatal("fixture did not run the initial native foreground hook exactly once")
	}
	if info, err := os.Lstat(conflict); err != nil || !info.Mode().IsRegular() || string(attachmentRead(t, conflict)) != "DUMMY_RETRY_OWNED_CONFLICT" {
		t.Fatal("refusing to remove anything except the owned conflicting target file", err)
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	return root, e, reconciliationAcquire(t, root, e), *r.Receipt
}

func retryExecutionReview(t *testing.T, l *Ledger, parent Receipt, id string) attachmentRetryReview {
	t.Helper()
	r, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, id)
	if err != nil {
		t.Fatal("retry review", err)
	}
	return r
}

// Deliberately implements no Capture method: a retry cannot refresh consent.
type retryExecutionSession struct {
	validate func(string, string, store.AttachmentConsent) error
	attach   func(string, string, store.AttachmentConsent) (store.AttachmentResult, error)
	onClose  func()
	closed   int
}

func (s *retryExecutionSession) Validate(path, root string, c store.AttachmentConsent) error {
	return s.validate(path, root, c)
}

func (s *retryExecutionSession) Attach(path, root string, c store.AttachmentConsent) (store.AttachmentResult, error) {
	return s.attach(path, root, c)
}

func (s *retryExecutionSession) Close() {
	s.closed++
	if s.onClose != nil {
		s.onClose()
	}
}

func retryExecutionFake(t *testing.T, parent Receipt, result store.AttachmentResult, attachErr error) (*retryExecutionSession, *int, *int) {
	t.Helper()
	validations, attachments := 0, 0
	check := func(path, root string, c store.AttachmentConsent) {
		t.Helper()
		if path != parent.Plan.Path || root != parent.Intent.DataRoot || c != *parent.AttachmentConsent {
			t.Fatal("retry replaced original target or retained consent")
		}
	}
	s := &retryExecutionSession{
		validate: func(path, root string, c store.AttachmentConsent) error {
			check(path, root, c)
			validations++
			return nil
		},
		attach: func(path, root string, c store.AttachmentConsent) (store.AttachmentResult, error) {
			check(path, root, c)
			attachments++
			return result, attachErr
		},
	}
	return s, &validations, &attachments
}

func retryExecutionNoSession(t *testing.T) func(context.Context) attachmentRetrySession {
	t.Helper()
	return func(context.Context) attachmentRetrySession {
		t.Fatal("historical or rejected retry opened an attachment session")
		return nil
	}
}

func retryExecutionReceiptPath(l *Ledger, id string) string {
	return filepath.Join(l.owner.ns.Root, "operations", id+".json")
}

func retryExecutionRetained(t *testing.T, l *Ledger, result attachmentRetryResult) Receipt {
	t.Helper()
	if result.Receipt == nil {
		t.Fatal("retry omitted last confirmed durable receipt")
	}
	r := arc47Read(t, l.owner, result.Receipt.OperationID)
	if !reflect.DeepEqual(r, *result.Receipt) {
		t.Fatal("result does not match retained receipt")
	}
	return r
}

func TestAttachmentRetryExecutionRealSuccessPreservesCreationAndPrivateStore(t *testing.T) {
	root, e, l, parent := retryExecutionParent(t)
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	beforePrivate := fixtureFiles(t, m.Root())
	history, err := m.History()
	if err != nil {
		t.Fatal(err)
	}
	parentFile, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	beforeCheckout := registryCheckout(t, root, parent.Plan.Path)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	p, err := decodeAttachmentRetryParams(review.Intent)
	if err != nil || p.ParentOperationID != parent.OperationID || p.RegistryID != parent.RegistryID || p.CheckoutID != parent.CheckoutID || p.CheckoutRef != parent.CheckoutRef || p.ParentIntentDigest != parent.IntentDigest || p.ParentPlanDigest != parent.Plan.Digest {
		t.Fatal("review lost original creation and target references", err)
	}
	got, err := l.applyAttachmentRetry(fixtureContext(t), review)
	if err != nil || got.Historical {
		t.Fatal("real attachment retry", err)
	}
	r := retryExecutionRetained(t, l, got)
	wantEffects := AttachmentEffects{Changed: true, LinksCreated: 2, ReleaseHealthy: true}
	if r.Status != "complete" || r.PendingPhase != "" || r.Phases.Attachment.State != "succeeded" || r.Phases.Git.State != "not_attempted" || r.Phases.Setup.State != "not_requested" || r.Phases.Presentation.State != "not_attempted" || r.RegistryID != "" || r.ProposedCheckoutID != "" || r.CheckoutID != "" || r.CheckoutRef != "" || r.ManagedHookDigest != "" || r.LatestReconciliation != nil || r.AttachmentConsent == nil || *r.AttachmentConsent != *parent.AttachmentConsent || got.ObservedEffects == nil || *got.ObservedEffects != wantEffects || r.AttachmentEffects == nil || *r.AttachmentEffects != wantEffects {
		t.Fatal("retry claimed creation authority or lost attachment evidence")
	}
	afterParent, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil || !sameStateFile(parentFile, afterParent) || !reflect.DeepEqual(arc47Read(t, l.owner, parent.OperationID), parent) {
		t.Fatal("retry changed original failed receipt bytes or identity", err)
	}
	attachmentLinks(t, parent.Plan.Path, m)
	attachmentLinks(t, root, m)
	if !reflect.DeepEqual(beforeCheckout, registryCheckout(t, root, parent.Plan.Path)) {
		t.Fatal("attachment retry changed Git checkout facts")
	}
	afterHistory, err := m.History()
	if err != nil || !reflect.DeepEqual(history, afterHistory) {
		t.Fatal("retry created a private snapshot", err)
	}
	checkpointUnchanged(t, m.Root(), beforePrivate)
	wire, err := json.Marshal(got)
	if err != nil || bytes.Contains(wire, []byte(attachmentFixtureValue)) {
		t.Fatal("retry exposed private fixture values", err)
	}
	if _, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptB); err != ErrOperationConflict {
		t.Fatal("successful attachment admitted a fresh attempt", err)
	}
}

func TestAttachmentRetryExecutionSafeFailureThenSuccessRetainsEveryAttempt(t *testing.T) {
	_, _, l, parent := retryExecutionParent(t)
	a := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	s, validations, attachments := retryExecutionFake(t, parent, store.AttachmentResult{Outcome: "failed", ReleaseHealthy: true}, errors.New("owned safe rejection"))
	failed, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), a, attachmentRetryHooks{newSession: func(context.Context) attachmentRetrySession { return s }})
	if err != nil || failed.Historical || *validations != 2 || *attachments != 1 || s.closed != 1 {
		t.Fatal("safe attachment failure did not finalize and close", err)
	}
	r := retryExecutionRetained(t, l, failed)
	if r.Status != "complete" || r.PendingPhase != "" || r.Phases.Attachment.State != "failed" || r.AttachmentEffects == nil || r.AttachmentEffects.Changed || !r.AttachmentEffects.ReleaseHealthy || failed.ObservedEffects == nil || !reflect.DeepEqual(failed.ObservedEffects, r.AttachmentEffects) {
		t.Fatal("safe failure lost its no-effect evidence")
	}
	b := retryExecutionReview(t, l, parent, retryExecutionAttemptB)
	success, err := l.applyAttachmentRetry(fixtureContext(t), b)
	if err != nil || success.Historical || retryExecutionRetained(t, l, success).Phases.Attachment.State != "succeeded" {
		t.Fatal("fresh review after a safe failure could not succeed", err)
	}
	// Git, defaults, capacity, config and the current target must not be consulted
	// for either the newest attempt or an older retained failed attempt.
	if err := os.Remove(filepath.Join(parent.Plan.Path, ".git")); err != nil {
		t.Fatal(err)
	}
	l.limits = ledgerLimits{}
	t.Setenv("PATH", "")
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "changed-default"))
	before := fixtureFiles(t, l.owner.ns.Root)
	for _, pair := range []struct {
		review attachmentRetryReview
		first  attachmentRetryResult
	}{{a, failed}, {b, success}} {
		review, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, pair.review.Plan.OperationID)
		if err != nil || !reflect.DeepEqual(review, pair.review) {
			t.Fatal("retained review consulted current Git", err)
		}
		got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), pair.review, attachmentRetryHooks{newSession: retryExecutionNoSession(t)})
		if err != nil || !got.Historical || got.ObservedEffects != nil || !reflect.DeepEqual(got.Receipt, pair.first.Receipt) {
			t.Fatal("retained attempt replay was replaced by latest result", err)
		}
	}
	if _, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptC); err != ErrOperationConflict {
		t.Fatal("any previous success must block new attempts before Git", err)
	}
	changed := a
	p, err := decodeAttachmentRetryParams(changed.Intent)
	if err != nil {
		t.Fatal(err)
	}
	p.ExpectedParentRevision++
	changed.Intent.Params, err = marshalState(p)
	if err != nil {
		t.Fatal(err)
	}
	changed.Intent, changed.Plan.OriginalIntentDigest, err = canonicalIntent(changed.Intent)
	if err != nil {
		t.Fatal(err)
	}
	changed.Plan.Digest, err = planDigest(changed.Plan)
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), changed, attachmentRetryHooks{newSession: retryExecutionNoSession(t)})
	if err != ErrOperationConflict || !reflect.DeepEqual(got, attachmentRetryResult{}) {
		t.Fatal("same attempt UUID accepted changed fingerprint", err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

func TestAttachmentRetryExecutionPreparedCancellationNeverResumes(t *testing.T) {
	_, _, l, parent := retryExecutionParent(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	s, validations, attachments := retryExecutionFake(t, parent, store.AttachmentResult{Outcome: "succeeded", ReleaseHealthy: true}, nil)
	ctx, cancel := context.WithCancel(fixtureContext(t))
	defer cancel()
	got, err := l.applyAttachmentRetryWithHooks(ctx, review, attachmentRetryHooks{
		newSession:    func(context.Context) attachmentRetrySession { return s },
		afterPrepared: cancel,
	})
	if err != ErrStateBlocked || got.Historical || got.ObservedEffects != nil || *validations != 1 || *attachments != 0 || s.closed != 1 {
		t.Fatal("interrupted preparation reached attachment or lost session cleanup", err)
	}
	r := retryExecutionRetained(t, l, got)
	if r.Status != "prepared" || r.PendingPhase != "" || r.Phases.Attachment.State != "not_attempted" || r.AttachmentEffects != nil {
		t.Fatal("prepared interruption fabricated pending/effect evidence")
	}
	replayed, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: retryExecutionNoSession(t)})
	if err != nil || !replayed.Historical || !reflect.DeepEqual(replayed.Receipt, got.Receipt) || replayed.ObservedEffects != nil {
		t.Fatal("prepared replay resumed work", err)
	}
	if _, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptB); err != ErrOperationBusy {
		t.Fatal("prepared attempt did not fence another UUID", err)
	}
}

func TestAttachmentRetryExecutionUncertainEffectsFenceFreshAttempts(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  store.AttachmentResult
		err  error
	}{
		{"unknown", store.AttachmentResult{Outcome: "unknown", ReleaseHealthy: true}, nil},
		{"partial", store.AttachmentResult{Outcome: "failed", Changed: true, LinksCreated: 1, ReleaseHealthy: true}, errors.New("partial synthetic failure")},
		{"unhealthy-release", store.AttachmentResult{Outcome: "succeeded", Changed: true, LinksCreated: 2}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, l, parent := retryExecutionParent(t)
			review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
			s, validations, attachments := retryExecutionFake(t, parent, tc.out, tc.err)
			got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: func(context.Context) attachmentRetrySession { return s }})
			if err != nil || got.Historical || *validations != 2 || *attachments != 1 || s.closed != 1 {
				t.Fatal("uncertain result was not retained", err)
			}
			r := retryExecutionRetained(t, l, got)
			want := AttachmentEffects{Changed: tc.out.Changed, LinksCreated: tc.out.LinksCreated, ReleaseHealthy: tc.out.ReleaseHealthy}
			if r.Status != "uncertain" || r.PendingPhase != "attachment" || r.Phases.Attachment.State != "unknown" || r.AttachmentEffects == nil || *r.AttachmentEffects != want || got.ObservedEffects == nil || *got.ObservedEffects != want {
				t.Fatal("uncertain attachment lost independent observed effects")
			}
			if _, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptB); err != ErrOperationBusy {
				t.Fatal("uncertain attempt allowed fresh attachment", err)
			}
			replayed, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: retryExecutionNoSession(t)})
			if err != nil || !replayed.Historical || !reflect.DeepEqual(replayed.Receipt, got.Receipt) || replayed.ObservedEffects != nil {
				t.Fatal("uncertain replay retried attachment", err)
			}
		})
	}
}

func TestAttachmentRetryExecutionOriginalConsentAndSingleParentDeadline(t *testing.T) {
	_, _, l, parent := retryExecutionParent(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	s, validations, attachments := retryExecutionFake(t, parent, store.AttachmentResult{Outcome: "already_attached", ReleaseHealthy: true}, nil)
	var sessionContext context.Context
	checkDeadline := func() {
		t.Helper()
		got, ok := sessionContext.Deadline()
		if !ok || !got.Equal(deadline) {
			t.Fatal("retry renewed or removed the parent context deadline")
		}
	}
	got, err := l.applyAttachmentRetryWithHooks(ctx, review, attachmentRetryHooks{
		newSession:    func(c context.Context) attachmentRetrySession { sessionContext = c; checkDeadline(); return s },
		afterPrepared: checkDeadline,
		beforeAttach:  checkDeadline,
		afterAttach:   checkDeadline,
	})
	if err != nil || *validations != 2 || *attachments != 1 || s.closed != 1 || retryExecutionRetained(t, l, got).Phases.Attachment.State != "already_attached" {
		t.Fatal("narrow retained-consent session failed", err)
	}
	if sessionContext.Err() != context.Canceled {
		t.Fatal("retry leaked its bounded session context")
	}
}

func TestAttachmentRetryExecutionChangedConfigRejectsBeforeAllocation(t *testing.T) {
	root, e, l, parent := retryExecutionParent(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	attachmentDrift(t, e, m, "config-bytes")
	before := fixtureFiles(t, m.Root())
	beforeLedger := fixtureFiles(t, l.owner.ns.Root)
	var session *retryExecutionSession
	got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: func(ctx context.Context) attachmentRetrySession {
		real := store.NewAttachmentSession(ctx)
		t.Cleanup(real.Close)
		session = &retryExecutionSession{
			validate: func(path, root string, c store.AttachmentConsent) error {
				if c != *parent.AttachmentConsent {
					t.Fatal("changed config was recaptured")
				}
				return real.Validate(path, root, c)
			},
			attach: func(string, string, store.AttachmentConsent) (store.AttachmentResult, error) {
				t.Fatal("changed consent reached Attach")
				return store.AttachmentResult{}, nil
			},
			onClose: real.Close,
		}
		return session
	}})
	if err != ErrPlanChanged || !reflect.DeepEqual(got, attachmentRetryResult{}) || session == nil || session.closed != 1 {
		t.Fatal("changed retained consent allocated an attempt", err)
	}
	checkpointUnchanged(t, m.Root(), before)
	checkpointUnchanged(t, l.owner.ns.Root, beforeLedger)
	createAbsent(t, retryExecutionReceiptPath(l, retryExecutionAttemptA))
}

func TestAttachmentRetryExecutionSessionBudgetIsAtMost120Seconds(t *testing.T) {
	_, _, l, parent := retryExecutionParent(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	s, _, attachments := retryExecutionFake(t, parent, store.AttachmentResult{}, nil)
	s.validate = func(string, string, store.AttachmentConsent) error { return store.ErrAttachmentBlocked }
	var sessionContext context.Context
	start := time.Now()
	got, err := l.applyAttachmentRetryWithHooks(context.Background(), review, attachmentRetryHooks{newSession: func(ctx context.Context) attachmentRetrySession {
		sessionContext = ctx
		deadline, ok := ctx.Deadline()
		if !ok || deadline.After(time.Now().Add(120*time.Second)) || !deadline.After(start) {
			t.Fatal("retry did not establish one bounded 120-second budget")
		}
		return s
	}})
	if err != ErrAttachmentUnavailable || !reflect.DeepEqual(got, attachmentRetryResult{}) || *attachments != 0 || s.closed != 1 || sessionContext == nil || sessionContext.Err() != context.Canceled {
		t.Fatal("pre-allocation session rejection leaked context or execution", err)
	}
}

func TestAttachmentRetryExecutionCurrentManagedMarkersCannotAuthorizeRetry(t *testing.T) {
	for _, name := range []string{".ygg-post-checkout.json", "post-checkout.ygg-original"} {
		t.Run(name, func(t *testing.T) {
			_, _, l, parent := retryExecutionParent(t)
			review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
			hooks := filepath.Join(l.owner.repo.CommonDir, "hooks")
			if err := os.MkdirAll(hooks, 0700); err != nil {
				t.Fatal(err)
			}
			createWrite(t, filepath.Join(hooks, name), "{}\n", 0600)
			before := fixtureFiles(t, l.owner.ns.Root)
			beforeTarget := fixtureFiles(t, parent.Plan.Path)
			s, _, attachments := retryExecutionFake(t, parent, store.AttachmentResult{}, nil)
			got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: func(ctx context.Context) attachmentRetrySession {
				real := store.NewAttachmentSession(ctx)
				t.Cleanup(real.Close)
				s.validate, s.onClose = real.Validate, real.Close
				return s
			}})
			if err != ErrAttachmentUnavailable || !reflect.DeepEqual(got, attachmentRetryResult{}) || *attachments != 0 || s.closed != 1 {
				t.Fatal("current managed marker bypassed ordinary retained-consent validation", err)
			}
			checkpointUnchanged(t, l.owner.ns.Root, before)
			checkpointUnchanged(t, parent.Plan.Path, beforeTarget)
			createAbsent(t, retryExecutionReceiptPath(l, retryExecutionAttemptA))
		})
	}
}

func TestAttachmentRetryExecutionRetirementBlocksFreshButNotRetainedReplay(t *testing.T) {
	_, _, l, parent := retryExecutionParent(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	s, _, _ := retryExecutionFake(t, parent, store.AttachmentResult{Outcome: "failed", ReleaseHealthy: true}, store.ErrAttachmentBlocked)
	first, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: func(context.Context) attachmentRetrySession { return s }})
	if err != nil || retryExecutionRetained(t, l, first).Phases.Attachment.State != "failed" {
		t.Fatal("could not retain safe failure before retirement", err)
	}
	if err := l.owner.withOwner(func() error {
		reg, file, _, _, err := readRegistryScope(l.owner.ns)
		if err != nil {
			return err
		}
		found := false
		for i := range reg.Entries {
			if reg.Entries[i].ID == parent.CheckoutID {
				reg.Entries[i].Retired, found = true, true
			}
		}
		if !found {
			return ErrOperationNotFound
		}
		reg.Revision++
		return NewRegistry(l.owner).save(reg, &file)
	}); err != nil {
		t.Fatal("retire fixture registration", err)
	}
	before := fixtureFiles(t, l.owner.ns.Root)
	if _, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptB); err != ErrPlanChanged {
		t.Fatal("retired checkout admitted fresh review", err)
	}
	retained, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptA)
	if err != nil || !reflect.DeepEqual(retained, review) {
		t.Fatal("retirement invalidated historical review", err)
	}
	got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), retained, attachmentRetryHooks{newSession: retryExecutionNoSession(t)})
	if err != nil || !got.Historical || !reflect.DeepEqual(got.Receipt, first.Receipt) || got.ObservedEffects != nil {
		t.Fatal("retired checkout resumed or discarded retained attempt", err)
	}
	checkpointUnchanged(t, l.owner.ns.Root, before)
}

// These callbacks run under owner.mu. Raw replacement is intentional: calling
// an owner-locking reconciliation API here would deadlock instead of testing CAS.
func TestAttachmentRetryExecutionScopeReplacementFencesEveryTransition(t *testing.T) {
	for _, stage := range []string{"prepared", "before-attach", "after-attach"} {
		for _, subject := range []string{"parent", "registry", "unrelated", "attempt"} {
			t.Run(stage+"/"+subject, func(t *testing.T) {
				root, e, l, parent := retryExecutionParent(t)
				if subject == "unrelated" {
					intent, plan := arc47Plan(t, root, e, arc47OtherOperation)
					arc47Prepare(t, l, intent, plan)
				}
				review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
				s, _, attachments := retryExecutionFake(t, parent, store.AttachmentResult{Outcome: "succeeded", Changed: true, LinksCreated: 2, ReleaseHealthy: true}, nil)
				replace := func() {
					path := retryExecutionReceiptPath(l, parent.OperationID)
					switch subject {
					case "registry":
						path = filepath.Join(l.owner.ns.Root, "operations", "checkouts.json")
					case "unrelated":
						path = retryExecutionReceiptPath(l, arc47OtherOperation)
					case "attempt":
						path = retryExecutionReceiptPath(l, retryExecutionAttemptA)
					}
					data := attachmentRead(t, path)
					// Retain the old inode so identical-byte replacement cannot be
					// mistaken for a same-object update through inode reuse.
					retained := filepath.Join(filepath.Dir(e.StateRoot), "retry-retained-"+subject)
					if err := os.Rename(path, retained); err != nil {
						t.Fatal(err)
					}
					createWrite(t, path, string(data), 0600)
				}
				hooks := attachmentRetryHooks{newSession: func(context.Context) attachmentRetrySession { return s }}
				switch stage {
				case "prepared":
					hooks.afterPrepared = replace
				case "before-attach":
					hooks.beforeAttach = replace
				case "after-attach":
					hooks.afterAttach = replace
				}
				got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, hooks)
				wantStatus, wantAttachments := "applying", 0
				if stage == "prepared" {
					wantStatus = "prepared"
				}
				if stage == "after-attach" {
					wantAttachments = 1
				}
				if err != ErrStateBlocked || got.Historical || got.Receipt == nil || got.Receipt.Status != wantStatus || got.Receipt.AttachmentEffects != nil || *attachments != wantAttachments || s.closed != 1 || !l.owner.poisoned {
					t.Fatal("scope replacement was adopted as a fresh execution baseline", err)
				}
				if stage == "after-attach" {
					if got.ObservedEffects == nil || !got.ObservedEffects.Changed || got.ObservedEffects.LinksCreated != 2 || !got.ObservedEffects.ReleaseHealthy {
						t.Fatal("ACK rejection erased observed attachment effects")
					}
				} else if got.ObservedEffects != nil {
					t.Fatal("pre-effect rejection fabricated observations")
				}
				retryExecutionRetained(t, l, got)
				if err := l.owner.Close(); err != ErrStateBlocked {
					t.Fatal("poisoned retry released ownership", err)
				}
				if next, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
					if next != nil {
						_ = next.Close()
					}
					t.Fatal("scope replacement released retained lifecycle fence", err)
				}
			})
		}
	}
}

func TestAttachmentRetryExecutionACKDirectorySyncFailureKeepsPendingResult(t *testing.T) {
	root, e, l, parent := retryExecutionParent(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	s, _, attachments := retryExecutionFake(t, parent, store.AttachmentResult{Outcome: "succeeded", Changed: true, LinksCreated: 2, ReleaseHealthy: true}, nil)
	failure := errors.New("owned retry ACK directory-sync failure")
	calls := 0
	var pending Receipt
	got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{
		newSession: func(context.Context) attachmentRetrySession { return s },
		afterAttach: func() {
			pending = arc47Read(t, l.owner, retryExecutionAttemptA)
			l.owner.hooks.dirSync = func(string) error { calls++; return failure }
		},
	})
	if err != ErrStateBlocked || calls != 1 || *attachments != 1 || s.closed != 1 || got.Historical || !reflect.DeepEqual(got.Receipt, &pending) || got.ObservedEffects == nil || !got.ObservedEffects.Changed || got.ObservedEffects.LinksCreated != 2 || !got.ObservedEffects.ReleaseHealthy || !l.owner.poisoned {
		t.Fatal("failed ACK fabricated durable success or erased observations", err)
	}
	if got.Receipt.Status != "applying" || got.Receipt.PendingPhase != "attachment" || got.Receipt.AttachmentEffects != nil {
		t.Fatal("result advanced beyond last confirmed pending publication")
	}
	// Rename may already have happened; do not equate visible final bytes with a
	// confirmed durable ACK, or demand rollback after a directory-sync failure.
	if next, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
		if next != nil {
			_ = next.Close()
		}
		t.Fatal("uncertain ACK released lifecycle ownership", err)
	}
}

func TestAttachmentRetryExecutionTargetDriftAndManagedFenceRejectBeforeAllocation(t *testing.T) {
	for _, kind := range []string{"branch", "head", "checkout-ref", "managed-fence"} {
		t.Run(kind, func(t *testing.T) {
			_, _, l, parent := retryExecutionParent(t)
			review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
			switch kind {
			case "branch":
				fixtureGit(t, parent.Plan.Path, "-c", "core.hooksPath="+os.DevNull, "checkout", "-b", "retry-drift")
			case "head":
				fixtureGit(t, parent.Plan.Path, "-c", "core.hooksPath="+os.DevNull, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "owned retry drift")
			case "checkout-ref":
				if err := os.Rename(parent.Plan.Path, parent.Plan.Path+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent.Plan.Path, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(parent.Plan.Path, "user-file"), "DUMMY_REPLACEMENT", 0600)
			case "managed-fence":
				createWrite(t, filepath.Join(l.owner.repo.CommonDir, managedHookLockName), "owned-managed-marker", 0600)
			}
			before := fixtureFiles(t, l.owner.ns.Root)
			beforeTarget := fixtureFiles(t, parent.Plan.Path)
			got, err := l.applyAttachmentRetryWithHooks(fixtureContext(t), review, attachmentRetryHooks{newSession: retryExecutionNoSession(t)})
			if err == nil || !reflect.DeepEqual(got, attachmentRetryResult{}) {
				t.Fatal("current target drift admitted attachment", err)
			}
			if _, err := l.reviewAttachmentRetry(fixtureContext(t), parent.OperationID, retryExecutionAttemptB); err == nil {
				t.Fatal("fresh review blessed current target drift")
			}
			checkpointUnchanged(t, l.owner.ns.Root, before)
			checkpointUnchanged(t, parent.Plan.Path, beforeTarget)
			createAbsent(t, retryExecutionReceiptPath(l, retryExecutionAttemptA))
		})
	}
}

func TestAttachmentRetryExecutionOwnerMutexSerializesPostAttachACK(t *testing.T) {
	_, _, l, parent := retryParentFixture(t)
	review := retryExecutionReview(t, l, parent, retryExecutionAttemptA)
	parentFile, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(fixtureContext(t), 20*time.Second)
	started, done := make(chan struct{}), make(chan struct{})
	var observed Receipt
	var observerErr error
	var pendingRevision uint64
	launched, joined := false, false
	join := func() bool {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
			joined = true
			return true
		case <-timer.C:
			t.Error("competing owner reader did not finish after retry returned")
			return false
		}
	}
	// Registered after the fixture's cleanup, so even an early failure joins the
	// reader before ownership and temporary directories are torn down.
	t.Cleanup(func() {
		cancel()
		if launched && !joined {
			join()
		}
	})
	got, applyErr := l.applyAttachmentRetryWithHooks(ctx, review, attachmentRetryHooks{
		newSession: func(ctx context.Context) attachmentRetrySession { return store.NewAttachmentSession(ctx) },
		afterAttach: func() {
			if l.owner.mu.TryLock() {
				l.owner.mu.Unlock()
				t.Error("retry released owner mutex before its post-attachment ACK")
			}
			pending, _, err := l.load(review.Plan.OperationID)
			if err != nil {
				t.Error("read pending retry under owner mutex", err)
			} else {
				pendingRevision = pending.Revision
				if pending.Status != "applying" || pending.PendingPhase != "attachment" {
					t.Error("afterAttach did not precede the final ACK")
				}
			}
			launched = true
			go func() {
				defer close(done)
				close(started)
				observerErr = l.owner.withOwner(func() error {
					var err error
					observed, _, err = l.load(review.Plan.OperationID)
					return err
				})
			}()
			// Only wait for launch, never for the owner-locking call to finish
			// while this callback still holds that same mutex.
			select {
			case <-started:
			case <-ctx.Done():
				t.Error("competing owner reader did not start", ctx.Err())
				return
			}
			select {
			case <-done:
				t.Error("competing owner reader completed inside the held-owner callback")
			default:
			}
		},
	})
	if launched && !join() {
		return
	}
	if applyErr != nil || !launched || got.Historical || got.Receipt == nil {
		t.Fatal("real retry did not complete its serialized attachment ACK", applyErr)
	}
	final := retryExecutionRetained(t, l, got)
	if observerErr != nil || observed.Status != "complete" || observed.PendingPhase != "" || observed.Phases.Attachment.State != "succeeded" || pendingRevision == 0 || observed.Revision != pendingRevision+1 || observed.Revision != final.Revision || !reflect.DeepEqual(observed, final) {
		t.Fatal("competing owner reader entered before the confirmed final ACK", observerErr)
	}
	afterParent, err := readNamespaceReceipt(l.owner.ns, parent.OperationID)
	if err != nil || !sameStateFile(parentFile, afterParent) || !bytes.Equal(parentFile.Data, afterParent.Data) {
		t.Fatal("serialized retry changed original failed parent bytes or identity", err)
	}
}

func TestAttachmentRetryExecutionPublicCapabilitiesUseReviewedAction(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	r := e.Handle(fixtureContext(t), checkpointRequest(t, root, "capabilities", struct{}{}))
	if r.Error != nil || r.Capabilities == nil || !reflect.DeepEqual(r.Capabilities.ApplyActions, []string{"create", "remove", "operation.retry", "operation.reconcile"}) || r.Capabilities.PresentationAdapters == nil || len(r.Capabilities.PresentationAdapters) != 0 {
		t.Fatal("reviewed public actions or default adapter capabilities differ")
	}
	wire, err := json.Marshal(r.Capabilities)
	if err != nil || !strings.Contains(string(wire), `"operation.retry"`) || strings.Contains(string(wire), attachmentRetryAction) {
		t.Fatal("internal retry leaked through public capabilities", err)
	}
}
