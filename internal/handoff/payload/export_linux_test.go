//go:build linux

package payload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/transfer"
)

func TestRetainedLinuxInspectionRetainsOnlySnapshotDirectories(t *testing.T) {
	f := newExportFixture(t, false)
	r := f.inspect(t)
	for file := range r.state.owned {
		// Only our own live descriptors, never another process or real hardware.
		target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), file.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		if target != f.root && !strings.HasPrefix(target, f.root+string(filepath.Separator)) {
			t.Fatalf("opened outside retained root: %q", target)
		}
	}
	if len(r.state.owned) != 4 {
		t.Fatal("inspection retained more than the four directory handles")
	}
	for file := range r.state.owned {
		info, err := file.Stat()
		if err != nil || !info.IsDir() {
			t.Fatalf("inspection retained a file descriptor: %v", err)
		}
	}
	if err := r.Export(context.Background(), io.Discard, f.approval(t, r)); err != nil {
		t.Fatal(err)
	}
}

// Observe only our own procfs descriptor directory. Fixtures hold no other open
// handles under root, so target-filtered counts are the sender's actual FD use,
// including a descriptor immediately before its close seam releases it.
func exportTestLinuxFDCounts(t *testing.T, f exportFixture) (owned, pins, blobData int) {
	t.Helper()
	proc := fmt.Sprintf("/proc/%d/fd", os.Getpid())
	entries, err := os.ReadDir(proc)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(proc, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if target != f.root && !strings.HasPrefix(target, f.root+"/") {
			continue
		}
		fd, err := strconv.Atoi(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil {
			t.Fatal(err)
		}
		owned++
		if flags&unix.O_PATH != 0 {
			pins++
		} else if strings.HasPrefix(target, f.files+"/") {
			blobData++
		}
	}
	return owned, pins, blobData
}

func TestRetainedLinuxDescriptorBoundIndependentOfFileCount(t *testing.T) {
	for _, count := range []int{0, 4, 257} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f := newExportFixture(t, true)
			empty := sha256.Sum256(nil)
			for i := 0; i < count; i++ {
				f.m.Files = append(f.m.Files, handoff.File{Path: fmt.Sprintf("synthetic/%06d", i), Size: 0, SHA256: hex.EncodeToString(empty[:]), Mode: handoff.Regular})
				exportTestWrite(t, filepath.Join(f.files, fmt.Sprintf("%06d.bin", i)), nil)
			}
			digest, err := f.m.Digest()
			if err != nil {
				t.Fatal(err)
			}
			f.expected.ManifestDigest = digest
			f.ack.ManifestDigest = digest
			f.ack.Files = count
			exportTestWrite(t, filepath.Join(f.payload, "manifest.json"), exportTestJSON(t, f.m))
			exportTestWrite(t, filepath.Join(f.payload, "ready.json"), exportTestJSON(t, f.ack))
			exportTestWrite(t, filepath.Join(f.op, "payload-result.json"), exportTestJSON(t, struct {
				Receipt   Receipt `json:"receipt"`
				Succeeded bool    `json:"succeeded"`
			}{f.ack, true}))
			peakOwned, peakPins := 0, 0
			exporting, sawBlob := false, false
			r, err := inspectRetainedIO(context.Background(), f.root, f.ack, f.expected, exportIO{close: func(file *os.File) error {
				closed := false
				defer func() {
					if !closed {
						if err := file.Close(); err != nil {
							t.Error(err)
						}
					}
				}()
				owned, pins, blobData := exportTestLinuxFDCounts(t, f)
				// Close before reporting a test failure, as required by the seam.
				closeErr := file.Close()
				closed = true
				if owned > peakOwned {
					peakOwned = owned
				}
				if pins > peakPins {
					peakPins = pins
				}
				if owned > 6 || pins > 1 || blobData > 1 {
					t.Errorf("unbounded descriptors: owned=%d pins=%d blobData=%d", owned, pins, blobData)
				}
				if blobData != 0 {
					if !exporting {
						t.Error("blob data opened during inspection")
					}
					if pins != 1 {
						t.Error("streaming blob did not retain exactly one metadata pin")
					}
					sawBlob = true
				}
				return closeErr
			}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := r.Close(); err != nil {
					t.Error(err)
				}
			})
			if owned, pins, blobData := exportTestLinuxFDCounts(t, f); owned != 4 || pins != 0 || blobData != 0 {
				t.Fatalf("retained per-file descriptors: %d %d %d", owned, pins, blobData)
			}
			if len(r.state.owned) != 4 {
				t.Fatal("inspection did not release every temporary handle")
			}
			exporting = true
			if err := r.Export(context.Background(), io.Discard, f.approval(t, r)); err != nil {
				t.Fatal(err)
			}
			if peakOwned > 6 || peakPins != 1 || sawBlob != (count != 0) {
				t.Fatalf("unexpected descriptor observations: %d %d %v", peakOwned, peakPins, sawBlob)
			}
			if owned, pins, blobData := exportTestLinuxFDCounts(t, f); owned != 0 || pins != 0 || blobData != 0 {
				t.Fatal("export leaked descriptors")
			}
		})
	}
}

func TestRetainedLinuxTemporaryPinCloseFailuresWithholdTrailer(t *testing.T) {
	for _, phase := range []string{"before", "blob", "final"} {
		t.Run(phase, func(t *testing.T) {
			f := newExportFixture(t, false)
			r := f.inspect(t)
			injected := errors.New("synthetic temporary pin close failure")
			blobClosed, final, observed := false, false, false
			r.state.checkpoint = func(point string) error {
				if point == "final" {
					final = true
				}
				return nil
			}
			r.state.close = func(file *os.File) error {
				state, statErr := exportStat(file)
				closeErr := file.Close()
				if statErr == nil && state == r.state.blobs[0].initial {
					if file.Name() == "retained-data" {
						blobClosed = true
					}
					if file.Name() == "retained-metadata" && (phase == "before" || phase == "blob" && blobClosed || phase == "final" && final) {
						observed = true
						return errors.Join(closeErr, injected)
					}
				}
				return closeErr
			}
			var out bytes.Buffer
			err := r.Export(context.Background(), &out, f.approval(t, r))
			if !errors.Is(err, injected) || !observed {
				t.Fatal("temporary pin close failure lost", err)
			}
			if phase == "before" && out.Len() != 0 {
				t.Fatal("preflight pin failure emitted header")
			}
			if phase == "blob" && final {
				t.Fatal("blob pin close failure reached final callback")
			}
			if bytes.HasSuffix(out.Bytes(), []byte(transfer.End)) || len(r.state.owned) != 0 {
				t.Fatal("pin close failure emitted trailer or leaked descriptors")
			}
		})
	}
}
