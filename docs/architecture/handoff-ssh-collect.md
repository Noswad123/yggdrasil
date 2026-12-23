# SSH Collect contracts and publication barrier

## Overview

The explicit `ygg handoff collect --remote` path composes offline evidence binding,
SSH metadata review, a read-only Linux producer and existing private local recovery
and affected-path review. The [operator guide](../guides/ssh-collect.md) owns selections,
separate Collect SSH JSON and the three-phase commands. Local-file mode is unchanged:
plain transfer plus separate Collection, not the full new capture envelope.
Optional [interactive composition](../guides/handoff-interactive.md) now wires these
production SDK phases to separate [Apply](handoff-apply.md) review/attempt. Public
Apply remains blocked; [helper builds](../operations/handoff-build.md) do not satisfy
the [native/operational completion gates](../plans/handoff-completion.md).

`RemotePreview.ExecutionQualification` is `candidate_native_validation_pending`.
This is candidate availability, not the old hard-blocked label or a relaxed gate.
Public `RecoverRemote` admits Darwin arm64 only, like local `Recover`; native Mac
ACL/observer/transport/platform fixtures remain unrun on actual Mac for this increment.
Recovery/runtime usability is not qualified. Public Send still calls the fixed
qualification-blocked execution API, so no public Start → Send → Collect completion
is claimed. Historical Capture receipts retain their original scope.

## API / Interfaces

| Owner | Contract / responsibility |
| --- | --- |
| `cmd/ygg/handoff_collect.go`, `handoff_collect_remote.go` | Option-position-based remote dispatch; reject duplicate/unknown/mixed flags before inputs; generate CaptureID once; reload/fresh digest checks; bounded JSON and exit accounting. |
| `collect.LoadRemoteInputs`, `RemoteConfig` | Closed `ygg.handoff.collect-ssh-config.v1`, version 1, separate from Send; safe external input acquisition and root/WorkDir fences. All fields required, empty auth socket allowed; no journal or legacy helper key. |
| `PreviewRemote` | Pure `ygg.handoff.collect-remote-preview.v1`: historical profile/ready/Send review/receipt, independent expected RootRef, current policy, capture and transport/recovery bounds. No baseline/artifact/SSH/current availability proof. |
| `ReviewRemote`, `RemoteReview` | `ygg.handoff.collect-remote-review.v1`; full preview, full intent, peer identity, capabilities, helper review and outer digest. Review is correlation, not receipt ACK, current remote existence, Send journal or native token. |
| `DecodeRemoteReview`, `LoadRemoteReview` | Bounded exact nested decoding; accept complete raw RemoteReview or successful direct `ygg.handoff.collect-remote-cli.v1` review envelope, not a summary/digest alone. |
| `sshpeer.NewCollect`, `CollectPeer` | Independent typed capabilities/review/StartCapture client, deliberately **not** `peer.Transport`. Reuses pinned local launcher and fixed SSH quoting/options/environment. |
| `remotecollect.OpenTransfer` | Validate outer capture and nested transfer metadata, replay original bounded transfer prefix without encoding changes. No body verification or producer-success claim. |
| `collect.openRemoteCapture` | Own even a failing nonnil session; concurrent intent upload/output, cancellation/worker joins; expose completion through the Retain input's Close. |
| `Retain`, `finishCollect` | Existing body verification and create-only recovery publication, then matching-checkout affected-path review; `SourceApplied` always false. |

### Authority and identity

The historical selected profile must still match Start under existing v2-to-v1
resolved semantics. A separate current policy approves **all** baseline paths,
unchanged/deleted included, and explicit additions/absent candidates. Source lists
control source selection, not received self-permission; there is no semantic secret
scanner. Digests are correlations, not authentication or consent.

The bare closed WorkspaceReceipt requires every field. Trusted local ACK asserts
that the original sender observed that exact receipt **and known zero exit**, not
that JSON parsed or a ready marker exists. A complete validated historical Send
review supplies `Plan.Root`, whose path must equal `Profile.Remote.Root`; its identity
never comes from capture Header. Send review is not Send completion. Actual retained
baseline metadata validates receipt, operation/workspace/incarnation, digest/counts,
source reference and checkout proof; its handle is closed before constructing a peer.

Collect config's machine exactly asserts the selected alias. Peer identity binds
resolved profile, alias/family/root, SSH path/digest, expected collect-helper path/digest,
WorkDir/HomeDir/auth socket, fixed options/environment and bounds. Fresh Identity
checks the local pin; expected remote helper digest is configured provenance, **not
remote attestation**. Known qualified tools/helpers are explicit prerequisites, never
auto-installed. HomeDir may be an ancestor of protected roots and is not OpenSSH's
configuration root. Trusted normal SSH config/hooks/dependencies may execute programs.
See [shared SSH safety](handoff-sshpeer.md#environment-and-trusted-configuration).

## Data Flow

1. **Offline:** read/reload only explicit local evidence and current policy. Check
   physical spelling/disjointness without proving root availability. No retained
   baseline, executable pin inspection, peer, SSH, source bytes or recovery creation.
   Returned collection/counts stay unknown. CaptureID defaults once and is explicitly
   reused; it differs from operation/workspace/incarnation.
2. **Approved review:** validate exact preview confirmation and both ACKs, snapshot
   validated inputs, open baseline metadata and close it, then construct a collect
   peer. Capabilities and intent review are two SSH controls, each 30 seconds within
   90 seconds overall. Helper review echoes full intent data/correlations, opens no
   source/root, and cannot prove current workspace availability or native acceptance.
3. **Approved capture:** validate full saved outer review/digest, both ACKs and
   quiescence; reload and bind fresh inputs, baseline/current policy/receipt/root.
   Public Mac arm64 gate precedes recovery. Before peer construction/controls/start,
   require private owned physical root/ancestors, native physical APFS/HFS proof,
   >=2 GiB sampled free space, absent `collect-<CaptureID>` and `capture-<CaptureID>`,
   and root-entry count **below 128**. Preflight uses Retain's descriptor privacy proof,
   reads names only, creates nothing, closes all handles and never repairs/adopts.
   WorkDir/recovery/profile protected roots are disjoint; current physical spelling
   is checked again. Identity must match **before** fresh controls; capabilities and
   helper review must match again before `StartCapture`. Root preflight repeats before
   start and retention. The outer 15-minute budget includes baseline/preflight,
   controls/capture/recovery; nested capture deadlines cannot extend it.
4. **Streaming adaptation:** upload the exact complete bounded Intent concurrently
   with output reads, then half-close stdin. No stdout/full-body buffering, disk spool
   or body re-encoding. `OpenTransfer` validates Header against independently expected
   identities, current approval and Collection, then validates nested transfer metadata.
   It records **only original bounded magic/length/manifest prefix bytes** using exact
   reads and replays via `io.MultiReader(prefix, input)` to unchanged Retain. No body
   read-ahead or byte loss; Retain still verifies every body/hash/size/terminal/EOF.
5. **Completion and recovery:** Retain owns input Close on every path. Only successful
   stream completion and the barrier below permit `ready.json` publication. Then the
   existing checkout lineage/affected-path review runs. Verified receipt survives local
    conflict/unknown; dirty unrelated files and source index are preserved. Collect has no apply,
   retry, adopt, resume, cleanup/delete or baseline advancement is implemented.

### Producer completion is a publication barrier

An apparently complete body/terminal frame alone cannot produce RetainReady. The
adapted input's **Close** must establish all of:

- actual **raw stdout EOF**, not merely replay-prefix exhaustion or a limit's fake EOF;
- successful complete Intent upload and successful stdin half-close;
- successful stdout close and known zero Wait result;
- successful bounded stderr drain/launcher cleanup and joined launcher/wrapper I/O;
- no context cancellation/deadline or sticky I/O error, with upload and cancellation
  watcher workers joined before returning success.

The session wrappers preserve late write/read/close failures and join active wrapper
operations after raw Wait. Wait never discards unread stdout. Abort interrupts owned
local handles/process group and joins workers even after caller cancellation. It
proves local SSH cleanup, **not remote death or rollback**. Arbitrary kernel blocking
I/O and escaped descendants remain cooperative ownership limits. The standalone
native helper's fixed two-second cancellation grace is unchanged.

## Edge Cases

- Collect controls allow **128 KiB**, not the legacy helper's 64 KiB. Capture wire cap
  is `1 GiB + MaxHeaderBytes + MaxManifestBytes + 4096`, covering both metadata layers
  and framing as well as payload. Overflow probes fail with an error, never fake EOF.
- Complete valid bytes followed by exit 7, SSH 255, watchdog 124, unknown exit,
  diagnostic overflow, late input/output close failure or cancellation cannot publish
  readiness. Producer completion is separate from byte consistency.
- Existing namespaces or 128 root entries refuse before peer controls/start; no
  eviction, repair or namespace adoption. Retain rechecks admission before creation.
- Retention failures may preserve `partial` or `publication_unknown`. Post-publication
  uncertainty stays monotonic. Verified recovery remains on conflicts/local unknown;
  failed CLI JSON delivery cannot erase it or imply clean success. The
  [local recovery contract](handoff-collect.md) owns receipt layout/dispositions/privacy.
- Helper metadata `native_accepted: false` opens no gate. Bare ACK assertions are not
  policy/qualification workarounds. Quiescence and sampling are not atomic snapshots,
  authentication or hostile-same-user containment.

## Example usage

See the [three-phase guide](../guides/ssh-collect.md#example-usage). The saved full
remote review's outer digest is capture consent; helper intent digest is internal
capture correlation, and historical Send review is neither completion nor that consent.

### Evidence and remaining validation

Owned digest-pinned fake SSH client fixtures compose the real collect helper/producer
and unchanged Retain, including 96 KiB payload, conflict preservation and valid bytes
followed by bad exit without Ready. Opener, storage and lineage proof are synthetic:
not real Start, qualified Send, native execution or live SSH topology. Handoff/helper/
CLI regressions, targeted collect/sshpeer/remotecollect/CLI race and vet checks, and
all-package compile checks pass. Darwin arm64, Intel unsupported-path, and Linux
arm64 compile-only checks pass as well. Those results do not qualify native
ACL/observer/transport/platform runtime, a live SSH topology or end-to-end usability.

## Related files

- [Remote CLI](../../cmd/ygg/handoff_collect_remote.go) · [Local dispatch](../../cmd/ygg/handoff_collect.go)
- [Inputs/config](../../internal/handoff/collect/remote_inputs.go) · [Preview](../../internal/handoff/collect/remote_preview.go)
- [Review/baseline](../../internal/handoff/collect/remote_review.go) · [Recovery](../../internal/handoff/collect/remote_recover.go)
- [Stream ownership](../../internal/handoff/collect/remote_stream.go) · [Read-only preflight](../../internal/handoff/collect/recovery_preflight_posix.go)
- [Collect peer](../../internal/handoff/sshpeer/collect.go) · [Controls](../../internal/handoff/sshpeer/collect_control.go) · [Session](../../internal/handoff/sshpeer/collect_session.go)
- [OpenTransfer](../../internal/handoff/remotecollect/wire.go) · [Owned integration fixtures](../../internal/handoff/collect/remote_integration_linux_test.go)
- [Producer protocol](handoff-remote-collect.md) · [Recovery/privacy](handoff-collect.md) · [Remaining plan](../plans/remote-handoff.md)

[Architecture index](index.md) · [Documentation index](../index.md)
