# Worktree host presentation

## Overview

The public saved-plan workflow supports explicit hosted open in `create` or exact
known `reuse` mode, combined initial create presentation, host retry and original-call
reconciliation. `create` means creating a host association, not another Git checkout.
The Engine calls `Present` once only after synchronized pending evidence and
healthy release of all leases. There are no production adapters or default launch.

The direct creation parent must be complete with known Git success and attachment
`unconfigured`, `succeeded` or `already_attached`, as qualified by
`hostedOpenParentReady`. Initialized consent requires valid, healthy attachment
effects; unconfigured consent requires positive original absence and nil effects.
An explicit successful attachment retry can provide readiness with exact lineage,
matching consent and safe all-attempt history. Alternatively, explicit hosted open
can [register an existing main, linked or detached checkout](worktree-registration.md)
with positive private-store absence. That typed parent has no attachment consent:
its absence observation is not consent or fabricated creation. Creation-parent
consent is copied, not recaptured; presentation uses no private-store session or
contents and never calls `Capture`.

Public `CreateParams`/`OpenParams` accept explicit `presentation` choices; see the
[public contract](worktree-checkpoint.md). Open without presentation remains
directory-only. Checkpoint `reviewed_public_workflow` advertises hosted open
preview/apply only for actual configured platform-capable adapters; the standalone
binary configures none. No Kitsune/UI provider, sockets or ambient endpoint is
supplied. Retained associations are not live runtime status or closure authority.

## API / Interfaces

### Explicit catalog and cooperative adapter

`hostAdapter` is a trusted in-process contract, **not a published provider wire
protocol**. Its five methods are:

| Method | Contract and current coordinator use |
| --- | --- |
| `Capabilities` | Read platforms, create/reuse modes and reference promises for the exact destination. |
| `InspectBinding` | Correlated topology observation; reuse requires the exact known binding. |
| `Present` | One synchronous selected-mode request with expected topology revision and exact checkout/root correlation. |
| `InspectPresentation` | Explicit reconciliation of the original call; never another presentation. |
| `CheckRemoval` | Complete closed/unbound attestation collected by the lease-free removal bridge. |

There is no `Close` or `Stop` method. Every adapter call must occur outside **all**
lifecycle-owner, managed-hook and private-store leases. Cancellation is cooperative;
the caller must not abandon work in a timeout goroutine.

An absent observation is not settlement, quiescence or retry permission. Explicit
host reconciliation can publish only a fresh correlated original-call reply as
positive settlement; absent/stale/unavailable/invalid replies remain unknown.
Settled `failed`/`none` requires a **permanent atomic idempotent tombstone** for that
call, including a late Present arriving after inspection. A momentarily idle
invoker or new owner epoch cannot supply that external guarantee.

`newHostCatalog` owns an immutable map of at most 128 explicit entries. Nil/empty
catalogs advertise no adapters and resolve no destination. Selection supplies an
`AdapterID`, `EndpointID` and expected host incarnation (`hostDestination.HostInstance`);
there is no ambient fallback. Adapter IDs are at most 64 bytes; endpoint and host
instance tokens at most 128. Tokens use only ASCII letters, digits and `-_.:/@`.
Duplicate adapter/endpoint pairs, nil adapters and incarnation mismatch refuse.
Catalog capabilities come only from actual injected adapters, not global public
capability arrays. Profiles can support `create` and `reuse`, with Linux and/or Darwin;
fresh execution additionally checks the current platform.

Profiles declare five reference promises: workspace, tab, pane, terminal and runtime
generation. Promised references are required and bounded to 128 token bytes;
unadvertised references must be absent/empty. Omission is not permission to invent
IDs, and no profile implies that every host has all five concepts. Binding evidence
also carries the exact destination and a bounded association revision.

### Coordinator and retained schema

- `Engine.reviewHostedOpen` performs a ten-second parent-bounded read-only review,
  without lifecycle ownership or metadata writes.
- `Engine.applyHostedOpen` owns acquisition, healthy `Close` and reacquisition;
  callers do not pass an already-held ledger. One parent-bounded 120-second context
  spans apply. Earlier cancellation/deadlines are never reset.
- `hostedOpenResult.Receipt` is the last confirmed durable publication.
  `ObservedHost` independently retains the immediate normalized reply;
  `Historical` denotes exact retained replay, not resumed work.

Internal action `hosted_open` is retained with `Receipt.Version = 1` in the same
`operations/<operationUUID>.json` collection. Original base intent fields are below;
current optional lineage binds reuse source/expected binding, retry predecessor/
digest, readiness retry/digest, public original open choices and combined-create
origin. Registration parents are explicitly typed by `parent_kind: register_existing`;
their initial deterministic child also binds `registration_origin`. Generic hosted
create/reuse and host reconciliation qualify that typed parent rather than treating
registration as creation. Persisted encoding is not a provider RPC protocol:

```text
version                  parent_operation_id
parent_intent_digest     parent_plan_digest
consent_digest           registry_id
checkout_id              checkout_ref
destination              mode                    # create or reuse
```

Target references belong in params. Top-level creation-ownership fields
`RegistryID`, `ProposedCheckoutID`, `CheckoutID` and `CheckoutRef` stay empty.
Git and attachment remain `not_attempted`, setup `not_requested`; only presentation
advances. No attachment effects, managed-hook digest, removal evidence,
create-only `LatestReconciliation` or `PreparedAbandonment` payload is allowed.
Hosted recovery instead uses bounded `HostedOpen.Reconciliation` evidence.

`Receipt.HostedOpen` (`hosted_open_evidence`) requires all ten immutable fields:

```text
version                     parent_revision
parent_identity_digest      parent_receipt_digest
parent_continuity_digest     review_scope_digest
root_identity_digest        profile
topology_revision           binding_observation_digest
```

The profile requires version, destination, platforms, modes and references; all
five reference booleans must be present, including false. Optional `result`
requires version, call, outcome, **settled** and effect, with optional binding.
Strict decoding rejects missing/null/unknown/duplicate or case-alias members;
omitted false/zero evidence cannot become authority. No raw native payloads or
adapter error strings are retained.

Parent continuity hashes **all parent facts except only outer `Revision`,
`OwnerEpoch` and `LatestReconciliation`**. Legitimate parent observations may advance
those three fields. Changes to worker origin, phases, effects or any other frozen
fact break joined-scope coherence and ACK, even if the rewritten parent would
independently still appear ready. Presentation never rewrites original parent
phase/origin facts.

## Data Flow

1. Review joins all retained receipts and registry relationships, qualifies a
   non-retired exact registered checkout and a qualified typed registration parent,
   direct creation parent or explicitly retry-ready creation parent, and
   checks all relevant history. It captures namespace controls, scope, physical
   parent evidence, continuity and root identity. Lease-free `Capabilities` and
   `InspectBinding` require absent binding for create or exact known binding for reuse,
   and prove reply capacity up front;
   metadata/Git observations are checked again for review coherence.
2. Apply acquires owner 1 using `AcquireOwner(..., false)`: no missing namespace is
   initialized. Safe exact historical lookup and joined-schema validation precede
   fresh catalog/host availability and new-admission capacity checks. Every retained
   state replays with zero adapter calls. Normal owner acquisition still performs
   Git qualification; this is not a claim of no Git probes in the whole workflow.
3. For fresh work, close owner 1, then repeat read-only capability/binding
   qualification outside all leases and compare reviewed evidence. Acquire owner 2,
   reconstruct the review and synchronize prepared then pending presentation
   receipts. Pending records `applying`, presentation `unknown`, origin
   `WorkerEpoch` and an exact physical-file/byte-digest worker ticket before `Close`.
   Failed publication or release means **zero `Present` calls**.
4. After release and immediately before `Present`, `qualifyHostedInvocation`
   checks original namespace/control identities and bytes, exact pending physical
   file/ticket, target entry and current parent relationships, checkout ref and
   root digest, without held leases. Mismatch leaves durable pending and makes zero
   presentation calls. This directed observation is a cooperative stale-target
   fence, not exclusion of external writers after it.
5. Call `Present` once, synchronously, using the remaining original context.
   Errors, cancellation and invalid replies normalize to the original correlated
   call with outcome/effect `unknown`, `Settled=false` and nil binding. The validated
   bounded reply is serialized and decoded into a **fresh zero value** before
   callbacks, isolating retained/returned evidence from producer-owned pointers
   mutated after return.
6. If the original context remains usable, acquire owner 3 for publication only.
   Requalify target ref/root, original namespace controls, exact pending file and
   origin ticket, unchanged target entry and frozen parent relationships. ACK
   allows unrelated valid metadata/registry progress and parent observations;
   it neither requires a whole-global-hash match nor blesses a fresh global baseline.
   Increment revision and publishing `OwnerEpoch`, preserving original `WorkerEpoch`.
   A new owner epoch grants no new presentation authority.

Successful completion requires a correlated reply with `Settled=true`,
`Outcome=succeeded`, mode-matching `Effect=created`/`reused` and an exact valid binding. Complete failure
requires **settled `failed`/`none` with nil binding**. Unknown remains uncertain with
pending presentation. Expired context gets no fresh ACK deadline or detached ACK
worker. Failed reacquisition/publication retains the last confirmed pending receipt
and independent `ObservedHost`, never an invented durable ACK. Uncertain publication
retains existing poisoned-owner/fence behavior.

## Edge Cases

### Combined initial create and explicit recovery

Initial create preflights an explicit create-mode destination before Git. Once
creation returns (including all lease cleanup), a directly ready parent admits an
independent deterministic child UUID derived from the create UUID. The response
keeps `receipt` for Git/attachment and `presentation_receipt` for the child and
composes phases/outcome without rewriting either parent's origin facts. Child
admission/qualification failure after Git is partial/unknown, not a no-effect
refusal or fabricated failed child. A missing child reports presentation
`not_attempted`. Original create replay only composes retained history: it never
starts or resumes a child.

Explicit `operation.retry --stage host` with a distinct AttemptID can admit a
positively absent initial stage for the same reviewed create intent, or retry a
settled failed/no-effect child in a single validated lineage. It cannot overwrite
unknown history or choose a newest-looking UUID. `operation.reconcile --mode host`
inspects the original call outside all leases, then requalifies physical/control
evidence and publishes a bounded latest proof. It never invokes Present. A positive
success may settle uncertainty; positive failed/no-effect needs the permanent
late-call tombstone described above. Missing/unknown observations retain fences.

### All-history fences, removal and recovery

- Every relevant retained prepared, pending or unknown hosted operation blocks new
  presentation for that checkout **across endpoints**. Unknown/timeout never
  authorizes another `Present`, including after owner-epoch changes.
- Retained success blocks fresh create presentation for the same adapter/endpoint
  even if host incarnation changes. All records matter, not UUID order.
- Only complete, settled failed/no-effect history removes that operation's binding
  fence. Explicit reviewed retry binds its predecessor and original consent;
  exact own replay returns its own history without adapter calls, subject
  to normal ownership and safe joined metadata validation.
- Known hosted successes require exact complete closure attestations through the
  [lease-free removal bridge](worktree-removal.md); unresolved history remains
  fenced. Neither omitting a host, old-checker claims, force nor acknowledgement
  bypasses known/unknown bindings. Complete valid failed/no-effect history is not
  itself a binding block; all other removal guards still apply.
- Even pristine prepared hosted-open receipts are intentionally **ineligible** for
  prepared abandonment and create-only observation reconciliation. Pristine
  prepared work remains fenced; pending host work has the separate explicit
  settlement route above, not automatic resume or another Present.

Generic `Prepare`, `BeginPhase` and `FinishPhase` cannot mint or advance this kind.
Common and direct kind validators reject cross-kind hosted evidence and foreign
proof payloads. Joined registry validation includes hosted-parent relationships,
but checkout origin ownership remains on its typed creation/registration parent,
never on a hosted child. No new binding
collection or dependency is introduced.

### Capacity and compatibility

Existing count, active and total reservations remain unchanged: 64 KiB per receipt
with 8 KiB reserved growth, a normalized immutable admission base at most 56 KiB,
and existing namespace/registry budgets. Normalization strips `Result` on a copy,
without mutating retained evidence. The **entire encoded result field**, including
field framing, is at most 4,096 bytes; the exact call and maximal promised reference
profile must fit before effects. ASCII tokens prevent JSON/HTML escaping from
expanding token bytes sixfold. Hosted receipts prohibit create-only observation
and abandonment slots. Their own recovery proof is bounded to 2,047 bytes; reply,
proof and mutable envelope share the existing 8 KiB reserve. Every save still
enforces 64 KiB; reserved space does not guarantee I/O
or synchronization success.

This is unreleased v1 action/field work, not a schema-version bump or legacy
migration. Older strict readers reject new action/evidence. Current readers require
the continuity hash; earlier hosted evidence lacking it is not adopted. Do not
strip fields, rewrite history or delete metadata to force compatibility.

### Validation boundary

Synthetic adapter and coordinator fixtures cover actual synchronous `Present`,
strict profiles/replies, physical replacements, parent continuity, history fences,
reply copying and failed ACK. Callback fixtures actually acquire and healthily
close a lifecycle owner and check private/managed-lock absence, rather than merely
asserting lease freedom. These exercise internal contracts, not a production host
or installed workflow.

Historical initial-host checkpoint evidence: focused Linux tests, the full verbose
check and instrumented race checks passed
with actual-binary fixtures enabled. Darwin arm64 test binaries cross-compiled;
that is not native execution. The canonical ticket records command timeouts,
diagnostic reruns, final exit statuses, test-only race exit-delay settings and
cleanup evidence rather than duplicating that ledger here. Current reuse, host
retry, positive original-call settlement and generic removal bridging are later
source behavior, not qualified by that historical result. Latest validation is
[main-owned](../index.md). Owner recovery and production Kitsune
integration remain absent. Native macOS, minimum-Go, installed
acceptance and full-ticket acceptance are not established by synthetic fixtures
or cross-compilation. The actual user store and global runtime remain untouched.

## Example usage

Public flags and strict preview/apply examples are in the
[lifecycle contract](worktree-checkpoint.md#example-usage). The standalone binary
has no adapters, so host flags cannot launch it implicitly. Internal schematic:

```text
explicit catalog = synthetic adapter + endpoint + expected host incarnation
review = engine.reviewHostedOpen(context, source, fresh operation UUID,
                                registered checkout UUID, destination, catalog)
result = engine.applyHostedOpen(context, identical review, catalog)
    -> last confirmed Receipt + independent ObservedHost
engine.applyHostedOpen(context, identical review, nil catalog)
    -> Historical Receipt; zero adapter calls; no resume
```

The Engine owns every owner lifetime. A failed or pending result does not grant
permission to call the adapter directly or invent replacement operation IDs.

## Related files

- [`create_presentation.go`](../../internal/worktree/create_presentation.go): deterministic independent child, composed outcomes and absent-stage retry.
- [`hosted_recovery.go`](../../internal/worktree/hosted_recovery.go) and [`hosted_recovery_lineage.go`](../../internal/worktree/hosted_recovery_lineage.go): positive settlement, exact reuse and retry readiness.
- [`public_hosted.go`](../../internal/worktree/public_hosted.go) and [`public_workflow.go`](../../internal/worktree/public_workflow.go): original public choices, saved plans and explicit stage routing.
- [`removal_bridge.go`](../../internal/worktree/removal_bridge.go): lease-free closure/unbound attestations.
- [`host_adapter.go`](../../internal/worktree/host_adapter.go): five-method contract, catalog, tokens, profiles and result bound.
- [`hosted_open.go`](../../internal/worktree/hosted_open.go): Engine review, release/invoke/reacquire and final invocation fence.
- [`hosted_open_state.go`](../../internal/worktree/hosted_open_state.go): schema, continuity, typed tickets, history and removal fence.
- [`hosted_open_scope.go`](../../internal/worktree/hosted_open_scope.go): coherent all-kind review observations.
- [`receipts.go`](../../internal/worktree/receipts.go), [`intent.go`](../../internal/worktree/intent.go) and [`registry.go`](../../internal/worktree/registry.go): common decoding, intent and joined relationships.
- [`reconciliation.go`](../../internal/worktree/reconciliation.go) and [`prepared_abandonment.go`](../../internal/worktree/prepared_abandonment.go): headroom and excluded recovery routes.
- [`removal_admission.go`](../../internal/worktree/removal_admission.go) and [`removal_state.go`](../../internal/worktree/removal_state.go): conservative retained-history removal checks.
- [`host_adapter_test.go`](../../internal/worktree/host_adapter_test.go), [`hosted_open_state_test.go`](../../internal/worktree/hosted_open_state_test.go) and [`hosted_open_test.go`](../../internal/worktree/hosted_open_test.go): synthetic contracts and integration callers.
- [Ownership](worktree-ownership.md), [creation](worktree-create.md), [attachment retry](worktree-attachment-retry.md), [removal](worktree-removal.md), [prepared abandonment](worktree-prepared-recovery.md) and [public checkpoint](worktree-checkpoint.md).

[Architecture index](index.md)
