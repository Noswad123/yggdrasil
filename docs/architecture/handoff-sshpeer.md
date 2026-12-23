# Internal pinned SSH transport

## Overview

`internal/handoff/sshpeer/` implements `peer.Transport` on Linux amd64/arm64, with
an internal Darwin arm64 launcher candidate, reusing
[localpeer's pinned process launcher](handoff-localpeer.md), not duplicating
its artifact, lease, pipe, PID or cleanup lifecycle. It is an internal library
adapter, now used by the separate [send orchestration](handoff-send.md), **not
automatic Start integration**. Darwin runtime behavior
and Mac/SSH qualification remain pending; Intel Mac and other platforms refuse.
Typed `localpeer.New` and local helper transport remain Linux-only.
No native SSH/helper qualification or execution gate is opened;
[coordinator public `Execute`](handoff-coordinator.md) remains qualification-blocked.

## API / Interfaces

- `New(ctx, start.Profile, Config) (*Peer, error)` validates the resolved v1 profile
  and uses `localpeer.InspectPinned` (not `localpeer.New`) to inspect local
  executable/work artifacts and probe the native observation facility. It does not
  inspect source or destination roots, read SSH configuration, launch children or
  contact a network.
- `Config` explicitly supplies `SSHPath`, `SSHDigest`, `RemoteHelperPath`,
  `RemoteHelperDigest`, `WorkDir`, `HomeDir` and optional `AuthSocket`. Digests are
  lowercase 64-character SHA-256 values; paths are bounded clean absolute paths.
  Local executable/work paths also satisfy localpeer's stricter physical-path,
  ownership, native ELF (Linux) or bounded Mach-O (Darwin) admission and private
  existing `0700` work-directory checks.
- `Identity(ctx)` freshly verifies the local SSH artifact via `InspectPinned`,
  also checking the facility and acquiring/releasing the lease. Its versioned ID binds
  the resolved profile digest, selected alias/family/root, all Config selections,
  fixed options, environment policy, budgets and response/diagnostic limits.
  `Identity.HelperDigest` is the configured remote helper digest: **provenance only,
  not remotely verified binary identity or attestation**.
- `Control` accepts only rootless `capabilities` or `inspect-root` for the selected
  root. `StartReceive` requires a valid `destination.ReceiveApproval` for that root,
  preserving root identity, expected operation/workspace/incarnation/policy/manifest
  and destination/staging policy confirmations. Both methods can actually invoke SSH
  if called; constructor safety does not make those calls effect-free.

The [existing `--machine` selection](handoff-start-preview.md) already resolves the
remote alias into the unchanged v1 internal profile. There are no new profile fields,
user `--ssh` flags or transport selection command. The separate
[send command](../guides/handoff-send.md) requires explicit closed transport JSON,
mandatory `--machine` even with v1, and an exact transport-machine assertion. It
defaults offline; approved metadata probing can invoke these controls, while its
public execution attempt remains qualification-blocked.

The separate [SSH Collect client](handoff-ssh-collect.md) now uses
`NewCollect(ctx, profile, CollectConfig)` and a `CollectPeer`, not `peer.Transport`.
It accepts only typed `Capabilities`, `Review(Intent)` and
`StartCapture(Intent, confirm, acknowledgeWorkspace, quiescent)`. Collect config
selects `RemoteCollectHelperPath/Digest`, not the legacy helper. Constructor/Identity
inspect local pins only; controls/start can invoke SSH. StartCapture returns an owned
session but does not upload Intent: its owner concurrently uploads the complete Intent,
half-closes stdin and drains stdout. The client contract owns the completion barrier.

## Data Flow

1. Build typed helper arguments; callers cannot supply arbitrary argument vectors.
   Append the selected family (`-4`, `-6`, or `AddressFamily=any`), alias and one
   remote command after the fixed options below.
2. Encode `exec` followed by the absolute remote helper path and every argument as
   individually POSIX-single-quoted tokens, escaping embedded apostrophes. Command
   text and the complete argv are bounded to 64 KiB. There is no local shell, remote
   hash probe, installation, shell pipeline or downloaded executable.
3. Call `localpeer.LaunchPinned` with the explicit SSH digest/path, exclusively leased
   work directory, complete narrow environment and budget. Linux executes the held
    verified file via FD3 (`/proc/self/fd/3`); Darwin executes the inspected named
    path, without `/proc` or FD3. On both, argv0 is the real validated SSH path to
   support SSH self-reexec such as ProxyJump. Subsequent named-path launches and
   loader/helper dependencies still require trusted stable artifacts/ancestors;
   the main-file pin does not pin them or attest the remote host.
4. Exchange bounded replies through owned pipes. Each control has a 30-second budget
   including verification/connect; `ConnectTimeout=10` is not an extra budget.
   Receive uses the helper's 15-minute attempt timeout, clipped by caller context.
   Legacy Send stdout and stderr are each bounded to 64 KiB. Collect control stdout
   is separately capped at 128 KiB; capture streams at 1 GiB plus both metadata layers
   and framing, while diagnostics remain bounded. Controls require actual stdout EOF,
   JSON-object framing and observed process completion; callers still validate the
   full typed response and known-zero exit. Receive reply reading probes overflow
   rather than manufacturing EOF. Wait never drains/discards unread stdout.
5. Closing input half-closes stdin so the receiver can finish and reply. Returned
   sessions, including a session returned with an error, must be joined with Wait or
   Abort. Abort interrupts the owned local process group and joins owned workers;
   it is not proof of remote death, rollback or hostile same-user containment.
   Transport uncertainty preserves the coordinator's existing `unknown` outcome,
   never automatic retry or successful receipt inference.

### Fixed primary-connection options

| Boundary | Fixed options |
| --- | --- |
| Noninteractive, foreground streams | `-T`, `BatchMode=yes`, `RequestTTY=no`, `SessionType=default`, `ForkAfterAuthentication=no`, `StdinNull=no` |
| Existing host trust only | `StrictHostKeyChecking=yes`, `NoHostAuthenticationForLocalhost=no`, `UpdateHostKeys=no`, `VerifyHostKeyDNS=no` |
| Connect | `ConnectionAttempts=1`, `ConnectTimeout=10` |
| No multiplexing | `ControlMaster=no`, `ControlPath=none`, `ControlPersist=no` |
| No forwarding | `ClearAllForwardings=yes`, `ForwardAgent=no`, `ForwardX11=no` |
| Fixed command | `PermitLocalCommand=no`, `RemoteCommand=none` |

### Environment and trusted configuration

Nothing is inherited wholesale. The complete local child environment is
`PATH=/usr/bin:/bin`, `LANG=C`, `LC_ALL=C`, configured `HOME`, `TMPDIR=WorkDir`,
and optional explicitly configured `SSH_AUTH_SOCK`. HOME can affect proxy/helper
environment behavior; **it does not redirect OpenSSH configuration discovery**.
Production uses the native user's normal passwd-home/system SSH configuration,
not an isolated `-F` configuration root.
The Send JSON requires `auth_socket` even when empty: empty means no
`SSH_AUTH_SOCK`, with no inherited environment fallback.

Existing configuration and its dependencies must be trusted and stable. `Include`,
`Match exec`, `ProxyCommand`, `ProxyJump` and `KnownHostsCommand` can execute helpers,
spawn processes or change files. Fixed primary-connection options do not govern
arbitrary hooks or all proxy hops. A trusted remote POSIX shell, its startup behavior
and any server forced commands are prerequisites, not a sandbox established by
token quoting. Existing credentials and known-host trust must already be suitable;
there is no automatic host trust, credential/profile scan, installation or config
repair. Errors expose bounded categories rather than raw paths, argv or diagnostics.

## Edge Cases

- Darwin's `O_EVTONLY` metadata walk, relative no-follow readable proof before bytes,
  whole-file SHA-256 and bounded thin/fat32/fat64 Mach-O admission are described in
  [localpeer](handoff-localpeer.md). Compatible ARM64 subtypes include arm64e; actual
  load, architecture and code-signing decisions belong to the OS. Universal format
  admission does not independently force native slice selection or exclude Rosetta.
  Cooperative stable artifact/ancestor writers are required: transient named-path
  replacement can evade checks, and post-launch detection cannot undo execution.
- Common `process_posix.go` retains deferred sole Wait after terminal I/O, full
  drain/watch joins and no post-reap numeric signals. Linux exact-child WNOWAIT is
  unchanged. Darwin uses exact-child sysctl snapshots (PID/PPID/PGID/starttime,
  recognized states and non-reaping zombie 5), not kqueue/raw waitid. Self preflight
  is facility-only; native visibility/privacy and child/zombie semantics are unqualified.
- Invalid/canceled/nil requests, wrong roots, invalid approvals or changed local
  artifacts refuse. Cooperating work-directory reuse returns busy, not a queue.
- Output overflow, missing EOF, I/O/close errors, cancellation and uncertain process
  completion cannot become success merely because a JSON prefix or exit zero exists.
- Process-group cleanup has the same cooperative ownership and arbitrary kernel-I/O
  limitations as localpeer; detached descendants and remote publication are not
  universally contained or undone.
- Offline tests use owned digest-pinned fake test executables. Optional installed
  OpenSSH `-G` coverage uses **explicit owned `-F` config**, suppressing user/system
  config, with canonicalization disabled and no network. The POSIX-shell test uses
  inert synthetic tokens and fixed `printf` for quoting roundtrip. Neither test is
  live authentication, ProxyJump execution, remote receive or native qualification.
  This documentation update runs none of them.

### Fixture evidence and pending native execution

Linux regression/race checks exercise the shared lifecycle, while synthetic Mach-O
tests exercise thin and universal format admission. A separate parent-owned compiler
fixture checks real Darwin arm64 cross-build format without executing the image.
Darwin artifact/process/SSH fixtures cross-compile but remain native-unexecuted;
cross-compilation is not native acceptance. Existing Linux deep lifecycle/descendant
tests remain in place, not evidence that their Darwin counterparts have executed.

The Darwin SSH fixture copies the owned native test executable's signed logical
bytes unchanged, without patching or re-signing it; it runs neither SSH nor a helper.
Its code checks identity/digest provenance, argv/family/quoting and exact environment,
request refusals without launch, receive half-close/actual EOF/Wait, cancellation,
missing control EOF, overflow and lease reuse. These are fixture intentions, not
reported native results or live authentication/jump-host/remote receive evidence.

If an operator later runs these fixtures, report executed tests, failures and **skip
counts/reasons visibly**; an all-skipped suite is not acceptance. Fixtures require
an explicitly supplied, parent-verified physical disk-backed APFS/HFS `TMPDIR` with
safe ancestors; process/SSH copies additionally require physical `/Users` storage
and at least twice the 128 MiB artifact cap free. Unsupported fixture prerequisites
skip rather than repair existing paths. Owned process/I/O cleanup must join before
fixture removal; no unrelated path or process is a cleanup target. No such run or
resource setup is performed here, and no new operator qualification bundle is added.

Native Mac/SSH runtime, SSH/helper and destination qualification and end-to-end
Start-send acceptance remain separate next work. The independent
[read-only Linux Collect producer/helper](handoff-remote-collect.md) is now wired via
the separate typed Collect client without changing the legacy helper contract.
Owned pinned fake-SSH/real-producer/Retain fixtures are not live SSH topology or native
qualification; final parent race/cross validation for this increment remains pending.
The send review command
is available without opening native execution: metadata success cannot qualify
public coordinator execution.

## Example usage

Internal constructor-only sketch; `resolvedProfile` is already selected and all
configuration values come from explicit trusted caller selection, not new CLI flags:

```go
p, err := sshpeer.New(ctx, resolvedProfile, sshpeer.Config{
    SSHPath: sshPath, SSHDigest: sshDigest,
    RemoteHelperPath: helperPath, RemoteHelperDigest: helperDigest,
    WorkDir: workDir, HomeDir: homeDir, AuthSocket: authSocket,
})
// Check err before using p. New performs local inspection only.
// Calling p.Control or p.StartReceive is a separate SSH invocation boundary.
```

## Related files

- [SSH selection and identity](../../internal/handoff/sshpeer/ssh.go)
- [Typed requests, fixed options and quoting](../../internal/handoff/sshpeer/request.go)
- [Receive session wrapper](../../internal/handoff/sshpeer/session.go)
- [Shared pinned launch API](../../internal/handoff/localpeer/launch.go)
- [Common process lifecycle](../../internal/handoff/localpeer/process_posix.go)
- [Linux observation/FD3 launch](../../internal/handoff/localpeer/process_linux.go)
- [Darwin snapshot observation/named launch](../../internal/handoff/localpeer/process_darwin.go)
- [Darwin artifact proof](../../internal/handoff/localpeer/artifact_darwin.go)
- [Pure Mach-O parser](../../internal/handoff/localpeer/macho.go)
- [Compiler-output format fixture](../../internal/handoff/localpeer/macho_compiler_test.go)
- [Transport interfaces](../../internal/handoff/peer/types.go)
- [Owned fake-process tests](../../internal/handoff/sshpeer/process_linux_test.go)
- [Darwin owned SSH fixtures (not native-executed)](../../internal/handoff/sshpeer/process_darwin_test.go)
- [Offline OpenSSH/config and quoting tests](../../internal/handoff/sshpeer/openssh_linux_test.go)

[Architecture index](index.md) · [Remote handoff plan](../plans/remote-handoff.md)
