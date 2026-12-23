# Review-only send coordination and synthetic attempt accounting

## Scope and qualification boundary

`internal/handoff/coordinator/` composes [retained export and receive receipts](handoff-receive.md)
without directly launching processes or opening network connections; supplied
transport methods own those effects. It provides typed
negotiation, a digest-bound review plan, exact current consent and a common one-shot
transfer/journal state machine exercised against owned synthetic peers.

**Public `Execute` admits no qualification at present.** Its fixed local admitted
set is empty. A caller flag, peer-supplied qualification string, compatible capability
or valid approval cannot open it. It refuses before journal mutation, receive start
or source export, while consuming/closing the supplied retained handle. Private
per-call fixture seams exercise the common execution code; there is no runtime
backend selector, environment override or exported synthetic-qualification option.

Current helpers remain `synthetic_only_native_pending`. XFS and [singleton Btrfs](handoff-btrfs.md)
NVMe candidates are natively unqualified, ext4/noncandidate layouts unsupported, and no actual operator/tool/target/SSH
eligibility is inferred. Separate [CLI-facing send orchestration](handoff-send.md)
now composes offline intent, explicitly approved SSH metadata review and public
Execute, which still refuses qualification before execution controls or effects.
No automatic Start-send, installation, recovery command, Collect or automatic retry
is added. Existing worktree/store behavior and saved receipts remain separate.

## Metadata negotiation and plan approval

`Preview(ctx, request, retained, peer)` reads only metadata. The selected retained
handle remains caller-owned; preview does not export bytes, consume it or touch
the journal. Unused handles still require caller closure.

The bounded request supplies a fixed attempt UUID, external profile digest, pinned
peer/tool identity, explicit destination RootRef, local journal root and explicit
local exclusions. Attempt/operation/workspace/incarnation UUIDs must be distinct.
No endpoint, tool, root or credential is discovered from the peer or active harness.
Shared transport definitions now live in the definition-only `peer` package;
coordinator aliases preserve their existing JSON/method identities.

The trusted local transport dependency exposes typed identity, capabilities and
inspect-selected-root controls, and a receive session—never program/argument/env
vectors. Reported pinned identity is caller provenance, not independent transport
authentication or binary attestation. A separate [local adapter](handoff-localpeer.md)
now spawns only an explicitly pinned local helper. The separate
[internal SSH adapter](handoff-sshpeer.md) reuses generic `InspectPinned`/`LaunchPinned`
on Linux amd64/arm64 plus an internal Darwin arm64 candidate, binding a resolved
profile and explicit tool selections. Typed `localpeer.New`/local helper transport
remain Linux-only; Intel Mac and other launcher platforms refuse. Neither adapter
is a coordinator production dependency or opens public execution. SSH `New` only
uses `InspectPinned`, not `localpeer.New`, for local artifact/facility inspection;
its Identity does the same. Calling its controls can contact SSH even though Preview
itself does not launch processes. Remote helper digest is configured provenance,
not remote attestation; protocol, consent, journal and unknown-outcome rules are unchanged.
Darwin named-path execution requires cooperative stable writers; it is not Linux
FD3 pinning or independent native slice/code-signing enforcement. Runtime Mac/SSH
qualification is pending, not inferred from format admission or cross-compilation.
The separate Send layer owns adapter construction; coordinator itself still receives
only the typed transport dependency.

Coordinator Preview makes exactly one capabilities and one selected-root inspection control,
without fallback/retry, under30-second child contexts and a60-second overall cap.
The Send probe first inspects the selected root to establish RootRef, so its full
sequence is three controls under a90-second overall cap, not two.
Controls require bounded actual-EOF evidence and known zero process exit from the
trusted adapter. The helper capability decoder additionally requires complete closed
JSON, required zero/false fields, exact nullable inactive objects, no aliases/duplicates,
bounded unique command names and64KiB acquisition including whitespace.

Contracts/versions, EOF behavior, four commands, supported candidate platform and
current destination/staging policies must match. The local manifest must fit every
advertised file/count/manifest/total limit. Both control bodies must fit the peer's
advertised response cap as well as the local64KiB cap. Inspection must match the
locally selected RootRef identity/policies and remain `backing_qualified:false`.
Identity is rechecked after controls; no source or root write authority follows.

`SendPlan` is local review data, at most64KiB, with profile/peer/tool/root/source/
journal intent, payload identities/counts, negotiated capabilities/inspection and
canonical digest. It is always `review_only`, `blocked_native_qualification`; its
paths are not transmitted or recorded wholesale. Changed semantic observations
refuse rather than silently refresh intent.

`NewFreshExecuteApproval` requires explicit current confirmation/quiescence, exact
plan/profile digests, the same retained handle and its independently current bound
source export grant. Source paths are cloned by the existing grant validator. The
approval cannot transfer between inspections or establish native qualification.
`Retained.ValidateExport` checks the unused handle/grant before any possible peer
start but is not a source reservation or substitute for owned cooperative lifetime.

`DecodeSendPlan(io.Reader)` accepts only a complete plain bounded coordinator plan,
with all nested zero/false/empty fields and canonical digest validated. It performs
only bounded reader acquisition and pure validation, never negotiation or approval.
The Send layer reuses it
inside its full Review decoder. Operator `--confirm-plan` confirms the outer Send
Review digest, not this nested `SendPlan.Digest`; see the
[send contract](handoff-send.md) and [operator sequence](../guides/handoff-send.md).

## One-shot execution sequence

The following common path is **private-fixture exercised, publicly blocked**:

1. Take ownership of the supplied retained handle, including all refusal paths.
   Validate the plan, exact bound approval and unused source. Apply the fixed local
   qualification gate before further controls or effects.
2. Re-negotiate and compare the full fresh plan and pinned identity; recheck source
   validity. Never regenerate an operation/workspace or choose another peer/root.
3. Exclusively reserve the operation fence and durably record intent and receive-
   started before calling `StartReceive` exactly once. Any later failure is unknown,
   including a start error without a session. A returned session plus error is owned.
4. Drain bounded stdout immediately while the actual retained sender writes. Wait
   runs concurrently and cannot discard stdout. Successful local export precedes the
   single input close/half-close that delivers actual EOF to the receiver.
5. Require sender success, successful half-close, actual stdout EOF, successful output
   close, observed known-zero completion and strict complete receipt acceptance
   against local manifest/policies. EOF and process completion can arrive in either
   order; neither alone is enough. An early error response aborts blocked sending.
6. Finish non-journal cleanup before recording the final success, then sync/close the
   journal. Return a receipt only if every required step succeeds. Any later error or
   cancellation clears it and returns unknown; visible successful-looking records
   cannot reconstruct caller-observed success or authorize replay.

There is **no remote pre-export native-admission handshake**: current receive parses
the stream header before destination admission. The coordinator establishes local
qualification/approval/negotiation/journal prerequisites before sending; native receive
still owns admission before staging. Do not call metadata inspection a reservation.

## Operation fence and journal

The pre-existing selected local journal root must be physical-spelled, private
owner0700 and disjoint from retained storage and explicit local operational roots.
Missing exclusion suffixes can be planned but cannot hide symlink aliases. The
remote Root belongs to another namespace: local string comparison cannot prove
physical remote/local disjointness. Local disk backing is a trusted configuration
prerequisite for future production qualification, not a new hardware-proof claim.

The exclusive child is `operation-<operation UUID>`, **not** an attempt/workspace/
peer/root/tool/plan key. Changing those identities cannot bypass an existing fence
within the selected journal root. Alternate journal roots/hosts are not globally
fenced; no globally exactly-once or hostile-writer guarantee is claimed.

At most128 root entries are admitted; unknown/existing objects count and are never
adopted, recursively inspected, evicted or removed. Partial reservations remain.
Three fixed create-only owner600 records, each at most64KiB, are allowed:
`intent.json`, `receive-started.json`, `result.json`. Typed fields contain bounded
IDs, digests, status codes and accepted receipt—not raw replies/errors, profile,
manifest, hostnames or private paths. File write/sync/close and fence/root sync must
succeed before receive start. Record snapshots include origin identity, permissions,
links, size, mtime/ctime; ordinary atime changes from inspection are deliberately
ignored. Failed writes/syncs/closes preserve fences and uncertainty, never rollback.

## Session lifetime, budgets and results

Total attempt budget is at most15 minutes with a5-second cleanup reserve, clipped
by the caller deadline. Source sender, reply reader and waiter are at most three
owned workers, all joined before return. Reply capture requires actual EOF within
64KiB, including whitespace, and must also fit the negotiated peer response limit
before ACK acceptance; at most100 consecutive zero-progress reads are allowed.
No buffered prefix or reconstructed buffer EOF can stand in for transport EOF.

The trusted adapter must make Abort unblock input write/close, output read/close and
Wait even after caller cancellation. Wait releases non-stream resources but must
not discard unread stdout. Failure aborts once and closes owned streams, preserving
available process observations. Successful completion is not routinely aborted.
Cleanup uses an uncanceled context within the reserved budget; abort is interruption,
not remote rollback or proof that no workspace exists.

These are cooperative lifetime/budget contracts, not hard interruption of arbitrary
Go readers/writers/filesystem syscalls. A violating adapter can overrun cleanup; the
library does not detach workers and falsely claim cleanup. Fixture overrun tests
eventually unblock and join every owned worker. A real adapter needs independent
lifecycle qualification before any gate can be opened.

`Result` preserves receive/sender/half-close/reply/process observations. Overall
`acknowledged` and a receipt require complete success; after started intent, any
failure is `unknown`, even if some independent phases succeeded. Pre-effect
qualification refusal is `qualification_blocked`; an existing fence is inspection-
only, never retry permission. Source snapshots and successful checkouts are preserved.

## Verification and next gate

Owned fixtures exercise actual retained export through local pipes, EOF-before-ACK,
early reply/backpressure, start-error-with-session, missing handles, malformed/large/
incomplete replies, missing EOF/completion, sender/half-close/abort/output/journal
failures, cancellation, scope-limited fences and cooperative cleanup overrun.
Strict negotiation, drift, approval binding, atime tolerance and response limits are
covered. Linux focused/race/vet passes; Mac/arm64 binaries compile only. No installed
helper, authenticated peer, native target, real source or SSH roundtrip is claimed.

The internal Darwin launcher now shares the deferred sole-Wait/terminal-I/O and
full-join lifecycle with Linux, with no post-reap numeric signals. Its exact-child
sysctl snapshot observer (not kqueue/raw waitid) still needs native visibility/privacy
and zombie-semantics qualification. Arbitrary kernel D-state and escaped descendants
retain the [localpeer limitations](handoff-localpeer.md). For this candidate only
previously reported Linux focused tests and initial Darwin cross-compiles passed
before the newest SSH tests; the parent owns final validation. Darwin owned fixtures
are not native-executed, and future runs must expose skip counts/reasons. No tests
or native resources are run by this documentation update; public `Execute` stays blocked.

The bounded local adapter/owned-process harness is now implemented, including a
metadata-only real-helper smoke. The separate [native destination fixture bundle](../plans/destination-native-qualification.md)
is prepared, with an offline report-consistency reviewer. Next is an explicitly
selected native run and owner review—not opening the gate from metadata or a
consistent report. Actual filesystem
support, operator source/target consent, native/tool/transport and SSH/helper qualification,
Collect and final human acceptance remain separate. The completed old Mac capture
disk loop is not repeated as coordinator evidence.

[Architecture index](index.md) · [Receive/sender](handoff-receive.md) ·
[Remote handoff plan](../plans/remote-handoff.md)
