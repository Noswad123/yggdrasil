//go:build linux && (amd64 || arm64)

package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"yggdrasil/internal/handoff"
	"yggdrasil/internal/handoff/collecthelper"
	"yggdrasil/internal/handoff/coordinator"
	"yggdrasil/internal/handoff/destination"
	"yggdrasil/internal/handoff/localpeer"
	rc "yggdrasil/internal/handoff/remotecollect"
	"yggdrasil/internal/handoff/send"
	"yggdrasil/internal/handoff/transfer"
)

const (
	remoteIntegrationSSH    = "collect-integration-owned-ssh"
	remoteIntegrationMode   = "owned-collect-integration.json"
	remoteIntegrationHelper = "/owned/embedded-collect-helper"
)

// Only the digest-pinned own copy dispatches before testing parses SSH flags.
// git_fixture_test.go's process-anchor init remains separate and unchanged.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == remoteIntegrationSSH {
		os.Exit(runRemoteIntegrationSSH())
	}
	os.Exit(m.Run())
}

// Owned cwd data, not product configuration, an environment bypass, or a shell.
type remoteIntegrationConfig struct {
	Alias       string `json:"alias"`
	Root        string `json:"root"`
	Home        string `json:"home"`
	WorkDir     string `json:"work_dir"`
	CaptureExit int    `json:"capture_exit"`
}

type remoteIntegrationCall struct {
	Command string `json:"command"`
	PID     int    `json:"pid"`
}

type remoteIntegrationComplete struct {
	IntentDigest string `json:"intent_digest"`
	WireBytes    int64  `json:"wire_bytes"`
	Exit         int    `json:"exit"`
}

type remoteIntegrationOutput struct {
	out io.Writer
	n   int64
}

func (w *remoteIntegrationOutput) Write(b []byte) (int, error) {
	n, err := w.out.Write(b)
	w.n += int64(n)
	return n, err
}

func runRemoteIntegrationSSH() int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f, err := os.Open(remoteIntegrationMode)
	if err != nil {
		return 80
	}
	b, re := io.ReadAll(io.LimitReader(f, 8193))
	var cfg remoteIntegrationConfig
	if errors.Join(re, f.Close()) != nil || len(b) > 8192 || json.Unmarshal(b, &cfg) != nil || (cfg.CaptureExit != 0 && cfg.CaptureExit != 7) {
		return 81
	}
	cwd, err := os.Getwd()
	if err != nil || cwd != cfg.WorkDir {
		return 82
	}
	wantEnv := []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + cfg.Home, "TMPDIR=" + cwd}
	gotEnv := os.Environ()
	sort.Strings(wantEnv)
	sort.Strings(gotEnv)
	if !reflect.DeepEqual(gotEnv, wantEnv) {
		return 83
	}
	// Independent oracle for the complete fixed vector, not shell tokenization.
	want := []string{"-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "NoHostAuthenticationForLocalhost=no", "-o", "UpdateHostKeys=no", "-o", "VerifyHostKeyDNS=no",
		"-o", "ConnectionAttempts=1", "-o", "ConnectTimeout=10", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ControlPersist=no", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "SessionType=default",
		"-o", "ForkAfterAuthentication=no", "-o", "StdinNull=no", "-o", "AddressFamily=any"}
	args := os.Args[1:]
	if len(args) != len(want)+2 {
		return 84
	}
	command := args[len(args)-1]
	want = append(want, cfg.Alias, command)
	if !reflect.DeepEqual(args, want) {
		return 85
	}
	// The helper requires actual stdin EOF. A bounded read cannot turn an
	// oversized upload into a successful prefix; both decoders check it again.
	input, err := io.ReadAll(io.LimitReader(os.Stdin, rc.MaxIntentBytes+1))
	if err != nil || len(input) > rc.MaxIntentBytes {
		return 86
	}
	var helperArgs []string
	var digest string
	switch command {
	case "exec '" + remoteIntegrationHelper + "' 'capabilities'":
		if len(input) != 0 {
			return 87
		}
		helperArgs = []string{"capabilities"}
	case "exec '" + remoteIntegrationHelper + "' 'review'":
		intent, err := rc.DecodeIntent(bytes.NewReader(input))
		if err != nil || intent.RootPath != cfg.Root {
			return 88
		}
		helperArgs = []string{"review"}
	default:
		intent, err := rc.DecodeIntent(bytes.NewReader(input))
		if err != nil || intent.RootPath != cfg.Root {
			return 89
		}
		digest, err = intent.Digest()
		if err != nil || command != "exec '"+remoteIntegrationHelper+"' 'capture' '--confirm-intent' '"+digest+"' '--acknowledge-workspace' '--quiescent'" {
			return 90
		}
		helperArgs = []string{"capture", "--confirm-intent", digest, "--acknowledge-workspace", "--quiescent"}
	}
	// Keep coverage outputs local when the parent supplied an instrumented copy.
	if err := os.Mkdir("fixture-coverage", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return 91
	}
	if os.Setenv("GOCOVERDIR", filepath.Join(cwd, "fixture-coverage")) != nil {
		return 92
	}
	log, err := os.OpenFile("calls.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 93
	}
	st, err := log.Stat()
	if err != nil || st.Size() > 4096-256 {
		_ = log.Close()
		return 94
	}
	writeErr := json.NewEncoder(log).Encode(remoteIntegrationCall{Command: helperArgs[0], PID: os.Getpid()})
	if errors.Join(writeErr, log.Close()) != nil {
		return 95
	}
	// No canned response or wire bytes: Run invokes the real Produce, published
	// reader, held capture, and wire encoder in this owned native worker process.
	out := &remoteIntegrationOutput{out: os.Stdout}
	code := collecthelper.Run(ctx, helperArgs, bytes.NewReader(input), out, os.Stderr)
	if code != 0 || helperArgs[0] != "capture" {
		return code
	}
	if ctx.Err() != nil || out.n <= 64<<10 {
		return 96
	}
	complete, err := json.Marshal(remoteIntegrationComplete{IntentDigest: digest, WireBytes: out.n, Exit: cfg.CaptureExit})
	if err != nil || os.WriteFile("capture-complete.json", complete, 0600) != nil {
		return 97
	}
	// In the negative case the entire valid capture has already been emitted.
	return cfg.CaptureExit
}

// This mirrors destination.stageIntent's exact eight-field typed schema. It
// fabricates no Stage/native admission claim: Stage-to-reader coverage lives in
// destination's tests. The actual published reader validates these records here.
type remoteIntegrationStageIntent struct {
	Contract                string `json:"contract"`
	OperationID             string `json:"operation_id"`
	WorkspaceID             string `json:"workspace_id"`
	Incarnation             string `json:"incarnation"`
	ManifestDigest          string `json:"manifest_digest"`
	PolicyDigest            string `json:"policy_digest"`
	DestinationPolicyDigest string `json:"destination_policy_digest"`
	StagingPolicyDigest     string `json:"staging_policy_digest"`
}

func remoteIntegrationRequireDisk(t *testing.T) {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	physical, err := filepath.EvalSymlinks(tmp)
	if tmp == "" || err != nil || !filepath.IsAbs(tmp) || physical != filepath.Clean(tmp) {
		t.Skip("parent must supply physical disk-backed TMPDIR and cleanup")
	}
	for _, blocked := range []string{"/tmp", "/dev/shm"} {
		if physical == blocked || strings.HasPrefix(physical, blocked+"/") {
			t.Skip("owned executable fixtures must not use /tmp or /dev/shm")
		}
	}
	var st unix.Statfs_t
	if err := unix.Statfs(physical, &st); err != nil {
		t.Fatal(err)
	}
	if st.Type == unix.TMPFS_MAGIC || st.Type == unix.RAMFS_MAGIC || st.Flags&unix.ST_NOEXEC != 0 || st.Bavail*uint64(st.Bsize) < 256<<20 {
		t.Skip("disk-backed executable TMPDIR with 256 MiB free required")
	}
	for dir := physical; ; dir = filepath.Dir(dir) {
		var s unix.Stat_t
		if err := unix.Lstat(dir, &s); err != nil {
			t.Fatal(err)
		}
		if s.Mode&unix.S_IFMT != unix.S_IFDIR || s.Mode&07022 != 0 || (s.Uid != 0 && s.Uid != uint32(os.Geteuid())) {
			t.Skip("fixture requires safe physical ancestors; permissions are not repaired")
		}
		if dir == "/" {
			break
		}
	}
}

func remoteIntegrationCopySSH(t *testing.T, name string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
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
		t.Fatal("own executable must fit the pinned launcher's regular artifact bound")
	}
	dst, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, localpeer.MaxArtifactBytes+1))
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		t.Fatal(err)
	}
	if n != st.Size() || n > localpeer.MaxArtifactBytes {
		t.Fatal("own executable changed during bounded copy")
	}
	return hex.EncodeToString(h.Sum(nil))
}

func remoteIntegrationRead(t *testing.T, name string, limit int64) []byte {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	b, re := io.ReadAll(io.LimitReader(f, limit+1))
	if err := errors.Join(re, f.Close()); err != nil || int64(len(b)) > limit {
		t.Fatalf("bounded fixture read %s: %v", name, err)
	}
	return b
}

func remoteIntegrationCalls(t *testing.T, work string) []remoteIntegrationCall {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(remoteIntegrationRead(t, filepath.Join(work, "calls.log"), 4096)))
	var calls []remoteIntegrationCall
	for {
		var call remoteIntegrationCall
		err := d.Decode(&call)
		if err == io.EOF {
			return calls
		}
		if err != nil || call.PID <= 0 || len(calls) >= 5 {
			t.Fatalf("unexpected helper call log: %+v %v", call, err)
		}
		calls = append(calls, call)
	}
}

func remoteIntegrationReaped(t *testing.T, calls []remoteIntegrationCall) {
	t.Helper()
	for _, call := range calls {
		var info unix.Siginfo
		if err := unix.Waitid(unix.P_PID, call.PID, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil); !errors.Is(err, unix.ECHILD) {
			t.Errorf("%s process %d was not reaped by its owner: %v", call.Command, call.PID, err)
			if err == nil {
				// Only a still-owned child can reach this cleanup. Stop and reap it
				// before framework teardown, without signaling a reused nonchild PID.
				_ = unix.Kill(call.PID, unix.SIGKILL)
				for {
					_, err := unix.Wait4(call.PID, nil, 0, nil)
					if !errors.Is(err, unix.EINTR) {
						break
					}
				}
			}
		}
	}
}

type remoteIntegrationFile struct {
	Mode     os.FileMode
	Identity string
	Digest   string
	Device   uint64
	Inode    uint64
	Mtime    unix.Timespec
	Ctime    unix.Timespec
}

// Ignore read-induced atime, but compare contents, complete tree membership,
// authority and inode/mtime/ctime metadata, including the synthetic index files.
func remoteIntegrationSnapshot(t *testing.T, roots []string) map[string]remoteIntegrationFile {
	t.Helper()
	result := map[string]remoteIntegrationFile{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			st, err := entry.Info()
			if err != nil {
				return err
			}
			var native unix.Stat_t
			if err := unix.Lstat(name, &native); err != nil {
				return err
			}
			v := remoteIntegrationFile{Mode: st.Mode(), Device: uint64(native.Dev), Inode: native.Ino, Mtime: native.Mtim, Ctime: native.Ctim}
			if st.Mode().IsRegular() {
				v.Identity = collectStatIdentity(st)
				f, err := os.Open(name)
				if err != nil {
					return err
				}
				h := sha256.New()
				_, re := io.Copy(h, f)
				if err := errors.Join(re, f.Close()); err != nil {
					return err
				}
				v.Digest = hex.EncodeToString(h.Sum(nil))
			} else if !st.IsDir() {
				return fmt.Errorf("unexpected special fixture object: %s", name)
			}
			result[name] = v
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}

// The baseline and local-ready/checkout assertions are synthetic collectFixture
// evidence with an actual payload.Retained. This is NOT real Start, public Send,
// actual Stage, native storage qualification, a real SSH server, or source apply.
func TestRemoteRealClientHelperProducerComposition(t *testing.T) {
	for _, scenario := range []string{"clean", "conflict", "producer-exit7"} {
		t.Run(scenario, func(t *testing.T) {
			remoteIntegrationRequireDisk(t)
			local, base, localDeps, _ := collectFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(cancel)
			root := filepath.Dir(local.RecoveryRoot)
			published := filepath.Join(root, "published")
			namespace := filepath.Join(published, "workspace-"+base.WorkspaceID)
			source := filepath.Join(namespace, "source")
			for _, dir := range []string{published, namespace, source} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range base.Files {
				body := map[string]string{"a.txt": "old", "d.txt": "gone", "mode.txt": "run"}[f.Path]
				if f != collectTestFile(f.Path, body, handoff.Regular) {
					t.Fatal("toy baseline content/metadata diverged")
				}
				collectWrite(t, filepath.Join(source, f.Path), []byte(body))
			}
			local.Profile.Remote.Root = published
			local.Profile.Remote.AddressFamily = "auto"
			local.Policy.Paths = []string{"a.txt", "d.txt", "large.txt", "mode.txt"}
			ready, err := localDeps.openReady(ctx, local.Profile, local.OperationID, local.LocalReady, true)
			if err != nil {
				t.Fatal(err)
			}
			ref := ready.Retained.Ref()
			if err := ready.Retained.Close(); err != nil {
				t.Fatal(err)
			}
			in := remoteTestInputs(t, local, base, ref)
			bd, err := base.Digest()
			if err != nil || bd != in.WorkspaceReceipt.ManifestDigest || destination.ValidateWorkspaceReceipt(base, in.WorkspaceReceipt) != nil {
				t.Fatalf("receipt does not bind actual retained baseline: %v", err)
			}
			stageIntent := remoteIntegrationStageIntent{Contract: "ygg.handoff.destination-intent.v1", OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, ManifestDigest: bd, PolicyDigest: base.PolicyDigest, DestinationPolicyDigest: destination.PolicyDigest(), StagingPolicyDigest: destination.StagingPolicyDigest()}
			verified := struct {
				Contract     string            `json:"contract"`
				Disposition  string            `json:"disposition"`
				Verification transfer.Verified `json:"verification"`
			}{"ygg.handoff.tree-verified.v1", "tree_verified", transfer.Verified{Contract: transfer.VerificationContract, Version: transfer.Version, Disposition: "stream_verified", OperationID: base.OperationID, WorkspaceID: base.WorkspaceID, Incarnation: base.Incarnation, PolicyDigest: base.PolicyDigest, ManifestDigest: bd, Files: in.WorkspaceReceipt.Files, Bytes: in.WorkspaceReceipt.Bytes}}
			for name, record := range map[string]any{"intent.json": stageIntent, "manifest.json": base, "verified.json": verified, "ready.json": in.WorkspaceReceipt} {
				collectWrite(t, filepath.Join(namespace, name), remoteJSON(t, record))
			}
			inspection, err := destination.InspectRoot(ctx, published)
			if err != nil {
				t.Fatal(err)
			}
			actualRoot := inspection.Ref()
			if err := inspection.Close(); err != nil {
				t.Fatal(err)
			}
			// Bind the real sampled root throughout the historical synthetic send
			// review, rather than bypassing any PreviewRemote/ValidateReview check.
			in.SendReview.Plan.Root = actualRoot
			in.SendReview.Plan.Inspection.Identity = actualRoot.Identity
			in.SendReview.Plan.Digest, err = coordinator.PlanDigest(in.SendReview.Plan)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(remoteJSON(t, in.SendReview), &fields); err != nil {
				t.Fatal(err)
			}
			delete(fields, "digest")
			in.SendReview.Digest = collectDigest(fields)
			if err := send.ValidateReview(in.SendReview); err != nil {
				t.Fatal(err)
			}
			large := strings.Repeat("L", 96<<10)
			collectWrite(t, filepath.Join(source, "a.txt"), []byte("new"))
			if err := os.Remove(filepath.Join(source, "d.txt")); err != nil {
				t.Fatal(err)
			}
			collectWrite(t, filepath.Join(source, "large.txt"), []byte(large))
			// Index/HEAD are sentinels, not a Git repository or a lifecycle proof.
			for _, dir := range []string{source, in.Profile.SourceDir, in.LocalReady.WorktreePath} {
				if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
					t.Fatal(err)
				}
				collectWrite(t, filepath.Join(dir, ".git", "index"), []byte("owned synthetic index; unchanged"))
				collectWrite(t, filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/owned-fixture\n"))
				collectWrite(t, filepath.Join(dir, "unrelated.txt"), []byte("owned unrelated bytes"))
			}
			if scenario == "conflict" {
				collectWrite(t, filepath.Join(in.LocalReady.WorktreePath, "a.txt"), []byte("local dirty bytes"))
			}
			work := in.Transport.WorkDir
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			in.Transport.SSHPath = filepath.Join(root, remoteIntegrationSSH)
			in.Transport.SSHDigest = remoteIntegrationCopySSH(t, in.Transport.SSHPath)
			in.Transport.RemoteCollectHelperPath = remoteIntegrationHelper
			// Configured provenance of the embedded helper, not remote attestation.
			in.Transport.RemoteCollectHelperDigest = in.Transport.SSHDigest
			cfg := remoteIntegrationConfig{Alias: in.Transport.Machine, Root: published, Home: in.Transport.HomeDir, WorkDir: work}
			if scenario == "producer-exit7" {
				cfg.CaptureExit = 7
			}
			collectWrite(t, filepath.Join(work, remoteIntegrationMode), remoteJSON(t, cfg))
			// These two seams fake local historical acknowledgment and storage/
			// checkout lineage only. Peer factory, preflight, Retain and observation
			// remain the defaults: real NewCollect -> pinned launch -> Run -> Produce.
			d := defaultRemoteDeps()
			d.local = localDeps
			// A last-resort assertion/cleanup is registered after fixture teardown
			// registration, so every logged owned worker is reaped before TempDir.
			t.Cleanup(func() {
				cancel()
				if _, err := os.Lstat(filepath.Join(work, "calls.log")); err == nil {
					remoteIntegrationReaped(t, remoteIntegrationCalls(t, work))
				}
			})
			protected := append(collectRoots(in.Profile), in.LocalReady.WorktreePath, published)
			before := remoteIntegrationSnapshot(t, protected)
			preview, err := PreviewRemote(in)
			if err != nil {
				t.Fatal(err)
			}
			review, err := reviewRemote(ctx, in, preview.Digest, true, true, d)
			if err != nil {
				t.Fatal(err)
			}
			if review.Intent.RootPath != actualRoot.Path || review.Intent.RootIdentity != actualRoot.Identity || review.Peer.HelperDigest != in.Transport.RemoteCollectHelperDigest {
				t.Fatal("real client/helper review lost root or provenance bindings")
			}
			calls := remoteIntegrationCalls(t, work)
			if len(calls) != 2 || calls[0].Command != "capabilities" || calls[1].Command != "review" {
				t.Fatalf("review unexpectedly captured or retried: %+v", calls)
			}
			remoteIntegrationReaped(t, calls)
			result, recoverErr := recoverRemote(ctx, in, review, review.Digest, true, true, true, d)
			if err := ctx.Err(); err != nil {
				t.Fatalf("timeout/cancellation cannot stand in for producer completion: %v", err)
			}
			calls = remoteIntegrationCalls(t, work)
			var commands []string
			for _, call := range calls {
				commands = append(commands, call.Command)
			}
			if !reflect.DeepEqual(commands, []string{"capabilities", "review", "capabilities", "review", "capture"}) {
				t.Fatalf("missing fresh negotiation, extra capture or automatic retry: %v", commands)
			}
			remoteIntegrationReaped(t, calls)
			// Fresh identity inspection reacquires/releases the exclusive work lease
			// without starting a sixth command, proving launcher handle cleanup too.
			client, err := d.newPeer(ctx, in.Profile, in.Transport.SSHConfig())
			if err != nil {
				t.Fatal(err)
			}
			if identity, err := client.Identity(ctx); err != nil || identity != review.Peer {
				t.Fatalf("real launcher did not release its lease/handles: %+v %v", identity, err)
			}
			if !reflect.DeepEqual(calls, remoteIntegrationCalls(t, work)) {
				t.Fatal("identity inspection unexpectedly launched another command")
			}
			if !reflect.DeepEqual(before, remoteIntegrationSnapshot(t, protected)) {
				t.Fatal("capture/recovery changed original source, checkout/index, baseline, lifecycle, or published workspace")
			}
			var complete remoteIntegrationComplete
			if err := json.Unmarshal(remoteIntegrationRead(t, filepath.Join(work, "capture-complete.json"), 4096), &complete); err != nil {
				t.Fatal(err)
			}
			id, err := review.Intent.Digest()
			if err != nil || complete.IntentDigest != id || complete.WireBytes <= 96<<10 || complete.Exit != cfg.CaptureExit {
				t.Fatalf("real producer did not complete the >64 KiB capture: %+v %v", complete, err)
			}
			if result.SourceApplied || result.Recovery == nil {
				t.Fatalf("missing retained evidence or applied source: %+v %v", result, recoverErr)
			}
			recovery := remoteDirectory(in.RecoveryRoot, in.CaptureID)
			if result.Recovery.Directory != recovery {
				t.Fatal("retention selected a different namespace")
			}
			// Even exit7 must have retained the complete original valid transfer
			// body. It is process completion, not truncated bytes, that prevents ready.
			returned, err := handoff.DecodeExport(remoteIntegrationRead(t, filepath.Join(recovery, "returned-manifest.json"), handoff.MaxManifestBytes))
			if err != nil {
				t.Fatal(err)
			}
			wantFiles := []handoff.File{collectTestFile("a.txt", "new", handoff.Regular), collectTestFile("large.txt", large, handoff.Regular), collectTestFile("mode.txt", "run", handoff.Regular)}
			if !reflect.DeepEqual(returned.Files, wantFiles) || returned.PolicyDigest != review.Intent.PolicyDigest {
				t.Fatal("real capture returned incorrect inventory or ingress policy")
			}
			for n, want := range wantFiles {
				name := filepath.Join(recovery, "files", fmt.Sprintf("%06d.bin", n))
				data := remoteIntegrationRead(t, name, want.Size)
				st, err := os.Lstat(name)
				if err != nil || st.Mode() != 0600 || collectTestFile(want.Path, string(data), want.Mode) != want {
					t.Fatalf("retained payload mismatch: %s %v", want.Path, err)
				}
			}
			readyName := filepath.Join(recovery, "ready.json")
			if scenario == "producer-exit7" {
				if !errors.Is(recoverErr, ErrRecovery) || result.Disposition != "partial" || result.Recovery.Disposition != "partial" || result.Review != nil {
					t.Fatalf("complete bytes plus exit7 became successful: %+v %v", result, recoverErr)
				}
				if _, err := os.Lstat(readyName); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("nonzero producer published readiness: %v", err)
				}
			} else {
				if result.Recovery.Disposition != "verified" || result.Review == nil || len(result.Review.Rows) != 3 || result.Review.SourceApplied {
					t.Fatalf("real capture lost verified receipt/report: %+v %v", result, recoverErr)
				}
				var receipt RecoveryReceipt
				if err := json.Unmarshal(remoteIntegrationRead(t, readyName, 64<<10), &receipt); err != nil || receipt != *result.Recovery {
					t.Fatalf("persisted verified receipt diverged: %+v %v", receipt, err)
				}
				if scenario == "clean" {
					if recoverErr != nil || result.Disposition != "recovery_verified_review_clean" || result.Review.Clean != 3 || result.Review.Conflicts != 0 || result.Review.Unknown != 0 {
						t.Fatalf("clean local checkout review failed: %+v %v", result, recoverErr)
					}
				} else if !errors.Is(recoverErr, ErrConflict) || result.Disposition != "recovery_verified_conflicts" || result.Review.Conflicts != 1 || result.Review.Clean != 2 || result.Review.Unknown != 0 {
					t.Fatalf("dirty local checkout was overwritten or misclassified: %+v %v", result, recoverErr)
				}
			}
		})
	}
}
