package gitui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/store"
	"yggdrasil/internal/worktree"
)

const inspectionID = "11111111-1111-4111-8111-111111111111"
const inspectionEpoch = "22222222-2222-4222-8222-222222222222"
const inspectionChild = "33333333-3333-4333-8333-333333333333"

func inspectionFake(t *testing.T, inspect handlerFunc) (*Backend, worktreebackend.Source) {
	t.Helper()
	s := worktreebackend.Source{SourceDir: "/repo", CommonDir: "/repo/.git", RepoID: "repo", Reference: "ref-repo"}
	seen := map[string]bool{}
	var budget context.Context
	b := NewBackend(handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		if req.Apply || req.OperationID != "" || req.AttemptID != "" || req.Plan != nil || req.Expected != nil || seen[req.RequestID] {
			t.Fatal("mutation authority or reused request identity", req)
		}
		seen[req.RequestID] = true
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > readBudget {
			t.Fatal("unbounded inspection")
		}
		if budget == nil {
			budget = ctx
		} else if budget != ctx {
			t.Fatal("budget restarted")
		}
		switch req.Action {
		case "capabilities":
			return (worktree.Engine{}).Handle(ctx, req)
		case "list":
			return fakePage(req, []worktree.Checkout{fakeCheckout("/repo")}, 1, "")
		case "operation.inspect":
			var p worktree.InspectParams
			if json.Unmarshal(req.Params, &p) != nil || p.OperationID != inspectionID || req.SourceDir != s.SourceDir {
				t.Fatal("wrong inspection intent", req)
			}
			return inspect(ctx, req)
		default:
			t.Fatal("unexpected request", req.Action)
		}
		return worktree.Response{}
	}), normalSource)
	return b, s
}

func inspectionReply(req worktree.Request) worktree.Response {
	r := response(req)
	r.Repository = &worktree.Repository{ID: "repo", SourceDir: "/repo", CommonDir: "/repo/.git"}
	r.Historical = true
	hash := strings.Repeat("a", 64)
	r.Receipt = &worktree.Receipt{Version: 1, NamespaceID: inspectionEpoch, RepoID: "repo", OperationID: inspectionID,
		Intent:       worktree.OriginalIntent{Action: "create", SourceDir: "/historic-source", DataRoot: "/private", StateRoot: "/state", Params: json.RawMessage(`{"branch_mode":"new","branch":"topic"}`)},
		IntentDigest: hash, Plan: worktree.Plan{Version: 1, Action: "create", OperationID: inspectionID, RepoID: "repo", SourceDir: "/historic-source", Path: "/gone-target", ParentPath: "/", ParentIdentity: "historic-parent", BranchMode: "new", Branch: "topic", BaseCommit: strings.Repeat("b", 40), OriginalIntentDigest: hash, Digest: hash, InventoryRevision: hash},
		Revision: 1, Status: "prepared", OwnerEpoch: inspectionEpoch,
		Phases: worktree.Phases{Git: worktree.Phase{State: "not_attempted"}, Attachment: worktree.Phase{State: "not_attempted"}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}}
	r.NextActions = []worktree.NextAction{{Action: "operation.inspect", OperationID: inspectionID}}
	return r
}

func inspectionRejected(t *testing.T, got worktreebackend.Inspection, err error) {
	t.Helper()
	if err == nil || !reflect.DeepEqual(got, worktreebackend.Inspection{}) || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("unsafe inspection publish: %+v %v", got, err)
	}
}

func TestInspectionExactIdentityBeforeHandler(t *testing.T) {
	b := NewBackend(handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Fatal("invalid identity dispatched")
		return worktree.Response{}
	}), normalSource)
	s := worktreebackend.Source{SourceDir: "/repo", RepoID: "repo", CommonDir: "/repo/.git", Reference: "ref-repo"}
	for _, id := range []string{"", " " + inspectionID, inspectionID + "\n", strings.ToUpper("abcdefab-1111-4111-8111-111111111111"), "session-" + inspectionID, "11111111-1111-0111-8111-111111111111", "11111111-1111-4111-7111-111111111111", inspectionID + "/x"} {
		got, err := b.InspectOperation(context.Background(), s, id)
		inspectionRejected(t, got, err)
	}
}

func TestInspectionHistoricalStatesAndNoAdmission(t *testing.T) {
	for _, state := range []string{"prepared", "applying", "uncertain", "complete", "failed"} {
		t.Run(state, func(t *testing.T) {
			var native worktree.Response
			b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
				r := inspectionReply(req)
				r.Receipt.Status = state
				if state == "applying" || state == "uncertain" {
					r.Receipt.PendingPhase, r.Receipt.WorkerEpoch, r.Receipt.Phases.Git.State = "git", inspectionEpoch, "unknown"
				}
				if state == "complete" {
					r.Receipt.WorkerEpoch, r.Receipt.Phases.Git.State, r.Receipt.Phases.Attachment.State = inspectionEpoch, "succeeded", "unconfigured"
				}
				if state == "failed" {
					r.Receipt.Status, r.Receipt.WorkerEpoch, r.Receipt.Phases.Git.State, r.Receipt.ErrorCode = "complete", inspectionEpoch, "failed", "git_failed"
				}
				native = r
				return r
			})
			b.outcomes = make([]worktreebackend.Outcome, worktreebackend.MaxSessionOutcomes)
			got, err := b.InspectOperation(context.Background(), s, inspectionID)
			if err != nil || got.Disposition != "succeeded" || !got.Historical || got.Source != s || got.Receipt == nil || got.Receipt.SourceDir != "/historic-source" || got.Receipt.Summary.Status != native.Receipt.Status || got.Receipt.Summary.Path != "/gone-target" {
				t.Fatal(got, err)
			}
			if b.generation != 0 || len(b.Outcomes()) != worktreebackend.MaxSessionOutcomes || b.applying {
				t.Fatal("inspection admitted")
			}
			native.Receipt.Plan.Path = "/changed"
			if got.Receipt.Summary.Path != "/gone-target" {
				t.Fatal("projection aliases receipt")
			}
		})
	}
}

func TestInspectionMalformedReplies(t *testing.T) {
	cases := map[string]func(*worktree.Response){
		"correlation":      func(r *worktree.Response) { r.RequestID = "wrong" },
		"version":          func(r *worktree.Response) { r.Version++ },
		"contract":         func(r *worktree.Response) { r.Contract = "future" },
		"top identity":     func(r *worktree.Response) { id := inspectionID; r.OperationID = &id },
		"attempt":          func(r *worktree.Response) { id := inspectionID; r.AttemptID = &id },
		"epoch":            func(r *worktree.Response) { id := inspectionEpoch; r.OwnerEpoch = &id },
		"plan":             func(r *worktree.Response) { r.Plan = &r.Receipt.Plan },
		"phases":           func(r *worktree.Response) { r.Phases = &r.Receipt.Phases },
		"recovery":         func(r *worktree.Response) { r.RecoveryOriginReceipt = r.Receipt },
		"presentation":     func(r *worktree.Response) { r.PresentationReceipt = r.Receipt },
		"checkout":         func(r *worktree.Response) { r.Checkout = &worktree.Checkout{} },
		"page":             func(r *worktree.Response) { r.Page = &worktree.Page{} },
		"capabilities":     func(r *worktree.Response) { r.Capabilities = &worktree.Capabilities{} },
		"missing receipt":  func(r *worktree.Response) { r.Receipt = nil },
		"not historical":   func(r *worktree.Response) { r.Historical = false },
		"lookup source":    func(r *worktree.Response) { r.Repository.SourceDir = "/other" },
		"common":           func(r *worktree.Response) { r.Repository.CommonDir = "/other" },
		"repo":             func(r *worktree.Response) { r.Repository.ID = "other" },
		"no repository":    func(r *worktree.Response) { r.Repository = nil },
		"receipt identity": func(r *worktree.Response) { r.Receipt.OperationID = inspectionChild },
		"receipt repo":     func(r *worktree.Response) { r.Receipt.RepoID = "other" },
		"namespace":        func(r *worktree.Response) { r.Receipt.NamespaceID = "namespace" },
		"receipt version":  func(r *worktree.Response) { r.Receipt.Version++ },
		"plan version":     func(r *worktree.Response) { r.Receipt.Plan.Version++ },
		"plan source":      func(r *worktree.Response) { r.Receipt.Plan.SourceDir = "/other" },
		"plan action":      func(r *worktree.Response) { r.Receipt.Plan.Action = "remove" },
		"plan intent":      func(r *worktree.Response) { r.Receipt.Plan.OriginalIntentDigest = strings.Repeat("b", 64) },
		"missing base":     func(r *worktree.Response) { r.Receipt.Plan.BaseCommit = "" },
		"invalid base":     func(r *worktree.Response) { r.Receipt.Plan.BaseCommit = strings.Repeat("z", 40) },
		"missing parent":   func(r *worktree.Response) { r.Receipt.Plan.ParentIdentity = "" },
		"plan evidence":    func(r *worktree.Response) { r.Receipt.Plan.Evidence = json.RawMessage(`{}`) },
		"revision":         func(r *worktree.Response) { r.Receipt.Revision = 0 },
		"status":           func(r *worktree.Response) { r.Receipt.Status = "future" },
		"pending":          func(r *worktree.Response) { r.Receipt.PendingPhase = "git" },
		"order":            func(r *worktree.Response) { r.Receipt.Phases.Attachment.State = "succeeded" },
		"setup":            func(r *worktree.Response) { r.Receipt.Phases.Setup.State = "succeeded" },
		"future phase":     func(r *worktree.Response) { r.Receipt.Phases.Git.State = "future" },
		"unknown action":   func(r *worktree.Response) { r.Receipt.Intent.Action = "future"; r.Receipt.Plan.Action = "future" },
		"unknown params": func(r *worktree.Response) {
			r.Receipt.Intent.Params = json.RawMessage(`{"branch_mode":"new","branch":"topic","future":true}`)
		},
		"next count":    func(r *worktree.Response) { r.NextActions = append(r.NextActions, r.NextActions[0]) },
		"next ID":       func(r *worktree.Response) { r.NextActions[0].OperationID = inspectionChild },
		"next mutation": func(r *worktree.Response) { r.NextActions[0].Action = "operation.retry" },
		"error":         func(r *worktree.Response) { r.Error = &worktree.Error{Code: "blocked", Message: "PRIVATE"} },
		"refusal with history": func(r *worktree.Response) {
			r.Disposition = "refused"
			r.Error = &worktree.Error{Code: "blocked", Message: "PRIVATE"}
		},
		"oversize": func(r *worktree.Response) {
			r.Receipt.Plan.Warnings = []string{strings.Repeat("PRIVATE", worktree.MaxResponseBytes)}
		},
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
				r := inspectionReply(req)
				corrupt(&r)
				return r
			})
			got, err := b.InspectOperation(context.Background(), s, inspectionID)
			inspectionRejected(t, got, err)
			if len(b.Outcomes()) != 0 || b.generation != 0 {
				t.Fatal("malformed read admitted")
			}
		})
	}
}

func TestInspectionRefusalsSafeMessages(t *testing.T) {
	for _, code := range []string{"operation_not_found", "operation_busy", "state_blocked", "future_native_code"} {
		b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
			r := response(req)
			r.Disposition = "refused"
			r.Error = &worktree.Error{Code: code, Message: "PRIVATE raw receipt and roots"}
			return r
		})
		got, err := b.InspectOperation(context.Background(), s, inspectionID)
		if err != nil || got.Disposition != "refused" || got.Source != s || got.OperationID != inspectionID || got.Historical || got.Receipt != nil || got.PresentationReceipt != nil || got.Error == nil || got.Error.Code != code || strings.Contains(got.Error.Message, "PRIVATE") {
			t.Fatal(got, err)
		}
	}
	for _, code := range []string{"", "BAD", "bad code", strings.Repeat("a", 65)} {
		b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
			r := response(req)
			r.Disposition = "refused"
			r.Error = &worktree.Error{Code: code, Message: "PRIVATE"}
			return r
		})
		got, err := b.InspectOperation(context.Background(), s, inspectionID)
		inspectionRejected(t, got, err)
	}
}

func TestInspectionCanceledPanickedAndUnsupported(t *testing.T) {
	for _, mode := range []string{"cancel before", "cancel during", "panic", "nil", "unsupported", "stale source", "busy", "source normalization"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
				if mode == "panic" {
					panic("PRIVATE")
				}
				if mode == "cancel during" {
					cancel()
				}
				return inspectionReply(req)
			})
			switch mode {
			case "cancel before":
				cancel()
			case "nil":
				b.engine = nil
			case "unsupported":
				b.engine = handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
					r := response(req)
					r.Capabilities = &worktree.Capabilities{}
					return r
				})
			case "stale source":
				s.Reference = "stale"
			case "busy":
				b.applying = true
			case "source normalization":
				b.normalize = func(context.Context, string) (string, error) { return "/elsewhere", nil }
			}
			got, err := b.InspectOperation(ctx, s, inspectionID)
			inspectionRejected(t, got, err)
		})
	}
}

func TestInspectionReadSpanningFinishedApply(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	first, err := b.Apply(context.Background(), createReview(t, b, s, "inspection-first"))
	if err != nil {
		t.Fatal(err)
	}
	capability := createReview(t, b, s, "inspection-second")
	base := b.engine
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		if req.Action == "operation.inspect" {
			close(entered)
			<-release
		}
		return base.Handle(ctx, req)
	})
	var got worktreebackend.Inspection
	var readErr error
	go func() {
		defer close(done)
		got, readErr = b.InspectOperation(context.Background(), s, first.Operation.OperationID)
	}()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer func() { unblock(); <-done }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("inspection did not enter")
	}
	if _, err := b.Apply(context.Background(), capability); err != nil {
		t.Fatal(err)
	}
	// Join before reading the result; deferred cleanup also handles early failures.
	unblock()
	<-done
	inspectionRejected(t, got, readErr)
	if len(b.Outcomes()) != 2 || !capability.(*review).used {
		t.Fatal("read consumed or erased admission")
	}
}

func TestInspectionRealCreateRemoveAndOtherCheckoutReadOnly(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	created, err := b.Apply(context.Background(), createReview(t, b, s, "inspection-target"))
	if err != nil {
		t.Fatal(err)
	}
	inv, err := b.list(context.Background(), s.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	var target worktreebackend.Checkout
	for _, c := range inv.Checkouts {
		if c.Path == created.Receipt.Path {
			target = c
		}
	}
	other := worktreebackend.Source{SourceDir: target.Path, RepoID: s.RepoID, CommonDir: s.CommonDir, Reference: target.Reference}
	before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
	got, err := b.InspectOperation(context.Background(), other, created.Operation.OperationID)
	if err != nil || got.Receipt == nil || got.Receipt.SourceDir != s.SourceDir || got.Source != other {
		t.Fatal(got, err)
	}
	if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
		t.Fatal("inspection wrote metadata")
	}
	sel := worktreebackend.Selection{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, SourceReference: s.Reference, Checkout: target}
	p, err := b.PrepareRemove(context.Background(), sel, worktreebackend.RemoveOptions{Quiescent: true})
	if err != nil {
		t.Fatal(err)
	}
	removed, err := b.Apply(context.Background(), p.Review)
	if err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, target.Path)
	before = backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
	for _, id := range []string{created.Operation.OperationID, removed.Operation.OperationID} {
		got, err = b.InspectOperation(context.Background(), s, id)
		if err != nil || got.Disposition != "succeeded" || !got.Historical || got.Receipt == nil || got.Receipt.Summary.Status != "complete" {
			t.Fatal(got, err)
		}
	}
	if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) || len(b.Outcomes()) != 2 {
		t.Fatal("history read changed metadata/session")
	}
}

func TestInspectionAbsentUninitializedReadOnly(t *testing.T) {
	b, e, s := lifecycleFixture(t)
	before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
	got, err := b.InspectOperation(context.Background(), s, inspectionID)
	if err != nil || got.Error == nil || got.Error.Code != "operation_not_found" || got.Historical {
		t.Fatal(got, err)
	}
	assertAbsent(t, e.StateRoot, e.DataRoot)
	if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
		t.Fatal("absence inspection initialized state or pin")
	}
}

func TestInspectionNativeBusyWrongRootsCorruptAndFuture(t *testing.T) {
	for _, mode := range []string{"busy", "wrong data", "wrong state", "corrupt", "future"} {
		t.Run(mode, func(t *testing.T) {
			b, e, s := lifecycleFixture(t)
			out, err := b.Apply(context.Background(), createReview(t, b, s, "inspect-blocked"))
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "busy":
				owner, err := worktree.AcquireOwner(context.Background(), e, s.SourceDir, false)
				if err != nil {
					t.Fatal(err)
				}
				defer owner.Close()
			case "wrong data":
				e.DataRoot += "-wrong"
				b.engine = e
			case "wrong state":
				e.StateRoot += "-wrong"
				b.engine = e
			case "corrupt", "future":
				file := filepath.Join(e.StateRoot, s.RepoID, "operations", out.Operation.OperationID+".json")
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "corrupt" {
					data = []byte(`{"PRIVATE":`)
				} else {
					data = []byte(strings.Replace(string(data), `"version":1`, `"version":99`, 1))
				}
				if err := os.WriteFile(file, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			got, err := b.InspectOperation(context.Background(), s, out.Operation.OperationID)
			if mode == "wrong data" {
				// Ordinary native inspection reads the pinned state namespace;
				// unlike legacy joins it does not require the original DataRoot.
				if err != nil || got.Receipt == nil || !got.Historical {
					t.Fatal(got, err)
				}
				if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
					t.Fatal("read changed evidence")
				}
				return
			}
			if err == nil {
				if got.Error == nil || got.Disposition != "refused" || got.Receipt != nil {
					t.Fatal(got, err)
				}
			} else {
				inspectionRejected(t, got, err)
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("blocked read changed evidence")
			}
		})
	}
}

func TestInspectionRequestBoundsBeforeDispatch(t *testing.T) {
	b := NewBackend(handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Fatal("oversized request dispatched")
		return worktree.Response{}
	}), normalSource)
	req := worktree.Request{Version: 1, RequestID: "read", Action: "operation.inspect", SourceDir: "/repo", Params: json.RawMessage(`{"operation_id":"` + strings.Repeat("x", worktree.MaxRequestBytes) + `"}`)}
	if _, err := b.inspectionRequest(context.Background(), req); !errors.Is(err, errInspection) {
		t.Fatal(err)
	}
}

func TestInspectionRealPreparedFailedAndUnknown(t *testing.T) {
	for _, state := range []string{"prepared", "failed", "unknown"} {
		t.Run(state, func(t *testing.T) {
			b, e, s := lifecycleFixture(t)
			r := createReview(t, b, s, "inspect-durable").(*review)
			var evidence struct {
				InternalDigest string                `json:"internal_digest"`
				Create         worktree.CreateParams `json:"create"`
			}
			if err := json.Unmarshal(r.plan.Evidence, &evidence); err != nil {
				t.Fatal(err)
			}
			plan := r.plan
			plan.Evidence, plan.Digest = nil, evidence.InternalDigest
			params, err := json.Marshal(evidence.Create)
			if err != nil {
				t.Fatal(err)
			}
			intent := worktree.OriginalIntent{Action: "create", SourceDir: s.SourceDir, DataRoot: e.DataRoot, StateRoot: e.StateRoot, Params: params}
			owner, err := worktree.AcquireOwner(context.Background(), e, s.SourceDir, true)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			ledger := worktree.NewLedger(owner)
			prepared, err := ledger.Prepare(intent, plan)
			if err != nil {
				t.Fatal(err)
			}
			if state != "prepared" {
				ticket, _, err := ledger.BeginPhase(plan.OperationID, prepared.Receipt.Revision, "git")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ledger.FinishPhase(ticket, state); err != nil {
					t.Fatal(err)
				}
			}
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			got, err := b.InspectOperation(context.Background(), s, plan.OperationID)
			if err != nil || got.Disposition != "succeeded" || got.Receipt == nil || !got.Historical || got.Receipt.Summary.Phases.Git == "succeeded" {
				t.Fatal(got, err)
			}
			if state == "prepared" && got.Receipt.Summary.Status != "prepared" || state == "failed" && got.Receipt.Summary.Phases.Git != "failed" || state == "unknown" && got.Receipt.Summary.Phases.Git != "unknown" {
				t.Fatal(got)
			}
			if len(b.Outcomes()) != 0 || r.used || b.generation != 0 || !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("read consumed preview or changed durable state")
			}
		})
	}
}

func TestInspectionOriginalSourceGone(t *testing.T) {
	b, _, main := lifecycleFixture(t)
	inv, err := b.list(context.Background(), main.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	var source worktreebackend.Source
	for _, c := range inv.Checkouts {
		if c.Path != main.SourceDir {
			source = worktreebackend.Source{SourceDir: c.Path, CommonDir: main.CommonDir, RepoID: main.RepoID, Reference: c.Reference}
		}
	}
	if source.SourceDir == "" {
		t.Fatal("fixture missing linked source")
	}
	out, err := b.Apply(context.Background(), createReview(t, b, source, "inspect-old-source"))
	if err != nil {
		t.Fatal(err)
	}
	gitFixture(t, main.SourceDir, "worktree", "remove", source.SourceDir)
	assertAbsent(t, source.SourceDir)
	before := backendDetailsSnapshot(t, filepath.Dir(main.SourceDir))
	got, err := b.InspectOperation(context.Background(), main, out.Operation.OperationID)
	if err != nil || got.Receipt == nil || got.Receipt.SourceDir != source.SourceDir || got.Source != main {
		t.Fatal(got, err)
	}
	if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(main.SourceDir))) {
		t.Fatal("historic source read changed metadata")
	}
}

func inspectionLegacyReply(t *testing.T, req worktree.Request, family, state string, joined bool) worktree.Response {
	t.Helper()
	r := inspectionReply(req)
	parent := r.Receipt
	presentation := &worktree.PresentationParams{AdapterID: "retired", EndpointID: "endpoint", HostInstance: "instance", Mode: "create"}
	parent.RegistryID, parent.ProposedCheckoutID, parent.CheckoutID, parent.CheckoutRef = inspectionEpoch, inspectionChild, inspectionChild, "historic-ref"
	parent.Status, parent.WorkerEpoch, parent.Phases.Git.State, parent.Phases.Attachment.State = "complete", inspectionEpoch, "succeeded", "unconfigured"
	var err error
	if family == "registration" {
		parent.Intent.Action, parent.Plan.Action = "register_existing", "register_existing"
		parent.Plan.BranchMode, parent.Plan.CheckoutRef = "", parent.CheckoutRef
		parent.Intent.Params, err = json.Marshal(struct {
			Version            int                 `json:"version"`
			OriginalOpen       worktree.OpenParams `json:"original_open"`
			ProposedCheckoutID string              `json:"proposed_checkout_id"`
		}{1, worktree.OpenParams{Path: parent.Plan.Path, Presentation: presentation}, inspectionChild})
		parent.WorkerEpoch, parent.Phases.Git.State, parent.Phases.Attachment.State = "", "not_attempted", "not_attempted"
		if err := json.Unmarshal([]byte(`{"existing_registration":{"version":1}}`), parent); err != nil {
			t.Fatal(err)
		}
	} else {
		parent.Intent.Params, err = json.Marshal(worktree.CreateParams{BranchMode: "new", Branch: parent.Plan.Branch, Presentation: presentation})
		plan := parent.Plan
		r.Plan = &plan
	}
	if err != nil {
		t.Fatal(err)
	}
	id, epoch := parent.OperationID, parent.OwnerEpoch
	r.OperationID, r.OwnerEpoch = &id, &epoch
	composed := parent.Phases
	r.Phases = &composed
	r.Disposition, r.Error = "partial", &worktree.Error{Code: "presentation_not_attempted", Message: "PRIVATE"}
	if !joined {
		return r
	}
	child := *parent
	child.OperationID, child.Plan.OperationID = inspectionChild, inspectionChild
	child.Intent.Action, child.Plan.Action = "hosted_open", "hosted_open"
	child.RegistryID, child.ProposedCheckoutID, child.CheckoutID, child.CheckoutRef = "", "", "", ""
	child.ExistingRegistration = nil
	child.Plan.BranchMode, child.Plan.CheckoutRef = "", parent.CheckoutRef
	child.WorkerEpoch, child.PendingPhase, child.Status, child.ErrorCode = "", "", "prepared", ""
	child.Phases.Git.State, child.Phases.Attachment.State = "not_attempted", "not_attempted"
	h := inspectionHostParams{Version: 1, ParentOperationID: parent.OperationID, ParentIntentDigest: parent.IntentDigest, ParentPlanDigest: parent.Plan.Digest, ConsentDigest: strings.Repeat("a", 64), RegistryID: parent.RegistryID, CheckoutID: parent.CheckoutID, CheckoutRef: parent.CheckoutRef, Mode: "create", Destination: json.RawMessage(`{"adapter_id":"retired","endpoint_id":"endpoint","host_instance":"instance"}`)}
	if family == "registration" {
		child.OperationID = inspectionStageID("registration", parent.OperationID)
		child.Plan.OperationID = child.OperationID
		h.ParentKind, h.RegistrationOrigin = "register_existing", parent.OperationID
	} else {
		// Decode only to construct the unexported-origin-shaped closed fixture.
		origin := `{"version":1,"create_operation_id":"` + parent.OperationID + `","stage_operation_id":"` + inspectionStageID("create", parent.OperationID) + `","admission_operation_id":"` + child.OperationID + `"}`
		if err := json.Unmarshal([]byte(origin), &h.CreateOrigin); err != nil {
			t.Fatal(err)
		}
	}
	child.Intent.Params, err = json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"hosted_open_evidence":{"version":1,"parent_revision":1,"profile":{"version":1,"destination":{"adapter_id":"retired","endpoint_id":"endpoint","host_instance":"instance"}}}}`), &child); err != nil {
		t.Fatal(err)
	}
	if state != "prepared" {
		child.WorkerEpoch = inspectionEpoch
		if state == "applying" || state == "uncertain" {
			child.Status, child.PendingPhase, child.Phases.Presentation.State = state, "presentation", "unknown"
			r.Disposition, r.Error.Code = "unknown", "outcome_unknown"
		} else {
			child.Status, child.Phases.Presentation.State = "complete", state
			if err := json.Unmarshal([]byte(`{"hosted_open_evidence":{"result":{"version":1,"outcome":"`+state+`"}}}`), &child); err != nil {
				t.Fatal(err)
			}
			call := &child.HostedOpen.Result.Call
			call.Version, call.NamespaceID, call.RepoID, call.OperationID = 1, child.NamespaceID, child.RepoID, child.OperationID
			call.CheckoutID, call.CheckoutRef, call.Destination, call.IntentDigest = parent.CheckoutID, parent.CheckoutRef, child.HostedOpen.Profile.Destination, child.IntentDigest
			if state == "failed" {
				child.ErrorCode, r.Error.Code = "host_failed", "host_failed"
			} else {
				r.Disposition, r.Error = "succeeded", nil
			}
		}
	}
	composed.Presentation = child.Phases.Presentation
	r.PresentationReceipt = &child
	return r
}

func TestInspectionLegacyFamiliesAndRecordedPresentationStates(t *testing.T) {
	for _, family := range []string{"combined", "registration", "standalone"} {
		for _, state := range []string{"absent", "prepared", "applying", "uncertain", "succeeded", "failed"} {
			t.Run(family+"/"+state, func(t *testing.T) {
				b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
					r := inspectionLegacyReply(t, req, family, state, state != "absent")
					if family == "standalone" {
						if state == "absent" {
							return inspectionReply(req)
						}
						child := r.PresentationReceipt
						child.OperationID, child.Plan.OperationID = inspectionID, inspectionID
						if child.HostedOpen.Result != nil {
							child.HostedOpen.Result.Call.OperationID = inspectionID
						}
						var h inspectionHostParams
						if err := json.Unmarshal(child.Intent.Params, &h); err != nil {
							t.Fatal(err)
						}
						h.ParentOperationID, h.CreateOrigin = inspectionEpoch, nil
						child.Intent.Params, _ = json.Marshal(h)
						r = inspectionReply(req)
						r.Receipt = child
					}
					return r
				})
				got, err := b.InspectOperation(context.Background(), s, inspectionID)
				if err != nil || got.Receipt == nil || !got.Historical || got.Receipt.SourceDir != "/historic-source" {
					t.Fatal(got, err)
				}
				if family == "standalone" {
					if got.Disposition != "succeeded" || got.PresentationReceipt != nil {
						t.Fatal(got)
					}
					return
				}
				if state == "absent" {
					if got.PresentationReceipt != nil || got.Disposition != "partial" {
						t.Fatal(got)
					}
				} else if got.PresentationReceipt == nil {
					t.Fatal(got)
				}
				wire, err := json.Marshal(got)
				if err != nil || strings.Contains(string(wire), "PRIVATE") || strings.Contains(string(wire), "namespace") || strings.Contains(string(wire), "/private") || strings.Contains(string(wire), "/state") || strings.Contains(string(wire), "host_instance") {
					t.Fatal("private evidence projected", string(wire), err)
				}
			})
		}
	}
}

func TestInspectionMalformedLegacyJoins(t *testing.T) {
	cases := map[string]func(*worktree.Response){
		"owner":              func(r *worktree.Response) { x := inspectionChild; r.OwnerEpoch = &x },
		"top ID":             func(r *worktree.Response) { x := inspectionChild; r.OperationID = &x },
		"phases":             func(r *worktree.Response) { r.Phases.Presentation.State = "unknown" },
		"no phases":          func(r *worktree.Response) { r.Phases = nil },
		"incomplete success": func(r *worktree.Response) { r.Disposition, r.Error = "succeeded", nil },
		"plan copy":          func(r *worktree.Response) { plan := r.Receipt.Plan; plan.Path = "/other"; r.Plan = &plan },
		"namespace":          func(r *worktree.Response) { r.PresentationReceipt.NamespaceID = inspectionChild },
		"repo":               func(r *worktree.Response) { r.PresentationReceipt.RepoID = "other" },
		"source": func(r *worktree.Response) {
			r.PresentationReceipt.Intent.SourceDir = "/other"
			r.PresentationReceipt.Plan.SourceDir = "/other"
		},
		"roots":           func(r *worktree.Response) { r.PresentationReceipt.Intent.DataRoot = "/elsewhere" },
		"path":            func(r *worktree.Response) { r.PresentationReceipt.Plan.Path = "/elsewhere" },
		"parent revision": func(r *worktree.Response) { r.PresentationReceipt.HostedOpen.ParentRevision++ },
		"host version":    func(r *worktree.Response) { r.PresentationReceipt.HostedOpen.Version++ },
		"host phase":      func(r *worktree.Response) { r.PresentationReceipt.Phases.Presentation.State = "future" },
		"host pending":    func(r *worktree.Response) { r.PresentationReceipt.PendingPhase = "presentation" },
		"child identity": func(r *worktree.Response) {
			r.PresentationReceipt.OperationID = inspectionID
			r.PresentationReceipt.Plan.OperationID = inspectionID
		},
		"host intent parent": func(r *worktree.Response) {
			r.PresentationReceipt.Intent.Params = []byte(strings.ReplaceAll(string(r.PresentationReceipt.Intent.Params), inspectionID, inspectionEpoch))
		},
		"missing origin": func(r *worktree.Response) {
			var p map[string]json.RawMessage
			_ = json.Unmarshal(r.PresentationReceipt.Intent.Params, &p)
			delete(p, "create_origin")
			delete(p, "registration_origin")
			r.PresentationReceipt.Intent.Params, _ = json.Marshal(p)
		},
	}
	for _, family := range []string{"combined", "registration"} {
		for name, corrupt := range cases {
			t.Run(family+"/"+name, func(t *testing.T) {
				b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
					r := inspectionLegacyReply(t, req, family, "prepared", true)
					corrupt(&r)
					return r
				})
				got, err := b.InspectOperation(context.Background(), s, inspectionID)
				inspectionRejected(t, got, err)
			})
		}
	}
}

func TestInspectionDeferredCancellationPublishesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
		close(entered)
		<-release
		return inspectionReply(req)
	})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var got worktreebackend.Inspection
	var err error
	go func() { defer close(done); got, err = b.InspectOperation(ctx, s, inspectionID) }()
	defer func() { unblock(); <-done }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("handler not entered")
	}
	cancel()
	unblock()
	<-done
	inspectionRejected(t, got, err)
}

func TestInspectionTransportBoundsIncludeNewline(t *testing.T) {
	req := worktree.Request{Version: 1, RequestID: "bounded", Action: "operation.inspect", SourceDir: "/repo", Params: json.RawMessage(`{"operation_id":"` + inspectionID + `"}`)}
	for _, extra := range []int{0, 1} {
		r := response(req)
		r.Error = &worktree.Error{Code: "blocked", Message: ""}
		encoded, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		r.Error.Message = strings.Repeat("x", worktree.MaxResponseBytes-len(encoded)-1+extra)
		b := NewBackend(handlerFunc(func(context.Context, worktree.Request) worktree.Response { return r }), normalSource)
		_, err = b.inspectionRequest(context.Background(), req)
		if (err != nil) != (extra == 1) {
			t.Fatal("response newline boundary", extra, err)
		}
	}
	for _, extra := range []int{0, 1} {
		bounded := req
		encoded, err := json.Marshal(bounded)
		if err != nil {
			t.Fatal(err)
		}
		bounded.SourceDir += strings.Repeat("x", worktree.MaxRequestBytes-len(encoded)-1+extra)
		calls := 0
		b := NewBackend(handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response { calls++; return response(req) }), normalSource)
		_, err = b.inspectionRequest(context.Background(), bounded)
		if extra == 0 && (err != nil || calls != 1) || extra == 1 && (err == nil || calls != 0) {
			t.Fatal("request newline boundary", extra, calls, err)
		}
	}
}

func TestInspectionAttachmentRetryRecordedStates(t *testing.T) {
	for _, state := range []string{"prepared", "applying", "uncertain", "succeeded", "failed", "already_attached"} {
		t.Run(state, func(t *testing.T) {
			b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
				r := inspectionReply(req)
				rc := r.Receipt
				rc.Intent.Action, rc.Plan.Action, rc.Plan.BranchMode = "attachment_retry", "attachment_retry", ""
				hash := strings.Repeat("a", 64)
				p := inspectionRetryParams{Version: 1, Stage: "attachment", ParentOperationID: inspectionChild, ParentIntentDigest: hash, ParentPlanDigest: hash, ExpectedParentRevision: 1, ParentIdentityDigest: hash, ParentReceiptDigest: hash, ReviewScopeDigest: hash, RegistryID: inspectionEpoch, CheckoutID: inspectionChild, CheckoutRef: "historic-ref", ConsentDigest: hash}
				rc.Intent.Params, _ = json.Marshal(p)
				if state != "prepared" {
					rc.WorkerEpoch = inspectionEpoch
				}
				if state == "applying" || state == "uncertain" {
					rc.Status, rc.PendingPhase, rc.Phases.Attachment.State = state, "attachment", "unknown"
				} else if state != "prepared" {
					rc.Status, rc.Phases.Attachment.State = "complete", state
				}
				return r
			})
			got, err := b.InspectOperation(context.Background(), s, inspectionID)
			if err != nil || got.Disposition != "succeeded" || got.Receipt == nil || got.Receipt.Summary.Action != "attachment_retry" {
				t.Fatal(got, err)
			}
		})
	}
}

func TestInspectionRemovalSelectorBindings(t *testing.T) {
	for _, mode := range []string{"valid", "valid path only", "different ID", "malformed ID", "empty ID", "path selector", "reference", "origin"} {
		t.Run(mode, func(t *testing.T) {
			b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
				r := inspectionReply(req)
				rc := r.Receipt
				rc.Intent.Action, rc.Plan.Action, rc.Plan.BranchMode = "remove", "remove", ""
				p := worktree.RemoveParams{CheckoutID: inspectionChild, Path: rc.Plan.Path, CheckoutRef: "historic-ref", Mode: "operator_quiescent", QuiescenceAck: &worktree.QuiescenceAck{CheckoutRef: "historic-ref", Confirmed: true}}
				rc.Plan.Mode, rc.Plan.CheckoutRef, rc.Plan.QuiescenceAck = p.Mode, p.CheckoutRef, p.QuiescenceAck
				if err := json.Unmarshal([]byte(`{"removal":{"version":1,"checkout_id":"`+inspectionChild+`"}}`), rc); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "valid path only":
					p.CheckoutID = ""
				case "different ID":
					rc.Removal.CheckoutID = inspectionEpoch
				case "malformed ID":
					rc.Removal.CheckoutID = "PRIVATE-not-a-uuid"
				case "empty ID":
					rc.Removal.CheckoutID = ""
				case "path selector":
					p.Path = "/unrelated"
				case "reference":
					p.CheckoutRef = "unrelated"
				case "origin":
					p.OriginOperationID = inspectionEpoch
				}
				var err error
				rc.Intent.Params, err = json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				return r
			})
			got, err := b.InspectOperation(context.Background(), s, inspectionID)
			if strings.HasPrefix(mode, "valid") {
				if err != nil || got.Receipt == nil || got.Receipt.Summary.CheckoutID != inspectionChild {
					t.Fatal(got, err)
				}
			} else {
				inspectionRejected(t, got, err)
				if err != errInspection {
					t.Fatal("not the fixed safe error", err)
				}
			}
		})
	}
}

func TestInspectionRegistrationSelectorBindings(t *testing.T) {
	for _, mode := range []string{"valid path", "valid branch", "mismatched path", "mismatched branch"} {
		t.Run(mode, func(t *testing.T) {
			b, s := inspectionFake(t, func(_ context.Context, req worktree.Request) worktree.Response {
				r := inspectionLegacyReply(t, req, "registration", "absent", false)
				var p struct {
					Version            int                 `json:"version"`
					OriginalOpen       worktree.OpenParams `json:"original_open"`
					ProposedCheckoutID string              `json:"proposed_checkout_id"`
				}
				if err := json.Unmarshal(r.Receipt.Intent.Params, &p); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "valid branch":
					p.OriginalOpen.Path, p.OriginalOpen.Branch = "", r.Receipt.Plan.Branch
				case "mismatched path":
					p.OriginalOpen.Path = "/PRIVATE-unrelated"
				case "mismatched branch":
					p.OriginalOpen.Path, p.OriginalOpen.Branch = "", "PRIVATE-unrelated"
				}
				var err error
				r.Receipt.Intent.Params, err = json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				return r
			})
			got, err := b.InspectOperation(context.Background(), s, inspectionID)
			if strings.HasPrefix(mode, "valid") {
				if err != nil || got.Receipt == nil {
					t.Fatal(got, err)
				}
			} else {
				inspectionRejected(t, got, err)
				if err != errInspection {
					t.Fatal("not the fixed safe error", err)
				}
			}
		})
	}
}

func inspectionFixtureDigest(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// The admission/abandonment writers are private to worktree. Seed historical
// bytes only in this owned namespace, using native previews for immutable kind
// bindings; require the real Engine to decode both prepared and terminal forms.
func inspectionAbandonedFixture(t *testing.T, kind string) (*Backend, worktree.Engine, worktreebackend.Source, worktree.Receipt) {
	t.Helper()
	b, e, s := lifecycleFixture(t)
	ctx := context.Background()
	var plan worktree.Plan
	var intent worktree.OriginalIntent
	var parent worktree.Receipt
	var removalData []byte
	if kind == "create" {
		plan = createReview(t, b, s, "abandoned-create").(*review).plan
		var v struct {
			InternalDigest string                `json:"internal_digest"`
			Create         worktree.CreateParams `json:"create"`
		}
		if err := json.Unmarshal(plan.Evidence, &v); err != nil {
			t.Fatal(err)
		}
		plan.Evidence, plan.Digest = nil, v.InternalDigest
		params, err := json.Marshal(v.Create)
		if err != nil {
			t.Fatal(err)
		}
		intent = worktree.OriginalIntent{Action: "create", SourceDir: s.SourceDir, Params: params, DataRoot: e.DataRoot, StateRoot: e.StateRoot}
	} else {
		options := worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "abandonment-parent"}
		if kind == "attachment_retry" {
			// A different base commit contains a real collision with the private
			// mapping. Git succeeds; native attachment records a zero-effect failure.
			linked := filepath.Join(filepath.Dir(s.SourceDir), "linked")
			backendAttachWrite(t, filepath.Join(linked, "collision.env"), "OWNED-GIT-COLLISION\n")
			gitFixture(t, linked, "add", "collision.env")
			gitFixture(t, linked, "-c", "commit.gpgSign=false", "commit", "-m", "owned collision base")
			m, err := store.New(s.SourceDir, e.DataRoot)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Init(); err != nil {
				t.Fatal(err)
			}
			backendAttachWrite(t, filepath.Join(s.SourceDir, "collision.env"), "PRIVATE-FIXTURE-CONTENT\n")
			if err := m.Track("collision.env"); err != nil {
				t.Fatal(err)
			}
			options.Base = "linked"
		}
		p, err := b.PrepareCreate(ctx, s, options)
		if err != nil || p.Review == nil {
			t.Fatal(p, err)
		}
		out, err := b.Apply(ctx, p.Review)
		if err != nil || out.Receipt == nil {
			t.Fatal(out, err)
		}
		parent, err = worktree.InspectOperation(ctx, e, s.SourceDir, out.Operation.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		if kind == "remove" {
			sel := backendAttachSelection(t, b, s.SourceDir, parent.Plan.Path)
			p, err := b.PrepareRemove(ctx, sel, worktreebackend.RemoveOptions{Quiescent: true})
			if err != nil || p.Review == nil {
				t.Fatal(p, err)
			}
			var v struct {
				Remove struct {
					Intent                                                                                                   worktree.OriginalIntent
					Plan                                                                                                     worktree.Plan
					RegistryID, CheckoutID, CreationOperationID                                                              string
					CreationIntentDigest, CreationPlanDigest                                                                 string
					ParentRevision                                                                                           uint64
					ParentIdentityDigest, ParentReceiptDigest, ScopeDigest, TargetRootIdentity, ProtectionDigest, HostDigest string
					Loss                                                                                                     struct {
						Digest  string
						Dirty   bool
						Entries int
					}
				} `json:"remove"`
			}
			if err := json.Unmarshal(p.Review.(*review).plan.Evidence, &v); err != nil {
				t.Fatal(err)
			}
			intent, plan = v.Remove.Intent, v.Remove.Plan
			r := v.Remove
			removalData, err = json.Marshal(map[string]any{"version": 1, "registry_id": r.RegistryID, "checkout_id": r.CheckoutID, "creation_operation_id": r.CreationOperationID,
				"creation_intent_digest": r.CreationIntentDigest, "creation_plan_digest": r.CreationPlanDigest, "parent_revision": r.ParentRevision,
				"parent_identity_digest": r.ParentIdentityDigest, "parent_receipt_digest": r.ParentReceiptDigest, "review_scope_digest": r.ScopeDigest,
				"target_root_identity": r.TargetRootIdentity, "protection_digest": r.ProtectionDigest, "host_digest": r.HostDigest, "loss_digest": r.Loss.Digest, "dirty": r.Loss.Dirty, "loss_entries": r.Loss.Entries})
			if err != nil {
				t.Fatal(err)
			}
		} else {
			if parent.Phases.Git.State != "succeeded" || parent.Phases.Attachment.State != "failed" || parent.AttachmentEffects == nil || parent.AttachmentEffects.Changed || !parent.AttachmentEffects.ReleaseHealthy {
				t.Fatal("not a native zero-effect attachment failure", parent.Phases)
			}
			id, err := worktree.NewOperationID()
			if err != nil {
				t.Fatal(err)
			}
			params, err := json.Marshal(worktree.RetryParams{Stage: "attachment"})
			if err != nil {
				t.Fatal(err)
			}
			r := e.Handle(ctx, worktree.Request{Version: 1, RequestID: "inspection-retry-fixture", Action: "operation.retry", SourceDir: s.SourceDir, OperationID: parent.OperationID, AttemptID: id, Params: params})
			if r.Plan == nil || r.Error != nil || r.Disposition != "preview" {
				t.Fatal("native retry preview", r.Error)
			}
			var v struct {
				Attachment struct {
					Intent worktree.OriginalIntent
					Plan   worktree.Plan
				} `json:"attachment"`
			}
			if err := json.Unmarshal(r.Plan.Evidence, &v); err != nil {
				t.Fatal(err)
			}
			intent, plan = v.Attachment.Intent, v.Attachment.Plan
		}
	}
	owner, err := worktree.AcquireOwner(ctx, e, s.SourceDir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	r := worktree.Receipt{Version: 1, NamespaceID: owner.Namespace().ID, RepoID: s.RepoID, OperationID: plan.OperationID, Intent: intent, IntentDigest: plan.OriginalIntentDigest, Plan: plan,
		Revision: 1, Status: "prepared", OwnerEpoch: owner.Epoch(), Phases: worktree.Phases{Git: worktree.Phase{State: "not_attempted"}, Attachment: worktree.Phase{State: "not_attempted"}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}, AttachmentConsent: parent.AttachmentConsent}
	if kind == "create" {
		prepared, err := worktree.NewLedger(owner).Prepare(intent, plan)
		if err != nil {
			t.Fatal(err)
		}
		r = prepared.Receipt
	} else {
		if kind == "remove" {
			if err := json.Unmarshal(removalData, &r.Removal); err != nil {
				t.Fatal(err)
			}
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.StateRoot, s.RepoID, "operations", r.OperationID+".json"), append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	prepared, err := worktree.InspectOperation(ctx, e, s.SourceDir, r.OperationID)
	if err != nil || prepared.Status != "prepared" {
		t.Fatal("native prepared fixture invalid", err)
	}
	file := filepath.Join(e.StateRoot, s.RepoID, "operations", r.OperationID+".json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := worktree.PathIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := worktree.NewOperationID()
	if err != nil {
		t.Fatal(err)
	}
	proof := map[string]any{"review": map[string]any{"version": 1, "mode": "abandon_unstarted", "reason": "operator_request", "kind": kind, "namespace_id": r.NamespaceID, "repo_id": r.RepoID, "operation_id": r.OperationID,
		"original_intent_digest": r.IntentDigest, "attempt_id": attempt, "expected_revision": r.Revision,
		"receipt_identity_digest": inspectionFixtureDigest(t, "prepared-abandonment-receipt", identity), "receipt_digest": inspectionFixtureDigest(t, string(data)), "scope_digest": inspectionFixtureDigest(t, "owned-historical-fixture-scope", string(data))},
		"intent_digest": "", "applied_revision": r.Revision + 1, "publishing_epoch": r.OwnerEpoch}
	data, err = json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &r.PreparedAbandonment); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(r.PreparedAbandonment.Review)
	if err != nil {
		t.Fatal(err)
	}
	r.PreparedAbandonment.IntentDigest = inspectionFixtureDigest(t, "ygg.worktree.abandon-unstarted.v1", string(data))
	r.Status, r.ErrorCode, r.Revision = "complete", "operation_abandoned_before_effect", r.Revision+1
	data, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	return b, e, s, r
}

func TestInspectionRealAbandonedReceipts(t *testing.T) {
	for _, kind := range []string{"create", "remove", "attachment_retry"} {
		t.Run(kind, func(t *testing.T) {
			b, e, s, want := inspectionAbandonedFixture(t, kind)
			params, err := json.Marshal(worktree.InspectParams{OperationID: want.OperationID})
			if err != nil {
				t.Fatal(err)
			}
			native := e.Handle(context.Background(), worktree.Request{Version: 1, RequestID: "native-abandoned-inspect", Action: "operation.inspect", SourceDir: s.SourceDir, Params: params})
			if native.Disposition != "succeeded" || native.Receipt == nil || !native.Historical || !reflect.DeepEqual(*native.Receipt, want) {
				t.Fatal("real Engine refused terminal fixture", native.Error)
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			outcomes, generation := b.Outcomes(), b.generation
			got, err := b.InspectOperation(context.Background(), s, want.OperationID)
			if err != nil || got.Receipt == nil || got.Disposition != "succeeded" || !got.Historical || got.Receipt.SourceDir != want.Intent.SourceDir {
				t.Fatal(got, err)
			}
			summary := got.Receipt.Summary
			if summary.OperationID != want.OperationID || summary.Action != kind || summary.Revision != want.Revision || summary.Status != "complete" || summary.ErrorCode != "operation_abandoned_before_effect" || summary.PendingPhase != "" || summary.Phases != phases(want.Phases) {
				t.Fatal("changed recorded abandonment facts", summary)
			}
			wire, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"prepared_abandonment", "publishing_epoch", "receipt_identity_digest", want.NamespaceID, want.OwnerEpoch, e.DataRoot, e.StateRoot, "PRIVATE-FIXTURE-CONTENT"} {
				if strings.Contains(string(wire), private) {
					t.Fatal("private proof projected", private)
				}
			}
			if !reflect.DeepEqual(outcomes, b.Outcomes()) || b.generation != generation || !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("inspection changed storage or session admission")
			}
		})
	}
}

func TestInspectionMalformedAbandonmentProofs(t *testing.T) {
	b, e, s, original := inspectionAbandonedFixture(t, "create")
	cases := map[string]func(*worktree.Receipt){
		"missing proof":        func(r *worktree.Receipt) { r.PreparedAbandonment = nil },
		"wrong error":          func(r *worktree.Receipt) { r.ErrorCode = "other" },
		"not terminal":         func(r *worktree.Receipt) { r.Status = "prepared" },
		"worker":               func(r *worktree.Receipt) { r.WorkerEpoch = inspectionEpoch },
		"pending":              func(r *worktree.Receipt) { r.PendingPhase = "git" },
		"git attempted":        func(r *worktree.Receipt) { r.Phases.Git.State = "succeeded" },
		"attachment attempted": func(r *worktree.Receipt) { r.Phases.Attachment.State = "failed" },
		"effects":              func(r *worktree.Receipt) { r.AttachmentEffects = &worktree.AttachmentEffects{ReleaseHealthy: true} },
		"version":              func(r *worktree.Receipt) { r.PreparedAbandonment.Review.Version++ },
		"mode":                 func(r *worktree.Receipt) { r.PreparedAbandonment.Review.Mode = "future" },
		"reason":               func(r *worktree.Receipt) { r.PreparedAbandonment.Review.Reason = "future" },
		"kind":                 func(r *worktree.Receipt) { r.PreparedAbandonment.Review.Kind = "remove" },
		"namespace":            func(r *worktree.Receipt) { r.PreparedAbandonment.Review.NamespaceID = inspectionEpoch },
		"repository":           func(r *worktree.Receipt) { r.PreparedAbandonment.Review.RepoID = strings.Repeat("b", 64) },
		"operation":            func(r *worktree.Receipt) { r.PreparedAbandonment.Review.OperationID = inspectionEpoch },
		"intent":               func(r *worktree.Receipt) { r.PreparedAbandonment.Review.OriginalIntentDigest = strings.Repeat("b", 64) },
		"attempt":              func(r *worktree.Receipt) { r.PreparedAbandonment.Review.AttemptID = r.OperationID },
		"empty revision":       func(r *worktree.Receipt) { r.PreparedAbandonment.Review.ExpectedRevision = 0 },
		"overflow revision":    func(r *worktree.Receipt) { r.PreparedAbandonment.Review.ExpectedRevision = ^uint64(0) },
		"applied revision":     func(r *worktree.Receipt) { r.PreparedAbandonment.AppliedRevision++ },
		"future proof": func(r *worktree.Receipt) {
			r.PreparedAbandonment.Review.ExpectedRevision++
			r.PreparedAbandonment.AppliedRevision++
		},
		"publishing epoch": func(r *worktree.Receipt) { r.PreparedAbandonment.PublishingEpoch = "PRIVATE-invalid" },
		"identity digest":  func(r *worktree.Receipt) { r.PreparedAbandonment.Review.ReceiptIdentityDigest = "PRIVATE-invalid" },
		"receipt digest":   func(r *worktree.Receipt) { r.PreparedAbandonment.Review.ReceiptDigest = "PRIVATE-invalid" },
		"scope digest":     func(r *worktree.Receipt) { r.PreparedAbandonment.Review.ScopeDigest = "PRIVATE-invalid" },
		"proof digest":     func(r *worktree.Receipt) { r.PreparedAbandonment.IntentDigest = strings.Repeat("b", 64) },
	}
	before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
				r := e.Handle(ctx, req)
				if req.Action == "operation.inspect" {
					if r.Receipt == nil {
						t.Fatal(r.Error)
					}
					corrupt(r.Receipt)
					if r.Receipt.PreparedAbandonment != nil && name != "proof digest" {
						proof := r.Receipt.PreparedAbandonment
						data, err := json.Marshal(proof.Review)
						if err != nil {
							t.Fatal(err)
						}
						proof.IntentDigest = inspectionFixtureDigest(t, "ygg.worktree.abandon-unstarted.v1", string(data))
					}
				}
				return r
			})
			got, err := b.InspectOperation(context.Background(), s, original.OperationID)
			inspectionRejected(t, got, err)
			if err != errInspection {
				t.Fatal("not the fixed safe error", err)
			}
		})
	}
	if len(b.Outcomes()) != 0 || b.generation != 0 || !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
		t.Fatal("invalid proof read changed storage or session")
	}
}
