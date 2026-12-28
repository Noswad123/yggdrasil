package gitui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/worktreebackend"
	"yggdrasil/internal/worktree"
)

type handlerFunc func(context.Context, worktree.Request) worktree.Response

func (f handlerFunc) Handle(ctx context.Context, req worktree.Request) worktree.Response {
	return f(ctx, req)
}

func response(req worktree.Request) worktree.Response {
	return worktree.Response{Contract: worktree.Contract, Version: worktree.Version, RequestID: req.RequestID, Disposition: "succeeded"}
}

func fakeCheckout(p string) worktree.Checkout {
	return worktree.Checkout{Path: p, CheckoutRef: "ref-" + filepath.Base(p), Branch: "main", Head: "abcd", Available: true}
}

func fakePage(req worktree.Request, items []worktree.Checkout, total int, cursor string) worktree.Response {
	r := response(req)
	r.Repository = &worktree.Repository{ID: "repo", SourceDir: req.SourceDir, CommonDir: "/repo/.git"}
	r.Page = &worktree.Page{Items: items, Total: total, Revision: "revision", NextCursor: cursor}
	return r
}

func normalSource(_ context.Context, source string) (string, error) { return source, nil }

func fakeReads(t *testing.T, read handlerFunc) *Backend {
	t.Helper()
	var budgetContext context.Context
	return NewBackend(handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
		if req.Apply || req.Plan != nil || req.Expected != nil || req.OperationID != "" || req.AttemptID != "" {
			t.Fatal("mutation authority leaked")
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > readBudget {
			t.Fatal("missing shared caller budget")
		}
		if budgetContext == nil {
			budgetContext = ctx
		} else if budgetContext != ctx {
			t.Fatal("read budget restarted between pages")
		}
		if req.Action == "capabilities" {
			return (worktree.Engine{}).Handle(ctx, req)
		}
		if req.Action != "list" && req.Action != "open" {
			t.Fatalf("unexpected action %s", req.Action)
		}
		return read(ctx, req)
	}), normalSource)
}

func TestBackendPaginationCompleteAndCanonicalSource(t *testing.T) {
	count := 0
	b := fakeReads(t, func(_ context.Context, req worktree.Request) worktree.Response {
		if req.SourceDir != "/repo" {
			t.Fatal("subdirectory was not normalized")
		}
		var p worktree.ListParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			t.Fatal(err)
		}
		count++
		if count == 1 {
			if p.Cursor != "" {
				t.Fatal(p)
			}
			return fakePage(req, []worktree.Checkout{fakeCheckout("/repo")}, 2, "next")
		}
		if p.Cursor != "next" {
			t.Fatal(p)
		}
		return fakePage(req, []worktree.Checkout{fakeCheckout("/linked")}, 2, "")
	})
	b.normalize = func(_ context.Context, source string) (string, error) {
		if source != "/repo/subdir" {
			t.Fatal(source)
		}
		return "/repo", nil
	}
	inv, err := b.List(context.Background(), "/repo/subdir")
	if err != nil || count != 2 || len(inv.Checkouts) != 2 || inv.SourceDir != "/repo" {
		t.Fatalf("%+v: %v", inv, err)
	}
}

func TestBackendPaginationCorruptionNeverPublishes(t *testing.T) {
	cases := map[string]func(*worktree.Response){
		"revision":           func(r *worktree.Response) { r.Page.Revision = "changed" },
		"source":             func(r *worktree.Response) { r.Repository.SourceDir = "/other" },
		"repo":               func(r *worktree.Response) { r.Repository.ID = "other" },
		"common":             func(r *worktree.Response) { r.Repository.CommonDir = "/other/.git" },
		"total":              func(r *worktree.Response) { r.Page.Total = 3 },
		"negative total":     func(r *worktree.Response) { r.Page.Total = -1 },
		"entry cap":          func(r *worktree.Response) { r.Page.Total = 4097 },
		"duplicate path":     func(r *worktree.Response) { r.Page.Items[0].Path = "/repo" },
		"duplicate ref":      func(r *worktree.Response) { r.Page.Items[0].CheckoutRef = "ref-repo" },
		"duplicate id":       func(r *worktree.Response) { id := "same"; r.Page.Items[0].CheckoutID = &id },
		"repeated cursor":    func(r *worktree.Response) { r.Page.NextCursor = "next" },
		"empty continuation": func(r *worktree.Response) { r.Page.Items = nil; r.Page.NextCursor = "later" },
		"early end":          func(r *worktree.Response) { r.Page.Items = nil },
		"overflow":           func(r *worktree.Response) { r.Page.Items = append(r.Page.Items, fakeCheckout("/extra")) },
		"oversized page":     func(r *worktree.Response) { r.Page.Items = make([]worktree.Checkout, 129) },
		"oversized cursor":   func(r *worktree.Response) { r.Page.NextCursor = strings.Repeat("x", 513) },
		"malformed cursor":   func(r *worktree.Response) { r.Page.NextCursor = "bad cursor" },
		"missing revision":   func(r *worktree.Response) { r.Page.Revision = "" },
		"missing ref":        func(r *worktree.Response) { r.Page.Items[0].CheckoutRef = "" },
		"relative path":      func(r *worktree.Response) { r.Page.Items[0].Path = "linked" },
		"malformed path":     func(r *worktree.Response) { r.Page.Items[0].Path = "/linked\x00" },
		"invalid utf8":       func(r *worktree.Response) { r.Page.Items[0].Branch = string([]byte{0xff}) },
		"detached branch":    func(r *worktree.Response) { r.Page.Items[0].Detached = true },
		"empty id":           func(r *worktree.Response) { id := ""; r.Page.Items[0].CheckoutID = &id },
		"correlation":        func(r *worktree.Response) { r.RequestID = "unrelated" },
		"version":            func(r *worktree.Response) { r.Version++ },
		"contract":           func(r *worktree.Response) { r.Contract = "other" },
		"refusal":            func(r *worktree.Response) { r.Disposition = "refused" },
		"error":              func(r *worktree.Response) { r.Error = &worktree.Error{Code: "blocked"} },
		"missing repo":       func(r *worktree.Response) { r.Repository = nil },
		"missing page":       func(r *worktree.Response) { r.Page = nil },
		"mutation payload":   func(r *worktree.Response) { r.Plan = &worktree.Plan{} },
		"extra checkout":     func(r *worktree.Response) { c := fakeCheckout("/extra"); r.Checkout = &c },
		"response bytes":     func(r *worktree.Response) { r.Page.Items[0].Branch = strings.Repeat("x", worktree.MaxResponseBytes) },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			calls := 0
			b := fakeReads(t, func(_ context.Context, req worktree.Request) worktree.Response {
				calls++
				if calls > 3 {
					t.Fatal("unbounded pagination")
				}
				if calls == 1 {
					c := fakeCheckout("/repo")
					id := "same"
					c.CheckoutID = &id
					return fakePage(req, []worktree.Checkout{c}, 2, "next")
				}
				r := fakePage(req, []worktree.Checkout{fakeCheckout("/linked")}, 2, "")
				corrupt(&r)
				return r
			})
			inv, err := b.List(context.Background(), "/repo")
			if err == nil || !reflect.DeepEqual(inv, worktreebackend.Inventory{}) {
				t.Fatalf("partial publish: %+v, %v", inv, err)
			}
		})
	}
}

func TestBackendInventoryAggregateByteBound(t *testing.T) {
	page := 0
	b := fakeReads(t, func(_ context.Context, req worktree.Request) worktree.Response {
		items := make([]worktree.Checkout, 128)
		for i := range items {
			p := fmt.Sprintf("/checkout-%d", page*128+i)
			if page == 0 && i == 0 {
				p = "/repo"
			}
			items[i] = fakeCheckout(p)
			items[i].Branch = strings.Repeat("x", 3000)
		}
		page++
		return fakePage(req, items, 4096, fmt.Sprintf("page-%d", page))
	})
	inv, err := b.List(context.Background(), "/repo")
	if err == nil || len(inv.Checkouts) != 0 || page >= 32 {
		t.Fatalf("aggregate bound: pages=%d, %v", page, err)
	}
}

func TestBackendContextAndCapabilitiesFailClosed(t *testing.T) {
	for _, mode := range []string{"cancelled", "missing action", "missing limits", "excessive limit", "refused"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			b := NewBackend(handlerFunc(func(ctx context.Context, req worktree.Request) worktree.Response {
				if req.Action != "capabilities" {
					t.Fatal("read after unavailable capabilities")
				}
				r := (worktree.Engine{}).Handle(ctx, req)
				switch mode {
				case "missing action":
					r.Capabilities.Actions = []string{"list"}
				case "missing limits":
					r.Capabilities.Limits = nil
				case "excessive limit":
					r.Capabilities.Limits["inventory_entries"] = 4097
				case "refused":
					r.Disposition = "refused"
				default:
					t.Fatal("engine called after cancellation")
				}
				return r
			}), normalSource)
			if inv, err := b.List(ctx, "/repo"); err == nil || len(inv.Checkouts) != 0 {
				t.Fatal(inv, err)
			}
		})
	}
}

func TestBackendCorrelatedReadRefusalReportsNativeCode(t *testing.T) {
	for _, action := range []string{"capabilities", "list", "open"} {
		t.Run(action, func(t *testing.T) {
			b := NewBackend(handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
				r := response(req)
				r.Disposition = "refused"
				r.Error = &worktree.Error{Code: "state_blocked", Message: "Cannot obtain a qualified registry inventory; no state was replaced"}
				return r
			}), normalSource)
			_, err := b.request(context.Background(), action, "/repo", struct{}{}, &byteLimit{remaining: maxInventoryBytes})
			if err == nil || !strings.Contains(err.Error(), "native "+action+" refused (state_blocked)") ||
				!strings.Contains(err.Error(), "--data-root and --state-root") {
				t.Fatalf("lost native refusal and root guidance: %v", err)
			}
		})
	}
}

func TestBackendInvalidRefusalNeverReportsUncorrelatedDetails(t *testing.T) {
	for name, corrupt := range map[string]func(*worktree.Response){
		"correlation": func(r *worktree.Response) { r.RequestID = "other" },
		"contract":    func(r *worktree.Response) { r.Contract = "other" },
		"version":     func(r *worktree.Response) { r.Version++ },
		"mutation":    func(r *worktree.Response) { r.Plan = &worktree.Plan{} },
		"page":        func(r *worktree.Response) { r.Page = &worktree.Page{} },
		"code":        func(r *worktree.Response) { r.Error.Code = "state_blocked\nunsafe" },
		"message":     func(r *worktree.Response) { r.Error.Message += "\x00" },
	} {
		t.Run(name, func(t *testing.T) {
			b := NewBackend(handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
				r := response(req)
				r.Disposition = "refused"
				r.Error = &worktree.Error{Code: "state_blocked", Message: "must-not-appear"}
				corrupt(&r)
				return r
			}), normalSource)
			_, err := b.request(context.Background(), "list", "/repo", struct{}{}, &byteLimit{remaining: maxInventoryBytes})
			if err == nil || strings.Contains(err.Error(), "must-not-appear") || strings.Contains(err.Error(), "--data-root") {
				t.Fatalf("invalid native response was exposed: %v", err)
			}
		})
	}
}

func TestBackendNativeRefusalEscapesTerminalControls(t *testing.T) {
	b := NewBackend(handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
		r := response(req)
		r.Disposition = "refused"
		r.Error = &worktree.Error{Code: "operation_busy", Message: "blocked\x1b[31m\n\u202e"}
		return r
	}), normalSource)
	_, err := b.request(context.Background(), "open", "/repo", struct{}{}, &byteLimit{remaining: maxInventoryBytes})
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\n\u202e") || strings.Contains(err.Error(), "--data-root") {
		t.Fatalf("unsafe or misleading refusal rendering: %v", err)
	}
}

func TestBackendResolveSwitchRevalidatesOriginalIdentity(t *testing.T) {
	for _, mode := range []string{"ordinary", "locked", "detached", "new registration", "id changed", "id lost", "ref changed", "path changed", "repo changed", "common changed", "source changed", "unavailable", "bare", "prunable"} {
		t.Run(mode, func(t *testing.T) {
			original := checkout(fakeCheckout("/linked"))
			if mode == "id changed" || mode == "id lost" {
				id := "original"
				original.ID = &id
			}
			fresh := fakeCheckout("/linked")
			b := fakeReads(t, func(_ context.Context, req worktree.Request) worktree.Response {
				var p worktree.OpenParams
				if req.Action != "open" || json.Unmarshal(req.Params, &p) != nil || p.Path != original.Path || p.CheckoutID != "" || p.Branch != "" || p.Presentation != nil {
					t.Fatal("not a path-only read", req)
				}
				r := response(req)
				r.Repository = &worktree.Repository{ID: "repo", SourceDir: "/repo", CommonDir: "/repo/.git"}
				switch mode {
				case "locked":
					fresh.Locked = true
				case "detached":
					fresh.Detached = true
					fresh.Branch = ""
				case "new registration", "id changed":
					id := "registered"
					fresh.CheckoutID = &id
				case "ref changed":
					fresh.CheckoutRef = "replacement"
				case "path changed":
					fresh.Path = "/other"
				case "repo changed":
					r.Repository.ID = "other"
				case "common changed":
					r.Repository.CommonDir = "/other/.git"
				case "source changed":
					r.Repository.SourceDir = "/linked"
				case "unavailable":
					fresh.Available = false
				case "bare":
					fresh.Bare = true
				case "prunable":
					fresh.Prunable = true
				}
				r.Checkout = &fresh
				return r
			})
			got, err := b.ResolveSwitch(context.Background(), worktreebackend.Selection{SourceDir: "/repo", RepoID: "repo", CommonDir: "/repo/.git", Checkout: original})
			wantOK := mode == "ordinary" || mode == "locked" || mode == "detached" || mode == "new registration"
			if (err == nil) != wantOK || err != nil && !reflect.DeepEqual(got, worktreebackend.Checkout{}) {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestBackendDisabledSelectionsNeverReachEngine(t *testing.T) {
	for _, mode := range []string{"bare", "prunable", "unavailable", "source", "repo", "common", "path", "reference", "id", "flags"} {
		t.Run(mode, func(t *testing.T) {
			s := worktreebackend.Selection{SourceDir: "/repo", RepoID: "repo", CommonDir: "/repo/.git", Checkout: checkout(fakeCheckout("/linked"))}
			switch mode {
			case "bare":
				s.Checkout.Bare = true
			case "prunable":
				s.Checkout.Prunable = true
			case "unavailable":
				s.Checkout.Available = false
			case "source":
				s.SourceDir = "relative"
			case "repo":
				s.RepoID = ""
			case "common":
				s.CommonDir = "relative"
			case "path":
				s.Checkout.Path = "relative"
			case "reference":
				s.Checkout.Reference = ""
			case "id":
				id := ""
				s.Checkout.ID = &id
			case "flags":
				s.Checkout.Detached = true
			}
			b := NewBackend(handlerFunc(func(context.Context, worktree.Request) worktree.Response {
				t.Fatal("disabled selection reached engine")
				return worktree.Response{}
			}), normalSource)
			if _, err := b.ResolveSwitch(context.Background(), s); err == nil {
				t.Fatal("accepted unsupported selection")
			}
		})
	}
}

func TestBackendDistinctSourceGenerations(t *testing.T) {
	b := NewBackend(handlerFunc(func(_ context.Context, req worktree.Request) worktree.Response {
		if req.Action == "capabilities" {
			return (worktree.Engine{}).Handle(context.Background(), req)
		}
		return fakePage(req, []worktree.Checkout{fakeCheckout("/repo"), fakeCheckout("/linked")}, 2, "")
	}), normalSource)
	a, err := b.List(context.Background(), "/repo")
	if err != nil {
		t.Fatal(err)
	}
	z, err := b.List(context.Background(), "/linked")
	if err != nil {
		t.Fatal(err)
	}
	if a.SourceDir == z.SourceDir || a.RepoID != z.RepoID || a.Revision != z.Revision {
		t.Fatal("source generations lost", a, z)
	}
}

func gitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(key), "GIT_") && !strings.EqualFold(key, attachmentKey) {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func repositoryFixture(t *testing.T) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	main, linked := filepath.Join(root, "main"), filepath.Join(root, "linked")
	if err := os.Mkdir(main, 0700); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, main, "init", "-b", "main")
	gitFixture(t, main, "-c", "commit.gpgSign=false", "commit", "--allow-empty", "-m", "fixture")
	gitFixture(t, main, "worktree", "add", "-b", "linked", linked)
	return root, main, linked
}

func TestBackendRealGitReadOnlyAndPhysicalReplacement(t *testing.T) {
	root, main, linked := repositoryFixture(t)
	e := worktree.Engine{DataRoot: filepath.Join(root, "private"), StateRoot: filepath.Join(root, "lifecycle")}
	b := NewBackend(e, nil)
	subdir := filepath.Join(main, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	before := gitFixture(t, main, "status", "--porcelain=v1")
	inv, err := b.List(context.Background(), subdir)
	if err != nil || inv.SourceDir != main || len(inv.Checkouts) != 2 {
		t.Fatalf("%+v %v", inv, err)
	}
	var c worktreebackend.Checkout
	for _, item := range inv.Checkouts {
		if item.Path == linked {
			c = item
		}
	}
	s := worktreebackend.Selection{SourceDir: inv.SourceDir, RepoID: inv.RepoID, CommonDir: inv.CommonDir, Checkout: c}
	if _, err := b.ResolveSwitch(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	linkedInv, err := b.List(context.Background(), linked)
	if err != nil || linkedInv.SourceDir != linked || linkedInv.RepoID != inv.RepoID || linkedInv.Revision != inv.Revision {
		t.Fatal(linkedInv, err)
	}
	if after := gitFixture(t, main, "status", "--porcelain=v1"); before != after {
		t.Fatal("read modified checkout")
	}
	for _, p := range []string{e.DataRoot, e.StateRoot} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read left footprint at %s: %v", p, err)
		}
	}
	// Keep the old objects alive so inode reuse cannot mask the replacement.
	if err := os.Rename(linked, linked+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(linked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(linked+"-old", ".git"), filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ResolveSwitch(context.Background(), s); err == nil {
		t.Fatal("physical replacement accepted stale selection")
	}
}

func TestBackendPinnedCustomRootsRefuseWrongRootsWithoutRepair(t *testing.T) {
	root, main, _ := repositoryFixture(t)
	e := worktree.Engine{DataRoot: filepath.Join(root, "private"), StateRoot: filepath.Join(root, "lifecycle")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	o, err := e.ReadPlacementPreferences(ctx, main)
	if err != nil {
		t.Fatal(err)
	}
	review, err := e.ReviewPlacementPreferences(ctx, o, "")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := e.SavePreferences(ctx, review)
	if err != nil || saved.Publication != worktree.PublishedSynced {
		t.Fatal(saved, err)
	}
	snapshot := func() map[string]string {
		result := map[string]string{}
		err := filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				content, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				result[p] = string(content)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := snapshot()
	// Registry reads are pinned to the lifecycle namespace, not the private-data
	// root. Reproduce a changed state root without inventing a stricter read policy.
	wrong := e
	wrong.StateRoot = filepath.Join(root, "wrong-state")
	inv, err := NewBackend(wrong, nil).List(ctx, main)
	if err == nil || !strings.Contains(err.Error(), "state_blocked") || len(inv.Checkouts) != 0 {
		t.Fatalf("state root mismatch lost refusal: %+v %v", inv, err)
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatal("refusal initialized or repaired native state")
	}
	inv, err = NewBackend(e, nil).List(ctx, main)
	if err != nil || len(inv.Checkouts) != 2 {
		t.Fatal("original roots did not remain usable", inv, err)
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatal("read with original roots modified state")
	}
}

func TestBackendListsDisabledRowsButRejectsDisabledSource(t *testing.T) {
	for _, mode := range []string{"disabled rows", "unavailable source", "bare source", "prunable source", "missing source"} {
		t.Run(mode, func(t *testing.T) {
			b := fakeReads(t, func(_ context.Context, req worktree.Request) worktree.Response {
				source := fakeCheckout("/repo")
				switch mode {
				case "unavailable source":
					source.Available = false
					source.CheckoutRef = ""
				case "bare source":
					source.Bare = true
				case "prunable source":
					source.Prunable = true
					source.CheckoutRef = ""
				case "missing source":
					source.Path = "/other"
				}
				items := []worktree.Checkout{source}
				for i := range 3 {
					c := fakeCheckout(fmt.Sprintf("/disabled-%d", i))
					c.CheckoutRef = ""
					switch i {
					case 0:
						c.Available = false
					case 1:
						c.Bare = true
					case 2:
						c.Prunable = true
					}
					items = append(items, c)
				}
				return fakePage(req, items, len(items), "")
			})
			inv, err := b.List(context.Background(), "/repo")
			if mode == "disabled rows" {
				if err != nil || len(inv.Checkouts) != 4 {
					t.Fatal(inv, err)
				}
			} else if err == nil || len(inv.Checkouts) != 0 {
				t.Fatal("disabled source published", inv, err)
			}
		})
	}
}

func TestBackendCancellationBetweenPagesDoesNotRestartBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	b := fakeReads(t, func(_ context.Context, req worktree.Request) worktree.Response {
		calls++
		cancel()
		return fakePage(req, []worktree.Checkout{fakeCheckout("/repo")}, 2, "next")
	})
	if inv, err := b.List(ctx, "/repo"); !errors.Is(err, context.Canceled) || calls != 1 || len(inv.Checkouts) != 0 {
		t.Fatal(inv, err, calls)
	}
}

func TestBackendNormalizationFailureNeverFallsBack(t *testing.T) {
	b := NewBackend(handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Fatal("engine called after failed normalization")
		return worktree.Response{}
	}), func(context.Context, string) (string, error) { return "", errors.New("not a checkout") })
	if inv, err := b.List(context.Background(), "/repo"); err == nil || len(inv.Checkouts) != 0 {
		t.Fatal(inv, err)
	}
}
