# Held-root create-only workspace staging

## Implemented boundary and authority

`destination.Stage(ctx, admission, manifest, approval, stream)` adds a separate
write stage to [Linux destination admission](handoff-destination.md). It consumes
the held admission on **every attempt**, including invalid input, and never creates
anything from read-only consent alone. Fresh trusted local `StageApproval` must
explicitly confirm writes and quiescence, exact reviewed root/full manifest digest,
destination policy digest and separate `StagingPolicyDigest()`.

No approval decoder accepts peer data. Equality cannot establish consent provenance,
external configuration freshness or later revocation; the caller owns those controls.
The manifest binds operation/workspace/incarnation and source policy. The complete
[framed header](handoff-transfer.md) must match admitted intent before any mkdir or
payload read. Received absolute paths or historical markers never choose a root.

The original descriptor/ancestor chain survives admission. A private fingerprint of
filesystem identity, geometry, flags/units and selected topology must agree across
admission, precreation and prereadiness samples; capacity counters are separate.
Resources are freshly checked before creation and before publication. The latter
requires the full conservative envelope **in addition to already allocated staging**,
so a fully written tree can still be refused and retained.

The [helper's explicit receive command](handoff-receive.md) now uses this stage;
SSH and automatic Start/send transport are not wired. Capabilities advertise Linux
candidate availability with native qualification outstanding, never source apply.
Only Linux amd64/arm64 with the existing narrow
XFS/internal-log/zero-realtime or [singleton Btrfs](handoff-btrfs.md) direct-PCIe-NVMe
profiles are code candidates. Ext4/noncandidate layouts still refuse; positive
native topology and actual operator compatibility remain unqualified. Synthetic
tests select private fixed-per-call observations, never a runtime proof override.

## New workspace and durable intent

The selected root must already exist privately. Staging exclusively creates only
`workspace-<approved workspace UUID>`. Any existing object refuses; no adoption,
overwrite, replay, automatic resume, rollback or cleanup is attempted.

```text
workspace-UUID/
  intent.json
  manifest.json
  source/                  # exact manifested tree only
  verified.json
  .ready-staging.json       # private prepublication record; removed on success
  ready.json
```

All new directories are owner-only `0700`. Files are owner-only `0600`, or exactly
`0700` for manifested executable intent after byte verification. File metadata is
synced after final chmod. Creation modes affected by restrictive umask normalize
through owned file descriptors or refuse; process-global umask is never changed.
Existing roots/files are never chmodded. ACL/xattr/general Unix-mode preservation is
not promised, and no received source code is imported or executed.

`intent.json` records a fixed bounded intent schema: contract, operation/workspace/
incarnation, manifest, source-policy, destination-policy and staging-policy digests.
`manifest.json` holds the canonical complete Export. Both records must write/sync/
close successfully, followed by namespace and root directory sync, **before any
source-file bytes are written**. Later failures retain whatever owned evidence
exists, including an empty namespace after an early open/sync failure.

Intermediate directories may be reused only if this attempt created and recorded
them. `EEXIST` never grants adoption. New regular files use exclusive/no-follow
creation; no whole-tree synchronization, deletion or archive extraction is involved.

## Stream and complete-tree verification

Each source file is streamed in manifest order with actual size/hash verification.
The terminal frame **and actual EOF** must validate before transfer is marked
verified. Caller owns interruption/closure of the input; context checks do not make
arbitrary blocking I/O universally interruptible. This library is not the helper's
watchdog-managed receive command.

Creation-time records pin device/inode/mount ID, type, UID/GID and exact permission
bits. Regular-file records also pin link count, size and nanosecond mtime/ctime after
writing/chmod/sync; atime is ignored. Equal-content replacements do not inherit
identity. Directory timestamps are not frozen while children are created.

One bounded manifest trie guides exact descriptor-relative enumeration: reject
missing, extra, duplicate or unexpected names, modes, links, types and mount crossings.
Leaf metadata is first opened with `O_PATH|O_NOFOLLOW`; only the held validated inode
is reopened through this process's trusted procfs FD directory for bytes. A mutable
source pathname is never data-opened. Full retained reads check expected size plus
one detection byte, exact EOF, hash and before/after/named metadata. Directories sync
bottom-up, followed by a final metadata/name-membership sweep.

Source/control files must be single-link. Every control record is reread against
its creation identity and exact locally generated bytes, not merely trusted because
it parses. Namespace membership is checked against its phase-specific allowlist.
`verified.json` records completed stream/tree verification, not publication success.
The named namespace/source bindings and absolute root chain must still agree with
held descriptors before publication and again before acknowledgement.

Existing manifest limits and the20,000 implied-directory cap remain. Verification
holds descriptors along the active path, not per inventory item; staging-owned
descriptors are bounded by path depth plus fixed allowance (at most144), independent
of caller-owned transport/other-process descriptors. Payload buffering reuses64KiB;
manifest/control data and identity/trie tables have separate bounded allocations.

## Publication and outcome semantics

The path-free `WorkspaceReceipt` (`ygg.handoff.workspace-receipt.v1`, version1)
contains operation/workspace/incarnation, source/manifest/destination/staging policy
digests, verified file/byte counts and `receiver_ready` disposition.

Readiness is created under `.ready-staging.json`, synced/closed, reread against exact
bytes/identity and namespace-synced. A create-only hard link publishes `ready.json`.
Only this transition may temporarily have two links to one inode: stage-one-link,
stage+ready same-inode/two-links, then ready-one-link after unlinking only the owned
staging name. Identity/size/mode/mtime remain bound; ctime/link count changes are
allowed only for these explicit transitions. No `ready.json` rollback is attempted.

After linking, the final namespace sync, retained records/tree checks, named/held
bindings, root revalidation, all owned closes and cancellation checks must succeed
before returning an acknowledged receipt. **Every reported post-link failure** is
`ErrPublication`, `publication_unknown` / `visible_unconfirmed`, with no returned
receipt. This includes failed close or cancellation during final close. A complete
visible marker alone is not durable success, permission to retry or proof of an ACK.

`StageResult` preserves independent creation, transfer and publication observations:

| Disposition | Meaning |
| --- | --- |
| `refused` | No new namespace created; no readiness receipt. |
| `existing_workspace` | Existing namespace refused without touching/adopting it. |
| `partial` | A new namespace was created and retained; later work failed before publication. Transfer may independently be verified. |
| `publication_unknown` | Link publication occurred but completion/acknowledgement is unconfirmed; retain all evidence. |
| `receiver_ready` | Receiver locally verified/published and acknowledged completion through required cleanup. |

The returned receipt establishes no fact about whether a sender observed it. Lost,
missing or truncated future transport responses remain sender-unknown. Neither syncs
nor sampled revalidation are a hardware-independent power-loss transaction, atomic
multi-file snapshot or hostile-same-user/privileged-mount sandbox. Cooperating source,
configuration and administrative writers must remain quiescent; mutation after final
samples is not excluded. Ready source is subsequently editable only under the later
workspace workflow; immutable baseline identity does not silently advance.

## Verification and remaining gates

Owned TypeScript/Python fixtures exercise full staging, zero/empty/executable/deep
trees, exact controls, stale grants/root/backing identity, malformed/truncated/extra
streams, replacements/tampering/unsafe links, independent transfer/tree states,
I/O/durability faults and monotonic post-link uncertainty. Tests use private backing
observations and only their own procfs FD links for pinned fixture reads; no native
disk topology, raw device, real source repository or application program is accessed.
Linux focused/race/vet pass; Linux arm64 native code and Darwin unsupported code
cross-compile only. Existing native Mac capture evidence is not staging evidence.

Helper receive/strict-receipt integration and retained-payload sender admission now
exist under their [separate contract](handoff-receive.md). A [review-only coordinator](handoff-coordinator.md)
now tests synthetic transfer composition; its public effect gate remains closed.
Native/tool/transport qualification and operator-required filesystem
support (including Btrfs if selected), actual source/profile consent, SSH, Collect and
final human roundtrip acceptance remain separate. No install or completed Mac disk
fixture loop is repeated by this stage.

[Architecture index](index.md) · [Destination admission](handoff-destination.md) ·
[Remote handoff plan](../plans/remote-handoff.md)
