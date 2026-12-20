//go:build linux || darwin

package worktreeui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/worktree"
)

// In-process UI test binaries must dispatch the engine's private anchor before
// Go's test argument parser, just like the in-process command tests do.
func init() {
	if handled, code := worktree.RunProcessAnchor(os.Args[1:]); handled {
		os.Exit(code)
	}
}

func ownedFixture(t *testing.T) (string, string, worktree.Engine) {
	t.Helper()
	base, err := worktree.CanonicalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	repo := filepath.Join(base, "source")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, repo, "init", "-b", "main")
	fixtureGit(t, repo, "config", "core.hooksPath", os.DevNull)
	fixtureGit(t, repo, "config", "core.fsmonitor", "false")
	fixtureGit(t, repo, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "owned UI fixture")
	return base, repo, worktree.Engine{StateRoot: filepath.Join(base, "state"), DataRoot: filepath.Join(base, "data")}
}

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	for _, env := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(env), "GIT_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@localhost", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@localhost")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("owned fixture Git: %v: %s", err, b)
	}
	return strings.TrimSpace(string(b))
}

func executeEffects(t *testing.T, ctx context.Context, backend Backend, m Model, effects []Effect) Model {
	t.Helper()
	for len(effects) != 0 {
		if len(effects) != 1 {
			t.Fatal("second work was queued")
		}
		e := effects[0]
		req, err := PrepareEffect(e)
		if err != nil {
			t.Fatal("prepare effect", err)
		}
		if e.Kind == PreviewCreate || e.Kind == PreviewRemove {
			e.OperationID = req.OperationID
		}
		r := backend.Handle(ctx, req)
		if r.Error != nil {
			t.Fatalf("native %s: %+v", e.Kind, r)
		}
		m, effects = Complete(m, Completion{Effect: e, Response: r})
	}
	return m
}

func TestRealEngineOwnedCreateOpenInspectAndProtectedRemove(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, effects := Start(NewModel(Options{SourceDir: repo}))
	m = executeEffects(t, ctx, engine, m, effects)
	if m.Capabilities == nil || len(m.Page.Items) != 1 || m.SourceDir != repo {
		t.Fatal("initial engine inventory/capabilities missing")
	}
	m, _ = click(m, Create)
	m = focus(m, BranchField)
	m, _ = Update(m, Input{Kind: Paste, Text: "ui-topic"})
	m = focus(m, PathField)
	target := filepath.Join(base, "topic")
	m, _ = Update(m, Input{Kind: Paste, Text: target})
	m, effects = click(m, Preview)
	m = executeEffects(t, ctx, engine, m, effects)
	if m.Frozen == nil {
		t.Fatal("real preview did not freeze")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("preview created a checkout", err)
	}
	plan := clone(m.Frozen.Plan)
	m, effects = click(m, Apply)
	req, err := PrepareEffect(effects[0])
	if err != nil {
		t.Fatal(err)
	}
	want, err := worktree.SavedPlanRequest(plan, plan.OperationID, req.RequestID)
	if err != nil || !reflect.DeepEqual(req, want) {
		t.Fatal("UI reconstructed saved choices or apply guards")
	}
	m = executeEffects(t, ctx, engine, m, effects)
	if m.Operation == nil || m.Operation.Disposition != "succeeded" || m.Operation.Receipt == nil || m.Operation.Phases.Git.State != "succeeded" {
		t.Fatal("native create result lost")
	}
	original := clone(*m.Operation)
	m, effects = click(m, Inspect)
	m = executeEffects(t, ctx, engine, m, effects)
	if m.Inspection == nil || !m.Inspection.Historical || !reflect.DeepEqual(*m.Operation, original) {
		t.Fatal("inspection overwrote operation")
	}
	m, _ = click(m, Back)
	m, effects = click(m, Refresh)
	m = executeEffects(t, ctx, engine, m, effects)
	for i, row := range m.VisibleRows() {
		if row.Path == target {
			m.Selected = i
		}
	}
	m, effects = click(m, Open)
	m = executeEffects(t, ctx, engine, m, effects)
	if m.OpenDirectory != target || m.OpenJSON == "" || len(m.OpenJSON) > worktree.MaxResponseBytes {
		t.Fatal("standalone open result not bounded or validated")
	}
	m, _ = click(m, Back)
	m, _ = click(m, Remove)
	if m.Screen != RemoveForm {
		t.Fatal("registered checkout not removable")
	}
	m, _ = click(m, ToggleQuiescence)
	m, effects = click(m, Preview)
	m = executeEffects(t, ctx, engine, m, effects)
	if m.Frozen == nil || m.Frozen.Plan.Force || m.Frozen.Plan.CheckoutRef != m.Form.Target.CheckoutRef {
		t.Fatal("protected exact-ref review missing")
	}
	m, effects = click(m, Apply)
	m = executeEffects(t, ctx, engine, m, effects)
	if m.Operation == nil || m.Operation.Disposition != "succeeded" || m.Operation.Phases.Git.State != "succeeded" {
		t.Fatal("native removal outcome lost")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("checkout still exists", err)
	}
	if fixtureGit(t, repo, "rev-parse", "--verify", "refs/heads/ui-topic") == "" {
		t.Fatal("removal deleted branch")
	}
}

func TestControllerCloseOrInterruptDuringAdmittedApplyPreservesSummary(t *testing.T) {
	for _, exit := range []InputKind{Close, Interrupt} {
		t.Run(string(exit), func(t *testing.T) {
			base, repo, engine := ownedFixture(t)
			d := newFakeDriver()
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			unblock := cleanupController(t, d, cancel, release)
			backend := backendFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
				if req.Apply {
					entered <- ctx
					<-release
					// A cooperative cancellation request is not proof of no effects.
					// This fake backend finishes its admitted native mutation anyway.
					if exit == Interrupt {
						return engine.Handle(context.WithoutCancel(ctx), req)
					}
				}
				return engine.Handle(ctx, req)
			})
			stage := 0
			closingSeen := make(chan struct{}, 1)
			d.draw = func(m Model) error {
				if m.Closing {
					select {
					case closingSeen <- struct{}{}:
					default:
					}
					return nil
				}
				if m.Busy {
					return nil
				}
				switch stage {
				case 0:
					if m.Capabilities == nil || len(m.Page.Items) == 0 {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Create}
					stage++
				case 1:
					d.inputs <- Input{Kind: ClickField, Field: PathField}
					stage++
				case 2:
					d.inputs <- Input{Kind: Paste, Text: filepath.Join(base, "controller-topic")}
					stage++
				case 3:
					d.inputs <- Input{Kind: ClickAction, Action: Preview}
					stage++
				case 4:
					if m.Screen != Review {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Apply}
					stage++
				}
				return nil
			}
			type outcome struct {
				summary ExitSummary
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				summary, err := Run(ctx, d, backend, Options{SourceDir: repo})
				done <- outcome{summary, err}
			}()
			admitted := waitTest(t, entered)
			d.inputs <- Input{Kind: exit}
			waitTest(t, closingSeen)
			if exit == Close && admitted.Err() != nil {
				t.Fatal("normal close cancelled admitted apply")
			}
			if exit == Interrupt && !errors.Is(admitted.Err(), context.Canceled) {
				t.Fatal("semantic interrupt did not cancel the admitted context")
			}
			select {
			case <-d.finalized:
				t.Fatal("terminal finalized while apply still owned")
			default:
			}
			unblock()
			out := waitTest(t, done)
			badError := exit == Close && out.err != nil || exit == Interrupt && !errors.Is(out.err, context.Canceled)
			if badError || out.summary.Operation == nil || out.summary.Operation.Disposition != "succeeded" || out.summary.Operation.OperationID == nil || out.summary.Operation.Receipt == nil {
				t.Fatalf("admitted apply summary lost: %+v %v", out.summary, out.err)
			}
			waitTest(t, d.finalized)
		})
	}
}

func TestControllerSourceSwitchThenExitAttributesRetainedOperation(t *testing.T) {
	for _, exit := range []InputKind{Close, Interrupt} {
		t.Run(string(exit), func(t *testing.T) {
			base, repo, engine := ownedFixture(t)
			d := newFakeDriver()
			ctx, cancel := context.WithCancel(context.Background())
			cleanupController(t, d, cancel, make(chan struct{}))
			replacement := filepath.Join(base, "missing-source")
			stage := 0
			var original *worktree.Response
			d.draw = func(m Model) error {
				if m.Busy || m.Closing {
					return nil
				}
				switch stage {
				case 0:
					if m.Capabilities == nil || len(m.Page.Items) == 0 {
						return nil
					}
					d.inputs <- Input{Kind: ClickAction, Action: Create}
					d.inputs <- Input{Kind: ClickField, Field: PathField}
					d.inputs <- Input{Kind: Paste, Text: filepath.Join(base, "summary-topic")}
					d.inputs <- Input{Kind: ClickAction, Action: Preview}
					stage++
				case 1:
					if m.Screen != Review {
						return nil
					}
					// The driver maps deliberate Normal y to the same activation as mouse.
					d.inputs <- Input{Kind: ClickAction, Action: Apply}
					stage++
				case 2:
					if m.Screen != Result || m.Operation == nil {
						return nil
					}
					r := clone(*m.Operation)
					original = &r
					d.inputs <- Input{Kind: ClickAction, Action: Back}
					d.inputs <- Input{Kind: ClickField, Field: SourceField}
					d.inputs <- Input{Kind: ClearField}
					d.inputs <- Input{Kind: Paste, Text: replacement}
					d.inputs <- Input{Kind: ClickAction, Action: UseSource}
					stage++
				case 3:
					if m.SourceDir != replacement || m.LastResponse == nil || m.LastResponse.Error == nil {
						return nil
					}
					d.inputs <- Input{Kind: exit}
					stage++
				}
				return nil
			}
			type outcome struct {
				summary ExitSummary
				err     error
			}
			done := make(chan outcome, 1)
			go func() { summary, err := Run(ctx, d, engine, Options{SourceDir: repo}); done <- outcome{summary, err} }()
			out := waitTest(t, done)
			badError := exit == Close && out.err != nil || exit == Interrupt && !errors.Is(out.err, context.Canceled)
			if badError || stage != 4 || original == nil || original.Disposition != "succeeded" || out.summary.SourceDir != repo || !reflect.DeepEqual(out.summary.Operation, original) {
				t.Fatalf("retained operation attributed to the new source: %+v %v", out.summary, out.err)
			}
			waitTest(t, d.finalized)
		})
	}
}

func nativePreview(t *testing.T, ctx context.Context, backend Backend, e Effect) Completion {
	t.Helper()
	req, err := PrepareEffect(e)
	if err != nil {
		t.Fatal(err)
	}
	e.OperationID = req.OperationID
	r := backend.Handle(ctx, req)
	if r.Error != nil || r.Disposition != "preview" || r.Plan == nil {
		t.Fatalf("native preview failed: %+v", r)
	}
	data, err := json.Marshal(r.Plan)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := worktree.DecodeSavedPlan(bytes.NewReader(data))
	if err != nil {
		t.Fatal("fixture preview was not a valid complete saved plan", err)
	}
	if _, err := worktree.SavedPlanRequest(plan, plan.OperationID, "fixture-review"); err != nil {
		t.Fatal(err)
	}
	return Completion{Effect: e, Response: r}
}

func assertPreviewBinding(t *testing.T, m Model, c Completion, accept bool) {
	t.Helper()
	before := clone(m)
	n, effects := Complete(m, c)
	if !reflect.DeepEqual(before, m) || len(effects) != 0 || n.Busy || n.LastResponse == nil || !reflect.DeepEqual(*n.LastResponse, c.Response) {
		t.Fatal("preview binding mutated input or lost native evidence")
	}
	if accept {
		if n.Frozen == nil || n.Screen != Review || n.GetFocus().Action != Back {
			t.Fatal("matching native preview was not frozen", n.Message)
		}
		return
	}
	if n.Frozen != nil || n.Screen == Review || n.Message == "" {
		t.Fatal("mismatched preview authorized review")
	}
	n, effects = click(n, Apply)
	if len(effects) != 0 || n.Busy {
		t.Fatal("mismatched preview authorized apply")
	}
}

func TestNativeCreatePreviewBindsOriginalChoicesNotResolvedDefaults(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	fixtureGit(t, repo, "branch", "existing-choice", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, test := range []struct {
		name   string
		change func(*Effect)
		edit   func(*Model, *Completion)
		accept bool
	}{
		{name: "matching_omitted_branch_and_base", accept: true},
		{name: "matching_known_operation", edit: func(m *Model, c *Completion) { m.Pending.OperationID = c.Effect.OperationID }, accept: true},
		{name: "other_path", change: func(e *Effect) { e.Create.Path = filepath.Join(base, "other-path") }},
		{name: "other_branch", change: func(e *Effect) { e.Create.Branch = "other-branch" }},
		{name: "same_resolved_base_different_choice", change: func(e *Effect) { e.Create.Base = "HEAD" }},
		{name: "other_root", change: func(e *Effect) { e.Create.Path = ""; e.Create.WorktreeRoot = filepath.Join(base, "other-root") }},
		{name: "other_mode", change: func(e *Effect) { e.Create.BranchMode = "existing"; e.Create.Branch = "existing-choice" }},
		{name: "known_operation_mismatch", edit: func(m *Model, _ *Completion) { m.Pending.OperationID = "99999999-9999-4999-8999-999999999999" }},
		{name: "missing_admitted_operation", edit: func(_ *Model, c *Completion) { c.Effect.OperationID = "" }},
		{name: "wrong_response_operation", edit: func(_ *Model, c *Completion) {
			id := "99999999-9999-4999-8999-999999999999"
			c.Response.OperationID = &id
		}},
		{name: "wrong_source", edit: func(m *Model, _ *Completion) { m.SourceDir = filepath.Join(base, "other-source") }},
		{name: "damaged_digest", edit: func(_ *Model, c *Completion) { c.Response.Plan.Digest = "invalid" }},
		{name: "refused_with_valid_plan", edit: func(_ *Model, c *Completion) {
			c.Response.Disposition = "refused"
			c.Response.Error = &worktree.Error{Code: "native_refusal", Message: "retain me"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, _ := click(NewModel(Options{SourceDir: repo}), Create)
			m = focus(m, PathField)
			m, _ = Update(m, Input{Kind: Paste, Text: filepath.Join(base, "pending-create")})
			m, effects := click(m, Preview)
			e := effects[0]
			e.OperationID = "12345678-1234-4234-8234-123456789abc"
			if test.change != nil {
				test.change(&e)
			}
			// The returned plan is fully valid for its own original choices and
			// uses the SAME UUID as the pending preview, not an easy ID mismatch.
			c := nativePreview(t, ctx, engine, e)
			if test.edit != nil {
				test.edit(&m, &c)
			}
			assertPreviewBinding(t, m, c, test.accept)
			if c.Response.Error != nil {
				n, _ := Complete(m, c)
				if n.Message != "native_refusal: retain me" {
					t.Fatal("refusal overwritten by local plan validation")
				}
			}
		})
	}
}

func TestNativeRemovePreviewBindsTargetForceAndIndependentAcks(t *testing.T) {
	base, repo, engine := ownedFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	create := func(name string) worktree.Checkout {
		m, _ := click(NewModel(Options{SourceDir: repo}), Create)
		m = focus(m, PathField)
		m, _ = Update(m, Input{Kind: Paste, Text: filepath.Join(base, name)})
		m, effects := click(m, Preview)
		m = executeEffects(t, ctx, engine, m, effects)
		m, effects = click(m, Apply)
		m = executeEffects(t, ctx, engine, m, effects)
		if m.Operation == nil || m.Operation.Checkout == nil {
			t.Fatal("owned checkout creation failed")
		}
		return *m.Operation.Checkout
	}
	target, other := create("target"), create("other")
	for _, test := range []struct {
		name   string
		force  bool
		change func(*Model, *Effect)
		accept bool
	}{
		{name: "matching_protected", accept: true},
		{name: "matching_force_with_both_acks", force: true, accept: true},
		{name: "valid_force_plan_for_nonforce_preview", change: func(_ *Model, e *Effect) { e.Remove.Force = true }},
		{name: "other_registered_target", change: func(_ *Model, e *Effect) {
			e.Remove.CheckoutID = *other.CheckoutID
			e.Remove.CheckoutRef = other.CheckoutRef
			e.Remove.QuiescenceAck = &worktree.QuiescenceAck{CheckoutRef: other.CheckoutRef, Confirmed: true}
		}},
		{name: "current_target_changed", change: func(m *Model, _ *Effect) { c := clone(other); m.Form.Target = &c }},
		{name: "current_ref_changed", change: func(m *Model, _ *Effect) { m.Form.Target.CheckoutRef = "replaced-reference" }},
		{name: "quiescence_not_acknowledged", change: func(m *Model, _ *Effect) { m.Form.Quiescence = false }},
		{name: "force_without_loss_ack", force: true, change: func(m *Model, _ *Effect) { m.Form.ForceLoss = false }},
		{name: "force_state_changed", force: true, change: func(m *Model, _ *Effect) { m.Form.Force = false }},
		{name: "matching_explicit_path_selector", change: func(m *Model, e *Effect) {
			e.Remove.CheckoutID = ""
			e.Remove.Path = target.Path
			m.Pending.Remove = clone(e.Remove)
		}, accept: true},
		{name: "pending_mode_changed", change: func(m *Model, _ *Effect) { m.Pending.Remove.Mode = "unreviewed-mode" }},
		{name: "pending_ack_changed", change: func(m *Model, _ *Effect) { m.Pending.Remove.QuiescenceAck.Confirmed = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := NewModel(Options{SourceDir: repo})
			m.Page.Items = []worktree.Checkout{clone(target)}
			m, _ = click(m, Remove)
			m, _ = click(m, ToggleQuiescence)
			a := Preview
			if test.force {
				m, _ = click(m, ToggleForceLoss)
				a = ForceReview
			}
			m, effects := click(m, a)
			if len(effects) != 1 {
				t.Fatal("removal preview not admitted")
			}
			e := effects[0]
			e.OperationID = "12345678-1234-4234-8234-123456789abc"
			if test.change != nil {
				test.change(&m, &e)
			}
			c := nativePreview(t, ctx, engine, e)
			assertPreviewBinding(t, m, c, test.accept)
		})
	}
}
