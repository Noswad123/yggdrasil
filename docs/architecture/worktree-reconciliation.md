# Observation-only worktree reconciliation

## Overview

This slice records **observations only** for an existing create receipt. It does
not resolve phases, retry effects, adopt a checkout, read private-store
configuration, or authorize Git/attachment execution. Public `operation.reconcile`
with mode `observe` exposes read-only preview and strict saved-plan apply with the
original operation UUID and distinct explicit AttemptID. The Engine acquires the
healthy owner; the Ledger method below publishes only the latest observation slot.

The current checkpoint is `reviewed_public_workflow`. The separate
[attachment-only retry](worktree-attachment-retry.md) is limited to clean,
healthy failed attachment with original consent; reconciliation does not grant it
authority. Separate [protected removal](worktree-removal.md) has public saved-plan
routing. Unknown Git/attachment resolution, broader/managed attachment retry,
owner recovery and native macOS qualification remain
outstanding; this is not full lifecycle delivery.
Mode `host` is retired: new requests refuse `action_unavailable` before effects.
Only exact valid [legacy host proof replay](worktree-host-presentation.md) remains
read-only; no new positive settlement proof is published.

## API / Interfaces

- `previewReconciliation(ctx, engine, source, operationID, attemptID)` returns a
  `reconciliationPreview` containing a review and its intent digest. One shared
  ten-second deadline covers at most three coherence attempts. It never calls
  `AcquireOwner` and creates no directories, locks or files. Missing namespace or
  operation is not initialized. Busy/unsafe/unsupported state refuses.
- `(*Ledger).applyReconciliation(ctx, preview)` has a ten-second context and runs
  under the existing owner mutex/fence. It neither acquires ownership nor takes
  over stale owners, breaks locks, initializes state or mints a worker ticket.
- `reconciliationResult` returns stored `Evidence` and a `Historical` flag, not
  a historical full `Receipt` reconstructed from today's parent state.

The version-1 review binds namespace ID, repository ID, operation UUID, original
intent digest, distinct attempt UUID, expected parent revision, hashes of the
parent's physical identity and exact bytes, scope digest, and observation. Its
intent digest uses the `ygg.worktree.reconcile.observe.v1` domain. The review does
not duplicate paths or private bodies; hashes bind the existing metadata.

### Observation vocabulary

| Field | Values and meaning |
| --- | --- |
| `Registry` | `absent`: no registry; `unregistered`: registry exists without this operation's entry; `recorded`: associated entry; `retired`: associated entry remains retired. |
| `Target` | `not_registered`: planned path absent from Git inventory, **not proof of directory absence**; `unavailable`: matching inventory row is unavailable, prunable or bare; `unproven`: available row without stored registration evidence; `replacement`: physical checkout reference differs; `changed`: same reference but branch/HEAD differs from planned branch/base; `matching`: reference, branch and HEAD match. |
| `InventoryDigest` | Raw qualified Git inventory revision from `Discover`, not the registry-composed public inventory revision. |
| `HookFence` | `absent` or `present` for the safely read managed-hook lock; presence is not liveness or authority. Safe legacy empty locks remain acceptable. |

`matching`, `changed` and `replacement` require recorded or retired registry
evidence; `unproven` does not adopt a registration. Retirement is never reversed.
Read-only Git probes use the existing hooks-disabled discovery provider; native
Git metadata/configuration reads are not private-store configuration reads.

## Data Flow

### Preview and fresh publication

1. Normalize roots, observe the existing namespace, qualify the repository and
   capture the create receipt's scope. The scope includes namespace IDs, manifest
   and root-pin physical identities and exact bytes, registry presence/identity,
   a stamp over the registry and **all retained receipts** (identities and bytes),
   and safe managed-hook lock presence/identity/bytes. The common owner lock is
   excluded: preview observes without it; apply must already hold it.
2. Observe Git inventory and classify the planned target against retained registry
   evidence. Re-read scope and namespace; bounded detected drift may restart the
   preview, sharing the original deadline. Other refusals are not effect retries.
3. Fresh apply validates review/hash, parent scope and execution roots before Git.
   It compares the reviewed physical receipt, exact bytes and scope, observes Git,
   then re-reads and compares scope, parent and observation again before saving.
4. The existing secure receipt CAS checks the parent's exact physical identity and
   bytes again **after staging**. Staged identity/bytes, owner validity and durable
   publication retain their existing checks. Same-byte physical replacement is
   stale, not adopted. Uncertain publication can poison and retain the owner fence.

This is **cooperative bounded coherence**, not an atomic transaction with foreign
registry writers during staging, hostile-filesystem confinement, or a global Git
transaction. The post-Git whole-scope comparison and staged parent CAS are separate
fences; CAS does not atomically freeze every other scope file.

Successful publication increments outer `Revision`, sets outer `OwnerEpoch` to
the publishing epoch, and replaces `LatestReconciliation` only. It preserves all
phases, status, pending phase, `WorkerEpoch`, consent, proposed/published checkout
UUIDs, registry association, checkout refs, effects, errors and managed-hook digest.
The changed parent revision/identity makes old worker ACK tickets stale; no
refreshed ticket is returned. Pending-Git and managed-hook fences are **not
cleared**. Healthy `Owner.Close` still removes only its own verified lock instance,
not retained hook fences or stale/foreign locks.

Attachment retry holds the same owner mutex through pending-scope checks,
attachment, post-scope checks and ACK, so reconciliation cannot interleave there.
Later legitimate reconciliation remains valid historical retry-parent evidence,
but cannot refresh an in-flight retry's exact reviewed parent witness.

The separate [prepared-abandonment proof](worktree-prepared-recovery.md) is permanent,
not owned by this replaceable latest slot. Later create-only observations may advance
outer revision/owner/latest evidence while preserving the original proof and its
`AppliedRevision <= current Revision`; they cannot resume or undo abandonment.

### Exact latest-slot replay

At the **Ledger boundary**, an exact match for the latest stored attempt and
intent returns its unchanged record, including `AppliedRevision`,
`PublishingEpoch` and observation, before fresh Git, defaults, execution-root or
admission checks. Owner acquisition still performs normal Git qualification;
the public workflow also selects retained evidence before fresh defaults/effects,
subject to closed request/plan and safe metadata validation.

Replay validates the current owner, receipt, registry/control schemas, retained
receipt relationships and safe hook-lock file. These are safe decoding checks,
not freshness checks against the historical scope. Unknown current metadata still
refuses. Later legitimate phase changes preserve the stored reconciliation record;
replay returns identical historical evidence, not current phases projected into
an old full receipt.

Changed intent under the latest attempt UUID conflicts. A displaced older token
fails its expected revision as stale. There is only one latest slot: reuse of an
evicted UUID with a newly reviewed current parent cannot be detected globally.
Callers must use fresh attempt UUIDs; there is no global attempt log guarantee.

## Edge Cases

### Reserved capacity

The **entire** encoded `latest_reconciliation` field contribution, including its
JSON field framing, is limited to 4 KiB. It occupies part of the existing 8 KiB
result/recovery headroom inside the existing 64 KiB receipt slot. There is no
append log, independent record admission or new capacity budget.

Admission checks a normalized immutable base of at most 56 KiB, ignoring the
reserved slot and current bounded mutable fields. A conservative encoded
lifecycle-growth check reserves the other 4 KiB; every final save still enforces
64 KiB including its newline. Existing-slot reconciliation uses current counts,
not new-record `+1` admission: equality at existing limits remains valid.
The permanent abandonment proof (whole field at most 1,536 bytes) uses this same
reserve. Proof plus fixed 512-byte terminal allowance and ordinary lifecycle growth
are mutually exclusive alternatives within the other 4 KiB, not summed allowances;
see [reserved headroom](worktree-prepared-recovery.md#reserved-headroom).

Logical reservations remain at most 1,000 receipt slots and 64 MiB total,
**including** the fixed 4 MiB registry reservation and control overhead, not
64 MiB plus another registry budget. Active limits remain 128 records/8 MiB.
Combined byte limits can refuse before the count ceiling. These reservations do
not guarantee physical disk space or successful synchronization.

### Receipt compatibility

`latest_reconciliation` is an optional, unreleased extension to `Receipt.version: 1`.
Old receipts omitting it remain valid and are not rewritten by reads. Older strict
readers **reject the new field** fail-closed; this is not transparent downgrade
compatibility or a migration. Do not strip evidence to make older binaries accept it.

### Validation boundary

Historical observation-checkpoint evidence: the canonical ticket records completed
Linux focused/full/race checks and
compile-only Darwin arm64 command, worktree and store test binaries. Those results
are not installed acceptance, native macOS execution, minimum Go 1.23 qualification
or full ticket completion. This page describes the contract rather than duplicating
the ticket's validation ledger. [Latest main-owned status](../index.md) distinguishes
current Linux qualification from those historical results and full acceptance.

## Example usage

Public flow: preview `worktree operation reconcile UUID --mode observe --attempt-id
NEW_UUID --json`, save/review the response, then use `worktree operation reconcile
UUID --plan-file FILE --attempt-id NEW_UUID --apply --json`. Apply writes metadata
only; success does not turn an unknown Git phase into success. Internal schematic:

```text
previewReconciliation(ctx, engine, source, operationUUID, freshAttemptUUID)
    -> review + intent digest; no writes or owner acquisition
alreadyHealthyLedger.applyReconciliation(ctx, reviewedPreview)
    -> Evidence + Historical=false; observation-only parent update
sameLedger.applyReconciliation(ctx, identicalPreview)
    -> identical Evidence + Historical=true; no fresh Git observation
```

Obtaining that healthy ledger is a separate writer operation with normal repository
qualification. This example grants no initialization, lock-breaking or recovery
authority and never resumes Git or attachment.

## Related files

- [`reconciliation.go`](../../internal/worktree/reconciliation.go): review/result schema, replay and observation-only publication.
- [`reconciliation_observe.go`](../../internal/worktree/reconciliation_observe.go): bounded preview, scope and target observations.
- [`receipts.go`](../../internal/worktree/receipts.go): optional slot, validation, admission and phase tickets.
- [`registry.go`](../../internal/worktree/registry.go): whole retained receipt/registry stamp and relationships.
- [`ownership.go`](../../internal/worktree/ownership.go) and [`secureio.go`](../../internal/worktree/secureio.go): healthy owner and physical exact-byte CAS.
- [`reconciliation_test.go`](../../internal/worktree/reconciliation_test.go) and [`reconciliation_observe_test.go`](../../internal/worktree/reconciliation_observe_test.go): internal fixture callers and boundary coverage.
- [Ownership kernel](worktree-ownership.md), [internal creation](worktree-create.md) and [public checkpoint](worktree-checkpoint.md): surrounding authority boundaries.
