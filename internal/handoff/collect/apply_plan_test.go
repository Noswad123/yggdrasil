//go:build linux || darwin

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/start"
	"yggdrasil/internal/worktree"
)

// Real lifecycle ownership, Git, Retain and body reads; only the historical
// Start opener is substituted, as in the recovery-reader fixtures.
func applyEngineFixture(t *testing.T, kind string) (ApplyInputs, applyDeps, ApplyPlan) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	in, base, cd, _ := collectFixture(t)
	collectGit(t, in.Profile.SourceDir, "init", "-b", "main")
	collectGit(t, in.Profile.SourceDir, "add", "--", "a.txt", "d.txt", "mode.txt")
	collectGit(t, in.Profile.SourceDir, "-c", "commit.gpgsign=false", "commit", "-m", "apply fixture")
	for _, p := range []string{"a.txt", "d.txt", "mode.txt"} {
		if err := os.Remove(filepath.Join(in.LocalReady.WorktreePath, p)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(in.LocalReady.WorktreePath); err != nil {
		t.Fatal(err)
	}
	e := worktree.Engine{StateRoot: in.Profile.LifecycleStateRoot, DataRoot: in.Profile.LifecycleDataRoot}
	params, _ := json.Marshal(worktree.CreateParams{BranchMode: "new", Branch: "apply-fixture", Path: in.LocalReady.WorktreePath, Base: "HEAD"})
	preview := e.Handle(context.Background(), worktree.Request{Version: worktree.Version, RequestID: "apply-fixture-review", Action: "create", SourceDir: in.Profile.SourceDir, OperationID: in.OperationID, Params: params})
	if preview.Error != nil || preview.Plan == nil {
		t.Fatalf("create preview: %+v", preview)
	}
	req, err := worktree.SavedPlanRequest(*preview.Plan, in.OperationID, "apply-fixture-create")
	if err != nil {
		t.Fatal(err)
	}
	created := e.Handle(context.Background(), req)
	if created.Error != nil || created.Receipt == nil || created.Checkout == nil {
		t.Fatalf("create: %+v", created)
	}
	rc := created.Receipt
	proof := start.CheckoutProof{RepoID: rc.RepoID, NamespaceID: rc.NamespaceID, CheckoutID: rc.CheckoutID, CheckoutRef: rc.CheckoutRef, Path: created.Checkout.Path, Branch: created.Checkout.Branch, BaseCommit: created.Checkout.Head}
	open := cd.openReady
	cd.openReady = func(ctx context.Context, p start.Profile, id string, r start.LocalResult, ack bool) (*start.ReadyInspection, error) {
		ready, err := open(ctx, p, id, r, ack)
		if ready != nil {
			ready.Checkout = proof
		}
		return ready, err
	}
	cd.discover = worktree.Discover
	cd.registry = worktree.ObserveRegistry
	if kind == "parents" {
		for i := range in.Collection.Files {
			if in.Collection.Files[i].Path == "m.txt" {
				in.Collection.Files[i].Path = "nested/child/m.txt"
			}
		}
		for i := range in.Collection.Changes {
			if in.Collection.Changes[i].Path == "m.txt" {
				in.Collection.Changes[i].Path = "nested/child/m.txt"
			}
		}
		in.Policy.Paths = append(in.Policy.Paths, "nested/child/m.txt")
		sort.Slice(in.Collection.Files, func(i, j int) bool { return in.Collection.Files[i].Path < in.Collection.Files[j].Path })
		sort.Slice(in.Collection.Changes, func(i, j int) bool { return in.Collection.Changes[i].Path < in.Collection.Changes[j].Path })
		sort.Strings(in.Policy.Paths)
	}
	if kind == "zero" {
		in.Collection.Files = append([]handoff.File{}, base.Files...)
		in.Collection.Changes = []handoff.Change{}
	}
	pd, _ := in.Policy.Digest(in.Profile)
	spec := RecoverySpec{base, in.Collection, handoff.Approval{Approved: true, Digest: pd, Paths: in.Policy.Paths}}
	manifest, err := ReturnExport(spec)
	if err != nil {
		t.Fatal(err)
	}
	rr, err := Retain(context.Background(), in.RecoveryRoot, spec, io.NopCloser(bytes.NewReader(collectEncode(t, manifest))))
	if err != nil {
		t.Fatal(err)
	}
	saved := recoveryOpenSaved(t, in, base, "nil-review")
	saved.Recovery = &rr
	a := ApplyInputs{Profile: in.Profile, OperationID: in.OperationID, CaptureID: in.Collection.CaptureID, LocalReady: in.LocalReady, Policy: in.Policy, RecoveryRoot: in.RecoveryRoot, CollectResult: saved}
	d := defaultApplyDeps()
	d.review.collect = cd
	d.review.open = func(ctx context.Context, in ApplyInputs, l, r bool) (*RecoveryInspection, error) {
		return openRecovery(ctx, in, l, r, recoveryOpenDeps{cd.openReady, recoveryDefaultIO()})
	}
	plan, err := reviewApply(context.Background(), a, true, true, true, d.review)
	if err != nil {
		t.Fatal(err)
	}
	return a, d, plan
}

func applyTestApproval(p ApplyPlan) ApplyApproval {
	return ApplyApproval{Confirmed: true, AcknowledgedLocalReady: true, AcknowledgedRecovery: true, Quiescent: true, PlanDigest: p.Digest}
}

func TestApplyPlanClosedRoundTrip(t *testing.T) {
	_, _, p := applyEngineFixture(t, "parents")
	plain, _ := json.Marshal(p)
	envelope, _ := json.Marshal(map[string]any{"contract": "ygg.handoff.apply-cli.v1", "version": 1, "disposition": "review_only", "warning": applyWarning, "plan": p, "result": nil, "error": nil})
	for _, b := range [][]byte{plain, envelope} {
		got, err := DecodeApplyPlan(bytes.NewReader(b))
		if err != nil || !reflect.DeepEqual(got, p) {
			t.Fatal("roundtrip", err)
		}
	}
	for _, b := range [][]byte{
		bytes.Replace(plain, []byte(`"before":null`), []byte(`"before":{}`), 1),
		bytes.Replace(plain, []byte(`"steps":`), []byte(`"Steps":`), 1),
		bytes.Replace(plain, []byte(`"warnings":`), []byte(`"warnings":null,"extra":`), 1),
		bytes.Replace(envelope, []byte(`"result":null,`), nil, 1),
		append(append([]byte{}, plain...), plain...),
	} {
		if _, err := DecodeApplyPlan(bytes.NewReader(b)); err == nil {
			t.Fatal("accepted malformed plan")
		}
	}
	if _, err := DecodeApplyPlan(strings.NewReader(strings.Repeat(" ", MaxApplyBytes+1))); !errors.Is(err, ErrBounds) {
		t.Fatal(err)
	}
}

func TestApplyPublicGateAndConsentArePure(t *testing.T) {
	in, _, p := applyEngineFixture(t, "")
	// Make every backend unavailable after obtaining a genuine validated plan.
	if err := os.Rename(in.LocalReady.WorktreePath, in.LocalReady.WorktreePath+"-held"); err != nil {
		t.Fatal(err)
	}
	r, err := Apply(context.Background(), in, p, applyTestApproval(p))
	if !errors.Is(err, ErrApplyQualification) || r.Disposition != "qualification_blocked" || r.Source != "not_attempted" {
		t.Fatal(r, err)
	}
	if _, err := os.Lstat(p.JournalDirectory); !os.IsNotExist(err) {
		t.Fatal("public gate created fence", err)
	}
	for i := 0; i < 5; i++ {
		a := applyTestApproval(p)
		switch i {
		case 0:
			a.Confirmed = false
		case 1:
			a.AcknowledgedLocalReady = false
		case 2:
			a.AcknowledgedRecovery = false
		case 3:
			a.Quiescent = false
		case 4:
			a.PlanDigest = strings.Repeat("0", 64)
		}
		if _, err := Apply(context.Background(), in, p, a); err == nil || errors.Is(err, ErrApplyQualification) {
			t.Fatal("admitted invalid consent", err)
		}
	}
	in.Policy.Revision++
	if _, err := Apply(context.Background(), in, p, applyTestApproval(p)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

func TestApplyReviewAcknowledgmentsBeforeDependencies(t *testing.T) {
	in, _, _ := applyEngineFixture(t, "")
	d := defaultApplyReviewDeps()
	d.open = func(context.Context, ApplyInputs, bool, bool) (*RecoveryInspection, error) {
		t.Fatal("unacknowledged recovery access")
		return nil, ErrRequest
	}
	for _, a := range [][3]bool{{false, true, true}, {true, false, true}, {true, true, false}} {
		p, err := reviewApply(context.Background(), in, a[0], a[1], a[2], d)
		if !errors.Is(err, ErrApplyApproval) || p.Contract != "" {
			t.Fatal(p, err)
		}
	}
}

func TestApplyEngineMutationAndReplayFence(t *testing.T) {
	for _, kind := range []string{"", "parents", "zero"} {
		t.Run(kind, func(t *testing.T) {
			in, d, p := applyEngineFixture(t, kind)
			collectWrite(t, filepath.Join(p.Source.Path, "unrelated.txt"), []byte("staged"))
			collectGit(t, p.Source.Path, "add", "--", "unrelated.txt")
			collectWrite(t, filepath.Join(p.Source.Path, "unrelated.txt"), []byte("unstaged"))
			index := collectGit(t, p.Source.Path, "rev-parse", "--path-format=absolute", "--git-path", "index")
			before, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			beforeStat, err := os.Lstat(index)
			if err != nil {
				t.Fatal(err)
			}
			// Unrelated dirty state is not part of the apply selection or its digest.
			r, err := applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
			if err != nil || r.Source != "applied" || r.Disposition != "applied" {
				t.Fatal(r, err)
			}
			for _, dir := range p.Directories {
				info, err := os.Lstat(filepath.Join(p.Source.Path, dir))
				if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
					t.Fatal("new directory mode", dir, err)
				}
			}
			for _, s := range p.Steps {
				if s.After == nil {
					if _, err := os.Lstat(filepath.Join(p.Source.Path, s.Path)); !os.IsNotExist(err) {
						t.Fatal(s.Path, err)
					}
					continue
				}
				b, err := os.ReadFile(filepath.Join(p.Source.Path, s.Path))
				if err != nil || handoff.VerifyContent(*s.After, b) != nil {
					t.Fatal(s.Path, err)
				}
				info, err := os.Lstat(filepath.Join(p.Source.Path, s.Path))
				if err != nil {
					t.Fatal(err)
				}
				want := os.FileMode(0644)
				if s.Before == nil {
					want = 0600
				}
				if s.After.Mode == handoff.Executable {
					if s.Before == nil {
						want = 0700
					} else {
						want = 0755
					}
				}
				if info.Mode().Perm() != want {
					t.Fatal("mode", s.Path, info.Mode(), want)
				}
			}
			after, err := os.ReadFile(index)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("index changed", err)
			}
			afterStat, err := os.Lstat(index)
			if err != nil || collectStatIdentity(beforeStat) != collectStatIdentity(afterStat) {
				t.Fatal("index refreshed", err)
			}
			unrelated, err := os.ReadFile(filepath.Join(p.Source.Path, "unrelated.txt"))
			if err != nil || string(unrelated) != "unstaged" {
				t.Fatal("unrelated edit changed", err)
			}
			// Direct journal reopening refuses any existing fence independently of
			// current source contents, so changed captures cannot bypass the op key.
			if j, err := newApplyJournal(context.Background(), in, p); j != nil || !errors.Is(err, ErrApplyExisting) {
				t.Fatal(j, err)
			}
		})
	}
}

func TestApplyEngineGlobalConflictBeforeJournalOrOwner(t *testing.T) {
	for _, kind := range []string{"content", "symlink", "mode", "stage"} {
		t.Run(kind, func(t *testing.T) {
			in, d, p := applyEngineFixture(t, "parents")
			switch kind {
			case "content":
				collectWrite(t, filepath.Join(p.Source.Path, "a.txt"), []byte("local"))
			case "mode":
				if err := os.Chmod(filepath.Join(p.Source.Path, "mode.txt"), 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("a.txt", filepath.Join(p.Source.Path, "nested")); err != nil {
					t.Fatal(err)
				}
			case "stage":
				collectWrite(t, filepath.Join(p.Source.Path, applyFSStage(p, 0)), []byte("foreign"))
			}
			d.acquire = func(context.Context, worktree.Engine, string, bool) (*worktree.Owner, error) {
				t.Fatal("global conflict acquired owner")
				return nil, ErrRequest
			}
			r, err := applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
			if err == nil || r.Source != "not_attempted" {
				t.Fatal(r, err)
			}
			if _, err := os.Lstat(p.JournalDirectory); !os.IsNotExist(err) {
				t.Fatal("global refusal created journal", err)
			}
		})
	}
}

func TestApplyCheckoutHeadDriftBeforeOwner(t *testing.T) {
	in, d, p := applyEngineFixture(t, "")
	collectGit(t, p.Source.Path, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "manual writer drift")
	d.acquire = func(context.Context, worktree.Engine, string, bool) (*worktree.Owner, error) {
		t.Fatal("HEAD drift acquired owner")
		return nil, ErrRequest
	}
	r, err := applyWithDeps(context.Background(), in, p, applyTestApproval(p), d)
	if err == nil || r.Source != "not_attempted" {
		t.Fatal(r, err)
	}
	if _, err := os.Lstat(p.JournalDirectory); !os.IsNotExist(err) {
		t.Fatal("HEAD drift created journal", err)
	}
}
