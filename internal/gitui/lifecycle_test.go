package gitui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

// In-process lifecycle tests must dispatch the Engine's private anchor before
// Go's test argument parser, just like the command and old-UI test binaries.
func init() {
	if handled, code := worktree.RunProcessAnchor(os.Args[1:]); handled {
		os.Exit(code)
	}
}

func lifecycleFixture(t *testing.T) (*Backend, worktree.Engine, worktreebackend.Source) {
	t.Helper()
	root, main, _ := repositoryFixture(t)
	// Native placement/config must not consult the operator's configuration.
	isolatedHomes(t, root)
	e := worktree.Engine{DataRoot: filepath.Join(root, "private"), StateRoot: filepath.Join(root, "state")}
	b := NewBackend(e, nil)
	inv, err := b.List(context.Background(), main)
	if err != nil {
		t.Fatal(err)
	}
	s := worktreebackend.Source{SourceDir: inv.SourceDir, RepoID: inv.RepoID, CommonDir: inv.CommonDir}
	for _, c := range inv.Checkouts {
		if c.Path == s.SourceDir {
			s.Reference = c.Reference
		}
	}
	return b, e, s
}

func createReview(t *testing.T, b *Backend, s worktreebackend.Source, branch string) worktreebackend.Review {
	t.Helper()
	p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: branch})
	if err != nil || p.Review == nil || p.Outcome != nil {
		t.Fatalf("prepare: %+v %v", p, err)
	}
	return p.Review
}

type displayReview struct{}

func (displayReview) Summary() worktreebackend.ReviewSummary {
	return worktreebackend.ReviewSummary{Action: "create"}
}

func TestLifecycleFrozenDefaultsPreviewAndOneShot(t *testing.T) {
	b, e, s := lifecycleFixture(t)
	root := filepath.Dir(s.SourceDir)
	b.protectedUIRoots = []string{filepath.Join(root, "ui-config"), filepath.Join(root, "ui-state"), filepath.Join(root, "ui-temp")}
	r := createReview(t, b, s, "native-new")
	for _, p := range []string{e.StateRoot, e.DataRoot, r.Summary().Path} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preview wrote %s: %v", p, err)
		}
	}
	if len(b.Outcomes()) != 0 {
		t.Fatal("preview reported as admitted")
	}
	summary := r.Summary()
	summary.Warnings = append(summary.Warnings, "caller mutation")
	other := NewBackend(e, nil)
	if _, err := other.Apply(context.Background(), r); err == nil {
		t.Fatal("foreign capability accepted")
	}
	var nilReview *review
	if _, err := b.Apply(context.Background(), nilReview); err == nil {
		t.Fatal("typed nil accepted")
	}
	if _, err := b.Apply(context.Background(), displayReview{}); err == nil {
		t.Fatal("foreign review implementation accepted")
	}
	base := b.engine
	b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		if !req.Apply || req.Action != "create" {
			t.Fatal("Apply performed a fresh read", req.Action)
		}
		var p worktree.CreateParams
		if json.Unmarshal(req.Params, &p) != nil || p.Base != "" || p.Path != "" || p.Branch != "native-new" {
			t.Fatal("defaults reconstructed", string(req.Params))
		}
		return base.Handle(ctx, req)
	})
	o, err := b.Apply(context.Background(), r)
	if err != nil || !o.Native || o.Disposition != "succeeded" || o.ExitCode != 0 {
		t.Fatalf("apply: %+v %v", o, err)
	}
	if _, err := b.Apply(context.Background(), r); err == nil {
		t.Fatal("consumed review replayed")
	}
	if len(b.Outcomes()) != 1 {
		t.Fatal("outcome not retained")
	}
	copy := b.Outcomes()
	copy[0].Receipt.Path = "changed"
	copy[0].Phases.Git = "changed"
	if reflect.DeepEqual(copy, b.Outcomes()) {
		t.Fatal("report aliases retained evidence")
	}
	assertAbsent(t, b.protectedUIRoots...)
}

func TestLifecycleExistingAndRemovePreservesBranch(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	gitFixture(t, s.SourceDir, "branch", "native-existing")
	p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchExisting, Branch: "native-existing"})
	if err != nil || p.Review == nil {
		t.Fatal(p, err)
	}
	o, err := b.Apply(context.Background(), p.Review)
	if err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
	inv, err := b.List(context.Background(), s.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	var target worktreebackend.Checkout
	for _, c := range inv.Checkouts {
		if c.Path == o.Receipt.Path {
			target = c
		}
	}
	sel := worktreebackend.Selection{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, SourceReference: s.Reference, Checkout: target}
	for _, options := range []worktreebackend.RemoveOptions{{}, {Quiescent: true, Force: true}} {
		if _, err := b.PrepareRemove(context.Background(), sel, options); err == nil {
			t.Fatal("missing acknowledgement accepted")
		}
	}
	p, err = b.PrepareRemove(context.Background(), sel, worktreebackend.RemoveOptions{Quiescent: true})
	if err != nil || p.Review == nil {
		t.Fatal(p, err)
	}
	base := b.engine
	b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		if req.Action != "remove" || !req.Apply {
			t.Fatal("fresh target precheck", req.Action)
		}
		var params worktree.RemoveParams
		if json.Unmarshal(req.Params, &params) != nil || params.Path != "" || params.OriginOperationID != "" || params.CheckoutID != *target.ID || params.CheckoutRef != target.Reference || params.Mode != "operator_quiescent" || params.QuiescenceAck == nil || !params.QuiescenceAck.Confirmed {
			t.Fatal(string(req.Params))
		}
		return base.Handle(ctx, req)
	})
	o, err = b.Apply(context.Background(), p.Review)
	if err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
	if !strings.Contains(gitFixture(t, s.SourceDir, "branch", "--list", "native-existing"), "native-existing") {
		t.Fatal("remove deleted branch")
	}
	if len(b.Outcomes()) != 2 {
		t.Fatal("later result erased prior outcome")
	}
}

func TestLifecycleSourceReferenceAndUIRootsGuard(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	stale := s
	stale.Reference = "replaced"
	if _, err := b.PrepareCreate(context.Background(), stale, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "stale"}); err == nil {
		t.Fatal("stale source accepted")
	}
	ui := filepath.Join(filepath.Dir(s.SourceDir), "ui-config")
	b.protectedUIRoots = []string{ui}
	if p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "protected", Path: filepath.Join(ui, "checkout")}); err == nil || p.Review != nil {
		t.Fatal("UI overlap accepted", p, err)
	}
	if _, err := os.Stat(ui); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("guard wrote UI root", err)
	}
}

func TestLifecycleAdmittedMalformedAndPostCancelNativeEvidence(t *testing.T) {
	for _, mode := range []string{"native", "correlation", "oversize", "panic"} {
		t.Run(mode, func(t *testing.T) {
			b, _, s := lifecycleFixture(t)
			r := createReview(t, b, s, "cancel-result")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			base := b.engine
			b.engine = handlerFunc(func(nativeCtx context.Context, req worktree.Request) worktree.Response {
				if nativeCtx == context.Background() {
					t.Fatal("lost caller context")
				}
				deadline, ok := nativeCtx.Deadline()
				if !ok || time.Until(deadline) > 120*time.Second {
					t.Fatal("missing apply budget")
				}
				if mode == "panic" {
					panic("private evidence must not escape")
				}
				reply := base.Handle(nativeCtx, req)
				cancel()
				if mode == "correlation" {
					reply.RequestID = "wrong"
				}
				if mode == "oversize" {
					reply.Error = &worktree.Error{Code: "bad", Message: strings.Repeat("x", worktree.MaxResponseBytes)}
				}
				return reply
			})
			o, _ := b.Apply(ctx, r)
			if o.Operation != r.Summary().Operation || o.Action != "create" || len(b.Outcomes()) != 1 {
				t.Fatal("lost admitted identity", o)
			}
			if mode == "native" {
				if !o.Native || o.Disposition != "succeeded" {
					t.Fatal("discarded post-cancel native evidence", o)
				}
			} else if !o.Unconfirmed || o.Native || o.Disposition != "unknown" || o.ExitCode == 0 {
				t.Fatal("malformed reply claims no effects", o)
			}
		})
	}
}

func TestLifecycleContradictorySuccessIsRetainedUnconfirmed(t *testing.T) {
	for _, action := range []string{"create", "remove"} {
		t.Run(action, func(t *testing.T) {
			b, _, s := lifecycleFixture(t)
			template := createReview(t, b, s, "success-evidence")
			if action == "remove" {
				o, err := b.Apply(context.Background(), template)
				if err != nil || o.Disposition != "succeeded" {
					t.Fatal(o, err)
				}
				inv, err := b.List(context.Background(), s.SourceDir)
				if err != nil {
					t.Fatal(err)
				}
				var target worktreebackend.Checkout
				for _, c := range inv.Checkouts {
					if c.Path == o.Receipt.Path {
						target = c
					}
				}
				p, err := b.PrepareRemove(context.Background(), worktreebackend.Selection{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, SourceReference: s.Reference, Checkout: target}, worktreebackend.RemoveOptions{Quiescent: true})
				if err != nil || p.Review == nil {
					t.Fatal(p, err)
				}
				template = p.Review
			}
			cases := map[string]func(*worktree.Receipt){
				"uncertain": func(r *worktree.Receipt) {
					r.Status = "uncertain"
					r.PendingPhase = "git"
					r.Phases.Git.State = "unknown"
				},
				"prepared": func(r *worktree.Receipt) {
					r.Status = "prepared"
					r.Phases.Git.State = "not_attempted"
					r.Phases.Attachment.State = "not_attempted"
				},
				"ongoing": func(r *worktree.Receipt) {
					r.Status = "applying"
					r.PendingPhase = "git"
					r.Phases.Git.State = "unknown"
				},
				"failed status":      func(r *worktree.Receipt) { r.Status = "failed" },
				"pending git":        func(r *worktree.Receipt) { r.PendingPhase = "git" },
				"pending attachment": func(r *worktree.Receipt) { r.PendingPhase = "attachment" },
				"receipt error":      func(r *worktree.Receipt) { r.ErrorCode = "state_blocked" },
				"git unknown":        func(r *worktree.Receipt) { r.Phases.Git.State = "unknown" },
				"git failed":         func(r *worktree.Receipt) { r.Phases.Git.State = "failed" },
				"git not attempted":  func(r *worktree.Receipt) { r.Phases.Git.State = "not_attempted" },
				"attachment unknown": func(r *worktree.Receipt) { r.Phases.Attachment.State = "unknown" },
				"attachment failed":  func(r *worktree.Receipt) { r.Phases.Attachment.State = "failed" },
				"action attachment": func(r *worktree.Receipt) {
					r.Phases.Attachment.State = "not_attempted"
					if action == "remove" {
						r.Phases.Attachment.State = "succeeded"
					}
				},
			}
			if action == "remove" {
				cases["attachment unconfigured"] = func(r *worktree.Receipt) { r.Phases.Attachment.State = "unconfigured" }
				cases["attachment already attached"] = func(r *worktree.Receipt) { r.Phases.Attachment.State = "already_attached" }
			}
			for name, corrupt := range cases {
				t.Run(name, func(t *testing.T) {
					b.engine = handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
						if !req.Apply || req.Action != action {
							t.Fatal("unexpected effect/read", req.Action)
						}
						attachment := "unconfigured"
						if action == "remove" {
							attachment = "not_attempted"
						}
						rc := worktree.Receipt{Version: worktree.Version, RepoID: s.RepoID, OperationID: req.OperationID, Intent: worktree.OriginalIntent{Action: req.Action, SourceDir: req.SourceDir, Params: append([]byte(nil), req.Params...)}, Plan: *req.Plan, Revision: 1, Status: "complete", OwnerEpoch: "22222222-2222-4222-8222-222222222222", Phases: worktree.Phases{Git: worktree.Phase{State: "succeeded"}, Attachment: worktree.Phase{State: attachment}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}}
						corrupt(&rc)
						r := response(req)
						r.OperationID, r.OwnerEpoch, r.Receipt, r.Phases = &rc.OperationID, &rc.OwnerEpoch, &rc, &rc.Phases
						return r
					})
					capability := *template.(*review)
					before := len(b.Outcomes())
					o, err := b.Apply(context.Background(), &capability)
					if err == nil || o.Native || !o.Unconfirmed || o.Disposition != "unknown" || o.ExitCode == 0 || o.Operation != template.Summary().Operation || o.Action != action || o.Diagnostic == "" {
						t.Fatal("contradictory success accepted or identity lost", o, err)
					}
					retained := b.Outcomes()
					if len(retained) != before+1 || !reflect.DeepEqual(retained[len(retained)-1], o) {
						t.Fatal("admitted unknown not retained", retained)
					}
					if _, err := b.Apply(context.Background(), &capability); err == nil {
						t.Fatal("malformed success capability reusable")
					}
				})
			}
		})
	}
}

func TestNativeEndRecognizesActionSuccessAndConservativeFailures(t *testing.T) {
	for _, action := range []string{"create", "remove"} {
		for _, historical := range []bool{false, true} {
			states := []string{"not_attempted"}
			if action == "create" {
				states = []string{"succeeded", "unconfigured", "already_attached"}
			}
			for _, attachment := range states {
				t.Run(action+"/"+attachment+"/historical="+fmt.Sprint(historical), func(t *testing.T) {
					op := worktreebackend.Operation{Source: worktreebackend.Source{SourceDir: "/source", RepoID: "repo"}, OperationID: "11111111-1111-4111-8111-111111111111"}
					req := worktree.Request{Action: action, SourceDir: op.Source.SourceDir, OperationID: op.OperationID, Params: []byte(`{}`)}
					for _, result := range []struct{ disposition, status string }{{"succeeded", "complete"}, {"unknown", "complete"}, {"unknown", "uncertain"}, {"partial", "complete"}, {"partial", "prepared"}} {
						disposition := result.disposition
						rc := worktree.Receipt{Version: worktree.Version, RepoID: "repo", OperationID: op.OperationID, Intent: worktree.OriginalIntent{Action: action, SourceDir: req.SourceDir, Params: req.Params}, Plan: worktree.Plan{Version: worktree.Version, Action: action, OperationID: op.OperationID, RepoID: "repo", SourceDir: req.SourceDir, Path: "/target", Branch: "topic", BaseCommit: "abcd"}, Revision: 1, Status: "complete", OwnerEpoch: "22222222-2222-4222-8222-222222222222", Phases: worktree.Phases{Git: worktree.Phase{State: "succeeded"}, Attachment: worktree.Phase{State: attachment}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}}
						r := response(req)
						r.Disposition, r.Historical, r.Receipt, r.Phases, r.OwnerEpoch = disposition, historical, &rc, &rc.Phases, &rc.OwnerEpoch
						if action == "create" && disposition != "partial" && result.status == "complete" {
							rc.CheckoutID, rc.CheckoutRef = "checkout", "reference"
							id := rc.CheckoutID
							r.Checkout = &worktree.Checkout{Path: rc.Plan.Path, Branch: rc.Plan.Branch, Head: rc.Plan.BaseCommit, CheckoutID: &id, CheckoutRef: rc.CheckoutRef, Available: true}
						}
						if disposition == "unknown" {
							// Owner-close/publication errors can retain completed phases,
							// and create may still carry its successful checkout payload.
							r.Error = &worktree.Error{Code: "state_blocked", Message: "Ownership release blocked"}
						}
						if disposition == "partial" {
							rc.Phases.Git.State, rc.Phases.Attachment.State = "failed", "not_attempted"
							rc.ErrorCode = "removal_not_started"
							if action == "create" {
								rc.ErrorCode = "pre_execution_guard_changed"
							}
							r.Error = &worktree.Error{Code: rc.ErrorCode, Message: "Recorded stage incomplete"}
						}
						rc.Status = result.status
						if result.status == "prepared" {
							rc.Phases.Git.State, rc.ErrorCode = "not_attempted", ""
							r.Error.Code = "operation_incomplete"
						}
						if result.status == "uncertain" {
							rc.PendingPhase, rc.Phases.Git.State, rc.Phases.Attachment.State = "git", "unknown", "not_attempted"
							r.Error.Code = "outcome_unknown"
						}
						o, err := nativeEnd(req, op, r)
						if err != nil || !o.Native || o.Unconfirmed || o.Disposition != disposition || o.Historical != historical || (o.ExitCode == 0) != (disposition == "succeeded") {
							t.Fatal("legitimate native result rejected", o, err)
						}
					}
				})
			}
		}
	}
}

func TestLifecycleCapacityAndConcurrentAdmission(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	r := createReview(t, b, s, "bounded")
	entered, release := make(chan struct{}), make(chan struct{})
	b.engine = handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
		close(entered)
		<-release
		reply := response(req)
		reply.OperationID = &req.OperationID
		reply.Disposition = "refused"
		reply.Error = &worktree.Error{Code: "state_blocked", Message: "blocked"}
		return reply
	})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = b.Apply(context.Background(), r) }()
	<-entered
	second := *r.(*review)
	second.used = false
	if _, err := b.Apply(context.Background(), &second); err == nil {
		t.Fatal("concurrent Apply admitted")
	}
	close(release)
	<-done
	b.mu.Lock()
	for len(b.outcomes) < worktreebackend.MaxSessionOutcomes {
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(b.outcomes[0]))
	}
	b.mu.Unlock()
	if _, err := b.Apply(context.Background(), &second); err == nil {
		t.Fatal("capacity admitted effects")
	}
	if len(b.Outcomes()) != worktreebackend.MaxSessionOutcomes {
		t.Fatal("unbounded reporting")
	}
}

func TestLifecyclePrepareCapabilitiesAndInvalidPreviewsFailClosed(t *testing.T) {
	for _, mode := range []string{"preview capability", "apply capability", "operation", "request", "source", "action", "repository", "phases", "evidence", "original params"} {
		t.Run(mode, func(t *testing.T) {
			b, e, s := lifecycleFixture(t)
			calls := 0
			b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
				if req.Apply {
					t.Fatal("preparation acquired write authority")
				}
				r := e.Handle(ctx, req)
				if req.Action == "capabilities" {
					if mode == "preview capability" {
						r.Capabilities.PreviewActions = nil
					}
					if mode == "apply capability" {
						r.Capabilities.ApplyActions = nil
					}
					return r
				}
				if req.Action != "create" {
					return r
				}
				calls++
				if r.Plan == nil {
					t.Fatal("fixture preview", r.Error)
				}
				switch mode {
				case "preview capability", "apply capability":
					t.Fatal("preview after unavailable capability")
				case "operation":
					wrong := "wrong"
					r.OperationID = &wrong
				case "request":
					r.RequestID = "wrong"
				case "source":
					r.Plan.SourceDir = "/other"
				case "action":
					r.Plan.Action = "remove"
				case "repository":
					r.Repository = &worktree.Repository{ID: s.RepoID}
				case "phases":
					r.Phases.Git.State = "succeeded"
				case "evidence":
					r.Plan.Evidence = nil
				case "original params":
					r.Plan.Evidence = []byte(strings.ReplaceAll(string(r.Plan.Evidence), "preview-guard", "changed-guard"))
				}
				return r
			})
			p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "preview-guard"})
			if err == nil || p.Review != nil || len(b.Outcomes()) != 0 {
				t.Fatal("invalid preview published", p, err)
			}
			if strings.HasSuffix(mode, "capability") && calls != 0 {
				t.Fatal("preview dispatched without capability")
			}
			for _, root := range []string{e.StateRoot, e.DataRoot} {
				if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("preparation wrote roots", root, err)
				}
			}
		})
	}
}

func TestLifecyclePreparationRefusalIsTypedAndNotAdmitted(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchExisting, Branch: "does-not-exist"})
	if err != nil || p.Review != nil || p.Outcome == nil || !p.Outcome.Native || p.Outcome.Disposition != "refused" || p.Outcome.Error == nil || p.Outcome.Error.Code != "branch_conflict" || len(b.Outcomes()) != 0 {
		t.Fatal("native refusal lost", p, err)
	}
}

func TestLifecycleHistoricalPreparationHasNoReviewOrAdmission(t *testing.T) {
	b, e, s := lifecycleFixture(t)
	b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		r := e.Handle(ctx, req)
		if req.Action != "create" {
			return r
		}
		if req.Apply || r.Plan == nil {
			t.Fatal("historical preview fixture", r.Error)
		}
		// Model retained native evidence returned instead of a new preview.
		p := worktree.Phases{Git: worktree.Phase{State: "succeeded"}, Attachment: worktree.Phase{State: "unconfigured"}, Setup: worktree.Phase{State: "not_requested"}, Presentation: worktree.Phase{State: "not_attempted"}}
		epoch := "22222222-2222-4222-8222-222222222222"
		r.Disposition, r.Historical, r.Phases, r.OwnerEpoch = "succeeded", true, &p, &epoch
		r.Receipt = &worktree.Receipt{Version: worktree.Version, RepoID: s.RepoID, OperationID: req.OperationID, Intent: worktree.OriginalIntent{Action: req.Action, SourceDir: req.SourceDir, Params: append([]byte(nil), req.Params...)}, Plan: *r.Plan, Revision: 1, Status: "complete", OwnerEpoch: epoch, Phases: p}
		return r
	})
	p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "historical"})
	if err != nil || p.Review != nil || p.Outcome == nil || !p.Outcome.Historical || !p.Outcome.Native || len(b.Outcomes()) != 0 {
		t.Fatal("historical evidence became authority/admission", p, err)
	}
}

func TestLifecycleExplicitPathAndBaseRetainOriginalChoices(t *testing.T) {
	b, e, s := lifecycleFixture(t)
	parent := filepath.Dir(s.SourceDir)
	realParent, alias := filepath.Join(parent, "destinations"), filepath.Join(parent, "alias")
	if err := os.Mkdir(realParent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realParent, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	originalPath := filepath.Join(alias, "checkout")
	p, err := b.PrepareCreate(context.Background(), s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "explicit-choices", Base: "HEAD", Path: originalPath})
	if err != nil || p.Review == nil || p.Review.Summary().Path != filepath.Join(realParent, "checkout") {
		t.Fatal("native resolved path rejected", p, err)
	}
	b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		var params worktree.CreateParams
		if !req.Apply || json.Unmarshal(req.Params, &params) != nil || params.Path != originalPath || params.Base != "HEAD" {
			t.Fatal("resolved path/base replaced original intent", string(req.Params))
		}
		return e.Handle(ctx, req)
	})
	if o, err := b.Apply(context.Background(), p.Review); err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
}

func TestLifecyclePlanAndSummaryAreDetachedFromEngineReply(t *testing.T) {
	b, e, s := lifecycleFixture(t)
	var original *worktree.Plan
	b.engine = handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		r := e.Handle(ctx, req)
		if req.Action == "create" && !req.Apply {
			original = r.Plan
		}
		return r
	})
	r := createReview(t, b, s, "frozen-evidence")
	want := r.Summary()
	original.Evidence[0] = '!'
	original.Path = "/changed"
	original.Warnings[0] = "changed"
	copy := r.Summary()
	copy.Warnings[0] = "changed"
	if !reflect.DeepEqual(want, r.Summary()) {
		t.Fatal("summary aliases engine/caller")
	}
	o, err := b.Apply(context.Background(), r)
	if err != nil || o.Disposition != "succeeded" || o.Receipt.Path != want.Path {
		t.Fatal("complete plan aliases engine reply", o, err)
	}
}

func TestLifecycleCallerDeadlineAndCoreNativeContext(t *testing.T) {
	b, e, s := lifecycleFixture(t)
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), struct{}{}, "native-marker"), 60*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	b.engine = handlerFunc(func(nativeCtx context.Context, req worktree.Request) worktree.Response {
		got, ok := nativeCtx.Deadline()
		if !ok || got.After(deadline) || nativeCtx.Value(struct{}{}) != "native-marker" {
			t.Fatal("lost Core native caller context/deadline", req.Action)
		}
		return e.Handle(nativeCtx, req)
	})
	p, err := b.PrepareCreate(ctx, s, worktreebackend.CreateOptions{Mode: worktreebackend.BranchNew, Branch: "caller-context"})
	if err != nil || p.Review == nil {
		t.Fatal(p, err)
	}
	if o, err := b.Apply(ctx, p.Review); err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
}

func TestLifecycleRemoveSelectionAndReviewedForceLoss(t *testing.T) {
	b, _, s := lifecycleFixture(t)
	o, err := b.Apply(context.Background(), createReview(t, b, s, "force-preserved"))
	if err != nil || o.Receipt == nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
	inv, err := b.List(context.Background(), s.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	var c worktreebackend.Checkout
	for _, item := range inv.Checkouts {
		if item.Path == o.Receipt.Path {
			c = item
		}
	}
	saved := worktreebackend.Selection{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, SourceReference: s.Reference, Checkout: c}
	for _, mode := range []string{"no ID", "no reference", "changed ID", "changed reference", "main", "current", "locked", "bare", "prunable", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			sel := saved
			switch mode {
			case "no ID":
				sel.Checkout.ID = nil
			case "no reference":
				sel.Checkout.Reference = ""
			case "changed ID":
				id := "replaced"
				sel.Checkout.ID = &id
			case "changed reference":
				sel.Checkout.Reference = "replaced"
			case "main":
				sel.Checkout.Main = true
			case "current":
				sel.Checkout.Path = s.SourceDir
			case "locked":
				sel.Checkout.Locked = true
			case "bare":
				sel.Checkout.Bare = true
			case "prunable":
				sel.Checkout.Prunable = true
			case "unavailable":
				sel.Checkout.Available = false
			}
			if p, err := b.PrepareRemove(context.Background(), sel, worktreebackend.RemoveOptions{Quiescent: true, Force: true, ForceLoss: true}); err == nil || p.Review != nil {
				t.Fatal("unsafe target admitted", p, err)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(c.Path, "ordinary-untracked"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := b.PrepareRemove(context.Background(), saved, worktreebackend.RemoveOptions{Quiescent: true})
	if err != nil || p.Review != nil || p.Outcome == nil || p.Outcome.Disposition != "refused" {
		t.Fatal("dirty removal bypassed native review", p, err)
	}
	p, err = b.PrepareRemove(context.Background(), saved, worktreebackend.RemoveOptions{Quiescent: true, Force: true, ForceLoss: true})
	if err != nil || p.Review == nil || !p.Review.Summary().Force || !p.Review.Summary().Quiescent || p.Review.Summary().CheckoutRef != c.Reference {
		t.Fatal("force review lost acknowledgements", p, err)
	}
	o, err = b.Apply(context.Background(), p.Review)
	if err != nil || o.Disposition != "succeeded" {
		t.Fatal(o, err)
	}
	if !strings.Contains(gitFixture(t, s.SourceDir, "branch", "--list", "force-preserved"), "force-preserved") {
		t.Fatal("forced removal deleted branch")
	}
}
