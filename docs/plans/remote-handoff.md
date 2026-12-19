# Remote development handoff proposal

**Status: active ARC-0060 plan with a manifest foundation, Linux local capture and
a publicly disabled Darwin candidate.**
See the [current pure-data contract](../architecture/handoff-manifests.md) for what
exists, plus the [separate local capture adapter](../architecture/handoff-capture.md).
No handoff command, remote helper or safe-apply workflow is implemented;
the internal manifest is not a published compatibility promise.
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

Proposed `ygg.handoff.v1` profile fields are a closed data schema, not executable
callbacks or a bag of arbitrary SSH/shell arguments:

| Area | Proposed contents and rules |
| --- | --- |
| Profile identity | Version, stable profile ID and revision/content digest. Explicit profile selection; never guess from current directory, active agent or private project catalog. |
| Local repository | Approved canonical repository and permitted worktree parent. Resolve branch/base through lifecycle on Mac; freeze exact commit and current checkout incarnation in the plan. |
| Remote endpoint | Existing SSH alias/endpoint and selected address-family policy. No automatic alternative host, provider, Tailscale fallback or authentication/known-host rewrite. |
| Remote workspace | Approved root plus unique workspace ID. Do not accept a remote-reported absolute destination as authority to choose a new local write target. |
| Source policy | Versioned, explicitly reviewed selection and exclusions; approved ignored-source exceptions must be individually represented. Repository adapters return declarative inventories, not commands. |
| Local operation storage | Explicit external, disk-backed payload/journal root, disjoint from source/Git/private stores. Bound retention and do not reuse another operation's directory. |

Repository-specific inventory adapters can consume reviewed source lists. The core
must also work from a generic approved exact-file inventory without importing any
analyzed application's modules or schema. A profile cannot authorize arbitrary
install/build/test/start/migration commands. Worktree creation retains the existing
disclosed Git hook/helper semantics; it is not a no-code-execution sandbox. If those
semantics violate the selected export policy, refuse rather than silently disable
required processing or export private attachments.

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

The manifest subset now enforces the file/count/byte caps below, plus component/depth
limits in the current contract. Profile, plan, transfer/time and diagnostic caps
remain proposed until those runtime paths exist; repository sizing is not measured.

| Resource | Draft cap |
| --- | --- |
| Profile / plan / manifest | 64 KiB profile; 8 MiB each complete plan or manifest |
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
| Collect consumer | ARC-0062; fixture-driven capture/recovery/review first, guarded filesystem apply later. | Add/modify/delete/mode, local divergence, unsafe paths, tampering, interruption and replay checks. |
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
from Linux O_PATH and is documented in the current contract. Public Mac capture
stays unsupported until the [native qualification checkpoint](handoff-native-qualification.md)
is reviewed. Payload staging/verification, lifecycle
integration and transport remain separate bounds; do not dispatch Collect merely
because local inventory fixtures pass.

## Verification and open decisions

Pure foundation: focused offline Go tests, race instrumentation and vet passed for
`internal/handoff` and the unchanged strict decoder. A decoder allocation-amplification
review finding was corrected with early streaming limits and regression fixtures;
follow-up review found no remaining material P1/P2 issue in the bounded code scope.
Actual results/commands and cleanup are retained with canonical evidence, not rolled
up into complete handoff acceptance.

Linux local source capture: focused/race/vet checks passed using owned fixtures;
one foreign-ownership fixture is privilege-skipped. The gated Darwin candidate and
its opt-in native fixture suite cross-compile for arm64 and amd64 only; they have
not run on a Mac. Read-only review found no material P1/P2 issue in the gated change.
CLI compilation and module verification passed without installing an application.

Actual repository capture, payload/apply, transport, CLI, profile loading and native
Mac/SSH qualification: **Not run or delivered by this slice.** Native macOS evidence,
helper availability, runtime integration/safety and final human acceptance remain
open. No new ticket IDs, automatic completion or dispatch follows from these checks.

[Plans index](index.md) · [Documentation index](../index.md)
