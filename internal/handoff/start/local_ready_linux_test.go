//go:build linux

package start

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/payload"
)

func TestLocalReadyNoSourceOrBlobDataOpens(t *testing.T) {
	p, plan, approval, deps := localFixture(t, false)
	result, err := executeLocal(context.Background(), p, plan, approval, deps)
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	})
	watch := func(path string) {
		t.Helper()
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF); err != nil {
			t.Fatal(err)
		}
	}
	for i, path := range p.Policy.Paths {
		watch(filepath.Join(p.SourceDir, path))
		watch(filepath.Join(result.WorktreePath, path))
		watch(filepath.Join(result.PayloadReceipt.Directory, "files", fmt.Sprintf("%06d.bin", i)))
	}
	inspection, err := OpenLocalReady(context.Background(), p, plan.OperationID, result, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inspection.Retained.Close() })
	if err := inspection.Retained.Close(); err != nil {
		t.Fatal(err)
	}
	var events [4096]byte
	if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("inspection opened/read/changed source or blob data: n=%d err=%v", n, err)
	}
	// A foreign readiness marker is never acknowledgment. Watch the root itself
	// to prove that admission failures precede even its read-only acquisition.
	watch(p.OperationRoot)
	if _, err := OpenLocalReady(context.Background(), p, plan.OperationID, result, false); !errors.Is(err, ErrApproval) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenLocalReady(ctx, p, plan.OperationID, result, true); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
	bad := result
	bad.OperationPath += "-redirected"
	if _, err := OpenLocalReady(context.Background(), p, plan.OperationID, bad, true); err == nil {
		t.Fatal("redirect accepted")
	}
	if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("admission failure touched filesystem: n=%d err=%v", n, err)
	}
}

func TestLocalReadyHeldRecordAndParentBindings(t *testing.T) {
	rootPath := filepath.Join(t.TempDir(), "operation-root")
	if err := os.Mkdir(rootPath, 0700); err != nil {
		t.Fatal(err)
	}
	opPath := filepath.Join(rootPath, fixtureOperation)
	if err := os.Mkdir(opPath, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(opPath, "intent.json")
	if err := os.WriteFile(path, []byte(`{"contract":"synthetic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := payload.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	fd, err := unix.Openat(int(root.Fd()), fixtureOperation, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	op := os.NewFile(uintptr(fd), "owned-synthetic-operation")
	t.Cleanup(func() { _ = op.Close() })
	r := readyRecords{root: root, op: op, rootPath: rootPath, id: fixtureOperation, states: map[string]readyState{}}
	r.rootState, err = readyStat(root)
	if err != nil {
		t.Fatal(err)
	}
	r.opState, err = readyStat(op)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.read(context.Background(), "intent.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"contract":"synthetic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if r.check() == nil {
		t.Fatal("identical-byte named record replacement accepted")
	}
	// Forget the record observation to isolate the held operation-name binding.
	r.states = map[string]readyState{}
	r.opState, _ = readyStat(op)
	if err := os.Rename(opPath, opPath+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(opPath, 0700); err != nil {
		t.Fatal(err)
	}
	r.rootState, _ = readyStat(root)
	if r.check() == nil {
		t.Fatal("held operation replaced under root")
	}
	// The root name itself must still name the held root descriptor.
	if err := os.Rename(rootPath, rootPath+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rootPath, 0700); err != nil {
		t.Fatal(err)
	}
	if r.check() == nil {
		t.Fatal("held root replaced under physical path")
	}
}
