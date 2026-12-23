//go:build linux

package collect

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCollectMetadataPreviewNeverOpensSourceStreamOrBaselineBlobs(t *testing.T) {
	in, _, _, _ := collectFixture(t)
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	watch := func(path string) {
		t.Helper()
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY); err != nil {
			t.Fatal(err)
		}
	}
	watch(in.Stream.Path)
	for i, path := range in.Profile.Policy.Paths {
		watch(filepath.Join(in.Profile.SourceDir, path))
		watch(filepath.Join(in.LocalReady.WorktreePath, path))
		// Filenames are store-defined, not collected through directory discovery.
		blob := []string{"000000.bin", "000001.bin", "000002.bin"}[i]
		watch(filepath.Join(in.LocalReady.PayloadReceipt.Directory, "files", blob))
	}
	if _, err := InspectStream(in.Stream.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(in); err != nil {
		t.Fatal(err)
	}
	var events [8192]byte
	if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("metadata preview opened/read/wrote protected bytes: %d %v", n, err)
	}
	// Static special files must be refused without opening or blocking.
	fifo := filepath.Join(filepath.Dir(in.RecoveryRoot), "stream.fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectStream(fifo); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if err := os.Chmod(in.Stream.Path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectStream(in.Stream.Path); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
}

func TestCollectLoadRejectsAliasBeforeSelectedContents(t *testing.T) {
	for _, selected := range []string{"policy", "collection"} {
		t.Run(selected, func(t *testing.T) {
			in, _, _, _ := collectFixture(t)
			profile, ready, policy, collection := collectSavedFiles(t, in)
			physical := in.Profile.SourceDir + "-moved"
			if err := os.Rename(in.Profile.SourceDir, physical); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(physical, in.Profile.SourceDir); err != nil {
				t.Fatal(err)
			}
			inside := filepath.Join(physical, "selected-input.json")
			collectWrite(t, inside, []byte("must not be read or decoded"))
			if selected == "policy" {
				policy = inside
			} else {
				collection = inside
			}
			fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = unix.Close(fd) })
			// Profile acquisition is explicitly allowed. All other selected input
			// contents, including lexically external physical aliases, stay unread.
			for _, path := range []string{ready, policy, collection, in.Stream.Path} {
				if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY); err != nil {
					t.Fatal(err)
				}
			}
			_, err = LoadInputs(profile, in.Profile.Remote.SSHHost, in.OperationID, ready, policy, collection, in.Stream.Path, in.RecoveryRoot)
			if !errors.Is(err, ErrFile) {
				t.Fatalf("aliased root was not refused before decoding: %v", err)
			}
			var events [8192]byte
			if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("aliased root allowed selected content access: %d %v", n, err)
			}
		})
	}
}
