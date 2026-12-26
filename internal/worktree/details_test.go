package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/store"
)

func detailsSelection(t *testing.T, source, target string) DetailsSelection {
	t.Helper()
	s, err := Discover(fixtureContext(t), source)
	if err != nil {
		t.Fatal(err)
	}
	selection := DetailsSelection{SourceDir: s.Repository.SourceDir, RepositoryID: s.Repository.ID, CommonDir: s.Repository.CommonDir, Path: target}
	for _, c := range s.Checkouts {
		if c.Path == source {
			selection.SourceReference = c.CheckoutRef
		}
		if c.Path == target {
			selection.CheckoutRef, selection.CheckoutID = c.CheckoutRef, c.CheckoutID
		}
	}
	return selection
}

func TestCheckoutDetailsUnmanagedMainLinkedAndMissing(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	linked := filepath.Join(t.TempDir(), "unmanaged")
	fixtureGit(t, root, "worktree", "add", "--detach", linked)
	fixtureGit(t, root, "worktree", "lock", linked)
	for _, source := range []string{root, linked} {
		for _, target := range []string{root, linked} {
			selection := detailsSelection(t, source, target)
			before := removalAdmissionSnapshot(t, root, linked, storage)
			got, err := e.ReadCheckoutDetails(fixtureContext(t), selection)
			if err != nil {
				t.Fatal(err)
			}
			if got.PrivateFiles.State != "unconfigured" || got.PrivateFiles.Files != nil || got.Checkout.CheckoutID != nil || got.Checkout.Attachment != "unknown" || got.Checkout.Host != "unknown" {
				t.Fatalf("unexpected details: %+v", got)
			}
			if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, linked, storage)) {
				t.Fatal("details wrote filesystem")
			}
		}
	}
	if err := os.RemoveAll(linked); err != nil {
		t.Fatal(err)
	}
	selection := detailsSelection(t, root, linked)
	got, err := e.ReadCheckoutDetails(fixtureContext(t), selection)
	if err != nil || got.Checkout.Available || got.PrivateFiles.State != "unavailable" {
		t.Fatalf("missing target: %+v %v", got, err)
	}
}

func TestCheckoutDetailsRejectStaleSelectionAndCanceled(t *testing.T) {
	root, e, _ := checkpointFixture(t)
	selection := detailsSelection(t, root, root)
	for _, change := range []func(*DetailsSelection){
		func(s *DetailsSelection) { s.RepositoryID = "wrong" },
		func(s *DetailsSelection) { s.CommonDir += "-wrong" },
		func(s *DetailsSelection) { s.SourceReference = "wrong" },
		func(s *DetailsSelection) { s.CheckoutRef = "wrong" },
		func(s *DetailsSelection) { id := "wrong"; s.CheckoutID = &id },
		func(s *DetailsSelection) { s.SourceDir = filepath.Join(root, "subdir") },
	} {
		changed := selection
		change(&changed)
		if _, err := e.ReadCheckoutDetails(fixtureContext(t), changed); err == nil {
			t.Fatal("stale selection accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.ReadCheckoutDetails(ctx, selection); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	if err := os.Rename(root, root+"-retained"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "init", "-b", "main")
	fixtureGit(t, root, "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "replacement")
	if _, err := e.ReadCheckoutDetails(fixtureContext(t), selection); err == nil {
		t.Fatal("replaced source accepted")
	}
}

func TestCheckoutDetailsPinnedRootsBusyRegistryAndRegisteredID(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	request := createRequest(t, e, checkpointRequest(t, root, "create", CreateParams{BranchMode: "new", Path: filepath.Join(storage, "created")}))
	record := createCompleted(t, e.createReviewed(fixtureContext(t), request))
	selection := detailsSelection(t, root, record.Plan.Path)
	selection.CheckoutID = &record.CheckoutID
	before := removalAdmissionSnapshot(t, root, storage)
	got, err := e.ReadCheckoutDetails(fixtureContext(t), selection)
	if err != nil || got.Checkout.CheckoutID == nil || *got.Checkout.CheckoutID != record.CheckoutID || got.PrivateFiles.State != "unconfigured" {
		t.Fatalf("registered target refused: %+v %v", got, err)
	}
	wrong := e
	wrong.DataRoot += "-wrong"
	if _, err := wrong.ReadCheckoutDetails(fixtureContext(t), selection); err == nil {
		t.Fatal("wrong pinned data root accepted")
	}
	wrong = e
	wrong.StateRoot += "-wrong"
	if _, err := wrong.ReadCheckoutDetails(fixtureContext(t), selection); err == nil {
		t.Fatal("wrong pinned state root accepted")
	}
	if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, storage)) {
		t.Fatal("details changed lifecycle state")
	}
	owner, err := AcquireOwner(fixtureContext(t), e, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	if _, err := e.ReadCheckoutDetails(fixtureContext(t), selection); !errors.Is(err, ErrOperationBusy) {
		t.Fatalf("busy registry not refused: %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	// Replace only the linked physical root while retaining its Git marker.
	retained := record.Plan.Path + "-retained"
	if err := os.Rename(record.Plan.Path, retained); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(record.Plan.Path, 0700); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(retained, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(record.Plan.Path, ".git"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReadCheckoutDetails(fixtureContext(t), selection); err == nil {
		t.Fatal("replaced target accepted")
	}
}

func TestCheckoutDetailsPrivateStateProjection(t *testing.T) {
	root, e, storage := checkpointFixture(t)
	m, err := store.New(root, e.DataRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "local.env"), []byte("private value"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Track("local.env"); err != nil {
		t.Fatal(err)
	}
	selection := detailsSelection(t, root, root)
	check := func(want string) {
		t.Helper()
		before := removalAdmissionSnapshot(t, root, storage)
		got, err := e.ReadCheckoutDetails(fixtureContext(t), selection)
		if err != nil || got.PrivateFiles.State != want {
			t.Fatalf("private state %s: %+v %v", want, got, err)
		}
		if want == "observed" {
			if !reflect.DeepEqual(got.PrivateFiles.Files, []PrivateFileStatus{{"local.env", "linked"}}) {
				t.Fatal("incorrect mapping metadata")
			}
		} else if got.PrivateFiles.Files != nil {
			t.Fatal("non-observed state exposed files")
		}
		if got.Checkout.Attachment != "unknown" || got.Checkout.Host != "unknown" {
			t.Fatal("metadata upgraded lifecycle success")
		}
		if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, root, storage)) {
			t.Fatal("private status projection wrote filesystem")
		}
	}
	check("observed")
	lock := filepath.Join(m.Root(), "lock")
	if err := os.WriteFile(lock, []byte("held"), 0600); err != nil {
		t.Fatal(err)
	}
	check("busy")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.Root(), "config.json"), []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	check("blocked")
}

func TestCheckoutDetailsReceiptScanCancellationStopsReads(t *testing.T) {
	_, _, owner, _ := arc47Owner(t)
	ns := owner.Namespace()
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	// Enumeration validates metadata, not receipt schemas. Cancel immediately
	// after one actual read, before its deliberately invalid body can be decoded.
	for i := 0; i < 3; i++ {
		id, err := NewOperationID()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ns.Root, "operations", id+".json"), []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := removalAdmissionSnapshot(t, ns.Root, ns.CommonDir)
	t.Run("enumeration", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reads := 0
		files, err := namespaceReceiptFilesUsing(ctx, ns, func(path string, max int64) (StateFile, error) {
			reads++
			f, err := readPrivateFile(path, max)
			cancel()
			return f, err
		})
		if !errors.Is(err, context.Canceled) || reads != 1 || files != nil {
			t.Fatalf("continued enumeration after cancellation: reads=%d err=%v", reads, err)
		}
	})
	t.Run("registry-processing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reads := 0
		_, _, records, stamp, err := readRegistryScopeUsing(ctx, ns, func(ns Namespace, id string) (StateFile, error) {
			reads++
			f, err := readNamespaceReceipt(ns, id)
			cancel()
			return f, err
		})
		if !errors.Is(err, context.Canceled) || reads != 1 || records != nil || stamp != "" {
			t.Fatalf("continued receipt validation after cancellation: reads=%d err=%v", reads, err)
		}
	})
	if !reflect.DeepEqual(before, removalAdmissionSnapshot(t, ns.Root, ns.CommonDir)) {
		t.Fatal("canceled readers changed metadata")
	}
}

// Cancel at a deterministic cooperative checkpoint, without a timer or shared
// hook. Returning the underlying Err still obeys the Context error contract.
type detailsCheckpointContext struct {
	context.Context
	cancel     context.CancelFunc
	checks, at int
}

func (c *detailsCheckpointContext) Err() error {
	c.checks++
	if c.checks == c.at {
		c.cancel()
	}
	return c.Context.Err()
}

func TestCheckoutDetailsValidationCancellationStopsRecords(t *testing.T) {
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &detailsCheckpointContext{Context: base, cancel: cancel, at: 10}
	records := make([]Receipt, 8)
	// Eight map-population checks, then cancellation at the second validation.
	// Processing that record instead of stopping would return a schema error.
	records[1].Intent.Action = attachmentRetryAction
	err := validateAttachmentRetryRelationsContext(ctx, RegistryState{}, records)
	if !errors.Is(err, context.Canceled) || ctx.checks != 10 {
		t.Fatalf("validation continued after checkpoint: checks=%d err=%v", ctx.checks, err)
	}
}

func TestCheckoutDetailsProbeReplacementFences(t *testing.T) {
	for _, replace := range []string{"source", "target"} {
		t.Run(replace, func(t *testing.T) {
			root, e, _ := checkpointFixture(t)
			target := filepath.Join(t.TempDir(), "linked")
			fixtureGit(t, root, "worktree", "add", "--detach", target)
			selection := detailsSelection(t, root, target)
			called := false
			got, err := e.readCheckoutDetails(fixtureContext(t), selection, func(ctx context.Context, path, data string) (store.StatusObservation, error) {
				called = true
				status, err := store.ObserveStatus(ctx, path, data)
				if err != nil {
					t.Fatal(err)
				}
				victim := root
				if replace == "target" {
					victim = target
				}
				if err := os.Rename(victim, victim+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(victim, 0700); err != nil {
					t.Fatal(err)
				}
				if replace == "target" {
					b, err := os.ReadFile(filepath.Join(victim+"-retained", ".git"))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(victim, ".git"), b, 0600); err != nil {
						t.Fatal(err)
					}
				}
				return status, nil
			})
			if !called || err == nil || !reflect.DeepEqual(got, CheckoutDetails{}) {
				t.Fatal("mixed probe-time identities escaped refusal")
			}
		})
	}
}
