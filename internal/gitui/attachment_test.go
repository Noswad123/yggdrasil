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
	"yggdrasil/internal/store"
	"yggdrasil/internal/worktree"
)

// The service always obtains genuine opaque plans. Only the public service
// boundary is fault-injected; neither core authority nor private fields are edited.
type backendAttachService struct {
	t       *testing.T
	engine  worktree.Engine
	prepare func(context.Context, worktree.DetailsSelection) (*worktree.CheckoutAttachPlan, error)
	apply   func(context.Context, *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error)
}

func (s *backendAttachService) Handle(context.Context, worktree.Request) worktree.Response {
	s.t.Error("Attach fell back to generalized Handler")
	return worktree.Response{}
}

func (s *backendAttachService) PrepareCheckoutAttach(ctx context.Context, selection worktree.DetailsSelection) (*worktree.CheckoutAttachPlan, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > readBudget {
		s.t.Error("PrepareAttach lost its read budget")
	}
	if s.prepare != nil {
		return s.prepare(ctx, selection)
	}
	return s.engine.PrepareCheckoutAttach(ctx, selection)
}

func (s *backendAttachService) ApplyCheckoutAttach(ctx context.Context, p *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 120*time.Second {
		s.t.Error("ApplyAttach lost its mutation budget")
	}
	if s.apply != nil {
		return s.apply(ctx, p)
	}
	return s.engine.ApplyCheckoutAttach(ctx, p)
}

func backendAttachWrite(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func backendAttachSelection(t *testing.T, b *Backend, source, target string) worktreebackend.Selection {
	t.Helper()
	inv, err := b.List(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	s := worktreebackend.Selection{SourceDir: inv.SourceDir, RepoID: inv.RepoID, CommonDir: inv.CommonDir}
	for _, c := range inv.Checkouts {
		if c.Path == source {
			s.SourceReference = c.Reference
		}
		if c.Path == target {
			s.Checkout = c
		}
	}
	if s.SourceReference == "" || s.Checkout.Reference == "" {
		t.Fatal("fixture selection missing physical references", s)
	}
	return s
}

func backendAttachFixture(t *testing.T) (*Backend, *backendAttachService, worktreebackend.Selection, *store.Manager) {
	t.Helper()
	root, main, linked := repositoryFixture(t)
	isolatedHomes(t, root)
	e := worktree.Engine{DataRoot: filepath.Join(root, "private"), StateRoot: filepath.Join(root, `lifecycle "reviewed"`)}
	m, err := store.New(main, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"local.env", `local/quoted "settings"`, "secrets/entry"} {
		backendAttachWrite(t, filepath.Join(main, name), "PRIVATE-CONTENTS-NOT-DISPLAYED")
	}
	for _, name := range []string{"local.env", `local/quoted "settings"`, "secrets"} {
		if err := m.Track(name); err != nil {
			t.Fatal(err)
		}
	}
	b := NewBackend(e, nil)
	selection := backendAttachSelection(t, b, main, linked)
	svc := &backendAttachService{t: t, engine: e}
	b.engine = svc
	b.normalize = func(context.Context, string) (string, error) {
		t.Error("Attach attempted raw source normalization")
		return "", errors.New("unexpected normalization")
	}
	return b, svc, selection, m
}

func backendAttachReview(t *testing.T, b *Backend, s worktreebackend.Selection) worktreebackend.Review {
	t.Helper()
	p, err := b.PrepareAttach(context.Background(), s)
	if err != nil || p.Review == nil || p.Outcome != nil {
		t.Fatalf("PrepareAttach: %+v, %v", p, err)
	}
	return p.Review
}

func backendAttachIdentity(t *testing.T, o worktreebackend.Outcome, r worktreebackend.ReviewSummary) {
	t.Helper()
	if !o.SessionLocal || o.SessionKey != r.SessionKey || o.Operation != r.Operation || o.Operation.OperationID != "" || o.Receipt != nil || o.TargetPath != r.Path || o.Action != "attach" {
		t.Fatal("lost session-local identity or invented durable receipt", o)
	}
}

func TestBackendAttachRealEngineReadOnlyReviewAndApply(t *testing.T) {
	for _, mode := range []string{"raw target", "main target", "existing namespace"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, _ := backendAttachFixture(t)
			if mode == "main target" {
				// Deliberately source this review from the linked checkout, not cwd
				// or the main checkout to which the private configuration belongs.
				s = backendAttachSelection(t, NewBackend(svc.engine, nil), s.Checkout.Path, s.SourceDir)
			}
			if mode == "existing namespace" {
				owner, err := worktree.AcquireOwner(context.Background(), svc.engine, s.SourceDir, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Dir(s.SourceDir)
			before := backendDetailsSnapshot(t, root)
			r := backendAttachReview(t, b, s)
			want := r.Summary()
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, root)) || len(b.Outcomes()) != 0 {
				t.Fatal("preview wrote files or admitted an outcome")
			}
			if want.Operation.Source != (worktreebackend.Source{SourceDir: s.SourceDir, RepoID: s.RepoID, CommonDir: s.CommonDir, Reference: s.SourceReference}) || want.Operation.OperationID != "" || !strings.HasPrefix(want.SessionKey, "attach-") || len(want.SessionKey) != len("attach-")+36 || want.Attachment == nil {
				t.Fatal("wrong source/session identity", want)
			}
			if len(want.Attachment.Paths) != 3 || want.Attachment.StateRoot != svc.engine.StateRoot || want.Attachment.InitLifecycle != (mode != "existing namespace") {
				t.Fatal("review did not include ALL configured paths and exact metadata root", want)
			}
			copy := worktreebackend.CloneReviewSummary(want)
			copy.Attachment.Paths[0].Path = "changed"
			if len(copy.Attachment.Parents) > 0 {
				copy.Attachment.Parents[0] = "changed"
			}
			copy.Warnings[0] = "changed"
			copy.Attachment.StateRoot = "/changed"
			if !reflect.DeepEqual(want, r.Summary()) {
				t.Fatal("review or CloneReviewSummary aliases attachment arrays")
			}
			display := r.Summary()
			display.Attachment.Paths[0].State = "changed"
			if len(display.Attachment.Parents) > 0 {
				display.Attachment.Parents[0] = "changed"
			}
			display.Warnings[0] = "changed"
			if !reflect.DeepEqual(want, r.Summary()) {
				t.Fatal("opaque Review.Summary aliases caller-owned arrays")
			}
			missing := 0
			for _, p := range want.Attachment.Paths {
				if p.State == "missing" {
					missing++
				}
			}
			o, err := b.Apply(context.Background(), r)
			backendAttachIdentity(t, o, want)
			if err != nil || !o.Native || o.Disposition != "succeeded" || o.Unconfirmed || o.ExitCode != 0 || o.AttachmentEffects == nil || o.AttachmentEffects.LinksCreated != missing || !o.AttachmentEffects.CoordinatorReleaseHealthy || !o.AttachmentEffects.StoreReleaseHealthy || o.AttachmentEffects.MetadataInitialized != want.Attachment.InitLifecycle {
				t.Fatalf("ApplyAttach: %+v, %v", o, err)
			}
			for _, p := range want.Attachment.Paths {
				if _, err := os.Readlink(filepath.Join(s.Checkout.Path, p.Path)); err != nil {
					t.Fatal("configured link absent", p.Path, err)
				}
			}
			exclude, err := os.ReadFile(filepath.Join(s.CommonDir, "info", "exclude"))
			if err != nil || !strings.Contains(string(exclude), "local.env") || !strings.Contains(string(exclude), "secrets") {
				t.Fatal("exclude entries missing", string(exclude), err)
			}
			if _, err := worktree.ObserveNamespace(context.Background(), svc.engine, s.SourceDir); err != nil {
				t.Fatal("lifecycle metadata absent", err)
			}
			fresh := backendAttachSelection(t, NewBackend(svc.engine, nil), s.SourceDir, s.Checkout.Path)
			if fresh.Checkout.ID != nil {
				t.Fatal("Attach invented checkout registration", fresh)
			}
			if _, err := b.Apply(context.Background(), r); err == nil || len(b.Outcomes()) != 1 {
				t.Fatal("consumed review replayed or duplicate outcome retained")
			}
			retained := b.Outcomes()
			clone := worktreebackend.CloneOutcome(retained[0])
			clone.AttachmentEffects.LinksCreated = 99
			clone.Phases.Attachment = "changed"
			clone.Warnings[0] = "changed"
			o.AttachmentEffects.LinksCreated = 98
			if !reflect.DeepEqual(retained, b.Outcomes()) {
				t.Fatal("CloneOutcome or returned outcome aliases retained effects")
			}
			encoded, _ := json.Marshal(b.Outcomes())
			if strings.Contains(string(encoded), "PRIVATE-CONTENTS-NOT-DISPLAYED") {
				t.Fatal("session outcome exposed private contents", string(encoded))
			}
		})
	}
}

func TestBackendAttachAuthorityAndNoFallback(t *testing.T) {
	b, svc, s, _ := backendAttachFixture(t)
	r := backendAttachReview(t, b, s)
	var typedNil *attachReview
	for _, foreign := range []worktreebackend.Review{nil, typedNil, displayReview{}} {
		if _, err := b.Apply(context.Background(), foreign); err == nil {
			t.Fatal("foreign/typed nil review accepted")
		}
	}
	if _, err := NewBackend(svc.engine, nil).Apply(context.Background(), r); err == nil {
		t.Fatal("foreign owner accepted")
	}
	for _, engine := range []Handler{nil, handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Error("missing Attach capability fell back to Handler")
		return worktree.Response{}
	})} {
		other := NewBackend(engine, b.normalize)
		if p, err := other.PrepareAttach(context.Background(), s); err == nil || p.Review != nil {
			t.Fatal("unavailable capability admitted", p, err)
		}
	}
	if len(b.Outcomes()) != 0 {
		t.Fatal("invalid authority admitted outcomes")
	}
}

func TestBackendAttachRefusesSelectionAndReviewedDrift(t *testing.T) {
	for _, mode := range []string{"source reference", "target reference", "optional ID", "target", "config", "exclude", "parent", "source physical", "managed preview", "managed apply"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, m := backendAttachFixture(t)
			switch mode {
			case "source reference":
				s.SourceReference = "replaced"
			case "target reference":
				s.Checkout.Reference = "replaced"
			case "optional ID":
				id := "not-registered"
				s.Checkout.ID = &id
			case "managed preview":
				backendAttachWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "managed marker")
			}
			if mode == "source reference" || mode == "target reference" || mode == "optional ID" || mode == "managed preview" {
				before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
				if p, err := b.PrepareAttach(context.Background(), s); err == nil || p.Review != nil || len(b.Outcomes()) != 0 {
					t.Fatal("stale identity/managed hook admitted", p, err)
				}
				if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
					t.Fatal("refused preparation wrote files")
				}
				return
			}
			r := backendAttachReview(t, b, s)
			switch mode {
			case "target":
				backendAttachWrite(t, filepath.Join(s.Checkout.Path, "local.env"), "ordinary existing target")
			case "config":
				backendAttachWrite(t, filepath.Join(s.SourceDir, "new.env"), "private new value")
				if err := m.Track("new.env"); err != nil {
					t.Fatal(err)
				}
			case "exclude":
				backendAttachWrite(t, filepath.Join(s.CommonDir, "info", "exclude"), "# changed after review\n")
			case "parent":
				if err := os.Mkdir(filepath.Join(s.Checkout.Path, "local"), 0700); err != nil {
					t.Fatal(err)
				}
			case "source physical":
				if err := os.Rename(s.SourceDir, s.SourceDir+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(s.SourceDir, 0700); err != nil {
					t.Fatal(err)
				}
			case "managed apply":
				backendAttachWrite(t, filepath.Join(s.CommonDir, "hooks", ".ygg-post-checkout.json"), "managed marker")
			}
			o, err := b.Apply(context.Background(), r)
			backendAttachIdentity(t, o, r.Summary())
			if err == nil || !o.Native || o.Disposition != "refused" || o.AttachmentEffects == nil || o.AttachmentEffects.MetadataInitialized || o.AttachmentEffects.MetadataUnconfirmed || o.AttachmentEffects.AttachmentAttempted || len(b.Outcomes()) != 1 {
				t.Fatal("drift escaped native refusal", o, err)
			}
			assertAbsent(t, svc.engine.StateRoot)
		})
	}
}

func backendAttachSuccess(p worktree.CheckoutAttachSummary) worktree.CheckoutAttachResult {
	r := worktree.CheckoutAttachResult{Selection: p.Selection, Disposition: "succeeded", MetadataInitialized: p.InitLifecycle, AttachmentAttempted: true, AttachmentOutcome: "already_attached", ReleaseHealthy: true}
	r.Attachment.ReleaseHealthy = true
	for _, path := range p.Paths {
		if path.State == "missing" {
			r.Attachment.LinksCreated++
		}
	}
	r.Attachment.Changed = r.Attachment.LinksCreated != 0 || p.ExcludeChanged || len(p.Parents) != 0
	if r.Attachment.Changed {
		r.AttachmentOutcome = "succeeded"
	}
	return r
}

func TestAttachEndActionEvidence(t *testing.T) {
	plan := worktree.CheckoutAttachSummary{Selection: worktree.DetailsSelection{SourceDir: "/source", Path: "/target"}, InitLifecycle: true, Paths: []worktree.CheckoutAttachPath{{Path: "env", Kind: "file", State: "missing"}, {Path: "dir", Kind: "directory", State: "missing"}, {Path: "existing", Kind: "file", State: "linked"}}}
	good := backendAttachSuccess(plan)
	if !validAttachEnd(plan, good, nil) {
		t.Fatal("valid successful evidence refused")
	}
	for name, corrupt := range map[string]func(*worktree.CheckoutAttachResult){
		"wrong selection":               func(r *worktree.CheckoutAttachResult) { r.Selection.Path = "/elsewhere" },
		"negative count":                func(r *worktree.CheckoutAttachResult) { r.Attachment.LinksCreated = -1 },
		"incomplete count":              func(r *worktree.CheckoutAttachResult) { r.Attachment.LinksCreated-- },
		"excess count":                  func(r *worktree.CheckoutAttachResult) { r.Attachment.LinksCreated++ },
		"unchanged links":               func(r *worktree.CheckoutAttachResult) { r.Attachment.Changed = false },
		"metadata omitted":              func(r *worktree.CheckoutAttachResult) { r.MetadataInitialized = false },
		"metadata uncertain":            func(r *worktree.CheckoutAttachResult) { r.MetadataUnconfirmed = true },
		"coordinator release":           func(r *worktree.CheckoutAttachResult) { r.ReleaseHealthy = false },
		"store release":                 func(r *worktree.CheckoutAttachResult) { r.Attachment.ReleaseHealthy = false },
		"error code":                    func(r *worktree.CheckoutAttachResult) { r.ErrorCode = "checkout_attach_blocked" },
		"not attempted":                 func(r *worktree.CheckoutAttachResult) { r.AttachmentAttempted = false },
		"already attached with changes": func(r *worktree.CheckoutAttachResult) { r.AttachmentOutcome = "already_attached" },
	} {
		t.Run(name, func(t *testing.T) {
			r := good
			corrupt(&r)
			if validAttachEnd(plan, r, nil) {
				t.Fatal("contradictory success accepted", r)
			}
		})
	}
	if validAttachEnd(plan, good, errors.New("error despite success")) {
		t.Fatal("success with error accepted")
	}
	blocked := errors.New("private failure")
	for _, disposition := range []string{"refused", "partial", "unknown"} {
		r := worktree.CheckoutAttachResult{Selection: plan.Selection, Disposition: disposition, ReleaseHealthy: true, AttachmentOutcome: "not_attempted", ErrorCode: "checkout_attach_blocked", MetadataInitialized: disposition == "partial"}
		if !validAttachEnd(plan, r, blocked) || validAttachEnd(plan, r, nil) {
			t.Fatal("valid failure or required error mishandled", r)
		}
		if disposition != "unknown" {
			bad := r
			bad.AttachmentAttempted, bad.AttachmentOutcome = true, "failed"
			bad.Attachment = worktree.AttachmentEffects{Changed: true, LinksCreated: 1, ReleaseHealthy: true}
			if validAttachEnd(plan, bad, blocked) {
				t.Fatal("refused/partial claimed permanent link effects", bad)
			}
		}
		if disposition == "refused" {
			r.MetadataInitialized = true
			if validAttachEnd(plan, r, blocked) {
				t.Fatal("refused claimed permanent metadata")
			}
			r.MetadataInitialized, r.MetadataUnconfirmed = false, true
			if validAttachEnd(plan, r, blocked) {
				t.Fatal("refused claimed uncertain metadata")
			}
		}
		if disposition == "partial" {
			r.MetadataInitialized = false
			if validAttachEnd(plan, r, blocked) {
				t.Fatal("partial lacked confirmed metadata")
			}
		}
	}
	withoutInit := plan
	withoutInit.InitLifecycle = false
	if validAttachEnd(withoutInit, good, nil) {
		t.Fatal("success initialized unreviewed metadata")
	}
	unknown := good
	unknown.Disposition, unknown.ErrorCode, unknown.ReleaseHealthy = "unknown", "checkout_attach_blocked", false
	if !validAttachEnd(plan, unknown, blocked) {
		t.Fatal("unknown discarded confirmed completed attachment facts")
	}
	for name, corrupt := range map[string]func(*worktree.CheckoutAttachResult){
		"already attached with changed links": func(r *worktree.CheckoutAttachResult) {
			r.AttachmentOutcome, r.Attachment.LinksCreated = "already_attached", 1
		},
		"already attached despite missing review": func(r *worktree.CheckoutAttachResult) {
			r.AttachmentOutcome, r.Attachment.Changed, r.Attachment.LinksCreated = "already_attached", false, 0
		},
		"incomplete succeeded count":               func(r *worktree.CheckoutAttachResult) { r.Attachment.LinksCreated-- },
		"successful phase unhealthy store release": func(r *worktree.CheckoutAttachResult) { r.Attachment.ReleaseHealthy = false },
		"failed phase changed effects":             func(r *worktree.CheckoutAttachResult) { r.AttachmentOutcome = "failed" },
	} {
		t.Run("unknown/"+name, func(t *testing.T) {
			r := unknown
			corrupt(&r)
			if validAttachEnd(plan, r, blocked) {
				t.Fatal("overall unknown excused contradictory attachment phase facts", r)
			}
		})
	}
	partialStore := unknown
	partialStore.AttachmentOutcome, partialStore.Attachment.LinksCreated = "unknown", 1
	if !validAttachEnd(plan, partialStore, blocked) {
		t.Fatal("valid uncertain store facts were lost")
	}
	unknown.MetadataInitialized, unknown.MetadataUnconfirmed = false, true
	if !validAttachEnd(plan, unknown, blocked) || validAttachEnd(withoutInit, unknown, blocked) {
		t.Fatal("uncertain metadata did not require reviewed initialization")
	}
	for _, mode := range []string{"unchanged", "exclude", "parents"} {
		p := worktree.CheckoutAttachSummary{Paths: []worktree.CheckoutAttachPath{{Path: "env", State: "linked"}}}
		p.ExcludeChanged = mode == "exclude"
		if mode == "parents" {
			p.Parents = []string{"parent"}
		}
		r := backendAttachSuccess(p)
		if !validAttachEnd(p, r, nil) {
			t.Fatal("action-appropriate no-link evidence refused", mode, r)
		}
		r.Attachment.Changed = !r.Attachment.Changed
		if validAttachEnd(p, r, nil) {
			t.Fatal("changed flag did not match review", mode)
		}
	}
}

func TestBackendAttachInjectedResultsCancellationAndSanitization(t *testing.T) {
	const secret = "PRIVATE-ERROR-/operator/secret.env\x1b[31m"
	for _, mode := range []string{"success after cancel", "refused", "partial after cancel", "unknown after cancel", "contradiction", "raw error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, _ := backendAttachFixture(t)
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), struct{}{}, "caller-marker"))
			defer cancel()
			svc.apply = func(native context.Context, p *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error) {
				if native.Value(struct{}{}) != "caller-marker" {
					t.Error("lost caller context")
				}
				if mode == "panic" {
					panic(secret)
				}
				r := backendAttachSuccess(p.Summary())
				if strings.Contains(mode, "after cancel") {
					cancel()
				}
				switch mode {
				case "success after cancel":
					return r, nil
				case "contradiction":
					r.Attachment.LinksCreated = 0
					return r, nil
				case "raw error":
					return worktree.CheckoutAttachResult{}, errors.New(secret)
				case "refused", "partial after cancel":
					r.Disposition = "refused"
					r.MetadataInitialized = mode == "partial after cancel"
					if r.MetadataInitialized {
						r.Disposition = "partial"
					}
					r.AttachmentAttempted, r.AttachmentOutcome, r.Attachment = false, "not_attempted", worktree.AttachmentEffects{}
				case "unknown after cancel":
					r.Disposition, r.ReleaseHealthy = "unknown", false
				}
				r.ErrorCode = "checkout_attach_blocked"
				return r, errors.New(secret)
			}
			r := backendAttachReview(t, b, s)
			o, err := b.Apply(ctx, r)
			backendAttachIdentity(t, o, r.Summary())
			invalid := mode == "contradiction" || mode == "raw error" || mode == "panic"
			if invalid {
				if err == nil || o.Native || !o.Unconfirmed || o.Disposition != "unknown" || o.ExitCode == 0 {
					t.Fatal("invalid result claimed native evidence", o, err)
				}
			} else if !o.Native || o.AttachmentEffects == nil || (o.ExitCode == 0) != (mode == "success after cancel") {
				t.Fatal("validated facts discarded after cancellation", o, err)
			}
			if mode == "unknown after cancel" && (!o.Unconfirmed || !o.AttachmentEffects.MetadataInitialized || o.AttachmentEffects.LinksCreated != 3 || o.Disposition == "succeeded") {
				t.Fatal("unknown lost confirmed facts or became success", o)
			}
			encoded, _ := json.Marshal(b.Outcomes())
			if strings.Contains(string(encoded), "PRIVATE-ERROR") || strings.Contains(fmt.Sprint(err), "PRIVATE-ERROR") {
				t.Fatal("raw private error escaped adapter", o, err)
			}
			if len(b.Outcomes()) != 1 || !reflect.DeepEqual(o, b.Outcomes()[0]) {
				t.Fatal("outcome not retained")
			}
			// A panic must reset b.applying without erasing earlier uncertainty.
			svc.apply = func(_ context.Context, p *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error) {
				return backendAttachSuccess(p.Summary()), nil
			}
			next := backendAttachReview(t, b, s)
			if next.Summary().SessionKey == r.Summary().SessionKey {
				t.Fatal("new review reused session identity")
			}
			if later, err := b.Apply(context.Background(), next); err != nil || later.Disposition != "succeeded" || len(b.Outcomes()) != 2 || !reflect.DeepEqual(b.Outcomes()[0], o) {
				t.Fatal("later success lost earlier outcome or next capacity", later, err)
			}
		})
	}
}

func TestBackendAttachPrepareCancellationAndPrivateErrors(t *testing.T) {
	for _, mode := range []string{"before", "after", "raw error", "panic", "nil plan"} {
		t.Run(mode, func(t *testing.T) {
			b, svc, s, _ := backendAttachFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "before" {
				cancel()
			}
			calls := 0
			svc.prepare = func(native context.Context, selection worktree.DetailsSelection) (*worktree.CheckoutAttachPlan, error) {
				calls++
				if mode == "panic" {
					panic("PRIVATE-ERROR")
				}
				if mode == "raw error" {
					return nil, errors.New("PRIVATE-ERROR")
				}
				if mode == "nil plan" {
					return nil, nil
				}
				p, err := svc.engine.PrepareCheckoutAttach(native, selection)
				cancel()
				return p, err
			}
			before := backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))
			p, err := b.PrepareAttach(ctx, s)
			if err == nil || p.Review != nil || p.Outcome != nil || len(b.Outcomes()) != 0 || strings.Contains(err.Error(), "PRIVATE-ERROR") {
				t.Fatal("failed/cancelled preview published or leaked", p, err)
			}
			if (mode == "before" || mode == "after") && !errors.Is(err, context.Canceled) {
				t.Fatal("known context error lost", err)
			}
			if mode == "before" && calls != 0 {
				t.Fatal("cancelled preparation dispatched")
			}
			if !reflect.DeepEqual(before, backendDetailsSnapshot(t, filepath.Dir(s.SourceDir))) {
				t.Fatal("failed preparation wrote files")
			}
		})
	}
}

func TestBackendAttachRegisteredTargetAndDetachedSummaryID(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	created, err := b.Apply(context.Background(), createReview(t, b, source, "attach-registered"))
	if err != nil || created.Receipt == nil {
		t.Fatal(created, err)
	}
	m, err := store.New(source.SourceDir, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	backendAttachWrite(t, filepath.Join(source.SourceDir, "local.env"), "private fixture")
	if err := m.Track("local.env"); err != nil {
		t.Fatal(err)
	}
	s := backendAttachSelection(t, b, source.SourceDir, created.Receipt.Path)
	if s.Checkout.ID == nil {
		t.Fatal("fixture did not register target")
	}
	b.engine = &backendAttachService{t: t, engine: e}
	r := backendAttachReview(t, b, s)
	wantID := *s.Checkout.ID
	*s.Checkout.ID = "caller mutation"
	if r.Summary().CheckoutID != wantID || r.Summary().Attachment.InitLifecycle {
		t.Fatal("review aliases optional selection ID or forgot existing namespace")
	}
	o, err := b.Apply(context.Background(), r)
	if err != nil || o.Disposition != "succeeded" || o.AttachmentEffects.MetadataInitialized {
		t.Fatal("registered attachment failed", o, err)
	}
	if o.Operation.OperationID != "" || o.Receipt != nil {
		t.Fatal("registered target turned Attach into durable operation", o)
	}
}

func TestBackendAttachLeavesDefaultCreateRemoveUnchanged(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	r := createReview(t, b, source, "ordinary-lifecycle-defaults")
	if r.Summary().Attachment != nil || r.Summary().SessionKey != "" || r.Summary().Operation.OperationID == "" {
		t.Fatal("ordinary create acquired attachment-only identity", r.Summary())
	}
	created, err := b.Apply(context.Background(), r)
	if err != nil || created.Receipt == nil || created.Phases == nil || created.Phases.Attachment != "unconfigured" || created.SessionLocal || created.AttachmentEffects != nil {
		t.Fatal("default create changed", created, err)
	}
	s := backendAttachSelection(t, b, source.SourceDir, created.Receipt.Path)
	p, err := b.PrepareRemove(context.Background(), s, worktreebackend.RemoveOptions{Quiescent: true})
	if err != nil || p.Review == nil || p.Review.Summary().Attachment != nil || p.Review.Summary().SessionKey != "" {
		t.Fatal("ordinary remove acquired attachment-only review", p, err)
	}
	removed, err := b.Apply(context.Background(), p.Review)
	if err != nil || removed.Receipt == nil || removed.Disposition != "succeeded" || removed.Phases == nil || removed.Phases.Attachment != "not_attempted" || removed.SessionLocal || removed.AttachmentEffects != nil || len(b.Outcomes()) != 2 {
		t.Fatal("default remove changed", removed, err)
	}
	assertAbsent(t, e.DataRoot)
	if !strings.Contains(gitFixture(t, source.SourceDir, "branch", "--list", "ordinary-lifecycle-defaults"), "ordinary-lifecycle-defaults") {
		t.Fatal("ordinary removal deleted its branch")
	}
}

func TestBackendAttachSharedSessionBusyAndCapacity(t *testing.T) {
	b, e, source := lifecycleFixture(t)
	// Prepare ordinary create/remove before private configuration exists. This
	// also guards their default attachment phases against Attach integration.
	created, err := b.Apply(context.Background(), createReview(t, b, source, "attach-session-removable"))
	if err != nil || created.Receipt == nil || created.Phases == nil || created.Phases.Attachment != "unconfigured" || created.SessionLocal || created.SessionKey != "" || created.AttachmentEffects != nil {
		t.Fatal(created, err)
	}
	removeSelection := backendAttachSelection(t, b, source.SourceDir, created.Receipt.Path)
	remove, err := b.PrepareRemove(context.Background(), removeSelection, worktreebackend.RemoveOptions{Quiescent: true})
	if err != nil || remove.Review == nil {
		t.Fatalf("remove preparation: %+v outcome=%+v error=%v", remove, remove.Outcome, err)
	}
	create := createReview(t, b, source, "attach-session-next")
	m, err := store.New(source.SourceDir, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	backendAttachWrite(t, filepath.Join(source.SourceDir, "local.env"), "private fixture")
	if err := m.Track("local.env"); err != nil {
		t.Fatal(err)
	}
	s := backendAttachSelection(t, b, source.SourceDir, filepath.Join(filepath.Dir(source.SourceDir), "linked"))
	svc := &backendAttachService{t: t, engine: e}
	b.engine = svc
	attach := backendAttachReview(t, b, s)
	second := backendAttachReview(t, b, s)
	entered, release := make(chan struct{}), make(chan struct{})
	svc.apply = func(_ context.Context, p *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error) {
		close(entered)
		<-release
		return backendAttachSuccess(p.Summary()), nil
	}
	session := worktreebackend.NewSession(context.Background(), b)
	// Register join/cleanup before launching the owned worker, even on Fatal.
	released := false
	t.Cleanup(func() {
		if !released {
			close(release)
		}
		session.Cancel()
		session.Wait()
	})
	if err := session.Admit(attach, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not dispatch attachment")
	}
	for _, r := range []worktreebackend.Review{second, create, remove.Review} {
		if err := session.Admit(r, nil); !errors.Is(err, worktreebackend.ErrSessionBusy) {
			t.Fatal("session did not share busy ownership", err)
		}
		if _, err := b.Apply(context.Background(), r); err == nil {
			t.Fatal("root did not share busy ownership")
		}
	}
	if p, err := b.PrepareAttach(context.Background(), s); err == nil || p.Review != nil {
		t.Fatal("busy root prepared another Attach")
	}
	close(release)
	released = true
	session.Wait()
	if err := session.Admit(attach, nil); !errors.Is(err, worktreebackend.ErrReviewConsumed) {
		t.Fatal("session replayed attachment identity", err)
	}
	if len(session.Outcomes()) != 1 || len(b.Outcomes()) != 2 {
		t.Fatal("session/root lost outcome")
	}
	// Root admission capacity is common across all three actions, not a new
	// attachment-only bucket; rejection must not consume the waiting reviews.
	b.mu.Lock()
	for len(b.outcomes) < worktreebackend.MaxSessionOutcomes {
		b.outcomes = append(b.outcomes, worktreebackend.CloneOutcome(b.outcomes[0]))
	}
	b.mu.Unlock()
	for _, r := range []worktreebackend.Review{second, create, remove.Review} {
		if _, err := b.Apply(context.Background(), r); err == nil {
			t.Fatal("full root admitted lifecycle effect")
		}
	}
	if p, err := b.PrepareAttach(context.Background(), s); err == nil || p.Review != nil || len(b.Outcomes()) != worktreebackend.MaxSessionOutcomes {
		t.Fatal("capacity did not bound attachment preparation/reporting")
	}
}

func TestBackendAttachExistingSessionOutcomeCapacity(t *testing.T) {
	b, svc, s, _ := backendAttachFixture(t)
	calls := 0
	svc.apply = func(_ context.Context, p *worktree.CheckoutAttachPlan) (worktree.CheckoutAttachResult, error) {
		calls++
		return backendAttachSuccess(p.Summary()), nil
	}
	session := worktreebackend.NewSession(context.Background(), b)
	t.Cleanup(func() { session.Cancel(); session.Wait() })
	// Prepare the spare while the root still has capacity. Distinct real reviews
	// must not collide merely because their durable OperationIDs are all empty.
	spare := backendAttachReview(t, b, s)
	for i := 0; i < worktreebackend.MaxSessionOutcomes; i++ {
		r := backendAttachReview(t, b, s)
		if err := session.Admit(r, nil); err != nil {
			t.Fatalf("review %d collided or exhausted capacity early: %v", i, err)
		}
		session.Wait()
	}
	if err := session.Admit(spare, nil); !errors.Is(err, worktreebackend.ErrSessionCapacity) {
		t.Fatal("existing Session did not bound attachment outcomes", err)
	}
	if calls != worktreebackend.MaxSessionOutcomes || len(session.Outcomes()) != calls || len(b.Outcomes()) != calls {
		t.Fatal("session dispatched beyond capacity or lost evidence", calls)
	}
	copy := session.Outcomes()
	copy[0].AttachmentEffects.LinksCreated = 99
	if session.Outcomes()[0].AttachmentEffects.LinksCreated == 99 || b.Outcomes()[0].AttachmentEffects.LinksCreated == 99 {
		t.Fatal("session outcome aliases attachment effects")
	}
}
