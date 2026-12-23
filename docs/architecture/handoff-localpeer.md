# Pinned local helper-process transport

## Scope and separation

`internal/handoff/localpeer/` implements the bounded local process port used by
[send coordination](handoff-coordinator.md). It invokes only an explicitly selected,
digest-pinned native helper with fixed argument vectors. Its typed helper adapter
has no shell, SSH, installation, received executable, command/env override or default
tool/profile discovery. The trusted `LaunchPinned` seam is also reused by the separate
[internal SSH adapter](handoff-sshpeer.md), without lifecycle duplication.
Generic `InspectPinned`/`LaunchPinned` supports Linux amd64/arm64 and an internal
Darwin arm64 candidate. **Typed `localpeer.New` and the local helper transport remain
Linux amd64/arm64-only.** Intel Mac and other platforms refuse. The Darwin candidate
has not been natively executed or accepted; cross-compilation is not runtime evidence.

`internal/handoff/peer/` contains definition-only identity/control/session contracts.
Coordinator types are true aliases, preserving their method/JSON identities while
avoiding a dependency on the process layer. Coordinator production has no direct
process/network implementation; supplied transports own those effects. The helper
remains free of process-launch dependencies.

**Public coordinator execution remains qualification-blocked with an empty admitted
set.** This adapter does not qualify the helper, target, filesystem or transport
policy, or enable an automatic Start/send path. Real helper smoke uses only
capabilities and metadata inspection of an owned empty root, not receive or backing
admission. XFS and the [singleton Btrfs candidate](handoff-btrfs.md) remain
natively unqualified; the local process adapter does not validate either profile.

## Explicit artifact and working-directory contract

`localpeer.New(ctx, Config{Identity, HelperPath, WorkDir})` validates but does not
launch on Linux only. The separate `InspectPinned(ctx, Config)` validates the local
executable/work artifacts and native observation facility on the generic launcher
platforms, acquiring/releasing the work lease within at most 30 seconds. It launches
nothing and grants no typed local transport or remote authority; SSH constructor and
identity inspection use this seam, not `localpeer.New`.
Identity supplies a bounded peer ID and exact helper SHA-256 from trusted
local selection, not peer metadata. Helper/work paths must be bounded clean physical
absolute paths using the supported ASCII component subset; no symlinks or path
fallback are accepted. Parent directories must be root/effective-user-owned and
not group/other writable or special-bit directories.

The helper must be root/effective-user-owned, regular, single-link, executable for
the caller, non-group/other-writable and free of set-ID/sticky bits. Linux admits
64 bytes..128 MiB and opens it metadata-only with `O_PATH` before a data-open,
then reopens only that owned pin through trusted own procfs. A bounded64-byte native ELF64/little-endian
header/machine check precedes hashing. Actual reads independently stop at128MiB+1;
device/inode, uid/gid, mode, links, size and nanosecond mtime/ctime must remain exact.
Atime is not an artifact stability field.

Darwin admits 32 bytes..128 MiB. A descriptor-relative `O_EVTONLY` metadata-only
walk uses no-follow opens and validates each ancestor and final object. The readable
open is relative to the held parent with `O_NOFOLLOW|O_NONBLOCK`; complete opened-file
metadata must match before any bytes are read. Darwin proof fields also include
birthtime, flags and generation. Bounded Mach-O admission accepts thin executable
ARM64 and fat32/fat64 containers with exactly one compatible ARM64 slice (ALL, V8 or
arm64e base subtype, including capability bits). It bounds headers, counts, commands,
ranges and overlap, and refuses unknown/malformed formats or no compatible ARM64.
SHA-256 covers the **whole file**, not just a slice. Format admission is not signature
verification: actual loading, architecture selection and code-signing policy remain
OS decisions. Universal admission does not independently enforce native slice
selection or prove that Rosetta cannot be used.

The main-file digest is not native qualification, a signature or whole-process
attestation. It does not pin a dynamic interpreter/shared libraries or freeze
the inode against a noncooperating authorized writer. Kernel, loader, stable artifact,
namespace and cooperating ancestor assumptions remain explicit.

The pre-existing work directory must be effective-user-owned, exactly0700. A
nonblocking flock lease is held through the process lifecycle and released only
with cleanup. Concurrent cooperating reuse is refused, not queued or repaired.
This is not a hostile same-user isolation mechanism. Work identity is revalidated;
normal own child-directory activity does not fail solely on directory timestamps.

Constructor/identity checks and every invocation revalidate the configured artifact
and directory. Fixed control/receive budgets begin before verification, not after
an extra unbudgeted hash. Arbitrary filesystem syscalls are not made universally
interruptible by context checks.

## Fixed launch and stream ownership

Only `capabilities`, selected-root `inspect-root`, and fully validated typed receive
approval can produce arguments. Unknown controls, extra fields and invalid grants
refuse before process acquisition. No program/argument vector or environment is
accepted through Config, a profile or a received response.

The separate `LaunchPinned(ctx, Config, Invocation)` API accepts trusted adapter-owned
`Args` (excluding argv0), complete `Env` and a positive `Budget` no greater than the
helper's 15-minute timeout. Each list is limited to 256 entries and 64 KiB including
NUL terminators; environment names must be valid and unique. Lists are cloned, not
normalized, and must not be mutated during the call. This is not CLI/wire input or
a sandbox for configuration effects. The local Config identity pins the executable,
not a remote peer. A session returned with an error still requires Wait/Abort cleanup.

Linux executes the verified held file as child FD3 through `/proc/self/fd/3` with
`ExtraFiles`, without falling back to its mutable named path. The descriptor stays
open through Start; named/held/ancestor checks repeat near launch. Post-Start
validation/parent-close errors return an owned session plus error and stop it, never
drop a running child. A missing procfs execution facility is unsupported, not a
reason to run the named path.

Darwin has no `/proc` descriptor execution: it executes the inspected named path,
with no FD3/`ExtraFiles`. Artifact and ancestor revalidation surrounds Start, but
cooperative stable writers are a prerequisite throughout verification and launch.
The metadata-to-readable-open and named-exec windows are not atomic pins against
hostile replacement: a transient replacement can evade checks, and post-Start
detection cannot undo code execution. `O_NONBLOCK` avoids a FIFO wait, not harmful
effects of opening a substituted device. No path repair or fallback is supplied.

`LaunchPinned` sets argv0 to the real validated executable path (the typed local
helper adapter retains its fixed argv0). This permits SSH self-reexec, for example
ProxyJump. Later named-path executions and dependencies remain a trusted stability
assumption, not covered by Linux's held initial executable pin or Darwin revalidation.

The typed local helper environment is a fixed non-inherited list: system PATH/locale
and HOME/TMP/XDG roots bound to the private work directory. Parent loader/Git/account settings are
not forwarded. This does not assert that arbitrary pinned code is safe; selection,
cooperative artifact stability and later qualification remain caller obligations.

Stdin/stdout/stderr use manually owned `os.Pipe` files, not `Cmd.StdoutPipe` copy/
close behavior. Parent pollable endpoints never expose `Fd()`. Input and output
close results are cached/idempotent; close can unblock concurrent operations.
Wait never discards unread stdout. Controls require bounded output through actual
EOF and observed completion, with no second JSON or output-prefix acceptance.

Stderr is drained concurrently, retaining at most64KiB. Byte65,537 triggers
diagnostic failure and stop; exact-limit output is valid only through EOF. Stderr
read/close/overflow errors and cancellation remain errors even with process exit0.
Raw diagnostics are not promoted to policy or persisted in coordinator records.

## PID ownership, abort and completion

Each child has its own process group. One lifecycle owner alone may wait/release
that child; competing `wait*`, SIGCHLD auto-reaping and externally manipulated
ownership are unsupported. Common lifecycle ownership lives in `process_posix.go`;
native files supply observation and executable launch policy only.

On Linux the self-query must return ECHILD to establish interface availability.
The monitor polls exact-child `waitid(WEXITED|WNOHANG|WNOWAIT)`, checks supported
LP64 siginfo layout, event kind and returned PID, and preserves the leader's PID
reservation after exit. Linux's exact waitid/WNOWAIT and FD3 execution are unchanged.

Darwin polls exact-child `sysctl kern.proc.pid` snapshots, **not kqueue or raw
waitid**. It checks PID, parent PID against this process, process-group ID against
the child PID, valid starttime and an unchanged starttime after the first snapshot.
Only states 1–4 (SIDL/SRUN/SSLEEP/SSTOP) and zombie 5 (SZOMB) are recognized;
zombie observation does not reap. Missing/short records (ESRCH/EIO) or mismatched
identity/state lose ownership and forbid later numeric signals. A local self-snapshot
preflight checks facility access only, not child ownership or Linux ECHILD semantics.
Native visibility/privacy rules and child/zombie retention semantics remain unqualified.

On both platforms the sole deferred `Cmd.Wait` normally waits for terminal
stdin/stdout, completed stderr and zero active input/output operations. In particular, a descendant holding
only stdin cannot release the reservation while the sender remains blocked.

Group SIGKILL and the transition into the sole `Cmd.Wait` share a mutex. Signaling
is forbidden after reaping begins, after reaping completes or after ownership loss.
ECHILD is failure/lost ownership, not success. Unexpected observation errors request
the final owned-group stop; after streams terminate a blocking owned Wait is used
without any later numeric group signal. This fallback can overrun on arbitrary
kernel D-state; it does not claim successful non-reaping exit observation or hard interruption.

Worker stop is idempotent and does not join: a stderr worker can request it without
joining itself. Public Abort then joins process/drain/watch completion separately,
without holding the lifecycle lock. The deadline callback is stopped or joined
outside the mutex it needs; context is rechecked after that join before completion.
Cancellation, wait failure, lost ownership and required close errors are never
known-zero success. Signal exits remain nonzero process observations.

The helper is expected not to spawn. Group fixtures prove only owned, same-group
pipe-holder cases. This does not contain detached/escaped sessions or descendants
that close all owned streams and keep running. A group-kill request alone is not
universal proof of descendant termination; fixtures use an owned termination/reaping
protocol. No unrelated process is a cleanup target.

## Evidence and remaining gates

Linux regression/race checks exercise the shared lifecycle. Pure synthetic Mach-O
tests and an optional parent-owned compiler-output fixture are runnable on Linux
without executing a Darwin image. Darwin owned artifact/process/SSH fixtures
cross-compile but are not native-executed evidence; cross-compilation does not
qualify them. See the [SSH fixture limits](handoff-sshpeer.md) for future native
reporting, including visible skips.

Linux tests launch only their own SHA-pinned Go test executables with TestMain
dispatch before flag parsing. Tiny mode files and fixture coverage counters stay
inside owned work directories; production Config/environment has no fixture switch.
Tests cover safe artifacts, fixed requests/env, EOF, diagnostics limits, blocked I/O,
stdin-only/stdout/stderr descendant holders, cancellation, leases, cached wait and
no post-reap signals. Coordinator fixtures compose actual retained export and
journaling with real child-process protocol I/O, using synthetic receive assertions.
They do not create or qualify a native receiving target.

The parent separately builds the real helper into an owned run, pins it, and performs
only capabilities plus metadata-only inspection of an owned empty root. It installs
nothing and never executes the real receive command. Covered/race/vet checks and
cross-builds are recorded in canonical evidence, not promoted to native XFS, Mac,
SSH or full user workflow acceptance.

The [native destination fixture bundle](../plans/destination-native-qualification.md)
is now prepared, with a separate offline report-consistency reviewer. Next: select
the exact native environment/run and review its evidence. Neither bundle preparation
nor consistent report data opens public execution; a gate change needs a separate
reviewed implementation decision. Actual source/target/tool consent, SSH qualification, Collect and final
human acceptance remain separate; no repeat of the completed Mac capture disk loop.

## Related files

- [Pinned inspection/launch API](../../internal/handoff/localpeer/launch.go)
- [Bounded inspection](../../internal/handoff/localpeer/inspect_posix.go)
- [Common lifecycle](../../internal/handoff/localpeer/process_posix.go)
- [Linux observation and FD3 execution](../../internal/handoff/localpeer/process_linux.go)
- [Darwin snapshot observation and named execution](../../internal/handoff/localpeer/process_darwin.go)
- [Darwin artifact proof](../../internal/handoff/localpeer/artifact_darwin.go)
- [Pure Mach-O admission](../../internal/handoff/localpeer/macho.go)

[Architecture index](index.md) · [Coordinator](handoff-coordinator.md) ·
[Receive/sender](handoff-receive.md)
