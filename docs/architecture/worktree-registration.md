# Legacy existing-checkout registration history

## Overview

Fresh hosted-open registration/adoption is retired. Registration admission and its
host executor have been removed; directory-only Open and inventory never register
existing checkouts. This page documents retained origins and interruption evidence,
not a workflow for new adoption or provider integration.

## API / Interfaces

The retained parent action is `register_existing`; `existing_registration` records
root/admin identity, main/linked role, detached status and positive original
private-store absence. Original open choices and proposed checkout UUID stay part
of canonical intent. Registration was metadata-only, not successful Git creation:
Git/attachment remain `not_attempted`, with no attachment consent or effects.
Absence evidence is not private approval.

Registry version 2 adopted entries retain `checkout_id`,
`registration_operation_id`, `origin_kind: register_existing`, `path`,
`checkout_ref`, `branch`, `head` and `retired`; they have no
`creation_operation_id`. Created entries retain their seven-field shape and
creation origin, including inside v2. Registry v1/v2 reads and ordinary native
creation do not migrate or rewrite retained origin bytes. Tombstones and capacity
are preserved; older strict readers may refuse unsupported shapes. Never strip
fields or convert adoption into native-created provenance.

## Data Flow

1. Read-only inspection/replay joins the original registration receipt, registry
   and any deterministic presentation child through a double-fenced scope, with
   source and data/state-root correlation.
2. Retain prepared registration before registry publication, prepared registration
   after exact entry publication, or complete registration as distinct historical
   cuts. Interrupted publication is not automatically completed or rolled back.
3. Compose parent `receipt` and optional `presentation_receipt` without changing
   origin or phase facts. Missing child is partial/not-attempted presentation;
   uncertain child stays uncertain. Neither result resumes presentation.
4. Exact retained host attempt replay must match the retained proof and revision
   through final composition; a replaced latest slot is not equivalent history.

## Edge Cases

- New well-formed JSON open with presentation returns `action_unavailable` before
  effects, without directory-open fallback. Exact valid legacy intent can still
  replay read-only; CLI host flags are removed and unknown. Standalone Open accepts
  no operation/apply flags. See the [public contract](worktree-checkpoint.md).
- Main and adopted linked checkouts remain ineligible for normal native removal;
  registration is not creation or leftover-create provenance. Labels/order grant
  no adoption/deletion authority either.
- Known successful or unresolved child host history remains a removal blocker
  forever with this binary. Acknowledgement, force or provider absence cannot clear
  it. Validated settled failed/no-effect history clears only the host component,
  not native provenance or other guards.
- Replaced roots/admin/parents, changed continuity, malformed raw evidence, cycles,
  broken joins and over-budget metadata refuse; no repair, migration, data erasure,
  stale-lock breaking or owner recovery is supplied.

## Example usage

```sh
ygg -C /path/to/original/source worktree operation inspect REGISTRATION_UUID --json
```

Use the original data/state roots if customized. This is historical observation,
not registration, launch, settlement or deletion authority. There is no fresh
registration command example because that effect path is retired.

## Related files

- [`legacy_registration_state.go`](../../internal/worktree/legacy_registration_state.go): strict original choices, evidence and typed parent validation.
- [`legacy_registration_presentation.go`](../../internal/worktree/legacy_registration_presentation.go): retained child selection and historical composition.
- [`legacy_host_history.go`](../../internal/worktree/legacy_host_history.go), [`legacy_host_lineage.go`](../../internal/worktree/legacy_host_lineage.go): joined historical lookup and relationships.
- [`registry.go`](../../internal/worktree/registry.go): strict v1/v2 origins, prepared-publication joins and tombstones.
- [`public_workflow.go`](../../internal/worktree/public_workflow.go), [`preview.go`](../../internal/worktree/preview.go), [`worktree.go`](../../cmd/ygg/worktree.go): public refusal/replay, inspection and read-only CLI Open.
- [Legacy host history](worktree-host-presentation.md), [creation](worktree-create.md), [removal](worktree-removal.md).

The main owner's current six-package full-check/race gates and Darwin arm64
CLI/core/UI/store compile-only checks passed, including prepared-registration
fixtures before and after registry publication. See
[current validation](../index.md#current-host-cleanup-validation), distinct from
earlier registration-orchestration evidence. Exact evidence stays in the canonical
ticket; native macOS, minimum Go 1.23, human/installed acceptance and full
ARC-0047/0048 completion remain unqualified.

[Architecture index](index.md)
