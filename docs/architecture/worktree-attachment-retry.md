# Attachment-only retry

## Overview

This route retries guarded attachment under a healthy Ledger owner without
repeating creation. Public `operation.retry` with stage `attachment` reviews a
read-only plan, then explicit saved-plan apply acquires the owner. Original parent
UUID and distinct explicit AttemptID must match the saved plan. Host retry execution
is retired; only [legacy presentation history](worktree-host-presentation.md) remains.

The parent must be a complete create receipt with known Git success and failed
attachment, no pending phase, a valid attachment error code, explicit effects
`Changed=false`, `LinksCreated=0`, `ReleaseHealthy=true`, and the **original,
initialized, non-nil consent**. It must retain known registry/checkout UUIDs and
checkout ref, with an empty `ManagedHookDigest`. Nil-effects/pre-phase failures,
partial, unknown, unhealthy, in-flight and managed parents remain ineligible.

Fresh execution requires a non-retired registry entry and an available Git target
with the exact recorded path, checkout ref, branch and HEAD; main, bare, prunable
or locked targets refuse. Current managed markers also refuse through the session
guard: retry never grants `AllowManagedHook` authority.

## API / Interfaces

- `(*Ledger).reviewAttachmentRetry(ctx, parentID, attemptID)` uses a ten-second
  context and the held owner. It writes no additional metadata, allocates no
  checkout identity and captures no consent. The owner must already have selected
  the original source repository. An existing attempt returns its stored review,
  not permission to resume.
- `(*Ledger).applyAttachmentRetry(ctx, review)` uses one parent-bounded
  120-second context and one new session. Its restricted interface contains only
  `Validate`, `Attach` and `Close`: there is no `Capture` or managed-hook allowance.
  Every call uses the parent's original consent; neither consent nor budgets are
  renewed between checks.
- `attachmentRetryResult` separates the last **confirmed durable `Receipt`**,
  `Historical`, and immediate `ObservedEffects`. Observations may exist even when
  final publication fails; a failed ACK can leave the returned receipt pending.
  Historical replay has no new observed effects.

### Retained schema

Each attempt is action kind `attachment_retry`, stored in the **same**
`operations/<attemptUUID>.json` collection with `Receipt.version: 1`. Its closed
intent params require exactly these 13 fields:

```text
version                    # 1
stage                      # "attachment"
parent_operation_id
parent_intent_digest
parent_plan_digest
expected_parent_revision
parent_identity_digest
parent_receipt_digest
review_scope_digest
registry_id
checkout_id
checkout_ref
consent_digest
```

The intent copies the original source/data/state roots. The plan copies the
parent's resolved placement, branch/base and other choices, including non-default
choices, then replaces action, operation UUID and original-intent fingerprint and
recomputes its digest. It never regenerates defaults.

The retry receipt's top-level registry ID, proposed checkout ID, checkout ID and
checkout ref remain empty: references belong in the typed params, not creation
authority. Git stays `not_attempted` forever, setup `not_requested`, presentation
`not_attempted`; only the attachment phase advances. Generic `Prepare`,
`BeginPhase` and `FinishPhase` reject this action; typed retry transitions own it.

## Data Flow

1. Under the healthy owner mutex, read the joined registry/receipt scope and
   validate all retained records, schemas, safe files and parent back-references.
   Fresh review checks parent/history eligibility, execution roots, hook fence
   availability and read-only Git target qualification, then rechecks full scope.
2. Fresh apply verifies the exact review, parent revision, physical identity hash,
   exact-byte hash and full scope. It checks history, new-record capacity and
   conflicts, then qualifies the target and validates original consent in one new
   session before publishing a prepared receipt. Typed prepare independently
   checks the full reviewed scope, history eligibility and new capacity.
3. Publish pending attachment (`applying`, attachment `unknown`) before effects.
   Typed begin and finalization require the exact reviewed parent physical
   identity, bytes and revision, not merely matching logical fields.
4. Compare scope, qualify the target and validate consent again before synchronous
   `Attach`; re-read scope after effects, then CAS the attachment result. The
   **entire pending-scope check → Attach → post-scope check → ACK** is inside one
   `owner.mu` interval. Parent reconciliation cannot enter a post-effect/ACK gap.

The scope includes namespace/control identities and bytes, registry evidence,
all retained receipts and the safely read managed-hook fence. `externalDigest`
excludes **only this attempt**, so original → prepared → pending publications
cannot bless unrelated drift. Full-scope and exact attempt-file checks supplement
that exclusion. All records participate in joined `readRegistryScope` validation,
capacity and conflict admission, including retry-parent relationships. Checkout
proposals belong to their typed creation or [registration](worktree-registration.md)
parent, never to an attachment retry; attachment retry still requires eligible
creation lineage and original consent.

Read-only `Discover` and guarded Git probes are possible. There is **no**
`worktree add`, original-hook rerun, pinned capability executable invocation or
new owned process group. Store leases remain short, with no Git subprocess under
a private lease and no callback into lifecycle ownership. See the
[guarded attachment contract](worktree-attachment.md#data-flow) for effect accounting.

Retry never rewrites the parent receipt or original consent, allocates a new
checkout UUID, or updates the registry. The failed parent remains historical,
with unchanged bytes; replay of the original create still returns failure, not
a synthetic aggregate success.

[Legacy host-history validation](worktree-host-presentation.md) retains
`ready_retry_operation_id` joins to a successful retry, qualifying the whole
retained history and matching original consent. That historical join does not
rewrite the failed create parent or infer readiness from a latest-looking record.
Generic cross-kind transitions cannot substitute hosted evidence for attachment
effects. Public attachment retry is enabled; fresh host execution is retired.

## Edge Cases

### History, replay and recovery

Every retained attempt matters, not UUID order or only the latest attempt:

- Any `succeeded` or `already_attached` attempt permanently blocks new retry IDs.
- Any prepared, pending, uncertain or otherwise unsafe attempt blocks new IDs.
  Prepared state left by cancellation/crash is retained, never resumed. The narrow
  [explicit unstarted-abandonment exception](worktree-prepared-recovery.md) can
  terminalize a pristine prepared attempt under a held healthy owner; pending,
  started/unknown and unsafe attempts remain fenced.
- The all-record history fold skips a valid abandoned attempt only. Any other older
  success, unknown or unsafe record still blocks a fresh attempt; abandonment is
  not synthetic clean-failure effects or authority to resume the old ID.
- Apart from valid abandoned attempts, only durable, complete, clean failed history
  (explicit no-change/zero-links, healthy release) permits a fresh review with a
  fresh attempt ID.
- Every exact retained attempt, even an older failed one after later success,
  replays its own stored receipt before fresh Git, store, root/default or capacity
  checks. Changed intent/plan under that ID conflicts. Current lifecycle schemas,
  safe files and back-references must still validate; replay is not unchecked bytes.

Historical relationships allow later legitimate parent reconciliation and registry
retirement; stored hashes are not permanent physical-witness requirements for
decoding history. Fresh begin/finalize still require the original reviewed parent
instance and cannot adopt a newer revision.

Partial/error-with-change or unhealthy release becomes attachment `unknown`,
`uncertain` with `PendingPhase=attachment`, not a clean failure permitting another
ID. Post-effect scope/publication uncertainty may poison the common owner and
retain its physical fence. A healthy close removes only its own verified lock
instance; unresolved retained history remains a logical retry fence.

### Capacity and compatibility

A fresh attempt consumes one existing-budget receipt slot: at most 1,000 records,
64 KiB each with 8 KiB admission headroom, 128 active records/8 MiB, and 64 MiB
total including the fixed 4 MiB registry reservation and control overhead.
Combined byte limits may refuse earlier. No budget increases; finalization uses
reserved space and bypasses new-record admission.

Whenever `attachment_effects` is present, decoding requires all three fields
`changed`, `links_created` and `release_healthy`. Missing false/zero fields must
not become no-effect authority. Valid old-writer records already have the full
shape and are unchanged.

This is an **unreleased version-1 action extension**. Older strict binaries reject
the new action kind during scope validation. It is not transparent downgrade
compatibility, stripping or migration; do not remove evidence to satisfy an old
reader.

[Protected removal](worktree-removal.md) is implemented separately.
Started/unknown-phase reconciliation and owner recovery, managed/nil/partial
attachment retries and native macOS runtime qualification remain unimplemented or
unestablished. Host execution is retired, not awaiting a provider. Detailed Linux
check/race and Darwin arm64 cross-compilation evidence belongs to the canonical
ticket. Cross-compilation is not native macOS, minimum Go 1.23 or installed acceptance.

## Example usage

Public review/apply (replace placeholders with eligible original/fresh UUIDs):

```text
ygg -C SOURCE worktree operation retry ORIGINAL_UUID --stage attachment --attempt-id NEW_UUID --json
ygg worktree operation retry ORIGINAL_UUID --plan-file REVIEWED_FILE --attempt-id NEW_UUID --apply --json
```

The first response must be saved and reviewed before the second command; apply
can write private links/excludes/parents. Internal coordinator schematic:

```text
alreadyHealthyLedger.reviewAttachmentRetry(ctx, failedCreateUUID, freshAttemptUUID)
    -> review; no additional metadata writes or consent capture
alreadyHealthyLedger.applyAttachmentRetry(ctx, review)
    -> last confirmed Receipt + Historical=false + possible ObservedEffects
alreadyHealthyLedger.applyAttachmentRetry(ctx, identicalReview)
    -> stored Receipt + Historical=true; never resumes attachment
```

Acquiring that owner is a separate writer operation, not part of read-only review
and not authority to initialize, break locks or recover an uncertain operation.

## Related files

- [`attachment_retry.go`](../../internal/worktree/attachment_retry.go): held-owner review and synchronous execution.
- [`attachment_retry_state.go`](../../internal/worktree/attachment_retry_state.go): typed params, eligibility, history and transitions.
- [`attachment_retry_scope.go`](../../internal/worktree/attachment_retry_scope.go): full/external physical scope fences.
- [`intent.go`](../../internal/worktree/intent.go), [`receipts.go`](../../internal/worktree/receipts.go) and [`registry.go`](../../internal/worktree/registry.go): shared canonicalization, decoding and joined relationships.
- [`attachment_guard.go`](../../internal/store/attachment_guard.go): original-consent validation and session bounds.
- [`attachment_retry_test.go`](../../internal/worktree/attachment_retry_test.go) and [`attachment_retry_state_test.go`](../../internal/worktree/attachment_retry_state_test.go): internal fixture callers.
- [Ownership](worktree-ownership.md), [creation](worktree-create.md), [reconciliation](worktree-reconciliation.md) and [public checkpoint](worktree-checkpoint.md): surrounding boundaries.
