package collect

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Native-only fixtures. The parent must supply the disk-backed TMPDIR used by
// recoveryTestRoot. chmod is test-only, fixed-argument, on framework-owned data.
func TestPrivacyDarwinNative(t *testing.T) {
	t.Run("ordinary-root", func(t *testing.T) {
		root := recoveryTestRoot(t)
		f, err := os.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := recoveryPrivacy(f); err != nil {
			t.Fatalf("ordinary root lacks positive native ACL proof: %v", err)
		}
	})
	t.Run("inheritable-allow", privacyDarwinNativeAllow)
	for _, tc := range []struct{ name, option, ace string }{
		{"deny", "+a", "everyone deny writeextattr,file_inherit,directory_inherit"},
		{"inherited-allow", "+ai", "everyone allow read,readattr,readextattr,readsecurity,file_inherit,directory_inherit"},
		{"inherited-deny", "+ai", "everyone deny writeextattr,file_inherit,directory_inherit"},
		{"only-inherit-flags", "+a", "everyone allow read,file_inherit,directory_inherit,only_inherit"},
	} {
		t.Run(tc.name, func(t *testing.T) { privacyDarwinNativeRefusal(t, tc.option, tc.ace) })
	}
	t.Run("descriptor-access-modes", func(t *testing.T) {
		root := recoveryTestRoot(t)
		name := filepath.Join(root, "private-file")
		writer, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
		if err := recoveryPrivacy(writer); err != nil {
			t.Fatalf("O_WRONLY new file: %v", err)
		}
		reader, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		if err := recoveryPrivacy(reader); err != nil {
			t.Fatalf("O_RDONLY regular file: %v", err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if recoveryPrivacy(reader) == nil {
			t.Fatal("accepted closed descriptor")
		}
	})
	t.Run("ordinary-retain-ready", func(t *testing.T) {
		root := recoveryTestRoot(t)
		spec := recoveryTestSpec(t)
		input := recoveryTestStream(t, spec)
		r, err := Retain(context.Background(), root, spec, input)
		if err != nil || r.Disposition != "verified" || input.closes != 1 || input.reads == 0 {
			t.Fatalf("ordinary Retain: %+v %v", r, err)
		}
		b, err := os.ReadFile(filepath.Join(r.Directory, "ready.json"))
		if err != nil {
			t.Fatal(err)
		}
		var saved RecoveryReceipt
		if err := json.Unmarshal(b, &saved); err != nil || saved != r {
			t.Fatalf("ready receipt: %+v %v", saved, err)
		}
	})
}

func privacyDarwinNativeAllow(t *testing.T) {
	privacyDarwinNativeRefusal(t, "+a", "everyone allow read,readattr,readextattr,readsecurity,file_inherit,directory_inherit")
}

// Bound both runtime and diagnostic storage for test-only fixed /bin/chmod.
type privacyDarwinTestOutput struct{ data []byte }

func (o *privacyDarwinTestOutput) Write(p []byte) (int, error) {
	n := len(p)
	if left := 4096 - len(o.data); left > 0 {
		if len(p) > left {
			p = p[:left]
		}
		o.data = append(o.data, p...)
	}
	return n, nil
}

func privacyDarwinNativeRefusal(t *testing.T, option, ace string) {
	t.Helper()
	root := recoveryTestRoot(t)
	f, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := recoveryPrivacy(f); err != nil {
		t.Fatalf("positive control before ACL insertion: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/chmod", option, ace, root)
	cmd.WaitDelay = time.Second
	var out privacyDarwinTestOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("owned ACL fixture: %v: %s", err, out.data)
	}
	if recoveryPrivacy(f) == nil {
		t.Fatal("accepted nonempty/flagged ACL")
	}
	before, err := recoveryStat(f)
	if err != nil || !before.safeDir(true) {
		t.Fatalf("fixture lost safe mode/owner: %+v %v", before, err)
	}
	spec := recoveryTestSpec(t)
	input := recoveryTestStream(t, spec)
	r, err := Retain(context.Background(), root, spec, input)
	if !errors.Is(err, ErrRecovery) || !errors.Is(err, ErrRecoveryPrivacy) || r != (RecoveryReceipt{}) || input.closes != 1 || input.reads != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("ACL denied root changed", err)
	}
	if recoveryPrivacy(f) == nil {
		t.Fatal("root ACL was repaired")
	}
	after, err := recoveryStat(f)
	if err != nil || after != before {
		t.Fatalf("rejected root metadata changed: %+v -> %+v: %v", before, after, err)
	}
}

func TestPrivacyDarwinNativeMetadata(t *testing.T) {
	f, err := os.Open(recoveryTestRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	before := recoveryNative(st)
	if err := privacyDarwinMetadata(before, st); err != nil {
		t.Fatal("matching metadata refused", err)
	}
	for _, field := range []string{"dev", "ino", "links", "size", "mode", "uid", "gid", "mtime", "ctime", "zero"} {
		t.Run(field, func(t *testing.T) {
			bad := st
			switch field {
			case "dev":
				bad.Dev++
			case "ino":
				bad.Ino++
			case "links":
				bad.Nlink++
			case "size":
				bad.Size++
			case "mode":
				bad.Mode ^= 1
			case "uid":
				bad.Uid++
			case "gid":
				bad.Gid++
			case "mtime":
				bad.Mtim.Nsec++
			case "ctime":
				bad.Ctim.Nsec++
			case "zero":
				bad = unix.Stat_t{}
			}
			if privacyDarwinMetadata(before, bad) == nil {
				t.Fatal("accepted stale or unpopulated native metadata")
			}
		})
	}
	st.Atim.Sec++
	if err := privacyDarwinMetadata(before, st); err != nil {
		t.Fatal("atime should not affect proof", err)
	}
}

func TestPrivacyDarwinNativeAPIErrors(t *testing.T) {
	p, _, _ := privacySyscall6(privacyFilesecInitAddr, 0, 0, 0, 0, 0, 0)
	if p == 0 {
		t.Fatal("filesec_init returned NULL")
	}
	defer privacySyscall6(privacyFilesecFreeAddr, p, 0, 0, 0, 0, 0)
	valid := int32(-1)
	r, _, errno := privacySyscall6(privacyFilesecQueryAddr, p, privacyDarwinMode, uintptr(unsafe.Pointer(&valid)), 0, 0, 0)
	runtime.KeepAlive(&valid)
	if int32(r) != 0 || errno != 0 || valid != 0 {
		t.Fatalf("fresh MODE query: r=%d errno=%v valid=%d", int32(r), errno, valid)
	}
	var st unix.Stat_t
	r, _, errno = privacySyscall6(privacyFstatxAddr, ^uintptr(0), uintptr(unsafe.Pointer(&st)), p, 0, 0, 0)
	runtime.KeepAlive(&st)
	if int32(r) != -1 || errno != unix.EBADF {
		t.Fatalf("invalid fd stat: r=%d errno=%v", int32(r), errno)
	}
	valid = -1
	r, _, errno = privacySyscall6(privacyFilesecQueryAddr, p, privacyDarwinMode, uintptr(unsafe.Pointer(&valid)), 0, 0, 0)
	runtime.KeepAlive(&valid)
	if int32(r) != 0 || errno != 0 || valid != 0 {
		t.Fatalf("failed stat populated MODE: r=%d errno=%v valid=%d", int32(r), errno, valid)
	}
	valid = -1
	r, _, errno = privacySyscall6(privacyFilesecQueryAddr, p, 0, uintptr(unsafe.Pointer(&valid)), 0, 0, 0)
	runtime.KeepAlive(&valid)
	if int32(r) != -1 || errno != unix.EINVAL || valid != -1 {
		t.Fatalf("invalid property query: r=%d errno=%v valid=%d", int32(r), errno, valid)
	}
}

func TestPrivacyDarwinConcurrentQueries(t *testing.T) {
	f, err := os.Open(recoveryTestRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := recoveryPrivacy(f); err != nil {
		t.Fatal("positive control before concurrent queries", err)
	}
	const workers, iterations = 4, 32
	failures := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range iterations {
				// A fresh opaque native object and fresh Go output storage must
				// remain valid across scheduling and collection on every call.
				scratch := make([]byte, 4096)
				scratch[0] = byte(i)
				if i%8 == 0 {
					runtime.GC()
				}
				if err := recoveryPrivacy(f); err != nil {
					failures <- err
					return
				}
				runtime.KeepAlive(scratch)
			}
		}()
	}
	wg.Wait() // Join every query before releasing the descriptor/owned fixture.
	close(failures)
	for err := range failures {
		t.Error("concurrent native privacy query", err)
	}
}
