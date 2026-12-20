# Protected worktree removal

## Overview

Public strict saved-plan CLI/JSON removal calls `Engine.applyRemoval`, which
captures a full-scope operator-quiescence proof outside leases before handing a frozen
review to `Ledger.applyProtectedRemoval` under a healthy owner. Public preview uses
the same protected review. Checkpoint `reviewed_public_workflow` advertises removal
apply, not host execution, automatic resume or general cleanup.

The only deletion effect is one `git worktree remove [--force] -- <reviewed-path>`
through the existing owned-group runner. There is no branch deletion, unlock,
double force, reset, prune or `RemoveAll` fallback. The explicit
[`recover_leftover` remove mode](worktree-leftover-recovery.md) admits only
settled-create provenance for a still-Git-registered linked target, not generic
unregistered or de-registered orphan cleanup.
Runtime stopping/closing is not part of removal.

## API / Interfaces

### Review, authority and result

`protectedRemovalReview` binds canonical original intent and a digested plan:
source, repository/inventory, target path/ref, **current branch/HEAD**, parent
path/identity, force, mode and target-bound quiescence acknowledgement. It also pins:

- registry/checkout/creation-operation IDs and creation intent/plan digests;
- creation-parent revision, physical receipt identity digest and exact-byte digest;
- full metadata scope, protection and host digests, target-root identity, and
  ordinary-loss dirty/count/digest evidence.

Current branch/HEAD may differ from creation facts without changing the registered
physical incarnation. Registry provenance still refers to the original creation.
Normal removal admission requires a current exact non-retired registration and
eligible completed unmanaged create parent: known Git success, original initialized **or positively
absent** consent, matching data/state execution roots and healthy attachment
evidence. Main/bare/locked/prunable/unavailable, nested or protected-root-overlapping
targets refuse. The selected source must survive outside the target.

Metadata-only adoption grants no deletion authority: main checkouts and adopted
linked checkouts remain ineligible for normal removal. `recover_leftover` instead
requires the original pending/unknown create, its durable `settled_create` witness
and original private consent. It covers pre-registry and published/pre-create-ACK
cuts, not registration parents or arbitrary unknown Git history.

The Engine supplies process-local `frozenRemovalAuthority`, not serialized
operator permission or a synthetic `closed`/`unbound` witness. The legacy
`removalHostChecker` shape remains internal; it cannot override all-history fences
or restore a production provider route. See [guard details](worktree-removal-guards.md).

### Full-scope operator-quiescence proof

`captureRemovalBridge` joins the exact registry, creation parent, root and retained
host history. `collectRemovalAuthority` performs no adapter/network calls and
creates no host observations. Known successful or unresolved history refuses;
validated settled failed/no-effect history permits only the host component.
The capture is rechecked around proof collection before a store session or owner
is used for fresh protected review.

The process-local frozen authority hashes namespace, operation/intent, target/root,
full joined receipt scope and inventory revision. Apply collects it again
outside leases, requires the identical reviewed result, acquires ownership and
uses that frozen digest under owner/private leases. `CheckRemoval` on the frozen
object refuses to emit a host witness; its separate internal check validates the
exact local request and digest.

**No blocking retained host history permits `operator_quiescent` review.** This is
an explicit operator assertion with runtime visibility **unverified**, not a host
closure attestation or proof of no writers. **Known successful or unresolved host
history blocks removal forever with this binary.** No closure executor remains;
force, quiescence acknowledgement or provider absence cannot clear it. Complete
validated settled failed/no-effect history is not itself a binding block, but every
native guard still applies. No stop/close authority follows from receipts, opaque
runtime IDs or the proof. Host execution and fresh registration are retired.

`protectedRemovalResult.Receipt` is the **last confirmed publication**, not a
speculative ACK. `ObservedGit`, `TargetAbsent` and `RegistryRetired` are separate
evidence flags, not live authority or claims about the current filesystem.
Historical replay derives `RegistryRetired` from the current exact registry entry,
not receipt phase success; it does not reobserve target absence or rerun Git.

### Typed receipt and compatibility

`Receipt.Removal` is an optional version-1 metadata extension. When present, **all
16 fields are required**, including meaningful false/zero observations:

```text
version                 registry_id              checkout_id
creation_operation_id   creation_intent_digest   creation_plan_digest
parent_revision         parent_identity_digest   parent_receipt_digest
review_scope_digest     target_root_identity     protection_digest
host_digest             loss_digest              dirty
loss_entries
```

Leftover recovery additionally requires `settled_create_digest` in this typed
evidence and its matching origin in `RemoveParams`; the ordinary shape above stays
unchanged. Its child ACK is followed by permanent `origin.leftover_recovery` proof.
Only the validated origin/child/tombstone join releases logical fences; interrupted
proof publication retains them without automatic repair.

These are immutable admission evidence, not deletion permission. The receipt copies
the original attachment consent. Its top-level creation-ownership fields
`RegistryID`, `ProposedCheckoutID`, `CheckoutID` and `CheckoutRef` stay empty:
the referenced checkout belongs to the creation parent, not the removal operation.
Attachment stays `not_attempted`, setup `not_requested`, presentation
`not_attempted`; no attachment effects, managed binding or reconciliation slot is
fabricated for removal.

Fresh typed transitions require the exact reviewed parent revision, physical
identity and bytes. Historical relation decoding allows later parent revisions,
parent reconciliation references and retired entries without probing the old
target. An earlier failed removal remains readable after a later retirement.
Successful removal history requires a tombstone. Generic phase mutation APIs reject
typed removal; generic preparation can return history but cannot mint typed removal
evidence. Legacy unbound `remove` metadata remains metadata only, never executor
permission.

There is **no schema-version bump**: this is unreleased v1 compatibility work.
Older strict readers reject the new field. Do not strip evidence, migrate bytes or
delete metadata to force a downgrade. Existing record/root/count/byte budgets are
unchanged. Retirement and full ACK update reserved slots even at admission capacity;
they do not add another record or root reservation.

## Data Flow

After lease-free operator-proof collection, one owner mutex covers guards, publications,
the Git effect and ACK. Apply uses one
120-second parent context and one shared store session, preserving earlier
cancellation and cumulative budgets. No `Capture`, fresh private approval,
attachment or private lease occurs. The existing 16,384 aggregate work cap, 64 KiB
config bound and other [store limits](worktree-attachment.md#operational-bounds)
are unchanged.

1. Canonicalize original intent and look up its operation UUID first. Exact typed
   history returns stored metadata **before** fresh target, store, host, defaults
   or capacity checks. Changed intent conflicts. Prepared, pending, uncertain and
   retired-but-unacknowledged history never resumes.
   A pristine typed prepared receipt can instead receive
   [explicit metadata-only abandonment](worktree-prepared-recovery.md) under the
   held healthy owner. This leaves root, registry entry and creation parent untouched,
   with no retirement/deletion, worker ticket or resume; legacy unbound remove and
   started/unknown records are ineligible. Exact original replay remains historical.
2. For fresh work, reconstruct the whole review and require exact equality. Recheck
   parent, dirt/index policy, private protection, host, inventory/incarnation, root
   identity and execution roots. Pin `fullDigest` over namespace/pin, registry,
   receipt identities/bytes and managed-hook fence.
3. Publish synchronized `prepared`, then synchronized pending Git (`applying`,
   `PendingPhase: git`, Git `unknown`) and an exact worker ticket. Across these own
   publications, compare the original `externalDigest`, excluding only this own
   receipt, and separately verify its expected physical file. No fresh scan may
   bless unrelated drift as a new baseline after prepared or pending.
4. Immediately before one-shot `Cmd.Start`, revalidate owner, exact pending full
   scope/file, target registration/ref/current branch/HEAD, protection/loss and host,
   then full scope again. Install the exact-target absence permit below; save the
   final protection's `CanonicalDigest()` and target admin path. Only then call
   Start. Revalidate owner immediately afterward, even if Git already removed root.
5. Require positively owned Git exit 0, direct-child reaping and known output/group
   cleanup. Rediscover from the surviving source: neither old path nor checkout ref
   may remain in inventory. Require `Lstat` ENOENT for root and captured admin path,
   and the reviewed branch ref, if any, still at the reviewed commit.
6. Call `CheckRemovalSurvivors(source, dataRoot, originalConsent,
   expectedCanonicalDigest)` with the **final pre-Start** witness. Recheck full
   metadata scope/file. Commit only the one captured root's absence and clear its
   permit; every other ancestor remains pinned.
7. Recheck unchanged pending scope, then CAS the exact registry file: increment
   revision and retire only the exact target entry. Before ACK, compare `restDigest`
   (excluding only own receipt and the intentionally replaced registry), exact
   pending file, new registry file identity/bytes and exact expected tombstone
   revision/flag. All remaining metadata must match the original baseline.
8. Recheck root and admin ENOENT after tombstoning, then CAS the pending receipt to
   Git `succeeded`, `complete`, with no pending phase. Retirement and ACK are separate
   synchronized publications, not one filesystem transaction.

### Exact expected-absence permit

The permit is process-local validation evidence, **not deletion authority**. It is
installed only after synchronized typed pending evidence and every final guard,
immediately before Start. Installation requires the original captured root still
present with its exact identity, strict ancestors and no captured descendant below
the target; protected source/common/namespace/data/state roots cannot overlap it.

While active, it binds the pending typed receipt, operation, worker epoch, target
path/root identity and checkout ref. Only **the exact captured target's ENOENT** is
accepted. A still-present target must retain the original identity. There is no
prefix/subtree skip; replacements, other ancestor loss and control drift refuse.
Positive qualification commits exactly one ancestor-map key and clears the permit.

## Edge Cases

### Survivors must match the pre-Git baseline

`RemovalProtection.CanonicalDigest()` is source-independent: original consent plus
canonical mapping metadata, including sorted directory descendants. The required
four-argument survivor API compares this pre-Git baseline with two consistent
post-Git scans from the surviving source. It must not bless a fresh pair of scans
as the original baseline. Detached source copies do not prove canonical survival.

A same-bytes/new-inode canonical replacement or deleted canonical directory child
after Git yields unknown private survival, with no retirement or success ACK.
Witnesses contain identities/modes/sizes/times/link metadata, not private bodies.
They do not prove hostile byte integrity, atomic exclusion of external writers or
hostile-filesystem confinement.

### Failure, interruption and replay

- Proven failed Start may revoke a permit only while the original root and all
  strict ancestors still exist unchanged. A failed-no-start ACK additionally
  requires no active permit, original target identity and a non-retired exact
  registry entry. It cannot clear an absent-target or retired fence.
- Any started nonzero/unknown outcome stays pending/uncertain, not a known no-effect
  failure. Cleanup/source-scope uncertainty poisons ownership and may retain the
  common writer fence. No automatic resume, cleanup or owner recovery is supplied;
  failed publication leaves the last confirmed receipt visible.
- Pending receipt plus retired registry is valid interruption evidence. Replaying
  that UUID never repeats deletion, even without success ACK. Reappearance of root
  or admin after tombstoning prevents success and any further deletion; a new root
  is preserved, not adopted as the old checkout.
- Ordinary reviewed dirty loss requires explicit force. Unsupported ignored or
  collapsed directory loss, nested repositories, index flags/stages, filters or
  encodings still refuse force; [guard policy](worktree-removal-guards.md) is unchanged.

The runner reuses [cooperative owned-group cancellation](worktree-create.md#cooperative-owned-group-cancellation)
and signals only owned processes/self-group through its established TERM/KILL
contract. It is not universal descendant containment or a sandbox. Logs, private
bodies and PID-derived authority are not persisted.

### Validation boundary

Synthetic removal and actual CLI fixtures exercise the effect boundary,
not a production host. Earlier checkpoint checks are historical, not latest-source
qualification. Cross-compilation is not native execution. Commands,
completed results, timeouts, in-progress race/cross-target checks and cleanup
evidence remain in the canonical ticket, not a blanket green claim or second ledger
here. See also the [host validation boundary](worktree-host-presentation.md#validation-boundary) and
[prepared-recovery validation boundary](worktree-prepared-recovery.md#validation-boundary).

Unknown Git/attachment resolution, owner recovery,
broader managed cases, native macOS, minimum-Go qualification and full ARC-0047
acceptance remain outstanding. Current Linux validation and remaining limits are
[main-owned](../index.md). No installed,
native macOS or minimum-Go acceptance is established. Current host-cleanup
six-package full-check/race gates and Darwin arm64 CLI/core/UI/store compile-only
checks passed in the main owner's run, including actual native removal after
validated settled failed/no-effect history. See
[current validation](../index.md#current-host-cleanup-validation); human/installed
acceptance and full ARC-0047/0048 completion remain unqualified. This documentation update
runs no tests or builds and changes no installation or user store.

## Example usage

From a surviving source, preview `worktree remove --path PATH --checkout-ref REF
--quiescent --operation-id UUID --json`, then save and review the whole response.
Only after reviewing disclosed loss and ensuring writer quiescence, explicitly
apply `worktree remove --plan-file FILE --operation-id UUID --apply --json` using
the same roots. This **deletes the reviewed registered linked checkout**; it does
not delete branch refs or canonical private data. Success retires one registry
entry and ACKs its receipt. Original replay returns history without deletion.
For the separate settled-create case, use the
[leftover recovery example](worktree-leftover-recovery.md#example-usage).
Witness-less or de-registered orphan leftovers remain unsupported. No-host operation
has the explicitly unverified runtime boundary above, not synthetic closure proof.

## Related files

- [`removal_bridge.go`](../../internal/worktree/removal_bridge.go): Engine wrapper, full-scope operator proof and retained-history fences.
- [`public_workflow.go`](../../internal/worktree/public_workflow.go): strict public preview/apply and historical replay.
- [`removal.go`](../../internal/worktree/removal.go): coordinator and Git effect.
- [`removal_state.go`](../../internal/worktree/removal_state.go): typed evidence, parent witnesses and CAS transitions.
- [`ownership_removal.go`](../../internal/worktree/ownership_removal.go): exact absence permit lifecycle.
- [`removal_admission.go`](../../internal/worktree/removal_admission.go) and [`removal_review.go`](../../internal/worktree/removal_review.go): review, loss and host guards.
- [`attachment_retry_scope.go`](../../internal/worktree/attachment_retry_scope.go): full/external/rest scope witnesses.
- [`receipts.go`](../../internal/worktree/receipts.go) and [`registry.go`](../../internal/worktree/registry.go): strict decoding and cross-kind relations.
- [`internal/store/removal_guard.go`](../../internal/store/removal_guard.go): protection and pre-Git survivor baseline.
- [`removal_test.go`](../../internal/worktree/removal_test.go): real owned-Git usage and failure-boundary fixtures.
- [Ownership](worktree-ownership.md), [creation](worktree-create.md), [attachment](worktree-attachment.md) and [public checkpoint](worktree-checkpoint.md).

[Architecture index](index.md)
