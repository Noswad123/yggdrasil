# Legacy worktree host history (execution retired)

## Overview

Host execution is retired. The production catalog, `hostAdapter`, `Engine.hosts`,
presentation/recovery executors and fresh public host branches have been removed.
The remaining codecs and joined readers preserve historical evidence, not an
extension point or a recommendation to implement a provider.

Kitsune's authorized role is terminal-only: cwd, argv, TTY and exit status. The
user-confirmed existing generic Prefix+`y` temporary zoomed-pane launch remains
unchanged and works. No Kit API, network, socket, configuration or runtime-resource
integration is required; the ARC-0049 Yggdrasil dependency is cancelled.

## API / Interfaces

`CreateParams.Presentation`, `OpenParams.Presentation` and the closed legacy types
remain decodable solely to recognize canonical old intent. For well-formed new
requests, JSON create/open with presentation, host retry and host reconciliation
return `action_unavailable` before effects, with no native-create, directory-open
or other fallback. Malformed requests still fail strict validation.

The CLI no longer recognizes host-selection/presentation flags; they are unknown
flag usage errors, not a way to configure an adapter. Standalone `worktree open`
is a directory-only read and has no operation/apply/saved-plan flags. Native create,
remove, attachment retry and observe reconciliation retain their own reviewed
interfaces; see the [public contract](worktree-checkpoint.md).

Machine replay of the **exact same retained legacy intent** remains read-only when
its complete join is valid. `operation.inspect` also retains combined-create,
registration and direct-host history, checking source/data/state roots, namespace,
registry and receipt relationships. Neither interface resumes work or publishes
new host settlement proofs.

## Data Flow

1. Normalize roots and qualify source/namespace, then read the bounded joined scope
   twice. Missing-key reads still validate other records and joins; changed physical
   files, bytes or scope refuse rather than becoming fresh admission.
2. Compare original intent, including presentation choices and attempt correlation.
   Stripping host choices does not turn a retained combined create into native work.
3. Compose retained parent and child evidence only. The parent remains Git/attachment
   or registration evidence; `presentation_receipt` belongs to its independent child.
   A missing child is partial/not-attempted presentation, never permission to launch
   or resume it. Unknown child evidence remains unknown.
4. Historical host reconciliation replay selects the exact retained attempt proof,
   not a newest-looking child. Its validated receipt revision and proof must still
   match final composition. Superseded latest-slot proof, forks, cycles, changed
   continuity or inconsistent roots/registry relations do not become authority.

## Edge Cases

### All-history fences and removal

**Known successful or unresolved host history remains a removal blocker forever
with this binary.** There is no adapter/closure route to clear it. Force, operator
acknowledgement, provider absence, endpoint/incarnation changes and opaque runtime
IDs cannot establish closure or bypass the fence. Prepared host work is not eligible
for prepared abandonment or create-only observation reconciliation.

Validated complete, settled failed/no-effect history (`failed`, `settled: true`,
`effect: none`, no binding) permits only the host component of removal to pass.
Every native provenance, original-consent private-store, Git-loss, physical-root,
scope and quiescence guard still applies. See [protected removal](worktree-removal.md).

### Capacity and compatibility

Persisted `hosted_open` action/evidence stays version 1; field names and digest
domains are not renamed on disk. Historical profiles require all five reference
booleans, including false; replies require explicit settlement/effect fields.
Missing/null, unknown/duplicate/case-alias members and invalid relationships refuse.
Workspace/tab/pane/terminal/runtime-generation IDs are opaque legacy data only,
never live status, authentication or authority to contact, focus, close or stop Kit.

The retained params bind parent operation/intent/plan, consent digest,
registry/checkout/ref, destination and create/reuse mode. Optional lineage retains
reuse source/expected binding, retry predecessor/digest, readiness retry/digest,
original public open choices, combined-create origin or typed registration origin.
`hosted_open_evidence` retains these ten immutable members:

```text
version                     parent_revision
parent_identity_digest      parent_receipt_digest
parent_continuity_digest    review_scope_digest
root_identity_digest        profile
topology_revision           binding_observation_digest
```

Its optional result binds version, exact call, outcome, explicit `settled`, effect
and optional binding. Historical success requires settled success with a
mode-matching created/reused effect and valid binding; complete no-effect failure
requires settled failure with no binding. Absent/stale/unavailable observations
are not settlement. The old settled failed/no-effect contract asserted permanent
atomic idempotent suppression of the original call, including late arrival; mere
transient absence never satisfied it. Historical settlement assertions are retained evidence, not
fresh provider attestations or permission to publish another proof. Top-level
checkout-creation ownership fields stay empty on hosted children; Git/attachment
stay not-attempted, and no create-only reconciliation/abandonment payload is allowed.

Parent continuity excludes only outer revision, publishing owner epoch and the
create parent's latest observation slot; immutable origin/phase/effect drift still
breaks the join. Required root, source and execution-scope correlation is retained.

Capacity is not shrunk: 64 KiB per receipt, 56 KiB normalized immutable admission
base and 8 KiB growth reserve; host result framing remains bounded to 4,096 bytes
and host recovery proof to 2,047 bytes within that reserve. Existing count, active,
registry and total budgets still apply. Normalization works on copies, not retained
bytes. Reservations do not guarantee I/O or synchronization success.

Registry v1/v2 origins and tombstones remain readable without migration, rewrite,
eviction or conversion of adoption into native-created origin. No cleanup/data
erasure, stale-lock breaking or owner takeover is supplied. Do not strip fields or
delete records to force compatibility or unblock removal.

### Validation boundary

Retired orchestration tests have been replaced by retained fixtures/goldens and
characterization of refusal, replay, joined history and removal fences; native
public/UI tests remain. The main owner's current full six-package `make check`
and instrumented race gates passed, as did Darwin arm64 CLI/core/UI/store test-binary
cross-compilation. Review fixes for strict direct-host inspection, full-receipt/proof
version matching, reuse root-digest joins, prepared-registration publication cuts,
static-byte goldens and actual native removal after settled failure passed.
See [current validation](../index.md#current-host-cleanup-validation); exact evidence
belongs to the canonical ticket, not another ledger. Cross-compilation is not
native execution; native macOS, minimum Go 1.23, human/installed acceptance and
full ARC-0047/0048 completion remain unqualified.

## Example usage

Read historical evidence using its original source and roots:

```sh
ygg -C /path/to/source worktree operation inspect OPERATION_UUID --json
```

This reads metadata; it does not settle, retry, launch or authorize deletion.
There is deliberately no fresh hosted-effects example or provider setup recipe.

## Related files

- [`legacy_host_types.go`](../../internal/worktree/legacy_host_types.go): closed evidence codecs and bounds, no adapter interface.
- [`legacy_host_state.go`](../../internal/worktree/legacy_host_state.go), [`legacy_host_scope.go`](../../internal/worktree/legacy_host_scope.go): strict receipt and joined-scope validation.
- [`legacy_host_lineage.go`](../../internal/worktree/legacy_host_lineage.go), [`legacy_host_intent.go`](../../internal/worktree/legacy_host_intent.go): retained lineage and intent correlation.
- [`legacy_host_recovery.go`](../../internal/worktree/legacy_host_recovery.go), [`legacy_host_history.go`](../../internal/worktree/legacy_host_history.go): proof decoding and read-only historical lookup.
- [`legacy_create_presentation.go`](../../internal/worktree/legacy_create_presentation.go), [`legacy_registration_presentation.go`](../../internal/worktree/legacy_registration_presentation.go): historical composition and exact stage selection.
- [`legacy_registration_state.go`](../../internal/worktree/legacy_registration_state.go): typed registration history, not admission.
- [`public_workflow.go`](../../internal/worktree/public_workflow.go), [`preview.go`](../../internal/worktree/preview.go), [`contract.go`](../../internal/worktree/contract.go): refusal, replay, inspection and retained public shapes.
- [`removal_bridge.go`](../../internal/worktree/removal_bridge.go), [`registry.go`](../../internal/worktree/registry.go), [`receipts.go`](../../internal/worktree/receipts.go): full-scope operator proof, origins and all-history fences.
- [`retired_host_test.go`](../../internal/worktree/retired_host_test.go), [`retired_host_golden_test.go`](../../internal/worktree/retired_host_golden_test.go), [`retired_host_lineage_test.go`](../../internal/worktree/retired_host_lineage_test.go): retirement characterization and retained fixtures.
- [Registration history](worktree-registration.md), [ownership](worktree-ownership.md), [public checkpoint](worktree-checkpoint.md).

[Architecture index](index.md)
