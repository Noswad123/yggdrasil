//go:build darwin && arm64

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Only this native test binary is copied and executed. No shell, SSH, source
// program, network, descendant process or qualification bypass is involved.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "--localpeer-darwin-fixture" {
		switch os.Args[2] {
		case "exit":
			os.Exit(7)
		case "echo":
			_, err := io.Copy(os.Stdout, os.Stdin)
			if err != nil {
				os.Exit(91)
			}
			os.Exit(0)
		case "hold":
			time.Sleep(10 * time.Second)
			os.Exit(92)
		}
		os.Exit(93)
	}
	os.Exit(m.Run())
}

func darwinProcessConfig(t *testing.T) Config {
	t.Helper()
	// The parent must supply a disk-backed TMPDIR under physical /Users.
	// Resolve macOS /var aliases, but never fall back to another location.
	if os.Getenv("TMPDIR") == "" {
		t.Skip("requires parent-supplied disk-backed TMPDIR")
	}
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(base, "/Users/") {
		t.Skip("requires physical TMPDIR under /Users")
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(base, &fs); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(unix.ByteSliceToString(fs.Mntfromname[:]), "/dev/disk") || (unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" && unix.ByteSliceToString(fs.Fstypename[:]) != "hfs") {
		t.Skip("requires parent-verified physical disk-backed APFS/HFS TMPDIR")
	}
	if fs.Bavail*uint64(fs.Bsize) < 2*MaxArtifactBytes {
		t.Skip("insufficient fixture disk space")
	}
	for p := base; ; p = filepath.Dir(p) {
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&07022 != 0 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
			t.Skip("requires safe physical TMPDIR ancestors")
		}
		if p == "/" {
			break
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(root, base+"/") {
		t.Fatal("test directory escaped supplied physical TMPDIR")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	c := Config{HelperPath: filepath.Join(root, "helper"), WorkDir: filepath.Join(root, "work")}
	c.Identity.ID = "darwin-test"
	if err := os.Mkdir(c.WorkDir, 0700); err != nil {
		t.Fatal(err)
	}
	name, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil || st.Size() > MaxArtifactBytes {
		t.Fatalf("native test binary exceeds fixture cap or stat failed: %v", err)
	}
	dst, err := os.OpenFile(c.HelperPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, MaxArtifactBytes+1))
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil || n != st.Size() || n > MaxArtifactBytes {
		t.Fatalf("copy native binary: n=%d copy=%v close=%v", n, copyErr, closeErr)
	}
	if err := os.Chmod(c.HelperPath, 0700); err != nil {
		t.Fatal(err)
	}
	c.Identity.HelperDigest = hex.EncodeToString(h.Sum(nil))
	return c
}

func darwinProcessLaunch(t *testing.T, ctx context.Context, c Config, mode string) *processSession {
	t.Helper()
	var s *processSession
	// Registered before launch, after TempDir cleanup: join before file deletion.
	t.Cleanup(func() {
		if s != nil {
			_ = s.Abort(context.Background())
		}
	})
	session, err := LaunchPinned(ctx, c, Invocation{Args: []string{"--localpeer-darwin-fixture", mode}, Budget: 5 * time.Second})
	if session != nil {
		s = session.(*processSession)
	}
	if err != nil || s == nil {
		t.Fatalf("launch: session=%v err=%v", session, err)
	}
	if s.cmd.Path != c.HelperPath || len(s.cmd.ExtraFiles) != 0 || s.cmd.Args[0] != c.HelperPath {
		t.Fatal("Darwin launch must use verified named path without ExtraFiles")
	}
	return s
}

func darwinProcessAwait(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out awaiting process condition")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDarwinSnapshotIdentity(t *testing.T) {
	pid := os.Getpid() + 1
	var k unix.KinfoProc
	k.Proc.P_pid, k.Eproc.Ppid, k.Eproc.Pgid = int32(pid), int32(os.Getpid()), int32(pid)
	k.Proc.P_starttime = unix.Timeval{Sec: 123, Usec: 456}
	for _, state := range []int8{1, 2, 3, 4, 5} {
		k.Proc.P_stat = state
		var o childObservation
		for range 3 {
			if exited, err := o.snapshot(pid, &k); err != nil || exited != (state == 5) {
				t.Fatalf("state=%d exited=%v err=%v", state, exited, err)
			}
		}
	}
	k.Proc.P_stat = 2
	for _, mutate := range []func(*unix.KinfoProc){
		func(k *unix.KinfoProc) { k.Proc.P_pid++ },
		func(k *unix.KinfoProc) { k.Eproc.Ppid++ },
		func(k *unix.KinfoProc) { k.Eproc.Pgid++ },
		func(k *unix.KinfoProc) { k.Proc.P_starttime = unix.Timeval{} },
		func(k *unix.KinfoProc) { k.Proc.P_starttime.Usec = 1000000 },
		func(k *unix.KinfoProc) { k.Proc.P_starttime.Sec++ },
		func(k *unix.KinfoProc) { k.Proc.P_stat = 0 },
		func(k *unix.KinfoProc) { k.Proc.P_stat = 6 },
	} {
		o := childObservation{start: k.Proc.P_starttime}
		bad := k
		mutate(&bad)
		if _, err := o.snapshot(pid, &bad); !errors.Is(err, unix.ECHILD) {
			t.Fatalf("mismatching snapshot accepted: %+v err=%v", bad, err)
		}
	}
	var o childObservation
	if _, err := o.observe(os.Getpid()); !errors.Is(err, unix.ECHILD) {
		t.Fatalf("non-child self snapshot: %v", err)
	}
}

func TestDarwinImmediateExitRemainsUnreaped(t *testing.T) {
	c := darwinProcessConfig(t)
	s := darwinProcessLaunch(t, context.Background(), c, "exit")
	darwinProcessAwait(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.exitObserved
	})
	var o childObservation
	for range 10 {
		if exited, err := o.observe(s.cmd.Process.Pid); !exited || err != nil {
			t.Fatalf("non-reaping repeated snapshot: exited=%v err=%v", exited, err)
		}
	}
	s.mu.Lock()
	held := !s.reaping && !s.reaped && s.cmd.ProcessState == nil
	s.mu.Unlock()
	if !held {
		t.Fatal("child reaped before stream terminal")
	}
	if err := s.Input().Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(s.Output()); err != nil || len(data) != 0 {
		t.Fatalf("output=%q err=%v", data, err)
	}
	if exit, err := s.Wait(context.Background()); err != nil || !exit.Known || exit.Code != 7 {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	s.requestStop(ErrProcess)
	s.mu.Lock()
	stopped, reaped, failure := s.stopped, s.reaped, s.failure
	s.mu.Unlock()
	if stopped || !reaped || failure != nil {
		t.Fatalf("postreap stop changed lifecycle: stopped=%v reaped=%v failure=%v", stopped, reaped, failure)
	}
	if _, err := o.observe(s.cmd.Process.Pid); !errors.Is(err, unix.ECHILD) {
		t.Fatalf("reaped child snapshot: %v", err)
	}
	if err := InspectPinned(context.Background(), c); err != nil {
		t.Fatalf("lease not released: %v", err)
	}
}

func TestDarwinLaunchHalfCloseAndEOF(t *testing.T) {
	c := darwinProcessConfig(t)
	if p, err := New(context.Background(), c); p != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("typed Darwin localpeer unexpectedly available: peer=%v err=%v", p, err)
	}
	if err := InspectPinned(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	s := darwinProcessLaunch(t, context.Background(), c, "echo")
	if _, err := s.Input().Write([]byte("half-close")); err != nil {
		t.Fatal(err)
	}
	if err := s.Input().Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(s.Output())
	if err != nil || string(data) != "half-close" {
		t.Fatalf("output=%q err=%v", data, err)
	}
	if exit, err := s.Wait(context.Background()); err != nil || !exit.Known || exit.Code != 0 {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
}

func TestDarwinCancellationJoinsBlockedIO(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(map[bool]string{false: "read", true: "write"}[write], func(t *testing.T) {
			c := darwinProcessConfig(t)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			s := darwinProcessLaunch(t, ctx, c, "hold")
			done := make(chan error, 1)
			// Join the worker even if an assertion fails before cancellation.
			t.Cleanup(func() { _ = s.Abort(context.Background()); <-done })
			go func() {
				var err error
				if write {
					_, err = s.Input().Write(bytes.Repeat([]byte{'b'}, 8<<20))
				} else {
					var b [1]byte
					_, err = s.Output().Read(b[:])
				}
				done <- err
			}()
			darwinProcessAwait(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.inActive+s.outActive > 0
			})
			cancel()
			if exit, err := s.Wait(context.Background()); !errors.Is(err, context.Canceled) || !exit.Known {
				t.Fatalf("cancellation exit=%+v err=%v", exit, err)
			}
			if err := InspectPinned(context.Background(), c); err != nil {
				t.Fatalf("cancellation retained lease: %v", err)
			}
		})
	}
}

func TestDarwinStopNeverSignalsWithoutOwnership(t *testing.T) {
	// A nil command deliberately makes any attempt to obtain a numeric PID
	// fail locally, rather than risking a signal to an unowned process.
	for _, state := range []string{"ownership-lost", "reaping", "reaped"} {
		t.Run(state, func(t *testing.T) {
			s := &processSession{notify: make(chan struct{}, 1)}
			if state == "reaping" {
				s.reaping = true
				s.requestStop(ErrProcess)
				return
			}
			if state == "reaped" {
				s.reaped = true
				s.requestStop(ErrProcess)
				return
			}
			s.ownershipLost = true
			ends := make([]*pipeEnd, 0, 3)
			for range 3 {
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
				ends = append(ends, &pipeEnd{file: r})
			}
			s.input = &processInput{s: s, end: ends[0]}
			s.output = &processOutput{s: s, end: ends[1]}
			s.stderr = ends[2]
			s.requestStop(ErrProcess)
			if !s.stopped || !s.inTerminal || !s.outTerminal {
				t.Fatal("ownership loss did not terminate parent streams")
			}
		})
	}
}
