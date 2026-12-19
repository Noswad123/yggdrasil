//go:build linux || darwin

package worktree

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"yggdrasil/internal/store"
)

type removalAdmissionFixture struct {
	root, storage string
	e             Engine
	l             *Ledger
	parent        Receipt
	m             *store.Manager
}

func removalAdmissionNew(t *testing.T, initialized bool) removalAdmissionFixture {
	t.Helper()
	var f removalAdmissionFixture
	if initialized {
		f.root, f.e, f.storage, f.m = attachmentFixture(t)
	} else {
		f.root, f.e, f.storage = checkpointFixture(t)
	}
	// A committed ordinary file permits independent tracked and staged loss cases.
	createWrite(t, filepath.Join(f.root, "ordinary"), "original\n", 0600)
	fixtureGit(t, f.root, "add", "ordinary")
	fixtureGit(t, f.root, "-c", "commit.gpgsign=false", "commit", "-m", "ordinary fixture")
	req := createRequest(t, f.e, checkpointRequest(t, f.root, "create", CreateParams{
		BranchMode: "new", Branch: "removal-admission", Path: filepath.Join(f.storage, "target"),
	}))
	r := f.e.createReviewed(fixtureContext(t), req)
	if initialized {
		f.parent = attachmentSucceeded(t, r, "succeeded", 2)
		attachmentLinks(t, f.parent.Plan.Path, f.m)
	} else {
		f.parent = createCompleted(t, r)
		createAbsent(t, f.e.DataRoot)
	}
	if f.parent.AttachmentConsent == nil || f.parent.AttachmentConsent.Initialized != initialized || !removalParentEligible(f.parent) {
		t.Fatal("fixture lacks original known creation consent")
	}
	f.l = reconciliationAcquire(t, f.root, f.e)
	return f
}

func (f removalAdmissionFixture) params() RemoveParams {
	return RemoveParams{CheckoutID: f.parent.CheckoutID, CheckoutRef: f.parent.CheckoutRef,
		Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: f.parent.CheckoutRef, Confirmed: true}}
}

func removalAdmissionWitness(req removalHostRequest) removalHostWitness {
	return removalHostWitness{Version: 1, OperationID: req.OperationID, RepoID: req.RepoID,
		CheckoutID: req.CheckoutID, CheckoutRef: req.CheckoutRef, HostInstance: "fixture-host",
		BindingRevision: "fixture-v1", State: "unbound", BindingCount: 0}
}

// This checker deliberately exposes no stop, close, process-group or execution API.
type removalAdmissionRoleChecker struct {
	t     *testing.T
	f     removalAdmissionFixture
	calls int
}

func (c *removalAdmissionRoleChecker) CheckRemoval(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
	c.t.Helper()
	c.calls++
	if req.OperationID != arc47OtherOperation || req.RepoID != c.f.l.owner.ns.RepoID || req.CheckoutID != c.f.parent.CheckoutID || req.CheckoutRef != c.f.parent.CheckoutRef {
		c.t.Fatal("host request was not bound to the new operation and registered target")
	}
	return removalAdmissionWitness(req), nil
}

type removalAdmissionNode struct {
	info os.FileInfo
	data string
}

// WalkDir and Lstat never follow private or ordinary symlinks. Keeping FileInfo
// also detects byte-identical replacement of receipts, registry and owner controls.
func removalAdmissionSnapshot(t *testing.T, roots ...string) map[string]removalAdmissionNode {
	t.Helper()
	nodes := map[string]removalAdmissionNode{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			n := removalAdmissionNode{info: info}
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				n.data, err = os.Readlink(path)
			case info.Mode().IsRegular():
				var b []byte
				b, err = os.ReadFile(path)
				n.data = string(b)
			}
			nodes[path] = n
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return nodes
}

func removalAdmissionUnchanged(t *testing.T, before, after map[string]removalAdmissionNode) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("review changed filesystem entry count: %d -> %d", len(before), len(after))
	}
	for path, b := range before {
		a, ok := after[path]
		if !ok || !os.SameFile(b.info, a.info) || b.data != a.data || b.info.Mode() != a.info.Mode() || b.info.Size() != a.info.Size() || !b.info.ModTime().Equal(a.info.ModTime()) {
			t.Fatalf("review changed bytes, identity or metadata of %q", path)
		}
	}
}

func removalAdmissionReview(t *testing.T, f removalAdmissionFixture, p RemoveParams, host removalHostChecker) (protectedRemovalReview, error) {
	t.Helper()
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	got, err := f.l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, p, host)
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
	if !reflect.DeepEqual(arc47Read(t, f.l.owner, f.parent.OperationID), f.parent) {
		t.Fatal("review changed original creation receipt")
	}
	createAbsent(t, filepath.Join(f.l.owner.ns.Root, "operations", arc47OtherOperation+".json"))
	if err != nil && !reflect.DeepEqual(got, protectedRemovalReview{}) {
		t.Fatalf("refused review leaked partial authority: %+v", got)
	}
	return got, err
}

func removalAdmissionHash(t *testing.T, name, value string) {
	t.Helper()
	b, err := hex.DecodeString(value)
	if err != nil || len(b) != 32 || strings.ToLower(value) != value {
		t.Fatalf("%s is not a SHA-256 digest: %q", name, value)
	}
}

func TestRemovalAdmissionCleanReadOnly(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "known absent store", true: "attached file and directory"}[initialized], func(t *testing.T) {
			f := removalAdmissionNew(t, initialized)
			if initialized {
				status := fixtureGit(t, f.parent.Plan.Path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching")
				for _, entry := range []string{"!! .env.arc47\x00", "!! local/directory\x00"} {
					if !strings.Contains(status, entry) {
						t.Fatalf("fixture must exercise actual ignored private entry %q: %q", entry, status)
					}
				}
			}
			checker := &removalAdmissionRoleChecker{t: t, f: f}
			p := f.params()
			got, err := removalAdmissionReview(t, f, p, checker)
			if err != nil {
				t.Fatalf("clean protected review: %v", err)
			}
			if checker.calls != 2 || got.Loss.Dirty || got.Loss.Entries != 0 || got.Intent.Action != "remove" || got.Plan.Action != "remove" || got.Plan.OperationID != arc47OtherOperation || got.Plan.CheckoutRef != p.CheckoutRef || got.Plan.Mode != p.Mode || got.Plan.Force || !reflect.DeepEqual(got.Plan.QuiescenceAck, p.QuiescenceAck) || got.Plan.Path != f.parent.Plan.Path || got.Plan.Branch != f.parent.Plan.Branch || got.Plan.BaseCommit != f.parent.Plan.BaseCommit || got.RegistryID != f.parent.RegistryID || got.CheckoutID != f.parent.CheckoutID || got.CreationOperationID != f.parent.OperationID || got.ParentRevision != f.parent.Revision {
				t.Fatalf("incorrect clean observations: %+v (host calls %d)", got, checker.calls)
			}
			var intentParams RemoveParams
			if err := json.Unmarshal(got.Intent.Params, &intentParams); err != nil || !reflect.DeepEqual(intentParams, p) {
				t.Fatal("intent lost removal parameters", err)
			}
			identity, err := PathIdentity(f.parent.Plan.Path)
			if err != nil || got.TargetRootIdentity != identity || identity == "" {
				t.Fatal("review did not bind target root identity", err)
			}
			for name, value := range map[string]string{"parent identity": got.ParentIdentityDigest, "parent receipt": got.ParentReceiptDigest, "scope": got.ScopeDigest, "protection": got.ProtectionDigest, "host": got.HostDigest, "loss": got.Loss.Digest, "plan": got.Plan.Digest} {
				removalAdmissionHash(t, name, value)
			}
			if initialized {
				attachmentLinks(t, f.parent.Plan.Path, f.m)
			} else {
				createAbsent(t, f.e.DataRoot)
			}
		})
	}
}

func TestRemovalAdmissionOperatorAndHostRefusals(t *testing.T) {
	f := removalAdmissionNew(t, false)
	for _, force := range []bool{false, true} {
		for _, name := range []string{"missing ack", "unconfirmed", "wrong ack ref", "wrong mode", "nil checker", "open", "unknown", "unavailable", "checker error", "stale operation", "wrong target"} {
			t.Run(name+map[bool]string{false: "", true: "/force"}[force], func(t *testing.T) {
				p := f.params()
				p.Force = force
				var checker removalHostChecker = removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
					w := removalAdmissionWitness(req)
					switch name {
					case "open", "unknown", "unavailable":
						w.State = name
					case "checker error":
						return w, errors.New("fixture unavailable")
					case "stale operation":
						w.OperationID = f.parent.OperationID
					case "wrong target":
						w.CheckoutRef = digest("different target")
					}
					return w, nil
				})
				switch name {
				case "missing ack":
					p.QuiescenceAck = nil
				case "unconfirmed":
					p.QuiescenceAck.Confirmed = false
				case "wrong ack ref":
					p.QuiescenceAck.CheckoutRef = digest("other ref")
				case "wrong mode":
					p.Mode = "automatic"
				case "nil checker":
					checker = nil
				}
				if _, err := removalAdmissionReview(t, f, p, checker); err == nil {
					t.Fatal("operator acknowledgement/force bypassed unavailable authority")
				}
			})
		}
	}
}

func TestRemovalAdmissionDirtyLoss(t *testing.T) {
	for _, kind := range []string{"tracked", "staged", "untracked", "leaf symlink", "ordinary ignored"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			target := f.parent.Plan.Path
			switch kind {
			case "tracked", "staged":
				createWrite(t, filepath.Join(target, "ordinary"), "changed\n", 0600)
				if kind == "staged" {
					fixtureGit(t, target, "add", "ordinary")
				}
			case "untracked":
				createWrite(t, filepath.Join(target, "loose"), "untracked\n", 0600)
			case "leaf symlink":
				outside := filepath.Join(f.storage, "canonical-outside")
				createWrite(t, outside, attachmentFixtureValue, 0600)
				if err := os.Symlink(outside, filepath.Join(target, "loose")); err != nil {
					t.Fatal(err)
				}
			case "ordinary ignored":
				createWrite(t, filepath.Join(f.root, ".git", "info", "exclude"), "ignored-loss\n", 0600)
				createWrite(t, filepath.Join(target, "ignored-loss"), "not private\n", 0600)
			}
			checker := &removalAdmissionRoleChecker{t: t, f: f}
			p := f.params()
			if _, err := removalAdmissionReview(t, f, p, checker); err == nil {
				t.Fatal("non-force review accepted ordinary loss")
			}
			p.Force = true
			got, err := removalAdmissionReview(t, f, p, checker)
			if kind == "ordinary ignored" {
				if err == nil {
					t.Fatal("force bypassed unqualified ignored content")
				}
				return
			}
			if err != nil || !got.Loss.Dirty || got.Loss.Entries == 0 || !got.Plan.Force {
				t.Fatalf("force did not disclose ordinary loss: %+v %v", got, err)
			}
			removalAdmissionHash(t, "dirty loss", got.Loss.Digest)
			path := filepath.Join(target, "ordinary")
			if kind == "untracked" {
				path = filepath.Join(target, "loose")
			}
			if kind != "leaf symlink" {
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				stamp := info.ModTime().Add(2 * time.Second)
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
				next, err := removalAdmissionReview(t, f, p, checker)
				if err != nil || next.Loss.Digest == got.Loss.Digest {
					t.Fatal("metadata-only dirty change was not bound", err)
				}
			}
		})
	}
}

func TestRemovalAdmissionUnsupportedLossRefusedEvenForce(t *testing.T) {
	for _, kind := range []string{"assume unchanged", "skip worktree", "embedded repository"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			target := f.parent.Plan.Path
			switch kind {
			case "assume unchanged", "skip worktree":
				flag, prefix := "--assume-unchanged", "h ordinary"
				if kind == "skip worktree" {
					flag, prefix = "--skip-worktree", "S ordinary"
				}
				fixtureGit(t, target, "update-index", flag, "ordinary")
				createWrite(t, filepath.Join(target, "ordinary"), "hidden tracked loss\n", 0600)
				if got := fixtureGit(t, target, "ls-files", "-v", "--", "ordinary"); got != prefix {
					t.Fatalf("fixture did not set index flag: %q", got)
				}
				if got := fixtureGit(t, target, "status", "--porcelain=v1", "--untracked-files=all"); got != "" {
					t.Fatalf("fixture must hide modified tracked content from status: %q", got)
				}
			case "embedded repository":
				nested := filepath.Join(target, "embedded")
				if err := os.Mkdir(nested, 0700); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, nested, "init", "-b", "main")
				fixtureGit(t, nested, "config", "core.hooksPath", os.DevNull)
				fixtureGit(t, nested, "config", "core.fsmonitor", "false")
				createWrite(t, filepath.Join(nested, ".gitignore"), "ignored-payload\n", 0600)
				fixtureGit(t, nested, "add", ".gitignore")
				fixtureGit(t, nested, "-c", "commit.gpgsign=false", "commit", "-m", "owned embedded fixture")
				createWrite(t, filepath.Join(nested, "ignored-payload"), "must survive review\n", 0600)
				if got := fixtureGit(t, nested, "check-ignore", "ignored-payload"); got != "ignored-payload" {
					t.Fatalf("embedded payload is not ignored: %q", got)
				}
				status := fixtureGit(t, target, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching")
				if !strings.Contains(status, "?? embedded/\x00") || strings.Contains(status, "ignored-payload") {
					t.Fatalf("fixture did not collapse embedded ignored loss: %q", status)
				}
			}
			for _, force := range []bool{false, true} {
				p := f.params()
				p.Force = force
				if _, err := removalAdmissionReview(t, f, p, &removalAdmissionRoleChecker{t: t, f: f}); !errors.Is(err, ErrOperationConflict) {
					t.Fatalf("unsupported loss with force=%v: got %v, want ErrOperationConflict", force, err)
				}
			}
		})
	}
}

func TestRemovalAdmissionPrivateLossRefusedEvenForce(t *testing.T) {
	for _, kind := range []string{"file copy", "directory copy", "wrong link", "parent link", "ignored parent"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, true)
			target := f.parent.Plan.Path
			file := filepath.Join(target, ".env.arc47")
			dir := filepath.Join(target, "local", "directory")
			switch kind {
			case "file copy", "wrong link":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if kind == "file copy" {
					createWrite(t, file, attachmentFixtureValue, 0600)
				} else if err := os.Symlink(filepath.Join(f.storage, "wrong-private-target"), file); err != nil {
					t.Fatal(err)
				}
			case "directory copy":
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				createWrite(t, filepath.Join(dir, "entry"), attachmentFixtureValue, 0600)
			case "parent link":
				outside := filepath.Join(f.storage, "saved-local")
				if err := os.Rename(filepath.Join(target, "local"), outside); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(target, "local")); err != nil {
					t.Fatal(err)
				}
			case "ignored parent":
				createWrite(t, filepath.Join(f.root, ".git", "info", "exclude"), ".env.arc47\nlocal/\n", 0600)
				createWrite(t, filepath.Join(target, "local", "other"), "ordinary ignored sibling\n", 0600)
				status := fixtureGit(t, target, "status", "--porcelain=v1", "-z", "--ignored=matching", "--untracked-files=all")
				if !strings.Contains(status, "!! local/\x00") {
					t.Fatalf("fixture did not expose ignored parent: %q", status)
				}
			}
			p := f.params()
			p.Force = true
			if _, err := removalAdmissionReview(t, f, p, &removalAdmissionRoleChecker{t: t, f: f}); err == nil {
				t.Fatal("force approved detached, redirected or ambiguous private loss")
			}
		})
	}
}

func TestRemovalAdmissionOriginalConsentNotRecaptured(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		t.Run(map[bool]string{false: "initialize after creation", true: "allowlist drift"}[initialized], func(t *testing.T) {
			f := removalAdmissionNew(t, initialized)
			if !initialized {
				m, err := store.New(f.root, f.e.DataRoot)
				if err != nil {
					t.Fatal(err)
				}
				if err := m.Init(); err != nil {
					t.Fatal(err)
				}
			} else {
				createWrite(t, filepath.Join(f.root, "extra-private"), "fixture\n", 0600)
				if err := f.m.Track("extra-private"); err != nil {
					t.Fatal(err)
				}
			}
			p := f.params()
			p.Force = true
			if _, err := removalAdmissionReview(t, f, p, &removalAdmissionRoleChecker{t: t, f: f}); err == nil {
				t.Fatal("review silently recaptured changed consent")
			}
		})
	}
}

func TestRemovalAdmissionCurrentBranchAndHead(t *testing.T) {
	f := removalAdmissionNew(t, false)
	target := f.parent.Plan.Path
	fixtureGit(t, target, "checkout", "-b", "legitimate-new-branch")
	fixtureGit(t, target, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "target advanced")
	head := fixtureGit(t, target, "rev-parse", "HEAD")
	if head == f.parent.Plan.BaseCommit {
		t.Fatal("fixture did not advance HEAD")
	}
	createWrite(t, filepath.Join(f.root, "source-survives"), "outside selected target\n", 0600)
	got, err := removalAdmissionReview(t, f, f.params(), &removalAdmissionRoleChecker{t: t, f: f})
	if err != nil || got.Loss.Dirty || got.Plan.BaseCommit != head || got.Plan.Branch != "legitimate-new-branch" {
		t.Fatalf("historical creation branch/HEAD treated as current authority: %+v %v", got, err)
	}
	if fixtureGit(t, target, "rev-parse", "refs/heads/legitimate-new-branch") != head || fixtureGit(t, f.root, "rev-parse", "refs/heads/"+f.parent.Plan.Branch) != f.parent.Plan.BaseCommit {
		t.Fatal("review changed or deleted a branch")
	}
}

func TestRemovalAdmissionTargetAndScopeRefusals(t *testing.T) {
	for _, kind := range []string{"main", "unregistered", "replacement", "locked", "missing ref", "wrong ref", "hook lock", "pending global git"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			p := f.params()
			p.Force = true
			switch kind {
			case "main", "unregistered":
				path := f.root
				if kind == "unregistered" {
					path = filepath.Join(f.storage, "unregistered")
					fixtureGit(t, f.root, "worktree", "add", "-b", "unregistered", path)
				}
				snapshot, err := Discover(fixtureContext(t), f.root)
				if err != nil {
					t.Fatal(err)
				}
				c, code := selectCheckout(snapshot, "", path, "")
				if code != "" {
					t.Fatalf("cannot find raw fixture checkout %q: %s", path, code)
				}
				p.CheckoutID, p.Path, p.CheckoutRef = "", c.Path, c.CheckoutRef
				p.QuiescenceAck.CheckoutRef = c.CheckoutRef
			case "replacement":
				fixtureGit(t, f.root, "worktree", "remove", f.parent.Plan.Path)
				fixtureGit(t, f.root, "worktree", "add", "-b", "replacement", f.parent.Plan.Path)
			case "locked":
				fixtureGit(t, f.root, "worktree", "lock", f.parent.Plan.Path)
			case "missing ref":
				p.CheckoutRef = ""
			case "wrong ref":
				p.CheckoutRef = digest("different physical target")
			case "hook lock":
				createWrite(t, filepath.Join(f.l.owner.repo.CommonDir, managedHookLockName), "retained fixture fence", 0600)
			case "pending global git":
				intent, plan := arc47Plan(t, f.root, f.e, reconciliationAttemptA)
				pending := arc47Prepare(t, f.l, intent, plan)
				arc47Begin(t, f.l, pending, "git")
			}
			if _, err := removalAdmissionReview(t, f, p, &removalAdmissionRoleChecker{t: t, f: f}); err == nil {
				t.Fatal("force bypassed target identity or retained scope fence")
			}
		})
	}
}

func TestRemovalAdmissionRecheckDrift(t *testing.T) {
	for _, kind := range []string{"host revision", "parent receipt", "registry identity", "target inventory", "target root"} {
		t.Run(kind, func(t *testing.T) {
			f := removalAdmissionNew(t, false)
			before := removalAdmissionSnapshot(t, f.root, f.storage)
			calls := 0
			checker := removalHostCheckFunc(func(_ context.Context, req removalHostRequest) (removalHostWitness, error) {
				calls++
				w := removalAdmissionWitness(req)
				if calls != 2 {
					return w, nil
				}
				// Only fixture-owned direct writes: review already holds the owner lock.
				switch kind {
				case "host revision":
					w.BindingRevision = "fixture-v2"
				case "parent receipt":
					path := filepath.Join(f.l.owner.ns.Root, "operations", f.parent.OperationID+".json")
					changed := f.parent
					changed.Revision++
					b, err := json.Marshal(changed)
					if err != nil {
						t.Fatal(err)
					}
					createWrite(t, path, string(b), 0600)
				case "registry identity":
					file, err := readNamespaceRegistry(f.l.owner.ns)
					if err != nil {
						t.Fatal(err)
					}
					path := filepath.Join(f.l.owner.ns.Root, "operations", "checkouts.json")
					if err := os.Rename(path, filepath.Join(f.storage, "original-registry")); err != nil {
						t.Fatal(err)
					}
					createWrite(t, path, string(file.Data), 0600)
				case "target inventory":
					fixtureGit(t, f.parent.Plan.Path, "checkout", "-b", "changed-during-review")
				case "target root":
					saved := filepath.Join(f.storage, "saved-target")
					if err := os.Rename(f.parent.Plan.Path, saved); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(saved, f.parent.Plan.Path); err != nil {
						t.Fatal(err)
					}
				}
				// Include the deliberate mutation, but no subsequent review writes.
				before = removalAdmissionSnapshot(t, f.root, f.storage)
				return w, nil
			})
			got, err := f.l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, f.params(), checker)
			removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
			if calls != 2 || err == nil || !reflect.DeepEqual(got, protectedRemovalReview{}) {
				t.Fatalf("drift was not refused: calls=%d result=%+v error=%v", calls, got, err)
			}
			if kind == "host revision" && !errors.Is(err, ErrPlanChanged) {
				t.Fatalf("host witness drift: got %v, want ErrPlanChanged", err)
			}
			if kind != "parent receipt" && !reflect.DeepEqual(arc47Read(t, f.l.owner, f.parent.OperationID), f.parent) {
				t.Fatal("review changed original creation receipt")
			}
			createAbsent(t, filepath.Join(f.l.owner.ns.Root, "operations", arc47OtherOperation+".json"))
		})
	}
}

func TestRemovalAdmissionActiveAttachmentRetryBlocks(t *testing.T) {
	root, e, l, parent := retryParentFixture(t)
	f := removalAdmissionFixture{root: root, storage: filepath.Dir(e.DataRoot), e: e, l: l, parent: parent}
	review := retryStateReview(t, l, parent, reconciliationAttemptA)
	retryStatePrepare(t, l, parent, review)
	p := f.params()
	p.Force = true
	checker := &removalAdmissionRoleChecker{t: t, f: f}
	if _, err := removalAdmissionReview(t, f, p, checker); err == nil {
		t.Fatal("active attachment retry did not reserve target")
	}
	if checker.calls != 0 {
		t.Fatal("active retry was not rejected before host observation")
	}
}

func TestRemovalAdmissionRequiresHealthyOwnerAndFreshOperation(t *testing.T) {
	f := removalAdmissionNew(t, false)
	checker := &removalAdmissionRoleChecker{t: t, f: f}
	before := removalAdmissionSnapshot(t, f.root, f.storage)
	for _, id := range []string{f.parent.OperationID, "not-an-operation-id"} {
		got, err := f.l.reviewProtectedRemoval(fixtureContext(t), id, f.params(), checker)
		if err == nil || !reflect.DeepEqual(got, protectedRemovalReview{}) {
			t.Fatal("review reused creation operation or accepted malformed operation ID")
		}
	}
	for _, l := range []*Ledger{nil, NewLedger(nil)} {
		if _, err := l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, f.params(), checker); err == nil {
			t.Fatal("review acquired or invented missing ownership")
		}
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
	if err := f.l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	before = removalAdmissionSnapshot(t, f.root, f.storage)
	if _, err := f.l.reviewProtectedRemoval(fixtureContext(t), arc47OtherOperation, f.params(), checker); err == nil {
		t.Fatal("review accepted closed ownership")
	}
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, f.root, f.storage))
	if checker.calls != 0 {
		t.Fatal("invalid ownership or operation reached host authority")
	}
}

func TestRemovalAdmissionParentEligibility(t *testing.T) {
	f := removalAdmissionNew(t, false)
	for _, kind := range []string{"not create", "incomplete", "pending", "git unknown", "no consent", "managed hook", "no checkout UUID", "no registry UUID", "unhealthy release", "changed failed attachment"} {
		t.Run(kind, func(t *testing.T) {
			p := f.parent
			switch kind {
			case "not create":
				p.Intent.Action = "remove"
			case "incomplete":
				p.Status = "applying"
			case "pending":
				p.PendingPhase = "attachment"
			case "git unknown":
				p.Phases.Git.State = "unknown"
			case "no consent":
				p.AttachmentConsent = nil
			case "managed hook":
				p.ManagedHookDigest = digest("fixture managed hook")
			case "no checkout UUID":
				p.CheckoutID = ""
			case "no registry UUID":
				p.RegistryID = ""
			case "unhealthy release", "changed failed attachment":
				p.AttachmentEffects = &AttachmentEffects{ReleaseHealthy: kind != "unhealthy release", Changed: true}
				p.Phases.Attachment.State = "failed"
			}
			if removalParentEligible(p) {
				t.Fatal("ineligible parent admitted for protected review")
			}
		})
	}
}

func TestRemovalAdmissionPublicCapabilitiesDoNotAuthorizeUnregisteredTarget(t *testing.T) {
	f := removalAdmissionNew(t, false)
	if err := f.l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	root, e, storage := f.root, f.e, f.storage
	target := filepath.Join(storage, "public-target")
	fixtureGit(t, root, "worktree", "add", "-b", "public-target", target)
	c := checkpointOpen(t, e, root, target)
	p := RemoveParams{Path: c.Path, CheckoutRef: c.CheckoutRef, Mode: "operator_quiescent", QuiescenceAck: &QuiescenceAck{CheckoutRef: c.CheckoutRef, Confirmed: true}}
	before := removalAdmissionSnapshot(t, root, storage)
	caps := e.Handle(fixtureContext(t), checkpointRequest(t, root, "capabilities", struct{}{}))
	if caps.Error != nil || caps.Capabilities == nil || !reflect.DeepEqual(caps.Capabilities.Actions, []string{"capabilities", "list", "open", "create", "remove", "operation.inspect", "operation.retry", "operation.reconcile"}) || !reflect.DeepEqual(caps.Capabilities.ApplyActions, []string{"create", "remove", "operation.retry", "operation.reconcile"}) || caps.Capabilities.PresentationAdapters == nil || len(caps.Capabilities.PresentationAdapters) != 0 {
		t.Fatalf("incorrect reviewed public capabilities: %+v", caps)
	}
	req := checkpointRequest(t, root, "remove", p)
	req.OperationID = arc47OtherOperation
	checkpointError(t, e.Handle(fixtureContext(t), req), "operation_conflict")
	// A legacy bare preview is not public evidence, even with matching guards.
	snapshot, err := Discover(fixtureContext(t), root)
	if err != nil {
		t.Fatal(err)
	}
	legacy := e.removePreview(req, snapshot, p)
	if legacy.Error != nil || legacy.Plan == nil || legacy.Disposition != "preview" {
		t.Fatalf("internal preview fixture: %+v", legacy)
	}
	req.Apply, req.Plan = true, legacy.Plan
	req.Expected = &Expected{RepoID: req.Plan.RepoID, InventoryRevision: req.Plan.InventoryRevision, PlanDigest: req.Plan.Digest}
	checkpointError(t, e.Handle(fixtureContext(t), req), "operation_conflict")
	removalAdmissionUnchanged(t, before, removalAdmissionSnapshot(t, root, storage))
}
