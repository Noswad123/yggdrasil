# Bounded guarded attachment

## Overview

This seam supports reviewed creation through public saved-plan CLI/JSON apply.
No production host adapters are configured. Existing private-file `attach`, track/history
and legacy ordinary-Git hooks keep their nil-policy implementation and semantics;
they are not silently reclassified as deadline-qualified guarded operations.

This page describes the primitives and receipt-coordinated creation/retry path.
The Git UI's separate [reviewed Attach workflow](git-ui.md#reviewed-attachment)
adds frozen target/effect authority and explicitly reviewed lifecycle initialization,
without inventing a durable attachment receipt. It has a separately selected Apply
work allowance; it does not change the default session bounds below.

## API / Interfaces

`store.NewAttachmentSession(ctx)` provides synchronous `Capture`, `Validate` and
`Attach` calls. One session shares the parent deadline and aggregate acquisition/
traversal/probe budgets across the whole internal creation attempt. `Close` cancels
the context; callers must wait for an in-flight call to return before artifact teardown.
There is no abandoned background worker used to simulate a timeout.

The same session also exposes [read-only protected-removal and survivor checks](worktree-removal-guards.md)
using original consent, without capture, attachment, private leases or writes.
These feed public protected review and the [removal coordinator](worktree-removal.md).
`CheckRemovalSurvivors(source, dataRoot, originalConsent, expectedCanonicalDigest)`
requires all four arguments: the final pre-Start `RemovalProtection.CanonicalDigest()`
must match two post-Git scans. A fresh post-Git baseline is not survival evidence.

Capture targets only the selected repository's hashed store. It reads bounded
configuration and metadata, never mapped file values or history contents. Admission
uses previously approved allowlisting as authority, not a new per-mapping permission
system. The descriptor contains version, initialized/absent status, scope/common
physical identity, ancestry digest, control-directory identities, exact configuration
file identity/hash and mapping count. It contains no mapping names or values and is
not an authentication credential.

The coordinator stores that descriptor as immutable admission evidence before Git,
separately from original-intent replay identity. A same-key historical replay returns
stored evidence before any current store capture; it cannot silently expand consent.
Old receipts without a descriptor do not acquire one merely by being replayed.

Supported configuration is explicitly shaped v1 or v2, with required arrays and
common identity. Unknown/duplicate/case-alias fields, nulls, lossy Unicode, unsupported
versions and excessive acquisition refuse without overwriting/migrating bytes.
The pure closed/lossless JSON decoder is shared with the lifecycle protocol; strict
decoding itself is not a substitute for required-field and semantic validation.

## Physical qualification

Capture and attachment rediscover the actual selected Git root, registered context,
admin/backlink and common repository; they do not substitute a target path into an
old source manager. Source common Git and private history Git are separate physical
repositories. Private controls require owned private root modes, regular single-link
configuration files and no-follow reads with descriptor/path checks.

Guarded attachment never executes Git against `private/.git`, even for identity.
Such setup would load configuration includes outside bounded metadata acquisition.
It uses bounded self-contained structural checks, owned `objects`/`refs`, and bounded
`HEAD` metadata instead. It does not certify private-history configuration usability
or qualify legacy snapshot/restore operations. Source-repository Git probes remain
context/output bounded and disable hooks, filters/attributes, fsmonitor and lazy fetch.

Consent rechecks verify exact control identities/configuration and cheap structural
facts. They do not repeatedly traverse every mutable private-data/history subtree.
Full capture/attachment planning still validates bounded structure; target ownership,
conflicts and canonical nodes are refreshed at effect boundaries, including the
relevant canonical mapping under the actual mutation lease.

These are cooperative identity checks, not hostile-ancestor confinement or proof
against malicious same-user changes.

## Data Flow

### Mutation leases and effect accounting

The entire synchronous attachment call runs within the lifecycle common-owner mutex
and exact pending receipt/registry fence. Store code cannot call back into lifecycle
state. Its **short private leases use the same `<store>/lock` as legacy commands**;
each checks captured configuration, control identities, source context and its exact
owned lock instance before changing files. No attempt-wide private lock is claimed,
and no private lease spans a Git subprocess. A change between leases refuses instead
of adopting the newer configuration.

First-party effects include more than symlinks:

- Needed source parent directories are created only after guards and synchronized.
- `info/exclude` acquisition/output is bounded. Only the qualified common/admin Git
  exclude destination is accepted, with bytes/physical identity checked before replace.
- Exclude temporary files count as changes. Staging bytes/inode must still match
  before publication; cleanup removes only the exact created object, not a foreign
  replacement at its name.
- Links are created without overwrite, canonical targets are checked again, and
  affected parent directories are synchronized. Already-correct links are no-ops.

`AttachmentResult` independently reports outcome, `Changed`, `LinksCreated`,
`AlreadyAttached` and `ReleaseHealthy`. Zero links does not imply zero effects.
An error/cancel after changes is unknown/partial, not rollback. A replacement lock
is never removed. Release uncertainty prevents healthy completion even if links are
visible; the lifecycle fence/evidence remains for explicit recovery.

Synchronized receipt evidence does not magically flush unrelated existing source
state. Filesystem calls are cooperatively checked, not forcibly abortable or hard
real-time. No automatic cleanup deletes successful checkout/private data.

## Operational bounds

| Scope | Guarded bound |
| --- | --- |
| Configuration | 64 KiB, at most 128 approved mapping roots, 4 KiB paths |
| Default metadata work | 16,384 aggregate charged observations/comparisons; incremental directory reads, at most 4,096 entries per directory |
| Git probes | 8 MiB per probe, 64 MiB aggregate stdout/stderr, safe fixed errors |
| Excludes | 1 MiB old/result bytes, checked before effects |
| Attempt | 120-second session ceiling bounded by the earlier parent deadline; no new allowance for each validation |

Count/byte/deadline exhaustion refuses, never means unrelated aliases, empty state,
or permission to raise limits implicitly. Existing unbounded APIs remain distinct.

## Managed defer bridge

The bridge is implemented for the internal coordinator; validation evidence is
recorded in the canonical ticket. This does not establish full ticket completion,
native macOS qualification, or installed acceptance.
[Hook installation](../hooks.md) now emits V2 manifests and
wrappers. V1 status/uninstall remain intact, with no implicit upgrade: reviewed,
explicit uninstall/reinstall is required for V2. Internal creation refuses V1 or
an old/incompatible pinned peer, even when the selected store is absent.

### Admission and peer qualification

The attachment session captures the hooks directory identity/mode, exact managed
wrapper/manifest/preserved-original physical identities, digests, modes, and
source/data-root binding. Only an exact V2
binding can be allowed, after executable qualification. Recognized managed hooks
require the **actual native effective** `core.hooksPath` to be unset/default;
configured overrides refuse rather than relying on read probes that mask hooks.

The coordinator invokes the literal pinned executable with source-free arguments
`hook-bridge capabilities --json` and closed stdin. Its closed descriptor is
exactly `{"version":1,"mode":"defer","env_key":"YGGDRASIL_LIFECYCLE_ATTACHMENT_V1"}`.
No-follow executable snapshots bind physical identity and a SHA-256 bytes digest,
with a 64 MiB executable limit. Matching snapshots are required before and after
the three-second capability query; stdout and stderr each have an 8 KiB cap.
A final pre-Git check resnapshots the peer and rechecks native hook configuration
and consent. Old peers, drift, malformed output, timeout, and overflow refuse.

Managed metadata is rechecked with filesystem-only checks at each private mutation
lease. Hooks-parent qualification is shared only within one inspection, never
cached across calls or leases. Removing redundant ancestor checks preserves the
existing **16,384 aggregate work cap**; integration did not raise that allowance.
Neither capability queries nor Git subprocesses overlap a private-store lease.

### Controlled Git and defer-only handling

Read probes scrub inherited lifecycle context; new execution rejects any inherited
context (including case variants), rather than adopting it. Only the native mutation
runner exports one freshly encoded value. The strict unpadded URL-safe base64 JSON
context is limited to 16 KiB and carries source common directory/physical identity,
selected data-root, actual planned target/base, operation UUID, nonce UUID, typed
consent metadata, and the parent deadline (at most 120 seconds, not a new allowance).
Paths are bounded to 4 KiB. Context is correlation/scope metadata, **not permission,
authentication, or a bearer credential**.

For branch events, the V2 wrapper runs the preserved original first with unchanged
stdin/arguments and retains its exit status. Presence of the environment key—even
empty, malformed, expired, or foreign—selects the literal pinned
`hook-bridge defer ... < /dev/null`, never legacy attachment. Only the bridge call
gets closed stdin. The old handler also intercepts presence before private manager
construction. With the key absent, ordinary Git retains unchanged legacy `Attach`.

The defer handler strictly validates context and typed consent scope, source common
physical identity, selected data-root, actual Git-registered target and base commit,
and hook arguments. Discovery is bounded by three seconds and the parent deadline.
It then no-ops: it never constructs a private `Manager`, reads private configuration,
acquires a private lock, writes excludes, or attaches. Invalid context refuses without
fallback. There is no ACK IPC requirement; only the parent performs the original
session's guarded `Attach` after known Git success and target/receipt qualification.

Receipts persist only `managed_hook_digest` for this binding as immutable historical
evidence, not fresh execution permission. Environment context, raw managed metadata
contents, and private values are not persisted. Existing metadata-only attachment
consent remains separate admission evidence; replay cannot refresh either authority.

## Edge Cases

The coordinator holds the existing `.ygg-post-checkout.lock` installer fence across
Git and retains it on unconfirmed Git completion. This is cooperative coordination,
not discovery of every copied wrapper or manual `ygg attach`. Arbitrary native
hooks/filters remain trusted and unsandboxed; original-hook failure is not proof
Git had no effects and does not authorize attachment.

Lifecycle Git implements [cooperative owned-group cancellation](worktree-create.md#cooperative-owned-group-cancellation),
not a sandbox or universal descendant proof. Healthy normal release preserves
ordinary Git hook background semantics; cancellation/uncertainty still blocks
attachment and retains pending-Git fences. Arbitrary normal-exit descendant proof
is not an additional public gate.

Separate public saved-plan [observation-only reconciliation](worktree-reconciliation.md) and
[attachment-only retry](worktree-attachment-retry.md) exist. Retry
uses original initialized consent only for explicit clean, healthy no-effect
failures; managed/nil/partial retry and positive/unknown-phase reconciliation or
owner recovery remain outside this seam. [Protected removal](worktree-removal.md)
has public saved-plan routing and a full-scope operator-quiescence proof, not
synthetic host closure. Host execution/reconciliation publication is retired;
retained success/unresolved history remains fenced, and no Git/attachment
uncertainty is resolved by host-history inspection.
Historical checkpoint evidence: Linux actual-binary fixtures, full `make check`
and instrumented race checks passed before the latest public wiring;
Darwin arm64 cross-builds were compile-only. For current Linux qualification and
remaining acceptance limits, see the [documentation status](../index.md) and
[removal validation boundary](worktree-removal.md#validation-boundary). This does not
claim minimum Go 1.23 validation or native macOS runtime acceptance. Darwin remains an enabled,
compile-gated source target. Windows is unsupported.
Nothing here installs an executable, changes live configuration, touches a user
store, or establishes installed acceptance. Validation evidence belongs in the
canonical ticket, maintained by the main task owner.

## Example usage

`ygg hook-bridge capabilities --json` is the source-free descriptor query, not an
attachment command. Do not manufacture lifecycle context to authorize effects;
only the reviewed workflow supplies it. For ordinary opt-in Git attachment and
reviewed installation/removal examples, see [hooks](../hooks.md#example-usage).

## Related files

- [`internal/hookbridge/protocol.go`](../../internal/hookbridge/protocol.go): context, descriptor, and scrubbing.
- [`cmd/ygg/hook_bridge.go`](../../cmd/ygg/hook_bridge.go): defer-only validation.
- [`cmd/ygg/hooks.go`](../../cmd/ygg/hooks.go): legacy-handler presence interception.
- [`internal/store/managed_hook.go`](../../internal/store/managed_hook.go): exact filesystem binding.
- [`internal/worktree/hook_peer.go`](../../internal/worktree/hook_peer.go): pinned peer and native hooks configuration.
- [`internal/worktree/attachment.go`](../../internal/worktree/attachment.go): session approval and parent attachment.
- [Internal creation](worktree-create.md) and [public checkpoint](worktree-checkpoint.md).
