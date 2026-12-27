package payload

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadinessPublicationFailuresRemainExplicit(t *testing.T) {
	for _, failure := range []string{"file-sync", "file-close", "link", "unlink", "directory-sync", "existing", "none"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			parent, err := os.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := parent.Close(); err != nil {
					t.Error(err)
				}
			})
			ready := []byte(`{"contract":"synthetic-ready"}`)
			injected := errors.New("owned synthetic publication failure")
			ops := publicationIO{
				sync: func(file *os.File) error {
					if file == parent && failure == "directory-sync" || file != parent && failure == "file-sync" {
						return injected
					}
					return file.Sync()
				},
				close: func(file *os.File) error {
					err := file.Close()
					if failure == "file-close" {
						return injected
					}
					return err
				},
				link: func(old int, from string, next int, to string, flags int) error {
					if failure == "link" {
						return injected
					}
					return unix.Linkat(old, from, next, to, flags)
				},
				unlink: func(fd int, name string, flags int) error {
					if failure == "unlink" {
						return injected
					}
					return unix.Unlinkat(fd, name, flags)
				},
			}
			if failure == "existing" {
				if err := os.WriteFile(filepath.Join(dir, "ready.json"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = publishReady(parent, ready, ops)
			got, readErr := os.ReadFile(filepath.Join(dir, "ready.json"))
			switch failure {
			case "file-sync", "file-close", "link":
				if !errors.Is(err, ErrIO) || !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("premature marker: %v %v", err, readErr)
				}
			case "unlink", "directory-sync":
				if !errors.Is(err, ErrPublication) || readErr != nil || !bytes.Equal(got, ready) {
					t.Fatalf("visible uncertainty hidden: %v %v", err, readErr)
				}
			case "existing":
				if !errors.Is(err, ErrIO) || string(got) != "keep" {
					t.Fatalf("overwrote existing publication: %v %q", err, got)
				}
			case "none":
				if err != nil || readErr != nil || !bytes.Equal(got, ready) {
					t.Fatalf("publication: %v %v", err, readErr)
				}
				if _, err := os.Lstat(filepath.Join(dir, ".ready-staging.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stage remains: %v", err)
				}
				info, err := os.Stat(filepath.Join(dir, "ready.json"))
				if err != nil || !owned(info, false) {
					t.Fatal("publication is not private single-link regular file")
				}
			}
		})
	}
}

func TestPayloadDirectoryIdentityRechecked(t *testing.T) {
	dir := t.TempDir()
	// Production child directories are created only beneath private payload
	// storage. Make that invariant explicit instead of relying on TempDir mode.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	parent, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := childDir(parent, "payload")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if !sameDirectory(parent, "payload", child) {
		t.Fatal("original directory rejected")
	}
	if err := os.Rename(filepath.Join(dir, "payload"), filepath.Join(dir, "retained")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "payload"), 0700); err != nil {
		t.Fatal(err)
	}
	if sameDirectory(parent, "payload", child) {
		t.Fatal("replacement inherited identity")
	}
}
