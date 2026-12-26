package gitui

import (
	"context"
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

// Implement both interfaces so these tests distinguish the optional typed read
// from any generalized action, capability probe, or raw-Git normalization.
type backendDetailsService struct {
	t    *testing.T
	read func(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error)
}

func (s backendDetailsService) Handle(context.Context, worktree.Request) worktree.Response {
	s.t.Fatal("details invoked the generalized Handler")
	return worktree.Response{}
}

func (s backendDetailsService) ReadCheckoutDetails(ctx context.Context, selection worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
	s.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > readBudget {
		s.t.Fatal("native details read has no bounded deadline")
	}
	return s.read(ctx, selection)
}

func backendDetailsFixture() (worktreebackend.Selection, worktree.CheckoutDetails) {
	id := "registered"
	c := fakeCheckout("/linked")
	c.CheckoutID = &id
	s := worktreebackend.Selection{
		SourceDir: "/repo", RepoID: "repo", CommonDir: "/repo/.git",
		SourceReference: "ref-repo", Checkout: checkout(c),
	}
	r := worktree.CheckoutDetails{
		Repository: worktree.Repository{SourceDir: s.SourceDir, ID: s.RepoID, CommonDir: s.CommonDir},
		Checkout:   c,
		PrivateFiles: worktree.PrivateFilesDetails{State: "observed", Files: []worktree.PrivateFileStatus{
			{Path: "local.env", State: "linked"}, {Path: "private/settings", State: "missing"},
		}},
	}
	return s, r
}

func backendDetailsFake(t *testing.T, read func(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error)) *Backend {
	t.Helper()
	return NewBackend(backendDetailsService{t: t, read: read}, func(context.Context, string) (string, error) {
		t.Fatal("details attempted raw source normalization")
		return "", errors.New("unexpected normalization")
	})
}

func backendDetailsRefused(t *testing.T, got worktreebackend.CheckoutDetails, err error) {
	t.Helper()
	if err == nil || !reflect.DeepEqual(got, worktreebackend.CheckoutDetails{}) {
		t.Fatalf("details published a refused/partial response: %+v, %v", got, err)
	}
}

func TestBackendDetailsInvalidSelectionNeverCallsNative(t *testing.T) {
	cases := map[string]func(*worktreebackend.Selection){
		"missing source":      func(s *worktreebackend.Selection) { s.SourceDir = "" },
		"relative source":     func(s *worktreebackend.Selection) { s.SourceDir = "repo" },
		"unclean source":      func(s *worktreebackend.Selection) { s.SourceDir = "/repo/../repo" },
		"source NUL":          func(s *worktreebackend.Selection) { s.SourceDir += "\x00" },
		"relative common":     func(s *worktreebackend.Selection) { s.CommonDir = "repo/.git" },
		"missing repo":        func(s *worktreebackend.Selection) { s.RepoID = "" },
		"repo whitespace":     func(s *worktreebackend.Selection) { s.RepoID = "bad repo" },
		"repo limit":          func(s *worktreebackend.Selection) { s.RepoID = strings.Repeat("x", 129) },
		"missing source ref":  func(s *worktreebackend.Selection) { s.SourceReference = "" },
		"source ref control":  func(s *worktreebackend.Selection) { s.SourceReference = "ref\n" },
		"source ref limit":    func(s *worktreebackend.Selection) { s.SourceReference = strings.Repeat("x", 257) },
		"relative target":     func(s *worktreebackend.Selection) { s.Checkout.Path = "linked" },
		"missing target ref":  func(s *worktreebackend.Selection) { s.Checkout.Reference = "" },
		"target ref control":  func(s *worktreebackend.Selection) { s.Checkout.Reference = "ref\x1b" },
		"target ref limit":    func(s *worktreebackend.Selection) { s.Checkout.Reference = strings.Repeat("x", 257) },
		"empty present ID":    func(s *worktreebackend.Selection) { id := ""; s.Checkout.ID = &id },
		"invalid present ID":  func(s *worktreebackend.Selection) { id := "bad id"; s.Checkout.ID = &id },
		"oversized ID":        func(s *worktreebackend.Selection) { id := strings.Repeat("x", 129); s.Checkout.ID = &id },
		"detached branch":     func(s *worktreebackend.Selection) { s.Checkout.Detached = true },
		"invalid branch UTF8": func(s *worktreebackend.Selection) { s.Checkout.Branch = string([]byte{0xff}) },
		"oversized head":      func(s *worktreebackend.Selection) { s.Checkout.Head = strings.Repeat("x", 65) },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := backendDetailsFixture()
			corrupt(&s)
			b := backendDetailsFake(t, func(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
				t.Fatal("invalid selection reached native details")
				return worktree.CheckoutDetails{}, nil
			})
			got, err := b.ReadDetails(context.Background(), s)
			backendDetailsRefused(t, got, err)
		})
	}
}

func TestBackendDetailsOptionalCapabilityDoesNotFallBack(t *testing.T) {
	s, _ := backendDetailsFixture()
	for _, engine := range []Handler{nil, handlerFunc(func(context.Context, worktree.Request) worktree.Response {
		t.Fatal("missing optional details capability used Handler fallback")
		return worktree.Response{}
	})} {
		b := NewBackend(engine, func(context.Context, string) (string, error) {
			t.Fatal("missing optional details capability used raw normalization")
			return "", nil
		})
		var reader worktreebackend.DetailsReader = b
		got, err := reader.ReadDetails(context.Background(), s)
		backendDetailsRefused(t, got, err)
		if !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("missing service was not reported: %v", err)
		}
	}
}

func TestBackendDetailsCancellationAndDeadline(t *testing.T) {
	for _, mode := range []string{"before", "expired", "after success", "after error", "parent deadline", "default budget"} {
		t.Run(mode, func(t *testing.T) {
			s, r := backendDetailsFixture()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "expired" || mode == "parent deadline" {
				limit := time.Now().Add(time.Minute)
				if mode == "expired" {
					limit = time.Now().Add(-time.Second)
				} else {
					limit = time.Now().Add(time.Second)
				}
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithDeadline(ctx, limit)
				defer deadlineCancel()
			}
			if mode == "before" {
				cancel()
			}
			calls := 0
			b := backendDetailsFake(t, func(native context.Context, _ worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
				calls++
				if mode == "before" || mode == "expired" {
					t.Fatal("canceled request reached native service")
				}
				if parentDeadline, ok := ctx.Deadline(); ok {
					nativeDeadline, _ := native.Deadline()
					if nativeDeadline.After(parentDeadline) {
						t.Fatal("adapter extended caller deadline")
					}
				}
				if strings.HasPrefix(mode, "after") {
					cancel()
				}
				if mode == "after error" {
					return r, errors.New("private raw error")
				}
				return r, nil
			})
			got, err := b.ReadDetails(ctx, s)
			if mode == "parent deadline" || mode == "default budget" {
				if err != nil || calls != 1 || got.Selection.Checkout.Path != s.Checkout.Path {
					t.Fatal(got, err, calls)
				}
				return
			}
			backendDetailsRefused(t, got, err)
			want := context.Canceled
			if mode == "expired" {
				want = context.DeadlineExceeded
			}
			if !errors.Is(err, want) {
				t.Fatalf("lost context error: %v", err)
			}
			wantCalls := 1
			if mode == "before" || mode == "expired" {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Fatalf("native calls = %d, want %d", calls, wantCalls)
			}
		})
	}
}

func TestBackendDetailsRejectsCorruptNativeResponse(t *testing.T) {
	cases := map[string]func(*worktree.CheckoutDetails){
		"source":          func(r *worktree.CheckoutDetails) { r.Repository.SourceDir = "/other" },
		"common":          func(r *worktree.CheckoutDetails) { r.Repository.CommonDir = "/other/.git" },
		"repo":            func(r *worktree.CheckoutDetails) { r.Repository.ID = "other" },
		"target":          func(r *worktree.CheckoutDetails) { r.Checkout.Path = "/other" },
		"ref":             func(r *worktree.CheckoutDetails) { r.Checkout.CheckoutRef = "replacement" },
		"missing ID":      func(r *worktree.CheckoutDetails) { r.Checkout.CheckoutID = nil },
		"changed ID":      func(r *worktree.CheckoutDetails) { id := "replacement"; r.Checkout.CheckoutID = &id },
		"empty ID":        func(r *worktree.CheckoutDetails) { id := ""; r.Checkout.CheckoutID = &id },
		"detached branch": func(r *worktree.CheckoutDetails) { r.Checkout.Detached = true },
		"invalid head":    func(r *worktree.CheckoutDetails) { r.Checkout.Head = "head\x00" },
		"invalid branch":  func(r *worktree.CheckoutDetails) { r.Checkout.Branch = string([]byte{0xff}) },
		"unknown state":   func(r *worktree.CheckoutDetails) { r.PrivateFiles.State = "succeeded" },
		"empty state":     func(r *worktree.CheckoutDetails) { r.PrivateFiles.State = "" },
		"unknown status":  func(r *worktree.CheckoutDetails) { r.PrivateFiles.Files[0].State = "attached" },
		"empty status":    func(r *worktree.CheckoutDetails) { r.PrivateFiles.Files[0].State = "" },
		"duplicate row":   func(r *worktree.CheckoutDetails) { r.PrivateFiles.Files[1].Path = r.PrivateFiles.Files[0].Path },
		"too many rows": func(r *worktree.CheckoutDetails) {
			r.PrivateFiles.Files = nil
			for i := 0; i < 129; i++ {
				r.PrivateFiles.Files = append(r.PrivateFiles.Files, worktree.PrivateFileStatus{Path: fmt.Sprintf("private/%d", i), State: "linked"})
			}
		},
	}
	for _, state := range []string{"unconfigured", "busy", "blocked", "limit", "unavailable"} {
		cases["rows in "+state] = func(r *worktree.CheckoutDetails) { r.PrivateFiles.State = state }
	}
	for _, flag := range []string{"unavailable", "bare", "prunable"} {
		cases["observed "+flag] = func(r *worktree.CheckoutDetails) {
			switch flag {
			case "unavailable":
				r.Checkout.Available = false
			case "bare":
				r.Checkout.Bare = true
			case "prunable":
				r.Checkout.Prunable = true
			}
		}
	}
	for _, p := range []string{"", "/absolute", "../escape", "a/../escape", "./local.env", "a//b", "a/", ".", "..", ".git", "a/.GiT/config", ".gitignore", "a/.GITIGNORE/child", "a\\b", "a\nb", "a\rb", "a\x00b", string([]byte{0xff}), strings.Repeat("p", worktree.MaxPathBytes+1)} {
		cases[fmt.Sprintf("path %q", p)] = func(r *worktree.CheckoutDetails) { r.PrivateFiles.Files[0].Path = p }
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			s, r := backendDetailsFixture()
			corrupt(&r)
			calls := 0
			b := backendDetailsFake(t, func(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
				calls++
				return r, nil
			})
			got, err := b.ReadDetails(context.Background(), s)
			backendDetailsRefused(t, got, err)
			if calls != 1 {
				t.Fatalf("native calls = %d", calls)
			}
		})
	}
}

func TestBackendDetailsSupportedStatesAndCheckoutKinds(t *testing.T) {
	for _, kind := range []string{"linked", "main", "detached", "locked", "unavailable", "bare", "prunable"} {
		for _, state := range []string{"observed", "unconfigured", "busy", "blocked", "limit", "unavailable"} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				s, r := backendDetailsFixture()
				switch kind {
				case "main":
					r.Checkout.Main = true
					r.Checkout.Path, r.Checkout.CheckoutRef = s.SourceDir, s.SourceReference
				case "detached":
					r.Checkout.Detached, r.Checkout.Branch = true, ""
				case "locked":
					r.Checkout.Locked = true
				case "unavailable":
					r.Checkout.Available = false
					r.Checkout.CheckoutRef = ""
				case "bare":
					r.Checkout.Bare = true
					r.Checkout.CheckoutRef = ""
				case "prunable":
					r.Checkout.Prunable = true
					r.Checkout.CheckoutRef = ""
				}
				s.Checkout = checkout(r.Checkout)
				r.PrivateFiles.State = state
				r.PrivateFiles.Files = nil
				b := backendDetailsFake(t, func(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error) { return r, nil })
				got, err := b.ReadDetails(context.Background(), s)
				if (state == "observed" || state == "unconfigured") && (kind == "unavailable" || kind == "bare" || kind == "prunable") {
					backendDetailsRefused(t, got, err)
					return
				}
				want := worktreebackend.CheckoutDetails{Selection: s, PrivateFiles: worktreebackend.PrivateFilesDetails{State: state}}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("got %+v, %v; want %+v", got, err, want)
				}
			})
		}
	}
}

func TestBackendDetailsOptionalIDSemantics(t *testing.T) {
	for _, mode := range []string{"absent remains absent", "absent becomes registered", "present matches", "present lost", "present changed"} {
		t.Run(mode, func(t *testing.T) {
			s, r := backendDetailsFixture()
			switch mode {
			case "absent remains absent":
				s.Checkout.ID, r.Checkout.CheckoutID = nil, nil
			case "absent becomes registered":
				s.Checkout.ID = nil
			case "present lost":
				r.Checkout.CheckoutID = nil
			case "present changed":
				id := "other"
				r.Checkout.CheckoutID = &id
			}
			b := backendDetailsFake(t, func(_ context.Context, native worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
				if !reflect.DeepEqual(native.CheckoutID, s.Checkout.ID) || native.CheckoutID != nil && native.CheckoutID == s.Checkout.ID {
					t.Fatal("optional ID not forwarded by value")
				}
				return r, nil
			})
			got, err := b.ReadDetails(context.Background(), s)
			if mode == "present lost" || mode == "present changed" {
				backendDetailsRefused(t, got, err)
			} else if err != nil || !reflect.DeepEqual(got.Selection.Checkout.ID, r.Checkout.CheckoutID) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestBackendDetailsCopiesTypedMetadataAndAllStatuses(t *testing.T) {
	s, r := backendDetailsFixture()
	// Native-only lifecycle presentation is not part of the neutral DTO.
	r.Checkout.Attachment, r.Checkout.Host = "private-native-value", "private-native-value"
	r.PrivateFiles.Files = nil
	for i := 0; i < 128; i++ {
		states := []string{"linked", "tracked", "store-missing", "conflict", "missing"}
		r.PrivateFiles.Files = append(r.PrivateFiles.Files, worktree.PrivateFileStatus{Path: fmt.Sprintf("private settings/%d", i), State: states[i%len(states)]})
	}
	var captured worktree.DetailsSelection
	b := backendDetailsFake(t, func(_ context.Context, native worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
		captured = native
		want := worktree.DetailsSelection{SourceDir: s.SourceDir, RepositoryID: s.RepoID, CommonDir: s.CommonDir, SourceReference: s.SourceReference, Path: s.Checkout.Path, CheckoutRef: s.Checkout.Reference, CheckoutID: s.Checkout.ID}
		if !reflect.DeepEqual(native, want) {
			t.Fatalf("lost captured source/target identity: %+v, want %+v", native, want)
		}
		return r, nil
	})
	got, err := b.ReadDetails(context.Background(), s)
	if err != nil || !reflect.DeepEqual(got.Selection, s) || len(got.PrivateFiles.Files) != 128 {
		t.Fatal(got, err)
	}
	for i, f := range r.PrivateFiles.Files {
		if got.PrivateFiles.Files[i] != (worktreebackend.PrivateFileStatus{Path: f.Path, State: f.State}) {
			t.Fatalf("mapping %d not copied", i)
		}
	}
	if got.Selection.Checkout.ID == s.Checkout.ID || got.Selection.Checkout.ID == r.Checkout.CheckoutID || captured.CheckoutID == s.Checkout.ID {
		t.Fatal("ID pointer ownership crossed adapter boundary")
	}
	*captured.CheckoutID = "mutated request"
	*s.Checkout.ID = "mutated caller"
	*r.Checkout.CheckoutID = "mutated response"
	r.PrivateFiles.Files[0] = worktree.PrivateFileStatus{Path: "changed", State: "conflict"}
	if *got.Selection.Checkout.ID != "registered" || got.PrivateFiles.Files[0].Path != "private settings/0" || got.PrivateFiles.Files[0].State != "linked" {
		t.Fatal("native or caller mutation altered published details")
	}
	got.PrivateFiles.Files[1].Path = "mutated UI"
	*got.Selection.Checkout.ID = "mutated UI"
	if r.PrivateFiles.Files[1].Path != "private settings/1" || *r.Checkout.CheckoutID != "mutated response" || *s.Checkout.ID != "mutated caller" {
		t.Fatal("UI mutation altered native/caller storage")
	}
}

func TestBackendDetailsNativeErrorsArePrivate(t *testing.T) {
	const secret = "PRIVATE_BODY /private/store/destination\x1b[31m\n"
	for _, nativeErr := range []error{errors.New(secret), fmt.Errorf("%s: %w", secret, worktree.ErrStateBlocked), fmt.Errorf("%s: %w", secret, worktree.ErrOperationBusy), fmt.Errorf("%s: %w", secret, context.Canceled)} {
		t.Run(fmt.Sprintf("%T/%v", nativeErr, errors.Is(nativeErr, worktree.ErrOperationBusy)), func(t *testing.T) {
			s, r := backendDetailsFixture()
			b := backendDetailsFake(t, func(context.Context, worktree.DetailsSelection) (worktree.CheckoutDetails, error) {
				return r, nativeErr
			})
			got, err := b.ReadDetails(context.Background(), s)
			backendDetailsRefused(t, got, err)
			if strings.Contains(err.Error(), "PRIVATE_BODY") || strings.Contains(err.Error(), "/private/store") || strings.ContainsAny(err.Error(), "\x1b\n") || errors.Is(err, nativeErr) {
				t.Fatalf("native error escaped privacy boundary: %q", err)
			}
			if errors.Is(nativeErr, worktree.ErrOperationBusy) {
				if !strings.Contains(err.Error(), "busy") || strings.Contains(err.Error(), "--data-root") {
					t.Fatalf("busy refusal lost category: %v", err)
				}
			} else if !strings.Contains(err.Error(), "--data-root") || !strings.Contains(err.Error(), "--state-root") {
				t.Fatalf("refusal lost root guidance: %v", err)
			}
		})
	}
}

// Snapshot file bytes, symlink destinations and modes without following links;
// this checks the adapter round trip, not the native store's status machinery.
func backendDetailsSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			value += ":" + target
		} else if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			value += ":" + string(data)
		}
		files[p] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestBackendDetailsRealEngineReadOnlyRoundTrip(t *testing.T) {
	root, main, linked := repositoryFixture(t)
	e := worktree.Engine{DataRoot: filepath.Join(root, "private"), StateRoot: filepath.Join(root, "lifecycle")}
	b := NewBackend(e, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	read := func(source, target, state string, files []worktreebackend.PrivateFileStatus) {
		t.Helper()
		inv, err := b.List(ctx, source)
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
		before := backendDetailsSnapshot(t, root)
		got, err := b.ReadDetails(ctx, s)
		want := worktreebackend.CheckoutDetails{Selection: s, PrivateFiles: worktreebackend.PrivateFilesDetails{State: state, Files: files}}
		if err != nil || !reflect.DeepEqual(got, want) || got.Selection.Checkout.ID != nil {
			t.Fatalf("real details = %+v, %v; want %+v", got, err, want)
		}
		if !reflect.DeepEqual(before, backendDetailsSnapshot(t, root)) {
			t.Fatal("details round trip changed repository/private/lifecycle files")
		}
	}
	for _, source := range []string{main, linked} {
		for _, target := range []string{main, linked} {
			read(source, target, "unconfigured", nil)
		}
	}
	for _, p := range []string{e.DataRoot, e.StateRoot} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unconfigured read initialized %s: %v", p, err)
		}
	}
	m, err := store.New(main, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "local.env"), []byte("private body must not be projected"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Track("local.env"); err != nil {
		t.Fatal(err)
	}
	read(main, main, "observed", []worktreebackend.PrivateFileStatus{{Path: "local.env", State: "linked"}})
	read(linked, main, "observed", []worktreebackend.PrivateFileStatus{{Path: "local.env", State: "linked"}})
	// A raw linked checkout may disappear while its Git administrative entry
	// remains. Details may show it, but must not claim private status was read.
	if err := os.RemoveAll(linked); err != nil {
		t.Fatal(err)
	}
	read(main, linked, "unavailable", nil)
	if _, err := os.Lstat(e.StateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("details initialized lifecycle/session history: %v", err)
	}
}
