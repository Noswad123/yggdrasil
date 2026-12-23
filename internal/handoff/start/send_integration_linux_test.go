//go:build linux && (amd64 || arm64)

package start_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/helper"
	"yggdrasil/internal/handoff/localpeer"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/start"
)

const sendFixtureConfig = "owned-send-fixture.json"

type sendClientFixture struct {
	Alias, Root, Helper, Family, Home, WorkDir string
	Inspection                                 helper.RootInspection
}

// Only the owned copy dispatches as SSH, before testing parses its flags. The
// internal package's existing worktree.RunProcessAnchor init remains untouched.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "owned-send-client" {
		os.Exit(runOwnedSendClient())
	}
	os.Exit(m.Run())
}

func runOwnedSendClient() int {
	file, err := os.Open(sendFixtureConfig)
	if err != nil {
		return 90
	}
	data, readErr := io.ReadAll(io.LimitReader(file, 8193))
	if err := errors.Join(readErr, file.Close()); err != nil || len(data) > 8192 {
		return 91
	}
	var f sendClientFixture
	if json.Unmarshal(data, &f) != nil {
		return 92
	}
	cwd, err := os.Getwd()
	if err != nil || cwd != f.WorkDir {
		return 93
	}
	wantEnv := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + f.Home, "TMPDIR=" + cwd}
	gotEnv := os.Environ()
	sort.Strings(wantEnv)
	sort.Strings(gotEnv)
	if !reflect.DeepEqual(gotEnv, wantEnv) {
		return 94
	}
	// A coverage-instrumented own executable must not emit missing-GOCOVERDIR
	// diagnostics. These bounded outputs stay inside the owned work directory.
	if err := os.Mkdir("fixture-coverage", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return 95
	}
	if os.Setenv("GOCOVERDIR", filepath.Join(cwd, "fixture-coverage")) != nil {
		return 95
	}
	args := os.Args[1:]
	if len(args) == 0 {
		return 96
	}
	command := args[len(args)-1]
	if strings.HasPrefix(command, "exec '"+f.Helper+"' 'receive'") {
		_ = os.WriteFile("receive-attempted", []byte("refused\n"), 0600)
		return 97
	}
	// Independent exact argv oracle, including the final alias and command. No
	// shell, actual SSH, remote helper, native destination, or network is used.
	want := []string{"-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "NoHostAuthenticationForLocalhost=no", "-o", "UpdateHostKeys=no", "-o", "VerifyHostKeyDNS=no",
		"-o", "ConnectionAttempts=1", "-o", "ConnectTimeout=10", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ControlPersist=no", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "SessionType=default",
		"-o", "ForkAfterAuthentication=no", "-o", "StdinNull=no"}
	switch f.Family {
	case "ipv4":
		want = append(want, "-4")
	case "ipv6":
		want = append(want, "-6")
	case "auto":
		want = append(want, "-o", "AddressFamily=any")
	default:
		return 98
	}
	want = append(want, f.Alias, command)
	if !reflect.DeepEqual(args, want) {
		return 99
	}
	kind := ""
	switch command {
	case "exec '" + f.Helper + "' 'capabilities'":
		kind = "capabilities"
	case "exec '" + f.Helper + "' 'inspect-root' '--root' '" + f.Root + "'":
		kind = "inspect-root"
	default:
		return 100
	}
	// A bounded empty read is not enough: require actual stdin EOF before any
	// response or control log entry, exercising the launcher's half-close.
	var one [1]byte
	if n, err := io.ReadFull(os.Stdin, one[:]); n != 0 || err != io.EOF {
		return 101
	}
	log, err := os.OpenFile("controls.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 102
	}
	st, err := log.Stat()
	if err != nil || st.Size() > 128 {
		_ = log.Close()
		return 103
	}
	_, writeErr := io.WriteString(log, kind+"\n")
	if errors.Join(writeErr, log.Close()) != nil {
		return 104
	}
	if kind == "capabilities" {
		return helper.Run(context.Background(), []string{"capabilities"}, nil, os.Stdout)
	}
	if f.Inspection.BackingQualified || f.Inspection.DestinationPolicyDigest != destination.PolicyDigest() ||
		f.Inspection.StagingPolicyDigest != destination.StagingPolicyDigest() {
		return 105
	}
	response := helper.ReceiveResponse{Contract: helper.ReceiveContract, Version: 1, Disposition: "root_inspected", Inspection: &f.Inspection}
	if json.NewEncoder(os.Stdout).Encode(response) != nil {
		return 106
	}
	return 0
}

func requireSendFixtureTMPDIR(t *testing.T) {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	physical, err := filepath.EvalSymlinks(tmp)
	if tmp == "" || !filepath.IsAbs(tmp) || err != nil || physical != filepath.Clean(tmp) {
		t.Skip("parent must supply a physical, absolute, disk-backed TMPDIR")
	}
	for _, blocked := range []string{"/tmp", "/dev/shm"} {
		if physical == blocked || strings.HasPrefix(physical, blocked+"/") {
			t.Skip("TMPDIR must be outside /tmp and /dev/shm")
		}
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(physical, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC || fs.Flags&unix.ST_NOEXEC != 0 {
		t.Skip("TMPDIR must be disk-backed and executable")
	}
	if fs.Bavail*uint64(fs.Bsize) < 256<<20 {
		t.Skip("TMPDIR needs 256 MiB free for the bounded own-executable copy")
	}
	for dir := physical; ; dir = filepath.Dir(dir) {
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&07022 != 0 || st.Uid != 0 && st.Uid != uint32(os.Geteuid()) {
			t.Skip("TMPDIR requires safe physical ancestors; fixture will not repair permissions")
		}
		if dir == "/" {
			break
		}
	}
}

func copyOwnedSendClient(t *testing.T, path string) string {
	t.Helper()
	name, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Close(); err != nil {
			t.Error(err)
		}
	}()
	st, err := src.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Mode().IsRegular() || st.Size() < 64 || st.Size() > localpeer.MaxArtifactBytes {
		t.Skip("own test executable is not a regular ELF within the 128 MiB launcher bound")
	}
	var header [20]byte
	if _, err := src.ReadAt(header[:], 0); err != nil {
		t.Fatal(err)
	}
	machine := uint16(62) // ELF EM_X86_64
	if runtime.GOARCH == "arm64" {
		machine = 183 // ELF EM_AARCH64
	}
	if !bytes.Equal(header[:7], []byte{'\x7f', 'E', 'L', 'F', 2, 1, 1}) || binary.LittleEndian.Uint16(header[18:20]) != machine {
		t.Skip("own test executable must be a native 64-bit little-endian ELF")
	}
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(src, localpeer.MaxArtifactBytes+1))
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		t.Fatal(err)
	}
	if n != st.Size() || n > localpeer.MaxArtifactBytes {
		t.Fatal("own executable changed or exceeded the copy bound")
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// This is synthetic cross-package boundary coverage, NOT native execution
// qualification. Only storage proof is faked by the existing local fixture.
func TestRealLocalReadyPublicSendBoundary(t *testing.T) {
	requireSendFixtureTMPDIR(t)
	p, ready := start.LocalReadyFixtureForSendTest(t)
	base := t.TempDir() // Separate from ALL producer roots, with cleanup registered before copying.
	c := send.Config{Contract: send.ConfigContract, Version: 1, Machine: p.Remote.SSHHost,
		SSHPath: filepath.Join(base, "owned-send-client"), RemoteHelperPath: "/synthetic/helper",
		RemoteHelperDigest: strings.Repeat("b", 64), WorkDir: filepath.Join(base, "work"), HomeDir: base,
		AuthSocket: "", JournalRoot: filepath.Join(base, "journal")}
	if err := os.Mkdir(c.WorkDir, 0700); err != nil {
		t.Fatal(err)
	}
	c.SSHDigest = copyOwnedSendClient(t, c.SSHPath)
	f := sendClientFixture{Alias: p.Remote.SSHHost, Root: p.Remote.Root, Helper: c.RemoteHelperPath,
		Family: p.Remote.AddressFamily, Home: c.HomeDir, WorkDir: c.WorkDir,
		Inspection: helper.RootInspection{Identity: "0:1:2", DestinationPolicyDigest: destination.PolicyDigest(),
			StagingPolicyDigest: destination.StagingPolicyDigest(), BackingQualified: false}}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.WorkDir, sendFixtureConfig), data, 0600); err != nil {
		t.Fatal(err)
	}
	in := send.Inputs{Profile: p, OperationID: ready.OperationID, AttemptID: "44444444-4444-4444-8444-444444444444", LocalReady: ready, Transport: c}
	if err := c.Validate(p); err != nil {
		t.Fatal("transport must be disjoint from the entire producer profile", err)
	}
	// No Git or source captures occur after Start. Removing the discovery path
	// also proves send consumes retained evidence rather than rediscovering Git.
	retiredSource := p.SourceDir + "-unavailable"
	if err := os.Rename(p.SourceDir, retiredSource); err != nil {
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
	states := map[string]unix.Stat_t{}
	for i, path := range p.Policy.Paths {
		for _, name := range []string{filepath.Join(retiredSource, path), filepath.Join(ready.WorktreePath, path),
			filepath.Join(ready.PayloadReceipt.Directory, "files", fmt.Sprintf("%06d.bin", i))} {
			var st unix.Stat_t
			if err := unix.Lstat(name, &st); err != nil {
				t.Fatal(err)
			}
			states[name] = st
			if _, err := unix.InotifyAddWatch(fd, name, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertNoByteAccess := func(stage string) {
		t.Helper()
		var events [4096]byte
		if n, err := unix.Read(fd, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
			t.Fatalf("%s opened/read/changed source, worktree, or blob bytes: n=%d err=%v", stage, n, err)
		}
		for name, before := range states {
			var after unix.Stat_t
			if err := unix.Lstat(name, &after); err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("%s did not preserve owned source/worktree/blob metadata: %v", stage, err)
			}
		}
	}
	assertAbsent := func(name string) {
		t.Helper()
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected effect at %s: %v", filepath.Base(name), err)
		}
	}
	assertNoEffects := func() {
		t.Helper()
		assertAbsent(c.JournalRoot)
		assertAbsent(filepath.Join(c.WorkDir, "receive-attempted"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	preview, err := send.Preview(in)
	if err != nil || preview.Disposition != "offline_preview" || preview.ExecutionQualification != "blocked_native_qualification" {
		t.Fatal("offline preview", err)
	}
	assertAbsent(filepath.Join(c.WorkDir, "controls.log"))
	assertAbsent(filepath.Join(c.WorkDir, "fixture-coverage"))
	assertNoEffects()
	assertNoByteAccess("Preview")
	inspection, err := start.OpenLocalReady(ctx, p, ready.OperationID, ready, true)
	if err != nil {
		t.Fatal("real OpenLocalReady over producer records", err)
	}
	expected, sourceRef := inspection.Expected, inspection.Retained.Ref()
	if err := inspection.Retained.Close(); err != nil {
		t.Fatal("close explicitly inspected retained metadata", err)
	}
	assertNoByteAccess("OpenLocalReady")
	review, err := send.Probe(ctx, in, preview.Digest, true)
	if err != nil {
		t.Fatal("public Probe over real local-ready evidence and sshpeer", err)
	}
	if err := send.ValidateReview(review); err != nil || !reflect.DeepEqual(review.Preview, preview) ||
		review.Plan.Root.Identity != f.Inspection.Identity || review.Plan.Source != sourceRef ||
		review.Plan.WorkspaceID != expected.WorkspaceID || review.Plan.Incarnation != expected.Incarnation ||
		review.Plan.ManifestDigest != ready.PayloadReceipt.ManifestDigest || review.Plan.ExecutionQualification != "blocked_native_qualification" ||
		review.Plan.Inspection.BackingQualified || review.Plan.Capabilities.ReceiveQualification != "synthetic_only_native_pending" {
		t.Fatal("review lost producer/remote/qualification bindings", err)
	}
	wantLog := "inspect-root\ncapabilities\ninspect-root\n"
	assertControls := func() {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(c.WorkDir, "controls.log"))
		if err != nil || string(data) != wantLog {
			t.Fatalf("expected exactly three metadata controls: %q err=%v", data, err)
		}
	}
	assertControls()
	assertNoEffects()
	assertNoByteAccess("Probe")
	// Preserve the complete successful eight-field CLI envelope, not just the
	// nested coordinator plan or its digest. No nullable field is omitted.
	outerReview := map[string]any{"contract": "ygg.handoff.send-cli.v1", "version": 1, "disposition": "review_only",
		"warning": "synthetic review only; native qualification remains blocked", "preview": nil, "review": review, "result": nil, "error": nil}
	saved, err := json.Marshal(outerReview)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := send.DecodeReview(bytes.NewReader(saved))
	if err != nil || !reflect.DeepEqual(decoded, review) {
		t.Fatal("complete saved send CLI review did not round-trip", err)
	}
	result, err := send.Execute(ctx, in, decoded, decoded.Digest, true, true)
	if !errors.Is(err, coordinator.ErrQualification) || result.Contract != coordinator.ResultContract ||
		result.Disposition != "qualification_blocked" || result.Receipt != nil || result.OperationID != in.OperationID || result.AttemptID != in.AttemptID {
		t.Fatalf("public fixed qualification gate: result=%+v err=%v", result, err)
	}
	if result.Receive != "not_attempted" || result.Sender != "not_attempted" || result.Reply != "not_attempted" || result.HalfClose != "not_attempted" {
		t.Fatal("qualification-blocked result claimed transfer effects", result)
	}
	assertControls()
	assertNoEffects()
	assertNoByteAccess("Execute")
	assertAbsent(p.SourceDir)
	if err := ctx.Err(); err != nil {
		t.Fatal("public send round-trip exceeded caller budget", err)
	}
}
