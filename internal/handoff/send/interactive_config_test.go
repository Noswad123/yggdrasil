//go:build linux || darwin

package send

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLoadTransportConfigOneFile(t *testing.T) {
	root := testTempDir(t)
	in := testInputs(root)
	name := filepath.Join(root, "transport.json")
	testWrite(t, name, testJSON(t, in.Transport))
	c, err := LoadTransportConfig(name, in.Profile)
	if err != nil || c != in.Transport {
		t.Fatalf("config=%+v error=%v", c, err)
	}
	// No executable, work, journal, Git or source path exists or is inspected.
	for _, path := range []string{c.WorkDir, c.JournalRoot, c.SSHPath, in.Profile.SourceDir} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected path %s", path)
		}
	}
}

func TestLoadTransportConfigUnsafeAndClosed(t *testing.T) {
	for _, kind := range []string{"symlink", "ancestor-symlink", "hardlink", "writable", "directory", "fifo", "unknown", "duplicate", "missing", "wrong-machine", "oversize", "source", "worktree", "operation", "state", "data", "work", "journal"} {
		t.Run(kind, func(t *testing.T) {
			root := testTempDir(t)
			in := testInputs(root)
			name := filepath.Join(root, "transport.json")
			data := testJSON(t, in.Transport)
			switch kind {
			case "unknown":
				data = append(data[:len(data)-1], []byte(`,"unexpected":true}`)...)
			case "duplicate":
				data = append(data[:len(data)-1], []byte(`,"version":1}`)...)
			case "missing":
				data = []byte(`{"contract":"ygg.handoff.ssh-config.v1"}`)
			case "wrong-machine":
				in.Transport.Machine = "other-host"
				data = testJSON(t, in.Transport)
			case "oversize":
				data = make([]byte, MaxConfigBytes+1)
			}
			testWrite(t, name, data)
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "symlink":
				link := filepath.Join(root, "link")
				check(os.Symlink(name, link))
				name = link
			case "ancestor-symlink":
				link := filepath.Join(root, "alias")
				check(os.Symlink(root, link))
				name = filepath.Join(link, "transport.json")
			case "hardlink":
				check(os.Link(name, filepath.Join(root, "second")))
			case "writable":
				check(os.Chmod(name, 0666))
			case "directory":
				name = root
			case "fifo":
				name = filepath.Join(root, "fifo")
				check(syscall.Mkfifo(name, 0600))
			default:
				roots := map[string]string{"source": in.Profile.SourceDir, "worktree": in.Profile.WorktreeParent, "operation": in.Profile.OperationRoot, "state": in.Profile.LifecycleStateRoot, "data": in.Profile.LifecycleDataRoot, "work": in.Transport.WorkDir, "journal": in.Transport.JournalRoot}
				if dir, ok := roots[kind]; ok {
					check(os.Mkdir(dir, 0700))
					name = filepath.Join(dir, "config")
					testWrite(t, name, data)
				}
			}
			_, err := LoadTransportConfig(name, in.Profile)
			if !errors.Is(err, ErrFile) && !errors.Is(err, ErrConfig) {
				t.Fatalf("unsafe configuration accepted: %v", err)
			}
		})
	}
}
