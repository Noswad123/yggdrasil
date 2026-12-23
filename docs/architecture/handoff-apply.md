# Returned-source Apply contract

## Overview

Recovery reopening, fresh Apply review, a guarded source backend and append-only
effect accounting are implemented. **Public `collect.Apply` remains unconditionally
qualification-blocked after pure admission**, before source/backend reads, owner,
journal or mutation. Private fixture entry points exercise effects; they are not
runtime selectors, native proof or permission to use real repositories. Public Send's
`coordinator.fixedQualification` is independently blocked. See the
[completion gates](../plans/handoff-completion.md).

## API / Interfaces

- `LoadApplyInputs` / `ValidateApplyInputs`: explicit historical profile/selection,
  original IDs, LocalReady, current policy, recovery root and complete Collect result.
- `DecodeCollectResult` / `OpenRecovery`: trusted caller ACKs plus complete verified
  recovery evidence; never infer output delivery or exit from a saved marker.
- `RecoveryInspection`: copied metadata accessors, `Verify`, `CopyFile`, `Close`.
  Verification/copy/close are mutex-serialized; input metadata must remain stable.
  `CopyFile` can leave partial bytes on **any** error, including close failure: its
  sink must remain caller-owned and unpublished until nil return.
- `ReviewApply`: both ACKs plus quiescence, read-only fresh affected-path/native
  preflight; no lifecycle owner lock or journal. A failed close invalidates the plan.
- `DecodeApplyPlan` / `LoadApplyPlan`: complete bare plan or successful review CLI
  envelope. `ApplyApproval` requires confirmation, both ACKs, quiescence and exact digest.
- `ApplyPlan` binds profile/current policy, LocalReady/Collect-result digests,
  recovery reference/receipt, checkout, whole source-root identity, steps, native
  bindings, missing directories, journal location, mode policy and blocked qualification.

Closed local decoders preserve deliberate nullable legacy report fields:
`Result.review`, row `baseline/local/returned`, and Apply step `before/after`.
Everything else requires exact-case known keys, required zero values/non-null arrays,
canonical scalars and bounded complete encoding; duplicates, missing fields and
trailing documents refuse. These exceptions do not relax the global strict decoder.
Apply plans/results are bounded to 8 MiB; inventory/body bounds remain those of the
[manifest contract](handoff-manifests.md).

## Data Flow

### Recovery first, then source review

`OpenRecovery` validates trusted LocalReady/recovery ACKs, historical retained Start
metadata and checkout proof. The baseline handle is closed before returned bodies.
It binds physical roots, checks exact namespace membership, reopens `baseline.json`,
`collection.json`, `returned-manifest.json`, `ready.json` and numbered bodies, checks
private authority, identities, counts, hashes and EOF through close, then verifies
**all returned bytes before any affected-source observation**.

The returned manifest/receipt retain the **historical ingress policy digest**.
Current Apply policy may have a different revision/digest, provided every baseline
and returned path remains covered, including unchanged/deleted files and additions.
Revocation refuses before bodies. Neither history nor received filenames grants
current source authority. Baseline bodies are not reread for this comparison.

Fresh review uses existing read-only Git/lifecycle checks and `ObserveAffected`.
It compares every affected path against baseline or positive absence and refuses
globally on conflict/unknown; there is no merge or whole-tree cleanliness requirement.
`Source.Path == Checkout.Path == LocalReady.WorktreePath`: this is the historical
created checkout, **not original `Profile.SourceDir`**. The whole source-root identity
and path bindings fence relative steps; peer filenames cannot select absolute roots.

### Private execution engine (not publicly admitted)

`applyWithDeps` re-reviews and exactly matches the plan before acquiring
`AcquireOwner(..., false)`: existing lifecycle storage only, no bootstrap. The owner
lock is held through execution/close. Under its own owner, guards use
`worktree.NewRegistry(owner).Snapshot()`, **not `ObserveRegistry`**, avoiding recursive
lock acquisition. Guards recheck repository/namespace, checkout/base lineage, source
root and disjoint physical roots. Recovery is reopened/verified without taking a
second lifecycle observation lock.

All affected paths, native metadata, planned missing parents, direct receiving-parent
owner write/search permissions, deterministic staging names and portable aliases
are preflighted **before any source effect or mutation callback**. Traversal-only
ancestors need not be writable. Missing parents are a plan derived from validated
absence, not invented independent observations. Repeated global preflight precedes
callbacks; per-path guards remain required after that.

The exclusive fence is `<OperationRoot>/apply-<OperationID>`, independent of CaptureID.
Any existing entry refuses: never read/adopt/delete it to retry a different capture.
The new fence's parent is synchronized; `plan.json`, ordinal event records and
`result.json` are exclusive, synchronized writes with directory rechecks. The journal
is append-only evidence, not a replay log. Events advance intent → staged → published
→ applied (mkdir skips staging/publication); unknown can append terminal uncertainty
even after applied, without rewriting history. Callbacks record intent **before**
mkdir, stage creation or target mutation. Journal failure stops further effects.

### Source backend and native metadata

Held directory descriptors, no-follow/exclusive opens, identity/hash checks and
portable name checks constrain cooperative writers. Add publishes with `Linkat`
without replacement, then unlinks the staging alias only on the guarded success path.
Modify uses guarded `Renameat`; delete uses guarded `Unlinkat`. There is no arbitrary-
writer CAS, source lock or whole-tree transaction. The final guard-to-syscall interval
is a residual race; checks cannot undo a hostile concurrent replacement.

Stages use deterministic hidden `.ygg-apply-<OperationID>-<ordinal>` names in the
receiving source parent. They start private and unpublished; the final intended mode
is set and verified before publication. A stage or newly created directory is already
a source effect (conceptually source staging), not `not_attempted`. Failure paths
preserve evidence, not rollback. No unrelated target or original SourceDir is selected.

| Metadata | Current backend policy |
| --- | --- |
| New leaves/parents | Regular `0600`, executable `0700`; new directories `0700`. |
| Existing replacement | Only canonical `0600/0700/0644/0755` single-link owned files. Preserve private vs public-read class, map returned executable intent within that class, preserve GID. Group membership must prove ability before mutation; no permission repair of the old leaf. |
| Linux FD metadata | File xattrs (including ACL/security namespaces) refuse; directory xattrs permit only inert `user.*`. `FS_IOC_GETFLAGS` must succeed; only innocuous EXTENTS (`0x00080000`) is allowed. Unknown/unsupported proof or other flags refuse. |
| Darwin arm64 FD metadata | Matching native `Fstat`, zero flags, no file xattrs and the strict native filesec/ACL privacy query; stat equality rechecked afterward. Native availability/ABI and behavior are still unqualified. |

Unsafe modes, special/hardlinked files, symlinks, cross-device descendants,
nonempty/unsupported ACLs or unproved inherited authority refuse rather than silently
lose security metadata.
Directory traversal and GID preservation are independently checked; portable
executable intent is not an exact permission-preservation protocol.

## Edge Cases

`ApplyResult` records `disposition`, `source` (`not_attempted`, `applied`, `unknown`),
operation/capture IDs, `journal_directory`, recovery receipt and per-path/directory
`path/action/state/stage`. Staged/published paths are not equivalent to completed apply.
Errors after effects, failed final guards, recovery verification, synchronization,
journal completion or descriptor close escalate overall source to unknown. Earlier
completed path records are retained; uncertainty is appended where recording remains
possible. An on-disk result predating a late close error is not proof of caller ACK.
Closes consume descriptors without retry, including cancellation/error paths.

CLI errors use bounded public classifications rather than raw filesystem diagnostics.
Staging is represented by path states/stage names and private `Effects` accounting.
Consumers should retain the actual full typed result, not collapse it into Collect's
legacy `source_applied` boolean.

No replay/resume, rollback, index mutation/refresh, baseline advancement, evidence
expiry, unexpected-target overwrite or original-source mutation is implemented.
Owned Linux private fixtures can perform **real mutations**; synthetic orchestration
or those mutations do not establish native Mac syscall/ACL/GID qualification.

## Example usage

See the [noninteractive guide](../guides/handoff-apply.md) for exact selections,
assertions and full-plan confirmation, and the
[interactive guide](../guides/handoff-interactive.md) for production SDK composition.
Neither path opens public qualification gates.

## Related files

- [Recovery reopening/decoding](../../internal/handoff/collect/recovery_open.go) · [POSIX reopen](../../internal/handoff/collect/recovery_open_posix.go)
- [Plan review](../../internal/handoff/collect/apply_plan.go) · [Plan decoder](../../internal/handoff/collect/apply_plan_decode.go)
- [Engine and owner guards](../../internal/handoff/collect/apply.go) · [Journal](../../internal/handoff/collect/apply_journal_posix.go)
- [Filesystem preflight](../../internal/handoff/collect/apply_fs_posix.go) · [Mutation](../../internal/handoff/collect/apply_fs_mutate_posix.go)
- [Linux metadata](../../internal/handoff/collect/apply_metadata_linux.go) · [Darwin metadata](../../internal/handoff/collect/apply_metadata_darwin_arm64.go)

[Architecture index](index.md) · [Documentation index](../index.md)
