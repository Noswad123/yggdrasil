//go:build linux && (amd64 || arm64)

package destination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/capture"
)

// Publication always comes from the real staging engine with the existing
// private fake backing-proof seam, never a runtime qualification override.
func publishedFixture(t *testing.T, files ...stageTreeTestFile) (*stageTestFixture, WorkspaceReceipt) {
	t.Helper()
	f := newStageTestFixture(t, files...)
	result, err := f.run(t)
	if err != nil || result.Receipt == nil || result.Publication != "acknowledged" {
		t.Fatalf("publish fixture: %+v, %v", result, err)
	}
	return f, *result.Receipt
}

func publishedOpen(t *testing.T, f *stageTestFixture, receipt WorkspaceReceipt) *PublishedWorkspace {
	t.Helper()
	i := destinationInspection(t, f.root)
	root := i.file
	w, err := OpenPublished(context.Background(), i, f.manifest, receipt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if i.file != nil || w.root != root {
		t.Fatal("inspection not consumed or actual root descriptor not transferred")
	}
	return w
}

func publishedMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublishedReceiptPureExactBindings(t *testing.T) {
	f, receipt := publishedFixture(t, stageTreeTestFile{path: "zero"})
	publishedMust(t, ValidateWorkspaceReceipt(f.manifest, receipt))
	data, err := json.Marshal(receipt)
	publishedMust(t, err)
	sum := sha256.Sum256(data)
	digest, err := WorkspaceReceiptDigest(f.manifest, receipt)
	if err != nil || digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("typed receipt digest = %q, %v", digest, err)
	}
	// Purity: both functions work even after the published namespace is absent.
	publishedMust(t, os.Rename(f.namespace, f.namespace+"-retained"))
	publishedMust(t, ValidateWorkspaceReceipt(f.manifest, receipt))
	if again, err := WorkspaceReceiptDigest(f.manifest, receipt); err != nil || again != digest {
		t.Fatalf("pure digest depended on published namespace: %q, %v", again, err)
	}
	for n := 0; n < reflect.TypeOf(receipt).NumField(); n++ {
		name := reflect.TypeOf(receipt).Field(n).Name
		t.Run(name, func(t *testing.T) {
			changed := receipt
			field := reflect.ValueOf(&changed).Elem().Field(n)
			if field.Kind() == reflect.String {
				field.SetString(field.String() + "0")
			} else {
				field.SetInt(field.Int() + 1)
			}
			if ValidateWorkspaceReceipt(f.manifest, changed) == nil {
				t.Fatal("changed receipt accepted")
			}
			if digest, err := WorkspaceReceiptDigest(f.manifest, changed); err == nil || digest != "" {
				t.Fatalf("invalid receipt digested: %q, %v", digest, err)
			}
		})
	}
	baseline := f.manifest
	baseline.WorkspaceID = "invalid/../workspace"
	if ValidateWorkspaceReceipt(baseline, receipt) == nil {
		t.Fatal("invalid baseline accepted")
	}
}

// Watch actual owned file inodes, not source directory metadata opens. A data
// open through an own-proc FD still generates IN_OPEN on the watched inode.
func publishedWatch(t *testing.T, paths ...string) int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	publishedMust(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, path := range paths {
		_, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY)
		publishedMust(t, err)
	}
	return fd
}

func publishedNoEvents(t *testing.T, fd int) {
	t.Helper()
	var buffer [4096]byte
	n, err := unix.Read(fd, buffer[:])
	if n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("unexpected source byte open/access/write: %d, %v", n, err)
	}
}

func TestPublishedAllowsCurrentSourceWorkWithoutInventory(t *testing.T) {
	f, receipt := publishedFixture(t,
		stageTreeTestFile{path: "selected", data: "original"},
		stageTreeTestFile{path: "deleted", data: "old"},
		stageTreeTestFile{path: "unselected", data: "not selected"})
	source := filepath.Join(f.namespace, "source")
	// These are explicit fixture edits, never opener writes.
	destinationFile(t, filepath.Join(source, "selected"), "current executable\n")
	publishedMust(t, os.Chmod(filepath.Join(source, "selected"), 0700))
	publishedMust(t, os.Remove(filepath.Join(source, "deleted")))
	destinationMkdir(t, filepath.Join(source, ".cache"))
	destinationFile(t, filepath.Join(source, ".cache", "opaque"), "unselected cache")
	publishedMust(t, unix.Mkfifo(filepath.Join(source, "unselected-fifo"), 0600))
	publishedMust(t, os.Symlink("missing", filepath.Join(source, "unselected-symlink")))
	watch := publishedWatch(t, filepath.Join(source, "selected"), filepath.Join(source, "unselected"), filepath.Join(source, ".cache", "opaque"))
	w := publishedOpen(t, f, receipt)
	publishedMust(t, w.Verify(context.Background()))
	publishedNoEvents(t, watch)
	// New ordinary directory contents change source mtime, ctime and nlink.
	destinationMkdir(t, filepath.Join(source, "new-directory"))
	destinationFile(t, filepath.Join(source, "added"), "new work")
	publishedMust(t, w.Verify(context.Background()))
	publishedNoEvents(t, watch)
	publishedMust(t, w.Close())
	publishedNoEvents(t, watch)
	if w.Verify(context.Background()) == nil {
		t.Fatal("closed view reused")
	}
	if held, err := w.OpenCapture(context.Background()); err == nil || held != nil {
		t.Fatal("closed view supplied capture")
	}
}

func TestPublishedCaptureSelectedOnlyAndIndependentOwnership(t *testing.T) {
	for _, closeFirst := range []string{"published", "capture"} {
		t.Run(closeFirst, func(t *testing.T) {
			f, receipt := publishedFixture(t, stageTreeTestFile{path: "selected", data: "old"}, stageTreeTestFile{path: "other", data: "opaque"})
			source := filepath.Join(f.namespace, "source")
			destinationFile(t, filepath.Join(source, "selected"), "edited\n")
			watch := publishedWatch(t, filepath.Join(source, "other"))
			w := publishedOpen(t, f, receipt)
			held, err := w.OpenCapture(context.Background())
			publishedMust(t, err)
			t.Cleanup(func() { _ = held.Close() })
			if closeFirst == "published" {
				publishedMust(t, w.Close())
			} else {
				publishedMust(t, held.Close())
				publishedMust(t, w.Verify(context.Background()))
				held, err = w.OpenCapture(context.Background())
				publishedMust(t, err)
				t.Cleanup(func() { _ = held.Close() })
			}
			selected := capture.Selection{Root: held.Ref(), Paths: []string{"deleted", "selected"}, Excluded: []string{}}
			approval := capture.Approval{Approved: true, Root: selected.Root, Paths: selected.Paths, Excluded: selected.Excluded, PolicyDigest: f.manifest.PolicyDigest}
			observed, err := held.ObserveAffected(context.Background(), selected, approval)
			if err != nil || len(observed) != 2 || observed[0].State != "absent" || observed[1].State != "present" || observed[1].File == nil {
				t.Fatalf("selected observation: %+v, %v", observed, err)
			}
			var output bytes.Buffer
			publishedMust(t, held.StreamFile(context.Background(), selected, approval, *observed[1].File, &output))
			if output.String() != "edited\n" {
				t.Fatalf("capture read baseline instead of current source: %q", output.String())
			}
			publishedNoEvents(t, watch)
			publishedMust(t, held.Close())
			if _, err := held.ObserveAffected(context.Background(), selected, approval); err == nil {
				t.Fatal("closed capture reused")
			}
		})
	}
}

func TestPublishedConsumesInspectionOnEveryAttempt(t *testing.T) {
	for _, fault := range []string{"nil-context", "cancel", "receipt", "baseline", "absent", "root-mount", "ancestor-mount", "root-alias"} {
		t.Run(fault, func(t *testing.T) {
			f, receipt := publishedFixture(t)
			i := destinationInspection(t, f.root)
			root := i.file
			ctx := context.Background()
			switch fault {
			case "nil-context":
				ctx = nil
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "receipt":
				receipt.ManifestDigest = strings.Repeat("b", 64)
			case "baseline":
				f.manifest.WorkspaceID = "../escape"
			case "absent":
				publishedMust(t, os.Rename(f.namespace, f.namespace+"-other"))
			case "root-mount":
				i.chain[len(i.chain)-1].mount ^= 1
			case "ancestor-mount":
				i.chain[len(i.chain)-2].mount ^= 1
			case "root-alias":
				publishedMust(t, os.Rename(f.root, f.root+"-old"))
				publishedMust(t, os.Symlink(f.root+"-old", f.root))
			}
			w, err := OpenPublished(ctx, i, f.manifest, receipt)
			if w != nil || err == nil || i.file != nil {
				t.Fatalf("invalid attempt returned view or retained inspection: %v, %v", w, err)
			}
			destinationClosed(t, root)
			w, err = OpenPublished(context.Background(), i, f.manifest, receipt)
			if w != nil || !errors.Is(err, ErrUnsafe) {
				t.Fatal("consumed inspection reused")
			}
		})
	}
}

func TestPublishedExactNamespaceMemberMasks(t *testing.T) {
	for mask := 0; mask < 31; mask++ {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			f, receipt := publishedFixture(t)
			for bit, name := range []string{"intent.json", "manifest.json", "verified.json", "ready.json", "source"} {
				if mask&(1<<bit) == 0 {
					publishedMust(t, os.Remove(filepath.Join(f.namespace, name)))
				}
			}
			i := destinationInspection(t, f.root)
			root := i.file
			w, err := OpenPublished(context.Background(), i, f.manifest, receipt)
			if err == nil || w != nil || i.file != nil {
				t.Fatal("partial published namespace accepted")
			}
			destinationClosed(t, root)
		})
	}
	for _, extra := range []string{".ready-staging.json", "extra.json", "Source", "intent.JSON"} {
		t.Run(extra, func(t *testing.T) {
			f, receipt := publishedFixture(t)
			destinationFile(t, filepath.Join(f.namespace, extra), "retained evidence")
			w, err := OpenPublished(context.Background(), destinationInspection(t, f.root), f.manifest, receipt)
			if err == nil || w != nil {
				t.Fatal("extra control/member accepted")
			}
			stageTestBytes(t, filepath.Join(f.namespace, extra), []byte("retained evidence"))
		})
	}
}

func TestPublishedControlUnsafeObjectsAndBounds(t *testing.T) {
	for _, name := range []string{"intent.json", "manifest.json", "verified.json", "ready.json"} {
		for _, fault := range []string{"symlink", "fifo", "device", "hardlink", "mode", "directory", "oversize"} {
			t.Run(name+"/"+fault, func(t *testing.T) {
				f, receipt := publishedFixture(t)
				path := filepath.Join(f.namespace, name)
				retained := filepath.Join(f.root, "retained-control")
				switch fault {
				case "symlink", "fifo", "device", "directory":
					publishedMust(t, os.Rename(path, retained))
					switch fault {
					case "symlink":
						publishedMust(t, os.Symlink(retained, path))
					case "fifo":
						publishedMust(t, unix.Mkfifo(path, 0600))
					case "device":
						if err := unix.Mknod(path, unix.S_IFCHR|0600, int(unix.Mkdev(1, 3))); err != nil {
							if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
								t.Skip("owned device fixture requires mknod capability")
							}
							t.Fatal(err)
						}
					case "directory":
						destinationMkdir(t, path)
					}
				case "hardlink":
					publishedMust(t, os.Link(path, retained))
				case "mode":
					publishedMust(t, os.Chmod(path, 0640))
				case "oversize":
					limit := int64(publishedRecordBytes)
					if name == "manifest.json" {
						limit = handoff.MaxManifestBytes
					}
					publishedMust(t, os.Truncate(path, limit+1))
				}
				i := destinationInspection(t, f.root)
				root := i.file
				w, err := OpenPublished(context.Background(), i, f.manifest, receipt)
				if err == nil || w != nil || i.file != nil {
					t.Fatalf("unsafe control accepted: %v", err)
				}
				if fault == "oversize" && !errors.Is(err, ErrLimit) {
					t.Fatalf("size not bounded: %v", err)
				}
				destinationClosed(t, root)
			})
		}
	}
}

func TestPublishedStrictCompleteControlJSON(t *testing.T) {
	for _, name := range []string{"intent.json", "manifest.json", "verified.json", "ready.json"} {
		for _, fault := range []string{"missing", "missing-zero", "duplicate", "escaped-duplicate", "case", "null", "unknown", "trailing", "unicode", "wrong-binding", "wrong-contract", "empty"} {
			t.Run(name+"/"+fault, func(t *testing.T) {
				// Empty inventories exercise required zero file/byte fields.
				f, receipt := publishedFixture(t)
				path := filepath.Join(f.namespace, name)
				data, err := os.ReadFile(path)
				publishedMust(t, err)
				text := string(data)
				var object map[string]json.RawMessage
				publishedMust(t, json.Unmarshal(data, &object))
				switch fault {
				case "missing":
					delete(object, "contract")
				case "missing-zero":
					switch name {
					case "intent.json":
						delete(object, "staging_policy_digest")
					case "manifest.json":
						delete(object, "files")
					case "ready.json":
						delete(object, "bytes")
					case "verified.json":
						var nested map[string]json.RawMessage
						publishedMust(t, json.Unmarshal(object["verification"], &nested))
						delete(nested, "bytes")
						object["verification"], err = json.Marshal(nested)
						publishedMust(t, err)
					}
				case "case":
					object["Contract"] = object["contract"]
					delete(object, "contract")
				case "null":
					object["contract"] = json.RawMessage("null")
				case "unknown":
					object["extra"] = json.RawMessage("0")
				case "wrong-contract":
					object["contract"] = json.RawMessage(`"wrong.v1"`)
				}
				switch fault {
				case "duplicate":
					text = `{"contract":` + string(object["contract"]) + `,` + text[1:]
				case "escaped-duplicate":
					text = `{"contr\u0061ct":` + string(object["contract"]) + `,` + text[1:]
				case "trailing":
					text += " {}"
				case "unicode":
					text = strings.Replace(text, "ygg.handoff", `ygg.\ud800handoff`, 1)
				case "wrong-binding":
					text = strings.Replace(text, f.manifest.OperationID, "44444444-4444-4444-8444-444444444444", 1)
				case "empty":
					text = "{}"
				default:
					data, err = json.Marshal(object)
					publishedMust(t, err)
					text = string(data)
				}
				publishedMust(t, os.WriteFile(path, []byte(text), 0600))
				w, err := OpenPublished(context.Background(), destinationInspection(t, f.root), f.manifest, receipt)
				if w != nil || err == nil {
					t.Fatal("non-exact control JSON accepted")
				}
			})
		}
	}
}

func TestPublishedControlFieldsAllRequiredIncludingNestedZeros(t *testing.T) {
	f, _ := publishedFixture(t)
	for _, name := range []string{"intent.json", "verified.json", "ready.json"} {
		data, err := os.ReadFile(filepath.Join(f.namespace, name))
		publishedMust(t, err)
		var expected any
		switch name {
		case "intent.json":
			expected = stageIntent{}
		case "verified.json":
			expected = publishedVerification{}
		case "ready.json":
			expected = WorkspaceReceipt{}
		}
		value := reflect.New(reflect.TypeOf(expected)).Interface()
		publishedMust(t, json.Unmarshal(data, value))
		expected = reflect.ValueOf(value).Elem().Interface()
		publishedMust(t, publishedExactJSON(data, expected))
		var object map[string]json.RawMessage
		publishedMust(t, json.Unmarshal(data, &object))
		for key := range object {
			copy := make(map[string]json.RawMessage, len(object))
			for k, v := range object {
				if k != key {
					copy[k] = v
				}
			}
			changed, err := json.Marshal(copy)
			publishedMust(t, err)
			if publishedExactJSON(changed, expected) == nil {
				t.Fatalf("omitted %s/%s accepted", name, key)
			}
		}
	}
}

func TestPublishedRetainedBindingsAndControlsRefuseMutation(t *testing.T) {
	for _, fault := range []string{"intent.json", "manifest.json", "verified.json", "ready.json", "identical-control", "control-mode", "control-hardlink", "extra", "stage-marker", "namespace", "source", "source-mode", "namespace-mode", "root", "source-mount", "namespace-mount", "control-mount", "ancestor-mount"} {
		t.Run(fault, func(t *testing.T) {
			f, receipt := publishedFixture(t, stageTreeTestFile{path: "selected", data: "bytes"})
			w := publishedOpen(t, f, receipt)
			owned := []*os.File{w.root, w.ns, w.source, w.proc}
			for _, record := range w.controls {
				owned = append(owned, record.file)
			}
			retained := filepath.Join(f.root, "displaced")
			switch fault {
			case "intent.json", "manifest.json", "verified.json", "ready.json":
				destinationFile(t, filepath.Join(f.namespace, fault), "{}")
			case "identical-control":
				path := filepath.Join(f.namespace, "ready.json")
				data, err := os.ReadFile(path)
				publishedMust(t, err)
				publishedMust(t, os.Rename(path, retained))
				publishedMust(t, os.WriteFile(path, data, 0600))
			case "control-mode":
				publishedMust(t, os.Chmod(filepath.Join(f.namespace, "ready.json"), 0700))
			case "control-hardlink":
				publishedMust(t, os.Link(filepath.Join(f.namespace, "ready.json"), retained))
			case "extra":
				destinationFile(t, filepath.Join(f.namespace, "unexpected"), "evidence")
			case "stage-marker":
				destinationFile(t, filepath.Join(f.namespace, ".ready-staging.json"), "evidence")
			case "namespace":
				publishedMust(t, os.Rename(f.namespace, retained))
				destinationMkdir(t, f.namespace)
			case "source":
				publishedMust(t, os.Rename(filepath.Join(f.namespace, "source"), retained))
				destinationMkdir(t, filepath.Join(f.namespace, "source"))
			case "source-mode":
				publishedMust(t, os.Chmod(filepath.Join(f.namespace, "source"), 0750))
			case "namespace-mode":
				publishedMust(t, os.Chmod(f.namespace, 0750))
			case "root":
				publishedMust(t, os.Chmod(f.root, 0750))
			case "source-mount":
				w.sourceState.sig.mount ^= 1
			case "namespace-mount":
				w.nsState.sig.mount ^= 1
			case "control-mount":
				record := w.controls["ready.json"]
				record.state.sig.mount ^= 1
				w.controls["ready.json"] = record
			case "ancestor-mount":
				w.chain[len(w.chain)-2].mount ^= 1
			}
			if w.Verify(context.Background()) == nil {
				t.Fatal("retained mutation accepted")
			}
			if held, err := w.OpenCapture(context.Background()); err == nil || held != nil {
				t.Fatal("mutated view lent capture")
			}
			if w.Close() == nil {
				t.Fatal("close hid retained mutation")
			}
			for _, file := range owned {
				destinationClosed(t, file)
			}
			publishedMust(t, w.Close())
		})
	}
}

func TestPublishedPinnedReadRacesAndCleanup(t *testing.T) {
	for _, fault := range []string{"record-replace", "record-write", "record-fifo", "namespace", "source", "cancel"} {
		t.Run(fault, func(t *testing.T) {
			f, receipt := publishedFixture(t)
			i := destinationInspection(t, f.root)
			root := i.file
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := nativeStageIO()
			var closed []*os.File
			ops.close = func(file *os.File) error { closed = append(closed, file); return file.Close() }
			hit := false
			w, err := openPublished(ctx, i, f.manifest, receipt, ops, func(at string) error {
				if at != "control_pinned:intent.json" {
					return nil
				}
				hit = true
				path := filepath.Join(f.namespace, "intent.json")
				retained := filepath.Join(f.root, "displaced")
				switch fault {
				case "record-replace":
					data, err := os.ReadFile(path)
					publishedMust(t, err)
					publishedMust(t, os.Rename(path, retained))
					publishedMust(t, os.WriteFile(path, data, 0600))
				case "record-write":
					destinationFile(t, path, "{}")
				case "record-fifo":
					publishedMust(t, os.Rename(path, retained))
					publishedMust(t, unix.Mkfifo(path, 0600))
				case "namespace":
					publishedMust(t, os.Rename(f.namespace, retained))
					destinationMkdir(t, f.namespace)
				case "source":
					publishedMust(t, os.Rename(filepath.Join(f.namespace, "source"), retained))
					destinationMkdir(t, filepath.Join(f.namespace, "source"))
				case "cancel":
					cancel()
				}
				return nil
			})
			if !hit || w != nil || err == nil || i.file != nil {
				t.Fatalf("pinned race accepted: %v", err)
			}
			destinationClosed(t, root)
			for _, file := range closed {
				destinationClosed(t, file)
			}
		})
	}
}

func TestPublishedCloseFailureReleasesEveryHandleWithoutRetry(t *testing.T) {
	f, receipt := publishedFixture(t)
	w := publishedOpen(t, f, receipt)
	var owned []*os.File
	for _, record := range w.controls {
		owned = append(owned, record.file)
	}
	owned = append(owned, w.proc, w.source, w.ns, w.root)
	calls := map[*os.File]int{}
	w.ops.close = func(file *os.File) error {
		calls[file]++
		err := file.Close()
		for _, target := range owned {
			if file == target {
				return errors.Join(err, ErrIO)
			}
		}
		return err
	}
	if !errors.Is(w.Close(), ErrIO) {
		t.Fatal("owned close failures hidden")
	}
	publishedMust(t, w.Close())
	for _, file := range owned {
		if calls[file] != 1 {
			t.Fatalf("owned close retried or omitted: %d", calls[file])
		}
		destinationClosed(t, file)
	}
}

func TestPublishedOpenTemporaryCloseFailuresConsumeAndCleanUp(t *testing.T) {
	baseline, receipt := publishedFixture(t)
	count := 0
	ops := nativeStageIO()
	ops.close = func(file *os.File) error { count++; return file.Close() }
	w, err := openPublished(context.Background(), destinationInspection(t, baseline.root), baseline.manifest, receipt, ops, nil)
	publishedMust(t, err)
	openCloses := count
	publishedMust(t, w.Close())
	for failAt := 1; failAt <= openCloses; failAt++ {
		t.Run(fmt.Sprint(failAt), func(t *testing.T) {
			f, receipt := publishedFixture(t)
			i := destinationInspection(t, f.root)
			root := i.file
			calls := 0
			closed := map[*os.File]int{}
			ops := nativeStageIO()
			ops.close = func(file *os.File) error {
				calls++
				closed[file]++
				err := file.Close()
				if calls == failAt {
					return errors.Join(err, ErrIO)
				}
				return err
			}
			w, err := openPublished(context.Background(), i, f.manifest, receipt, ops, nil)
			if w != nil || !errors.Is(err, ErrIO) || calls < failAt || i.file != nil {
				t.Fatalf("temporary close failure hidden: %v, calls=%d", err, calls)
			}
			destinationClosed(t, root)
			for file, n := range closed {
				if n != 1 {
					t.Fatalf("descriptor close retried: %d", n)
				}
				destinationClosed(t, file)
			}
		})
	}
}

func TestPublishedExactDirectoriesAreNotAdoptedThroughAliases(t *testing.T) {
	for _, dir := range []string{"namespace", "source"} {
		for _, fault := range []string{"symlink", "fifo", "file", "mode"} {
			t.Run(dir+"/"+fault, func(t *testing.T) {
				f, receipt := publishedFixture(t)
				path := f.namespace
				if dir == "source" {
					path = filepath.Join(path, "source")
				}
				if fault == "mode" {
					publishedMust(t, os.Chmod(path, 0750))
				} else {
					retained := filepath.Join(f.root, "retained-directory")
					publishedMust(t, os.Rename(path, retained))
					switch fault {
					case "symlink":
						publishedMust(t, os.Symlink(retained, path))
					case "fifo":
						publishedMust(t, unix.Mkfifo(path, 0600))
					case "file":
						destinationFile(t, path, "not a directory")
					}
				}
				i := destinationInspection(t, f.root)
				root := i.file
				w, err := OpenPublished(context.Background(), i, f.manifest, receipt)
				if w != nil || err == nil || i.file != nil {
					t.Fatal("unsafe directory accepted")
				}
				destinationClosed(t, root)
			})
		}
	}
}

func TestPublishedExistingRootIsNotCreateOnlyAdmission(t *testing.T) {
	f, receipt := publishedFixture(t)
	// Admission would reject an existing namespace and a full root. Opening an
	// acknowledged workspace needs neither namespace absence nor root capacity.
	for n := 0; n <= MaxRootEntries; n++ {
		destinationFile(t, filepath.Join(f.root, fmt.Sprintf("retained-%03d", n)), "retained")
	}
	w := publishedOpen(t, f, receipt)
	publishedMust(t, w.Verify(context.Background()))
	publishedMust(t, w.Close())
}

func TestPublishedCloseDetectsMutationWithoutPriorVerify(t *testing.T) {
	f, receipt := publishedFixture(t)
	w := publishedOpen(t, f, receipt)
	root := w.root
	destinationFile(t, filepath.Join(f.namespace, "ready.json"), "{}")
	if err := w.Close(); err == nil {
		t.Fatal("close accepted mutated receipt")
	}
	destinationClosed(t, root)
	if w.Verify(context.Background()) == nil {
		t.Fatal("failed close left view reusable")
	}
}

func TestPublishedFinalNamedControlSweep(t *testing.T) {
	f, receipt := publishedFixture(t)
	w := publishedOpen(t, f, receipt)
	hit := false
	w.checkpoint = func(at string) error {
		if at == "controls_verified" && !hit {
			hit = true
			destinationFile(t, filepath.Join(f.namespace, "intent.json"), "{}")
		}
		return nil
	}
	if err := w.Verify(context.Background()); err == nil || !hit {
		t.Fatal("late control mutation escaped named sweep")
	}
	if err := w.Close(); err == nil {
		t.Fatal("mutated close succeeded")
	}
}
