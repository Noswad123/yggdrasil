//go:build darwin && arm64

package localpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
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

func darwinArtifactConfig(t *testing.T) Config {
	t.Helper()
	// Only fixtures resolve macOS /var aliases. Production never resolves or
	// repairs configured paths. The parent supplies a disk-backed safe TMPDIR.
	if os.Getenv("TMPDIR") == "" {
		t.Skip("requires parent-supplied disk-backed TMPDIR")
	}
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(base, &fs); err != nil {
		t.Fatal(err)
	}
	fsType := unix.ByteSliceToString(fs.Fstypename[:])
	if !strings.HasPrefix(unix.ByteSliceToString(fs.Mntfromname[:]), "/dev/disk") || (fsType != "apfs" && fsType != "hfs") {
		t.Skip("requires disk-backed APFS/HFS TMPDIR")
	}
	if fs.Bavail*uint64(fs.Bsize) < 1<<20 {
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
	if !artifactPath(root) {
		t.Skip("requires bounded portable physical fixture path")
	}
	c := Config{HelperPath: filepath.Join(root, "helper"), WorkDir: filepath.Join(root, "work")}
	c.Identity.ID = "test-peer"
	if err := os.Mkdir(c.WorkDir, 0700); err != nil {
		t.Fatal(err)
	}
	darwinArtifactWrite(t, &c, machoTestThin(artifactARM64, 0))
	return c
}

func darwinArtifactWrite(t *testing.T, c *Config, b []byte) {
	t.Helper()
	if err := os.WriteFile(c.HelperPath, b, 0700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(b)
	c.Identity.HelperDigest = hex.EncodeToString(digest[:])
}

func darwinArtifactVerify(t *testing.T, c Config) *verifiedHelper {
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

func TestDarwinArtifactInspectAndRead(t *testing.T) {
	c := darwinArtifactConfig(t)
	// A synthetic Mach-O is admitted for inspection, never executed. This does
	// not assert that the OS loader or code-signing policy would accept it.
	if err := InspectPinned(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	v := darwinArtifactVerify(t, c)
	b, err := io.ReadAll(v.file)
	if err != nil || !bytes.Equal(b, machoTestThin(artifactARM64, 0)) {
		t.Fatalf("retained readable file/reset offset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(c.WorkDir, "entry"), []byte("work"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(c.WorkDir, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(c.WorkDir), "sibling"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := v.revalidate(context.Background()); err != nil {
		t.Fatalf("ordinary directory churn: %v", err)
	}
	var raw unix.Stat_t
	if err := unix.Fstat(int(v.file.Fd()), &raw); err != nil {
		t.Fatal(err)
	}
	s := v.helperState
	if s.dev != uint64(uint32(raw.Dev)) || s.mode != uint32(raw.Mode) || s.links != uint64(raw.Nlink) || s.birthtime != raw.Btim || s.flags != raw.Flags || s.gen != raw.Gen {
		t.Fatal("Darwin stat normalization lost proof fields")
	}
}

func TestDarwinArtifactConfigAndContext(t *testing.T) {
	c := Config{HelperPath: "/not-present/helper", WorkDir: "/not-present/work"}
	c.Identity.ID, c.Identity.HelperDigest = "peer", strings.Repeat("0", 64)
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Identity.ID = "" },
		func(c *Config) { c.Identity.ID = "-peer" },
		func(c *Config) { c.Identity.ID = strings.Repeat("p", 65) },
		func(c *Config) { c.Identity.HelperDigest = "00" },
		func(c *Config) { c.Identity.HelperDigest = strings.Repeat("z", 64) },
		func(c *Config) { c.HelperPath = "/" },
		func(c *Config) { c.HelperPath = "/a/../helper" },
		func(c *Config) { c.HelperPath = "/a//helper" },
		func(c *Config) { c.HelperPath = "/a/helper/" },
		func(c *Config) { c.HelperPath = "/a/with space" },
		func(c *Config) { c.HelperPath = "/a/\x00" },
		func(c *Config) { c.HelperPath = "/a/\xff" },
		func(c *Config) { c.WorkDir = "relative" },
		func(c *Config) { c.WorkDir = "/a/" + strings.Repeat("a", 256) },
		func(c *Config) { c.WorkDir = "/" + strings.Repeat("a/", 2048) + "work" },
	} {
		bad := c
		mutate(&bad)
		if v, err := verifyHelper(context.Background(), bad); v != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("bad config accepted: %v", err)
		}
	}
	if v, err := verifyHelper(nil, c); v != nil || !errors.Is(err, ErrRequest) {
		t.Fatalf("nil context: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v, err := verifyHelper(ctx, Config{}); v != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation precedence: %v", err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	if v, err := verifyHelper(ctx, c); v != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired context: %v", err)
	}
}

func TestDarwinArtifactStaticRefusals(t *testing.T) {
	for _, name := range []string{"symlink", "fifo", "directory", "hardlink", "group-write", "other-write", "no-execute", "setuid", "setgid", "sticky", "short", "oversize", "digest", "script", "ELF", "x86", "dylib", "object", "subtype"} {
		t.Run(name, func(t *testing.T) {
			c := darwinArtifactConfig(t)
			b := machoTestThin(artifactARM64, 0)
			switch name {
			case "symlink", "fifo", "directory":
				if err := os.Remove(c.HelperPath); err != nil {
					t.Fatal(err)
				}
				var err error
				switch name {
				case "symlink":
					err = os.Symlink("work", c.HelperPath)
				case "fifo":
					err = unix.Mkfifo(c.HelperPath, 0700)
				case "directory":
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
			case "digest":
				c.Identity.HelperDigest = strings.Repeat("0", 64)
			default:
				switch name {
				case "short":
					b = b[:31]
				case "script":
					copy(b, "#!/bin/sh\n")
				case "ELF":
					copy(b, "\x7fELF")
				case "x86":
					binary.LittleEndian.PutUint32(b[4:], 0x01000007)
				case "dylib":
					binary.LittleEndian.PutUint32(b[12:], 6)
				case "object":
					binary.LittleEndian.PutUint32(b[12:], 1)
				case "subtype":
					binary.LittleEndian.PutUint32(b[8:], 3)
				}
				darwinArtifactWrite(t, &c, b)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if v, err := verifyHelper(ctx, c); v != nil || !errors.Is(err, ErrArtifact) || errors.Is(err, context.DeadlineExceeded) {
				if v != nil {
					_ = v.Close()
				}
				t.Fatalf("static unsafe helper not promptly refused: %v", err)
			}
		})
	}
}

func TestDarwinArtifactPathsAndNoRepair(t *testing.T) {
	for _, name := range []string{"work-mode", "work-symlink", "ancestor-write", "ancestor-sticky", "ancestor-symlink", "missing-work", "missing-helper"} {
		t.Run(name, func(t *testing.T) {
			c := darwinArtifactConfig(t)
			root := filepath.Dir(c.HelperPath)
			switch name {
			case "work-mode":
				if err := os.Chmod(c.WorkDir, 0750); err != nil {
					t.Fatal(err)
				}
			case "work-symlink":
				if err := os.Rename(c.WorkDir, c.WorkDir+"-real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("work-real", c.WorkDir); err != nil {
					t.Fatal(err)
				}
			case "ancestor-write", "ancestor-sticky":
				mode := os.FileMode(0720)
				if name == "ancestor-sticky" {
					mode = 0700 | os.ModeSticky
				}
				if err := os.Chmod(root, mode); err != nil {
					t.Fatal(err)
				}
			case "ancestor-symlink":
				if err := os.Symlink(root, filepath.Join(root, "alias")); err != nil {
					t.Fatal(err)
				}
				c.HelperPath = filepath.Join(root, "alias", "helper")
			case "missing-work":
				if err := os.Remove(c.WorkDir); err != nil {
					t.Fatal(err)
				}
			case "missing-helper":
				if err := os.Remove(c.HelperPath); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(c.WorkDir)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if v, err := verifyHelper(context.Background(), c); v != nil || !errors.Is(err, ErrArtifact) {
				if v != nil {
					_ = v.Close()
				}
				t.Fatalf("unsafe path accepted: %v", err)
			}
			after, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(before) != len(after) {
				t.Fatal("verification created/removed files")
			}
			for i := range before {
				if before[i].Name() != after[i].Name() {
					t.Fatal("verification changed directory entries")
				}
			}
			if info != nil {
				afterInfo, err := os.Lstat(c.WorkDir)
				if err != nil || info.Mode() != afterInfo.Mode() {
					t.Fatal("verification repaired work mode")
				}
			}
		})
	}
}

func TestDarwinArtifactLeaseAndClose(t *testing.T) {
	c := darwinArtifactConfig(t)
	v := darwinArtifactVerify(t, c)
	if second, err := verifyHelper(context.Background(), c); second != nil || !errors.Is(err, ErrBusy) {
		if second != nil {
			_ = second.Close()
		}
		t.Fatalf("exclusive lease missing: %v", err)
	}
	if err := v.revalidate(nil); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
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
		t.Fatalf("helper left open: %v", err)
	}
	if _, err := w.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("work left open: %v", err)
	}
	if err := v.revalidate(context.Background()); !errors.Is(err, ErrArtifact) {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	darwinArtifactVerify(t, c)
}

func TestDarwinArtifactRevalidation(t *testing.T) {
	for _, name := range []string{"helper-replace", "work-replace", "content", "mtime", "work-mode", "ancestor-mode", "helper-symlink"} {
		t.Run(name, func(t *testing.T) {
			c := darwinArtifactConfig(t)
			v := darwinArtifactVerify(t, c)
			switch name {
			case "helper-replace", "helper-symlink":
				if err := os.Rename(c.HelperPath, c.HelperPath+"-old"); err != nil {
					t.Fatal(err)
				}
				if name == "helper-replace" {
					darwinArtifactWrite(t, &c, machoTestThin(artifactARM64, 0))
				} else if err := os.Symlink("helper-old", c.HelperPath); err != nil {
					t.Fatal(err)
				}
			case "work-replace":
				if err := os.Rename(c.WorkDir, c.WorkDir+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(c.WorkDir, 0700); err != nil {
					t.Fatal(err)
				}
			case "content":
				b := machoTestThin(artifactARM64, 0)
				b[255] = 1
				darwinArtifactWrite(t, &c, b)
			case "mtime":
				stamp := time.Unix(v.helperState.mtime.Sec-10, 0)
				if err := os.Chtimes(c.HelperPath, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			case "work-mode":
				if err := os.Chmod(c.WorkDir, 0755); err != nil {
					t.Fatal(err)
				}
			case "ancestor-mode":
				if err := os.Chmod(filepath.Dir(c.HelperPath), 0750); err != nil {
					t.Fatal(err)
				}
			}
			if err := v.revalidate(context.Background()); !errors.Is(err, ErrArtifact) {
				t.Fatalf("mutation missed: %v", err)
			}
		})
	}
}

func TestDarwinArtifactFullContainerDigestAndFailureLease(t *testing.T) {
	c := darwinArtifactConfig(t)
	arm, x86 := machoTestThin(artifactARM64, 2), machoTestThin(0x01000007, 3)
	b := machoTestFat(binary.BigEndian, true, arm, x86)
	darwinArtifactWrite(t, &c, b)
	v := darwinArtifactVerify(t, c)
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	good := c.Identity.HelperDigest
	// Change only the unselected slice's payload, preserving valid headers.
	b[len(b)-1] ^= 1
	if err := os.WriteFile(c.HelperPath, b, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if v, err := verifyHelper(context.Background(), c); v != nil || !errors.Is(err, ErrArtifact) {
			if v != nil {
				_ = v.Close()
			}
			t.Fatalf("whole-container drift missed: %v", err)
		}
	}
	darwinArtifactWrite(t, &c, b)
	if c.Identity.HelperDigest == good {
		t.Fatal("fixture digest did not change")
	}
	darwinArtifactVerify(t, c) // Failed hashes must have released their leases.
}

func TestDarwinArtifactIdentityAndSpecialTypes(t *testing.T) {
	s := artifactState{dev: 1, ino: 2, uid: uint32(os.Geteuid()), mode: unix.S_IFDIR | 0700, links: 2}
	for _, mutate := range []func(*artifactState){
		func(s *artifactState) { s.dev++ },
		func(s *artifactState) { s.ino++ },
		func(s *artifactState) { s.uid++ },
		func(s *artifactState) { s.gid++ },
		func(s *artifactState) { s.mode ^= 0010 },
		func(s *artifactState) { s.birthtime.Sec++ },
		func(s *artifactState) { s.flags ^= unix.UF_IMMUTABLE },
		func(s *artifactState) { s.gen++ },
	} {
		changed := s
		mutate(&changed)
		if artifactIdentity(s, changed) {
			t.Fatal("identity/security change ignored")
		}
	}
	changed := s
	changed.size, changed.links, changed.mtime.Sec, changed.ctime.Sec = 10, 3, 4, 5
	if !artifactIdentity(s, changed) {
		t.Fatal("ordinary directory churn changed identity")
	}
	s.mode, s.links, s.size = unix.S_IFREG|0700, 1, 256
	if !artifactExecutable(s) {
		t.Fatal("owned executable refused")
	}
	for _, kind := range []uint32{unix.S_IFIFO, unix.S_IFCHR, unix.S_IFBLK, unix.S_IFSOCK, unix.S_IFLNK, unix.S_IFDIR} {
		s.mode = kind | 0700
		if artifactExecutable(s) {
			t.Fatalf("special type accepted: %o", kind)
		}
	}
}
