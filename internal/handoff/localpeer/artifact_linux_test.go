//go:build linux && (amd64 || arm64)

package localpeer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func artifactTestELF() []byte {
	b := make([]byte, 128)
	copy(b, "\x7fELF")
	b[4], b[5], b[6] = 2, 1, 1
	binary.LittleEndian.PutUint16(b[16:], 2)
	machine := uint16(62)
	if runtime.GOARCH == "arm64" {
		machine = 183
	}
	binary.LittleEndian.PutUint16(b[18:], machine)
	binary.LittleEndian.PutUint32(b[20:], 1)
	binary.LittleEndian.PutUint16(b[52:], 64)
	return b
}

func artifactTestConfig(t *testing.T) Config {
	t.Helper()
	// The runner must supply a disk-backed TMPDIR with safe ancestors. Never
	// change global environment, permissions, ownership, or umask to arrange it.
	var fs unix.Statfs_t
	if err := unix.Statfs(os.TempDir(), &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		t.Skip("requires disk-backed TMPDIR")
	}
	for p := filepath.Clean(os.TempDir()); ; p = filepath.Dir(p) {
		s, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		if !s.IsDir() || s.Mode()&os.ModeSymlink != 0 || s.Mode().Perm()&0022 != 0 || s.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
			t.Skip("requires TMPDIR with safe physical ancestors")
		}
		if p == "/" {
			break
		}
	}
	root := t.TempDir()
	if !artifactPath(root) {
		t.Skip("TMPDIR must use portable path components")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	c := Config{HelperPath: filepath.Join(root, "helper"), WorkDir: filepath.Join(root, "work")}
	c.Identity.ID = "test-peer"
	if err := os.Mkdir(c.WorkDir, 0700); err != nil {
		t.Fatal(err)
	}
	artifactTestWrite(t, &c, artifactTestELF())
	return c
}

func artifactTestWrite(t *testing.T, c *Config, data []byte) {
	t.Helper()
	if err := os.WriteFile(c.HelperPath, data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.HelperPath, 0700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	c.Identity.HelperDigest = hex.EncodeToString(digest[:])
}

func artifactTestVerify(t *testing.T, c Config) *verifiedHelper {
	t.Helper()
	v, err := verifyHelper(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	})
	return v
}

func TestArtifactPinnedReadAndWorkChanges(t *testing.T) {
	c := artifactTestConfig(t)
	v := artifactTestVerify(t, c)
	b, err := io.ReadAll(v.file)
	if err != nil || string(b) != string(artifactTestELF()) {
		t.Fatalf("pinned read: %v", err)
	}
	if err := os.WriteFile(filepath.Join(c.WorkDir, "entry"), []byte("work"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(c.WorkDir, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := v.revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v.helperState.size != 128 || v.file == nil || v.work == nil {
		t.Fatal("missing retained state")
	}
}

func TestArtifactConfigBeforeFilesystem(t *testing.T) {
	base := Config{HelperPath: "/does-not-exist/helper", WorkDir: "/does-not-exist/work"}
	base.Identity.ID = "peer"
	base.Identity.HelperDigest = strings.Repeat("0", 64)
	for _, change := range []func(*Config){
		func(c *Config) { c.Identity.ID = "" },
		func(c *Config) { c.Identity.ID = strings.Repeat("a", 65) },
		func(c *Config) { c.Identity.ID = "bad/id" },
		func(c *Config) { c.Identity.HelperDigest = strings.Repeat("z", 64) },
		func(c *Config) { c.Identity.HelperDigest = "00" },
		func(c *Config) { c.HelperPath = "/" },
		func(c *Config) { c.WorkDir = "relative" },
		func(c *Config) { c.HelperPath = "/a/../helper" },
		func(c *Config) { c.HelperPath = "/a//helper" },
		func(c *Config) { c.HelperPath = "/a/helper/" },
		func(c *Config) { c.HelperPath = "/a/with space" },
		func(c *Config) { c.WorkDir = "/a/" + strings.Repeat("a", 256) },
		func(c *Config) { c.HelperPath = "/a/\x00" },
	} {
		c := base
		change(&c)
		if v, err := verifyHelper(context.Background(), c); v != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("configuration accepted: %+v %v", c, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v, err := verifyHelper(ctx, Config{}); v != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation precedence: %v", err)
	}
}

func TestArtifactRejectsUnsafeFiles(t *testing.T) {
	for _, name := range []string{"symlink", "fifo", "directory", "hardlink", "group-write", "other-write", "no-execute", "setuid", "setgid", "sticky", "short", "oversize", "wrong-digest", "script", "mach", "wrong-arch", "wrong-endian", "wrong-class", "wrong-type", "bad-header", "bad-table"} {
		t.Run(name, func(t *testing.T) {
			c := artifactTestConfig(t)
			data := artifactTestELF()
			switch name {
			case "symlink", "fifo", "directory":
				if err := os.Remove(c.HelperPath); err != nil {
					t.Fatal(err)
				}
				var err error
				if name == "symlink" {
					err = os.Symlink("work", c.HelperPath)
				}
				if name == "fifo" {
					err = unix.Mkfifo(c.HelperPath, 0700)
				}
				if name == "directory" {
					err = os.Mkdir(c.HelperPath, 0700)
				}
				if err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(c.HelperPath, c.HelperPath+"-link"); err != nil {
					t.Fatal(err)
				}
			case "group-write", "other-write", "no-execute", "setuid", "setgid", "sticky":
				mode := map[string]os.FileMode{"group-write": 0720, "other-write": 0702, "no-execute": 0600, "setuid": 0700 | os.ModeSetuid, "setgid": 0700 | os.ModeSetgid, "sticky": 0700 | os.ModeSticky}[name]
				if err := os.Chmod(c.HelperPath, mode); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				if err := os.Truncate(c.HelperPath, MaxArtifactBytes+1); err != nil {
					t.Fatal(err)
				}
			case "wrong-digest":
				c.Identity.HelperDigest = strings.Repeat("0", 64)
			default:
				switch name {
				case "short":
					data = data[:63]
				case "script":
					copy(data, "#!/bin/sh\n")
				case "mach":
					copy(data, "\xcf\xfa\xed\xfe")
				case "wrong-arch":
					binary.LittleEndian.PutUint16(data[18:], 3)
				case "wrong-endian":
					data[5] = 2
				case "wrong-class":
					data[4] = 1
				case "wrong-type":
					binary.LittleEndian.PutUint16(data[16:], 1)
				case "bad-header":
					binary.LittleEndian.PutUint16(data[52:], 63)
				case "bad-table":
					binary.LittleEndian.PutUint64(data[32:], 120)
					binary.LittleEndian.PutUint16(data[54:], 56)
					binary.LittleEndian.PutUint16(data[56:], 1)
				}
				artifactTestWrite(t, &c, data)
			}
			v, err := verifyHelper(context.Background(), c)
			if v != nil {
				_ = v.Close()
				t.Fatal("unsafe helper accepted")
			}
			if !errors.Is(err, ErrArtifact) {
				t.Fatalf("expected artifact rejection: %v", err)
			}
		})
	}
}

func TestArtifactWorkAndAncestorSafety(t *testing.T) {
	for _, name := range []string{"work-mode", "work-symlink", "ancestor-write", "ancestor-sticky", "ancestor-symlink"} {
		t.Run(name, func(t *testing.T) {
			c := artifactTestConfig(t)
			parent := filepath.Dir(c.HelperPath)
			switch name {
			case "work-mode":
				if err := os.Chmod(c.WorkDir, 0750); err != nil {
					t.Fatal(err)
				}
			case "work-symlink":
				if err := os.Rename(c.WorkDir, c.WorkDir+"-real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(c.WorkDir+"-real", c.WorkDir); err != nil {
					t.Fatal(err)
				}
			case "ancestor-write", "ancestor-sticky":
				mode := os.FileMode(0720)
				if name == "ancestor-sticky" {
					mode = 0700 | os.ModeSticky
				}
				if err := os.Chmod(parent, mode); err != nil {
					t.Fatal(err)
				}
			case "ancestor-symlink":
				alias := filepath.Join(parent, "alias")
				if err := os.Symlink(parent, alias); err != nil {
					t.Fatal(err)
				}
				c.HelperPath = filepath.Join(alias, "helper")
			}
			if v, err := verifyHelper(context.Background(), c); err == nil {
				_ = v.Close()
				t.Fatal("unsafe path accepted")
			}
		})
	}
}

func TestArtifactRevalidateChanges(t *testing.T) {
	for _, name := range []string{"replace-helper", "replace-work", "mtime", "ctime", "ancestor-mode", "ancestor-replace", "work-mode", "content"} {
		t.Run(name, func(t *testing.T) {
			c := artifactTestConfig(t)
			v := artifactTestVerify(t, c)
			switch name {
			case "replace-helper":
				if err := os.Rename(c.HelperPath, c.HelperPath+"-old"); err != nil {
					t.Fatal(err)
				}
				artifactTestWrite(t, &c, artifactTestELF())
				b, err := io.ReadAll(v.file)
				if err != nil || string(b) != string(artifactTestELF()) {
					t.Fatal("original pinned inode lost")
				}
			case "replace-work":
				if err := os.Rename(c.WorkDir, c.WorkDir+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(c.WorkDir, 0700); err != nil {
					t.Fatal(err)
				}
			case "mtime":
				stamp := time.Unix(v.helperState.mtime.Sec-10, 0)
				if err := os.Chtimes(c.HelperPath, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			case "ctime":
				// Restore mode, size and mtime; ctime must still detect mutation.
				if err := os.Chmod(c.HelperPath, 0500); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(c.HelperPath, 0700); err != nil {
					t.Fatal(err)
				}
				s, err := artifactStat(v.file)
				if err != nil {
					t.Fatal(err)
				}
				if s.ctime == v.helperState.ctime {
					t.Skip("filesystem ctime resolution did not distinguish mutation")
				}
			case "ancestor-mode":
				if err := os.Chmod(filepath.Dir(c.HelperPath), 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(filepath.Dir(c.HelperPath), 0700); err != nil {
						t.Error(err)
					}
				})
			case "ancestor-replace":
				parent := filepath.Dir(c.HelperPath)
				if err := os.Rename(parent, parent+"-old"); err != nil {
					t.Fatal(err)
				}
				// Restore the t.TempDir binding before fixture cleanup.
				defer func() {
					if err := os.Rename(parent+"-old", parent); err != nil {
						t.Error(err)
					}
				}()
			case "work-mode":
				if err := os.Chmod(c.WorkDir, 0755); err != nil {
					t.Fatal(err)
				}
			case "content":
				data := artifactTestELF()
				data[100] = 1
				artifactTestWrite(t, &c, data)
			}
			if err := v.revalidate(context.Background()); !errors.Is(err, ErrArtifact) {
				t.Fatalf("change missed: %v", err)
			}
		})
	}
}

func TestArtifactLeaseCancellationAndClose(t *testing.T) {
	c := artifactTestConfig(t)
	v := artifactTestVerify(t, c)
	if err := v.revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if second, err := verifyHelper(context.Background(), c); second != nil || !errors.Is(err, ErrBusy) {
		if second != nil {
			_ = second.Close()
		}
		t.Fatalf("lease not exclusive: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.revalidate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f, w := v.file, v.work
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("helper not closed: %v", err)
	}
	if _, err := w.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("work not closed: %v", err)
	}
	if err := v.revalidate(context.Background()); !errors.Is(err, ErrArtifact) {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	artifactTestVerify(t, c)
}

func TestArtifactCloseAttemptsBothDescriptors(t *testing.T) {
	c := artifactTestConfig(t)
	v := artifactTestVerify(t, c)
	f, w := v.file, v.work
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	err := v.Close()
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok || len(joined.Unwrap()) != 2 {
		t.Fatalf("close errors not both reported: %v", err)
	}
	artifactTestVerify(t, c)
}

func TestArtifactOwnGoBinaryHashOnly(t *testing.T) {
	c := artifactTestConfig(t)
	name, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := in.Close(); err != nil {
			t.Error(err)
		}
	}()
	out, err := os.OpenFile(c.HelperPath, os.O_WRONLY|os.O_TRUNC, 0700)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, MaxArtifactBytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatal(errors.Join(copyErr, closeErr))
	}
	if n > MaxArtifactBytes {
		t.Skip("test binary exceeds artifact bound")
	}
	c.Identity.HelperDigest = hex.EncodeToString(h.Sum(nil))
	v := artifactTestVerify(t, c)
	if err := v.revalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactFailureClosesFDsAndReleasesLease(t *testing.T) {
	c := artifactTestConfig(t)
	good := c.Identity.HelperDigest
	c.Identity.HelperDigest = strings.Repeat("0", 64)
	before, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		v, err := verifyHelper(context.Background(), c)
		if v != nil || !errors.Is(err, ErrArtifact) {
			if v != nil {
				_ = v.Close()
			}
			t.Fatalf("bad digest accepted: %v", err)
		}
	}
	after, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("descriptor leak: before=%d after=%d", len(before), len(after))
	}
	c.Identity.HelperDigest = good
	artifactTestVerify(t, c)
}

func TestArtifactELFHeaderBounds(t *testing.T) {
	h := artifactTestELF()[:64]
	if !artifactELF(h, 128) {
		t.Fatal("native EXEC header rejected")
	}
	binary.LittleEndian.PutUint16(h[16:], 3)
	if !artifactELF(h, 128) {
		t.Fatal("native DYN header rejected")
	}
	binary.LittleEndian.PutUint64(h[32:], 64)
	binary.LittleEndian.PutUint16(h[54:], 56)
	binary.LittleEndian.PutUint16(h[56:], 1)
	if !artifactELF(h, 120) || artifactELF(h, 119) {
		t.Fatal("program table bounds incorrect")
	}
	binary.LittleEndian.PutUint64(h[32:], ^uint64(0)-1)
	if artifactELF(h, 128) {
		t.Fatal("overflowing table accepted")
	}
}
