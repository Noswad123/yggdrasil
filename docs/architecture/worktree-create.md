# Registry-backed reads and reviewed creation

## Overview

The reviewed creation coordinator now has strict saved-plan CLI/JSON routing with
immutable checkout identities. Public availability is not installed or platform
qualification. The [public lifecycle protocol](worktree-checkpoint.md) and
[ownership/receipt kernel](worktree-ownership.md) retain their separate boundaries.

## API / Interfaces

### Checkout registry

The known private leaf `operations/checkouts.json` shares the verified namespace
directory and guarded atomic writer. It is not a receipt and does not consume a
receipt count slot. It has its own 4 MiB read/staging/publication budget and at most
4,096 entries; encoded bytes may refuse earlier. Unknown leaves/schema/versions,
unsafe modes/links and inconsistent operation references block without repair.

The registry has a namespace/repository scope, immutable registry UUID,
monotonic revision and checkout entries. Created entries contain immutable checkout
UUID, creation operation UUID, canonical path, physical checkout reference, and
observed creation branch/HEAD. Retirement is monotonic; old IDs and tombstones are
not evicted, reactivated or rebound. Branch/HEAD here are historical creation facts,
not a live native status or permission.

Versions 1 and 2 remain readable without migration or rewrites. Fresh
existing-checkout registration is retired; retained v2 adopted entries use
`origin_kind: register_existing` and `registration_operation_id`, never fabricated
creation provenance. Ordinary native creation does not upgrade v1 or convert
adopted origins. Existing created entries keep their seven-field shape and
`creation_operation_id`, including inside v2. Older strict readers fail closed;
see [registration compatibility](worktree-registration.md#api--interfaces).

Reads combine current NUL Git inventory with qualified registry observations.
They expose an ID only for a non-retired registration with the same path and
physical root/admin/marker reference. Ordinary branch switching retains the ID if
the incarnation is unchanged. Replaced/moved roots do not inherit it—even with a
copied `.git` marker. No read allocates a UUID or guesses identity from labels.

Inventory revisions include namespace and registry identity/revision, including
the distinction between absent namespace and initialized namespace with no registry.
These are bounded coherent observations, not an atomic global Git snapshot.

Before Git, creation initializes a baseline registry and persists the proposed
checkout UUID/registry UUID/creation-operation association in its receipt. A pending
unknown registration reserves 64 KiB worst-case entry growth; published immutable
entries consume their actual encoded bytes. Tombstones still count. This reservation
is inside the fixed 4 MiB registry budget already included in the 64 MiB namespace
budget, not an unbounded additional allocation. Actual disk/sync failure remains possible.

Registry-published/receipt-pending is retained evidence, never permission to create
another UUID or rerun Git. A missing registry after recorded registry association,
or missing entry required by a completed receipt, blocks instead of becoming empty.
Older checkpoint binaries treat this known-new leaf/receipt fields as unsupported;
do not delete the registry to force a downgrade. Paired namespace/root-pin manifests
are not rewritten or migrated by reads.

## Data Flow

### Reviewed creation

`public_workflow.go` validates full public plan evidence and Expected guards, then
calls the creation coordinator. Historical lookup precedes fresh defaults/effects.
Placement follows explicit path/root, strict optional v1 preferences, then sibling
fallback; see [preferences and roots](worktree-checkpoint.md#placement-preferences-and-roots).

1. Validate closed request shape and canonical original intent. Exact historical
   receipt lookup precedes new plan/default/store/capacity checks; it cannot resume
   a prepared or uncertain operation.
2. Validate the complete reviewed plan, expected repository/inventory/digest, pinned
   branch/base/path, target absence, parent physical identity and storage overlaps
   without persistent writes. New-name/path/HEAD defaults are not regenerated.
3. Acquire the common coordination fence and repeat freshness/environment checks
   before namespace initialization. A race discovered here may briefly write/remove
   only the coordination lock; it writes no namespace, registry, receipt or Git state.
4. Reserve receipt/registry space and persist the proposed identity and pending-Git
   uncertainty before starting Git. Retain the exact synchronized registry baseline,
   receipt physical identity/digest and bounded whole receipt-scope stamp.
5. Revalidate immediately after final guards and place actual `Cmd.Start` inside
   the owner-mutex admission check. Missing/replaced admission evidence poisons and
   retains the common fence; it cannot become a healthy unlock or another fresh key.
6. Run literal Git arguments with reviewed inputs, preserving effective configured
   hooks/filters. Inherited `GIT_*` controls or lifecycle attachment context
   (including case variants) refuse new execution; replay
   does not execute them. Diagnostic streams drain with at most 64 KiB retained
   each and are never returned as private payloads. No new setup runner is installed.
7. Positively qualify exact registration/path/branch/HEAD and physical identity.
   After a known successful cooperative Git return, synchronize a bounded
   `settled_create` witness **before lifecycle registry publication**. Then
   synchronize registry publication and bind the UUID/ref into the Git receipt
   result with one CAS. Metadata uncertainty preserves the checkout and writer fence.

The selected store is captured as either **positively absent** or a supported
initialized configuration. Empty/partial/unreadable/unsafe stores refuse before Git.
One bounded [attachment session](worktree-attachment.md) captures consent at admission
and persists its metadata-only descriptor before Git, separately from original
intent. Mapping/configuration drift requires new explicit follow-up, not recapture
as fresh authority. This code never calls `init`, `track` or legacy `Attach`.

After known Git success, configured stores use the new context-aware guarded seam.
The exact pending attachment receipt and physical registry evidence fence the whole
synchronous call under the lifecycle owner mutex. Each actual source mutation uses
the legacy store-lock pathname and rechecks exact consent/configuration within its
lease. Git reads run outside those short private leases; no private lock spans the
lifecycle Git command. No timeout goroutine leaves work running after a reported timeout.

Recognized managed hooks require an exact V2 metadata binding, default native
effective hook configuration, and a compatible pinned executable; V1/configured
overrides/old peers refuse even on the absent-store path. The
[managed defer bridge contract](worktree-attachment.md#managed-defer-bridge) owns
the protocol and bounds. It is used by reviewed creation. The parent rechecks metadata/consent and resnapshots
the executable before Git. A checked `.ygg-post-checkout.lock` fence serializes
with the installer across Git and removes only its own instance; unconfirmed Git
retains it rather than permitting late installation. Arbitrary native/custom hooks
remain trusted and unsandboxed, not fully inventoried.

Controlled Git receives fresh defer-only context. The original hook runs first;
the bridge validates metadata and no-ops, never touching the private store. No ACK
IPC is required. Only the parent invokes the original session's guarded attachment
after known Git success. A receipt's `managed_hook_digest` is immutable historical
binding evidence, not permission to execute again; no environment context or raw
managed metadata contents are persisted.

If a hook creates a selected store after admission captured absence, Git success is
preserved and attachment is blocked rather than initialized/imported. If configuration
or target identity changes after Git, preserve the checkout and refuse private effects.
Partial exclude/parent/link changes and private-lock release health remain explicit.

New create with presentation refuses `action_unavailable` before Git or metadata
effects, without native-create fallback. Shared presentation fields remain solely
for [legacy host intent/history](worktree-host-presentation.md). Exact combined
create replay retains the create `receipt` and any independent
`presentation_receipt`, composing phases without rewriting parent origin facts.
A missing child is partial/not-attempted and never resumed; host retry and
settlement execution are retired. Retained
[metadata-only registration](worktree-registration.md) is adoption history, never
native-created provenance. The settled-create witness permits only
[explicit provenance-qualified leftover recovery](worktree-leftover-recovery.md)
at pre-registry or registry-published/pre-create-ACK cuts; it is not create success,
retry authority or resolution of the original unknown Git phase.

## Edge Cases

### Cooperative owned-group cancellation

Lifecycle Git uses an owned process-group seam on the compile-gated Linux and
Darwin source targets. This is **cooperative cancellation**, not a sandbox,
universal descendant containment, or new setup authorization. Hooks/filters remain
trusted native code. Workers that escape into other groups/sessions are outside
the contract; ordinary Git hook background semantics are preserved on normal release.

The coordinator starts its own executable through the private fixed-version
`__ygg-worktree-anchor-v1` entry, handled before CLI flags or store construction.
The invocation is not authentication; unknown versions/extra arguments fail closed.
`Setpgid` makes the anchor its own group leader. Before reporting ready it checks
self-PGID and two distinct, direction-checked pipes: FD 3 reads control and FD 4
writes readiness. Readiness requires exactly byte `1` followed by EOF, within a
parent-bounded three-second allowance. The fresh close-on-exec control writer is
coordinator-only and is not inherited by Git.

Git joins the anchor's group. The anchor remains unreaped until the Git start gate
is permanently sealed. The admission closure permits only one start attempt,
including a failed attempt, and cannot remain usable after return. Only then is
the sole anchor wait armed. This pins the group identity across the owned launch
window; it is not an unconditional ABA guarantee if the coordinator dies during
fork/join or the anchor dies during an in-flight start.

One terminal control write commits an irreversible decision:

- **`R` (release):** healthy direct-process/output completion releases the anchor
  without killing the group. Git exit 0 or 7 does not change this release policy
  or reinterpret Git's exit semantics; ordinary background workers may continue.
- **`T` (terminate):** cancellation, scope failure or output uncertainty requests
  cooperative cleanup. Control EOF/read failure or invalid control also makes the
  helper terminate. The live helper signals only its own negative PID: group TERM,
  a two-second grace with TERM ignored by the anchor, then self-group KILL. The
  parent never signals a cached negative PGID; fallback uses only owned `Process`
  objects. Unexpected helper death also triggers direct-Git fallback.

Parent-death EOF before `R` is best-effort cleanup, not unconditional containment
or fork/join ABA protection. After committed `R`, later cancellation belongs to
the next stage and cannot upgrade release into termination.

### Output, settlement and unknown outcomes

Output collection uses explicit OS pipes with one collector per stream, each
retaining at most 64 KiB while draining excess bytes. Parent writer copies close
after every start/admission attempt. Direct-child `Wait` and stream completion are
independent: a nonzero `ExitError` cannot conceal a pipe-drain timeout. Both streams
share one two-second post-exit drain allowance, bounded by the original context;
after cancellation there is no fresh drain grace. Forced reader closure or a read
error records pipe uncertainty. All collectors and owned direct children are joined,
including panic/Goexit teardown, before returning; captures are inspected only after
collector completion. No output payload is promoted into semantic Git evidence.

On normal exit, drain uncertainty can consume two seconds before `T` starts its
two-second grace: roughly four seconds post-exit, plus scheduling/join time. On
cancellation, group TERM and the direct child's two-second `WaitDelay` overlap;
there is no fresh termination grace afterward. Helper termination waiting allows
two seconds plus one second of scheduling allowance (release waiting allows three
seconds). Startup/control failures or timed-out helper settlement are uncertain and
use owned-process fallback. These are not hard real-time bounds: actual process
`Wait`/kernel completion can exceed the allowance.

Private `GroupUncertain` records detected helper/protocol failure, not proof of
signal provenance or, when false, that all workers stopped. Even uncertainty before
Git starts retains the pending fence. Private `CleanupSettled` tells the coordinator
not to resample cancellation and contradict the committed cleanup decision; legacy
synthetic results without it receive one current context observation. The same
decision controls management-fence retention and cleanup-unknown classification.
Exit success, reaping, descriptor closure and descendant quiescence are distinct
facts: EOF is not containment proof. No PIDs are persisted, and this seam adds no
wire fields or dependencies. The direct command test helper retains its older
owned-direct-child mode; lifecycle Git uses the group seam.

Cancellation still means unknown, no attachment and retained pending-Git fences,
even after cooperative termination. Unconfirmed helper/reaping/pipes, lost durable
admission evidence, or ambiguous registration retains unknown evidence and a
repository-wide pending-Git fence. Losing evidence after Git also retains the
physical common writer fence.
Same-key replay returns recorded uncertainty; it never starts another checkout.

A nonzero command with a positively observed registration preserves its UUID and
checkout but keeps Git completion uncertain: metadata alone cannot distinguish an
original-hook error from an incomplete checkout/filter failure. No attachment or
presentation follows, and the result is not falsely called no-effects failure.

### Public gate and validation limits

Public native saved-plan apply is enabled; host execution is retired.
The [observation-only reconciliation route](worktree-reconciliation.md)
does not resolve phases or retry effects. A separate
[attachment-only retry](worktree-attachment-retry.md) handles clean,
healthy no-effect attachment failures with original consent and no repeated Git.
The separate [protected-removal guards/review](worktree-removal-guards.md) use original
creation provenance and consent without writes. The [internal removal coordinator](worktree-removal.md)
consumes that review through the Engine/public saved-plan wrapper, exact expected
absence, survivor checks and retirement/ACK. No new host settlement proof can be
published; known successful/unresolved host history remains a removal blocker
forever with this binary. Unknown Git/attachment resolution,
broader/managed attachment retry, owner recovery and
native macOS gates remain.
Arbitrary normal-exit descendant proof is **not** a new public gate: healthy `R`
deliberately preserves ordinary Git background semantics, rather than certifying
all descendants stopped.

Synthetic source checks and actual-binary fixtures do not establish production
host integration; cross-compilation is not native execution. Completed results,
timeouts and in-progress checks must be distinguished in the canonical ticket.
See the [removal validation boundary](worktree-removal.md#validation-boundary).
Current host-cleanup six-package full-check/race gates and Darwin arm64 CLI/core/UI/
store compile-only checks passed in the main owner's run; see
[current validation](../index.md#current-host-cleanup-validation).
Detailed validation evidence is maintained by
the main task owner in the canonical ticket, not duplicated here. This does not
claim native macOS runtime qualification, minimum Go 1.23 validation, full ticket
completion or human/installed acceptance. Darwin is an enabled, compile-gated source
target, not runtime-prohibited; native validation remains outstanding. Windows is
unsupported. No actual installation or user-store changes are part of this update.

## Example usage

Use the [public saved-plan examples](worktree-checkpoint.md#example-usage).
A create preview alone does not execute Git or guarded attachment; explicit apply
can do both. Configured hooks/filters remain trusted native execution.

## Related files

- [`public_workflow.go`](../../internal/worktree/public_workflow.go): public saved-plan guards and creation dispatch.
- [`placement_preferences.go`](../../internal/worktree/placement_preferences.go): bounded optional v1 placement defaults.
- [`legacy_create_presentation.go`](../../internal/worktree/legacy_create_presentation.go): retained independent child and read-only historical composition, no admission.
- [`internal/worktree/create.go`](../../internal/worktree/create.go): internal coordinator.
- [`internal/worktree/create_process.go`](../../internal/worktree/create_process.go): controlled native Git environment.
- [`internal/worktree/create_output.go`](../../internal/worktree/create_output.go): separately bounded output evidence and collector teardown.
- [`internal/worktree/process_anchor.go`](../../internal/worktree/process_anchor.go) and [`process_anchor_unix.go`](../../internal/worktree/process_anchor_unix.go): private helper entry, pipe checks and self-group signals.
- [`internal/worktree/process_group.go`](../../internal/worktree/process_group.go) and [`process_group_unix.go`](../../internal/worktree/process_group_unix.go): owned launch, terminal decision and settlement.
- [`cmd/ygg/main.go`](../../cmd/ygg/main.go): early private-helper dispatch before ordinary CLI handling.
- [`internal/worktree/attachment.go`](../../internal/worktree/attachment.go): consent and parent-owned attachment.
- [Guarded attachment](worktree-attachment.md): managed bridge and lease contract.
- [Ownership/receipt kernel](worktree-ownership.md): durable fences and replay.
- [Internal observation-only reconciliation](worktree-reconciliation.md): already-owned metadata publication, not creation recovery or retry.
