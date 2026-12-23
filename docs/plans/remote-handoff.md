# Remote development handoff proposal

**Status: active ARC-0060 plan; code paths implemented, native/operational release
blocked.** Intel Mac capture remains unsupported; full workflow acceptance is incomplete.
The [finite completion checklist](handoff-completion.md) owns current acceptance
gates. [Apply](../architecture/handoff-apply.md),
[interactive Start/remote Collect](../guides/handoff-interactive.md) and
[main/helper builds](../operations/handoff-build.md) are implemented. Public Send's
fixed qualification and public `collect.Apply` remain blocked; opening either requires
separate reviewed code/admitted-qualification decisions after evidence, not flags,
bootstrap files or human ACKs alone.
See the [current pure-data contract](../architecture/handoff-manifests.md) for what
exists, plus the [separate local capture adapter](../architecture/handoff-capture.md).
A [Start adapter](../architecture/handoff-start-preview.md) now loads an explicit
external profile, previews clean-source/lifecycle creation without effects, and
offers separately confirmed local creation plus retained verified payload staging.
Its v2 external profile now selects an exact declared destination with `--machine`;
this is configuration availability, not installed/native acceptance or a new gate opening.
Separately approved [destination staging](../architecture/handoff-staging.md) now
receives an exact stream into a new private tree with verification/publication and
partial/unknown accounting. The [receive helper/retained sender](../architecture/handoff-receive.md)
now connects guarded receive commands and strict ACK handling to snapshot export;
classic Start does not send implicitly; optional interactive composition is linked above. A separate
[operator send command](../guides/handoff-send.md) now continues acknowledged local
readiness through offline intent and explicitly approved SSH metadata review, then
calls only the still qualification-blocked public execution API; it sends no source.
The [review-only coordinator](../architecture/handoff-coordinator.md) now negotiates
protocol/policies and composes privately tested transfer accounting. Public effect
execution remains qualification-blocked; no peer metadata or caller flag opens it.
A separate [pinned local-process adapter](../architecture/handoff-localpeer.md)
now exercises owned real child-process protocol fixtures and a metadata-only
real-helper smoke. It adds no SSH, installation or native receive qualification.
The separate [internal SSH adapter](../architecture/handoff-sshpeer.md) now reuses
generic `InspectPinned`/`LaunchPinned` on Linux amd64/arm64 plus an internal Darwin
arm64 candidate without duplicating lifecycle code. Typed `localpeer.New` and local
helper transport remain Linux-only; Intel Mac and other launcher platforms refuse. It
binds the resolved v1 profile digest and selected alias/family/root, explicit local
SSH path/digest, expected remote-helper path/digest, workdir and narrow environment.
SSH `New`/`Identity` use `InspectPinned`, not `localpeer.New`, for local artifacts,
work lease and observation-facility inspection only; library Control/StartReceive can actually invoke
SSH. Remote helper digest is configured provenance, not remotely verified attestation.
Existing trusted stable SSH config, dependencies, credentials and known-host trust
are prerequisites, not automatically scanned or repaired. No profile fields or user
`--ssh` flags are added. Send takes a separate explicit closed transport file;
transport `machine` asserts the selected alias exactly, never selects or overrides
it. Send requires `--machine` even with v1. No execution gate is opened; see
[send ownership/contracts](../architecture/handoff-send.md).
The [singleton Btrfs candidate](../architecture/handoff-btrfs.md) now adds a separate
held-FD filesystem/member/subvolume/resource proof with synthetic evidence and a new
destination policy identity. It is not blanket compatibility or native acceptance.
An [explicit-root native destination fixture bundle](destination-native-qualification.md)
is prepared for separately selected operator execution. Building/verifying it does
not query a native target or open any execution gate.
An [offline report reviewer](../../tools/destination-evidence-review/README.md) checks
supplied evidence consistency against explicit expectations and separately observed
exit status; it neither authenticates evidence nor grants native acceptance.
A [Git-free stream/helper](../architecture/handoff-transfer.md) now supplies strict
framing/verification plus separately approved candidate destination receive. No
qualified end-to-end Start-send or return-apply workflow is accepted; internal
formats are not published compatibility promises. Local Start is synthetic-tested here, not native
Mac runtime-qualified.
Separate [local-file Collect recovery/review](../guides/handoff-collect.md) is now a
fixture-driven candidate, with [receipt/failure boundaries](../architecture/handoff-collect.md).
It consumes an explicitly selected already reviewed Collection and plain full returned
Export stream. An independent [read-only Linux amd64/arm64 producer](../architecture/handoff-remote-collect.md)
and [developer helper](../guides/remote-collect-helper.md) now capture only an exact
published workspace under current consent and caller-asserted original receipt/zero-exit
ACK history. They emit a new capture envelope around the unchanged transfer suffix.
Existing `--collection-file/--stream-file` remain local fixtures: full capture stdout
is **not** an old stream-file input. Separate [SSH Collect](../guides/ssh-collect.md)
now adds explicit offline preview, SSH helper review and confirmed capture/recovery,
with [ownership and completion-before-publication](../architecture/handoff-ssh-collect.md).
Separate Apply code now exists as linked above; no installed/native acceptance is
delivered, and public Send and source Apply execution remain
qualification-blocked, so this is not a usable public Start → Send → Collect roundtrip.
**Collect privacy implementation updated; native validation pending.** The
source-reviewed filesec protocol eliminates the documented no-ACL ambiguity in code,
not ordinary-root native availability/behavior qualification or working native Mac
Collect acceptance.
Confirmed requirements and recommended first-delivery choices are separated below.
Canonical tickets own selection, readiness and acceptance; this page owns the
proposed technical contract, not another editable status ledger.

## Intent and confirmed boundary

One command on a Mac prepares a dedicated Git worktree and exports verified source
to an explicitly selected SSH workspace. Another retrieves verified changes and
applies them safely to the matching Mac worktree, or returns a conflict report.
The reusable core supports unrelated approved repositories, not just one project.

- Yggdrasil owns the workflow and reuses its [worktree lifecycle](../architecture/worktree-checkpoint.md).
  Do not add a competing creator, checkout registry, private-file store or host UI.
- Git remains on the Mac **during handoff operations**. This is not a restriction
  on where Yggdrasil itself may be developed. The remote contains source only.
- Repository/source approval and real transfers are explicit. Operator paths,
  SSH aliases and source policies stay outside product source.
- No automatic stash/reset/stage/commit/push, dependency/tool installation, arbitrary
  setup/test commands, whole-tree deletion sync, account changes or service startup.
- Private-file attachment never grants export permission. No Git metadata, private
  mappings, credentials, catalogs/config/session data, dependencies or build outputs
  are implicitly transferred. Source selection is not a semantic secret scanner.
- Interrupted/uncertain effects remain explicit. Do not destroy successful work to
  make a multi-stage operation appear rolled back, or equate retries with permission.

## Recommended first delivery

The user approved **clean committed starting source** and **conflict refusal instead
of automatic merging**, then explicitly started the pure contract foundation. Other
runtime workflow choices below remain proposals; that approval is not a rollout grant.

1. Begin with a clean, committed source baseline. Dirty/untracked starting work is
   refused, not stashed or copied. Explicit manifested dirty-baseline support can
   follow later; document this limit rather than pretending a clone includes WIP.
2. Support regular source files and their executable-bit intent. Refuse source
   symlinks, submodules, special/hardlinked files and unsafe/colliding paths. Empty
   directories, ACLs, xattrs and universal filesystem preservation are not promised.
3. Refuse a returned change if any affected local path diverged from its baseline.
   Do not implement automatic three-way merging or conflict resolution initially.
   Unrelated local edits are preserved and are not treated as returned changes.
4. Use a strict versioned manifest and a small Git-free remote helper. Use existing,
   explicitly qualified helper/tool versions; never auto-install from source or run
   a received executable. Missing helpers are an actionable unsupported prerequisite.
5. Start/Collect are interactive one-command workflows: preview, show the exact
   effect boundary, confirm, freshly revalidate and apply within that invocation.
   Noninteractive use requires a separately reviewed complete plan, original operation
   identity and explicit apply. Neither preview nor a checksum reserves a workspace.
6. Keep a retained, verified recovery payload before source application. No automatic
   remote workspace removal, branch removal or recovery-payload expiry after success.
   Retention limits/refusal are preferable to silently evicting unresolved evidence.

These defaults reduce initial risk without removing the useful two-command roundtrip.
Broader resume/dirty-source/merge support should be separately bounded, not hidden
inside the first implementation.

## External profile and source policy

The implemented external `ygg.handoff.profile.v2` (integer version 2) shares local
roots, identity/revision and policy across 1–32 `destinations` entries, each containing
`ssh_host`, `address_family` and `root`. It replaces v1's single `remote`; these are
closed data schemas, not callbacks or SSH/shell argument vectors. Exact keys/limits
are in the [Start-preview contract](../architecture/handoff-start-preview.md);
the [operator guide](../guides/handoff-profiles.md) supplies a complete v2 example.
This table retains broader workflow intent:

| Area | Proposed contents and rules |
| --- | --- |
| Profile identity | Version, stable profile ID and revision/content digest. Explicit profile selection; never guess from current directory, active agent or private project catalog. |
| Local repository | Approved canonical repository and permitted worktree parent. Resolve branch/base through lifecycle on Mac; freeze exact commit and current checkout incarnation in the plan. |
| Remote endpoint | Existing SSH alias/endpoint and selected address-family policy. No automatic alternative host, provider, Tailscale fallback or authentication/known-host rewrite. |
| Remote workspace | Approved root plus unique workspace ID. Do not accept a remote-reported absolute destination as authority to choose a new local write target. |
| Source policy | Versioned, explicitly reviewed selection and exclusions; approved ignored-source exceptions must be individually represented. Repository adapters return declarative inventories, not commands. |
| Local operation storage | Explicit external, disk-backed payload/journal root, disjoint from source/Git/private stores. Bound retention and do not reuse another operation's directory. |

Implemented preview syntax is `ygg handoff start --profile FILE --machine SSH_ALIAS
--branch BRANCH`; `--machine` exactly selects the `ssh_host` alias itself, without
an independent machine mapping, SSH/config lookup or network access. Selection is
mandatory even with one v2 destination. Duplicate exact aliases refuse and every
unselected entry is validated. V1 still permits no selector; a supplied selector must
exactly match its embedded `remote.ssh_host`, not override it. `--profile` is always
a FILE path: the suggested `~/.config/yggdrasil/handoff/profiles/my-project.json`
location has no automatic lookup, registry or setup command. Safe profiles remain
external owned, non-symlink, single-link regular files without group/other write;
JSON paths are absolute with no `~` expansion. Source policy remains a sorted exact
literal file inventory, not globs or recursive discovery.

V2 resolves to the existing v1 profile, leaving profile/preview/record formats and
digest computation unchanged. Selected alias/root/family, shared data and revision
bind saved plans; selected/shared changes require a new preview. Valid unselected
edits or ordering changes do not invalidate a plan unless revision changes.
Reviewed local execution repeats the same selector:
`ygg handoff start --execute-local --profile FILE --machine SSH_ALIAS --plan-file
PREVIEW.json --confirm-plan DIGEST --quiescent`. It requires the complete saved plan
and exact reviewed digest; it creates only the local worktree/payload, not a remote
workspace or actual source transfer. Public producer Mac arm64 restrictions and all
native/installed acceptance and production gates are unchanged.

The separate Send stage requires the original opaque operation UUID and saved full
successful local-ready CLI envelope with the original successful exit/output
observation, plus an explicit trusted local assertion; payload readiness alone is
not enough. It never replays Start/Git or recaptures source. Preserve its one-time
preview attempt ID explicitly across probe/execute; new attempts do not grant
resume permission. Full-review confirmation is the outer Review digest, not the
nested coordinator plan digest. The [operator guide](../guides/handoff-send.md)
owns commands, safe-file/root rules, stage-specific prerequisites and transport JSON.

Repository-specific inventory adapters can consume reviewed source lists. The core
must also work from a generic approved exact-file inventory without importing any
analyzed application's modules or schema. A profile cannot authorize arbitrary
install/build/test/start/migration commands. General lifecycle creation retains its
disclosed Git hook/helper semantics; it is not a no-code-execution sandbox. The first
local Start path conservatively refuses helper configurations/hooks and requires
private-store absence rather than disabling required processing or exporting private
attachments. Broader helper/attachment support is not delivered by that local slice.

## Shared identity and manifest contract

Keep local authority separate from portable transport data:

| Record | Proposed minimum meaning |
| --- | --- |
| Local operation record | Operation ID, original intent/profile/policy digests, lifecycle repository identity, checkout UUID/reference, exact base commit, local baseline/plan digests and independently recorded phase outcomes. Local paths and apply authority never come from a received manifest. |
| Export manifest | Contract/version, operation/workspace IDs and incarnation, opaque baseline identity, source-policy digest, sorted complete selected file inventory. Each entry has relative path, byte count, SHA-256 content digest and regular/executable mode. |
| Remote workspace receipt | Exact export/baseline/workspace identities and verified complete inventory, published only after successful validation. Ready/partial/unknown remain distinct. |
| Collection manifest | Same export identity, capture ID, complete current approved inventory and explicit baseline-relative add/modify/delete operations. Expected old/new metadata is derived from the bound inventories. Absence is deletion only when inventory and explicit operation agree. |
| Apply review | Locally reconstructed mapping to the positively validated Mac checkout, affected-path preconditions, complete verified recovery payload and proposed per-path effects. Never apply a remote-supplied absolute path or an unreviewed policy change. |

The foundation now implements closed internal typed JSON with required fields,
duplicate/case-alias/unknown-key rejection, no required-field nulls, valid UTF-8 and
one complete document; it reuses the existing
[strict decoder](../../internal/strictjson/decode.go) rather than weakening lifecycle
formats. Exact implemented fields and limits are documented in the current contract;
review wire compatibility before publication. The new version is independent of
existing worktree/store formats and their immutable receipts.

A baseline identifies both Git provenance and the **actual approved exported bytes**;
a commit ID alone is not their manifest. Even clean worktree checkout bytes can
differ through platform/configured checkout processing. Re-read selected files,
record their actual modes/bytes, and detect capture drift. SHA-256 detects content
drift; it does not authenticate a peer, grant write permission, prove exclusive
filesystem access or approve source export. Existing authenticated SSH is the
transport boundary; UUIDs/receipt digests are correlation, not credentials.

Do not transmit local canonical paths, private-store identities, raw diagnostics,
credentials or unnecessary branch/repository metadata. Remote editor/build caches
are outside the source inventory and cannot become accidental additions at Collect.
New source paths require an explicit source-policy review/delta in the collection
plan, not “every untracked remote file is source.” Baseline policy identity stays
immutable; an approved extension is recorded separately and revalidated locally.

## Path, extraction and resource rules

First-delivery proposal:

- Relative UTF-8 slash-separated file paths only; reject absolute/drive/UNC forms,
  backslashes, empty/dot/dot-dot segments, NUL/control characters and unsafe portable
  names. Bound path length and reject duplicate, file/ancestor and Unicode-normalized
  case-fold collisions before extracting or planning writes. Refuse Git metadata
  names at any depth; check these using the same normalized comparison rules.
- The source inventory contains regular files only. Do not follow symlinks in
  source roots, destination ancestors, staging or payloads; reject unsupported link
  counts and special files. Transfer members and manifest entries must match exactly;
  unknown/missing/extra/duplicate members never form a partial success.
- Negotiate/refuse unsupported filesystem/path/mode behavior honestly across Mac
  and Linux. No Windows, hostile-same-user sandbox, universal concurrent-writer
  exclusion or atomic whole-directory snapshot claim.
- Remote staging/payload directories are outside the published source tree, under
  positively owned run roots. Fresh source capture and apply require cooperating
  writers to be quiescent; changed observations refuse or remain partial/unknown.
- Stream bounded raw payloads; do not introduce archive decompression/link semantics
  in the first transport. Both advertised and observed sizes count against limits.

The manifest, profile/preview, coordinator and internal transport subsets now enforce
their respective documented caps; the table is not integrated/native qualification.
Repository sizing has not been measured beyond synthetic fixtures.

| Resource | Draft cap |
| --- | --- |
| Profile / plan / manifest | 64 KiB profile; implemented local preview/envelope1MiB; manifest8MiB; future transfer-plan sizing separate |
| Source inventory | 20,000 entries; 4 KiB UTF-8 per relative path |
| File / aggregate payload | 64 MiB per file; 1 GiB total uncompressed bytes |
| Control / transfer budget | 30 seconds per control exchange; 15 minutes total per command attempt, including connect/verification |
| Child diagnostics | Retain at most 64 KiB per stdout/stderr channel; no unbounded raw logs |

Exceeding a cap refuses before the relevant new effect where possible; mid-stream
overrun/interruption reports the real partial outcome and retains owned evidence.
No new dependencies, transport benchmarks, private source scans or large fixtures
are authorized by this proposed sizing table.

## Start phases and retry boundary

1. Resolve the explicitly selected profile and approved source policy. Preview
   lifecycle creation and validate tooling/SSH endpoint/workspace prerequisites.
   A destination probe must not create a workspace or install helpers.
2. Freeze original intent, exact commit, resolved branch/path and operation identity.
   Confirm the reviewed plan and freshly revalidate before effects.
3. Invoke the existing lifecycle boundary for Git creation on Mac. Record Git,
   private attachment and handoff export outcomes separately; successful checkout
   remains present if a later export/transport stage fails.
4. Capture the approved inventory/baseline locally with drift checks. Save local
   provenance and bound its payload before transfer; a new private attachment is
   not an implicit source-policy addition.
5. Create a new positively owned remote staging workspace, transfer and verify the
   entire payload, then publish readiness with the exact incarnation/manifest.
   Recheck existing identities for any deliberately supported resume.

Retry of an existing operation inspects historical phase evidence first. A successful
checkout is never recreated because transfer failed. Lost remote readiness ACK is
unknown until an exact workspace/receipt inspection qualifies it; no blind second
workspace or automatic overwrite. Unsupported/ambiguous resume stops with safe next
steps. Never adopt or delete a similar-looking directory, break stale locks or stop
another session to recover.

## Collect, review and safe apply

Current local-file and explicit SSH capture/recovery/review candidates are implemented;
native qualification remains open. Separate [Apply](../architecture/handoff-apply.md)
implements the guarded code path below, with public execution still blocked.
The historical profile/source policy must still exactly match
acknowledged Start provenance (existing v2 resolved-selection semantics). A separate
closed `ygg.handoff.collect-policy.v1` supplies current ingress authority over all
baseline/returned paths, including unchanged/deleted paths and explicit additions;
revocation refuses before bytes. Transfer carries the complete returned Export under
the current policy digest, while Collection/baseline/CaptureID are bound separately.
Verified private recovery is persisted before affected-path review and preserved on
conflict/unknown. No source apply, path reservation or apply permission follows from
Collect alone; standalone Apply requires fresh acknowledgments, policy and review.

### Read-only capture and SSH client increment

The producer now uses mount-aware held published bindings, exact private immutable
controls and a separate CLOEXEC source duplicate. It observes all currently approved
baseline/new/absent-candidate paths, refuses Unknown, and derives add/modify/delete/
mode deltas with a full approved current inventory. All approved paths are reobserved
and all owned handles verified/closed before the existing transfer terminal frame.
The [producer contract](../architecture/handoff-remote-collect.md) owns the protocol
and limits; the helper guide owns intent review, explicit ACK/current consent and
private external output. This increment does not reopen the existing Send gate.

Earlier Stage → public Produce → helper Run → Decode → Retain fixtures demonstrate
format composition on the unchanged suffix, not public Mac/native acceptance. The
new client uses `remotecollect.OpenTransfer` with independently expected IDs, receipt,
current policy and Collection binding, replaying only the original bounded nested
metadata prefix to unchanged Retain. Concurrent Intent upload, actual raw EOF,
successful half-close/close, known zero exit and full worker/launcher cleanup precede
readiness. Storage/privacy and fewer-than-128-entry admission precede peer controls/start.

Owned pinned fake-SSH fixtures now compose the real helper/producer and Retain,
including 96 KiB, conflicts and valid bytes followed by bad exit without Ready.
Opener/storage/lineage are synthetic, not real Start, qualified Send, native or live
SSH topology. Initial normal tests for collect, sshpeer, remotecollect and CLI were
reported passed; current completion evidence is scoped in the
[checklist](handoff-completion.md), not inferred as a full normal/race/cross pass.
No commands are run by this docs update. Native Mac held capture is
unsupported; existing pathname APIs and pending privacy/observer gates are unchanged.

### Remaining native Collect gates

- **Source-reviewed implementation updated; native validation pending:** fresh
  `filesec_init` + successful `fstatx_np` native FD-state equality + successful positive
  MODE validity witness now precede successful zero ACL validity as positive absence.
  This guards Libc false-success/unpopulated filesec and resolves the documented
  ambiguity in code. Present ACLs reuse the strict 44-byte empty/NOACL, zero-header-
  flag `fgetattrlist` parser; nonempty/unknown/missing strict-parser bits still refuse.
  See [protocol provenance and evidence limits](../architecture/handoff-collect.md#darwin-fd-privacy-protocol).
  `ErrRecoveryPrivacy` remains CLI `recovery_privacy`; no ACL removal, repair,
  permission bypass or override is provided.
- Positive native ordinary-directory and O_RDONLY/O_WRONLY fixtures, nonempty
  allow/deny/inherited-flag refusal with no repair, EBADF/EINVAL errors, full `Retain`
  readiness and concurrent/GC queries are implemented but not operator-run. Results
  must expose executed cases and skip counts/reasons. All 32 header flags have parser
  fixtures; native empty-header-flag coverage is not established.
- The CGO=0 dynamic libSystem bridge adds no tools/dependencies or production
  commands. Its Go 1.26-minimum ABI source pattern is reviewed; available tests use
  Go 1.27 only and native actual Go 1.26 is not run. No toolchain download is needed
  for this docs update. Intel and other public recovery platforms still refuse.
- Qualify new `ObserveAffected` independently. Earlier scoped native Capture evidence
  remains historical to Capture, not the observer or recovery suite.
- Completed check evidence must identify its exact revision/scope; this page does
  not promote earlier model/parser/fault or cross-build checks to current full-suite
  success. Fixture code/source review/cross-builds do not establish native passes,
  signed release, installed acceptance or end-to-end qualification.
- Native SSH capture-client/recovery qualification, Start/SSH/destination integration, separately guarded
  source Apply qualification and human end-to-end acceptance remain open. No new runtime test flag,
  installation or qualification override is introduced by this candidate or documentation.

### Workflow intent and guarded Apply

The current [Apply contract](../architecture/handoff-apply.md) owns implementation
details and limitations; this sequence retains the acceptance intent, not an enabled
public mutation promise.

1. Revalidate the current locally approved profile/source policy before retrieving
   source payloads. Historical export approval is provenance, not continuing
   permission; revoked/newly excluded paths require fresh explicit approval or refusal.
   Keep the original baseline/policy identity and record any approved revision
   separately. Inspect exact operation/workspace/export identities using the selected
   endpoint, quiesce remote source writers and capture a complete inventory; derive
   explicit changes against the immutable baseline. Refuse a changing/incomplete capture.
2. Retrieve and fully verify the bounded changeset into a local owned recovery area.
   Newly added paths require the reviewed source-policy delta. Missing evidence or
   a hash mismatch cannot become “no changes” or an inferred deletion.
3. Re-resolve the local lifecycle repository/checkout incarnation and original base.
   Compare every affected path's current bytes/mode or required absence with the
   stored exported baseline. Preserve unrelated local files and current index state.
4. If any affected path diverged, refuse **all planned source writes** and retain a
   path-oriented baseline/local/returned conflict report. There is no automatic
   merge, stash, overwrite, stage or commit.
5. Confirm the complete local apply plan and freshly revalidate affected identities
   and current local profile/source approval. Record per-path intent before publication;
   use guarded per-file operations, never follow replacement links or overwrite a
   now-diverged target.
6. Record real per-path results. Cooperative writers must remain quiescent; failure
   after some effects is partial/unknown, not rolled back or transactionally atomic.
   Preserve the recovery payload/report; retry cannot blindly repeat uncertain writes.

No automatic baseline advancement is included. First delivery is one export and
one completed Collect cycle; subsequent work starts a new explicitly reviewed cycle.
Remote source and the Mac worktree remain for operator review after success.

## Implementation boundaries and delivery outline

| Slice | Owner / boundary | Exit evidence |
| --- | --- | --- |
| Shared contract foundation | ARC-0061, coordinated with ARC-0062; proposed new `internal/handoff/` model/validation files only, using existing strict JSON where suitable. No lifecycle/store/CLI format changes. | Owned synthetic positive/negative fixtures for two unrelated source layouts; deterministic inventory identity, complete changeset and explicit unknown/conflict behavior. |
| Local selected-file capture | ARC-0061; separate Linux read-only adapter, exact local root/selection/exclusion approval, no recursive discovery or payload retention. Other platforms fail unsupported. | Owned filesystem fixtures for type/path/link/permission checks, two full reads, metadata/hash/chain stability, bounded streaming and no partial result; not native macOS qualification. |
| Start producer | ARC-0061; thin local lifecycle seam plus approved inventory/transport boundary. | Fixture transfer, clean-baseline capture, partial/lost ACK/refusal behavior and existing lifecycle regression checks. |
| Collect consumer | ARC-0062; capture/recovery/review and guarded private filesystem Apply implemented, public mutation blocked. | Add/modify/delete/mode, local divergence, unsafe paths, tampering, interruption and no-replay checks; native acceptance remains separate. |
| Real integrated qualification | ARC-0060 with both child deliveries and qualified helper/tool versions. | Two unrelated owned synthetic repositories on actual Mac/SSH topology; source-only remote proof, preserved unrelated work and final human acceptance. |

Shared-contract review precedes parallel producer/consumer work, not an artificial
dependency on one whole child finishing. Refine independent fixture assignments
after agreement; current native/platform and acceptance limits of ARC-0047 do not
disappear because its code is available in a committed base.

### Selected foundation and next assignment

The user explicitly selected the pure `internal/handoff/` models/strict validation
and in-memory fixture slice under ARC-0061. It is now implemented and locally tested;
it requires no live profiles, Git/SSH, private source, new dependencies or existing
lifecycle/store/CLI format changes. Revoked/narrowed current approval with an unchanged
baseline is covered. That is foundation progress, not either full child delivery.

The user continued into the bounded local inventory/capture adapter. It now has a
Linux descriptor-relative implementation and owned synthetic filesystem checks;
it returns metadata/hashes only, not a retained payload snapshot. Public capture
has no callbacks and does not discover profiles or approvals, invoke Git/SSH,
execute source, alter private state or apply returned changes.

The user approved Go 1.26 minimum and pinned `x/sys v0.51.0`. The Darwin candidate
now shares the POSIX capture engine while using Fstatat/no-follow Openat and complete
opened-handle validation before bytes. Its cooperative substitution window differs
from Linux O_PATH and is documented in the current contract. Following the
[native ARM checkpoint](handoff-native-qualification.md), the owner selected the
small Darwin arm64 API-enable change. Intel stays unsupported and APIs still require
fresh exact local approval. Retained payload/lifecycle integration is now a separately
confirmed local stage; transport remains separate. Do not infer live Collect dispatch
or native recovery qualification merely because local inventory fixtures pass; the
local-file candidate has its own gates above.

## Verification and open decisions

Start profile/planning and separately confirmed local execution are implemented,
with synthetic clean-repository/lifecycle creation, retained payload verification
and stale/dirty/helper/index/storage refusals. Default preview creates nothing;
`--execute-local` can create the reviewed branch/worktree and private payload but no
remote workspace. Production producer APIs admit Mac arm64 only; native Start
runtime qualification remains open.

Pure foundation: focused offline Go tests, race instrumentation and vet passed for
`internal/handoff` and the unchanged strict decoder. A decoder allocation-amplification
review finding was corrected with early streaming limits and regression fixtures;
follow-up review found no remaining material P1/P2 issue in the bounded code scope.
Actual results/commands and cleanup are retained with canonical evidence, not rolled
up into complete handoff acceptance.

Linux local source capture: focused/race/vet checks passed using owned fixtures;
one foreign-ownership fixture is privilege-skipped. The gated Darwin candidate's
exact opt-in suite subsequently passed an operator-reported native ARM/macOS26.7.2/
APFS run: all16 roots, no skips/failures/missing results, identity matched and cleanup
verified. Intel remains compile-only. The receipt did not auto-enable source; a
later owner-selected change admits the ARM API while retaining all engine checks.
New native public-wrapper assertions are cross-compiled only; no broad environment
qualification or actual repository access is inferred.
Read-only code review found no material P1/P2 issue in the gated change.
CLI compilation and module verification passed without installing an application.

Local Start synthetic fixtures cover two unrelated TS/Python layouts, create-stage
historical/partial/unknown refusal, preserved checkout on payload failure, existing
operation no-replay and create-only staged readiness with explicit post-publication
uncertainty. Focused/race/vet checks and Darwin test cross-builds are recorded in
canonical evidence, not promoted to native acceptance. Physical metadata parsing is
shared with the qualification tool; its old native bundles/receipts remain immutable.

The bounded stream/helper slice is implemented with fixed framing, complete
expected manifest/operation/workspace/incarnation/policy matching, raw ordered bytes,
per-file verification and terminal frame **plus actual EOF**. The initial verification-only
helper has since gained the separately guarded receive path described below; no
returned-source Apply is performed by this framing/helper layer. Separate Apply code
is linked above and remains publicly blocked. Linux focused/race/vet,
owned watchdog-process tests and production dependency checks passed; Darwin remains
cross-compilation only. Those checks alone are not evidence of an actual source
transfer or a ready remote workspace.

A separate [read-only Linux destination adapter](../architecture/handoff-destination.md)
now implements held-root consent, mount/device binding, a narrow XFS/internal-log/
zero-realtime-allocation/direct-PCIe-NVMe kernel profile and byte/inode/directory
headroom. Inspection creates nothing; separately approved staging/receive is a
distinct effect boundary.
Ext4 external journal status cannot be inferred from mountinfo; ext4, noncandidate
Btrfs configurations and other unsupported storage explicitly refuse, not a filesystem-name/capacity guess.
Synthetic guards pass, but positive native topology/target qualification is not
claimed. Guarded held-root staging/full-tree publication is now separately implemented
with fresh write consent and monotonic post-link uncertainty. Helper inspection/
receive, strict complete receipt-plus-exit validation and retained sender now exist;
candidate availability is not native acceptance. Required filesystem support,
coordinator effect qualification, transport and native qualification remain separate gates. This does not require repeating the
completed Mac disk loop.

SSH offline fixtures use owned pinned fake test executables. Optional installed
OpenSSH `-G` uses explicit owned `-F` config only (no user/system config or network);
an inert POSIX-shell `printf` roundtrip checks token quoting. These are not live
authentication, jump-host execution, receive or native evidence. No tests or remote
calls are run by this documentation update.

The Darwin launcher candidate uses an `O_EVTONLY` metadata-only descriptor walk,
relative no-follow readable proof before bytes and whole-file SHA-256. Bounded thin
and fat32/fat64 Mach-O admission recognizes compatible ARM64 subtypes including
arm64e; unknown/malformed/no-compatible-ARM formats refuse. OS load, architecture
selection and code-signing policy remain decisive; universal admission does not
independently enforce native slice selection or prove no Rosetta. The inspected
named path is executed, not a `/proc` descriptor: cooperative stable writers are
required. Transient replacement can evade checks and post-detection cannot undo
code execution; the main hash neither pins libraries nor attests a remote helper.

Common `process_posix.go` preserves deferred sole Wait after terminal I/O, full joins,
and no post-reap numeric signals; Linux exact-child waitid/WNOWAIT and FD3 remain
unchanged. Darwin polls exact-child sysctl snapshots, not kqueue/raw waitid, checking
PID/PPID/PGID/starttime and recognized states including non-reaping zombie 5. Local
self preflight tests the facility only. Native visibility/privacy and child/zombie
semantics remain unqualified, as do runtime Mac/SSH behavior; arbitrary kernel D-state
and escaped-descendant limitations are unchanged.

For this candidate, only previously reported Linux focused tests and initial Darwin
cross-compiles passed before the newest SSH test additions. Pure Mach-O parser tests
can run on Linux; Darwin owned artifact/process/SSH fixtures are provided as code,
not native-executed evidence. Current completion gates are in the checklist. Any later operator
fixture run must expose executed tests and skip counts/reasons, not call skipped
coverage acceptance; see [fixture prerequisites](../architecture/handoff-sshpeer.md).
No commands, tests, builds or native resources are run by this documentation update;
there is no new qualification bundle or execution gate.

Actual repository capture, live SSH transfer/source apply, installed workflow and native
Mac/SSH qualification: **Not run or delivered by this slice.** Runtime qualification
of the internal Darwin arm64 transport candidate, SSH/helper qualification,
end-to-end Start-send acceptance, destination qualification, live Collect/native local
recovery usability, runtime safety
and final human acceptance remain open. No new ticket IDs,
automatic completion or native Collect qualification follows from these checks;
explicit remote dispatch is now implemented separately as documented above.

[Plans index](index.md) · [Documentation index](../index.md)
