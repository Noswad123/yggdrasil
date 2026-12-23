//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yggdrasil/internal/handoff"
)

type stagePublishFixture struct {
	path     string
	ns, proc *os.File
	root     rootSignature
	data     []byte
	closed   []*os.File
}

func newStagePublishFixture(t *testing.T) *stagePublishFixture {
	t.Helper()
	f := &stagePublishFixture{path: destinationTemp(t), data: []byte("{\"ready\":true}\n")}
	f.ns = destinationOpen(t, f.path)
	var err error
	f.root, err = signature(f.ns)
	if err != nil {
		t.Fatal(err)
	}
	f.proc, err = openStageProc()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.proc.Close() })
	t.Cleanup(func() {
		for _, file := range f.closed {
			destinationClosed(t, file)
		}
		if _, err := f.ns.Stat(); err != nil {
			t.Errorf("publisher closed caller namespace: %v", err)
		}
		if _, err := f.proc.Stat(); err != nil {
			t.Errorf("publisher closed caller proc anchor: %v", err)
		}
	})
	return f
}

func (f *stagePublishFixture) ops() stageIO {
	ops := nativeStageIO()
	closeFile := ops.close
	ops.close = func(file *os.File) error {
		f.closed = append(f.closed, file)
		return closeFile(file)
	}
	return ops
}

func (f *stagePublishFixture) publish(ctx context.Context, ops stageIO, checkpoint func(string) error) (stageState, bool, error) {
	return publishStageReady(ctx, f.ns, f.data, f.root, f.proc, ops, make([]byte, 7), checkpoint)
}

func (f *stagePublishFixture) metadata(t *testing.T, name string) stageState {
	t.Helper()
	file, state, err := stageObjectAt(f.ns, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return state
}

func (f *stagePublishFixture) absent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(f.path, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s should be absent: %v", name, err)
	}
}

func TestPublishStageReadySuccess(t *testing.T) {
	for _, data := range []string{"", "{\"ready\":true}\n"} {
		t.Run(fmt.Sprintf("bytes-%d", len(data)), func(t *testing.T) {
			f := newStagePublishFixture(t)
			f.data = []byte(data)
			ops := f.ops()
			nativeSync := ops.sync
			var events []string
			ops.sync = func(file *os.File) error {
				if file == f.ns {
					events = append(events, "namespace-sync")
				}
				return nativeSync(file)
			}
			var created stageState
			state, published, err := f.publish(context.Background(), ops, func(point string) error {
				events = append(events, point)
				switch point {
				case "before_link":
					created = f.metadata(t, ".ready-staging.json")
					if created.links != 1 {
						t.Fatal("staging file is not single-linked")
					}
					f.absent(t, "ready.json")
				case "after_link":
					stage := f.metadata(t, ".ready-staging.json")
					ready := f.metadata(t, "ready.json")
					if stage != ready || stage.links != 2 || stage.sig != created.sig || stage.size != created.size || stage.mtSec != created.mtSec || stage.mtNS != created.mtNS {
						t.Fatal("illegal link transition")
					}
				case "after_unlink":
					f.absent(t, ".ready-staging.json")
					if f.metadata(t, "ready.json").links != 1 {
						t.Fatal("ready file is not single-linked")
					}
				default:
					t.Fatalf("unexpected checkpoint %q", point)
				}
				return nil
			})
			if err != nil || !published || state != f.metadata(t, "ready.json") {
				t.Fatalf("publish = %+v, %t, %v", state, published, err)
			}
			want := []string{"namespace-sync", "before_link", "after_link", "after_unlink", "namespace-sync"}
			if !reflect.DeepEqual(events, want) {
				t.Fatalf("events = %v, want %v", events, want)
			}
			if state.sig != created.sig || state.size != created.size || state.mtSec != created.mtSec || state.mtNS != created.mtNS || state.links != 1 {
				t.Fatal("final state changed immutable creation fields")
			}
			sum := sha256.Sum256(f.data)
			control := handoff.File{Path: "ready.json", Size: int64(len(f.data)), SHA256: hex.EncodeToString(sum[:]), Mode: handoff.Regular}
			if err := verifyStageRegular(context.Background(), f.ns, control.Path, state, control, f.root, f.proc, ops, make([]byte, 3), true); err != nil {
				t.Fatalf("returned state cannot verify final control: %v", err)
			}
			f.absent(t, ".ready-staging.json")
		})
	}
}

func TestPublishStageReadyCreateOnly(t *testing.T) {
	for _, name := range []string{"ready.json", ".ready-staging.json"} {
		t.Run(name, func(t *testing.T) {
			f := newStagePublishFixture(t)
			path := filepath.Join(f.path, name)
			destinationFile(t, path, "existing marker")
			before := f.metadata(t, name)
			ops := f.ops()
			ops.unlink = func(int, string, int) error {
				t.Error("failure attempted rollback")
				return ErrIO
			}
			state, published, err := f.publish(context.Background(), ops, nil)
			if state != (stageState{}) || published || !errors.Is(err, ErrIO) || errors.Is(err, ErrPublication) {
				t.Fatalf("existing marker: %+v, %t, %v", state, published, err)
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil || string(data) != "existing marker" || f.metadata(t, name) != before {
				t.Fatal("existing marker was changed or adopted")
			}
		})
	}
}

func TestPublishStageReadyFailures(t *testing.T) {
	for _, fault := range []string{"write", "short-write", "chmod", "file-sync", "namespace-sync-before", "link", "unlink", "namespace-sync-after", "cancel-before", "cancel-before_link", "cancel-after_link", "cancel-after_unlink", "cancel-final-sync", "checkpoint-before_link", "checkpoint-after_link", "checkpoint-after_unlink"} {
		t.Run(fault, func(t *testing.T) {
			f := newStagePublishFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := f.ops()
			fake := errors.New("injected failure")
			want := ErrIO
			wantPublished := fault == "unlink" || fault == "namespace-sync-after" || fault == "cancel-after_link" || fault == "cancel-after_unlink" || fault == "cancel-final-sync" || fault == "checkpoint-after_link" || fault == "checkpoint-after_unlink"
			syncFile := ops.sync
			nsSyncs := 0
			ops.sync = func(file *os.File) error {
				if file == f.ns {
					nsSyncs++
					if fault == "namespace-sync-before" && nsSyncs == 1 || fault == "namespace-sync-after" && nsSyncs == 2 {
						return fake
					}
					if fault == "cancel-final-sync" && nsSyncs == 2 {
						cancel()
					}
				} else if fault == "file-sync" {
					return fake
				}
				return syncFile(file)
			}
			switch fault {
			case "write":
				ops.write = func(*os.File, []byte) (int, error) { return 0, fake }
			case "short-write":
				ops.write = func(file *os.File, data []byte) (int, error) { return file.Write(data[:len(data)-1]) }
			case "chmod":
				ops.chmod = func(*os.File, os.FileMode) error { return fake }
			case "link":
				ops.link = func(int, string, int, string, int) error { return fake }
			case "unlink":
				ops.unlink = func(int, string, int) error { return fake }
			case "cancel-before":
				cancel()
			}
			for _, point := range []string{"before", "before_link", "after_link", "after_unlink", "final-sync"} {
				if fault == "cancel-"+point {
					want = context.Canceled
				}
			}
			checkpoint := func(point string) error {
				if fault == "cancel-"+point {
					cancel()
				}
				if fault == "checkpoint-"+point {
					return fake
				}
				return nil
			}
			for _, point := range []string{"before_link", "after_link", "after_unlink"} {
				if fault == "checkpoint-"+point {
					want = fake
				}
			}
			state, published, err := f.publish(ctx, ops, checkpoint)
			if state != (stageState{}) || published != wantPublished || !errors.Is(err, want) || errors.Is(err, ErrPublication) != wantPublished {
				t.Fatalf("failure = %+v, %t, %v; want published=%t, cause=%v", state, published, err, wantPublished, want)
			}
			if published {
				f.metadata(t, "ready.json")
			} else {
				f.absent(t, "ready.json")
			}
			if fault == "unlink" || fault == "cancel-after_link" || fault == "checkpoint-after_link" {
				if f.metadata(t, ".ready-staging.json").links != 2 {
					t.Fatal("failure removed staged evidence")
				}
			}
		})
	}
}

func TestPublishStageReadyEveryCloseFailure(t *testing.T) {
	// Derive the close count from this implementation, then fail each owned FD
	// close independently. The injected operation still closes the real file.
	f := newStagePublishFixture(t)
	if _, _, err := f.publish(context.Background(), f.ops(), nil); err != nil {
		t.Fatal(err)
	}
	for failAt := 1; failAt <= len(f.closed); failAt++ {
		t.Run(fmt.Sprintf("close-%d", failAt), func(t *testing.T) {
			f := newStagePublishFixture(t)
			ops := f.ops()
			closeFile, link := ops.close, ops.link
			linked := false
			ops.link = func(a int, b string, c int, d string, flags int) error {
				err := link(a, b, c, d, flags)
				if err == nil {
					linked = true
				}
				return err
			}
			calls := 0
			ops.close = func(file *os.File) error {
				calls++
				err := closeFile(file)
				if calls == failAt {
					return errors.New("injected close failure")
				}
				return err
			}
			state, published, err := f.publish(context.Background(), ops, nil)
			if calls < failAt || state != (stageState{}) || published != linked || !errors.Is(err, ErrIO) || errors.Is(err, ErrPublication) != linked {
				t.Fatalf("close failure = %+v, %t, %v; linked=%t, closes=%d", state, published, err, linked, calls)
			}
		})
	}
}

func TestPublishStageReadyRejectsMutation(t *testing.T) {
	for _, point := range []string{"before_link", "after_link", "after_unlink"} {
		for _, mutation := range []string{"content", "append", "mode", "extra-link", "replacement", "symlink"} {
			t.Run(point+"/"+mutation, func(t *testing.T) {
				f := newStagePublishFixture(t)
				ops := f.ops()
				var snapshot []string
				unlink := ops.unlink
				mutated := false
				ops.unlink = func(fd int, name string, flags int) error {
					if mutated {
						t.Error("mutation failure attempted to unlink evidence")
						return ErrIO
					}
					return unlink(fd, name, flags)
				}
				state, published, err := f.publish(context.Background(), ops, func(at string) error {
					if at != point {
						return nil
					}
					name := "ready.json"
					if point == "before_link" {
						name = ".ready-staging.json"
					}
					path := filepath.Join(f.path, name)
					must := func(err error) {
						t.Helper()
						if err != nil {
							t.Fatal(err)
						}
					}
					switch mutation {
					case "content":
						must(os.WriteFile(path, []byte("{\"ready\":null}\n"), 0600))
					case "append":
						file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
						must(err)
						t.Cleanup(func() { _ = file.Close() })
						_, err = file.WriteString("x")
						must(err)
						must(file.Close())
					case "mode":
						must(os.Chmod(path, 0700))
					case "extra-link":
						must(os.Link(path, filepath.Join(f.path, "extra")))
					case "replacement", "symlink":
						must(os.Rename(path, filepath.Join(f.path, "retained")))
						if mutation == "symlink" {
							must(os.Symlink("retained", path))
						} else {
							must(os.WriteFile(path, f.data, 0600))
							must(os.Chmod(path, 0600))
						}
					}
					mutated = true
					snapshot = destinationState(t, f.path)
					return nil
				})
				wantPublished := point != "before_link"
				if !mutated || err == nil || state != (stageState{}) || published != wantPublished || errors.Is(err, ErrPublication) != wantPublished {
					t.Fatalf("mutation = %+v, %t, %v", state, published, err)
				}
				if !reflect.DeepEqual(snapshot, destinationState(t, f.path)) {
					t.Fatal("failure changed or removed evidence")
				}
			})
		}
	}
}

func TestPublishStageReadyLinkArguments(t *testing.T) {
	f := newStagePublishFixture(t)
	ops := f.ops()
	link, unlink := ops.link, ops.unlink
	ops.link = func(oldfd int, old string, newfd int, new string, flags int) error {
		if oldfd != int(f.ns.Fd()) || newfd != oldfd || old != ".ready-staging.json" || new != "ready.json" || flags != 0 {
			t.Fatal("link is not create-only within the owned namespace")
		}
		return link(oldfd, old, newfd, new, flags)
	}
	ops.unlink = func(fd int, name string, flags int) error {
		if fd != int(f.ns.Fd()) || name != ".ready-staging.json" || flags != 0 {
			t.Fatal("unlink targeted something other than owned staging name")
		}
		return unlink(fd, name, flags)
	}
	if _, published, err := f.publish(context.Background(), ops, nil); err != nil || !published {
		t.Fatalf("publish: %t, %v", published, err)
	}
}

func TestPublishStageReadyReadbackBeforeLink(t *testing.T) {
	for _, fault := range []string{"wrong-bytes", "extra-byte"} {
		t.Run(fault, func(t *testing.T) {
			f := newStagePublishFixture(t)
			ops := f.ops()
			ops.write = func(file *os.File, data []byte) (int, error) {
				wrong := append([]byte(nil), data...)
				if fault == "wrong-bytes" {
					wrong[0] ^= 1
				} else {
					wrong = append(wrong, 'x')
				}
				_, err := file.Write(wrong)
				return len(data), err
			}
			ops.link = func(int, string, int, string, int) error {
				t.Error("unverified bytes reached publication")
				return ErrIO
			}
			state, published, err := f.publish(context.Background(), ops, nil)
			if err == nil || state != (stageState{}) || published || errors.Is(err, ErrPublication) {
				t.Fatalf("bad write: %+v, %t, %v", state, published, err)
			}
			f.absent(t, "ready.json")
			f.metadata(t, ".ready-staging.json")
		})
	}
}

func TestPublishStageReadyTransitionFaults(t *testing.T) {
	for _, fault := range []string{"cancel-link", "extra-link", "wrong-inode", "noop-unlink", "replace-stage", "final-sync-content", "cancel-last-close"} {
		t.Run(fault, func(t *testing.T) {
			f := newStagePublishFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := f.ops()
			link, unlink, syncFile, closeFile := ops.link, ops.unlink, ops.sync, ops.close
			var snapshot []string
			ops.link = func(a int, b string, c int, d string, flags int) error {
				if fault == "wrong-inode" {
					destinationFile(t, filepath.Join(f.path, "other"), string(f.data))
					b = "other"
				}
				err := link(a, b, c, d, flags)
				if err != nil {
					return err
				}
				switch fault {
				case "cancel-link":
					cancel()
				case "extra-link":
					if err := os.Link(filepath.Join(f.path, b), filepath.Join(f.path, "extra")); err != nil {
						t.Fatal(err)
					}
				case "replace-stage":
					if err := os.Rename(filepath.Join(f.path, b), filepath.Join(f.path, "retained")); err != nil {
						t.Fatal(err)
					}
					destinationFile(t, filepath.Join(f.path, b), string(f.data))
				}
				snapshot = destinationState(t, f.path)
				return nil
			}
			ops.unlink = func(fd int, name string, flags int) error {
				if fault == "noop-unlink" {
					return nil
				}
				if fault == "cancel-link" || fault == "extra-link" || fault == "wrong-inode" || fault == "replace-stage" {
					t.Error("invalid transition attempted unlink")
					return ErrIO
				}
				return unlink(fd, name, flags)
			}
			nsSyncs := 0
			ops.sync = func(file *os.File) error {
				if file == f.ns {
					nsSyncs++
					if nsSyncs == 2 && fault == "final-sync-content" {
						if err := os.WriteFile(filepath.Join(f.path, "ready.json"), []byte("bad"), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				return syncFile(file)
			}
			metadataCloses := 0
			ops.close = func(file *os.File) error {
				err := closeFile(file)
				if file.Name() == "stage-metadata" && nsSyncs == 2 {
					metadataCloses++
					// The final verifier closes its two metadata FDs first;
					// the publisher's retained original pin closes last.
					if fault == "cancel-last-close" && metadataCloses == 3 {
						cancel()
					}
				}
				return err
			}
			state, published, err := f.publish(ctx, ops, nil)
			if state != (stageState{}) || !published || !errors.Is(err, ErrPublication) {
				t.Fatalf("transition fault: %+v, %t, %v", state, published, err)
			}
			if fault == "cancel-link" || fault == "cancel-last-close" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("missing cancellation cause: %v", err)
				}
			}
			if fault != "final-sync-content" && fault != "cancel-last-close" && !reflect.DeepEqual(snapshot, destinationState(t, f.path)) {
				t.Fatal("invalid transition removed or changed evidence")
			}
		})
	}
}
