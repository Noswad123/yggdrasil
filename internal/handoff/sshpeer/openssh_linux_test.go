//go:build linux && (amd64 || arm64)

package sshpeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/peer"
)

const offlineOutputLimit = 64 << 10

// Reject unsuitable test storage rather than relaxing the launcher's physical
// ancestor policy or creating fixtures outside testing's cleanup ownership.
func offlineTempDir(t *testing.T) string {
	t.Helper()
	var fs unix.Statfs_t
	if err := unix.Statfs(os.TempDir(), &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		t.Skip("requires disk-backed TMPDIR")
	}
	if fs.Bavail*uint64(fs.Bsize) < 1<<20 {
		t.Skip("requires 1 MiB free fixture space")
	}
	for dir := filepath.Clean(os.TempDir()); ; dir = filepath.Dir(dir) {
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&07022 != 0 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
			t.Skip("requires safe physical TMPDIR ancestors")
		}
		if dir == "/" {
			break
		}
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

type offlineBoundedOutput struct {
	buffer bytes.Buffer
	limit  int
}

func (b *offlineBoundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		return 0, errors.New("offline command output exceeded bound")
	}
	return b.buffer.Write(p)
}

func TestPOSIXShellQuotingRoundTrip(t *testing.T) {
	for _, name := range []string{"/bin/sh", "/bin/printf"} {
		st, err := os.Stat(name)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
			t.Skipf("requires explicit system tool %s", name)
		}
	}
	root := offlineTempDir(t)
	marker := filepath.Join(root, "must-not-exist")
	args := []string{
		"apostrophe's", "spaces and tabs\there", "", "caf\u00e9 \u96ea",
		"$( : > " + marker + " )", "`: > " + marker + "`",
		"'; : > " + marker + "; #", "; : > " + marker + ";",
		"* ? [abc]", "double\"quote", "back\\slash", "-n",
	}
	encoded, err := command("/bin/printf", append([]string{`%s\0`}, args...))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Only synthetic text is evaluated, with an explicit printf executable and
	// constant format. No helper, operator source, or SSH executable is involved.
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", encoded)
	cmd.Dir = root
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/bin:/bin", "TMPDIR=" + root}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
		if errors.Is(err, unix.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	stdout := &offlineBoundedOutput{limit: offlineOutputLimit}
	stderr := &offlineBoundedOutput{limit: localpeer.MaxDiagnosticsBytes}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Run joins the child and both output-copy workers before TempDir cleanup.
	runErr := cmd.Run()
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("quoted token created a side effect (or marker inspection failed): %v", err)
	}
	if runErr != nil {
		t.Fatalf("shell roundtrip: %v; stderr=%q", runErr, stderr.buffer.String())
	}
	want := []byte(strings.Join(args, "\x00") + "\x00")
	if !bytes.Equal(stdout.buffer.Bytes(), want) {
		t.Fatalf("argv roundtrip: got %q, want %q", stdout.buffer.Bytes(), want)
	}
	if stderr.buffer.Len() != 0 {
		t.Fatalf("unexpected shell diagnostics: %q", stderr.buffer.String())
	}
}

// Configuration-only coverage, not qualification of native SSH connections,
// ProxyJump execution, loopback host trust, or remote helper execution.
func TestInstalledOpenSSHConfigurationOnly(t *testing.T) {
	sshPath, err := filepath.EvalSymlinks("/usr/bin/ssh")
	if err != nil {
		t.Skip("installed /usr/bin/ssh unavailable")
	}
	st, err := os.Lstat(sshPath)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
		t.Skip("resolved /usr/bin/ssh is not a regular executable")
	}
	// Bound provenance inspection of the main executable only. LaunchPinned
	// independently verifies the digest, ELF, physical ancestry, and work lease.
	if st.Size() < 64 || st.Size() > localpeer.MaxArtifactBytes {
		t.Skip("installed SSH executable is outside the artifact size bound")
	}
	f, err := os.Open(sshPath)
	if err != nil {
		t.Fatal(err)
	}
	image, readErr := io.ReadAll(io.LimitReader(f, localpeer.MaxArtifactBytes+1))
	if err := errors.Join(readErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	if len(image) > localpeer.MaxArtifactBytes || int64(len(image)) != st.Size() {
		t.Fatal("SSH executable changed size during provenance inspection")
	}
	// Do not execute an alternative SSH implementation to discover its identity.
	if !bytes.HasPrefix(image, []byte("\x7fELF")) || !bytes.Contains(image, []byte("OpenSSH_")) {
		t.Skip("installed executable does not identify as OpenSSH ELF")
	}
	sum := sha256.Sum256(image)
	image = nil
	root := offlineTempDir(t)
	configPath := filepath.Join(root, "ssh-config")
	// No Include, Match, ProxyCommand, or LocalCommand. RemoteCommand is inert
	// fixture text, both overridden by argv and never executed under -G.
	fixture := `Host *
    HostName offline-target.invalid
    CanonicalizeHostname no
    BatchMode no
    StrictHostKeyChecking no
    NoHostAuthenticationForLocalhost yes
    UpdateHostKeys yes
    VerifyHostKeyDNS yes
    ConnectionAttempts 7
    ConnectTimeout 99
    ControlMaster auto
    ControlPath unused-control
    ControlPersist 60
    ClearAllForwardings no
    ForwardAgent yes
    ForwardX11 yes
    LocalForward 12345 offline-forward.invalid:12346
    RemoteForward 12347 offline-forward.invalid:12348
    DynamicForward 12349
    PermitLocalCommand yes
    RemoteCommand echo should-not-run
    RequestTTY yes
    SessionType none
    ForkAfterAuthentication yes
    StdinNull yes
    AddressFamily inet6
    ProxyJump offline-jump.invalid
`
	if err := os.WriteFile(configPath, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"auto", "ipv4", "ipv6"} {
		t.Run(family, func(t *testing.T) {
			work := filepath.Join(root, family)
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			p := testPeer()
			p.remote.SSHHost = "offline-profile.invalid"
			p.remote.AddressFamily = family
			argv, err := p.argv([]string{"capabilities"})
			if err != nil {
				t.Fatal(err)
			}
			// -G exits after configuration printing; -F suppresses both user and
			// system config. Canonicalization is disabled, so no DNS is needed.
			argv = append([]string{"-G", "-F", configPath, "-o", "CanonicalizeHostname=no"}, argv...)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s, launchErr := localpeer.LaunchPinned(ctx, localpeer.Config{
				Identity:   peer.Identity{ID: "offline-openssh", HelperDigest: hex.EncodeToString(sum[:])},
				HelperPath: sshPath, WorkDir: work,
			}, localpeer.Invocation{Args: argv, Env: []string{
				"LANG=C", "LC_ALL=C", "PATH=/usr/bin:/bin", "HOME=" + root, "TMPDIR=" + work,
			}, Budget: 5 * time.Second})
			if s != nil {
				defer func() { _ = s.Abort(context.Background()) }()
			}
			if launchErr != nil {
				t.Fatal(launchErr)
			}
			if err := s.Input().Close(); err != nil {
				t.Fatal(err)
			}
			// A successful bounded ReadAll must have observed real pipe EOF,
			// not merely LimitReader's synthetic EOF at the overflow sentinel.
			output, readErr := io.ReadAll(io.LimitReader(s.Output(), offlineOutputLimit+1))
			if readErr != nil || len(output) > offlineOutputLimit {
				t.Fatalf("configuration output: bytes=%d err=%v", len(output), readErr)
			}
			if err := s.Output().Close(); err != nil {
				t.Fatal(err)
			}
			exit, waitErr := s.Wait(ctx)
			if waitErr != nil || !exit.Known || exit.Code != 0 {
				t.Fatalf("configuration-only exit=%+v err=%v", exit, waitErr)
			}
			fields := make(map[string][]string)
			for _, line := range strings.Split(string(output), "\n") {
				key, value, ok := strings.Cut(line, " ")
				if ok {
					fields[key] = append(fields[key], strings.TrimSpace(value))
				}
			}
			wantFamily := map[string]string{"auto": "any", "ipv4": "inet", "ipv6": "inet6"}[family]
			for key, want := range map[string]string{
				"host": p.remote.SSHHost, "hostname": "offline-target.invalid",
				"canonicalizehostname": "false", "addressfamily": wantFamily,
				"batchmode": "yes", "stricthostkeychecking": "true",
				"nohostauthenticationforlocalhost": "no", "updatehostkeys": "false",
				"verifyhostkeydns": "false", "connectionattempts": "1", "connecttimeout": "10",
				"controlmaster": "false", "controlpersist": "no", "clearallforwardings": "yes",
				"forwardagent": "no", "forwardx11": "no", "permitlocalcommand": "no",
				"requesttty": "false", "sessiontype": "default",
				"forkafterauthentication": "no", "stdinnull": "no",
				"proxyjump": "offline-jump.invalid",
			} {
				if got := fields[key]; len(got) != 1 || got[0] != want {
					t.Errorf("%s=%q, want single value %q", key, got, want)
				}
			}
			// Disabled string options may be omitted or retain the none sentinel.
			for _, key := range []string{"controlpath", "remotecommand"} {
				if got := fields[key]; len(got) != 0 && (len(got) != 1 || got[0] != "none") {
					t.Errorf("disabled %s still configured: %q", key, got)
				}
			}
			for _, key := range []string{"localforward", "remoteforward", "dynamicforward"} {
				if got := fields[key]; len(got) != 0 {
					t.Errorf("disabled %s still present: %q", key, got)
				}
			}
		})
	}
}
