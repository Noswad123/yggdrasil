package payload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

const heldOperationID = "11111111-1111-4111-8111-111111111111"

type heldIntentFunc func() ([]byte, error)

func (f heldIntentFunc) MarshalJSON() ([]byte, error) { return f() }

func heldMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func heldFixture(t *testing.T) (string, *os.File) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	heldMust(t, err)
	root := filepath.Join(base, "operations")
	heldMust(t, os.Mkdir(root, 0700))
	parent, err := OpenRoot(root)
	heldMust(t, err)
	t.Cleanup(func() { heldMust(t, parent.Close()) })
	return root, parent
}

func heldCloseOperation(t *testing.T, op *Operation) {
	t.Helper()
	if op != nil {
		t.Cleanup(func() { heldMust(t, op.Close()) })
	}
}

func heldAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected entry at %s: %v", path, err)
	}
}

func TestBeginHeldReservationAndIntent(t *testing.T) {
	root, parent := heldFixture(t)
	intent := map[string]any{"action": "localStart", "approved": true, "count": 3}
	want, err := json.Marshal(intent)
	heldMust(t, err)
	op, result, err := BeginHeld(root, parent, heldOperationID, intent)
	heldCloseOperation(t, op)
	heldMust(t, err)
	if result != (ReservationResult{Disposition: "created", Path: filepath.Join(root, heldOperationID)}) || op == nil || op.Path() != result.Path {
		t.Fatalf("op=%v result=%+v", op, result)
	}
	got, err := os.ReadFile(filepath.Join(result.Path, "intent.json"))
	heldMust(t, err)
	if !bytes.Equal(got, want) {
		t.Fatalf("intent changed: %s; want %s", got, want)
	}
	after, err := json.Marshal(intent)
	heldMust(t, err)
	if !bytes.Equal(after, want) {
		t.Fatal("input intent mutated")
	}
	info, err := parent.Stat()
	heldMust(t, err)
	if !owned(info, true) || !op.valid() {
		t.Fatal("held descriptors no longer private/valid")
	}
}

func TestBeginHeldExistingNeverOverwrites(t *testing.T) {
	root, parent := heldFixture(t)
	op, result, err := BeginHeld(root, parent, heldOperationID, map[string]string{"original": "intent"})
	heldCloseOperation(t, op)
	heldMust(t, err)
	path := filepath.Join(result.Path, "intent.json")
	want, err := os.ReadFile(path)
	heldMust(t, err)
	before, err := os.Stat(result.Path)
	heldMust(t, err)
	again, result, err := BeginHeld(root, parent, heldOperationID, map[string]string{"replacement": "forbidden"})
	heldCloseOperation(t, again)
	if again != nil || !errors.Is(err, ErrExists) || result != (ReservationResult{Disposition: "existing", Path: filepath.Join(root, heldOperationID)}) {
		t.Fatalf("op=%v result=%+v err=%v", again, result, err)
	}
	got, err := os.ReadFile(path)
	heldMust(t, err)
	after, err := os.Stat(result.Path)
	heldMust(t, err)
	if !bytes.Equal(got, want) || !os.SameFile(before, after) {
		t.Fatal("existing operation changed")
	}
	_, err = parent.Stat()
	heldMust(t, err)
}

func TestBeginHeldRejectsReplacedBinding(t *testing.T) {
	root, parent := heldFixture(t)
	moved := root + "-held"
	heldMust(t, os.Rename(root, moved))
	heldMust(t, os.Mkdir(root, 0700))
	op, result, err := BeginHeld(root, parent, heldOperationID, nil)
	heldCloseOperation(t, op)
	if op != nil || !errors.Is(err, ErrStore) || result.Disposition != "not_attempted" {
		t.Fatalf("op=%v result=%+v err=%v", op, result, err)
	}
	heldAbsent(t, filepath.Join(root, heldOperationID))
	heldAbsent(t, filepath.Join(moved, heldOperationID))
	_, err = parent.Stat()
	heldMust(t, err)
}

func TestBeginHeldUsesExactParentOnReplacement(t *testing.T) {
	for _, step := range []string{"mkdir", "open", "sync"} {
		t.Run(step, func(t *testing.T) {
			root, parent := heldFixture(t)
			moved := root + "-held"
			replace := func() {
				heldMust(t, os.Rename(root, moved))
				heldMust(t, os.Mkdir(root, 0700))
			}
			ops := reservationSyscalls()
			ops.mkdir = func(fd int, name string, mode uint32) error {
				if fd != int(parent.Fd()) {
					t.Fatal("mkdir did not use caller's exact descriptor")
				}
				if step == "mkdir" {
					replace()
				}
				return unix.Mkdirat(fd, name, mode)
			}
			ops.open = func(fd int, name string, flags int, mode uint32) (int, error) {
				if fd != int(parent.Fd()) {
					t.Fatal("open did not use caller's exact descriptor")
				}
				if step == "open" {
					replace()
				}
				return unix.Openat(fd, name, flags, mode)
			}
			ops.sync = func(file *os.File) error {
				if file != parent {
					t.Fatal("sync did not use caller's descriptor")
				}
				if step == "sync" {
					replace()
				}
				return file.Sync()
			}
			op, result, err := beginHeld(root, parent, heldOperationID, nil, ops)
			heldCloseOperation(t, op)
			if !errors.Is(err, ErrStore) || result != (ReservationResult{Disposition: "unknown", Path: filepath.Join(root, heldOperationID)}) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if (op != nil) != (step != "mkdir") {
				t.Fatalf("held operation ownership lost: %v", op)
			}
			heldAbsent(t, filepath.Join(root, heldOperationID))
			info, err := os.Stat(filepath.Join(moved, heldOperationID))
			heldMust(t, err)
			if !owned(info, true) {
				t.Fatal("reservation not retained under original held root")
			}
			heldAbsent(t, filepath.Join(moved, heldOperationID, "intent.json"))
			_, err = parent.Stat()
			heldMust(t, err)
		})
	}
}

func TestCreatedDirectoryRejectsSiblingReplacement(t *testing.T) {
	for _, name := range []string{heldOperationID, "payload", "files"} {
		for _, step := range []string{"open", "sync"} {
			t.Run(name+"/"+step, func(t *testing.T) {
				root, parent := heldFixture(t)
				if name == "files" {
					payload, err := childDir(parent, "payload")
					heldMust(t, err)
					t.Cleanup(func() { heldMust(t, payload.Close()) })
					parent = payload
					root = filepath.Join(root, "payload")
				}
				sibling := filepath.Join(root, "private-sibling")
				heldMust(t, os.Mkdir(sibling, 0700))
				want := []byte("pre-existing evidence must remain unchanged")
				heldMust(t, os.WriteFile(filepath.Join(sibling, "sentinel"), want, 0600))
				before, err := os.Stat(filepath.Join(sibling, "sentinel"))
				heldMust(t, err)
				path := filepath.Join(root, name)
				aside := path + "-created"
				replace := func() {
					heldMust(t, os.Rename(path, aside))
					heldMust(t, os.Rename(sibling, path))
				}
				ops := reservationSyscalls()
				ops.open = func(fd int, child string, flags int, mode uint32) (int, error) {
					if fd != int(parent.Fd()) || child != name {
						t.Fatal("child open did not use supplied parent/name")
					}
					if step == "open" {
						replace()
					}
					return unix.Openat(fd, child, flags, mode)
				}
				syncs, closes := 0, 0
				ops.sync = func(file *os.File) error {
					syncs++
					if file != parent {
						t.Fatal("sync did not use supplied parent")
					}
					if step == "sync" {
						replace()
					}
					return file.Sync()
				}
				var closed *os.File
				ops.close = func(file *os.File) error {
					closes++
					closed = file
					return file.Close()
				}
				if name == heldOperationID {
					op, result, err := beginHeld(root, parent, name, map[string]bool{"approved": true}, ops)
					heldCloseOperation(t, op)
					if op == nil || !errors.Is(err, ErrStore) || result != (ReservationResult{Disposition: "unknown", Path: path}) || closes != 0 {
						t.Fatalf("op=%v result=%+v closes=%d err=%v", op, result, closes, err)
					}
					if err := op.Record("intent.json", "no adoption"); !errors.Is(err, ErrStore) {
						t.Fatalf("failed reservation allowed adoption: %v", err)
					}
				} else {
					child, err := childDirWithIO(parent, name, ops)
					if child != nil {
						t.Cleanup(func() { heldMust(t, child.Close()) })
					}
					if child != nil || !errors.Is(err, ErrStore) || closes != 1 || closed == nil {
						t.Fatalf("child=%v closes=%d err=%v", child, closes, err)
					}
					if _, err := closed.Stat(); !errors.Is(err, os.ErrClosed) {
						t.Fatalf("failed child handle not closed: %v", err)
					}
				}
				if (step == "open" && syncs != 0) || (step == "sync" && syncs != 1) {
					t.Fatalf("continued past failed witness check: syncs=%d", syncs)
				}
				got, err := os.ReadFile(filepath.Join(path, "sentinel"))
				heldMust(t, err)
				after, err := os.Stat(filepath.Join(path, "sentinel"))
				heldMust(t, err)
				if !bytes.Equal(got, want) || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
					t.Fatal("pre-existing sibling sentinel changed")
				}
				entries, err := os.ReadDir(path)
				heldMust(t, err)
				if len(entries) != 1 || entries[0].Name() != "sentinel" {
					t.Fatalf("replacement received new evidence/publication: %v", entries)
				}
				entries, err = os.ReadDir(aside)
				heldMust(t, err)
				if len(entries) != 0 {
					t.Fatalf("reservation continued after replacement: %v", entries)
				}
				_, err = parent.Stat()
				heldMust(t, err)
			})
		}
	}
}

func TestDirectoryWitnessUsesStableIdentity(t *testing.T) {
	root, parent := heldFixture(t)
	const name = "child"
	heldMust(t, unix.Mkdirat(int(parent.Fd()), name, 0700))
	witness, err := directoryWitness(parent, name)
	heldMust(t, err)
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	heldMust(t, err)
	child := os.NewFile(uintptr(fd), "witness-test")
	t.Cleanup(func() { heldMust(t, child.Close()) })
	heldMust(t, os.WriteFile(filepath.Join(root, name, "intent.json"), []byte(`{"approved":true}`), 0600))
	heldMust(t, os.Mkdir(filepath.Join(root, name, "files"), 0700))
	if !matchesDirectoryWitness(parent, name, child, &witness) {
		t.Fatal("record/child creation invalidated stable directory identity")
	}
	for _, field := range []string{"device", "inode", "uid", "gid", "mode", "zero-inode", "zero-nlink"} {
		t.Run(field, func(t *testing.T) {
			changed := witness
			switch field {
			case "device":
				changed.Dev++
			case "inode":
				changed.Ino++
			case "uid":
				changed.Uid++
			case "gid":
				changed.Gid++
			case "mode":
				changed.Mode ^= 0010
			case "zero-inode":
				changed.Ino = 0
			case "zero-nlink":
				changed.Nlink = 0
			}
			if sameDirectoryIdentity(&changed, &witness) {
				t.Fatal("changed or invalid identity accepted")
			}
		})
	}
}

func TestBeginHeldRootLimitIncludesPreviouslyReadEntries(t *testing.T) {
	for _, count := range []int{127, 128, 129} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			root, parent := heldFixture(t)
			for i := 0; i < count; i++ {
				heldMust(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("entry-%03d", i)), nil, 0600))
			}
			_, err := parent.Readdirnames(-1)
			heldMust(t, err)
			op, result, err := BeginHeld(root, parent, heldOperationID, nil)
			heldCloseOperation(t, op)
			if count < 128 {
				heldMust(t, err)
				if op == nil || result.Disposition != "created" {
					t.Fatalf("op=%v result=%+v", op, result)
				}
			} else {
				if op != nil || !errors.Is(err, ErrStore) || result.Disposition != "not_attempted" {
					t.Fatalf("op=%v result=%+v err=%v", op, result, err)
				}
				heldAbsent(t, filepath.Join(root, heldOperationID))
			}
		})
	}
}

func TestBeginHeldPostMkdirFailuresRetainReservation(t *testing.T) {
	for _, step := range []string{"open", "stat-mode", "sync", "record"} {
		t.Run(step, func(t *testing.T) {
			root, parent := heldFixture(t)
			ops := reservationSyscalls()
			var intent any = nil
			wantErr := ErrIO
			switch step {
			case "open":
				ops.open = func(int, string, int, uint32) (int, error) { return -1, unix.EIO }
			case "stat-mode":
				ops.open = func(fd int, name string, flags int, mode uint32) (int, error) {
					heldMust(t, os.Chmod(filepath.Join(root, name), 0755))
					return unix.Openat(fd, name, flags, mode)
				}
				wantErr = ErrStore
			case "sync":
				ops.sync = func(*os.File) error { return unix.EIO }
			case "record":
				intent = make(chan int)
				wantErr = ErrStore
			}
			op, result, err := beginHeld(root, parent, heldOperationID, intent, ops)
			heldCloseOperation(t, op)
			if !errors.Is(err, wantErr) || result != (ReservationResult{Disposition: "unknown", Path: filepath.Join(root, heldOperationID)}) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if (op != nil) != (step != "open") {
				t.Fatalf("held operation ownership lost: %v", op)
			}
			if _, err := os.Lstat(result.Path); err != nil {
				t.Fatalf("reservation not retained: %v", err)
			}
			_, err = parent.Stat()
			heldMust(t, err)
			heldAbsent(t, filepath.Join(result.Path, "intent.json"))
		})
	}
}

func TestBeginHeldChecksBindingAfterIntentRecord(t *testing.T) {
	root, parent := heldFixture(t)
	moved := root + "-held"
	intent := heldIntentFunc(func() ([]byte, error) {
		heldMust(t, os.Rename(root, moved))
		heldMust(t, os.Mkdir(root, 0700))
		return []byte(`{"approved":true}`), nil
	})
	op, result, err := BeginHeld(root, parent, heldOperationID, intent)
	heldCloseOperation(t, op)
	if op == nil || !errors.Is(err, ErrStore) || result != (ReservationResult{Disposition: "unknown", Path: filepath.Join(root, heldOperationID)}) {
		t.Fatalf("op=%v result=%+v err=%v", op, result, err)
	}
	heldAbsent(t, filepath.Join(root, heldOperationID))
	got, err := os.ReadFile(filepath.Join(moved, heldOperationID, "intent.json"))
	heldMust(t, err)
	if string(got) != `{"approved":true}` {
		t.Fatalf("intent not retained under held directory: %s", got)
	}
}

func TestBeginHeldMkdirFailureIsUnknown(t *testing.T) {
	root, parent := heldFixture(t)
	ops := reservationSyscalls()
	ops.mkdir = func(int, string, uint32) error { return unix.EIO }
	op, result, err := beginHeld(root, parent, heldOperationID, nil, ops)
	heldCloseOperation(t, op)
	if op != nil || !errors.Is(err, ErrIO) || result != (ReservationResult{Disposition: "unknown", Path: filepath.Join(root, heldOperationID)}) {
		t.Fatalf("op=%v result=%+v err=%v", op, result, err)
	}
	heldAbsent(t, result.Path)
	_, err = parent.Stat()
	heldMust(t, err)
}

func TestBeginHeldValidationDoesNotCreateRoot(t *testing.T) {
	for _, kind := range []string{"missing", "nil", "mode", "symlink", "relative", "id"} {
		t.Run(kind, func(t *testing.T) {
			root, parent := heldFixture(t)
			id := heldOperationID
			switch kind {
			case "missing":
				root += "-missing"
			case "nil":
				parent = nil
			case "mode":
				heldMust(t, parent.Chmod(0755))
			case "symlink":
				link := root + "-link"
				heldMust(t, os.Symlink(root, link))
				root = link
			case "relative":
				root = "relative-root"
			case "id":
				id = "../escape"
			}
			op, result, err := BeginHeld(root, parent, id, nil)
			heldCloseOperation(t, op)
			if op != nil || !errors.Is(err, ErrStore) || result.Disposition != "not_attempted" {
				t.Fatalf("op=%v result=%+v err=%v", op, result, err)
			}
			if kind == "missing" {
				heldAbsent(t, root)
				opened, err := OpenRoot(root)
				if opened != nil {
					heldMust(t, opened.Close())
					t.Fatal("OpenRoot created missing root")
				}
				if !errors.Is(err, ErrStore) {
					t.Fatalf("OpenRoot missing root: %v", err)
				}
				heldAbsent(t, root)
			}
		})
	}
}

func TestBeginJoinsParentCloseFailure(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			root, _ := heldFixture(t)
			if existing {
				heldMust(t, os.Mkdir(filepath.Join(root, heldOperationID), 0700))
			}
			ops := reservationSyscalls()
			ops.close = func(file *os.File) error {
				heldMust(t, file.Close())
				return io.ErrClosedPipe
			}
			op, err := begin(root, heldOperationID, nil, ops)
			heldCloseOperation(t, op)
			if !errors.Is(err, ErrIO) || !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, ErrExists) != existing || (op == nil) != existing {
				t.Fatalf("op=%v err=%v", op, err)
			}
		})
	}
}
