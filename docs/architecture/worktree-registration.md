# Existing-checkout registration for hosted open

## Overview

Explicit reviewed hosted `open` can register an existing, unregistered main,
linked or detached Git checkout on apply. Registration is metadata-only: it records
`register_existing`, not a successful Git create. Git and attachment stay
`not_attempted`; no `Capture`, `Attach`, private-store initialization or attachment
consent is supplied. Directory-only open and inventory reads never register.

This requires an explicitly configured host catalog. The standalone binary has no
production adapter, ambient destination or default launch. Source behavior is not
installed acceptance; [current validation remains main-owned](../index.md).

## API / Interfaces

Public action remains `open`, with original `OpenParams` selecting a canonical path
or unique branch and explicit create-mode presentation. The complete saved preview
contains `registration` evidence, original open choices, proposed checkout UUID,
namespace/scope digest, root/admin identities, main/linked role, detached status,
physical parent and positive private-store absence. Apply must return that whole
plan with its original operation UUID and Expected guards, not rebuild the choices.
Initial registration does not accept reuse/readiness-retry lineage.

The retained parent action is `register_existing`; `existing_registration` holds
the absence and physical evidence. `AttachmentConsent` and attachment effects are
nil. Absence is proved by the read-only `ObserveUnconfigured` seam, which refuses
any existing repository store, including initialized, empty/partial or unsafe state,
without importing its contents. Absence evidence is not private approval.

Explicit registration publication writes registry **version 2**. An adopted entry
has eight fields: `checkout_id`, `registration_operation_id`, `origin_kind`
(`register_existing`), `path`, `checkout_ref`, `branch`, `head`, `retired`.
It has no `creation_operation_id`. Created entries retain the old seven fields,
including `creation_operation_id` and no origin tag, even when coexisting in v2.
Version-1 reads do not upgrade the registry; ordinary creation does not itself
upgrade v1. Older readers fail closed on v2/new action/evidence. Do not strip fields,
rewrite origin or delete metadata to force compatibility.

## Data Flow

1. Preview qualifies current Git inventory, canonical target/parent, exact physical
   root/admin/ref, branch/HEAD and role, registry/receipt conflicts and store absence.
   It allocates a proposed UUID in the reviewed plan but reserves/writes nothing.
2. Apply checks historical identity first. Fresh admission repeats the review under
   a guarded coordination fence **before namespace initialization**, including
   capacity/revision and physical parent checks. Concurrent initialization, changed
   HEAD, replaced parent or drift refuses rather than blessing a fresh baseline.
3. Namespace initialization may create previously missing shared ancestors only
   along the owner's captured StateRoot creation path. The before/after physical
   maps must independently validate the absence digests; no arbitrary ancestor
   replacement or newly appearing private store is accepted.
4. Publish prepared registration, the exact v2 entry and then parent completion by
   guarded CAS. These are separate publications. An interruption retains prepared
   or published evidence; replay never completes it automatically.
5. After healthy release of registration ownership, admit an independent
   deterministic `hosted_open` child derived from the registration UUID and original
   destination. All host IPC, including capabilities/binding probes and `Present`,
   occurs outside lifecycle-owner, managed-hook and private-store leases.
6. Return parent `receipt`, optional `presentation_receipt` and composed phases.
   Child admission/capacity/presentation faults retain registration. Historical
   replies coherently join the parent and child history; a missing stage reports
   partial/not-attempted, never an instruction to resume it.

Generic hosted create/reuse and host reconciliation use explicit typed parent
qualification (`parent_kind: register_existing`), not fake create readiness or
fabricated consent. Existing history fences, correlated host settlement and
explicit reviewed retry rules remain in force. A new reviewed open is distinct
from replaying the original registration/open.

## Edge Cases

- Adoption grants identity and hosted presentation eligibility, **not deletion
  authority**. Main and adopted linked checkouts remain refused by normal removal.
- Initialized/partial/unsafe stores, stale scope, replaced roots/admin/parents,
  conflicting IDs/refs and pending Git history refuse. Detached selection has an
  empty branch; role and identity evidence still must agree exactly.
- Publication or stage faults do not roll back registration or rerun Git. A missing
  historical presentation child is never automatically launched; unknown child
  outcomes retain all-history host fences.
- Registration is cooperative metadata control, not exclusion of hostile external
  filesystem writers, a general store migration or proof of runtime quiescence.

## Example usage

Schematic only: requires a configured adapter, an existing disposable test checkout
and positive absence of its selected private store. These commands were not run.
The final apply **writes lifecycle metadata and may present to the selected host**,
but does not create Git checkouts or attach private files:

```sh
ygg -C /path/to/test/repo worktree open --path /path/to/test/existing --host ADAPTER --host-endpoint ENDPOINT --host-instance INCARNATION --operation-id 22222222-2222-4222-8222-222222222222 --json > open-preview.json
# Review original open choices, proposed UUID, target evidence and warnings.
ygg worktree open --plan-file open-preview.json --operation-id 22222222-2222-4222-8222-222222222222 --apply --json
```

Use identical data/state roots in preview and apply if customized. Host flags alone
do not configure an adapter in the standalone CLI. See the
[saved-plan contract](worktree-checkpoint.md#api--interfaces).

## Related files

- [`registration.go`](../../internal/worktree/registration.go): review, fenced admission and metadata publication.
- [`registration_state.go`](../../internal/worktree/registration_state.go): original choices, evidence and typed parent validation.
- [`public_registration.go`](../../internal/worktree/public_registration.go): deterministic child and historical composition.
- [`observe_unconfigured.go`](../../internal/store/observe_unconfigured.go): read-only absence and ancestor-map validation.
- [`registry.go`](../../internal/worktree/registry.go): strict v1/v2 entry shapes and joined origin references.
- [`public_workflow.go`](../../internal/worktree/public_workflow.go), [`worktree.go`](../../cmd/ygg/worktree.go): public routing and saved-plan flags.
- [Host presentation](worktree-host-presentation.md), [creation](worktree-create.md), [removal](worktree-removal.md).

[Architecture index](index.md)
