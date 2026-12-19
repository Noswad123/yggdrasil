//go:build linux || darwin

package worktree

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func kernelWrite(o *Owner, id string, data []byte, expected *StateFile) (Publication, error) {
	var publication Publication
	err := o.withOwner(func() error { var err error; publication, err = o.writeReceiptFile(id, data, expected); return err })
	return publication, err
}

func kernelRead(t *testing.T, o *Owner, id string) StateFile {
	t.Helper()
	var file StateFile
	if err := o.withOwner(func() error { var err error; file, err = o.readReceiptFile(id); return err }); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestSecureIOExclusivePublicationAndPhysicalCAS(t *testing.T) {
	_, _, o := kernelOwner(t)
	data := []byte("first opaque receipt")
	if p, err := kernelWrite(o, checkpointOperationID, data, nil); err != nil || p != PublishedSynced {
		t.Fatalf("create: %v %v", p, err)
	}
	first := kernelRead(t, o, checkpointOperationID)
	if p, err := kernelWrite(o, checkpointOperationID, []byte("unknown bytes"), nil); !errors.Is(err, ErrOperationConflict) || p != NotPublished {
		t.Fatalf("exclusive conflict: %v %v", p, err)
	}
	if !sameStateFile(first, kernelRead(t, o, checkpointOperationID)) {
		t.Fatal("exclusive create changed existing bytes")
	}
	wrong := first
	wrong.Data = []byte("different")
	if p, err := kernelWrite(o, checkpointOperationID, []byte("second"), &wrong); !errors.Is(err, ErrStaleReceipt) || p != NotPublished {
		t.Fatalf("byte CAS: %v %v", p, err)
	}
	p := filepath.Join(o.ns.Root, "operations", checkpointOperationID+".json")
	if err := os.Rename(p, p+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	// Remove the saved file before directory enumeration: its presence itself
	// must be rejected, not mistaken for another receipt.
	if err := os.Remove(p + ".saved"); err != nil {
		t.Fatal(err)
	}
	if pub, err := kernelWrite(o, checkpointOperationID, []byte("second"), &first); !errors.Is(err, ErrStaleReceipt) || pub != NotPublished {
		t.Fatalf("identity CAS: %v %v", pub, err)
	}
	current := kernelRead(t, o, checkpointOperationID)
	if p, err := kernelWrite(o, checkpointOperationID, []byte("second"), &current); err != nil || p != PublishedSynced {
		t.Fatalf("replace: %v %v", p, err)
	}
	if got := kernelRead(t, o, checkpointOperationID); string(got.Data) != "second" || got.Identity == current.Identity {
		t.Fatal("CAS did not atomically replace object")
	}
}

func TestSecureIOUnsafeFilesAndEntriesArePreserved(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "mode", "oversize", "unknown-entry", "directory"} {
		t.Run(kind, func(t *testing.T) {
			_, _, o := kernelOwner(t)
			dir := filepath.Join(o.ns.Root, "operations")
			p := filepath.Join(dir, checkpointOperationID+".json")
			external := filepath.Join(t.TempDir(), "external")
			if err := os.WriteFile(external, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(external, p)
			case "hardlink":
				err = os.Link(external, p)
			case "mode":
				err = os.WriteFile(p, []byte("preserve"), 0644)
			case "oversize":
				err = os.WriteFile(p, bytes.Repeat([]byte("x"), MaxReceiptBytes+1), 0600)
			case "unknown-entry":
				p = filepath.Join(dir, "not-a-receipt")
				err = os.WriteFile(p, []byte("preserve"), 0600)
			case "directory":
				err = os.Mkdir(p, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(p)
			if err != nil {
				t.Fatal(err)
			}
			if kind != "unknown-entry" {
				if _, err := readNamespaceReceipt(o.ns, checkpointOperationID); err != ErrStateBlocked {
					t.Fatalf("unsafe selected read: %v", err)
				}
			}
			if err := o.withOwner(func() error { _, err := o.receiptFiles(); return err }); !errors.Is(err, ErrStateBlocked) {
				t.Fatalf("enumeration accepted %s: %v", kind, err)
			}
			if _, err := kernelWrite(o, checkpointOperationID, []byte("overwrite"), nil); !errors.Is(err, ErrStateBlocked) {
				t.Fatalf("write accepted %s: %v", kind, err)
			}
			after, err := os.Lstat(p)
			if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() {
				t.Fatal("unsafe entry changed")
			}
			b, err := os.ReadFile(external)
			if err != nil || string(b) != "preserve" {
				t.Fatal("external bytes changed")
			}
		})
	}
}

func TestSecureIOExclusivePublicationLosesRaceWithoutOverwrite(t *testing.T) {
	_, _, o := kernelOwner(t)
	o.hooks.publish = func(temp, target string, replace bool) error {
		if replace {
			t.Fatal("exclusive write requested replacement")
		}
		if err := os.WriteFile(target, []byte("other writer bytes"), 0600); err != nil {
			return err
		}
		return publishPrivate(temp, target, false)
	}
	if p, err := kernelWrite(o, checkpointOperationID, []byte("our bytes"), nil); p != NotPublished || err != ErrOperationConflict {
		t.Fatalf("exclusive race: %v %v", p, err)
	}
	if file := kernelRead(t, o, checkpointOperationID); string(file.Data) != "other writer bytes" {
		t.Fatal("exclusive publication overwrote unknown bytes")
	}
}

func TestSecureIOFailurePoisonsAndRetainsCommonFence(t *testing.T) {
	for _, failure := range []string{"file-sync", "directory-sync", "publication-before", "publication-after", "cleanup"} {
		t.Run(failure, func(t *testing.T) {
			root, e, o := kernelOwner(t)
			injected := errors.New("private injected failure")
			switch failure {
			case "file-sync":
				o.hooks.fileSync = func(*os.File) error { return injected }
			case "directory-sync":
				o.hooks.dirSync = func(string) error { return injected }
			case "publication-before":
				o.hooks.publish = func(string, string, bool) error { return injected }
			case "publication-after":
				o.hooks.publish = func(a, b string, replace bool) error {
					if err := publishPrivate(a, b, replace); err != nil {
						return err
					}
					return injected
				}
			case "cleanup":
				o.hooks.cleanup = func(string) error { return injected }
			}
			publication, err := kernelWrite(o, checkpointOperationID, []byte("opaque"), nil)
			want := PublishedUnconfirmed
			if failure == "file-sync" {
				want = NotPublished
			}
			if err != ErrStateBlocked || publication != want {
				t.Fatalf("failure classification: %v %v", publication, err)
			}
			if err := o.Close(); err != ErrStateBlocked {
				t.Fatalf("poison close: %v", err)
			}
			if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
				t.Fatalf("poison released fence: %v", err)
			}
			if err := o.withOwner(func() error { t.Fatal("poisoned callback entered"); return nil }); err != ErrStateBlocked {
				t.Fatal(err)
			}
		})
	}
}

func TestSecureIOReplacementPublicationErrorRetainsFence(t *testing.T) {
	root, e, o := kernelOwner(t)
	if _, err := kernelWrite(o, checkpointOperationID, []byte("before"), nil); err != nil {
		t.Fatal(err)
	}
	before := kernelRead(t, o, checkpointOperationID)
	o.hooks.publish = func(temp, target string, replace bool) error {
		if !replace {
			t.Fatal("expected CAS replacement")
		}
		if err := publishPrivate(temp, target, replace); err != nil {
			return err
		}
		return errors.New("rename returned an uncertain result")
	}
	publication, err := kernelWrite(o, checkpointOperationID, []byte("after"), &before)
	if err != ErrStateBlocked || publication != PublishedUnconfirmed {
		t.Fatal("uncertain replacement acknowledged", publication, err)
	}
	if err := o.Close(); err != ErrStateBlocked {
		t.Fatal("uncertain replacement unlocked", err)
	}
	if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
		t.Fatal("replacement error lost fence", err)
	}
}

func TestSecureIOReplacementCleanupFailureRetainsFence(t *testing.T) {
	root, e, o := kernelOwner(t)
	if _, err := kernelWrite(o, checkpointOperationID, []byte("before"), nil); err != nil {
		t.Fatal(err)
	}
	before := kernelRead(t, o, checkpointOperationID)
	o.hooks.publish = func(_, _ string, replace bool) error {
		if !replace {
			t.Fatal("expected replacement")
		}
		return errors.New("publication failed before rename")
	}
	o.hooks.cleanup = func(string) error { return errors.New("staged replacement cleanup failed") }
	if _, err := kernelWrite(o, checkpointOperationID, []byte("after"), &before); err != ErrStateBlocked {
		t.Fatal("failed replacement cleanup acknowledged", err)
	}
	if err := o.Close(); err != ErrStateBlocked {
		t.Fatal("cleanup failure unlocked", err)
	}
	if _, err := AcquireOwner(fixtureContext(t), e, root, false); err != ErrOperationBusy {
		t.Fatal("cleanup failure lost fence", err)
	}
	data, err := os.ReadFile(filepath.Join(o.Namespace().Root, "operations", checkpointOperationID+".json"))
	if err != nil || string(data) != "before" {
		t.Fatal("unpublished replacement changed old bytes", err)
	}
}

func TestSecureIOReadOnlyReceiptAndMissingRecord(t *testing.T) {
	root, e, o := kernelOwner(t)
	if err := o.withOwner(func() error { _, err := o.readReceiptFile(checkpointOperationID); return err }); err != ErrOperationNotFound {
		t.Fatal(err)
	}
	if _, err := kernelWrite(o, checkpointOperationID, []byte("opaque"), nil); err != nil {
		t.Fatal(err)
	}
	ns := o.Namespace()
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveNamespace(fixtureContext(t), e, root); err != nil {
		t.Fatal(err)
	}
	before := fixtureFiles(t, ns.Root)
	file, err := readNamespaceReceipt(ns, checkpointOperationID)
	if err != nil || string(file.Data) != "opaque" {
		t.Fatal(err)
	}
	checkpointUnchanged(t, ns.Root, before)
	if _, err := os.Lstat(filepath.Join(ns.CommonDir, ownerLockName)); !os.IsNotExist(err) {
		t.Fatal("historical read created lock")
	}
}

func TestSecureIOCloseSerializesWithWrite(t *testing.T) {
	_, _, o := kernelOwner(t)
	entered, release := make(chan struct{}), make(chan struct{})
	o.hooks.fileSync = func(f *os.File) error { close(entered); <-release; return f.Sync() }
	writeDone, closeDone := make(chan error, 1), make(chan error, 1)
	go func() { _, err := kernelWrite(o, checkpointOperationID, []byte("opaque"), nil); writeDone <- err }()
	<-entered
	go func() { closeDone <- o.Close() }()
	select {
	case err := <-closeDone:
		close(release)
		<-writeDone
		t.Fatalf("close passed in-flight write: %v", err)
	default:
	}
	close(release)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if err := <-closeDone; err != nil {
		t.Fatal(err)
	}
	if _, err := kernelWrite(o, checkpointOperationID, []byte("later"), nil); err != ErrStateBlocked {
		t.Fatal("closed writer accepted", err)
	}
}

func TestSecureIOReceiptBoundsAndCanonicalNames(t *testing.T) {
	_, _, o := kernelOwner(t)
	for _, id := range []string{"../escape", strings.ToUpper(checkpointOperationID), checkpointOperationID + ".json"} {
		if _, err := kernelWrite(o, id, []byte("x"), nil); err != ErrStateBlocked {
			t.Fatal("invalid name accepted", err)
		}
	}
	if _, err := kernelWrite(o, checkpointOperationID, make([]byte, MaxReceiptBytes+1), nil); err != ErrStateBlocked {
		t.Fatal("oversize accepted", err)
	}
	if p, err := kernelWrite(o, checkpointOperationID, make([]byte, MaxReceiptBytes), nil); p != PublishedSynced || err != nil {
		t.Fatalf("limit rejected: %v %v", p, err)
	}
}

func TestSecureIOEnumerationCapacityAndUnknownEntryBound(t *testing.T) {
	_, _, o := kernelOwner(t)
	dir := filepath.Join(o.ns.Root, "operations")
	for i := 0; i < MaxReceiptRecords; i++ {
		id := fmt.Sprintf("%08x-1234-4234-8234-123456789abc", i)
		if err := os.WriteFile(filepath.Join(dir, id+".json"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.withOwner(func() error {
		files, err := o.receiptFiles()
		if err != nil {
			return err
		}
		if len(files) != MaxReceiptRecords {
			t.Fatal("incorrect record bound")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p, err := kernelWrite(o, checkpointOperationID, []byte("x"), nil); p != NotPublished || err != ErrCapacityExceeded {
		t.Fatalf("capacity: %v %v", p, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unknown"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := o.withOwner(func() error { _, err := o.receiptFiles(); return err }); err != ErrStateBlocked {
		t.Fatal("unbounded enumeration", err)
	}
}
