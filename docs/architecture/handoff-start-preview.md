# Start profiles, review and local payload staging

## Overview

### Implemented command and effect boundary

`ygg handoff start --profile FILE --machine SSH_ALIAS --branch BRANCH [--base REF] [--operation-id UUID]`
now produces a bounded local JSON preview. Base defaults to HEAD; an omitted
operation ID is allocated once and returned. Production preview requires Darwin
arm64, keeping the Mac-owned Git producer boundary. Help/parsing and profile
validation do not need a producer host; Linux integration tests use the private
planner only with owned synthetic repositories.

**The default invocation cannot apply a plan, create a branch/worktree, capture
source or retain a payload.** The separate explicit local-execution invocation
below is required for those local effects. Neither path runs project commands,
installs tools or contacts SSH. There is no `--apply` flag or implicit next-stage
execution. The default invocation's disposition is
`preview_only`; failures are `refused` with a null plan. The help explicitly calls
out that nothing is created or sent. A preview reserves no path or branch.

The dispatcher runs before private-store default/initialization paths. Global `-C`,
data-root and state-root overrides are refused as JSON before profile/store access;
the profile is the single explicit root selection for this local review.
This is code availability, not an installed/qualified end-to-end Mac command.

### Separate read-only readiness interface

`ygg handoff start --check-readiness --profile FILE --machine ALIAS --plan-file FILE [--json]`
is a distinct Mac arm64-only local sample, requiring an updated installed binary.
It accepts the complete saved preview, not confirmation/quiescence, branch/base,
operation-ID, interactive or execution flags. It regenerates and compares the full
preview with the pinned base, repeats local admission and samples the existing
operation-storage anchor, positive physical APFS/HFS proof and at least 2 GiB free.
Missing roots/parents are planned read-only, not created or permission-repaired.
It never calls `Begin`, creates directories, acquires hook fences, applies lifecycle
plans, captures source, publishes payloads or contacts SSH.

Its always-JSON envelope is `ygg.handoff.start-readiness-cli.v1` (version 1), with
`result`, not `plan`/`local_start`. The `ygg.handoff.start-readiness.v2` result for a
v2 preview adds `operation_storage: {disposition, create}`: `existing_private` with
an empty list, or `will_create` with ordered `{path, mode: 448}` entries (decimal
JSON `448` is octal `0700`). Legacy previews retain the v1 result without this field
and require existing storage. The result binds
`operation_id`/`plan_digest`; success is `local_checks_passed`, with
`local_checks: "sample"` and both `remote_send`/`source_apply` set to
`qualification_blocked`. Refusal has a null result and classified error, optionally
structured `ReadinessIssue` details. Configuration origins/keys are sanitized and
redacted; values, raw commands and raw stderr are not returned. Local paths may be
included. This is not `local_ready`, consent, reservation or native qualification.
Both Send and Apply fixed gates remain closed; destination native qualification
remains unrun. The [readiness guide](../guides/handoff-readiness.md) owns operator
steps, the illustrative unrun Mac command and stale-preview handling.

## API / Interfaces

### Closed external profile

The external selection contract is `ygg.handoff.profile.v2`, integer version 2;
legacy `ygg.handoff.profile.v1`, integer version 1, is still accepted. Every
field is required, including empty excluded arrays. Maximum input/canonical bytes:
64 KiB. Duplicate/unknown/exact-case aliases, nulls, omissions, invalid Unicode and
fractional/exponent integer spellings refuse. Profiles contain **data and intent,
not approvals, callbacks or shell arguments**.

| Field | Meaning |
| --- | --- |
| `id`, `revision` | Stable safe slug and positive revision, included in canonical digest. |
| `source_dir` | Explicit clean physical source checkout root. |
| `worktree_parent` | Placement parent; target name freezes as `handoff-<operation UUID>`. |
| `operation_root` | Mac retained payload-byte/journal root, not a worktree. Preview plans missing storage; only confirmed Start can create its exact reviewed chain on proven physical storage. |
| `lifecycle_state_root`, `lifecycle_data_root` | Explicit lifecycle namespaces, not home/default selection. |
| `destinations[].ssh_host` (v1: `remote.ssh_host`) | Safe alias selected exactly by `--machine`, not user/password/option/command text. No SSH/config lookup. |
| `destinations[].address_family`, `destinations[].root` (v1: `remote.*`) | Explicit auto/ipv4/ipv6 and Linux Git-free destination workspace parent. Separate namespace, not created by operation-root preparation. |
| `policy.paths`, `policy.excluded` | Nonempty exact portable file list and explicit nonnil excluded prefixes, sorted/bounded. No globs or recursion. |

V2 replaces `remote` with 1–32 `Remote` entries in `destinations`; all other fields
are shared. Every entry, including unselected destinations, is validated. Duplicate
exact aliases refuse. `--machine` is required even for one entry and is the
case-sensitive literal `ssh_host` alias itself, not a separate machine mapping.
There is no default, override or independent host discovery. Selectors are bounded
to 1–128 ASCII characters matching `[A-Za-z0-9][A-Za-z0-9._-]*`; repeated, empty,
malformed or unmatched CLI selectors refuse. V1 permits omission; when supplied,
the selector must exactly assert its embedded `remote.ssh_host`, never replace it.

Resolution returns the unchanged v1 internal profile with the selected remote and
shared fields. Internal profile `Version = 1` and profile digest resolution remain
unchanged; external v2 profiles are unaffected. Preview version is independent:
new default previews are v2, while old v1 preview digests/history remain readable
without migration or new creation authority. Selected alias/root/family plus shared data and revision bind the
saved plan. Changing them requires a new preview. Valid unselected edits or
destination reordering do not invalidate it unless revision changes; malformed
unselected entries still refuse the complete profile.

The separate [internal SSH transport](handoff-sshpeer.md) binds this resolved v1
profile digest and selected alias/family/root, plus explicit caller-configured local
SSH and remote-helper path/digest selections and a narrow environment. It adds no
profile fields or user `--ssh` flags. Its constructor only inspects local artifacts;
library Control/StartReceive calls can invoke SSH, but neither Start path calls them.
It reuses generic `InspectPinned`/`LaunchPinned` on Linux amd64/arm64 plus an internal
Darwin arm64 candidate; SSH New/Identity use `InspectPinned`, not `localpeer.New`.
Typed local helper transport stays Linux-only; Intel Mac and other launcher platforms
refuse. Darwin named-path execution requires cooperative stable writers and native
Mac/SSH runtime qualification remains pending. This changes neither Start path's
effect boundary nor the blocked public coordinator gate. The separate
[send command](../guides/handoff-send.md) now offers offline intent and explicitly
approved SSH metadata review; its execution attempt remains qualification-blocked.

Local roots must be clean absolute paths (no `~` expansion) with conservative NFC/case-fold overlap
checks; planning additionally requires physical spelling. The worktree parent can
contain the source as a sibling but cannot be inside it. Operation/state/data roots
are pairwise disjoint and outside source/placement roots and actual Git metadata/target.

`LoadSelectedProfile` uses the same acquisition checks as v1-only `LoadProfile`,
reading only the explicitly selected effective-user-owned regular file: bounded,
single-link, no group/other write, symlinks or unsafe bits, before/after identity/metadata checks.
It must be outside source, operation and lifecycle/data roots. The CLI reopens it
after planning and compares canonical digest before emitting. Changed intent refuses;
textual key ordering/whitespace is not new intent. Cooperating file/parent stability
is required; this is not a hostile-FS atomic loader.

Actual hostnames, inventories, private paths and profiles stay outside product
source. No profile/catalog/credential search or account configuration is performed.
A loaded profile never grants source capture, transfer or apply authority.
`--profile` remains a FILE path, not a registry name. The suggested operator location
`~/.config/yggdrasil/handoff/profiles/my-project.json` is not automatically looked up;
there is no profile setup command. See the [operator guide](../guides/handoff-profiles.md)
for a complete v2 example and distinct preview/local-effect commands. Format support
does not establish installed/native acceptance or open any production gate.

## Data Flow

### Native read observations and safety

The planner:

1. Validates/clones profile/arguments, with a ten-second overall context.
2. Uses existing lifecycle discovery to bind repository/common Git directory and
   selected physical checkout reference; refuses bare/prunable/unavailable sources.
3. Refuses grafts/replacement refs, unsupported index flags, gitlinks/submodules,
   unsupported native configuration and conversion attributes before status can
   invoke conversions or enter a nested submodule configuration domain. Configured
   inactive drivers alone are not a refusal; whole-checkout admission below applies.
4. Checks native Git cleanliness for tracked/staged/ordinary untracked changes;
   no stash/reset/index refresh or hidden dirty baseline is created.
5. Resolves the requested base to an exact commit, reads committed tree metadata
   and requires each selected path to be a tracked regular/executable bounded blob.
6. Calls existing `Engine.Handle` with a **create preview only**: fixed UUID/branch,
   exact base/target, nil presentation and no apply/effect fields.
7. Rechecks identity/inventory, cleanliness, HEAD, ref resolution and declared-tree
   digest, then freezes full local plan/evidence and digest. CLI rechecks the profile.

Guarded Git read probes use fixed argument vectors, optional locks off,
hooks/fsmonitor off, inherited Git controls scrubbed, no lazy fetch and no
system/global Git config or attributes. That guarded view is **not** the whole
admission scope: separate fixed native metadata probes retain native configuration
and default system/global attributes, rejecting inherited Git/hook controls rather
than silently changing native mutation policy. Configuration names/scopes/origins
are inspected before and after assessment; command values are not diagnostic input.

Configured LFS/other drivers' clean/smudge/process/required keys are allowed only
when no `filter` or `working-tree-encoding` attribute is declared (even unset/false)
across source HEAD, the requested base's **whole commit tree**, and working/cached
views of the tree/index path union. Guarded working/cached attributes are also
checked before status. A README-only export selection is not an exemption from
whole-checkout admission. Includes/conditional includes, worktree configuration,
repository `info/attributes`, explicit `core.attributesFile`, unknown driver settings
and unsupported/unknown core contexts fail closed on presence regardless of value.
No driver is disabled and no global configuration is repaired to obtain a different
cleanliness certificate or bypass native mutation policy. Native Git must support
`check-attr --source`; the existing Git 2.31 core minimum does not establish that
capability, and no automatic installation follows a failed probe.
Configurations/writers must cooperate and stay stable; this is not a native-code
sandbox or universal hard-I/O deadline guarantee.

Git status can inspect tracked contents and attribute metadata internally, not
only filenames in the export policy. Selecting a repository for preview permits
these native read observations; it is not the source reader's selective-byte grant.
Ignored nonselected dependencies/private files are not automatically inventoried
or exported; ignored-source exceptions are unsupported in this first slice.

Lifecycle preview observes registry/receipt/preferences metadata even with explicit
placement. It does not initialize ownership/private stores, attach files or acquire
effect consent. No private payload/allowlist capture is selected by no-presentation
preview. Do not describe it as operational-content-read-free. Local Git creation
uses the stricter helper/private-store admission below, without changing lifecycle's
general hook/helper/attachment policy.

## Output, evidence and limits

Local output `ygg.handoff.cli.v1` wraps the default `ygg.handoff.start-preview.v2`
(version 2): profile/policy digests, source inventory/ref/HEAD, pinned base, exact
declared files, remote intent,
future operation root, complete public lifecycle plan/evidence and warnings. Entire
JSON is bounded before writing; maximum preview/envelope1MiB. Errors are sanitized
with null plans. This local plan contains paths for operator review; do not ship
it wholesale or treat its nested lifecycle plan as handoff apply permission.

V2 requires `root_creation_effect`, contract `ygg.handoff.operation-root-plan.v1`:
`operation_root`, disposition `existing_private` or `will_create`, `ancestors` with
ordered existing path/device/inode/UID/mode identities, and ordered `create` entries
with exact paths and mode `448` (`0700`). The nearest existing ancestor anchors the
missing suffix; there are at most 16 missing directories and 64 path components.
Identity and planned effects enter the reviewed digest; capacity and timestamps do
not. A legacy `ygg.handoff.start-preview.v1` has no root effect and can only use an
existing private root. Saved decoding/refresh preserve its original encoding and
digest; do not hand-edit a v1 plan into v2. Request and review a fresh v2 preview
from an updated installed binary before authorizing creation.

Blob IDs and committed sizes/modes are **Git provenance**, not content SHA-256 or
actual bytes after checkout filters/platform behavior. No capture/approval/durability
is inferred from a digest, UUID or clean sample. Actual bytes must be verified later.

Git output <=8MiB per probe; tree/index <=100,000 records; selected paths <=20,000
within profile bounds; selected blobs <=64MiB each/1GiB aggregate. Lifecycle adds
its own request/response/namespace bounds. Limit/identity/dirty/filter failures refuse
rather than return partial plans. Native commands/filesystem syscalls are not
claimed universally sandboxed or interruptible.

## Example usage

### Reviewed local execution

```text
ygg handoff start --execute-local --profile FILE --machine SSH_ALIAS --plan-file PREVIEW.json --confirm-plan DIGEST --quiescent
```

This is a distinct **Mac arm64-only** effect path, not a complete remote Start.
`PREVIEW.json` is the complete plain plan or successful preview CLI envelope. The
owner-controlled, single-link, bounded regular file must retain every field,
including zero values and full nested lifecycle evidence. Duplicate/unknown fields,
incomplete plans, bad digests and changed profiles refuse. `--confirm-plan` requires
the exact lowercase hexadecimal plan digest; `--quiescent` acknowledges stable source,
configuration and cooperating writers. Profiles/digests alone never grant permission.
Repeat the preview's exact machine on local execution; v2 requires explicit selection
again, and any selected/shared intent change makes the plan stale. V1 retains the
optional exact-host assertion behavior described above.

Execution regenerates and compares the full preview before preparing storage or
reserving the operation.
The requested base is now the reviewed pinned commit, not a newly resolved symbolic
ref. Source HEAD/inventory/identity and all remaining intent must still agree.

The first local slice deliberately refuses rather than suppresses checkout helpers:
active conversion attributes, hook, fsmonitor, attributes/include and related
unsupported helper settings (configured inactive drivers may pass the whole-checkout
assessment above); inherited Git/hook-bridge controls; ordinary `post-checkout`, `reference-transaction`
and `post-index-change` hooks; managed-hook artifacts; base-tree gitlinks; and any
existing repository private store. Configuration assessment reads names/scopes/origins,
not private values or payloads. Admission repeats before creation and before source capture.
The additional metadata-only `Engine.WithCreateAdmission` callback runs before
lifecycle effects where possible and again immediately before native creation
inside the existing lifecycle owner/admission and hook fences. Approval, durable
evidence and hook fences are rechecked after the callback; it cannot relax them.
Replacement refs and grafts are refused again at this final launch boundary.
Post-create admission and cleanliness checks precede capture of the new checkout.
There is no setup, private attachment or host presentation request. These samples
require cooperative configuration stability; they are not a hostile-writer lock.

Earlier configured-any-filter refusal descriptions belong to the historical first
slice, not current inactive-driver admission. Existing serialized preview warnings,
legacy preview/record formats and digest contracts remain unchanged; do not edit a saved
plan to reconcile historical wording. Stale plans require a fresh complete preview.

The operation root must be physical, effective-user-owned, exact `0700` with no ACL,
outside source/Git/worktree-placement/lifecycle roots. Existing ancestor directories
must have trusted ownership and safe modes/flags/privacy. Darwin permits only the
ordinary HOME non-inheriting deny-delete-only ACL on ancestors, not private roots;
the held anchor must also be effectively writable/searchable. Other unsafe ACLs,
immutable/append/inherited or unknown flags, unsafe metadata and unavailable proof
refuse without chmod, ACL changes or other repair.

The shared bounded native APFS/HFS physical-storage proof and at least **2 GiB** free
are checked on the held existing anchor before creation, then on the held final root
during confirmed Start. Capacity is sampled, not reserved. Preparation uses
descriptor-relative create-only mkdir for exactly the approved missing chain, with
child/parent synchronization and binding/privacy revalidation. It does not use
`MkdirAll`, adopt `EEXIST`, chmod, retry or roll back. Protected roots and their
physical aliases are revalidated throughout; drift prevents successful LocalReady.
`payload.BeginHeld` reserves the operation through the **same held final-root FD**,
not a reopened replacement pathname. The existing kernel then creates the Git
worktree under the separate designated Mac `worktree_parent`.
At 128 operation-root entries reservation refuses; existing operations are never
overwritten, adopted, replayed or automatically removed.

## Edge Cases

### Creation before reservation and uncertain outcomes

The v2 `local_start` adds independent `root_creation` (contract
`ygg.handoff.operation-root-result.v1`) and `operation_reservation` reports. Root
disposition is `existing_private`, `created`, `partial` or `unknown`, with the known
ordered `created` prefix and optional `attempted_path`. Reservation is separately
`not_attempted`, `created`, `existing` or `unknown`. A known path is diagnostic,
not proof of durability. Sync/close failures can make an outcome unknown while
preserving known created paths; final held-root check/close errors preclude success.

**Directory creation can precede any durable operation record.** A crash between
preparation and reservation can leave private empty directories with no `intent.json`
or operation namespace. Retain any delivered report and known created paths, inspect
the filesystem/evidence, then obtain a fresh plan and explicit review for a new
attempt. Do not blindly rerun, adopt collisions, infer no effects from a missing
record, or perform implicit rollback/cleanup. These syncs are not a cross-directory
power-loss transaction.

An exclusive operation namespace retains `intent.json` with the complete reviewed
plan and newly allocated workspace/incarnation IDs. Create intent and result are
recorded separately around the **existing lifecycle saved-plan/apply engine**. Only
a new, complete successful creation with matching repository/base/path/checkout
lineage can advance. Historical, partial or unknown outcomes stop for inspection.
The successful checkout is never rolled back if payload production fails.

### Retained payload and acknowledgement

`internal/handoff/payload/` owns private `0700` operation/payload/files directories
and `0600` evidence/blob files. It captures the exact approved checkout selection,
streams each file through the capture reader to ordinal `files/%06d.bin` members,
syncs and re-hashes retained bytes, then repeats full selected capture before
publishing the manifest. Raw files do not introduce archive/link extraction semantics.
The manifest records the **actual checkout bytes and executable intent**, not Git
blob bytes; normal platform/EOL conversion can differ from committed provenance.
Policy paths remain exact and no unselected/private files become payload members.

Readiness is written to a private staging name, synchronized and closed, then
published with a create-only hard link; the staging link is removed and directory
synchronized. Failures before publication do not create a new final marker. After
publication, unlink/sync/acknowledgement failure may leave a complete visible marker:
`ErrPublication`/`publication_unknown` is **not success or permission to retry**.
Marker presence alone never establishes an acknowledged/durable completed operation.
Record serialization accepts only trusted size-bounded caller values; its1MiB limit
bounds persisted evidence, not arbitrary caller allocation. Existing formats/receipts
and unrelated worktree/store behavior are unchanged.

Only acknowledged creation, payload verification/publication and result recording
return `local_ready`. JSON `local_start` retains operation/worktree paths and independent
Git/payload/lifecycle outcomes on partial/unknown errors; native errors are sanitized.
`payload-started.json`/`payload-result.json` preserve the export-stage boundary.
Interrupted or uncertain work stays private for explicit inspection, not automatic
resume or rollback. Syncs are not a hardware-independent power-loss transaction;
cooperating writers must remain quiescent and filesystem calls are not universally
interruptible. No source apply, SSH invocation or remote readiness is implied.

Send requires the saved complete successful local-ready CLI envelope, not the plain
result or a payload readiness marker, and the original successful exit/output
observation. Its `--acknowledge-local-ready` is a trusted local assertion, never
inferred from retained metadata. [Send orchestration](handoff-send.md) validates
create/payload provenance without recreating the checkout, recapturing, invoking Git
or replaying Start. Send requires the exact `--machine` even with a v1 profile.

For v2 history, saved LocalReady decoding requires a successful root report and
`operation_reservation: "created"`; reopening validates that report against the
exact retained preview effect. Legacy v1 history remains accepted without the new
fields. Neither report nor a marker replaces the original successful exit/output
observation and ACK. Public Send and source Apply fixed gates remain closed.

The separate [local-file Collect candidate](handoff-collect.md) reuses the same strong
acknowledgment and strict complete historical records, not payload marker adoption.
`ReadyInspection.Checkout` now exposes historical `CheckoutProof` only after full
create-result validation: repo/namespace/checkout UUID/ref/path/branch/base commit.
Collect revalidates current discovery/registry and affected paths before/after review;
this addition is neither current checkout truth nor apply authority. Its separate
current ingress policy does not replace the exact historical profile/source policy.

## Verification and next slice

This documentation update ran no operator filesystem commands, tests, builds,
installation or Mac commands. Current source availability is not installed-release
or native acceptance. The checkpoint evidence below is historical, not validation
of the new operation-root preparation path.

Owned synthetic TS/Python repositories test both effect-free preview and real local
lifecycle creation plus payload verification through private Linux test seams.
Admission refusals, helper non-execution, historical/partial/unknown results, retained
checkout on payload failure, create-only operation replay refusal and staged-marker
I/O/publication failures are covered. CLI tests use explicit owned files and private
callbacks; no runtime backend/platform bypass exists. Start and CLI test binaries
cross-compile for both Darwin architectures; Intel production remains unsupported.
Native Mac Start has not executed; cross-compilation is not that evidence. Earlier
native capture evidence is not relabeled as Start or new streaming-path tests.

The [Git-free stream](handoff-transfer.md), [guarded destination staging](handoff-staging.md)
and [receive helper/retained sender](handoff-receive.md) are implemented separately.
They are now composed by a separate [send review/attempt command](../guides/handoff-send.md),
with optional [interactive composition](../guides/handoff-interactive.md), not implicit
effects in classic Start. The [coordinator](handoff-coordinator.md)
keeps public execution qualification-blocked; the [native destination fixture bundle](../plans/destination-native-qualification.md)
is prepared but awaits separately selected native evidence and owner review. Native
Start, runtime qualification of the internal Darwin arm64 transport candidate,
helper/SSH and destination qualification and end-to-end Start-send acceptance
remain separate. Real source policy/operator
paths and transfers require explicit review; no application setup, real-profile
execution, live SSH Collect or automatic deployment follows from this local slice.
Local-file Collect recovery/review and separate [Apply](handoff-apply.md) now exist;
public Apply execution and native usability qualification remain blocked. Its [privacy implementation](handoff-collect.md#darwin-fd-privacy-protocol)
is updated and source-reviewed; native ordinary-root validation remains pending.
The independent [read-only Linux Collect producer/helper](handoff-remote-collect.md)
now opens an exact already published workspace using caller-known baseline and
original receipt/zero-exit ACK assertion. It does not replay Start, create a remote
namespace or change these qualification gates. The separate
[SSH Collect client](handoff-ssh-collect.md) now reviews/captures and adapts that
envelope internally; it neither replays Start nor bypasses blocked public Send,
and native recovery/runtime qualification remains pending.
See [helper build operations](../operations/handoff-build.md) and the
[finite completion checklist](../plans/handoff-completion.md) for current delivery scope.

## Related files

- [Preview and versioned refresh](../../internal/handoff/start/preview.go),
  [types](../../internal/handoff/start/types.go) and [saved decoding](../../internal/handoff/start/saved.go)
- [Root effect/report types](../../internal/handoff/start/operation_root_types.go),
  [held-root preparation](../../internal/handoff/start/operation_root_posix.go) and
  [storage admission](../../internal/handoff/start/operation_root_admission.go)
- [Darwin held-FD privacy](../../internal/handoff/start/operation_root_darwin_arm64.go)
  and [ACL/filesec policy](../../internal/handoff/start/operation_root_privacy.go)
- [Readiness](../../internal/handoff/start/readiness.go),
  [execution](../../internal/handoff/start/execute.go),
  [held reservation](../../internal/handoff/payload/store.go) and
  [saved LocalReady validation](../../internal/handoff/start/local_ready.go)

[Architecture index](index.md) · [Lifecycle contract](worktree-checkpoint.md) ·
[Remote handoff plan](../plans/remote-handoff.md)
