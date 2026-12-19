# Internal prepared-operation abandonment

## Overview

This checkpoint adds **explicit, metadata-only abandonment of pristine, unstarted
prepared operations** under an already-held healthy `Ledger` owner. It supports
create, attachment-only retry and **typed** protected removal. It is not resume,
started/unknown-worker recovery, owner recovery or permission to stop a worker.

The separate [internal host-presentation slice](worktree-host-presentation.md)
is intentionally excluded: even pristine prepared `hosted_open` receipts cannot
receive this abandonment proof or create-only observation reconciliation. Hosted
pending work has a separate explicit original-call settlement route; pristine
prepared host work remains fenced, not resumable. All-kind scope validation includes hosted records
and parent continuity; foreign hosted evidence/proof payloads cannot bypass eligibility.

There is no Engine wrapper or public action/mode **for abandonment**. Other reviewed
lifecycle actions now support public CLI/JSON apply; production presentation
adapters remain absent. Abandonment review/apply neither acquire nor
break locks, initialize state, take over ownership, invoke Git, inspect private-store
configuration or hosts, clean targets, capture replacement approval (`Capture`),
nor mint worker tickets. Metadata filesystem reads and the write/sync/staging work
needed for authorized receipt publication **are OS operations**; metadata-only does
not mean zero OS work. Owner acquisition is a separate normal writer operation
with Git qualification, not a check bypassed by these methods.

## API / Interfaces

- `(*Ledger).reviewPreparedAbandonment(ctx, operationID, attemptID)` returns a
  `preparedAbandonmentPreview` containing `Review` and `IntentDigest`. It reads
  metadata without writing and requires a distinct, valid abandonment attempt UUID.
- `(*Ledger).applyPreparedAbandonment(ctx, preview)` publishes the reviewed terminal
  envelope. Each method uses a ten-second context and the held owner mutex/fence.
- `preparedAbandonmentResult` returns `Evidence` (the stored permanent proof) and
  `Historical`, **not a historical full Receipt** reconstructed from current state.

### Exact eligibility

The current receipt must pass normal common receipt, kind-specific and cross-record
relationship validation, and satisfy all of `preparedUnstarted`:

| Field | Required value before abandonment |
| --- | --- |
| `Status` | Exactly `prepared`. |
| `Phases` | Exactly `emptyPhases()`: Git, attachment and presentation `not_attempted`; setup `not_requested`. |
| `WorkerEpoch`, `PendingPhase`, `ErrorCode` | Empty. |
| `AttachmentEffects` | Nil, not a zero-valued or fabricated healthy result. |
| `CheckoutID`, `CheckoutRef` | Empty top-level publication fields; immutable typed references still validate. |
| `PreparedAbandonment` | Nil for fresh publication. |
| Kind | `create` or `attachment_retry` with no `Removal`; `remove` with valid non-nil typed `Removal`. |

A create receipt can also be `prepared` **after Git success**; that state is
ineligible. Legacy unbound remove, applying, uncertain/unknown, issued-ticket and
otherwise started envelopes are excluded. No absence probe upgrades them into
unstarted evidence. Typed retry/removal bindings, original consent and parent/entry
relationships remain mandatory, not erased to pass the predicate.

### Permanent proof schema

`Receipt.PreparedAbandonment` (`prepared_abandonment`) is an optional permanent
field in unreleased `Receipt.version: 1`. Its closed proof object requires exactly
four non-null fields: `review`, `intent_digest`, `applied_revision`,
`publishing_epoch` (`Review`, `IntentDigest`, `AppliedRevision`, `PublishingEpoch`).
The closed review requires exactly these 13 non-null fields:

```text
version                    # 1
mode                       # "abandon_unstarted"
reason                     # "operator_request"
kind                       # create | attachment_retry | remove
namespace_id
repo_id
operation_id
original_intent_digest
attempt_id                 # UUID distinct from operation_id
expected_revision          # positive, below MaxUint64
receipt_identity_digest    # physical selected receipt identity hash
receipt_digest             # exact selected receipt bytes hash
scope_digest               # all-kind metadata scope hash
```

The review fingerprint uses domain `ygg.worktree.abandon-unstarted.v1`. Strict
decoding rejects duplicate/case-alias/unknown keys, missing fields and null proof
members. Old receipts without the field remain valid; older strict readers reject
the extension. There is no stripping, migration, repair or downgrade workaround.

## Data Flow

1. Under `owner.mu`, validate the healthy owner and load the pinned namespace,
   manifest and common root pin, retaining physical identities and exact bytes.
   `readRegistryScope` validates **all retained kinds**, registry schemas and
   retry/removal/hosted parent relationships, not only this operation or one entry.
2. Capture registry presence/identity/bytes, the physical/exact-byte stamp over
   the registry and every receipt, and the safely read managed-hook lock (64-byte
   bound), including presence/identity/bytes. Hook presence is evidence, **not
   liveness**. Re-read controls and the selected receipt to check coherence.
3. Review binds that scope, the selected receipt identity/bytes and revision.
   Fresh apply compares every witness, execution roots and pristine eligibility,
   then performs a second full scope scan and owner validation. Detected drift
   refuses; same-byte physical replacement is stale, not adopted.
4. Publish only the selected receipt using existing staged physical/exact-byte
   CAS. The expected selected receipt is checked again **after staging**. Success
   requires synchronized publication; uncertain publication retains the existing
   poisoned-owner/fence behavior, not a speculative success result.

Publication sets `Status=complete`, fixed
`ErrorCode=operation_abandoned_before_effect`, increments `Revision`, sets the
publishing `OwnerEpoch` and installs the proof. `AppliedRevision` is exactly
`ExpectedRevision+1`. Phases remain unchanged, worker/pending fields remain empty,
and effects remain nil: no fabricated Git `failed` or `Effects.ReleaseHealthy`.
Intent, plan, consent, checkout proposal and typed references are immutable.

Common and direct kind validators reconstruct only the original prepared envelope
by removing the proof and restoring status/error. They do **not** clear workers,
effects or mismatched bindings, rewind revision, or discard latest observation
history. Normal kind validation then applies to that reconstructed shape.

### Replay and later observations

One receipt has one permanent proof: it cannot be overwritten by a new attempt.
The identical attempt UUID and fingerprint returns unchanged stored `Evidence`
with `Historical=true`; changed intent conflicts and a different attempt against
that terminal operation refuses. Current safe files, schemas, relations, owner and
absolute reservation bounds still validate, even on replay, before fresh
execution-root/admission/product-probe work. Historical witnesses are not compared
as if they described today's bytes. No fresh Git/store/host probes occur here.

Later legitimate **create-only** observation reconciliation can advance outer
`Revision`, `OwnerEpoch` and replace `LatestReconciliation`, while preserving this
proof. Its original `AppliedRevision <= current Revision` remains valid; the
replaceable latest slot does not own permanent terminal validity. Exact original
create/retry/removal coordinator replay returns historical terminal metadata,
never resumes the abandoned operation.

## Edge Cases

### Concurrency and remaining fences

If abandonment wins, saved Begin inputs become stale and cannot mint a ticket.
If Begin wins, pending/worker evidence makes abandonment refuse; this is not
"stop worker" behavior. The shared owner mutex also serializes against an entire
active coordinator pipeline, rather than interrupting its effects or ACK.

The proof establishes **protocol-unstarted state only**, not absence of external
work, unknown-worker quiescence, hostile-filesystem confinement or a global
transaction with foreign writers. Two fresh scope scans plus staged selected-file
CAS are cooperative coherence fences, not an atomic lock over every scope file.
Other records' unknown-Git evidence and execution fences remain unchanged.

Terminal completion releases only this record's active/path/branch logical fences.
An abandoned create's unpublished proposal no longer reserves a pending registry
entry slot, but its `ProposedCheckoutID` remains in the used-ID set. Its receipt and
full 64 KiB total-slot reservation remain retained. Registry entries, tombstones
and other files are preserved. Abandoned typed removal leaves the target root,
registry entry and creation parent untouched: it is neither retirement nor deletion.

The all-record retry-history fold skips a **valid** abandoned retry, allowing an
independently reviewed fresh attempt only if every other record permits it. Any
other older success/already-attached, unknown or unsafe attempt still blocks;
neither UUID order nor the latest abandonment hides it.

### Reserved headroom

The entire encoded proof field, including JSON field framing, is limited to
**1,536 bytes**, within the existing 8 KiB recovery reserve, not a new budget.
The normalized immutable admission base remains at most 56 KiB; replaceable
`LatestReconciliation` uses at most 4 KiB. The remaining 4 KiB covers the larger
of ordinary mutable lifecycle growth or proof plus fixed terminal envelope:

```text
max(ordinary mutable growth, 1536-byte proof field + 512-byte terminal allowance)
    <= 4 KiB
```

These alternatives are mutually exclusive, **not summed**. Every final save still
enforces 64 KiB including the newline. Abandonment updates an existing reservation,
not new-record `+1` admission or custom admission-limit charging; equality at
existing absolute limits is allowed. Full-slot totals are not freed, and logical
headroom does not guarantee disk space or successful sync.

### Validation boundary

Synthetic metadata and actual CLI fixtures exercise this narrow abandonment
contract, not hosted recovery. Cross-compilation is not native execution. Detailed
commands, completed results, timeout/failure history, in-progress checks and cleanup
evidence belong in the canonical ticket, not a duplicate validation ledger or
blanket green claim here. See the
[host validation boundary](worktree-host-presentation.md#validation-boundary).

Git/attachment unknown-phase resolution, owner recovery, production host integration,
broader managed cases and native macOS qualification remain outstanding. Abandonment
remains internal-only; host settlement is separate, not prepared abandonment.
No native macOS, minimum-Go, installed acceptance or full-ticket completion claim
follows. This documentation-only update executes no checks or builds.

## Example usage

Package-internal schematic, not an exported API or public command:

```text
alreadyHealthyLedger.reviewPreparedAbandonment(ctx, preparedOperationUUID, freshAttemptUUID)
    -> Review + IntentDigest; metadata reads only
alreadyHealthyLedger.applyPreparedAbandonment(ctx, identicalReviewedPreview)
    -> permanent Evidence + Historical=false; synchronized terminal receipt
alreadyHealthyLedger.applyPreparedAbandonment(ctx, identicalReviewedPreview)
    -> identical stored Evidence + Historical=true; no resume
```

The healthy owner must already exist through normal acquisition. This example
grants no initialization, lock-breaking, takeover, target cleanup or worker authority.

## Related files

- [`prepared_abandonment.go`](../../internal/worktree/prepared_abandonment.go): exact eligibility, closed proof, held-owner review/apply and replay.
- [`prepared_abandonment_scope.go`](../../internal/worktree/prepared_abandonment_scope.go): all-kind physical/byte scope and existing reservations.
- [`receipts.go`](../../internal/worktree/receipts.go): common receipt validation and durable publication.
- [`attachment_retry_state.go`](../../internal/worktree/attachment_retry_state.go) and [`removal_state.go`](../../internal/worktree/removal_state.go): direct typed validation, history and transitions.
- [`registry.go`](../../internal/worktree/registry.go) and [`reconciliation.go`](../../internal/worktree/reconciliation.go): proposal reservations, joined relations, observation preservation and headroom.
- [`ownership.go`](../../internal/worktree/ownership.go) and [`secureio.go`](../../internal/worktree/secureio.go): held-owner serialization and staged physical CAS.
- [`prepared_abandonment_test.go`](../../internal/worktree/prepared_abandonment_test.go) and [`prepared_abandonment_state_test.go`](../../internal/worktree/prepared_abandonment_state_test.go): internal fixture usages and boundary coverage.
- [Ownership](worktree-ownership.md), [reconciliation](worktree-reconciliation.md), [attachment retry](worktree-attachment-retry.md), [removal](worktree-removal.md) and [public checkpoint](worktree-checkpoint.md).

[Architecture index](index.md)
