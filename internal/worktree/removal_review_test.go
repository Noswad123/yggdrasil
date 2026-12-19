//go:build linux || darwin

package worktree

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/store"
)

func TestRemovalStatusParsing(t *testing.T) {
	for _, tt := range []struct {
		name, raw string
		want      []string
		blocked   bool
	}{
		{name: "clean"},
		{"unusual names", "?? space\n雪\tname\x00 M -dash\x00", []string{"space\n雪\tname", "-dash"}, false},
		{"rename destination first", "R  new\nname\x00old name\x00", []string{"new\nname", "old name"}, false},
		{"copy", " C copy\x00original\x00", []string{"copy", "original"}, false},
		{"unmerged", "UU conflict\x00AA both\x00", []string{"conflict", "both"}, false},
		{"deleted", " D gone\x00", []string{"gone"}, false},
		{"nested git directory", "?? nested/\x00", nil, true},
		{"approved exact root", "!! private/link\x00", nil, false},
		{"single presentation slash", "!! private/link/\x00", nil, true},
		{"ignored parent", "!! private/\x00", nil, true},
		{"ignored sibling", "!! private/link-other\x00", nil, true},
		{"ignored descendant", "!! private/link/child\x00", nil, true},
		{"tracked approved spelling", " M private/link\x00", []string{"private/link"}, false},
		{"untracked approved spelling", "?? private/link\x00", []string{"private/link"}, false},
		{"all ordinary statuses", "M  m\x00A  a\x00D  d\x00 T t\x00", []string{"m", "a", "d", "t"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, blocked, err := parseRemovalStatus([]byte(tt.raw), func(p string) bool { return p == "private/link" })
			if err != nil || blocked != tt.blocked || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %q, %v, %v; want %q, %v", got, blocked, err, tt.want, tt.blocked)
			}
		})
	}
	if _, blocked, err := parseRemovalStatus([]byte("!! ignored\x00"), nil); err != nil || !blocked {
		t.Fatalf("nil classifier approved ignored entry: %v, %v", blocked, err)
	}
	for _, raw := range []string{"?? nested/\x00", "!! private/link/\x00"} {
		_, blocked, err := parseRemovalStatus([]byte(raw), func(string) bool {
			t.Fatal("directory presentation reached exact-link classifier")
			return true
		})
		if err != nil || !blocked {
			t.Fatalf("directory presentation not blocked: %v, %v", blocked, err)
		}
	}
}

func TestRemovalIndexPolicyParsing(t *testing.T) {
	oid := strings.Repeat("a", 40)
	stage := "100644 " + oid + " 0\tspace\nname\x00"
	flags := "H space\nname\x00"
	paths, err := parseRemovalIndex([]byte(stage), []byte(flags))
	if err != nil || !reflect.DeepEqual(paths, []string{"space\nname"}) {
		t.Fatalf("valid index: %q, %v", paths, err)
	}
	for _, mode := range []string{"100644", "100755", "120000"} {
		if _, err := parseRemovalIndex([]byte(mode+" "+oid+" 0\tp\x00"), []byte("H p\x00")); err != nil {
			t.Fatalf("supported mode %s: %v", mode, err)
		}
	}
	for _, tag := range []string{"h", "S", "s", "M", "R", "C", "K", "?"} {
		if _, err := parseRemovalIndex([]byte(stage), []byte(tag+" space\nname\x00")); err != ErrOperationConflict {
			t.Errorf("unsupported flag %q: %v", tag, err)
		}
	}
	for _, header := range []string{"160000 " + oid + " 0", "040000 " + oid + " 0", "100644 " + oid + " 1", "100644 " + oid + " 2", "100644 " + oid + " 3"} {
		if _, err := parseRemovalIndex([]byte(header+"\tp\x00"), []byte("H p\x00")); err != ErrOperationConflict {
			t.Errorf("unsupported index %q: %v", header, err)
		}
	}
	for _, tt := range []struct{ stages, flags string }{
		{stage + stage, flags + flags}, {stage, "H other\x00"}, {stage, ""}, {"", flags},
		{stage + "100644 " + oid + " 0\tother\x00", flags + flags},
		{"100644 invalid 0\tp\x00", "H p\x00"}, {"100644 " + oid + " 4\tp\x00", "H p\x00"},
		{"100644 " + oid + " 0 p\x00", "H p\x00"}, {"100644 " + oid + " 0\t../p\x00", "H ../p\x00"},
		{stage, "H space\nname"}, {stage, "Hxspace\nname\x00"},
	} {
		if _, err := parseRemovalIndex([]byte(tt.stages), []byte(tt.flags)); err != ErrStateBlocked {
			t.Errorf("malformed index %q / %q: %v", tt.stages, tt.flags, err)
		}
	}
	for _, tt := range []struct{ stages, flags string }{
		{strings.Repeat(stage, maxInventoryEntries+1), ""},
		{stage, strings.Repeat(flags, maxInventoryEntries+1)},
		{strings.Repeat("x", maxInventoryBytes+1), ""},
		{"100644 " + oid + " 0\t" + strings.Repeat("p", MaxPathBytes+1) + "\x00", ""},
	} {
		if _, err := parseRemovalIndex([]byte(tt.stages), []byte(tt.flags)); err != ErrCapacityExceeded {
			t.Errorf("index bounds: %v", err)
		}
	}
	if got, err := parseRemovalIndex(nil, nil); err != nil || len(got) != 0 {
		t.Fatalf("empty index: %q, %v", got, err)
	}
	attrs := "space\nname\x00text\x00set\x00space\nname\x00diff\x00ordinary-driver\x00"
	for _, allowed := range []string{"", attrs, "space\nname\x00other\x00\x00"} {
		if err := parseRemovalAttributes([]byte(allowed), paths); err != nil {
			t.Fatalf("ordinary or absent attributes: %v", err)
		}
	}
	for _, attr := range []string{"filter", "working-tree-encoding"} {
		for _, value := range []string{"set", "unset", "unspecified", "driver", "UTF-8", ""} {
			if err := parseRemovalAttributes([]byte("space\nname\x00"+attr+"\x00"+value+"\x00"), paths); err != ErrOperationConflict {
				t.Errorf("unsupported attribute %q=%q: %v", attr, value, err)
			}
		}
	}
	for _, malformed := range []string{attrs[:len(attrs)-1], attrs + attrs,
		strings.Replace(attrs, "diff", "text", 1), "space\nname\x00text\x00",
		"space\nname\x00\x00set\x00", "space\nname\x00text\x00bad\xff\x00",
		strings.Replace(attrs, "space\nname", "../other", 1),
		strings.Replace(attrs, "space\nname", "other", 1)} {
		if err := parseRemovalAttributes([]byte(malformed), paths); err != ErrStateBlocked {
			t.Errorf("malformed attributes: %v", err)
		}
	}
	if err := parseRemovalAttributes([]byte(strings.Repeat("x", maxInventoryBytes+1)), paths); err != ErrCapacityExceeded {
		t.Fatalf("attribute bounds: %v", err)
	}
	for _, oversized := range []string{
		strings.Repeat("space\nname\x00text\x00set\x00", maxInventoryEntries+1),
		"space\nname\x00text\x00" + strings.Repeat("x", MaxPathBytes+1) + "\x00",
		"space\nname\x00" + strings.Repeat("x", MaxPathBytes+1) + "\x00set\x00",
	} {
		if err := parseRemovalAttributes([]byte(oversized), paths); err != ErrCapacityExceeded {
			t.Fatalf("attribute record/value/name bounds: %v", err)
		}
	}
	if err := parseRemovalAttributes([]byte(attrs), nil); err != ErrStateBlocked {
		t.Fatalf("attributes for an empty path set: %v", err)
	}
	if err := parseRemovalAttributes(nil, nil); err != nil {
		t.Fatalf("empty attributes: %v", err)
	}
}

func TestRemovalLossRefusesHiddenIndexFlags(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			root := fixtureRepository(t)
			p := filepath.Join(root, "tracked")
			if err := os.WriteFile(p, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, root, "add", "tracked")
			fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "-m", "index flag fixture")
			ctx := fixtureContext(t)
			snapshot, err := Discover(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, root, "update-index", flag, "tracked")
			if err := os.WriteFile(p, []byte("modified but concealed from status"), 0600); err != nil {
				t.Fatal(err)
			}
			indexPath := filepath.Join(snapshot.Repository.GitDir, "index")
			before, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			got, err := observeRemovalLossStatus(ctx, snapshot.Repository, digest("fixture"), nil)
			if err != ErrOperationConflict || got != (removalLossObservation{}) {
				t.Fatalf("hidden tracked loss accepted: %+v, %v", got, err)
			}
			after, err := os.ReadFile(indexPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("observer changed index flags or bytes")
			}
		})
	}
}

func TestRemovalLossRefusesConversionWithoutExecution(t *testing.T) {
	for _, tt := range []struct{ name, attr, driver, kind string }{
		{"clean", "filter=removal-fixture", "removal-fixture", "clean"},
		{"process", "filter=removal-fixture", "removal-fixture", "process"},
		{"literal unset clean", "filter=unset", "unset", "clean"},
		{"literal unset process", "filter=unset", "unset", "process"},
		{"literal unspecified clean", "filter=unspecified", "unspecified", "clean"},
		{"literal unspecified process", "filter=unspecified", "unspecified", "process"},
		{"working-tree-encoding", "working-tree-encoding=UTF-8", "", ""},
		{"literal encoding unset", "working-tree-encoding=unset", "", ""},
		{"literal encoding unspecified", "working-tree-encoding=unspecified", "", ""},
		{"negative filter conservative refusal", "-filter", "removal-fixture", "clean"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := fixtureRepository(t)
			tracked := filepath.Join(root, "tracked")
			if err := os.WriteFile(tracked, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, root, "add", "tracked")
			attributes := filepath.Join(root, ".gitattributes")
			if err := os.WriteFile(attributes, nil, 0600); err != nil {
				t.Fatal(err)
			}
			// Keep setup free of conversions, including literal driver names.
			fixtureGit(t, root, "add", ".gitattributes")
			fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "-m", "conversion fixture")
			ctx := fixtureContext(t)
			snapshot, err := Discover(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(t.TempDir(), "conversion-counter")
			body := "#!/bin/sh\nprintf invoked >> \"$0.marker\"\ncat\n"
			if tt.kind == "process" {
				body = "#!/bin/sh\nprintf invoked >> \"$0.marker\"\nexit 1\n"
			}
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			if tt.driver != "" {
				fixtureGit(t, root, "config", "filter."+tt.driver+"."+tt.kind, "\""+script+"\"")
			}
			if err := os.WriteFile(attributes, []byte("tracked "+tt.attr+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			marker := script + ".marker"
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tracked, []byte("modified contents requiring status inspection"), 0600); err != nil {
				t.Fatal(err)
			}
			before := fixtureFiles(t, root) // Includes original config and index bytes.
			got, err := observeRemovalLossStatus(ctx, snapshot.Repository, digest("fixture"), nil)
			if err != ErrOperationConflict || got != (removalLossObservation{}) {
				t.Fatalf("unsupported conversion accepted: %+v, %v", got, err)
			}
			counter, err := os.ReadFile(marker)
			if err != nil || len(counter) != 0 {
				t.Fatal("observer executed a conversion filter")
			}
			if !reflect.DeepEqual(before, fixtureFiles(t, root)) {
				t.Fatal("observer modified index, config, or checkout")
			}
		})
	}
}

func TestRemovalLossRefusesCollapsedEmbeddedRepository(t *testing.T) {
	root := fixtureRepository(t)
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, nested, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(nested, ".gitignore"), []byte("hidden\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "hidden"), []byte("ignored embedded loss"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := fixtureContext(t)
	snapshot, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := readGit(ctx, root, snapshot.Repository.GitDir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil || !bytes.Contains(raw, []byte("?? nested/\x00")) {
		t.Fatalf("fixture did not produce collapsed embedded repository: %q, %v", raw, err)
	}
	before := fixtureFiles(t, root)
	got, err := observeRemovalLossStatus(ctx, snapshot.Repository, digest("fixture"), func(string) bool { return true })
	if err != ErrOperationConflict || got != (removalLossObservation{}) {
		t.Fatalf("collapsed ordinary directory accepted: %+v, %v", got, err)
	}
	if !reflect.DeepEqual(before, fixtureFiles(t, root)) {
		t.Fatal("observer wrote or removed embedded repository files")
	}
}

func TestRemovalStatusMalformedAndBounds(t *testing.T) {
	for _, raw := range []string{
		"\x00", "?? \x00", "?? missing terminator", "?  name\x00", " ! name\x00", "!? name\x00",
		"   name\x00", "Z  name\x00", "M xname\x00", "?? /absolute\x00", "?? .\x00", "?? ..\x00",
		"?? a/../b\x00", "?? a/./b\x00", "?? a//b\x00", "!! dir//\x00", " M file/\x00",
		"R  dest\x00", "C  dest\x00\x00", " R dest\x00../source\x00", "?? invalid\xff\x00",
		"?? name\x00extra\x00",
	} {
		if paths, blocked, err := parseRemovalStatus([]byte(raw), func(string) bool { return true }); err != ErrStateBlocked || paths != nil || blocked {
			t.Errorf("malformed %q: %q, %v, %v", raw, paths, blocked, err)
		}
	}
	for _, raw := range []string{
		"?? " + strings.Repeat("p", MaxPathBytes+1) + "\x00",
		"R  dest\x00" + strings.Repeat("p", MaxPathBytes+1) + "\x00",
		strings.Repeat("?? p\x00", maxInventoryEntries+1),
		strings.Repeat("x", maxInventoryBytes+1),
	} {
		if paths, blocked, err := parseRemovalStatus([]byte(raw), nil); err != ErrCapacityExceeded || paths != nil || blocked {
			t.Errorf("capacity input length %d: %v, %v", len(raw), blocked, err)
		}
	}
	if _, _, err := parseRemovalStatus([]byte(strings.Repeat("?? p\x00", maxInventoryEntries)), nil); err != nil {
		t.Fatalf("record bound should be inclusive: %v", err)
	}
}

func TestRemovalLossOwnedTargetReadOnly(t *testing.T) {
	root := fixtureRepository(t)
	target := filepath.Join(t.TempDir(), "target checkout")
	fixtureGit(t, root, "worktree", "add", "-b", "removal-target", target)
	ctx := fixtureContext(t)
	snapshot, err := Discover(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	repo := snapshot.Repository
	if repo.SourceDir == root || repo.GitDir == repo.CommonDir {
		t.Fatal("fixture did not select target checkout")
	}
	session := store.NewAttachmentSession(ctx)
	defer session.Close()
	dataRoot := t.TempDir()
	consent, err := session.Capture(target, dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := session.CheckProtectedRemoval(target, dataRoot, consent)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := observeRemovalLoss(ctx, repo, store.RemovalProtection{}); err != ErrStateBlocked || got != (removalLossObservation{}) {
		t.Fatal("zero protection descriptor approved observation")
	}
	observe := func() removalLossObservation {
		t.Helper()
		before := fixtureFiles(t, root)
		beforeTarget := fixtureFiles(t, target)
		got, err := observeRemovalLoss(ctx, repo, protected)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, fixtureFiles(t, root)) || !reflect.DeepEqual(beforeTarget, fixtureFiles(t, target)) {
			t.Fatal("observation wrote repository files")
		}
		return got
	}
	clean := observe()
	if clean.Dirty || clean.Entries != 0 || clean.Digest == "" || clean != observe() {
		t.Fatalf("unstable clean observation: %+v", clean)
	}
	// Fixture mutations occur between observations, not inside the reader.
	p := filepath.Join(target, "untracked\nfile")
	if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	dirty := observe()
	if !dirty.Dirty || dirty.Entries != 1 || dirty.Digest == clean.Digest || dirty != observe() {
		t.Fatalf("unexpected dirty observation: %+v", dirty)
	}
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, info.ModTime().Add(2*time.Second), info.ModTime().Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	changed := observe()
	if changed.Digest == dirty.Digest || !changed.Dirty || changed.Entries != 1 {
		t.Fatal("metadata-only change did not affect digest")
	}
	otherProtection, err := observeRemovalLossStatus(ctx, repo, digest("changed protection"), nil)
	if err != nil || otherProtection.Digest == changed.Digest {
		t.Fatal("protection digest was not bound")
	}
	if err := os.WriteFile(filepath.Join(root, "survivor only"), []byte("outside target"), 0600); err != nil {
		t.Fatal(err)
	}
	if observe() != changed {
		t.Fatal("surviving checkout affected target loss digest")
	}
	fixtureGit(t, target, "config", "status.showUntrackedFiles", "no")
	if !observe().Dirty {
		t.Fatal("configuration hid untracked loss")
	}
	if err := os.WriteFile(filepath.Join(target, ".gitignore"), []byte("ignored\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "ignored"), []byte("must refuse"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := observeRemovalLossStatus(ctx, repo, digest("fixture"), nil); err != ErrOperationConflict || got != (removalLossObservation{}) {
		t.Fatalf("ignored loss was not refused: %+v, %v", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := observeRemovalLossStatus(canceled, repo, digest("fixture"), nil); err != ErrStateBlocked || got != (removalLossObservation{}) {
		t.Fatalf("cancellation was not refused: %+v, %v", got, err)
	}
}

func TestRemovalLossLeafSymlinkAndAbsent(t *testing.T) {
	root := fixtureRepository(t)
	ctx := fixtureContext(t)
	repo, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "tracked")
	if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", "tracked")
	fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "-m", "tracked fixture")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	stamp := digest("fixture")
	absent, err := observeRemovalLossStatus(ctx, repo.Repository, stamp, nil)
	if err != nil || !absent.Dirty || absent.Entries != 1 {
		t.Fatalf("deleted tracked path: %+v, %v", absent, err)
	}
	if err := os.Symlink("missing private target", p); err != nil {
		t.Fatal(err)
	}
	link, err := observeRemovalLossStatus(ctx, repo.Repository, stamp, nil)
	if err != nil || !link.Dirty || link.Digest == absent.Digest {
		t.Fatalf("leaf symlink followed or omitted: %+v, %v", link, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("different missing target", p); err != nil {
		t.Fatal(err)
	}
	changed, err := observeRemovalLossStatus(ctx, repo.Repository, stamp, nil)
	if err != nil || changed.Digest == link.Digest {
		t.Fatalf("changed link metadata not bound: %+v, %v", changed, err)
	}
	alias := filepath.Join(t.TempDir(), "root alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	unsafe := repo.Repository
	unsafe.SourceDir = alias
	if got, err := observeRemovalLossStatus(ctx, unsafe, stamp, nil); err != ErrStateBlocked || got != (removalLossObservation{}) {
		t.Fatalf("root symlink accepted: %+v, %v", got, err)
	}
	if err := os.Mkdir(filepath.Join(root, "parent"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "parent", "child"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", "parent/child")
	fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "-m", "ancestor fixture")
	if err := os.Remove(filepath.Join(root, "parent", "child")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "parent")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "parent")); err != nil {
		t.Fatal(err)
	}
	if got, err := observeRemovalLossStatus(ctx, repo.Repository, stamp, nil); err != ErrStateBlocked || got != (removalLossObservation{}) {
		t.Fatalf("ordinary path's symlink parent accepted: %+v, %v", got, err)
	}
}

type removalHostCheckFunc func(context.Context, removalHostRequest) (removalHostWitness, error)

func (f removalHostCheckFunc) CheckRemoval(ctx context.Context, req removalHostRequest) (removalHostWitness, error) {
	return f(ctx, req)
}

func TestRemovalHostAuthority(t *testing.T) {
	req := removalHostRequest{
		OperationID: "11111111-1111-4111-8111-111111111111", RepoID: digest("repository"),
		CheckoutID: "22222222-2222-4222-8222-222222222222", CheckoutRef: digest("checkout"),
	}
	base := removalHostWitness{Version: 1, OperationID: req.OperationID, RepoID: req.RepoID,
		CheckoutID: req.CheckoutID, CheckoutRef: req.CheckoutRef, HostInstance: "host-incarnation-1",
		BindingRevision: "revision-1", State: "unbound", BindingCount: 0}
	ctx := context.Background()
	if got, err := checkRemovalHost(ctx, nil, req); got != "" || err != ErrStateBlocked {
		t.Fatal("nil checker approved removal")
	}
	calls := 0
	w := base
	checker := removalHostCheckFunc(func(_ context.Context, actual removalHostRequest) (removalHostWitness, error) {
		calls++
		if actual != req {
			t.Fatal("checker received wrong target")
		}
		return w, nil
	})
	first, err := checkRemovalHost(ctx, checker, req)
	second, err2 := checkRemovalHost(ctx, checker, req)
	if err != nil || err2 != nil || first == "" || first != second || calls != 2 || w != base {
		t.Fatal("unbound witness must be stable, immutable, and freshly checked")
	}
	for _, mutate := range []func(*removalHostWitness){
		func(w *removalHostWitness) { w.HostInstance = "host-incarnation-2" },
		func(w *removalHostWitness) { w.BindingRevision = "revision-2" },
		func(w *removalHostWitness) { w.State, w.BindingCount = "closed", 1 },
		func(w *removalHostWitness) { w.State, w.BindingCount = "closed", 128 },
	} {
		w = base
		mutate(&w)
		if got, err := checkRemovalHost(ctx, checker, req); err != nil || got == first {
			t.Fatalf("authority change was not bound: %v", err)
		}
	}
	for _, mutate := range []func(*removalHostWitness){
		func(w *removalHostWitness) { w.Version = 2 },
		func(w *removalHostWitness) { w.OperationID = "stale" },
		func(w *removalHostWitness) { w.RepoID = digest("wrong repo") },
		func(w *removalHostWitness) { w.CheckoutID = "wrong checkout" },
		func(w *removalHostWitness) { w.CheckoutRef = digest("stale target") },
		func(w *removalHostWitness) { w.HostInstance = "" },
		func(w *removalHostWitness) { w.BindingRevision = "" },
		func(w *removalHostWitness) { w.HostInstance = "host\ninvalid" },
		func(w *removalHostWitness) { w.BindingRevision = strings.Repeat("x", 257) },
		func(w *removalHostWitness) { w.State = "unknown" },
		func(w *removalHostWitness) { w.State = "unavailable" },
		func(w *removalHostWitness) { w.State = "open" },
		func(w *removalHostWitness) { w.State = "closed" },
		func(w *removalHostWitness) { w.BindingCount = 1 },
		func(w *removalHostWitness) { w.BindingCount = -1 },
		func(w *removalHostWitness) { w.State, w.BindingCount = "closed", 129 },
	} {
		w = base
		mutate(&w)
		if got, err := checkRemovalHost(ctx, checker, req); err == nil || got != "" {
			t.Fatalf("invalid witness approved: %+v", w)
		}
	}
	for _, failure := range []error{errors.New("private host detail"), ErrOperationBusy, ErrOperationConflict, context.Canceled} {
		bad := removalHostCheckFunc(func(context.Context, removalHostRequest) (removalHostWitness, error) { return base, failure })
		if got, err := checkRemovalHost(ctx, bad, req); got != "" || err == nil || strings.Contains(err.Error(), "private host detail") {
			t.Fatal("checker error granted permission or leaked details")
		}
	}
	lateCtx, lateCancel := context.WithCancel(ctx)
	late := removalHostCheckFunc(func(context.Context, removalHostRequest) (removalHostWitness, error) {
		lateCancel()
		return base, nil
	})
	if got, err := checkRemovalHost(lateCtx, late, req); got != "" || err != ErrStateBlocked {
		t.Fatal("authority response after cancellation approved removal")
	}
	w = base
	before := calls
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := checkRemovalHost(canceled, checker, req); got != "" || err != ErrStateBlocked || calls != before {
		t.Fatal("canceled authority check was invoked or approved")
	}
	for _, invalid := range []removalHostRequest{
		{}, {OperationID: "not-uuid", RepoID: req.RepoID, CheckoutID: req.CheckoutID, CheckoutRef: req.CheckoutRef},
		{OperationID: req.OperationID, RepoID: "bad", CheckoutID: req.CheckoutID, CheckoutRef: req.CheckoutRef},
		{OperationID: req.OperationID, RepoID: req.RepoID, CheckoutID: "bad", CheckoutRef: req.CheckoutRef},
		{OperationID: req.OperationID, RepoID: req.RepoID, CheckoutID: req.CheckoutID, CheckoutRef: "bad"},
	} {
		if got, err := checkRemovalHost(ctx, checker, invalid); got != "" || err != ErrStateBlocked || calls != before {
			t.Fatal("invalid request reached authority")
		}
	}
}
