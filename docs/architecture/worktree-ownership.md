# Worktree ownership and receipt kernel

## Overview

This kernel persists bounded **operation
metadata**, not private file contents, and performs no Git/attachment/runtime
effects by itself. Public saved-plan apply, replay, retry and reconciliation wrap
this kernel. See the [public protocol](worktree-checkpoint.md) for exposed actions
and the separate [reviewed creator](worktree-create.md) for effect coordination.
The [internal observation-only reconciliation slice](worktree-reconciliation.md)
adds bounded review/latest-slot evidence under an already-held healthy owner,
not phase resolution, effect retry or owner recovery.
The separate [internal attachment-only retry](worktree-attachment-retry.md) uses
typed transitions and retained attempt receipts under that healthy owner; it does
not grant owner recovery; public routing supplies explicit saved-plan admission.
The separate [internal removal coordinator](worktree-removal.md) now adds typed
removal transitions and an exact expected-absence permit under the held owner;
the metadata kernel itself does not execute Git.
The [internal prepared-abandonment checkpoint](worktree-prepared-recovery.md) adds
explicit terminal metadata for pristine unstarted create/retry/typed-remove records
under the held healthy owner, not resume or started/unknown-worker recovery.

[Legacy host codecs/readers](worktree-host-presentation.md) retain typed
`hosted_open` receipts in this collection and joined validation, not checkout
creation ownership. Catalogs, adapters, executors and registration admission are
removed. Generic prepare/begin/finish reject that kind; cross-kind evidence/proof
payloads refuse. Hosted work is not covered by prepared abandonment or create-only
observation, and no new original-call settlement proof can be published.
Known successful or unresolved host history remains a removal blocker forever
with this binary; no force, acknowledgement or provider absence clears it.

## API / Interfaces

### Explicit metadata writers versus observations

`AcquireOwner(ctx, engine, source, create)` rediscovers the explicit repository
and validates canonical storage roots before acquiring one common-directory
exclusive writer fence. It is a **writer operation** even when `create=false`:
that option only forbids initializing a missing namespace. It is not a read API.

`ObserveNamespace` and `InspectOperation` create no directories, locks or files.
Absent metadata, busy ownership and blocked/unsupported state remain different
outcomes. No reader breaks a lock or infers a live/dead process from its pathname.

The common Git directory contains owned `0600` files:

- `yggdrasil-worktree.lock`: random owner epoch, exclusive-create, shared across
  every `--state-root` selection for that repository.
- `yggdrasil-worktree-owner.v1.json`: immutable namespace/root pin.

The external lifecycle namespace is `<state-root>/<repo-id>/`, owned `0700`, with:

```text
namespace.json           # owned 0600; identical namespace value to the common pin
preferences.json         # optional owned 0600 v1 placement preferences, <=32 KiB
ui-preferences.json      # optional owned 0600 UI labels/order, <=32 KiB
operations/              # owned 0700
  <operation-uuid>.json  # owned 0600, bounded receipt
  checkouts.json         # optional owned 0600 checkout registry
```

Namespace version 1 binds its UUID and repository ID to canonical common/root
paths and physical common/root/operations-directory identities. A different state
root, copied/recreated root, missing half of initialization or unknown bytes blocks
instead of being adopted or repaired. An exact owned/private preferences-only
seed is allowed before initialization, not an arbitrary pre-existing/partial root.
An unpinned UI-only directory is not a seed. Explicit reviewed Settings Save may
initialize only namespace/pin metadata and publish its one selected document;
reads/review never initialize state. Older readers may reject the new UI leaf.
Preferences semantics and precedence are in the
[placement contract](worktree-checkpoint.md#placement-preferences-and-roots).
Root pinning does not relocate private stores.
Native Linux/macOS metadata checks require owned private leaf modes, regular
single-link files and final-component `O_NOFOLLOW`. Ancestor identity checks are
cooperative fences, **not hostile-filesystem confinement or authentication**.

Initialization synchronizes metadata and its new directory chain before returning
an owner. A failed initialization keeps the common fence and partial bytes for
deliberate operator recovery. Unknown files/versions are not overwritten or pruned.

## Canonical intent and historical replay

The shared preview/admission helper fingerprints:

```text
{action, source_dir, typed params, data_root, state_root}
```

It preserves original explicit choices and omits request correlation, apply flags
and branch/path/base defaults. The resolved plan is stored separately and hashed
with its own digest cleared. This supersedes the first checkpoint's unreleased
preview digest; old preview artifacts must be regenerated, never hash-aliased.

`Ledger.Prepare` compares an existing UUID and original intent before capacity or
supplied-plan checks. Matching evidence is explicitly historical; changed intent
conflicts. Historical lookup does not execute/resume a prepared operation. Fresh
admission and phase transitions also require the data/state roots actually fenced
by the current owner. Inspection may report older roots as historical metadata;
it does not adopt them for execution.

These internal methods persist evidence only. They do **not** substitute for the
coordinator's fresh preview/target/dirty/private-link/authority checks or
authorize an actual Git/runtime operation. Exact machine replay of canonical old
host intent remains read-only only through valid joined history and matching
source/data/state roots. Fresh host requests refuse before effects; no fallback
or missing-stage resume exists.

## Data Flow

### Phase tickets and durable publication

A phase start durably records its pending phase and uncertain outcome before a
ticket is returned. The ticket binds namespace, operation, origin worker epoch,
expected revision, phase, and the pending receipt's **physical file identity and
exact-byte digest**. Logical fields alone cannot adopt a same-byte replacement.

The current publishing owner and original worker have different lifetimes. A fresh
owner can publish a matching unchanged original worker result, but cannot refresh
an old ticket into another effect. Closed/replaced owners cannot publish. Stale,
duplicate, cross-namespace or physically replaced tickets refuse. Failed/unknown
phases are never restarted automatically; pending/uncertain Git retains a repository
execution fence. No native stop, PID heuristics or provider authority is introduced.

Private publication has three explicit outcomes: not published, published with
durability unconfirmed, or published and synchronized. Exclusive creation uses an
atomic no-replace operation; replacement checks expected bytes **and** physical
identity under the owner mutex/fence. File/directory synchronization and temporary
cleanup errors never acknowledge success. An uncertain owner is poisoned and
`Close` deliberately retains its verified fence, returning an error.

Healthy `Close` removes only its own verified lock instance and permanently
invalidates that object. Unlock itself does not claim crash-durable deletion: a
crash-resurrected stale lock blocks, never triggers automatic lock breaking. The
kernel includes no operator recovery/lock-removal command.

Removal's process-local permit relaxes only exact captured-target ENOENT after
synchronized typed pending evidence and final guards, immediately before Start.
Still-present identity, every other ancestor and all controls remain strict.
Positive owned completion commits one ancestor key; failed Start can revoke only
with the original root still present. See the [removal contract](worktree-removal.md)
for typed `Receipt.Removal`, separate parent ownership, retirement/ACK and replay.

## Edge Cases

### Capacity and inspection

Admission reserves a full 64 KiB encoded slot per record, at most 1,000 records,
128 unresolved records/8 MiB active slots and 64 MiB total logical metadata budget
including namespace overhead, a fixed 4 MiB registry budget and a full 32 KiB
reservation for each preference document even when absent. Legacy existing-slot
reads/finalization retain the earlier reservation when the UI file is absent;
new admission and first UI-file Save must fit both, without evicting receipts.
Combined byte limits
can refuse before all count ceilings are reached. Initial receipts leave 8 KiB within their slot for
bounded result/recovery growth. New admission cannot consume reserved completion
capacity; known replay and existing-result finalization bypass new-admission limits.
The optional reconciliation field uses at most 4 KiB of that existing 8 KiB reserve;
normalized immutable admission remains at most 56 KiB, with a conservative remaining
4 KiB lifecycle-growth check and a final 64 KiB save limit. Existing-slot updates
do not add a new record for admission; see [capacity and compatibility](worktree-reconciliation.md#edge-cases).
The permanent prepared-abandonment field uses at most 1,536 bytes of the same
reserve: proof plus 512-byte terminal allowance and ordinary mutable growth are
alternatives within the remaining 4 KiB, not additive budgets. Terminal abandonment
frees this record's active reservation, not its retained full-slot total or used
proposal UUID; see [reserved headroom](worktree-prepared-recovery.md#reserved-headroom).
Unknown/malformed/over-limit entries block new work; evidence is never evicted.
These are logical reservations, not a guarantee against ENOSPC or synchronization failure.

Hosted receipts use the same 56 KiB immutable base/8 KiB growth reservation, with
`Result` removed on a copy for normalization. They prohibit create-only observation
and abandonment slots; their retained recovery proof (at most 2,047 bytes), bounded
4,096-byte result and mutable envelope share the existing reserve. No new binding collection is introduced;
see [host capacity and compatibility](worktree-host-presentation.md#capacity-and-compatibility).

`worktree operation inspect UUID --json` or JSON action `operation.inspect` with
closed params `{"operation_id":"UUID"}` observes one receipt. Its result has
`historical: true`, the recorded phases/revision/origin/publishing epoch, and no
invented current writer identity. Top-level read success means the observation
succeeded, **not that its recorded operation succeeded**. A prepared/uncertain or
failed phase remains visible as such.

Combined-create, registration and direct-host inspection additionally validates
the retained registry/parent/child join and execution roots. Missing child remains
partial/not-attempted presentation, never a resume instruction. Host attempt replay
must retain the exact proof and revision through final composition, not just equal
intent or a latest-looking child. Registry v1/v2 origin bytes and tombstones remain
readable without migration, rewriting or budget shrink; registration adoption is
never retyped as native-created origin. Runtime IDs are opaque legacy data only.

Inspection checks immutable namespace and exact receipt observations around reads;
it is not an atomic multi-record inventory, live worker proof or independent
certification that an earlier `fsync` succeeded. No persisted durability boolean is
trusted. Metadata includes paths and branch choices and may be sensitive, though
no file values, PTY data or native payloads are part of this schema.

## Validation boundary

Kernel tests use owned synthetic repositories and metadata only, including simulated
worker outcomes. They exercise root/lock replacement, I/O failure, stale tickets,
root-selection drift, capacity and read-only CLI/API inspection. They do not prove
actual Git/attachment recovery, native authority or native macOS operation. The
full lifecycle delivery remains incomplete: unknown Git/attachment resolution,
broader attachment retry and owner recovery, and
native macOS qualification are not established by the observation-only slice. The narrow
[attachment retry](worktree-attachment-retry.md) contract owns its distinct scope.
Current host-cleanup six-package full-check/race gates and Darwin arm64 CLI/core/UI/
store compile-only checks passed in the main owner's run; see
[current validation](../index.md#current-host-cleanup-validation). Native macOS,
minimum Go 1.23, human/installed acceptance and full ARC-0047/0048 completion
remain unqualified.

## Example usage

`ygg -C SOURCE worktree operation inspect UUID --json` reads historical evidence,
not a live worker or success certificate. Use the
[reviewed workflow](worktree-checkpoint.md#example-usage) for explicit saved-plan
effects. No public lock-breaking or owner-recovery command exists.

## Related files

- [`ownership.go`](../../internal/worktree/ownership.go) and
  [`secureio.go`](../../internal/worktree/secureio.go): root/owner validation and
  physical exact-byte publication.
- [`receipts.go`](../../internal/worktree/receipts.go) and
  [`registry.go`](../../internal/worktree/registry.go): reservations, typed records
  and joined lineage.
- [Public lifecycle contract](worktree-checkpoint.md), [creation](worktree-create.md),
  [host presentation](worktree-host-presentation.md), [removal](worktree-removal.md).
