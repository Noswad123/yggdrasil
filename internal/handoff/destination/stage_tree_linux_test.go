//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
)

type stageTreeTestFile struct {
	path, data string
	executable bool
}

type stageTreeTestFixture struct {
	path   string
	source *os.File
	proc   *os.File
	tree   *stageNode
	root   rootSignature
}

// Record only descriptors opened by this fixture, immediately after creation.
// In particular, do not populate expectations by walking an existing tree.
func newStageTreeTestFixture(t *testing.T, files ...stageTreeTestFile) stageTreeTestFixture {
	t.Helper()
	m := resourceFixture()
	data := make(map[string]string)
	for _, file := range files {
		sum := sha256.Sum256([]byte(file.data))
		mode := handoff.Regular
		if file.executable {
			mode = handoff.Executable
		}
		m.Files = append(m.Files, handoff.File{Path: file.path, Size: int64(len(file.data)), SHA256: hex.EncodeToString(sum[:]), Mode: mode})
		data[file.path] = file.data
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	if _, err := PlanResources(m, 4096); err != nil {
		t.Fatal(err)
	}
	f := stageTreeTestFixture{path: destinationTemp(t), tree: makeStageTree(m)}
	f.source = destinationOpen(t, f.path)
	var err error
	f.tree.state, err = stageStateOf(f.source)
	if err != nil {
		t.Fatal(err)
	}
	f.root = f.tree.state.sig
	var create func(string, *stageNode)
	create = func(path string, node *stageNode) {
		names := make([]string, 0, len(node.children))
		for name := range node.children {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			child := node.children[name]
			path := filepath.Join(path, name)
			if child.file == nil {
				destinationMkdir(t, path)
				held, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				child.state, err = stageStateOf(held)
				closeErr := held.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("record directory: %v, close: %v", err, closeErr)
				}
				create(path, child)
				continue
			}
			held, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			// Retain cleanup even if a fixture assertion fails before Close.
			t.Cleanup(func() { _ = held.Close() })
			if _, err := held.WriteString(data[child.file.Path]); err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0600)
			if child.file.Mode == handoff.Executable {
				mode = 0700
			}
			if err := held.Chmod(mode); err != nil {
				t.Fatal(err)
			}
			child.state, err = stageStateOf(held)
			if err != nil {
				t.Fatal(err)
			}
			if err := held.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	create(f.path, f.tree)
	f.proc, err = openStageProc()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.proc.Close() })
	return f
}

func (f stageTreeTestFixture) verify(ctx context.Context, ops stageIO, content bool) error {
	return verifyStageTree(ctx, f.source, f.tree, f.root, f.proc, ops, make([]byte, 32<<10), content)
}

func stageTreeTestSnapshot(node *stageNode) *stageNode {
	copy := &stageNode{state: node.state}
	if node.file != nil {
		file := *node.file
		copy.file = &file
	}
	if node.children != nil {
		copy.children = make(map[string]*stageNode, len(node.children))
		for name, child := range node.children {
			copy.children[name] = stageTreeTestSnapshot(child)
		}
	}
	return copy
}

func stageTreeTestReadOnlyOps(t *testing.T) stageIO {
	t.Helper()
	ops := nativeStageIO()
	ops.write = func(*os.File, []byte) (int, error) {
		t.Error("verification attempted a write")
		return 0, ErrIO
	}
	ops.chmod = func(*os.File, os.FileMode) error {
		t.Error("verification attempted chmod")
		return ErrIO
	}
	ops.link = func(int, string, int, string, int) error {
		t.Error("verification attempted link")
		return ErrIO
	}
	ops.unlink = func(int, string, int) error {
		t.Error("verification attempted unlink")
		return ErrIO
	}
	return ops
}

func TestMakeStageTreeComponents(t *testing.T) {
	m := resourceFixture(resourceFile("a/b/one", 0), resourceFile("a/two", 0), resourceFile("z", 0))
	tree := makeStageTree(m)
	if tree.file != nil || len(tree.children) != 2 || len(tree.children["a"].children) != 2 {
		t.Fatalf("incorrect component trie: %+v", tree)
	}
	for i, path := range []string{"a/b/one", "a/two", "z"} {
		node := tree
		for _, component := range strings.Split(path, "/") {
			node = node.children[component]
			if node == nil {
				t.Fatalf("missing component of %s", path)
			}
		}
		if node.file != &m.Files[i] || len(node.children) != 0 || node.state != (stageState{}) {
			t.Fatalf("leaf %s does not refer to the owned manifest", path)
		}
	}
	if empty := makeStageTree(resourceFixture()); empty.file != nil || len(empty.children) != 0 {
		t.Fatal("empty manifest did not produce an empty directory")
	}
}

func TestVerifyStageTreeOwnedLayouts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []stageTreeTestFile
	}{
		{name: "empty"},
		{name: "zero", files: []stageTreeTestFile{{path: "zero"}}},
		{name: "executable", files: []stageTreeTestFile{{path: "run", data: "exit 0\n", executable: true}}},
		{name: "nested", files: []stageTreeTestFile{{path: "a/b/data", data: "contents"}, {path: "a/zero"}, {path: "z", data: "last"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStageTreeTestFixture(t, tc.files...)
			before := destinationState(t, f.path)
			expectation := stageTreeTestSnapshot(f.tree)
			for _, content := range []bool{true, false, true} {
				ops := stageTreeTestReadOnlyOps(t)
				if !content {
					ops.sync = func(*os.File) error {
						t.Error("metadata sweep attempted sync")
						return ErrIO
					}
				}
				if err := f.verify(context.Background(), ops, content); err != nil {
					t.Fatalf("content=%t: %v", content, err)
				}
			}
			if !reflect.DeepEqual(expectation, f.tree) {
				t.Fatal("verification changed creation expectations")
			}
			if after := destinationState(t, f.path); !reflect.DeepEqual(before, after) {
				t.Fatalf("verification wrote source: %v -> %v", before, after)
			}
			if _, err := f.source.Stat(); err != nil {
				t.Fatalf("verification closed caller's root: %v", err)
			}
		})
	}
}

func TestVerifyStageTreeRefusesDrift(t *testing.T) {
	for _, mutation := range []string{
		"missing-file", "missing-dir", "extra-file", "extra-dir", "extra-nested", "file-mode", "exec-mode", "dir-mode", "root-mode",
		"hardlink", "symlink", "dir-symlink", "fifo", "file-replacement", "dir-replacement", "file-state", "root-identity", "mount-identity", "root-device", "root-mount",
	} {
		for _, content := range []bool{true, false} {
			name := mutation + "/metadata"
			if content {
				name = mutation + "/content"
			}
			t.Run(name, func(t *testing.T) {
				f := newStageTreeTestFixture(t, stageTreeTestFile{path: "a/data", data: "same"}, stageTreeTestFile{path: "run", data: "run", executable: true})
				dir := filepath.Join(f.path, "a")
				file := filepath.Join(dir, "data")
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				newFile := func(path, data string) {
					t.Helper()
					must(os.WriteFile(path, []byte(data), 0600))
					must(os.Chmod(path, 0600))
				}
				switch mutation {
				case "missing-file":
					must(os.Remove(file))
				case "missing-dir":
					must(os.Remove(file))
					must(os.Remove(dir))
				case "extra-file":
					newFile(filepath.Join(f.path, "extra"), "")
				case "extra-dir":
					destinationMkdir(t, filepath.Join(f.path, "extra"))
				case "extra-nested":
					newFile(filepath.Join(dir, "extra"), "")
				case "file-mode":
					must(os.Chmod(file, 0700))
				case "exec-mode":
					must(os.Chmod(filepath.Join(f.path, "run"), 0600))
				case "dir-mode":
					must(os.Chmod(dir, 0750))
				case "root-mode":
					must(os.Chmod(f.path, 0750))
				case "hardlink":
					must(os.Link(file, filepath.Join(destinationTemp(t), "alias")))
				case "symlink":
					must(os.Remove(file))
					must(os.Symlink("../run", file))
				case "dir-symlink":
					must(os.Remove(file))
					must(os.Remove(dir))
					must(os.Symlink(".", dir))
				case "fifo":
					must(os.Remove(file))
					must(unix.Mkfifo(file, 0600))
					must(os.Chmod(file, 0600))
				case "file-replacement":
					// Retain the old inode to rule out inode-number reuse.
					must(os.Rename(file, filepath.Join(destinationTemp(t), "old")))
					newFile(file, "same")
				case "dir-replacement":
					must(os.Rename(dir, filepath.Join(destinationTemp(t), "old")))
					destinationMkdir(t, dir)
					newFile(file, "same")
				case "file-state":
					// Even identical bytes do not authorize a changed frozen state.
					f.tree.children["a"].children["data"].state.ctNS ^= 1
				case "root-identity":
					f.tree.state.sig.ino ^= 1
				case "mount-identity":
					f.tree.children["a"].state.sig.mount ^= 1
				case "root-device":
					f.root.dev ^= 1
				case "root-mount":
					f.root.mount ^= 1
				}
				before := destinationState(t, f.path)
				expectation := stageTreeTestSnapshot(f.tree)
				if err := f.verify(context.Background(), stageTreeTestReadOnlyOps(t), content); err == nil {
					t.Fatal("changed tree accepted")
				}
				if !reflect.DeepEqual(expectation, f.tree) {
					t.Fatal("failed verification adopted new state")
				}
				if after := destinationState(t, f.path); !reflect.DeepEqual(before, after) {
					t.Fatal("failed verification wrote source")
				}
			})
		}
	}
}

func TestVerifyStageTreeContentAndDirectoryState(t *testing.T) {
	f := newStageTreeTestFixture(t, stageTreeTestFile{path: "a/data", data: "actual"})
	// Directory creation records deliberately predate child creation. Even
	// arbitrary old directory timestamps/size/link counts are not frozen state.
	f.tree.state.mtSec, f.tree.state.ctNS = -1, -1
	f.tree.children["a"].state.size = -1
	f.tree.children["a"].state.links = 0
	if err := f.verify(context.Background(), stageTreeTestReadOnlyOps(t), true); err != nil {
		t.Fatalf("directory nonidentity fields were frozen: %v", err)
	}
	file := f.tree.children["a"].children["data"].file
	file.SHA256 = strings.Repeat("0", 64)
	expectation := stageTreeTestSnapshot(f.tree)
	if err := f.verify(context.Background(), stageTreeTestReadOnlyOps(t), false); err != nil {
		t.Fatalf("metadata sweep read content: %v", err)
	}
	if err := f.verify(context.Background(), stageTreeTestReadOnlyOps(t), true); err == nil {
		t.Fatal("stale hash accepted")
	}
	if !reflect.DeepEqual(expectation, f.tree) {
		t.Fatal("content refusal changed expectations")
	}
}

func TestVerifyStageTreeBottomUpSync(t *testing.T) {
	f := newStageTreeTestFixture(t, stageTreeTestFile{path: "a/b/data", data: "bytes"}, stageTreeTestFile{path: "z/data"})
	ops := stageTreeTestReadOnlyOps(t)
	var synced []uint64
	ops.sync = func(file *os.File) error {
		state, err := stageStateOf(file)
		if err != nil {
			return err
		}
		if state.sig.mode&unix.S_IFMT == unix.S_IFDIR {
			synced = append(synced, state.sig.ino)
		}
		return nil
	}
	if err := f.verify(context.Background(), ops, true); err != nil {
		t.Fatal(err)
	}
	want := []uint64{f.tree.children["a"].children["b"].state.sig.ino, f.tree.children["a"].state.sig.ino, f.tree.children["z"].state.sig.ino, f.tree.state.sig.ino}
	if !reflect.DeepEqual(synced, want) {
		t.Fatalf("directory sync order = %v, want %v", synced, want)
	}
}

func TestVerifyStageTreeMaximumDepth(t *testing.T) {
	path := strings.Repeat("d/", handoff.MaxPathDepth-1) + "file"
	f := newStageTreeTestFixture(t, stageTreeTestFile{path: path, data: "deep"})
	for _, content := range []bool{true, false} {
		if err := f.verify(context.Background(), stageTreeTestReadOnlyOps(t), content); err != nil {
			t.Fatalf("maximum-depth tree, content=%t: %v", content, err)
		}
	}
}

func TestVerifyStageTreeIOAndCancellation(t *testing.T) {
	for _, fault := range []string{"sync", "close-content", "close-metadata", "cancel-before", "cancel-during", "nil-context"} {
		t.Run(fault, func(t *testing.T) {
			f := newStageTreeTestFixture(t, stageTreeTestFile{path: "a/b/data", data: "bytes"})
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			var callCtx context.Context = ctx
			ops := stageTreeTestReadOnlyOps(t)
			want := ErrIO
			content := fault != "close-metadata"
			var closed []*os.File
			nativeClose := ops.close
			ops.close = func(file *os.File) error {
				closed = append(closed, file)
				err := nativeClose(file)
				if fault == "close-content" || fault == "close-metadata" {
					return errors.New("injected close failure")
				}
				return err
			}
			switch fault {
			case "sync", "cancel-during":
				ops.sync = func(file *os.File) error {
					state, err := stageStateOf(file)
					if err != nil {
						return err
					}
					if state.sig.mode&unix.S_IFMT == unix.S_IFDIR {
						if fault == "sync" {
							return errors.New("injected directory sync failure")
						}
						cancel()
					}
					return nil
				}
				if fault == "cancel-during" {
					want = context.Canceled
				}
			case "cancel-before":
				cancel()
				want = context.Canceled
			case "nil-context":
				callCtx, want = nil, ErrUnsafe
			}
			expectation := stageTreeTestSnapshot(f.tree)
			before := destinationState(t, f.path)
			if err := f.verify(callCtx, ops, content); !errors.Is(err, want) {
				t.Fatalf("error = %v, want %v", err, want)
			}
			for _, file := range closed {
				destinationClosed(t, file)
			}
			if !reflect.DeepEqual(expectation, f.tree) || !reflect.DeepEqual(before, destinationState(t, f.path)) {
				t.Fatal("failure changed expectations or source")
			}
			if _, err := f.source.Stat(); err != nil {
				t.Fatalf("failure closed caller's source: %v", err)
			}
		})
	}
}

func TestVerifyStageTreeDirectoryCloseFailure(t *testing.T) {
	f := newStageTreeTestFixture(t, stageTreeTestFile{path: "a/data", data: "bytes"})
	ops := stageTreeTestReadOnlyOps(t)
	var synced *os.File
	failed := false
	ops.sync = func(file *os.File) error {
		state, err := stageStateOf(file)
		if err != nil {
			return err
		}
		if state.sig == f.tree.children["a"].state.sig {
			synced = file
		}
		return nil
	}
	nativeClose := ops.close
	ops.close = func(file *os.File) error {
		// The traversal FD is still held while membership helpers close their
		// own FDs. Inject only on the held directory opened by stageOpenDir.
		closeErr := nativeClose(file)
		if file == synced {
			failed = true
			return errors.New("injected post-sync directory close failure")
		}
		return closeErr
	}
	if err := f.verify(context.Background(), ops, true); !errors.Is(err, ErrIO) || !failed {
		t.Fatalf("directory close error: %v, injected=%t", err, failed)
	}
}

func TestVerifyStageTreeRejectsDetachedDirectory(t *testing.T) {
	f := newStageTreeTestFixture(t, stageTreeTestFile{path: "a/data", data: "bytes"})
	ops := stageTreeTestReadOnlyOps(t)
	replaced := false
	ops.sync = func(file *os.File) error {
		state, err := stageStateOf(file)
		if err != nil {
			return err
		}
		if !replaced && state.sig == f.tree.children["a"].state.sig {
			replaced = true
			if err := os.Rename(filepath.Join(f.path, "a"), filepath.Join(destinationTemp(t), "old")); err != nil {
				t.Fatal(err)
			}
			destinationMkdir(t, filepath.Join(f.path, "a"))
		}
		return nil
	}
	expectation := stageTreeTestSnapshot(f.tree)
	if err := f.verify(context.Background(), ops, true); err == nil || !replaced {
		t.Fatalf("detached directory accepted: replaced=%t, err=%v", replaced, err)
	}
	if !reflect.DeepEqual(expectation, f.tree) {
		t.Fatal("replacement directory was adopted")
	}
}

func TestVerifyStageTreeRejectsExtraDuringSync(t *testing.T) {
	f := newStageTreeTestFixture(t)
	ops := stageTreeTestReadOnlyOps(t)
	ops.sync = func(*os.File) error {
		path := filepath.Join(f.path, "extra")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	expectation := stageTreeTestSnapshot(f.tree)
	if err := f.verify(context.Background(), ops, true); err == nil {
		t.Fatal("extra entry introduced during directory sync accepted")
	}
	if !reflect.DeepEqual(expectation, f.tree) {
		t.Fatal("extra entry was adopted")
	}
}
