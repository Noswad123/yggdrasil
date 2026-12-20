# Provenance-qualified leftover recovery

## Overview

Public `remove` mode `recover_leftover` supplies a narrow positive cleanup path for
a still-Git-registered linked checkout left by an interrupted reviewed create.
It requires a durable `settled_create` witness from a known successful cooperative
Git return, not today's path appearance or an operator assertion of provenance.
It covers both pre-registry and registry-published/pre-create-ACK cuts. It is not
a new action, destructive reconciliation, automatic repair or general orphan cleaner.

The original create remains pending/unknown. Only a permanent validated recovery
join releases its logical fences; cleanup does not rewrite execution history.
Source availability is not full-ticket or platform qualification; see
[main-owned validation status](../index.md).

## API / Interfaces

```text
ygg -C SOURCE worktree remove --mode recover_leftover --origin-operation-id CREATE_UUID --checkout-ref REF --quiescent [--path PATH | --checkout-id UUID] [--force] --operation-id RECOVERY_UUID --json
ygg worktree remove --plan-file FILE|- --operation-id RECOVERY_UUID --apply --json
```

`RemoveParams` adds `origin_operation_id` for this explicit mode. The exact ref and
target-bound quiescence acknowledgement are mandatory; optional path/checkout UUID
must match the original proposal. Use a distinct recovery operation UUID and the
same complete saved-plan/Expected workflow and execution roots as normal removal.
Do not combine saved-plan apply with new mode, origin, target or force flags.

`settled_create` binds worker epoch, immutable original invocation/consent scope,
checkout ref, root/admin identity digests and explicit started/exited-OK/cleanup-known
facts. It is synchronized after successful cooperative Git settlement and exact
target qualification, **before lifecycle registry publication**. It is historical
evidence, not completed create, permission to retry or descendant-containment proof.

Recovery's typed removal evidence adds `settled_create_digest`. Successful public
reply carries the recovery child `receipt` and `recovery_origin_receipt`, whose
permanent `leftover_recovery` binds child operation/intent/plan, settled witness/ref
and root/admin/Git absence plus branch/canonical-preservation facts.

## Data Flow

1. Review joins the original pending-Git create, original attachment consent and
   same data/state scope. Require a valid settled witness, attachment not attempted,
   no prior recovery, exact proposed UUID/ref and unchanged original branch/HEAD.
   Qualify the still-registered linked target's exact physical root/admin identities.
   A live lifecycle entry may be absent or exactly the original pre-ACK publication;
   the proposal is never temporarily adopted as a new live entry.
2. Reuse normal protected removal: original-consent private protection, dirty/index
   loss policy, surviving source and full-scope operator-quiescence proof. Force
   discloses only supported ordinary dirty loss; it cannot bypass private or host
   history guards. Known successful/unresolved host history blocks removal forever
   with this binary; provider absence or acknowledgement is not closure. Validated
   settled failed/no-effect history clears only the host component. Runtime visibility
   remains unverified, not proof of no writers; no host IPC or synthetic closure
   attestation is used.
3. Revalidate scope and persist typed prepared then pending-Git child **before** the
   one-shot owned `git worktree remove [--force] -- <exact-reviewed-path>`. Reuse the
   exact-root absence permit; no shared-data deletion, branch deletion, recursive
   fallback, prune, unlock or lock breaking is added.
4. Prove owned Git success/known cleanup, exact root/admin/Git registration absence,
   unchanged branch ref and private canonical survival against the pre-Git baseline.
   Publish the original proposal directly as a tombstone, or retire its exact
   existing pre-ACK entry. Then ACK the recovery child.
5. Recheck child publication, origin scope and absence/preservation evidence; publish
   permanent `origin.leftover_recovery` by CAS. Origin Git stays `unknown`, retaining
   original worker history. Only the validated origin/witness/child/tombstone join
   releases logical pending-Git, path/branch and active-count fences. A flag alone
   cannot do so, and this is not stale physical-lock recovery.
6. Historical public replies join the child, origin proof and exact tombstone through
   a coherent retained scope. Missing/corrupt relations refuse or report unknown,
    without supplying a recovery-origin success claim. Native plain replay keeps
    unknown disposition and the last confirmed child when the recovery join is
    broken; retained regression coverage passed in the
    [current validation](../index.md#current-host-cleanup-validation).
    Replay never deletes again
   or requalifies a newly appearing target for deletion.

## Edge Cases

- Missing witness, legacy pending receipts, current appearance alone, nonzero or
  uncertain Git/cleanup, stale owner or hook locks, replacements and de-registered
  orphan filesystems refuse. Neither force nor a new UUID manufactures provenance.
- Main checkouts and metadata-only adopted checkouts are not leftover-create
  origins. Normal removal of main/adopted linked checkouts remains refused.
- Tombstone, child ACK and origin proof are separate durable publications. Failure
  after deletion or ACK but before proof retains the origin's logical fence. Replay
  does not complete the proof; there is no automatic repair or resume.
- Each `settled_create` and `leftover_recovery` object is capped at **1 KiB**. Both
  must coexist with reconciliation and the mutable envelope within the existing
  **8 KiB** growth reserve (64 KiB receipt, 56 KiB admission base). Required scalars,
  including booleans, cannot be omitted/null; strict unknown/duplicate/schema and
  maximum count/byte checks remain. Reservation is not a guarantee of disk/sync success.
- Broader unknown Git/attachment resolution, owner takeover, initialized-store
  adoption remain unsupported; host execution is retired. Cooperative process
  settlement is not a sandbox or universal descendant-quiescence guarantee.

## Example usage

Instructions only, not executed validation. From a surviving disposable source,
inspect the original create and obtain its exact witnessed ref; do not infer it
from a directory name. The final apply **deletes the qualified linked checkout**:

```sh
ygg -C /path/to/test/repo worktree operation inspect CREATE_UUID --json
ygg -C /path/to/test/repo worktree remove --mode recover_leftover --origin-operation-id CREATE_UUID --checkout-ref REF --quiescent --path /path/to/test/leftover --operation-id 33333333-3333-4333-8333-333333333333 --json > recovery-preview.json
# Review the full provenance, protection, host and loss evidence before applying.
ygg worktree remove --plan-file recovery-preview.json --operation-id 33333333-3333-4333-8333-333333333333 --apply --json
```

Replace placeholders with retained IDs/evidence and use identical customized roots
in both steps. If supported ordinary dirty loss is deliberately accepted, preview
again with `--force` and review that plan; never add force only at apply time.

## Related files

- [`settled_create.go`](../../internal/worktree/settled_create.go), [`create.go`](../../internal/worktree/create.go): witness publication, strict scalars and growth bounds.
- [`leftover_review.go`](../../internal/worktree/leftover_review.go), [`leftover_scope.go`](../../internal/worktree/leftover_scope.go): provenance selection and pre-registry scope fencing.
- [`leftover_state.go`](../../internal/worktree/leftover_state.go): permanent proof, joined validation and tombstone publication.
- [`removal.go`](../../internal/worktree/removal.go), [`removal_state.go`](../../internal/worktree/removal_state.go): shared guarded Git executor, retirement, child ACK and origin proof.
- [`public_leftover.go`](../../internal/worktree/public_leftover.go), [`public_workflow.go`](../../internal/worktree/public_workflow.go): historical joins and public reply routing.
- [`worktree.go`](../../cmd/ygg/worktree.go): explicit remove-mode and saved-plan flags.
- [Protected removal](worktree-removal.md), [removal guards](worktree-removal-guards.md), [registration](worktree-registration.md), [public contract](worktree-checkpoint.md).

[Architecture index](index.md)
